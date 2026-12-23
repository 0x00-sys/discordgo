package discordgo

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"

	"github.com/gorilla/websocket"
)

// Default maximum payload sizes enforced on incoming gateway, voice, and REST
// inputs. Each limit is well above legitimate Discord payloads (including
// multi-thousand-guild READY and large GUILD_CREATE frames) while bounding
// memory growth against oversized frames, decompression bombs, and runaway
// HTTP response bodies.
//
// Setting the corresponding field on Session, VoiceConnection, or
// RequestConfig to 0 uses the default below; setting it to a negative value
// disables that limit.
const (
	// DefaultMaxGatewayMessageBytes is the default maximum wire size of a
	// single gateway WebSocket message (64 MiB).
	DefaultMaxGatewayMessageBytes int64 = 64 << 20

	// DefaultMaxGatewayInflateBytes is the default maximum decompressed size
	// of a single zlib-compressed gateway payload (64 MiB).
	DefaultMaxGatewayInflateBytes int64 = 64 << 20

	// DefaultMaxVoiceMessageBytes is the default maximum wire size of a single
	// voice WebSocket message (16 MiB).
	DefaultMaxVoiceMessageBytes int64 = 16 << 20

	// DefaultMaxRESTResponseBytes is the default maximum size of a single REST
	// HTTP response body (64 MiB).
	DefaultMaxRESTResponseBytes int64 = 64 << 20
)

// ErrPayloadTooLarge is returned when an incoming gateway frame, inflated
// gateway payload, voice WebSocket message, or REST response body exceeds its
// configured size limit.
var ErrPayloadTooLarge = errors.New("payload exceeds configured size limit")

// PayloadTooLargeError reports that an incoming payload exceeded a configured
// read limit. It matches ErrPayloadTooLarge via errors.Is and exposes the
// scope ("gateway", "gateway inflate", "voice", or "rest") and byte limit.
type PayloadTooLargeError struct {
	Scope string
	Limit int64
	Err   error
}

// Error returns a human-readable description of the exceeded limit.
func (e *PayloadTooLargeError) Error() string {
	return fmt.Sprintf("%s payload exceeds limit of %d bytes", e.Scope, e.Limit)
}

// Unwrap returns the underlying error, or ErrPayloadTooLarge when none is wrapped.
func (e *PayloadTooLargeError) Unwrap() error {
	if e.Err != nil {
		return e.Err
	}
	return ErrPayloadTooLarge
}

// Is reports whether target matches ErrPayloadTooLarge.
func (e *PayloadTooLargeError) Is(target error) bool {
	return target == ErrPayloadTooLarge
}

// gatewayCorruptFrameError wraps a decompression failure on a complete
// websocket message so listen can drop a corrupt compressed frame without
// tearing down the connection, while Open startup reads still fail.
type gatewayCorruptFrameError struct {
	err error
}

func (e *gatewayCorruptFrameError) Error() string {
	return e.err.Error()
}

func (e *gatewayCorruptFrameError) Unwrap() error {
	return e.err
}

func resolveByteLimit(configured, defaultLimit int64) int64 {
	if configured < 0 {
		return -1
	}
	if configured == 0 {
		return defaultLimit
	}
	return configured
}

func applyWebsocketReadLimit(wsConn *websocket.Conn, limit int64) {
	if wsConn == nil {
		return
	}
	if limit > 0 {
		wsConn.SetReadLimit(limit)
	} else if limit < 0 {
		wsConn.SetReadLimit(0)
	}
}

func (s *Session) maxGatewayMessageBytes() int64 {
	if s == nil {
		return DefaultMaxGatewayMessageBytes
	}
	return resolveByteLimit(s.MaxGatewayMessageBytes, DefaultMaxGatewayMessageBytes)
}

func (s *Session) maxGatewayInflateBytes() int64 {
	if s == nil {
		return DefaultMaxGatewayInflateBytes
	}
	return resolveByteLimit(s.MaxGatewayInflateBytes, DefaultMaxGatewayInflateBytes)
}

func (s *Session) maxRESTResponseBytes() int64 {
	if s == nil {
		return DefaultMaxRESTResponseBytes
	}
	return resolveByteLimit(s.MaxRESTResponseBytes, DefaultMaxRESTResponseBytes)
}

func (v *VoiceConnection) maxMessageBytes() int64 {
	if v == nil {
		return DefaultMaxVoiceMessageBytes
	}
	v.RLock()
	configured := v.MaxMessageBytes
	session := v.session
	v.RUnlock()
	if configured < 0 {
		return -1
	}
	if configured > 0 {
		return configured
	}
	if session != nil {
		session.RLock()
		sessionLimit := session.MaxVoiceMessageBytes
		session.RUnlock()
		return resolveByteLimit(sessionLimit, DefaultMaxVoiceMessageBytes)
	}
	return DefaultMaxVoiceMessageBytes
}

const (
	limitedReadFastPathBytes int64 = 64 << 10
	limitedReadMinChunkBytes int64 = 32 << 10
	limitedReadMaxChunkBytes int64 = 1 << 20
)

func limitedChunkSize(limit int64) int64 {
	if limit <= 0 {
		return limitedReadMaxChunkBytes
	}
	chunk := limit / 32
	if chunk < limitedReadMinChunkBytes {
		chunk = limitedReadMinChunkBytes
	}
	if chunk > limitedReadMaxChunkBytes {
		chunk = limitedReadMaxChunkBytes
	}
	return chunk
}

func wrapReadLimitError(err error, limit int64, scope string) error {
	if errors.Is(err, websocket.ErrReadLimit) {
		return &PayloadTooLargeError{Scope: scope, Limit: limit, Err: err}
	}
	return err
}

// readLimitedChunked reads the remainder of r into fixed-size chunks after
// prefill so peak heap stays within limit + one chunk (never 2x-3x slice
// doubling) if the stream overflows limit.
func readLimitedChunked(r io.Reader, limit int64, scope string, prefill []byte) ([]byte, error) {
	if limit < 0 {
		rest, err := io.ReadAll(r)
		if err != nil {
			return nil, err
		}
		if len(prefill) == 0 {
			return rest, nil
		}
		out := make([]byte, len(prefill)+len(rest))
		copy(out, prefill)
		copy(out[len(prefill):], rest)
		return out, nil
	}

	total := int64(len(prefill))
	if total > limit {
		return nil, &PayloadTooLargeError{Scope: scope, Limit: limit}
	}

	chunkSize := limitedChunkSize(limit)
	var chunks [][]byte
	if len(prefill) > 0 {
		chunks = append(chunks, prefill)
	}

	for {
		rem := limit - total
		allocSize := chunkSize
		if rem < allocSize {
			allocSize = rem + 1
		}
		chunk := make([]byte, allocSize)
		pos := 0
		for pos < len(chunk) {
			n, err := r.Read(chunk[pos:])
			pos += n
			total += int64(n)
			if total > limit {
				return nil, &PayloadTooLargeError{Scope: scope, Limit: limit}
			}
			if err == io.EOF {
				if pos > 0 {
					chunks = append(chunks, chunk[:pos])
				}
				return joinChunks(chunks, total), nil
			}
			if err != nil {
				return nil, wrapReadLimitError(err, limit, scope)
			}
		}
		chunks = append(chunks, chunk[:pos])
	}
}

func joinChunks(chunks [][]byte, total int64) []byte {
	if len(chunks) == 0 {
		return []byte{}
	}
	if len(chunks) == 1 {
		return chunks[0]
	}
	out := make([]byte, total)
	offset := 0
	for i, c := range chunks {
		offset += copy(out[offset:], c)
		chunks[i] = nil
	}
	return out
}

// readLimited reads from r up to limit bytes. Payloads up to 64 KiB stay on a
// lightweight contiguous fast path; larger payloads spill to fixed-size chunks
// so rejecting an oversized payload keeps peak heap growth near limit + ~2%.
func readLimited(r io.Reader, limit int64, scope string, sizeHint int64) ([]byte, error) {
	if limit < 0 {
		return io.ReadAll(r)
	}

	fastCap := limitedReadFastPathBytes
	if limit < fastCap {
		fastCap = limit + 1
	}
	initCap := int64(512)
	if sizeHint > 0 && sizeHint < fastCap {
		initCap = sizeHint + 1
	} else if fastCap < initCap {
		initCap = fastCap
	}

	buf := make([]byte, 0, initCap)
	for int64(len(buf)) < fastCap {
		if len(buf) == cap(buf) {
			nextCap := int64(cap(buf)) * 2
			if nextCap > fastCap {
				nextCap = fastCap
			}
			grown := make([]byte, len(buf), nextCap)
			copy(grown, buf)
			buf = grown
		}
		avail := int(fastCap - int64(len(buf)))
		if cap(buf)-len(buf) < avail {
			avail = cap(buf) - len(buf)
		}
		n, err := r.Read(buf[len(buf) : len(buf)+avail])
		buf = buf[:len(buf)+n]
		if int64(len(buf)) > limit {
			return nil, &PayloadTooLargeError{Scope: scope, Limit: limit}
		}
		if err == io.EOF {
			return buf, nil
		}
		if err != nil {
			return nil, wrapReadLimitError(err, limit, scope)
		}
	}

	// Probe one byte before entering chunked allocation so an exact fastCap
	// payload does not allocate an unnecessary chunk.
	var probe [1]byte
	n, perr := r.Read(probe[:])
	if n == 0 && perr == io.EOF {
		return buf, nil
	}
	if n > 0 && int64(len(buf))+int64(n) > limit {
		return nil, &PayloadTooLargeError{Scope: scope, Limit: limit}
	}
	if perr != nil && perr != io.EOF {
		return nil, wrapReadLimitError(perr, limit, scope)
	}
	if n > 0 {
		next := make([]byte, len(buf)+1)
		copy(next, buf)
		next[len(buf)] = probe[0]
		buf = next
	}
	if perr == io.EOF {
		return buf, nil
	}
	return readLimitedChunked(r, limit, scope, buf)
}

func releasePooledBytesBuffer(pool *sync.Pool, buf *bytes.Buffer, maxCap int) {
	if buf == nil {
		return
	}
	if buf.Cap() <= maxCap {
		buf.Reset()
		pool.Put(buf)
	}
}

// readPooledOrLimited reads from r into the pooled buffer up to
// min(poolCap, limit+1) bytes with zero extra heap allocations on the fast path.
// When usedBuf is true, err is nil and the returned slice aliases buf.Bytes().
// When usedBuf is false, the returned slice (if any) does not alias buf and
// the caller may release buf immediately.
func readPooledOrLimited(r io.Reader, buf *bytes.Buffer, poolCap int64, limit int64, scope string) ([]byte, bool, error) {
	buf.Reset()
	if limit < 0 {
		if _, err := buf.ReadFrom(r); err != nil {
			return nil, false, wrapReadLimitError(err, limit, scope)
		}
		return buf.Bytes(), true, nil
	}

	fastCap := poolCap
	if limit < fastCap {
		fastCap = limit + 1
	}

	for int64(buf.Len()) < fastCap {
		avail := buf.AvailableBuffer()
		if cap(avail) == 0 {
			rem := fastCap - int64(buf.Len())
			grow := int64(bytes.MinRead)
			if rem < grow {
				grow = rem
			}
			buf.Grow(int(grow))
			avail = buf.AvailableBuffer()
		}
		dst := avail[:cap(avail)]
		rem := fastCap - int64(buf.Len())
		if int64(len(dst)) > rem {
			dst = dst[:rem]
		}
		n, err := r.Read(dst)
		if n > 0 {
			_, _ = buf.Write(dst[:n])
		}
		if int64(buf.Len()) > limit {
			return nil, false, &PayloadTooLargeError{Scope: scope, Limit: limit}
		}
		if err == io.EOF {
			return buf.Bytes(), true, nil
		}
		if err != nil {
			return nil, false, wrapReadLimitError(err, limit, scope)
		}
	}

	// Hit fastCap: check whether r actually has more data before spilling.
	var probe [1]byte
	n, perr := r.Read(probe[:])
	if n == 0 && perr == io.EOF {
		return buf.Bytes(), true, nil
	}
	if n > 0 && int64(buf.Len())+int64(n) > limit {
		return nil, false, &PayloadTooLargeError{Scope: scope, Limit: limit}
	}
	if perr != nil && perr != io.EOF {
		return nil, false, wrapReadLimitError(perr, limit, scope)
	}

	prefix := make([]byte, buf.Len()+n)
	copy(prefix, buf.Bytes())
	if n > 0 {
		prefix[buf.Len()] = probe[0]
	}
	buf.Reset()
	if perr == io.EOF {
		return prefix, false, nil
	}
	data, cerr := readLimitedChunked(r, limit, scope, prefix)
	return data, false, cerr
}

// wsFrameReader bounds the wire bytes read from a websocket message reader and
// remembers any underlying transport or wire-limit error so callers streaming
// through zlib can distinguish transport failures from corrupt deflate data.
type wsFrameReader struct {
	buffered  bufio.Reader
	scratch   [512]byte
	r         io.Reader
	rem       int64
	limit     int64
	scope     string
	transport error
}

var wsFrameReaderPool = sync.Pool{New: func() any { return new(wsFrameReader) }}

func acquireWSFrameReader(r io.Reader, limit int64) *wsFrameReader {
	fr := wsFrameReaderPool.Get().(*wsFrameReader)
	fr.r, fr.rem, fr.limit, fr.scope = r, limit, limit, "gateway"
	// Supply ReadByte so zlib doesn't allocate its own buffered reader on Reset.
	fr.buffered.Reset(fr)
	return fr
}

func (fr *wsFrameReader) release() {
	fr.buffered.Reset(nil)
	fr.r, fr.transport = nil, nil
	wsFrameReaderPool.Put(fr)
}

func (e *wsFrameReader) Read(p []byte) (int, error) {
	if e.limit < 0 {
		n, err := e.r.Read(p)
		if err != nil && err != io.EOF {
			e.transport = err
		}
		return n, err
	}
	if e.rem <= 0 {
		var probe [1]byte
		n, err := e.r.Read(probe[:])
		if n > 0 {
			e.transport = &PayloadTooLargeError{Scope: e.scope, Limit: e.limit}
			return 0, e.transport
		}
		if err != nil && err != io.EOF {
			e.transport = wrapReadLimitError(err, e.limit, e.scope)
			return 0, e.transport
		}
		return 0, err
	}
	if int64(len(p)) > e.rem {
		p = p[:e.rem]
	}
	n, err := e.r.Read(p)
	e.rem -= int64(n)
	if err != nil && err != io.EOF {
		e.transport = wrapReadLimitError(err, e.limit, e.scope)
		return n, e.transport
	}
	return n, err
}

// drainWSFrameReader consumes any remaining bytes of the current WebSocket
// message through fr (without buffering) so trailing continuation frames are
// still checked against the wire read limit before decompressed data is used.
func drainWSFrameReader(fr *wsFrameReader) error {
	for {
		_, err := fr.Read(fr.scratch[:])
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

type gatewayInflateState struct {
	buf bytes.Buffer
	br  bytes.Reader
}

func readWebsocketMessageLimited(wsConn *websocket.Conn, limit int64, scope string) (int, []byte, error) {
	messageType, r, err := wsConn.NextReader()
	if err != nil {
		return messageType, nil, wrapReadLimitError(err, limit, scope)
	}
	data, err := readLimited(r, limit, scope, -1)
	if err != nil {
		return messageType, nil, err
	}
	return messageType, data, nil
}

// readGatewayMessageLimited reads one gateway websocket message into an owned
// slice, enforcing msgLimit on the wire and streaming zlib binary frames
// directly through inflateLimit without buffering the compressed input.
func readGatewayMessageLimited(wsConn *websocket.Conn, msgLimit, inflateLimit int64) (int, []byte, error) {
	messageType, r, err := wsConn.NextReader()
	if err != nil {
		return messageType, nil, wrapReadLimitError(err, msgLimit, "gateway")
	}
	if messageType == websocket.BinaryMessage {
		fr := acquireWSFrameReader(r, msgLimit)
		defer fr.release()
		z, err := acquireGatewayZlibReader(&fr.buffered)
		if err != nil {
			if fr.transport != nil {
				return messageType, nil, fr.transport
			}
			return messageType, nil, err
		}
		data, err := readLimited(z, inflateLimit, "gateway inflate", -1)
		if closeErr := releaseGatewayZlibReader(z); err == nil {
			err = closeErr
		}
		if err != nil {
			if fr.transport != nil {
				return messageType, nil, fr.transport
			}
			return messageType, nil, err
		}
		if drainErr := drainWSFrameReader(fr); drainErr != nil {
			return messageType, nil, drainErr
		}
		return websocket.TextMessage, data, nil
	}
	data, err := readLimited(r, msgLimit, "gateway", -1)
	if err != nil {
		return messageType, nil, err
	}
	return messageType, data, nil
}

func readRESTResponseBody(method string, resp *http.Response, limit int64) ([]byte, error) {
	hasBody := resp.Body != http.NoBody && method != http.MethodHead && (resp.Request == nil || resp.Request.Method != http.MethodHead)
	if limit > 0 && hasBody && resp.ContentLength > limit {
		return nil, &PayloadTooLargeError{Scope: "rest", Limit: limit}
	}
	return readLimited(resp.Body, limit, "rest", resp.ContentLength)
}
