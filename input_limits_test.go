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
	"math"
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
	for repeats > 0 && bw.nbits != 0 && (bw.nbits != 1 || bw.acc != 0) {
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
	var s2 uint64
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
	defer func() { _ = zr.Close() }()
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

func readProcVMRSS(pid int) int64 {
	f, err := os.Open(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return 0
	}
	defer func() { _ = f.Close() }()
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
	defer func() { _ = pr.Close() }()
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
			rss := readProcVMRSS(cmd.Process.Pid)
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
		defer func() { _ = conn.Close() }()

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
		defer func() { _ = conn.Close() }()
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
			_ = conn.WriteJSON(map[string]any{
				"op": 5,
				"d": map[string]any{
					"user_id":  "recovered-voice",
					"ssrc":     42,
					"speaking": 1,
				},
			})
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
		defer func() { _ = conn.Close() }()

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
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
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

	// Assert <= configured cap + 10% for every hostile input target.
	const expectedGatewayCapBytes = DefaultMaxGatewayMessageBytes
	const expectedInflateCapBytes = DefaultMaxGatewayInflateBytes
	const expectedVoiceCapBytes = DefaultMaxVoiceMessageBytes
	const expectedRESTCapBytes = DefaultMaxRESTResponseBytes

	maxAllowed := func(capBytes int64) int64 {
		return capBytes + capBytes/10
	}

	t.Run("GatewayUncompressed1GiB", func(t *testing.T) {
		srv := startHostileGatewayServer(t, "gateway_1gib")
		defer srv.Close()
		wsURL := strings.Replace(srv.URL, "http://", "ws://", 1)

		maxAllowedGrowth := maxAllowed(expectedGatewayCapBytes)
		res := runHostileSubprocess(t, "gateway_1gib", wsURL, "", expectedGatewayCapBytes)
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

		maxAllowedGrowth := maxAllowed(expectedInflateCapBytes)
		res := runHostileSubprocess(t, "gateway_zlib_10gb", wsURL, "", expectedInflateCapBytes)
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

		maxAllowedGrowth := maxAllowed(expectedVoiceCapBytes)
		res := runHostileSubprocess(t, "voice_1gib", wsURL, voiceSrv.URL, expectedVoiceCapBytes)
		t.Logf("HOSTILE_RESULT case=voice_1gib peak_heap_growth=%d peak_rss=%d killed_by_watchdog=%v reconnected=%v typed_err=%v err=%q exit=%v",
			res.PeakHeapGrowth, res.PeakRSS, res.KilledByWatch, res.Reconnected, res.GotTypedErr, res.ErrText, res.ExitErr)
		if res.KilledByWatch || res.ExitErr != nil || res.PeakHeapGrowth > maxAllowedGrowth || !res.Reconnected {
			t.Fatalf("voice 1 GiB frame exceeded limit or failed recovery: peakHeap=%d (max %d) peakRSS=%d killed=%v reconnected=%v exit=%v\n%s",
				res.PeakHeapGrowth, maxAllowedGrowth, res.PeakRSS, res.KilledByWatch, res.Reconnected, res.ExitErr, res.RawOutput)
		}
	})

	t.Run("RESTBody2GiB", func(t *testing.T) {
		srv := startHostileRESTServer(t)
		defer srv.Close()

		maxAllowedGrowth := maxAllowed(expectedRESTCapBytes)
		res := runHostileSubprocess(t, "rest_2gib", srv.URL, "", expectedRESTCapBytes)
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
		defer func() { _ = s.Close() }()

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
		defer func() { _ = s.Close() }()

		vc, err := s.ChannelVoiceJoin("guild-1", "chan-1", false, false)
		if err != nil {
			stopSampler()
			fmt.Printf("RESULT_ERR=%v\n", err)
			t.Fatalf("ChannelVoiceJoin() failed: %v", err)
		}
		defer vc.Close()

		resumedEvent := make(chan struct{}, 1)
		vc.AddHandler(func(_ *VoiceConnection, vs *VoiceSpeakingUpdate) {
			if vs != nil && vs.UserID == "recovered-voice" {
				select {
				case resumedEvent <- struct{}{}:
				default:
				}
			}
		})

		// Wait for the hostile 1 GiB voice frame to drop the original socket,
		// finish Op 9 resume, and deliver the post-resume speaking event.
		select {
		case <-resumedEvent:
			fmt.Println("RECONNECTED=true")
		case <-time.After(15 * time.Second):
			fmt.Println("RECONNECTED=false")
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
		var tooLarge *PayloadTooLargeError
		if errors.Is(err, ErrPayloadTooLarge) && errors.As(err, &tooLarge) && tooLarge.Scope == "rest" {
			fmt.Println("TYPED_ERR=true")
		} else {
			fmt.Println("TYPED_ERR=false")
		}
	}
}

func TestPayloadTooLargeErrorBehavior(t *testing.T) {
	base := &PayloadTooLargeError{Scope: "rest", Limit: 1024}
	if !errors.Is(base, ErrPayloadTooLarge) {
		t.Fatal("errors.Is(base, ErrPayloadTooLarge) = false, want true")
	}
	if got := base.Unwrap(); got != ErrPayloadTooLarge {
		t.Fatalf("Unwrap() = %v, want ErrPayloadTooLarge", got)
	}
	if !strings.Contains(base.Error(), "rest") || !strings.Contains(base.Error(), "1024") {
		t.Fatalf("unexpected Error(): %q", base.Error())
	}

	wrapped := &PayloadTooLargeError{Scope: "gateway", Limit: 4096, Err: websocket.ErrReadLimit}
	if !errors.Is(wrapped, ErrPayloadTooLarge) {
		t.Fatal("errors.Is(wrapped, ErrPayloadTooLarge) = false, want true")
	}
	if !errors.Is(wrapped, websocket.ErrReadLimit) {
		t.Fatal("errors.Is(wrapped, websocket.ErrReadLimit) = false, want true")
	}
	var target *PayloadTooLargeError
	if !errors.As(fmt.Errorf("outer: %w", wrapped), &target) || target.Scope != "gateway" || target.Limit != 4096 {
		t.Fatalf("errors.As failed: %#v", target)
	}
}

func TestReadLimitedBoundaries(t *testing.T) {
	limits := []int64{
		16,
		limitedReadFastPathBytes - 1,
		limitedReadFastPathBytes,
		limitedReadFastPathBytes + 1,
		256 << 10,
	}

	for _, limit := range limits {
		t.Run(fmt.Sprintf("limit_%d", limit), func(t *testing.T) {
			exact := bytes.Repeat([]byte{'a'}, int(limit))
			over := bytes.Repeat([]byte{'b'}, int(limit)+1)

			got, err := readLimited(bytes.NewReader(exact), limit, "rest", -1)
			if err != nil {
				t.Fatalf("readLimited(exact=%d) error = %v", limit, err)
			}
			if !bytes.Equal(got, exact) {
				t.Fatalf("readLimited(exact=%d) returned %d bytes", limit, len(got))
			}

			if _, err := readLimited(bytes.NewReader(over), limit, "rest", -1); !errors.Is(err, ErrPayloadTooLarge) {
				t.Fatalf("readLimited(over=%d) error = %v, want ErrPayloadTooLarge", limit+1, err)
			}

			var buf bytes.Buffer
			gotPooled, _, err := readPooledOrLimited(bytes.NewReader(exact), &buf, maxPooledGatewayReadBuffer, limit, "gateway")
			if err != nil {
				t.Fatalf("readPooledOrLimited(exact=%d) error = %v", limit, err)
			}
			if !bytes.Equal(gotPooled, exact) {
				t.Fatalf("readPooledOrLimited(exact=%d) returned %d bytes", limit, len(gotPooled))
			}

			if _, _, err := readPooledOrLimited(bytes.NewReader(over), &buf, maxPooledGatewayReadBuffer, limit, "gateway"); !errors.Is(err, ErrPayloadTooLarge) {
				t.Fatalf("readPooledOrLimited(over=%d) error = %v, want ErrPayloadTooLarge", limit+1, err)
			}
		})
	}

	// Exact poolCap payload in a poolCap-sized buffer must not grow the buffer past poolCap.
	t.Run("ExactPoolCapDoesNotGrowBuffer", func(t *testing.T) {
		exact := bytes.Repeat([]byte{'e'}, maxPooledGatewayReadBuffer)
		buf := bytes.NewBuffer(make([]byte, 0, maxPooledGatewayReadBuffer))
		got, usedBuf, err := readPooledOrLimited(bytes.NewReader(exact), buf, maxPooledGatewayReadBuffer, DefaultMaxGatewayMessageBytes, "gateway")
		if err != nil {
			t.Fatalf("readPooledOrLimited(exact poolCap) error = %v", err)
		}
		if !usedBuf {
			t.Fatal("readPooledOrLimited(exact poolCap) spilled instead of keeping pooled buffer")
		}
		if buf.Cap() > maxPooledGatewayReadBuffer {
			t.Fatalf("buf.Cap() = %d, grew past maxPooledGatewayReadBuffer (%d)", buf.Cap(), maxPooledGatewayReadBuffer)
		}
		if !bytes.Equal(got, exact) {
			t.Fatalf("readPooledOrLimited(exact poolCap) len = %d, want %d", len(got), len(exact))
		}
	})

	// Unlimited (-1) and math.MaxInt64 must never overflow or fail.
	payload := bytes.Repeat([]byte{'z'}, 128<<10)
	for _, limit := range []int64{-1, math.MaxInt64} {
		got, err := readLimited(bytes.NewReader(payload), limit, "rest", -1)
		if err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("readLimited(limit=%d) err=%v len=%d", limit, err, len(got))
		}
		var buf bytes.Buffer
		gotPooled, _, err := readPooledOrLimited(bytes.NewReader(payload), &buf, maxPooledGatewayReadBuffer, limit, "gateway")
		if err != nil || !bytes.Equal(gotPooled, payload) {
			t.Fatalf("readPooledOrLimited(limit=%d) err=%v len=%d", limit, err, len(gotPooled))
		}
	}
}

func TestReadLimitedDeterministicAllocCeiling(t *testing.T) {
	// Deterministic cumulative allocation bound (immune to GC timing): rejecting
	// a 100 MiB stream under a 16 MiB cap must allocate at most cap + 10% total bytes.
	const limit int64 = 16 << 20
	maxAllowed := uint64(limit + limit/10)
	src := io.LimitReader(readerFunc(func(p []byte) (int, error) {
		for i := range p {
			p[i] = 'x'
		}
		return len(p), nil
	}), 100<<20)

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := readLimited(src, limit, "rest", -1)
	runtime.ReadMemStats(&after)

	if !errors.Is(err, ErrPayloadTooLarge) {
		t.Fatalf("readLimited() error = %v, want ErrPayloadTooLarge", err)
	}
	allocated := after.TotalAlloc - before.TotalAlloc
	if allocated > maxAllowed {
		t.Fatalf("cumulative TotalAlloc = %d bytes, exceeds cap+10%% (%d bytes)", allocated, maxAllowed)
	}
}

func TestRESTResponseSizeLimits(t *testing.T) {
	t.Run("ContentLengthFastReject", func(t *testing.T) {
		var bodyRead atomic.Bool
		s, err := New("Bot test-token")
		if err != nil {
			t.Fatal(err)
		}
		s.MaxRestRetries = 0
		s.MaxRESTResponseBytes = 1024
		s.Client = &http.Client{
			Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode:    http.StatusOK,
					Status:        "200 OK",
					Header:        http.Header{"Content-Type": {"application/json"}},
					ContentLength: 2048,
					Body: io.NopCloser(readerFunc(func(_ []byte) (int, error) {
						bodyRead.Store(true)
						return 0, io.EOF
					})),
					Request: r,
				}, nil
			}),
		}

		_, err = s.User("123")
		var tooLarge *PayloadTooLargeError
		if !errors.Is(err, ErrPayloadTooLarge) || !errors.As(err, &tooLarge) || tooLarge.Scope != "rest" || tooLarge.Limit != 1024 {
			t.Fatalf("User() error = %v, want PayloadTooLargeError(rest, 1024)", err)
		}
		if bodyRead.Load() {
			t.Fatal("response body was read despite ContentLength exceeding limit")
		}
	})

	t.Run("ChunkedBoundaryAndOptions", func(t *testing.T) {
		exactBody := `{"id":"123","username":"` + strings.Repeat("a", 200) + `"}`
		overBody := `{"id":"123","username":"` + strings.Repeat("b", 201) + `"}`
		var sendOver atomic.Bool
		var status500 atomic.Bool
		var attempts atomic.Int32

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			attempts.Add(1)
			w.Header().Set("Content-Type", "application/json")
			if status500.Load() {
				w.WriteHeader(http.StatusInternalServerError)
			} else {
				w.WriteHeader(http.StatusOK)
			}
			// Flush first to force chunked transfer encoding (ContentLength == -1).
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			if sendOver.Load() {
				_, _ = io.WriteString(w, overBody)
			} else {
				_, _ = io.WriteString(w, exactBody)
			}
		}))
		defer srv.Close()

		s, err := New("Bot test-token")
		if err != nil {
			t.Fatal(err)
		}
		s.MaxRestRetries = 3
		s.MaxRESTResponseBytes = int64(len(exactBody))
		s.Client = &http.Client{
			Transport: &loopbackRewriteTransport{
				serverURL:   srv.URL,
				allowedHost: map[string]bool{"discord.com": true},
			},
		}

		// Exact limit succeeds.
		u, err := s.User("123")
		if err != nil || u.ID != "123" {
			t.Fatalf("User(exact) = %v, %v; want success", u, err)
		}

		// limit + 1 fails with typed ErrPayloadTooLarge.
		sendOver.Store(true)
		if _, err := s.User("123"); !errors.Is(err, ErrPayloadTooLarge) {
			t.Fatalf("User(over) error = %v, want ErrPayloadTooLarge", err)
		}

		// WithMaxResponseBytes(-1) disables limit for this request.
		u, err = s.User("123", WithMaxResponseBytes(-1))
		if err != nil || u.ID != "123" {
			t.Fatalf("User(WithMaxResponseBytes(-1)) = %v, %v; want success", u, err)
		}

		// WithMaxResponseBytes(0) uses DefaultMaxRESTResponseBytes (64 MiB).
		u, err = s.User("123", WithMaxResponseBytes(0))
		if err != nil || u.ID != "123" {
			t.Fatalf("User(WithMaxResponseBytes(0)) = %v, %v; want success", u, err)
		}

		// WithMaxResponseBytes(32) enforces tighter per-request cap even when session is unlimited.
		s.MaxRESTResponseBytes = -1
		if _, err := s.User("123", WithMaxResponseBytes(32)); !errors.Is(err, ErrPayloadTooLarge) {
			t.Fatalf("User(WithMaxResponseBytes(32)) error = %v, want ErrPayloadTooLarge", err)
		}

		// Session unlimited (-1) allows overBody without option.
		u, err = s.User("123")
		if err != nil || u.ID != "123" {
			t.Fatalf("User(session unlimited) = %v, %v; want success", u, err)
		}

		// Oversized HTTP 500 must fail on attempt 1 without retrying.
		s.MaxRESTResponseBytes = int64(len(exactBody))
		status500.Store(true)
		attempts.Store(0)
		if _, err := s.User("123"); !errors.Is(err, ErrPayloadTooLarge) {
			t.Fatalf("User(oversized 500) error = %v, want ErrPayloadTooLarge", err)
		}
		if got := attempts.Load(); got != 1 {
			t.Fatalf("oversized 500 attempts = %d, want 1 (no retries)", got)
		}
	})
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

func TestGatewayStartupSizeLimits(t *testing.T) {
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}

	cases := []struct {
		name      string
		stage     string // "hello" or "ready"
		binary    bool
		wantScope string
	}{
		{"OversizedHelloText", "hello", false, "gateway"},
		{"OversizedHelloZlib", "hello", true, "gateway inflate"},
		{"OversizedReadyText", "ready", false, "gateway"},
		{"OversizedReadyZlib", "ready", true, "gateway inflate"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			const capBytes int64 = 4096
			bigPayload := []byte(`{"op":10,"d":{"heartbeat_interval":45000,"pad":"` + strings.Repeat("x", 8192) + `"}}`)
			if tc.stage == "ready" {
				bigPayload = []byte(`{"op":0,"s":1,"t":"READY","d":{"v":10,"session_id":"s","user":{"id":"1","username":"` + strings.Repeat("y", 8192) + `"},"guilds":[]}}`)
			}

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := upgrader.Upgrade(w, r, nil)
				if err != nil {
					return
				}
				defer func() { _ = conn.Close() }()

				if tc.stage == "hello" {
					if tc.binary {
						_ = conn.WriteMessage(websocket.BinaryMessage, compressedGatewayPayload(t, bigPayload))
					} else {
						_ = conn.WriteMessage(websocket.TextMessage, bigPayload)
					}
					_, _, _ = conn.ReadMessage()
					return
				}

				_ = conn.WriteJSON(map[string]any{"op": 10, "d": map[string]any{"heartbeat_interval": 45000}})
				if _, _, err := conn.ReadMessage(); err != nil {
					return
				}
				if tc.binary {
					_ = conn.WriteMessage(websocket.BinaryMessage, compressedGatewayPayload(t, bigPayload))
				} else {
					_ = conn.WriteMessage(websocket.TextMessage, bigPayload)
				}
				_, _, _ = conn.ReadMessage()
			}))
			defer srv.Close()

			s, err := New("Bot test-token")
			if err != nil {
				t.Fatal(err)
			}
			s.LogLevel = -1
			s.gateway = strings.Replace(srv.URL, "http://", "ws://", 1)
			s.MaxGatewayMessageBytes = capBytes
			s.MaxGatewayInflateBytes = capBytes

			err = s.Open()
			var tooLarge *PayloadTooLargeError
			if !errors.Is(err, ErrPayloadTooLarge) || !errors.As(err, &tooLarge) || tooLarge.Scope != tc.wantScope || tooLarge.Limit != capBytes {
				t.Fatalf("Open() error = %v, want PayloadTooLargeError(%q, %d)", err, tc.wantScope, capBytes)
			}

			// Verify -1 disables the limit and lets the exact same oversized READY succeed.
			if tc.stage == "ready" {
				s2, err := New("Bot test-token")
				if err != nil {
					t.Fatal(err)
				}
				s2.LogLevel = -1
				s2.gateway = strings.Replace(srv.URL, "http://", "ws://", 1)
				s2.MaxGatewayMessageBytes = -1
				s2.MaxGatewayInflateBytes = -1
				if err := s2.Open(); err != nil {
					t.Fatalf("Open() with -1 unlimited failed: %v", err)
				}
				_ = s2.Close()
			}
		})
	}
}

func TestGatewayListenOversizedReconnectAndAntiSpin(t *testing.T) {
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}

	t.Run("CloseCode1009NoTerminalDisconnectAndFlapBackoff", func(t *testing.T) {
		var connCount atomic.Int32
		var observedCloseCode atomic.Int32
		var srvURL atomic.Value

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer func() { _ = conn.Close() }()
			n := connCount.Add(1)
			wsURL := strings.Replace(srvURL.Load().(string), "http://", "ws://", 1)

			_ = conn.WriteJSON(map[string]any{"op": 10, "d": map[string]any{"heartbeat_interval": 45000}})
			_, raw, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var env struct {
				Op int `json:"op"`
			}
			_ = json.Unmarshal(raw, &env)
			if env.Op == 6 {
				_ = conn.WriteJSON(map[string]any{"op": 0, "s": int(n), "t": "RESUMED", "d": map[string]any{}})
			} else {
				_ = conn.WriteJSON(map[string]any{
					"op": 0, "s": 1, "t": "READY",
					"d": map[string]any{
						"v":                  10,
						"session_id":         "sess-spin",
						"resume_gateway_url": wsURL,
						"user":               map[string]any{"id": "1000", "username": "bot"},
						"guilds":             []any{},
					},
				})
			}

			if n <= 2 {
				// Send a zlib bomb exceeding the 4 KiB inflate cap (compressed < 4 KiB).
				bomb := buildZlibBomb(32 << 10)
				_ = conn.WriteMessage(websocket.BinaryMessage, bomb)
				_, _, rerr := conn.ReadMessage()
				var ce *websocket.CloseError
				if errors.As(rerr, &ce) {
					observedCloseCode.CompareAndSwap(0, int32(ce.Code))
				}
				return
			}

			// Connection 3: send a valid compressed message to verify pooled zlib reader recovers cleanly.
			validCompressed := compressedGatewayPayload(t, []byte(`{"op":0,"s":10,"t":"MESSAGE_CREATE","d":{"id":"10","channel_id":"2","content":"after-bomb-zlib"}}`))
			_ = conn.WriteMessage(websocket.BinaryMessage, validCompressed)
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					return
				}
			}
		}))
		srvURL.Store(srv.URL)
		defer srv.Close()

		s, err := New("Bot test-token")
		if err != nil {
			t.Fatal(err)
		}
		s.LogLevel = -1
		s.gateway = strings.Replace(srv.URL, "http://", "ws://", 1)
		s.MaxGatewayMessageBytes = 4096
		s.MaxGatewayInflateBytes = 4096
		s.ShouldReconnectOnError = true
		s.gatewayStableAfter = time.Hour

		var terminalFired atomic.Bool
		s.AddHandler(func(_ *Session, _ *TerminalDisconnect) {
			terminalFired.Store(true)
		})
		recoveredCh := make(chan string, 1)
		s.AddHandler(func(_ *Session, m *MessageCreate) {
			select {
			case recoveredCh <- m.Content:
			default:
			}
		})

		if err := s.Open(); err != nil {
			t.Fatalf("Open() failed: %v", err)
		}
		defer func() { _ = s.Close() }()

		select {
		case content := <-recoveredCh:
			if content != "after-bomb-zlib" {
				t.Fatalf("recovered message = %q, want after-bomb-zlib", content)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("timed out waiting for recovery after 2 oversized frames (conns=%d)", connCount.Load())
		}

		if got := observedCloseCode.Load(); got != websocket.CloseMessageTooBig {
			t.Fatalf("server observed close code = %d, want %d (CloseMessageTooBig)", got, websocket.CloseMessageTooBig)
		}
		if terminalFired.Load() {
			t.Fatal("TerminalDisconnect fired on ErrPayloadTooLarge, want no TerminalDisconnect")
		}
		s.RLock()
		flapDelay := s.gatewayFlapDelay
		s.RUnlock()
		if flapDelay < 2*minGatewayFlapDelay {
			t.Fatalf("gatewayFlapDelay = %v after 2 rapid oversized drops, want >= %v", flapDelay, 2*minGatewayFlapDelay)
		}
	})

	t.Run("NoReconnectWhenDisabled", func(t *testing.T) {
		var connCount atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer func() { _ = conn.Close() }()
			connCount.Add(1)
			_ = conn.WriteJSON(map[string]any{"op": 10, "d": map[string]any{"heartbeat_interval": 45000}})
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
			_ = conn.WriteJSON(map[string]any{
				"op": 0, "s": 1, "t": "READY",
				"d": map[string]any{"v": 10, "session_id": "s", "user": map[string]any{"id": "1", "username": "b"}, "guilds": []any{}},
			})
			_ = conn.WriteMessage(websocket.TextMessage, bytes.Repeat([]byte{'a'}, 8192))
			_, _, _ = conn.ReadMessage()
		}))
		defer srv.Close()

		s, err := New("Bot test-token")
		if err != nil {
			t.Fatal(err)
		}
		s.LogLevel = -1
		s.gateway = strings.Replace(srv.URL, "http://", "ws://", 1)
		s.MaxGatewayMessageBytes = 4096
		s.ShouldReconnectOnError = false

		disconnected := make(chan struct{}, 1)
		var terminalFired atomic.Bool
		s.AddHandler(func(_ *Session, _ *Disconnect) {
			select {
			case disconnected <- struct{}{}:
			default:
			}
		})
		s.AddHandler(func(_ *Session, _ *TerminalDisconnect) {
			terminalFired.Store(true)
		})

		if err := s.Open(); err != nil {
			t.Fatalf("Open() failed: %v", err)
		}
		defer func() { _ = s.Close() }()

		select {
		case <-disconnected:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for Disconnect")
		}
		time.Sleep(150 * time.Millisecond)
		if got := connCount.Load(); got != 1 {
			t.Fatalf("connCount = %d, want 1 when ShouldReconnectOnError=false", got)
		}
		if terminalFired.Load() {
			t.Fatal("TerminalDisconnect fired on ErrPayloadTooLarge")
		}
	})
}

func TestVoiceSizeLimitsAndResume(t *testing.T) {
	t.Run("MaxMessageBytesPrecedence", func(t *testing.T) {
		s, err := New("Bot test-token")
		if err != nil {
			t.Fatal(err)
		}
		vc := &VoiceConnection{session: s}
		if got := vc.maxMessageBytes(); got != DefaultMaxVoiceMessageBytes {
			t.Fatalf("default = %d, want %d", got, DefaultMaxVoiceMessageBytes)
		}
		s.MaxVoiceMessageBytes = 8192
		if got := vc.maxMessageBytes(); got != 8192 {
			t.Fatalf("session override = %d, want 8192", got)
		}
		vc.MaxMessageBytes = 4096
		if got := vc.maxMessageBytes(); got != 4096 {
			t.Fatalf("voice override = %d, want 4096", got)
		}
		vc.MaxMessageBytes = -1
		if got := vc.maxMessageBytes(); got != -1 {
			t.Fatalf("voice unlimited = %d, want -1", got)
		}
		vc.MaxMessageBytes = 0
		s.MaxVoiceMessageBytes = -1
		if got := vc.maxMessageBytes(); got != -1 {
			t.Fatalf("session unlimited fallback = %d, want -1", got)
		}
	})

	t.Run("ResumeRejectsOversizedFrame", func(t *testing.T) {
		upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
		voiceSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer func() { _ = conn.Close() }()
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
			_ = conn.WriteMessage(websocket.TextMessage, bytes.Repeat([]byte{'v'}, 8192))
			_, _, _ = conn.ReadMessage()
		}))
		defer voiceSrv.Close()

		s, err := New("Bot test-token")
		if err != nil {
			t.Fatal(err)
		}
		s.LogLevel = -1
		s.MaxVoiceMessageBytes = 4096
		s.Dialer = &websocket.Dialer{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		}

		vc := &VoiceConnection{
			session:   s,
			GuildID:   "g1",
			sessionID: "vs1",
			token:     "tok1",
			endpoint:  strings.TrimPrefix(voiceSrv.URL, "https://"),
			close:     make(chan struct{}),
		}
		err = vc.resumeVoice()
		var tooLarge *PayloadTooLargeError
		if !errors.Is(err, ErrPayloadTooLarge) || !errors.As(err, &tooLarge) || tooLarge.Scope != "voice" || tooLarge.Limit != 4096 {
			t.Fatalf("resumeVoice() error = %v, want PayloadTooLargeError(voice, 4096)", err)
		}
	})

	t.Run("ConsecutiveOversizedVoiceBackoff", func(t *testing.T) {
		upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer func() { _ = conn.Close() }()
			_ = conn.WriteMessage(websocket.TextMessage, bytes.Repeat([]byte{'x'}, 8192))
			_, _, _ = conn.ReadMessage()
		}))
		defer srv.Close()

		s, err := New("Bot test-token")
		if err != nil {
			t.Fatal(err)
		}
		s.LogLevel = -1
		vc := &VoiceConnection{
			session:          s,
			LogLevel:         -1,
			MaxMessageBytes:  4096,
			disconnectCancel: make(chan struct{}),
		}

		// Two consecutive oversized wsListen runs must engage exponential backoff.
		for i := range 2 {
			conn, _, err := websocket.DefaultDialer.Dial(strings.Replace(srv.URL, "http://", "ws://", 1), nil)
			if err != nil {
				t.Fatal(err)
			}
			closeChan := make(chan struct{})
			vc.Lock()
			vc.wsConn = conn
			vc.close = closeChan
			vc.Unlock()
			vc.wsListen(conn, closeChan)
			vc.Close()
			if i == 0 {
				vc.RLock()
				b0 := vc.oversizedBackoff
				vc.RUnlock()
				if b0 != 0 {
					t.Fatalf("first oversized backoff = %v, want 0 (allow immediate first resume)", b0)
				}
			}
		}
		vc.Lock()
		if !vc.disconnecting && vc.disconnectCancel != nil {
			close(vc.disconnectCancel)
		}
		vc.disconnecting = true
		b1 := vc.oversizedBackoff
		vc.Unlock()
		if b1 < time.Second {
			t.Fatalf("second consecutive oversized backoff = %v, want >= 1s", b1)
		}
	})
}

func TestRealisticLargeLegitimatePayloadsSucceed(t *testing.T) {
	// 1. Build a large synthetic READY with 2,500 guilds.
	var readyBuf bytes.Buffer
	readyBuf.WriteString(`{"op":0,"s":1,"t":"READY","d":{"v":10,"session_id":"sess-large","user":{"id":"1000","username":"bigbot","discriminator":"0","bot":true},"guilds":[`)
	for i := range 2500 {
		if i > 0 {
			readyBuf.WriteByte(',')
		}
		fmt.Fprintf(&readyBuf, `{"id":"%d","unavailable":true}`, int64(100000000000000000)+int64(i))
	}
	readyBuf.WriteString(`]}}`)
	readyJSON := readyBuf.Bytes()

	// 2. Build a large synthetic GUILD_CREATE with 10,000 members, 100 roles,
	// 200 channels, 200 emojis, and 1,000 presences.
	var guildBuf bytes.Buffer
	guildBuf.WriteString(`{"op":0,"s":2,"t":"GUILD_CREATE","d":{"id":"999999999999999999","name":"Mega Guild","member_count":10000,"roles":[`)
	for i := range 100 {
		if i > 0 {
			guildBuf.WriteByte(',')
		}
		fmt.Fprintf(&guildBuf, `{"id":"%d","name":"role-%d","permissions":"1071698660929","position":%d}`, int64(200000000000000000)+int64(i), i, i)
	}
	guildBuf.WriteString(`],"channels":[`)
	for i := range 200 {
		if i > 0 {
			guildBuf.WriteByte(',')
		}
		fmt.Fprintf(&guildBuf, `{"id":"%d","guild_id":"999999999999999999","type":0,"name":"channel-%d","position":%d,"permission_overwrites":[{"id":"200000000000000001","type":0,"allow":"1024","deny":"0"}]}`, int64(300000000000000000)+int64(i), i, i)
	}
	guildBuf.WriteString(`],"emojis":[`)
	for i := range 200 {
		if i > 0 {
			guildBuf.WriteByte(',')
		}
		fmt.Fprintf(&guildBuf, `{"id":"%d","name":"emoji_%d"}`, int64(400000000000000000)+int64(i), i)
	}
	guildBuf.WriteString(`],"members":[`)
	for i := range 10000 {
		if i > 0 {
			guildBuf.WriteByte(',')
		}
		fmt.Fprintf(&guildBuf, `{"user":{"id":"%d","username":"user_%d","global_name":"User %d","avatar":"a_1b2c3d4e5f60718293a4b5c6d7e8f901","discriminator":"0"},"nick":"nick_%d","roles":["200000000000000001","200000000000000002"],"joined_at":"2024-03-01T12:34:56.789000+00:00","deaf":false,"mute":false}`, int64(500000000000000000)+int64(i), i, i, i)
	}
	guildBuf.WriteString(`],"presences":[`)
	for i := range 1000 {
		if i > 0 {
			guildBuf.WriteByte(',')
		}
		fmt.Fprintf(&guildBuf, `{"user":{"id":"%d"},"status":"online","client_status":{"desktop":"online"},"activities":[{"name":"Game %d","type":0}]}`, int64(500000000000000000)+int64(i), i)
	}
	guildBuf.WriteString(`]}}`)
	guildJSON := guildBuf.Bytes()
	guildCompressed := compressedGatewayPayload(t, guildJSON)

	t.Logf("Synthetic large fixtures: READY(2500 guilds)=%d bytes, GUILD_CREATE(10k members)=%d bytes (zlib=%d bytes) vs default cap=%d bytes",
		len(readyJSON), len(guildJSON), len(guildCompressed), DefaultMaxGatewayMessageBytes)

	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	for _, compress := range []bool{false, true} {
		name := "uncompressed"
		if compress {
			name = "zlib"
		}
		t.Run("Gateway_"+name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := upgrader.Upgrade(w, r, nil)
				if err != nil {
					return
				}
				defer func() { _ = conn.Close() }()
				_ = conn.WriteJSON(map[string]any{"op": 10, "d": map[string]any{"heartbeat_interval": 45000}})
				if _, _, err := conn.ReadMessage(); err != nil {
					return
				}
				if compress {
					_ = conn.WriteMessage(websocket.BinaryMessage, compressedGatewayPayload(t, readyJSON))
					_ = conn.WriteMessage(websocket.BinaryMessage, guildCompressed)
				} else {
					_ = conn.WriteMessage(websocket.TextMessage, readyJSON)
					_ = conn.WriteMessage(websocket.TextMessage, guildJSON)
				}
				for {
					if _, _, err := conn.ReadMessage(); err != nil {
						return
					}
				}
			}))
			defer srv.Close()

			s, err := New("Bot test-token")
			if err != nil {
				t.Fatal(err)
			}
			s.LogLevel = -1
			s.gateway = strings.Replace(srv.URL, "http://", "ws://", 1)
			gotGuild := make(chan int, 1)
			s.AddHandler(func(_ *Session, gc *GuildCreate) {
				select {
				case gotGuild <- len(gc.Members):
				default:
				}
			})

			if err := s.Open(); err != nil {
				t.Fatalf("Open() failed on large READY: %v", err)
			}
			defer func() { _ = s.Close() }()

			select {
			case n := <-gotGuild:
				if n != 10000 {
					t.Fatalf("GuildCreate members = %d, want 10000", n)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("timed out waiting for large GUILD_CREATE")
			}
		})
	}

	// 3. Large synthetic REST response (~10 MiB paginated guild members list).
	t.Run("REST_LargeMembersPage", func(t *testing.T) {
		var body bytes.Buffer
		body.WriteByte('[')
		padding := strings.Repeat("p", 9500)
		for i := range 1000 {
			if i > 0 {
				body.WriteByte(',')
			}
			fmt.Fprintf(&body, `{"user":{"id":"%d","username":"u%d"},"nick":"%s","roles":["1","2"]}`, int64(600000000000000000)+int64(i), i, padding)
		}
		body.WriteByte(']')
		payload := body.Bytes()
		t.Logf("Synthetic large REST payload: %d bytes vs default cap=%d bytes", len(payload), DefaultMaxRESTResponseBytes)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(payload)
		}))
		defer srv.Close()

		s, err := New("Bot test-token")
		if err != nil {
			t.Fatal(err)
		}
		s.Client = &http.Client{
			Transport: &loopbackRewriteTransport{
				serverURL:   srv.URL,
				allowedHost: map[string]bool{"discord.com": true},
			},
		}
		members, err := s.GuildMembers("999999999999999999", "", 1000)
		if err != nil {
			t.Fatalf("GuildMembers() failed on large legitimate response: %v", err)
		}
		if len(members) != 1000 {
			t.Fatalf("len(members) = %d, want 1000", len(members))
		}
	})
}

func TestReadLimitedChunkedPreservesErrors(t *testing.T) {
	t.Run("TruncatedUnexpectedEOF", func(t *testing.T) {
		sent := 0
		r := readerFunc(func(p []byte) (int, error) {
			if sent >= int(limitedReadFastPathBytes)+1024 {
				return 0, io.ErrUnexpectedEOF
			}
			n := len(p)
			if sent+n > int(limitedReadFastPathBytes)+1024 {
				n = int(limitedReadFastPathBytes) + 1024 - sent
			}
			for i := range n {
				p[i] = 'a'
			}
			sent += n
			return n, nil
		})
		_, err := readLimited(r, 1<<20, "rest", -1)
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("readLimited() error = %v, want io.ErrUnexpectedEOF", err)
		}
	})

	t.Run("ErrorWithFullChunk", func(t *testing.T) {
		boom := errors.New("stream reset on chunk boundary")
		inChunked := false
		sent := 0
		r := readerFunc(func(p []byte) (int, error) {
			if !inChunked {
				if sent >= int(limitedReadFastPathBytes)+1 {
					inChunked = true
				} else {
					n := min(len(p), int(limitedReadFastPathBytes)+1-sent)
					for i := range n {
						p[i] = 'b'
					}
					sent += n
					return n, nil
				}
			}
			for i := range p {
				p[i] = 'c'
			}
			return len(p), boom
		})
		_, err := readLimited(r, 1<<20, "rest", -1)
		if !errors.Is(err, boom) {
			t.Fatalf("readLimited() error = %v, want %v", err, boom)
		}
	})
}

func TestRESTHeadAndOversized429Cooldown(t *testing.T) {
	t.Run("HeadBodylessResponseNotRejectedByContentLength", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			body    io.ReadCloser
			withReq bool
		}{
			{"NoBodyWithRequest", http.NoBody, true},
			{"EmptyReaderNilRequest", io.NopCloser(strings.NewReader("")), false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s, err := New("Bot test-token")
				if err != nil {
					t.Fatal(err)
				}
				s.MaxRESTResponseBytes = 1024
				s.Client = &http.Client{
					Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
						resp := &http.Response{
							StatusCode:    http.StatusOK,
							Status:        "200 OK",
							Header:        http.Header{"Content-Length": {"2048"}},
							ContentLength: 2048,
							Body:          tc.body,
						}
						if tc.withReq {
							resp.Request = r
						}
						return resp, nil
					}),
				}

				body, err := s.RequestWithBucketID(http.MethodHead, EndpointUser("123"), nil, EndpointUser("123"))
				if err != nil {
					t.Fatalf("HEAD RequestWithBucketID() error = %v, want nil", err)
				}
				if len(body) != 0 {
					t.Fatalf("HEAD body len = %d, want 0", len(body))
				}
			})
		}
	})

	t.Run("Oversized429WithoutRetryAfterRecordsFallbackCooldown", func(t *testing.T) {
		for _, global := range []bool{false, true} {
			name := "bucket"
			if global {
				name = "global"
			}
			t.Run(name, func(t *testing.T) {
				s, err := New("Bot test-token")
				if err != nil {
					t.Fatal(err)
				}
				s.LogLevel = -1
				s.MaxRESTResponseBytes = 64
				s.Client = &http.Client{
					Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
						hdr := http.Header{"Content-Type": {"text/html"}}
						if global {
							hdr.Set("X-Ratelimit-Global", "true")
						}
						return &http.Response{
							StatusCode:    http.StatusTooManyRequests,
							Status:        "429 Too Many Requests",
							Header:        hdr,
							ContentLength: -1,
							Body:          io.NopCloser(strings.NewReader(strings.Repeat("<html>banned</html>", 20))),
							Request:       r,
						}, nil
					}),
				}

				before := time.Now()
				_, err = s.User("123")
				if !errors.Is(err, ErrPayloadTooLarge) {
					t.Fatalf("User() error = %v, want ErrPayloadTooLarge", err)
				}

				if global {
					globalReset := time.Unix(0, atomic.LoadInt64(s.Ratelimiter.global))
					if remaining := globalReset.Sub(before); remaining < nonJSONRateLimitCooldown-time.Second {
						t.Fatalf("global cooldown = %v, want ~%v", remaining, nonJSONRateLimitCooldown)
					}
				} else {
					bucket := s.Ratelimiter.GetBucket(EndpointUsers)
					retryReset := time.Unix(0, bucket.retryUntil.Load())
					if remaining := retryReset.Sub(before); remaining < nonJSONRateLimitCooldown-time.Second {
						t.Fatalf("bucket cooldown = %v, want ~%v", remaining, nonJSONRateLimitCooldown)
					}
				}
			})
		}
	})
}

func TestGatewayFragmentedZlibTrailingOverflowRejected(t *testing.T) {
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	const capBytes int64 = 4096

	writeFragmentedOverflow := func(conn *websocket.Conn, validZlib []byte) {
		wc, err := conn.NextWriter(websocket.BinaryMessage)
		if err != nil {
			return
		}
		// Write complete valid zlib stream first, then flush oversized trailing bytes
		// in the same WebSocket message so zlib hits EOF before WebSocket EOF.
		_, _ = wc.Write(validZlib)
		_, _ = wc.Write(bytes.Repeat([]byte{'Z'}, int(capBytes)*2))
		_ = wc.Close()
	}

	t.Run("Hello", func(t *testing.T) {
		helloZlib := compressedGatewayPayload(t, []byte(`{"op":10,"d":{"heartbeat_interval":45000}}`))
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer func() { _ = conn.Close() }()
			writeFragmentedOverflow(conn, helloZlib)
			_, _, _ = conn.ReadMessage()
		}))
		defer srv.Close()

		s, err := New("Bot test-token")
		if err != nil {
			t.Fatal(err)
		}
		s.LogLevel = -1
		s.gateway = strings.Replace(srv.URL, "http://", "ws://", 1)
		s.MaxGatewayMessageBytes = capBytes
		s.MaxGatewayInflateBytes = capBytes

		err = s.Open()
		var tooLarge *PayloadTooLargeError
		if !errors.Is(err, ErrPayloadTooLarge) || !errors.As(err, &tooLarge) || tooLarge.Scope != "gateway" {
			t.Fatalf("Open() error = %v, want PayloadTooLargeError(gateway)", err)
		}
	})

	t.Run("Listen", func(t *testing.T) {
		msgZlib := compressedGatewayPayload(t, []byte(`{"op":0,"s":2,"t":"MESSAGE_CREATE","d":{"id":"1","channel_id":"2","content":"should-not-dispatch"}}`))
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer func() { _ = conn.Close() }()
			_ = conn.WriteJSON(map[string]any{"op": 10, "d": map[string]any{"heartbeat_interval": 45000}})
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
			_ = conn.WriteJSON(map[string]any{
				"op": 0, "s": 1, "t": "READY",
				"d": map[string]any{"v": 10, "session_id": "s", "user": map[string]any{"id": "1", "username": "b"}, "guilds": []any{}},
			})
			writeFragmentedOverflow(conn, msgZlib)
			_, _, _ = conn.ReadMessage()
		}))
		defer srv.Close()

		s, err := New("Bot test-token")
		if err != nil {
			t.Fatal(err)
		}
		s.LogLevel = -1
		s.gateway = strings.Replace(srv.URL, "http://", "ws://", 1)
		s.MaxGatewayMessageBytes = capBytes
		s.MaxGatewayInflateBytes = capBytes
		s.ShouldReconnectOnError = false

		var dispatched atomic.Bool
		disconnected := make(chan struct{}, 1)
		s.AddHandler(func(_ *Session, _ *MessageCreate) {
			dispatched.Store(true)
		})
		s.AddHandler(func(_ *Session, _ *Disconnect) {
			select {
			case disconnected <- struct{}{}:
			default:
			}
		})

		if err := s.Open(); err != nil {
			t.Fatalf("Open() failed: %v", err)
		}
		defer func() { _ = s.Close() }()

		select {
		case <-disconnected:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for Disconnect on trailing WebSocket overflow")
		}
		if dispatched.Load() {
			t.Fatal("decompressed event was dispatched despite oversized trailing WebSocket payload")
		}
	})
}

func TestVoiceOversizedBackoffResetsAfterOrdinaryFailure(t *testing.T) {
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	var mode atomic.Int32 // 0 = oversized, 1 = ordinary close
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		if mode.Load() == 0 {
			_ = conn.WriteMessage(websocket.TextMessage, bytes.Repeat([]byte{'x'}, 8192))
			_, _, _ = conn.ReadMessage()
			return
		}
		_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseServiceRestart, ""), time.Now().Add(time.Second))
	}))
	defer srv.Close()

	s, err := New("Bot test-token")
	if err != nil {
		t.Fatal(err)
	}
	s.LogLevel = -1
	vc := &VoiceConnection{
		session:          s,
		LogLevel:         -1,
		MaxMessageBytes:  4096,
		disconnectCancel: make(chan struct{}),
	}
	runOne := func(m int32) {
		mode.Store(m)
		conn, _, err := websocket.DefaultDialer.Dial(strings.Replace(srv.URL, "http://", "ws://", 1), nil)
		if err != nil {
			t.Fatal(err)
		}
		closeChan := make(chan struct{})
		vc.Lock()
		vc.wsConn = conn
		vc.close = closeChan
		vc.Unlock()
		vc.wsListen(conn, closeChan)
		vc.Close()
	}

	// Oversized -> ordinary failure -> oversized must reset streak and incur 0 backoff.
	runOne(0)
	runOne(1)
	vc.RLock()
	if !vc.lastOversizedAt.IsZero() || vc.oversizedBackoff != 0 {
		t.Fatalf("after ordinary failure: lastOversizedAt=%v backoff=%v, want zero", vc.lastOversizedAt, vc.oversizedBackoff)
	}
	vc.RUnlock()

	runOne(0)
	vc.Lock()
	if !vc.disconnecting && vc.disconnectCancel != nil {
		close(vc.disconnectCancel)
	}
	vc.disconnecting = true
	bAfterReset := vc.oversizedBackoff
	vc.Unlock()
	if bAfterReset != 0 {
		t.Fatalf("first oversized failure after ordinary reset had backoff=%v, want 0", bAfterReset)
	}
}
