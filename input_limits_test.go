package discordgo

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/adler32"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

const (
	hostileCaseEnv     = "DISCORDGO_HOSTILE_INPUT_CASE"
	hostileURLEnv      = "DISCORDGO_HOSTILE_INPUT_URL"
	hostileVoiceURLEnv = "DISCORDGO_HOSTILE_VOICE_URL"
	hostileCapEnv      = "DISCORDGO_HOSTILE_INPUT_CAP"

	// Safety watchdog for unpatched baseline runs so a 10 GB zlib bomb cannot
	// exhaust host RAM/swap. Any patched run must stay well under cap+10%.
	hostileChildRSSWatchdogBytes = 2 << 30 // 2 GiB
)

// buildZlibBomb builds a valid RFC 1950 zlib stream that decompresses to
// totalBytes of ASCII spaces (' ') inside a JSON wrapper, achieving ~1032:1
// compression (~10 MiB compressed -> 10 GiB uncompressed) in milliseconds.
//
// It writes a valid DEFLATE stream using a minimal dynamic Huffman table where
// symbol 285 (length 258) and distance 0 (dist 1) each take 1 bit, so every
// 258 bytes of output costs just 2 bits (4 repeats = 1032 bytes per byte).
func buildZlibBomb(totalBytes int64) []byte {
	const (
		prefix = `{"op":0,"s":2,"t":"READY","d":"`
		suffix = `"}`
	)
	if totalBytes < int64(len(prefix)+len(suffix)+1024) {
		panic("totalBytes too small for zlib bomb")
	}
	spaceCount := totalBytes - int64(len(prefix)+len(suffix))

	// First emit prefix + one ' ' as a non-compressed (stored) DEFLATE block
	// so the sliding window contains ' ' at distance 1.
	var out bytes.Buffer
	// zlib header: CMF=0x78 (DEFLATE, 32K window), FLG=0x01 (FCHECK makes 0x7801 % 31 == 0).
	out.WriteByte(0x78)
	out.WriteByte(0x01)

	// Block 1: BFINAL=0, BTYPE=00 (stored), containing prefix + " ".
	firstChunk := []byte(prefix + " ")
	out.WriteByte(0x00) // BFINAL=0, BTYPE=00
	var lenHdr [4]byte
	binary.LittleEndian.PutUint16(lenHdr[0:2], uint16(len(firstChunk)))
	binary.LittleEndian.PutUint16(lenHdr[2:4], ^uint16(len(firstChunk)))
	out.Write(lenHdr[:])
	out.Write(firstChunk)

	// Remaining spaces to emit via (length=258, distance=1) repeats.
	remSpaces := spaceCount - 1
	repeats := remSpaces / 258
	tailSpaces := remSpaces % 258

	// Block 2: BFINAL=0, BTYPE=10 (dynamic Huffman) where:
	//   - symbol 256 (EOB) has bit-length 1 (code 0)
	//   - symbol 285 (len=258) has bit-length 1 (code 1)
	//   - distance 0 (dist=1) has bit-length 1 (code 0)
	// Note: DEFLATE allows a single-symbol distance tree with code length 1.
	// Let's write the dynamic header cleanly using a tiny bit-writer.
	var bw bitWriter
	bw.writeBits(0, 1) // BFINAL = 0
	bw.writeBits(2, 2) // BTYPE = 10 (dynamic Huffman)
	// HLIT = 286 - 257 = 29 (symbols 0..285)
	bw.writeBits(29, 5)
	// HDIST = 1 - 1 = 0 (distance symbol 0 only)
	bw.writeBits(0, 5)
	// Code-length alphabet order: 16, 17, 18, 0, 8, 7, 9, 6, 10, 5, 11, 4, 12, 3, 13, 2, 14, 1, 15
	// We need code-length symbols:
	//   18 (repeat zero 11..138 times) -> length 2, code 00
	//   17 (repeat zero 3..10 times)   -> length 2, code 01
	//   0  (literal zero)              -> length 2, code 10
	//   1  (literal one)               -> length 2, code 11
	// Highest index in code-length order is symbol 1 at index 17 => HCLEN = 18 - 4 = 14.
	bw.writeBits(14, 4) // HCLEN = 14 (18 code-length lengths)
	clLengths := [18]uint32{
		0, // 16
		2, // 17 -> code 00 (rev 00)
		2, // 18 -> code 01 (rev 10)
		2, // 0  -> code 10 (rev 01)
		0, // 8
		0, // 7
		0, // 9
		0, // 6
		0, // 10
		0, // 5
		0, // 11
		0, // 4
		0, // 12
		0, // 3
		0, // 13
		0, // 2
		0, // 14
		2, // 1  -> code 11 (rev 11)
	}
	// Canonical Huffman codes for lengths [0->2, 1->2, 17->2, 18->2]:
	// Sorted by symbol value:
	//   sym 0  -> 00 (bit-reversed: 0b00)
	//   sym 1  -> 01 (bit-reversed: 0b10)
	//   sym 17 -> 10 (bit-reversed: 0b01)
	//   sym 18 -> 11 (bit-reversed: 0b11)
	for _, l := range clLengths {
		bw.writeBits(l, 3)
	}
	writeCL := func(sym int) {
		switch sym {
		case 0:
			bw.writeBits(0b00, 2)
		case 1:
			bw.writeBits(0b10, 2)
		case 17:
			bw.writeBits(0b01, 2)
		case 18:
			bw.writeBits(0b11, 2)
		default:
			panic("bad cl sym")
		}
	}
	writeZeros := func(n int) {
		for n >= 11 {
			k := n
			if k > 138 {
				k = 138
			}
			writeCL(18)
			bw.writeBits(uint32(k-11), 7)
			n -= k
		}
		for n >= 3 {
			k := n
			if k > 10 {
				k = 10
			}
			writeCL(17)
			bw.writeBits(uint32(k-3), 3)
			n -= k
		}
		for n > 0 {
			writeCL(0)
			n--
		}
	}

	// Emit HLIT (286) code lengths:
	//   0..255: 256 zeros
	//   256:    1 (EOB -> code 0)
	//   257..284: 28 zeros
	//   285:    1 (len=258 -> code 1)
	writeZeros(256)
	writeCL(1) // 256
	writeZeros(28)
	writeCL(1) // 285

	// Emit HDIST (1) code length:
	//   dist 0: 1 (dist=1 -> code 0)
	writeCL(1)

	// Each repeat emits: symbol 285 (bit 1) followed by distance 0 (bit 0) = 2 bits: 0b01 (LSB first!).
	// Advance until bw.nbits is 0 (even) or 1 with acc==0 (odd), then bulk-write 4 repeats per byte.
	for repeats > 0 && bw.nbits != 0 && !(bw.nbits == 1 && bw.acc == 0) {
		bw.writeBits(0b01, 2) // bit 0 is 1 (sym 285), bit 1 is 0 (dist 0)
		repeats--
	}
	if repeats >= 4 && (bw.nbits == 0 || (bw.nbits == 1 && bw.acc == 0)) {
		var pattern byte = 0x55 // 0b01010101 when aligned at bit 0
		if bw.nbits == 1 {
			pattern = 0xAA // bit0=0 (carried), bits1..7=1010101, carries bit0=0 into next byte
		}
		fullBytes := repeats / 4
		bw.flush(&out)
		out.Grow(int(fullBytes) + 1024)
		chunk := bytes.Repeat([]byte{pattern}, 64*1024)
		for fullBytes > 0 {
			n := int64(len(chunk))
			if n > fullBytes {
				n = fullBytes
			}
			out.Write(chunk[:n])
			fullBytes -= n
		}
		repeats %= 4
	}
	for repeats > 0 {
		bw.writeBits(0b01, 2)
		repeats--
	}

	// End of block 2: symbol 256 (bit 0).
	bw.writeBits(0, 1)

	// Block 3: BFINAL=1, BTYPE=00 (stored) for tailSpaces + suffix.
	bw.writeBits(1, 1) // BFINAL=1
	bw.writeBits(0, 2) // BTYPE=00
	bw.padToByte(&out)

	tailChunk := make([]byte, int(tailSpaces)+len(suffix))
	for i := 0; i < int(tailSpaces); i++ {
		tailChunk[i] = ' '
	}
	copy(tailChunk[int(tailSpaces):], suffix)
	binary.LittleEndian.PutUint16(lenHdr[0:2], uint16(len(tailChunk)))
	binary.LittleEndian.PutUint16(lenHdr[2:4], ^uint16(len(tailChunk)))
	out.Write(lenHdr[:])
	out.Write(tailChunk)

	// Compute exact Adler-32 of prefix + (spaceCount * ' ') + suffix in O(1).
	checksum := adler32WithRepeatedByte([]byte(prefix), ' ', spaceCount, []byte(suffix))
	var adlerBuf [4]byte
	binary.BigEndian.PutUint32(adlerBuf[:], checksum)
	out.Write(adlerBuf[:])

	return out.Bytes()
}

type bitWriter struct {
	buf   []byte
	acc   uint64
	nbits uint
}

func (b *bitWriter) writeBits(val uint32, n uint) {
	b.acc |= uint64(val) << b.nbits
	b.nbits += n
	for b.nbits >= 8 {
		b.buf = append(b.buf, byte(b.acc))
		b.acc >>= 8
		b.nbits -= 8
	}
}

func (b *bitWriter) flush(w *bytes.Buffer) {
	if len(b.buf) > 0 {
		w.Write(b.buf)
		b.buf = b.buf[:0]
	}
}

func (b *bitWriter) padToByte(w *bytes.Buffer) {
	if b.nbits > 0 {
		b.buf = append(b.buf, byte(b.acc))
		b.acc = 0
		b.nbits = 0
	}
	b.flush(w)
}

func adler32WithRepeatedByte(prefix []byte, rep byte, count int64, suffix []byte) uint32 {
	const mod = 65521
	var s1 uint64 = 1
	var s2 uint64 = 0
	for _, c := range prefix {
		s1 = (s1 + uint64(c)) % mod
		s2 = (s2 + s1) % mod
	}
	// After adding c count times:
	//   s1' = s1 + count*c (mod mod)
	//   s2' = s2 + count*s1 + c * count*(count+1)/2 (mod mod)
	nMod := uint64(count % mod)
	c := uint64(rep)
	tri := (nMod * ((nMod + 1) % mod)) % mod
	// Divide tri by 2 mod 65521 (inv2 = (65521+1)/2 = 32761)
	tri = (tri * 32761) % mod
	s2 = (s2 + nMod*s1 + c*tri) % mod
	s1 = (s1 + nMod*c) % mod

	for _, ch := range suffix {
		s1 = (s1 + uint64(ch)) % mod
		s2 = (s2 + s1) % mod
	}
	return uint32((s2 << 16) | s1)
}

func TestBuildZlibBombValidity(t *testing.T) {
	const wantSize = 10 << 20 // 10 MiB quick sanity verification
	compressed := buildZlibBomb(wantSize)
	if len(compressed) > 32<<10 {
		t.Fatalf("compressed size = %d bytes, expected ~10 KiB for 10 MiB bomb", len(compressed))
	}
	zr, err := zlib.NewReader(bytes.NewReader(compressed))
	if err != nil {
		t.Fatalf("zlib.NewReader: %v", err)
	}
	defer zr.Close()
	n, err := io.Copy(io.Discard, zr)
	if err != nil {
		t.Fatalf("zlib inflate failed: %v", err)
	}
	if n != wantSize {
		t.Fatalf("inflated = %d bytes, want %d", n, wantSize)
	}
	// Cross-check Adler32 on a small size against stdlib hash/adler32.
	small := make([]byte, 0, 5000)
	small = append(small, `{"op":0,"s":2,"t":"READY","d":"`...)
	for len(small) < 4998 {
		small = append(small, ' ')
	}
	small = append(small, `"}`...)
	got := adler32WithRepeatedByte([]byte(`{"op":0,"s":2,"t":"READY","d":"`), ' ', int64(4998-len(`{"op":0,"s":2,"t":"READY","d":"`)), []byte(`"}`))
	if want := adler32.Checksum(small); got != want {
		t.Fatalf("adler32 mismatch: got %#x want %#x", got, want)
	}
}

var (
	zlibBomb10GiBOnce sync.Once
	zlibBomb10GiBData []byte
)

func getZlibBomb10GiB() []byte {
	zlibBomb10GiBOnce.Do(func() {
		zlibBomb10GiBData = buildZlibBomb(10 << 30) // 10 GiB inflated (~10 MiB compressed)
	})
	return zlibBomb10GiBData
}

func readProcVmRSS(pid int) int64 {
	f, err := os.Open(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "VmRSS:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				kb, err := strconv.ParseInt(fields[1], 10, 64)
				if err == nil {
					return kb * 1024
				}
			}
		}
	}
	return 0
}

type hostileSubprocessResult struct {
	PeakHeapGrowth int64
	PeakRSS        int64
	KilledByWatch  bool
	ExitErr        error
	Reconnected    bool
	GotTypedErr    bool
	ErrText        string
	RawOutput      string
}

func runHostileSubprocess(t *testing.T, caseName, targetURL, voiceURL string, capBytes int64) hostileSubprocessResult {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHostileInputChild$", "-test.v")
	cmd.Env = append(os.Environ(),
		hostileCaseEnv+"="+caseName,
		hostileURLEnv+"="+targetURL,
		hostileVoiceURLEnv+"="+voiceURL,
		hostileCapEnv+"="+strconv.FormatInt(capBytes, 10),
	)

	var outBuf bytes.Buffer
	var outMu sync.Mutex
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	defer pr.Close()
	cmd.Stdout = pw
	cmd.Stderr = pw

	if err := cmd.Start(); err != nil {
		_ = pw.Close()
		t.Fatalf("start child subprocess: %v", err)
	}
	_ = pw.Close()

	var peakHeap atomic.Int64
	var peakRSS atomic.Int64
	var killedByWatch atomic.Bool
	var reconnected atomic.Bool
	var gotTypedErr atomic.Bool
	var errText string
	var errTextMu sync.Mutex

	scanDone := make(chan struct{})
	go func() {
		defer close(scanDone)
		sc := bufio.NewScanner(pr)
		for sc.Scan() {
			line := sc.Text()
			outMu.Lock()
			outBuf.WriteString(line)
			outBuf.WriteByte('\n')
			outMu.Unlock()

			if strings.HasPrefix(line, "PEAK_HEAP_GROWTH=") {
				if v, err := strconv.ParseInt(strings.TrimPrefix(line, "PEAK_HEAP_GROWTH="), 10, 64); err == nil {
					for {
						old := peakHeap.Load()
						if v <= old || peakHeap.CompareAndSwap(old, v) {
							break
						}
					}
				}
			} else if strings.HasPrefix(line, "RECONNECTED=true") {
				reconnected.Store(true)
			} else if strings.HasPrefix(line, "TYPED_ERR=true") {
				gotTypedErr.Store(true)
			} else if strings.HasPrefix(line, "RESULT_ERR=") {
				errTextMu.Lock()
				errText = strings.TrimPrefix(line, "RESULT_ERR=")
				errTextMu.Unlock()
			}
		}
	}()

	waitDone := make(chan error, 1)
	go func() {
		waitDone <- cmd.Wait()
	}()

	// Watchdog: poll child VmRSS and enforce timeout so unpatched baseline
	// cannot OOM-freeze the host.
	timeout := time.NewTimer(45 * time.Second)
	defer timeout.Stop()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()

	var exitErr error
loop:
	for {
		select {
		case exitErr = <-waitDone:
			break loop
		case <-timeout.C:
			_ = cmd.Process.Kill()
			exitErr = <-waitDone
			if exitErr == nil {
				exitErr = errors.New("child timed out")
			}
			break loop
		case <-ticker.C:
			rss := readProcVmRSS(cmd.Process.Pid)
			for {
				old := peakRSS.Load()
				if rss <= old || peakRSS.CompareAndSwap(old, rss) {
					break
				}
			}
			if rss > hostileChildRSSWatchdogBytes {
				killedByWatch.Store(true)
				_ = cmd.Process.Kill()
				exitErr = <-waitDone
				break loop
			}
		}
	}

	<-scanDone
	outMu.Lock()
	raw := outBuf.String()
	outMu.Unlock()
	errTextMu.Lock()
	et := errText
	errTextMu.Unlock()

	return hostileSubprocessResult{
		PeakHeapGrowth: peakHeap.Load(),
		PeakRSS:        peakRSS.Load(),
		KilledByWatch:  killedByWatch.Load(),
		ExitErr:        exitErr,
		Reconnected:    reconnected.Load(),
		GotTypedErr:    gotTypedErr.Load(),
		ErrText:        et,
		RawOutput:      raw,
	}
}

func startHostileGatewayServer(t *testing.T, mode string) *httptest.Server {
	t.Helper()
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	var connNum atomic.Int32
	var srvURL atomic.Value

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()

		n := connNum.Add(1)
		wsURL := strings.Replace(srvURL.Load().(string), "http://", "ws://", 1)

		// 1. Send Op 10 Hello
		if err := conn.WriteJSON(map[string]any{
			"op": 10,
			"d":  map[string]any{"heartbeat_interval": 45000},
		}); err != nil {
			return
		}

		// 2. Read Identify (op 2) or Resume (op 6)
		_, raw, err := conn.ReadMessage()
		if err != nil {
			return
		}
		var env struct {
			Op int `json:"op"`
		}
		_ = json.Unmarshal(raw, &env)

		if n == 1 {
			// Send READY
			ready := map[string]any{
				"op": 0,
				"s":  1,
				"t":  "READY",
				"d": map[string]any{
					"v":                  10,
					"session_id":         "sess-hostile-1",
					"resume_gateway_url": wsURL,
					"user":               map[string]any{"id": "1000", "username": "bot"},
					"guilds":             []any{},
				},
			}
			if err := conn.WriteJSON(ready); err != nil {
				return
			}

			switch mode {
			case "gateway_1gib":
				// Stream a 1 GiB uncompressed text frame in 1 MiB chunks.
				wc, err := conn.NextWriter(websocket.TextMessage)
				if err != nil {
					return
				}
				_, _ = wc.Write([]byte(`{"op":0,"s":2,"t":"MESSAGE_CREATE","d":{"id":"1","channel_id":"2","content":"`))
				chunk := bytes.Repeat([]byte{'a'}, 1<<20)
				for i := 0; i < 1024; i++ {
					if _, err := wc.Write(chunk); err != nil {
						_ = wc.Close()
						return
					}
				}
				_, _ = wc.Write([]byte(`"}}`))
				_ = wc.Close()
			case "gateway_zlib_10gb":
				bomb := getZlibBomb10GiB()
				if err := conn.WriteMessage(websocket.BinaryMessage, bomb); err != nil {
					return
				}
			}
			// Keep reading until client disconnects.
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					return
				}
			}
		}

		// Connection 2+: verify reconnect & resume works normally!
		if env.Op == 6 {
			_ = conn.WriteJSON(map[string]any{"op": 0, "s": 2, "t": "RESUMED", "d": map[string]any{}})
		} else {
			_ = conn.WriteJSON(map[string]any{
				"op": 0, "s": 1, "t": "READY",
				"d": map[string]any{
					"v":                  10,
					"session_id":         "sess-hostile-2",
					"resume_gateway_url": wsURL,
					"user":               map[string]any{"id": "1000", "username": "bot"},
					"guilds":             []any{},
				},
			})
		}
		_ = conn.WriteJSON(map[string]any{
			"op": 0, "s": 3, "t": "MESSAGE_CREATE",
			"d": map[string]any{"id": "99", "channel_id": "2", "content": "recovered"},
		})
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}))
	srvURL.Store(srv.URL)
	return srv
}

func startHostileVoiceServers(t *testing.T) (gwSrv *httptest.Server, voiceSrv *httptest.Server, cleanup func()) {
	t.Helper()

	// Fake UDP server answering Discord's 74-byte IP discovery packet.
	udpConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatalf("listen UDP: %v", err)
	}
	udpPort := udpConn.LocalAddr().(*net.UDPAddr).Port
	go func() {
		buf := make([]byte, 2048)
		for {
			n, addr, err := udpConn.ReadFromUDP(buf)
			if err != nil {
				return
			}
			if n >= 74 && binary.BigEndian.Uint16(buf[0:2]) == 1 {
				resp := make([]byte, 74)
				binary.BigEndian.PutUint16(resp[0:2], 2)  // response
				binary.BigEndian.PutUint16(resp[2:4], 70) // length
				copy(resp[4:8], buf[4:8])                 // SSRC
				copy(resp[8:72], "127.0.0.1")
				binary.BigEndian.PutUint16(resp[72:74], uint16(addr.Port))
				_, _ = udpConn.WriteToUDP(resp, addr)
			}
		}
	}()

	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	var voiceConnNum atomic.Int32
	voiceSrv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		n := voiceConnNum.Add(1)

		// Read Op 0 Identify (or Op 7 Resume)
		_, raw, err := conn.ReadMessage()
		if err != nil {
			return
		}
		var env struct {
			Op int `json:"op"`
		}
		_ = json.Unmarshal(raw, &env)

		// Send Op 8 Hello
		_ = conn.WriteJSON(map[string]any{
			"op": 8,
			"d":  map[string]any{"heartbeat_interval": 45000},
		})

		if n > 1 && env.Op == 7 {
			_ = conn.WriteJSON(map[string]any{"op": 9, "d": nil})
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					return
				}
			}
		}

		// Send Op 2 Ready
		_ = conn.WriteJSON(map[string]any{
			"op": 2,
			"d": map[string]any{
				"ssrc":  12345,
				"ip":    "127.0.0.1",
				"port":  udpPort,
				"modes": []string{voiceModeAES256GCMRTPSize},
			},
		})

		// Read Op 1 Select Protocol
		for {
			_, msg, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var opEnv struct {
				Op int `json:"op"`
			}
			_ = json.Unmarshal(msg, &opEnv)
			if opEnv.Op == 1 {
				break
			}
		}

		// Send Op 4 Session Description
		key := make([]int, 32)
		for i := range key {
			key[i] = i + 1
		}
		_ = conn.WriteJSON(map[string]any{
			"op": 4,
			"d": map[string]any{
				"mode":       voiceModeAES256GCMRTPSize,
				"secret_key": key,
			},
		})

		// Give ChannelVoiceJoin a moment to mark Ready=true, then stream 1 GiB frame.
		time.Sleep(50 * time.Millisecond)
		wc, err := conn.NextWriter(websocket.TextMessage)
		if err != nil {
			return
		}
		_, _ = wc.Write([]byte(`{"op":5,"d":{"user_id":"1","ssrc":1,"speaking":1,"pad":"`))
		chunk := bytes.Repeat([]byte{'v'}, 1<<20)
		for i := 0; i < 1024; i++ {
			if _, err := wc.Write(chunk); err != nil {
				_ = wc.Close()
				return
			}
		}
		_, _ = wc.Write([]byte(`"}}`))
		_ = wc.Close()
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}))

	voiceEndpoint := strings.TrimPrefix(voiceSrv.URL, "https://")
	gwSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()

		_ = conn.WriteJSON(map[string]any{"op": 10, "d": map[string]any{"heartbeat_interval": 45000}})
		_, _, err = conn.ReadMessage() // Identify
		if err != nil {
			return
		}
		_ = conn.WriteJSON(map[string]any{
			"op": 0, "s": 1, "t": "READY",
			"d": map[string]any{
				"v":          10,
				"session_id": "gw-sess-voice",
				"user":       map[string]any{"id": "1000", "username": "bot"},
				"guilds":     []any{},
			},
		})

		// Wait for Op 4 Voice State Update, reply with VOICE_STATE_UPDATE + VOICE_SERVER_UPDATE
		for {
			_, raw, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var env struct {
				Op int `json:"op"`
			}
			_ = json.Unmarshal(raw, &env)
			if env.Op == 4 {
				_ = conn.WriteJSON(map[string]any{
					"op": 0, "s": 2, "t": "VOICE_STATE_UPDATE",
					"d": map[string]any{
						"guild_id":   "guild-1",
						"channel_id": "chan-1",
						"user_id":    "1000",
						"session_id": "voice-sess-1",
					},
				})
				_ = conn.WriteJSON(map[string]any{
					"op": 0, "s": 3, "t": "VOICE_SERVER_UPDATE",
					"d": map[string]any{
						"token":    "voice-token-1",
						"guild_id": "guild-1",
						"endpoint": voiceEndpoint,
					},
				})
			}
		}
	}))

	return gwSrv, voiceSrv, func() {
		gwSrv.Close()
		voiceSrv.Close()
		_ = udpConn.Close()
	}
}

func startHostileRESTServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"123","username":"`))
		chunk := bytes.Repeat([]byte{'r'}, 1<<20)
		// Stream 2 GiB total in 1 MiB chunks.
		for i := 0; i < 2048; i++ {
			if _, err := w.Write(chunk); err != nil {
				return
			}
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
		}
		_, _ = w.Write([]byte(`"}`))
	}))
}

func TestHostileInputSizeLimits(t *testing.T) {
	if os.Getenv(hostileCaseEnv) != "" {
		t.Skip("skipping parent test inside child subprocess")
	}

	// Default target cap for asserting <= cap + 10% (64 MiB default in PR 2;
	// on Step 0 baseline there is no cap so peak heap will grow unbounded).
	const expectedCapBytes int64 = 64 << 20
	maxAllowedGrowth := expectedCapBytes + expectedCapBytes/10

	t.Run("GatewayUncompressed1GiB", func(t *testing.T) {
		srv := startHostileGatewayServer(t, "gateway_1gib")
		defer srv.Close()
		wsURL := strings.Replace(srv.URL, "http://", "ws://", 1)

		res := runHostileSubprocess(t, "gateway_1gib", wsURL, "", expectedCapBytes)
		t.Logf("HOSTILE_RESULT case=gateway_1gib peak_heap_growth=%d peak_rss=%d killed_by_watchdog=%v reconnected=%v typed_err=%v err=%q exit=%v",
			res.PeakHeapGrowth, res.PeakRSS, res.KilledByWatch, res.Reconnected, res.GotTypedErr, res.ErrText, res.ExitErr)
		if res.KilledByWatch || res.ExitErr != nil || res.PeakHeapGrowth > maxAllowedGrowth || !res.Reconnected {
			t.Fatalf("gateway 1 GiB frame exceeded limit or failed recovery: peakHeap=%d (max %d) peakRSS=%d killed=%v reconnected=%v exit=%v\n%s",
				res.PeakHeapGrowth, maxAllowedGrowth, res.PeakRSS, res.KilledByWatch, res.Reconnected, res.ExitErr, res.RawOutput)
		}
	})

	t.Run("GatewayZlibBomb10GB", func(t *testing.T) {
		srv := startHostileGatewayServer(t, "gateway_zlib_10gb")
		defer srv.Close()
		wsURL := strings.Replace(srv.URL, "http://", "ws://", 1)

		res := runHostileSubprocess(t, "gateway_zlib_10gb", wsURL, "", expectedCapBytes)
		t.Logf("HOSTILE_RESULT case=gateway_zlib_10gb peak_heap_growth=%d peak_rss=%d killed_by_watchdog=%v reconnected=%v typed_err=%v err=%q exit=%v",
			res.PeakHeapGrowth, res.PeakRSS, res.KilledByWatch, res.Reconnected, res.GotTypedErr, res.ErrText, res.ExitErr)
		if res.KilledByWatch || res.ExitErr != nil || res.PeakHeapGrowth > maxAllowedGrowth || !res.Reconnected {
			t.Fatalf("gateway 10 GB zlib bomb exceeded limit or failed recovery: peakHeap=%d (max %d) peakRSS=%d killed=%v reconnected=%v exit=%v\n%s",
				res.PeakHeapGrowth, maxAllowedGrowth, res.PeakRSS, res.KilledByWatch, res.Reconnected, res.ExitErr, res.RawOutput)
		}
	})

	t.Run("VoiceWS1GiB", func(t *testing.T) {
		gwSrv, voiceSrv, cleanup := startHostileVoiceServers(t)
		defer cleanup()
		wsURL := strings.Replace(gwSrv.URL, "http://", "ws://", 1)

		res := runHostileSubprocess(t, "voice_1gib", wsURL, voiceSrv.URL, expectedCapBytes)
		t.Logf("HOSTILE_RESULT case=voice_1gib peak_heap_growth=%d peak_rss=%d killed_by_watchdog=%v reconnected=%v typed_err=%v err=%q exit=%v",
			res.PeakHeapGrowth, res.PeakRSS, res.KilledByWatch, res.Reconnected, res.GotTypedErr, res.ErrText, res.ExitErr)
		if res.KilledByWatch || res.ExitErr != nil || res.PeakHeapGrowth > maxAllowedGrowth {
			t.Fatalf("voice 1 GiB frame exceeded limit: peakHeap=%d (max %d) peakRSS=%d killed=%v exit=%v\n%s",
				res.PeakHeapGrowth, maxAllowedGrowth, res.PeakRSS, res.KilledByWatch, res.ExitErr, res.RawOutput)
		}
	})

	t.Run("RESTBody2GiB", func(t *testing.T) {
		srv := startHostileRESTServer(t)
		defer srv.Close()

		res := runHostileSubprocess(t, "rest_2gib", srv.URL, "", expectedCapBytes)
		t.Logf("HOSTILE_RESULT case=rest_2gib peak_heap_growth=%d peak_rss=%d killed_by_watchdog=%v typed_err=%v err=%q exit=%v",
			res.PeakHeapGrowth, res.PeakRSS, res.KilledByWatch, res.GotTypedErr, res.ErrText, res.ExitErr)
		if res.KilledByWatch || res.ExitErr != nil || res.PeakHeapGrowth > maxAllowedGrowth || !res.GotTypedErr {
			t.Fatalf("REST 2 GiB body exceeded limit or lacked error: peakHeap=%d (max %d) peakRSS=%d killed=%v typedErr=%v err=%q exit=%v\n%s",
				res.PeakHeapGrowth, maxAllowedGrowth, res.PeakRSS, res.KilledByWatch, res.GotTypedErr, res.ErrText, res.ExitErr, res.RawOutput)
		}
	})
}

func startHeapSampler() (stop func() int64) {
	runtime.GC()
	var base runtime.MemStats
	runtime.ReadMemStats(&base)
	baseAlloc := int64(base.HeapAlloc)

	var maxGrowth atomic.Int64
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()
		var ms runtime.MemStats
		for {
			runtime.ReadMemStats(&ms)
			growth := int64(ms.HeapAlloc) - baseAlloc
			if growth < 0 {
				growth = 0
			}
			if growth > maxGrowth.Load() {
				maxGrowth.Store(growth)
				fmt.Printf("PEAK_HEAP_GROWTH=%d\n", growth)
			}
			select {
			case <-done:
				return
			case <-ticker.C:
			}
		}
	}()

	return func() int64 {
		close(done)
		wg.Wait()
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		growth := int64(ms.HeapAlloc) - baseAlloc
		if growth > maxGrowth.Load() {
			maxGrowth.Store(growth)
		}
		fmt.Printf("PEAK_HEAP_GROWTH=%d\n", maxGrowth.Load())
		return maxGrowth.Load()
	}
}

func TestHostileInputChild(t *testing.T) {
	caseName := os.Getenv(hostileCaseEnv)
	if caseName == "" {
		t.Skip("helper subprocess test")
	}
	targetURL := os.Getenv(hostileURLEnv)

	switch caseName {
	case "gateway_1gib", "gateway_zlib_10gb":
		s, err := New("Bot test-token")
		if err != nil {
			t.Fatal(err)
		}
		s.LogLevel = -1
		s.gateway = targetURL
		s.gatewayStableAfter = time.Hour // flap delay applies if rapid drops, first drop is 1s
		s.ShouldReconnectOnError = true

		recovered := make(chan struct{}, 1)
		s.AddHandler(func(_ *Session, m *MessageCreate) {
			if m.Content == "recovered" {
				select {
				case recovered <- struct{}{}:
				default:
				}
			}
		})

		stopSampler := startHeapSampler()
		if err := s.Open(); err != nil {
			stopSampler()
			fmt.Printf("RESULT_ERR=%v\n", err)
			t.Fatalf("Open() failed: %v", err)
		}
		defer s.Close()

		select {
		case <-recovered:
			fmt.Println("RECONNECTED=true")
		case <-time.After(15 * time.Second):
			fmt.Println("RECONNECTED=false")
		}
		stopSampler()

	case "voice_1gib":
		s, err := New("Bot test-token")
		if err != nil {
			t.Fatal(err)
		}
		s.LogLevel = -1
		s.gateway = targetURL
		s.Dialer = &websocket.Dialer{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		}

		stopSampler := startHeapSampler()
		if err := s.Open(); err != nil {
			stopSampler()
			fmt.Printf("RESULT_ERR=%v\n", err)
			t.Fatalf("Open() failed: %v", err)
		}
		defer s.Close()

		vc, err := s.ChannelVoiceJoin("guild-1", "chan-1", false, false)
		if err != nil {
			stopSampler()
			fmt.Printf("RESULT_ERR=%v\n", err)
			t.Fatalf("ChannelVoiceJoin() failed: %v", err)
		}
		defer vc.Close()

		// Wait for the hostile 1 GiB voice frame to be received or rejected.
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			vc.RLock()
			conn := vc.wsConn
			vc.RUnlock()
			if conn == nil {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		stopSampler()

	case "rest_2gib":
		s, err := New("Bot test-token")
		if err != nil {
			t.Fatal(err)
		}
		s.LogLevel = -1
		s.MaxRestRetries = 0
		s.Client = &http.Client{
			Timeout: 30 * time.Second,
			Transport: &loopbackRewriteTransport{
				serverURL:   targetURL,
				allowedHost: map[string]bool{"discord.com": true},
			},
		}

		stopSampler := startHeapSampler()
		_, err = s.User("123")
		stopSampler()
		if err != nil {
			fmt.Printf("RESULT_ERR=%v\n", err)
		}
		// In Step 0 baseline, err is either ErrJSONUnmarshal (after reading 2 GiB!) or nil.
		// After PR 2, err will wrap ErrResponseTooLarge and we check errors.Is there.
		fmt.Println("TYPED_ERR=false")
	}
}
