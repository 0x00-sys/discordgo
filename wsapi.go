// Discordgo - Discord bindings for Go
// Available at https://github.com/bwmarrin/discordgo

// Copyright 2015-2016 Bruce Marriner <bruce@sqls.net>.  All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// This file contains low level functions for interacting with the Discord
// data websocket interface.

package discordgo

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	mrand "math/rand/v2"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

// ErrWSAlreadyOpen is thrown when you attempt to open
// a websocket that already is open.
var ErrWSAlreadyOpen = errors.New("web socket already opened")

// ErrWSNotFound is thrown when you attempt to use a websocket
// that doesn't exist
var ErrWSNotFound = errors.New("no websocket connection exists")

// ErrWSShardBounds is thrown when you try to use a shard ID that is
// more than the total shard count
var ErrWSShardBounds = errors.New("ShardID must be less than ShardCount")

const websocketWriteTimeout = time.Second

type gatewayZlibReader interface {
	io.ReadCloser
	zlib.Resetter
}

var gatewayZlibReaderPool sync.Pool

func acquireGatewayZlibReader(reader io.Reader) (gatewayZlibReader, error) {
	if pooled := gatewayZlibReaderPool.Get(); pooled != nil {
		z := pooled.(gatewayZlibReader)
		if err := z.Reset(reader, nil); err != nil {
			gatewayZlibReaderPool.Put(z)
			return nil, err
		}
		return z, nil
	}

	z, err := zlib.NewReader(reader)
	if err != nil {
		return nil, err
	}
	return z.(gatewayZlibReader), nil
}

func releaseGatewayZlibReader(z gatewayZlibReader) error {
	err := z.Close()
	gatewayZlibReaderPool.Put(z)
	return err
}

const (
	// Discord allows 120 events per connection every minute. Keep five
	// slots available for Heartbeat, Identify, and Resume payloads.
	gatewaySendRateLimit       = 115
	gatewaySendRateLimitWindow = time.Minute
	gatewayPresenceRateLimit   = 5
	gatewayPresenceWindow      = 20 * time.Second
)

type gatewaySendRateLimiter struct {
	presenceMu     sync.Mutex // Serializes presence admission through write completion.
	mu             sync.Mutex
	connection     *websocket.Conn
	cancel         chan struct{}
	sent           int
	resetAt        time.Time
	presenceSentAt [gatewayPresenceRateLimit]time.Time
	presenceNext   int
	now            func() time.Time
	wait           func(time.Duration, <-chan struct{}) bool
}

func (r *gatewaySendRateLimiter) reset(connection *websocket.Conn) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.cancelLocked()
	r.connection = connection
	r.cancel = make(chan struct{})
	r.sent = 0
	r.resetAt = r.timeNow().Add(gatewaySendRateLimitWindow)
	r.presenceSentAt = [gatewayPresenceRateLimit]time.Time{}
	r.presenceNext = 0
}

func (r *gatewaySendRateLimiter) stop(connection *websocket.Conn) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.connection == connection {
		r.cancelLocked()
		r.connection = nil
	}
}

func (r *gatewaySendRateLimiter) acquire(connection *websocket.Conn, presence bool) bool {
	for {
		r.mu.Lock()
		if r.connection == nil {
			// A non-nil cancel marks a stopped limiter; reset re-arms it.
			if r.cancel != nil {
				r.mu.Unlock()
				return false
			}
			r.connection = connection
			r.cancel = make(chan struct{})
			r.resetAt = r.timeNow().Add(gatewaySendRateLimitWindow)
		}
		if r.connection != connection || isGatewaySendCanceled(r.cancel) {
			r.mu.Unlock()
			return false
		}

		now := r.timeNow()
		if !now.Before(r.resetAt) {
			r.sent = 0
			r.resetAt = now.Add(gatewaySendRateLimitWindow)
		}
		delay := time.Duration(0)
		if r.sent >= gatewaySendRateLimit {
			delay = r.resetAt.Sub(now)
		}
		if presence {
			// The oldest of the last five updates must be at least 20 seconds
			// old; a fixed window would allow bursts across its boundary.
			presenceDelay := r.presenceSentAt[r.presenceNext].Add(gatewayPresenceWindow).Sub(now)
			if presenceDelay > delay {
				delay = presenceDelay
			}
		}
		if delay <= 0 {
			r.sent++
			if presence {
				r.presenceSentAt[r.presenceNext] = now
				r.presenceNext = (r.presenceNext + 1) % gatewayPresenceRateLimit
			}
			r.mu.Unlock()
			return true
		}

		cancel := r.cancel
		wait := r.wait
		r.mu.Unlock()

		if wait == nil {
			if !waitForGatewaySendLimit(delay, cancel) {
				return false
			}
		} else if !wait(delay, cancel) {
			return false
		}
	}
}

func (r *gatewaySendRateLimiter) timeNow() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

func (r *gatewaySendRateLimiter) cancelLocked() {
	if r.cancel == nil || isGatewaySendCanceled(r.cancel) {
		return
	}
	close(r.cancel)
}

func isGatewaySendCanceled(cancel <-chan struct{}) bool {
	select {
	case <-cancel:
		return true
	default:
		return false
	}
}

func waitForGatewaySendLimit(delay time.Duration, cancel <-chan struct{}) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()

	select {
	case <-timer.C:
		return true
	case <-cancel:
		return false
	}
}

func gatewayStartupReadTimeout(dialer *websocket.Dialer) time.Duration {
	// A dialer without a handshake timeout must not disable the startup
	// read deadlines; fall back to the same bound used for nil dialers.
	if dialer == nil || dialer.HandshakeTimeout <= 0 {
		return 45 * time.Second
	}
	return dialer.HandshakeTimeout
}

// gatewayReadBufferSize replaces gorilla's 4 KiB default, which every open
// connection keeps. The buffer only has to hold frame headers: longer payloads
// are read straight into the caller's buffer, and TLS buffers whole records.
const gatewayReadBufferSize = 512

// gatewayDialer returns dialer with a small read buffer, unless it sets its own.
func gatewayDialer(dialer *websocket.Dialer) *websocket.Dialer {
	if dialer == nil || dialer.ReadBufferSize != 0 {
		return dialer
	}
	small := *dialer
	small.ReadBufferSize = gatewayReadBufferSize
	return &small
}

func writeWebsocketCloseFrame(conn *websocket.Conn, closeCode int) error {
	return conn.WriteControl(
		websocket.CloseMessage,
		websocket.FormatCloseMessage(closeCode, ""),
		time.Now().Add(websocketWriteTimeout),
	)
}

func writeGatewayJSONWithDeadline(conn *websocket.Conn, data interface{}) error {
	if err := conn.SetWriteDeadline(time.Now().Add(websocketWriteTimeout)); err != nil {
		return err
	}
	return conn.WriteJSON(data)
}

type resumePacket struct {
	Op   int `json:"op"`
	Data struct {
		Token     string `json:"token"`
		SessionID string `json:"session_id"`
		Sequence  int64  `json:"seq"`
	} `json:"d"`
}

// Open creates a websocket connection to Discord.
// See: https://discord.com/developers/docs/topics/gateway#connecting
func (s *Session) Open() error {
	return s.open(nil)
}

// open keeps automatic retries bound to their original cancellation signal.
// A nil signal lets an explicit Open start a new session after Close.
func (s *Session) open(retryCancel <-chan struct{}) error {
	s.log(LogInformational, "called")

	var err error

	s.Lock()
	if reconnectCanceled(retryCancel) {
		s.Unlock()
		return ErrWSNotFound
	}

	s.ensureReconnectCancelLocked()

	// If the websocket is already open or another Open is still connecting,
	// bail out here.
	if s.wsConn != nil || s.gatewayOpen != nil {
		s.Unlock()
		return ErrWSAlreadyOpen
	}
	gatewayOpen := make(chan struct{})
	s.gatewayOpen = gatewayOpen
	reconnectCancel := s.reconnectCancel
	ctx, cancel := context.WithCancel(context.Background())
	setupWatcherDone := make(chan struct{})
	go func() {
		defer close(setupWatcherDone)
		select {
		case <-reconnectCancel:
			cancel()
		case <-ctx.Done():
		}
	}()
	defer func() {
		cancel()
		<-setupWatcherDone
		if s.gatewayOpen == gatewayOpen {
			s.gatewayOpen = nil
		}
		s.Unlock()
	}()

	sequence := atomic.LoadInt64(s.sequence)
	resuming := s.sessionID != "" || sequence != 0

	// Shards of one bot must pace IDENTIFY by max_concurrency.
	var pacedApp *identifyApp
	var pacedSlot *identifySlot
	identifyToken, identifyShard, pacedIdentify := s.shardedIdentifyLocked()
	if pacedIdentify && !resuming {
		pacedApp = gatewayIdentifyLimiter.join(identifyToken)
		defer gatewayIdentifyLimiter.leave(identifyToken, pacedApp)
	}

	var gateway string
	// Get the gateway to use for the Websocket connection
	if sequence != 0 && s.sessionID != "" && s.resumeGatewayURL != "" {
		s.log(LogDebug, "using resume gateway %s", s.resumeGatewayURL)
		gateway = s.resumeGatewayURL
	} else {
		if pacedApp != nil && (s.gateway == "" || s.identifyMaxConcurrency == 0) && identifyToken == s.Token {
			// Sharded sessions use GET /gateway/bot to learn max_concurrency.
			// On failure the plain Gateway lookup below runs and the
			// concurrency stays unknown, which paces as 1.
			s.Unlock()
			botGateway, maxConcurrency := gatewayIdentifyLimiter.gatewayBot(ctx, pacedApp, func() (string, int, error) {
				st, err := s.GatewayBot(WithContext(ctx))
				if err != nil {
					return "", 0, err
				}
				return st.URL, st.SessionStartLimit.MaxConcurrency, nil
			})
			s.Lock()
			if s.gatewayOpen != gatewayOpen || reconnectCanceled(reconnectCancel) {
				return ErrWSNotFound
			}
			if botGateway != "" && s.gateway == "" {
				s.gateway = botGateway
			}
			if maxConcurrency > 0 {
				s.identifyMaxConcurrency = maxConcurrency
			}
		}
		if s.gateway == "" {
			s.Unlock()
			gateway, err = s.lookupGateway(ctx)
			s.Lock()
			if s.gatewayOpen != gatewayOpen || reconnectCanceled(reconnectCancel) {
				if err == nil {
					err = ErrWSNotFound
				}
				return err
			}
			if err != nil {
				return err
			}
			s.gateway = gateway
		} else {
			gateway = s.gateway
		}
	}

	if pacedApp != nil {
		// Wait for this shard's identify bucket before dialing. The slot is
		// held until IDENTIFY is written, bounded by the dial and HELLO
		// timeouts so a hung connection cannot block the bucket.
		maxConcurrency := s.identifyMaxConcurrency
		holdLimit := 2 * gatewayStartupReadTimeout(s.Dialer)
		s.Unlock()
		slot, acquireErr := gatewayIdentifyLimiter.acquire(ctx, pacedApp, identifyShard, maxConcurrency, holdLimit)
		s.Lock()
		if slot != nil {
			pacedSlot = slot
			defer slot.release()
		}
		if s.gatewayOpen != gatewayOpen || reconnectCanceled(reconnectCancel) {
			return ErrWSNotFound
		}
		if acquireErr != nil {
			return acquireErr
		}
	}

	// Add the version and encoding to the URL
	gatewayURL := gateway
	gateway += "?v=" + APIVersion + "&encoding=json"

	// Connect to the Gateway
	s.log(LogInformational, "connecting to gateway %s", gateway)
	header := http.Header{}
	header.Add("accept-encoding", "zlib")
	dialer := gatewayDialer(s.Dialer)
	s.Unlock()
	wsConn, err := dialGateway(ctx, dialer, gateway, header)
	s.Lock()
	if s.gatewayOpen != gatewayOpen || reconnectCanceled(reconnectCancel) {
		if wsConn != nil {
			wsConn.Close()
		}
		if err == nil {
			err = ErrWSNotFound
		}
		return err
	}
	if err != nil {
		s.log(LogError, "error connecting to gateway %s, %s", s.gateway, err)
		sharedGatewayURL.drop(gatewayURL)
		s.gateway = "" // clear cached gateway
		return err
	}
	if s.wsConn != nil {
		wsConn.Close()
		err = ErrWSAlreadyOpen
		return err
	}
	s.wsConn = wsConn
	s.gatewaySendRateLimiter.reset(wsConn)

	wsConn.SetCloseHandler(func(code int, text string) error {
		return nil
	})
	applyWebsocketReadLimit(wsConn, s.maxGatewayMessageBytes())

	defer func() {
		// because of this, all code below must set err to the error
		// when exiting with an error :)  Maybe someone has a better
		// way :)
		if err != nil {
			if s.wsConn == wsConn {
				s.gatewaySendRateLimiter.stop(wsConn)
				s.stopListeningLocked()
				wsConn.Close()
				s.wsConn = nil
			}
		}
	}()

	// The first response from Discord should be an Op 10 (Hello) Packet.
	// When processed by onEvent the heartbeat goroutine will be started.
	s.Unlock()
	mt, m, err := s.readGatewayHello(wsConn)
	s.Lock()
	if s.gatewayOpen != gatewayOpen || s.wsConn != wsConn {
		if err == nil {
			err = ErrWSNotFound
		}
		return err
	}
	if err != nil {
		if shouldStartNewGatewaySessionOnClose(err) {
			s.resetGatewayResumeStateLocked()
		}
		return err
	}
	err = s.openGatewayControlEvent(mt, m, 10, false)
	if err != nil {
		return err
	}
	e, err := s.onEventForConnection(wsConn, mt, m)
	if err != nil {
		return err
	}
	if e.Operation != 10 {
		err = fmt.Errorf("expecting Op 10, got Op %d instead", e.Operation)
		return err
	}
	s.log(LogInformational, "Op 10 Hello Packet received from Discord")
	s.lastHeartbeatAck = time.Now()
	s.LastHeartbeatAck = s.lastHeartbeatAck.UTC()
	s.lastHeartbeatSent = time.Time{}
	s.LastHeartbeatSent = time.Time{}
	var h helloOp
	if err = json.Unmarshal(e.RawData, &h); err != nil {
		err = fmt.Errorf("error unmarshalling helloOp, %s", err)
		return err
	}
	if h.HeartbeatInterval <= 0 || h.HeartbeatInterval > maxGatewayHeartbeatIntervalMsec {
		err = fmt.Errorf("invalid gateway heartbeat interval %d", h.HeartbeatInterval)
		return err
	}

	// Now we send either an Op 2 Identity if this is a brand new
	// connection or Op 6 Resume if we are resuming an existing connection.
	if s.sessionID == "" && sequence == 0 {

		// Send Op 2 Identity Packet
		if pacedSlot != nil && !pacedSlot.beginSend() {
			err = errIdentifySlotExpired
			return err
		}
		err = s.identify(wsConn)
		if pacedSlot != nil {
			// Count the IDENTIFY as sent even if the write failed: Discord
			// may still have received it.
			pacedSlot.sent()
		}
		if err != nil {
			err = fmt.Errorf("error sending identify packet to gateway, %s, %s", s.gateway, err)
			return err
		}

	} else {

		// Send Op 6 Resume Packet
		p := resumePacket{}
		p.Op = 6
		p.Data.Token = s.Token
		p.Data.SessionID = s.sessionID
		p.Data.Sequence = sequence

		s.log(LogInformational, "sending resume packet to gateway")
		err = s.writeGatewayStartupPacket(wsConn, p)
		if err != nil {
			err = fmt.Errorf("error sending gateway resume packet, %s, %s", s.gateway, err)
			return err
		}

	}

	// A basic state is a hard requirement for Voice.
	// We create it here so the below READY/RESUMED packet can populate
	// the state :)
	// XXX: Move to New() func?
	if s.State == nil {
		state := NewState()
		state.TrackChannels = false
		state.TrackEmojis = false
		state.TrackMembers = false
		state.TrackRoles = false
		state.TrackVoice = false
		s.State = state
	}

	// Create listening chan outside of listen, as it needs to happen inside the
	// mutex lock and needs to exist before calling heartbeat and listen
	// go rountines.
	s.listening = make(chan interface{})

	// Start sending heartbeats after Hello while waiting for READY/RESUMED.
	s.startHeartbeatLocked(wsConn, s.listening, h.HeartbeatInterval*time.Millisecond)
	startupReadTimeout := gatewayStartupReadTimeout(s.Dialer)

	s.Unlock()
	e, err = s.waitForGatewayReady(wsConn, resuming, startupReadTimeout)
	s.Lock()
	if err != nil {
		return err
	}
	if s.wsConn == nil {
		err = ErrWSNotFound
		return err
	}
	if s.wsConn != wsConn {
		// A concurrent Close()+Open() replaced the connection; the
		// session belongs to the newer Open now.
		err = ErrWSAlreadyOpen
		return err
	}
	if e.Type != `READY` && e.Type != `RESUMED` {
		// This is not fatal, but it does not follow their API documentation.
		s.log(LogWarning, "Expected READY/RESUMED, instead got:\n%#v\n", e)
	}
	s.log(LogInformational, "First Packet:\n%#v\n", e)

	s.log(LogInformational, "We are now connected to Discord, emitting connect event")
	s.Unlock()
	s.handleEvent(connectEventType, &Connect{})
	s.Lock()
	if s.wsConn == nil {
		err = ErrWSNotFound
		return err
	}
	if s.wsConn != wsConn {
		// A concurrent Close()+Open() replaced the connection; the
		// session belongs to the newer Open now.
		err = ErrWSAlreadyOpen
		return err
	}

	// A VoiceConnections map is a hard requirement for Voice.
	// XXX: can this be moved to when opening a voice connection?
	if s.VoiceConnections == nil {
		s.log(LogInformational, "creating new VoiceConnections map")
		s.VoiceConnections = make(map[string]*VoiceConnection)
	}

	s.gatewayOpenedAt = time.Now()

	// Start reading messages from Discord.
	s.startListener(wsConn, s.listening)

	s.log(LogInformational, "exiting")
	return nil
}

func (s *Session) waitForGatewayReady(wsConn *websocket.Conn, allowDispatchReplay bool, startupReadTimeout time.Duration) (event *Event, err error) {
	if startupReadTimeout > 0 {
		defer func() {
			if clearErr := wsConn.SetReadDeadline(time.Time{}); err == nil && clearErr != nil {
				err = clearErr
			}
		}()
	}

	msgLimit := s.maxGatewayMessageBytes()
	inflateLimit := s.maxGatewayInflateBytes()
	applyWebsocketReadLimit(wsConn, msgLimit)

	var readBuffer gatewayReadBuffer
	defer readBuffer.release()
	releaseReadBuffer := readBuffer.release

	for {
		// Refresh the deadline for every message so it bounds the time
		// without data from the gateway rather than the total startup
		// duration; a healthy resume can replay events for longer than
		// the timeout.
		if startupReadTimeout > 0 {
			if err = wsConn.SetReadDeadline(time.Now().Add(startupReadTimeout)); err != nil {
				return nil, err
			}
		}

		mt, m, err := readBuffer.readMessageWithLimits(wsConn, msgLimit, inflateLimit)
		if err != nil {
			var corruptErr *gatewayCorruptFrameError
			if errors.As(err, &corruptErr) {
				err = corruptErr.err
			}
		}
		s.Lock()
		if s.wsConn != wsConn {
			s.Unlock()
			readBuffer.release()
			return nil, ErrWSNotFound
		}
		if err != nil {
			if shouldStartNewGatewaySessionOnClose(err) {
				s.resetGatewayResumeStateLocked()
			}
			s.Unlock()
			readBuffer.release()
			return nil, err
		}

		err = s.openGatewayControlEvent(mt, m, 0, allowDispatchReplay, "READY", "RESUMED")
		s.Unlock()
		if err != nil {
			readBuffer.release()
			return nil, err
		}

		e, err := s.onEventForConnectionReleasing(wsConn, mt, m, releaseReadBuffer)
		readBuffer.release()
		if err != nil {
			return e, err
		}
		if e != nil && e.Operation == 0 && (e.Type == "READY" || e.Type == "RESUMED") {
			return e, nil
		}
	}
}

func (s *Session) readGatewayHello(wsConn *websocket.Conn) (messageType int, message []byte, err error) {
	if timeout := gatewayStartupReadTimeout(s.Dialer); timeout > 0 {
		if err = wsConn.SetReadDeadline(time.Now().Add(timeout)); err != nil {
			return
		}
		defer func() {
			if clearErr := wsConn.SetReadDeadline(time.Time{}); err == nil && clearErr != nil {
				err = clearErr
			}
		}()
	}

	msgLimit := s.maxGatewayMessageBytes()
	applyWebsocketReadLimit(wsConn, msgLimit)
	return readGatewayMessageLimited(wsConn, msgLimit, s.maxGatewayInflateBytes())
}

func (s *Session) openGatewayControlEvent(messageType int, message []byte, expectedOperation int, allowDispatchBeforeExpected bool, expectedEventTypes ...string) error {
	e, err := s.parseGatewayMessage(messageType, message)
	if errors.Is(err, ErrPayloadTooLarge) {
		return err
	}
	if err != nil || e == nil {
		return nil
	}

	switch e.Operation {
	case 7:
		return fmt.Errorf("received Op 7 reconnect during open")
	case 9:
		var resumable bool
		if err := json.Unmarshal(e.RawData, &resumable); err != nil {
			// The session cannot safely be resumed when Discord's answer
			// cannot be interpreted, so force the next attempt to identify.
			s.resetGatewayResumeStateLocked()
			return fmt.Errorf("error unmarshalling invalid session event, %s", err)
		}
		if !resumable {
			s.resetGatewayResumeStateLocked()
		}
		return fmt.Errorf("received Op 9 invalid session during open")
	}

	if expectedOperation == 0 && (e.Operation == 1 || e.Operation == 11) {
		return nil
	}
	if e.Operation != expectedOperation {
		return fmt.Errorf("received Op %d during open, expected Op %d", e.Operation, expectedOperation)
	}
	if e.Operation == 0 {
		for _, expected := range expectedEventTypes {
			if e.Type == expected {
				return nil
			}
		}
		if allowDispatchBeforeExpected {
			return nil
		}
		return fmt.Errorf("received %s event during open", e.Type)
	}

	return nil
}

func peekGatewayEvent(messageType int, message []byte) (*Event, error) {
	return decodeGatewayEvent(messageType, message)
}

// maxPooledGatewayInflateBuffer keeps one large payload, such as READY or
// GUILD_CREATE, from pinning its inflate buffer in the pool.
const maxPooledGatewayInflateBuffer = 64 << 10

var gatewayInflateBufferPool = sync.Pool{New: func() interface{} { return new(gatewayInflateState) }}

// decodeGatewayEvent decodes one gateway payload, inflating it first when it
// is a zlib compressed binary message. A compressed payload is read to the
// end of its zlib stream, so a bad checksum or a truncated stream is an
// error. Event.RawData gets its own copy of the bytes, so the inflate buffer
// is reused once decoding returns.
func decodeGatewayEvent(messageType int, message []byte) (*Event, error) {
	return decodeGatewayEventWithLimit(messageType, message, DefaultMaxGatewayInflateBytes)
}

// parseGatewayMessage is decodeGatewayEvent with the session's limit. RawData
// may share memory with message.
func (s *Session) parseGatewayMessage(messageType int, message []byte) (*Event, error) {
	if messageType == websocket.BinaryMessage {
		return decodeGatewayEventWithLimit(messageType, message, s.maxGatewayInflateBytes())
	}
	return parseGatewayEvent(message)
}

func decodeGatewayEventWithLimit(messageType int, message []byte, inflateLimit int64) (*Event, error) {
	if messageType == websocket.BinaryMessage {
		state := gatewayInflateBufferPool.Get().(*gatewayInflateState)
		defer func() {
			state.br.Reset(nil)
			if state.buf.Cap() <= maxPooledGatewayInflateBuffer {
				state.buf.Reset()
				gatewayInflateBufferPool.Put(state)
			}
		}()
		state.br.Reset(message)
		z, err := acquireGatewayZlibReader(&state.br)
		if err != nil {
			return nil, err
		}
		data, _, err := readPooledOrLimited(z, &state.buf, maxPooledGatewayInflateBuffer, inflateLimit, "gateway inflate")
		if closeErr := releaseGatewayZlibReader(z); err == nil {
			err = closeErr
		}
		if err != nil {
			return nil, err
		}
		message = data
	}

	e, err := parseGatewayEvent(message)
	if e != nil {
		e.RawData = bytes.Clone(e.RawData)
	}
	return e, err
}

// startListener polls the websocket connection for events. It stops when the
// listening channel is closed or an error occurs.
//
// Decoding an event doubles the stack of its goroutine, and the runtime cannot
// shrink it while the goroutine waits in a TLS read. A connection spends nearly
// all of its life in that wait, so a new goroutine takes over from time to time.
func (s *Session) startListener(wsConn *websocket.Conn, listening <-chan interface{}) {
	s.log(LogInformational, "called")

	var listen func()
	listen = func() {
		if s.listenUntilRenewal(wsConn, listening) {
			go listen()
		}
	}
	go listen()
}

// largeGatewayMessage is the size from which one message is worth a new
// listener. Decoding that much JSON costs far more than a goroutine.
const largeGatewayMessage = 8 << 10

// listenUntilRenewal handles messages until the connection ends, or until it
// is a good time to continue on a new goroutine, which it reports. That is
// after a large message, such as GUILD_CREATE, and at the first heartbeat ACK
// that follows any other event.
func (s *Session) listenUntilRenewal(wsConn *websocket.Conn, listening <-chan interface{}) bool {
	msgLimit := s.maxGatewayMessageBytes()
	inflateLimit := s.maxGatewayInflateBytes()
	applyWebsocketReadLimit(wsConn, msgLimit)

	var readBuffer gatewayReadBuffer
	releaseReadBuffer := readBuffer.release

	handleReadErr := func(readErr error) {
		// Detect if we have been closed manually. If a Close() has already
		// happened, the websocket we are listening on will be different to
		// the current session.
		s.RLock()
		sameConnection := s.wsConn == wsConn
		gateway := s.gateway
		s.RUnlock()

		if sameConnection {
			s.log(LogWarning, "error reading from gateway %s websocket, %s", gateway, readErr)
			closeCode := websocket.CloseNormalClosure
			if errors.Is(readErr, ErrPayloadTooLarge) {
				closeCode = websocket.CloseMessageTooBig
			} else if shouldReconnectOnGatewayClose(readErr) {
				closeCode = websocket.CloseServiceRestart
			}

			// There has been an error reading, close the websocket so that
			// OnDisconnect event is emitted.
			closed, cancel, err := s.closeWithCodeForConnection(wsConn, closeCode, shouldStartNewGatewaySessionOnClose(readErr))
			if err != nil {
				s.log(LogWarning, "error closing session connection, %s", err)
			}
			if !closed {
				return
			}

			if !shouldReconnectOnGatewayClose(readErr) {
				s.log(LogInformational, "not reconnecting after terminal gateway close, %s", readErr)
				if !reconnectCanceled(cancel) {
					s.emitTerminalDisconnect(readErr)
				}
				return
			}

			s.log(LogInformational, "calling reconnect() now")
			s.reconnect(cancel)
		}
	}

	dispatched := false
	for {

		messageType, message, err := readBuffer.readMessageWithLimits(wsConn, msgLimit, inflateLimit)

		if err != nil {
			var corruptErr *gatewayCorruptFrameError
			if errors.As(err, &corruptErr) {
				s.log(LogError, "error decoding websocket message, %s", corruptErr.err)
				continue
			}
			handleReadErr(err)
			return false
		}

		select {

		case <-listening:
			readBuffer.release()
			return false

		default:
			// The buffer goes back to the pool as soon as the message is
			// decoded, before handlers run or an Op 7/Op 9 reconnects.
			size := len(message)
			e, eventErr := s.onEventForConnectionReleasing(wsConn, messageType, message, releaseReadBuffer)
			readBuffer.release()
			if eventErr != nil && errors.Is(eventErr, ErrPayloadTooLarge) {
				handleReadErr(eventErr)
				return false
			}
			if size >= largeGatewayMessage || (dispatched && e != nil && e.Operation == 11) {
				return true
			}
			dispatched = dispatched || (e != nil && e.Operation == 0)
		}
	}
}

// maxPooledGatewayReadBuffer keeps one large payload, such as READY or
// GUILD_CREATE, from pinning its read buffer in the pool.
const maxPooledGatewayReadBuffer = 64 << 10

var gatewayReadBufferPool = sync.Pool{New: func() interface{} { return new(bytes.Buffer) }}

// gatewayReadBuffer holds the pooled buffer for the message listen is
// handling. Idle connections hold no buffer.
type gatewayReadBuffer struct {
	buf *bytes.Buffer
}

// readMessage reads the next message into a pooled buffer using default size
// limits. The returned bytes are valid until release is called.
func (b *gatewayReadBuffer) readMessage(wsConn *websocket.Conn) (int, []byte, error) {
	return b.readMessageWithLimits(wsConn, DefaultMaxGatewayMessageBytes, DefaultMaxGatewayInflateBytes)
}

// readMessageWithLimits reads the next gateway message enforcing msgLimit on
// wire bytes and streaming zlib-compressed binary messages directly through
// inflateLimit without buffering the full compressed payload in memory.
func (b *gatewayReadBuffer) readMessageWithLimits(wsConn *websocket.Conn, msgLimit, inflateLimit int64) (int, []byte, error) {
	b.release()
	messageType, r, err := wsConn.NextReader()
	if err != nil {
		return messageType, nil, wrapReadLimitError(err, msgLimit, "gateway")
	}

	buf := gatewayReadBufferPool.Get().(*bytes.Buffer)
	if messageType == websocket.BinaryMessage {
		fr := acquireWSFrameReader(r, msgLimit)
		defer fr.release()
		z, zerr := acquireGatewayZlibReader(&fr.buffered)
		if zerr != nil {
			releasePooledBytesBuffer(&gatewayReadBufferPool, buf, maxPooledGatewayReadBuffer)
			if fr.transport != nil {
				return messageType, nil, fr.transport
			}
			return messageType, nil, &gatewayCorruptFrameError{err: zerr}
		}

		data, usedBuf, readErr := readPooledOrLimited(z, buf, maxPooledGatewayReadBuffer, inflateLimit, "gateway inflate")
		if closeErr := releaseGatewayZlibReader(z); readErr == nil {
			readErr = closeErr
		}
		if readErr != nil {
			releasePooledBytesBuffer(&gatewayReadBufferPool, buf, maxPooledGatewayReadBuffer)
			if fr.transport != nil {
				return messageType, nil, fr.transport
			}
			if errors.Is(readErr, ErrPayloadTooLarge) {
				return messageType, nil, readErr
			}
			return messageType, nil, &gatewayCorruptFrameError{err: readErr}
		}
		if drainErr := drainWSFrameReader(fr); drainErr != nil {
			releasePooledBytesBuffer(&gatewayReadBufferPool, buf, maxPooledGatewayReadBuffer)
			return messageType, nil, drainErr
		}
		if usedBuf {
			b.buf = buf
		} else {
			releasePooledBytesBuffer(&gatewayReadBufferPool, buf, maxPooledGatewayReadBuffer)
		}
		return websocket.TextMessage, data, nil
	}

	data, usedBuf, readErr := readPooledOrLimited(r, buf, maxPooledGatewayReadBuffer, msgLimit, "gateway")
	if readErr != nil {
		releasePooledBytesBuffer(&gatewayReadBufferPool, buf, maxPooledGatewayReadBuffer)
		return messageType, nil, readErr
	}
	if usedBuf {
		b.buf = buf
	} else {
		releasePooledBytesBuffer(&gatewayReadBufferPool, buf, maxPooledGatewayReadBuffer)
	}
	return messageType, data, nil
}

// release returns the buffer to the pool. It is safe to call more than once.
func (b *gatewayReadBuffer) release() {
	if b.buf == nil {
		return
	}
	releasePooledBytesBuffer(&gatewayReadBufferPool, b.buf, maxPooledGatewayReadBuffer)
	b.buf = nil
}

func shouldReconnectOnGatewayClose(err error) bool {
	return !websocket.IsCloseError(err, 4004, 4010, 4011, 4012, 4013, 4014)
}

// emitTerminalDisconnect tells handlers that the session stopped
// reconnecting, so callers need not infer it from a missing reconnect.
func (s *Session) emitTerminalDisconnect(err error) {
	event := &TerminalDisconnect{Err: err}
	var closeErr *websocket.CloseError
	if errors.As(err, &closeErr) {
		event.CloseCode = closeErr.Code
	}
	s.handleEvent(terminalDisconnectEventType, event)
}

func shouldStartNewGatewaySessionOnClose(err error) bool {
	return websocket.IsCloseError(err, 4003, 4005, 4007, 4009)
}

func shouldResetGatewayResumeStateOnCloseCode(closeCode int) bool {
	return closeCode == websocket.CloseNormalClosure || closeCode == websocket.CloseGoingAway
}

func (s *Session) resetGatewayResumeStateLocked() {
	s.resumeGatewayURL = ""
	s.sessionID = ""
	atomic.StoreInt64(s.sequence, 0)
}

type heartbeatOp struct {
	Op   int   `json:"op"`
	Data int64 `json:"d"`
}

type helloOp struct {
	HeartbeatInterval time.Duration `json:"heartbeat_interval"`
}

// maxGatewayHeartbeatIntervalMsec bounds the raw millisecond interval so
// that its conversion to time.Duration cannot overflow.
const maxGatewayHeartbeatIntervalMsec = time.Duration(1<<63-1) / time.Millisecond

// FailedHeartbeatAcks is the number of heartbeat intervals without an ACK that
// forces a connection restart. The time.Duration type is retained for source
// compatibility.
const FailedHeartbeatAcks time.Duration = time.Millisecond

var gatewayHeartbeatInitialJitter atomic.Value

func init() {
	gatewayHeartbeatInitialJitter.Store(randomGatewayHeartbeatInitialJitter)
}

// HeartbeatLatency returns the latency between heartbeat acknowledgement and heartbeat send.
func (s *Session) HeartbeatLatency() time.Duration {

	s.RLock()
	defer s.RUnlock()

	return s.lastHeartbeatAck.Sub(s.lastHeartbeatSent)

}

// startHeartbeatLocked sends regular heartbeats to Discord so it knows the
// client is still connected. If you do not send these heartbeats Discord will
// disconnect the websocket connection after a few seconds. A timer sends them,
// so an idle connection does not hold a goroutine for it.
func (s *Session) startHeartbeatLocked(wsConn *websocket.Conn, listening <-chan interface{}, interval time.Duration) {
	s.log(LogInformational, "called")

	delay := initialHeartbeatDelay(interval)
	next := time.Now().Add(delay)
	s.heartbeatTimer = time.AfterFunc(delay, func() {
		if !s.sendHeartbeat(wsConn, listening) {
			return
		}
		next = next.Add(interval)
		if now := time.Now(); !next.After(now) {
			// The process was paused. Skip the missed beats, and give Discord
			// a full interval to acknowledge this one.
			next = now.Add(interval)
		}
		s.Lock()
		// Close clears the connection and stops the timer under this lock.
		if s.wsConn == wsConn {
			s.heartbeatTimer.Reset(time.Until(next))
		}
		s.Unlock()
	})
}

// stopListeningLocked ends the listener and heartbeats of the current connection.
func (s *Session) stopListeningLocked() {
	if s.listening != nil {
		s.log(LogInformational, "closing listening channel")
		close(s.listening)
		s.listening = nil
	}
	if s.heartbeatTimer != nil {
		s.heartbeatTimer.Stop()
		s.heartbeatTimer = nil
	}
}

// sendHeartbeat sends one heartbeat, or restarts a connection that did not
// acknowledge the last one. It reports whether heartbeats should go on.
func (s *Session) sendHeartbeat(wsConn *websocket.Conn, listening <-chan interface{}) bool {
	if isListeningClosed(listening) {
		return false
	}

	s.RLock()
	lastAck := s.lastHeartbeatAck
	lastSent := s.lastHeartbeatSent
	gateway := s.gateway
	s.RUnlock()
	var err error
	missedAck := lastAck.Before(lastSent)
	if !missedAck {
		sequence := atomic.LoadInt64(s.sequence)
		s.log(LogDebug, "sending gateway websocket heartbeat seq %d", sequence)
		s.Lock()
		if s.wsConn != wsConn {
			s.Unlock()
			return false
		}
		s.lastHeartbeatSent = time.Now()
		s.LastHeartbeatSent = s.lastHeartbeatSent.UTC()
		s.Unlock()
		s.wsMutex.Lock()
		err = writeGatewayJSONWithDeadline(wsConn, heartbeatOp{1, sequence})
		s.wsMutex.Unlock()
	}
	if err != nil || missedAck {
		if isListeningClosed(listening) {
			return false
		}
		if err != nil {
			s.log(LogError, "error sending heartbeat to gateway %s, %s", gateway, err)
		} else {
			s.log(LogError, "haven't gotten a heartbeat ACK for heartbeat sent %v ago, triggering a reconnection", time.Since(lastSent))
		}
		closed, cancel, _ := s.closeWithCodeForConnection(wsConn, websocket.CloseServiceRestart, false)
		if closed {
			s.reconnect(cancel)
		}
		return false
	}
	s.Lock()
	defer s.Unlock()
	if s.wsConn != wsConn {
		return false
	}
	s.DataReady = true
	return true
}

func initialHeartbeatDelay(interval time.Duration) time.Duration {
	return gatewayHeartbeatInitialJitter.Load().(func(time.Duration) time.Duration)(interval)
}

func randomGatewayHeartbeatInitialJitter(heartbeatInterval time.Duration) time.Duration {
	if heartbeatInterval <= 0 {
		return 0
	}

	n, err := rand.Int(rand.Reader, big.NewInt(int64(heartbeatInterval)))
	if err != nil {
		return 0
	}

	return time.Duration(n.Int64())
}

func isListeningClosed(listening <-chan interface{}) bool {
	select {
	case <-listening:
		return true
	default:
		return false
	}
}

// UpdateStatusData is provided to UpdateStatusComplex()
type UpdateStatusData struct {
	IdleSince  *int        `json:"since"`
	Activities []*Activity `json:"activities"`
	AFK        bool        `json:"afk"`
	Status     string      `json:"status"`
}

type updateStatusOp struct {
	Op   int              `json:"op"`
	Data UpdateStatusData `json:"d"`
}

func newUpdateStatusData(idle int, activityType ActivityType, name, url string) *UpdateStatusData {
	usd := &UpdateStatusData{
		Status: "online",
	}

	if idle > 0 {
		usd.IdleSince = &idle
		usd.Status = "idle"
	}

	if name != "" {
		usd.Activities = []*Activity{{
			Name: name,
			Type: activityType,
			URL:  url,
		}}
	}

	return usd
}

// UpdateGameStatus is used to update the user's status.
// If idle>0 then set status to idle.
// If name!="" then set game.
// if otherwise, set status to active, and no activity.
func (s *Session) UpdateGameStatus(idle int, name string) (err error) {
	return s.UpdateStatusComplex(*newUpdateStatusData(idle, ActivityTypeGame, name, ""))
}

// UpdateWatchStatus is used to update the user's watch status.
// If idle>0 then set status to idle.
// If name!="" then set movie/stream.
// if otherwise, set status to active, and no activity.
func (s *Session) UpdateWatchStatus(idle int, name string) (err error) {
	return s.UpdateStatusComplex(*newUpdateStatusData(idle, ActivityTypeWatching, name, ""))
}

// UpdateStreamingStatus is used to update the user's streaming status.
// If idle>0 then set status to idle.
// If name!="" then set game.
// If name!="" and url!="" then set the status type to streaming with the URL set.
// if otherwise, set status to active, and no game.
func (s *Session) UpdateStreamingStatus(idle int, name string, url string) (err error) {
	gameType := ActivityTypeGame
	if url != "" {
		gameType = ActivityTypeStreaming
	}
	return s.UpdateStatusComplex(*newUpdateStatusData(idle, gameType, name, url))
}

// UpdateListeningStatus is used to set the user to "Listening to..."
// If name!="" then set to what user is listening to
// Else, set user to active and no activity.
func (s *Session) UpdateListeningStatus(name string) (err error) {
	return s.UpdateStatusComplex(*newUpdateStatusData(0, ActivityTypeListening, name, ""))
}

// UpdateCustomStatus is used to update the user's custom status.
// If state!="" then set the custom status.
// Else, set user to active and remove the custom status.
func (s *Session) UpdateCustomStatus(state string) (err error) {
	data := UpdateStatusData{
		Status: "online",
	}

	if state != "" {
		// Discord requires a non-empty activity name, therefore we provide "Custom Status" as a placeholder.
		data.Activities = []*Activity{{
			Name:  "Custom Status",
			Type:  ActivityTypeCustom,
			State: state,
		}}
	}

	return s.UpdateStatusComplex(data)
}

// UpdateStatusComplex allows for sending the raw status update data untouched by discordgo.
func (s *Session) UpdateStatusComplex(usd UpdateStatusData) (err error) {
	// The comment does say "untouched by discordgo", but we might need to lie a bit here.
	// The Discord documentation lists `activities` as being nullable, but in practice this
	// doesn't seem to be the case. I had filed an issue about this at
	// https://github.com/discord/discord-api-docs/issues/2559, but as of writing this
	// haven't had any movement on it, so at this point I'm assuming this is an error,
	// and am fixing this bug accordingly. Because sending `null` for `activities` instantly
	// disconnects us, I think that disallowing it from being sent in `UpdateStatusComplex`
	// isn't that big of an issue.
	if usd.Activities == nil {
		usd.Activities = make([]*Activity, 0)
	}

	return s.gatewayWriteJSON(updateStatusOp{3, usd})
}

type requestGuildMembersData struct {
	GuildID   string    `json:"guild_id"`
	Query     *string   `json:"query,omitempty"`
	UserIDs   *[]string `json:"user_ids,omitempty"`
	Limit     int       `json:"limit"`
	Nonce     string    `json:"nonce,omitempty"`
	Presences bool      `json:"presences"`
}

type requestGuildMembersOp struct {
	Op   int                     `json:"op"`
	Data requestGuildMembersData `json:"d"`
}

type requestSoundboardSoundsData struct {
	GuildIDs []string `json:"guild_ids"`
}

type requestSoundboardSoundsOp struct {
	Op   int                         `json:"op"`
	Data requestSoundboardSoundsData `json:"d"`
}

// RequestSoundboardSounds requests soundboard sounds for the given guilds from the gateway.
// The gateway responds with SoundboardSounds events.
// guildIDs : IDs of guilds to request soundboard sounds for.
func (s *Session) RequestSoundboardSounds(guildIDs []string) error {
	data := requestSoundboardSoundsData{GuildIDs: guildIDs}
	return s.gatewayWriteJSON(requestSoundboardSoundsOp{31, data})
}

type requestChannelInfoData struct {
	GuildID string   `json:"guild_id"`
	Fields  []string `json:"fields"`
}

type requestChannelInfoOp struct {
	Op   int                    `json:"op"`
	Data requestChannelInfoData `json:"d"`
}

// RequestChannelInfo requests ephemeral channel data for a guild from the gateway.
// The gateway responds with a ChannelInfo event.
// guildID : ID of guild to request channel info for.
// fields  : Channel info fields to request, such as "status" or "voice_start_time".
func (s *Session) RequestChannelInfo(guildID string, fields []string) error {
	data := requestChannelInfoData{
		GuildID: guildID,
		Fields:  fields,
	}
	return s.gatewayWriteJSON(requestChannelInfoOp{43, data})
}

// RequestGuildMembers requests guild members from the gateway
// The gateway responds with GuildMembersChunk events
// guildID   : Single Guild ID to request members of
// query     : String that username starts with, leave empty to return all members
// limit     : Max number of items to return, or 0 to request all members matched
// nonce     : Nonce to identify the Guild Members Chunk response
// presences : Whether to request presences of guild members
func (s *Session) RequestGuildMembers(guildID, query string, limit int, nonce string, presences bool) error {
	data := requestGuildMembersData{
		GuildID:   guildID,
		Query:     &query,
		Limit:     limit,
		Nonce:     nonce,
		Presences: presences,
	}
	return s.requestGuildMembers(data)
}

// RequestGuildMembersList requests guild members from the gateway
// The gateway responds with GuildMembersChunk events
// guildID   : Single Guild ID to request members of
// userIDs   : IDs of users to fetch
// limit     : Max number of items to return, or 0 to request all members matched
// nonce     : Nonce to identify the Guild Members Chunk response
// presences : Whether to request presences of guild members
func (s *Session) RequestGuildMembersList(guildID string, userIDs []string, limit int, nonce string, presences bool) error {
	data := requestGuildMembersData{
		GuildID:   guildID,
		UserIDs:   &userIDs,
		Limit:     limit,
		Nonce:     nonce,
		Presences: presences,
	}
	return s.requestGuildMembers(data)
}

// RequestGuildMembersBatch requests guild members from the gateway
// The gateway responds with GuildMembersChunk events
// guildID   : Slice of guild IDs to request members of
// query     : String that username starts with, leave empty to return all members
// limit     : Max number of items to return, or 0 to request all members matched
// nonce     : Nonce to identify the Guild Members Chunk response
// presences : Whether to request presences of guild members
//
// NOTE: this function is deprecated, please use RequestGuildMembers instead
func (s *Session) RequestGuildMembersBatch(guildIDs []string, query string, limit int, nonce string, presences bool) (err error) {
	// Discord only accepts one guild_id per opcode 8 request.
	for _, guildID := range guildIDs {
		data := requestGuildMembersData{
			GuildID:   guildID,
			Query:     &query,
			Limit:     limit,
			Nonce:     nonce,
			Presences: presences,
		}
		if err = s.requestGuildMembers(data); err != nil {
			return
		}
	}
	return
}

// RequestGuildMembersBatchList requests guild members from the gateway
// The gateway responds with GuildMembersChunk events
// guildID   : Slice of guild IDs to request members of
// userIDs   : IDs of users to fetch
// limit     : Max number of items to return, or 0 to request all members matched
// nonce     : Nonce to identify the Guild Members Chunk response
// presences : Whether to request presences of guild members
//
// NOTE: this function is deprecated, please use RequestGuildMembersList instead
func (s *Session) RequestGuildMembersBatchList(guildIDs []string, userIDs []string, limit int, nonce string, presences bool) (err error) {
	// Discord only accepts one guild_id per opcode 8 request.
	for _, guildID := range guildIDs {
		data := requestGuildMembersData{
			GuildID:   guildID,
			UserIDs:   &userIDs,
			Limit:     limit,
			Nonce:     nonce,
			Presences: presences,
		}
		if err = s.requestGuildMembers(data); err != nil {
			return
		}
	}
	return
}

// GatewayWriteStruct allows for sending raw gateway structs over the gateway.
func (s *Session) GatewayWriteStruct(data interface{}) (err error) {
	return s.gatewayWriteJSON(data)
}

func (s *Session) gatewayWriteJSON(data interface{}) (err error) {
	s.RLock()
	wsConn := s.wsConn
	s.RUnlock()
	if wsConn == nil {
		return ErrWSNotFound
	}
	_, presence := data.(updateStatusOp)
	if presence {
		s.gatewaySendRateLimiter.presenceMu.Lock()
		defer s.gatewaySendRateLimiter.presenceMu.Unlock()
	}
	if !s.gatewaySendRateLimiter.acquire(wsConn, presence) {
		return ErrWSNotFound
	}

	err = s.writeGatewayJSON(wsConn, data)
	if err == nil && presence {
		limiter := &s.gatewaySendRateLimiter
		limiter.mu.Lock()
		if limiter.connection == wsConn {
			// Admission may precede the actual write by a socket or mutex
			// delay. Keep the slot occupied until 20 seconds after completion.
			last := (limiter.presenceNext + gatewayPresenceRateLimit - 1) % gatewayPresenceRateLimit
			limiter.presenceSentAt[last] = limiter.timeNow()
		}
		limiter.mu.Unlock()
	}
	return err
}

func (s *Session) writeGatewayJSON(wsConn *websocket.Conn, data interface{}) (err error) {
	s.wsMutex.Lock()
	defer s.wsMutex.Unlock()

	s.RLock()
	current := s.wsConn == wsConn
	s.RUnlock()
	if !current {
		return ErrWSNotFound
	}

	return writeGatewayJSONWithDeadline(wsConn, data)
}

func (s *Session) requestGuildMembers(data requestGuildMembersData) (err error) {
	s.log(LogInformational, "called")

	return s.gatewayWriteJSON(requestGuildMembersOp{8, data})
}

// onEvent is the "event handler" for all messages received on the
// Discord Gateway API websocket connection.
//
// If you use the AddHandler() function to register a handler for a
// specific event this function will pass the event along to that handler.
//
// If you use the AddHandler() function to register a handler for the
// "OnEvent" event then all events will be passed to that handler.
func (s *Session) onEvent(messageType int, message []byte) (*Event, error) {
	s.RLock()
	wsConn := s.wsConn
	s.RUnlock()
	return s.onEventForConnection(wsConn, messageType, message)
}

func (s *Session) onEventForConnection(wsConn *websocket.Conn, messageType int, message []byte) (*Event, error) {
	return s.onEventForConnectionReleasing(wsConn, messageType, message, nil)
}

// onEventForConnectionReleasing is onEventForConnection for a message in a
// buffer the caller reuses. It calls release, when not nil, as soon as the
// buffer is no longer needed: before a reconnect and before handlers that run
// in this goroutine. Otherwise the caller releases it after the return.
func (s *Session) onEventForConnectionReleasing(wsConn *websocket.Conn, messageType int, message []byte, release func()) (*Event, error) {

	// Decode the event into an Event struct, inflating it first if needed.
	e, err := s.parseGatewayMessage(messageType, message)
	if err != nil {
		s.log(LogError, "error decoding websocket message, %s", err)
		return e, err
	}
	if e == nil {
		err = fmt.Errorf("invalid gateway event")
		s.log(LogError, "error decoding websocket message, %s", err)
		return nil, err
	}
	if release != nil && e.Operation != 0 {
		// Non-dispatch payloads are small, so the code below gets a copy.
		// The unknown Op warning logs the raw message.
		e.RawData = bytes.Clone(e.RawData)
		if s.LogLevel >= LogWarning {
			message = bytes.Clone(message)
		}
		release()
	}

	// Redacting the payload is expensive; skip it unless the message
	// would actually be logged.
	if s.LogLevel >= LogDebug {
		s.log(LogDebug, "Op: %d, Seq: %d, Type: %s, Data: %s\n\n", e.Operation, e.Sequence, e.Type, redactedGatewayData(e.RawData))
	}

	// Ping request.
	// Must respond with a heartbeat packet within 5 seconds
	if e.Operation == 1 {
		s.log(LogInformational, "sending heartbeat in response to Op1")

		sentAt := time.Now()
		if wsConn == nil {
			return e, ErrWSNotFound
		}
		err = s.writeGatewayJSON(wsConn, heartbeatOp{1, atomic.LoadInt64(s.sequence)})
		if err != nil {
			s.log(LogError, "error sending heartbeat in response to Op1")
			return e, err
		}
		s.Lock()
		if s.wsConn == wsConn && s.lastHeartbeatSent.Before(sentAt) {
			s.lastHeartbeatSent = sentAt
			s.LastHeartbeatSent = sentAt.UTC()
		}
		s.Unlock()

		return e, nil
	}

	// Reconnect
	// Must immediately disconnect from gateway and reconnect to new gateway.
	if e.Operation == 7 {
		s.log(LogInformational, "Closing and reconnecting in response to Op7")
		closed, cancel, _ := s.closeWithCodeForConnection(wsConn, websocket.CloseServiceRestart, false)
		if !closed {
			return e, nil
		}
		s.reconnect(cancel)
		return e, nil
	}

	// Invalid Session
	// Must respond with a Identify packet.
	if e.Operation == 9 {
		s.log(LogInformational, "Closing and reconnecting in response to Op9")

		var resumable bool
		err = json.Unmarshal(e.RawData, &resumable)
		if err != nil {
			s.log(LogError, "error unmarshalling invalid session event, %s", err)
		}

		// If Discord sends an invalid payload, discard the session rather
		// than leaving the gateway closed or repeatedly attempting a resume
		// that cannot be known to be valid.
		// Reset resume state atomically with the owning connection's close.
		closed, cancel, _ := s.closeWithCodeForConnection(wsConn, websocket.CloseServiceRestart, err != nil || !resumable)
		if !closed {
			return e, err
		}

		s.reconnect(cancel)
		return e, err
	}

	if e.Operation == 10 {
		// Op10 is handled by Open()
		return e, nil
	}

	if e.Operation == 11 {
		s.Lock()
		if s.wsConn != wsConn {
			s.Unlock()
			return e, nil
		}
		s.lastHeartbeatAck = time.Now()
		s.LastHeartbeatAck = s.lastHeartbeatAck.UTC()
		s.Unlock()
		s.log(LogDebug, "got heartbeat ACK")
		return e, nil
	}

	// Do not try to Dispatch a non-Dispatch Message
	if e.Operation != 0 {
		// But we probably should be doing something with them.
		// TEMP
		if s.LogLevel >= LogWarning {
			s.log(LogWarning, "unknown Op: %d, Seq: %d, Type: %s, Data: %s, message: %s", e.Operation, e.Sequence, e.Type, redactedGatewayData(e.RawData), redactedGatewayData(message))
		}
		return e, nil
	}

	s.dispatchGatewayEvent(wsConn, e, release)
	return e, nil
}

// dispatchGatewayEvent applies a dispatch to the session and its state and
// passes it to the registered handlers. e.RawData may be part of a buffer the
// caller reuses, so only handlers that receive e get a copy of it.
func (s *Session) dispatchGatewayEvent(wsConn *websocket.Conn, e *Event, release func()) {
	ownsRawData := false
	if release != nil {
		defer func() {
			if !ownsRawData {
				e.RawData = nil
			}
		}()
	}

	// Skip the typed decode when nothing will read the struct.
	eh, registered := registeredInterfaceProviders[e.Type]
	decode := decodeAll
	if registered {
		decode = s.dispatchDecode(e.Type)
	}
	if decode == decodeMessageIDs {
		if m := scanMessageIDs(e.RawData); m != nil {
			e.Struct = &MessageCreate{Message: m}
		} else {
			decode = decodeAll
		}
	}
	decodeStruct := func() {
		decode = decodeAll
		e.Struct = eh.New()

		// Attempt to unmarshal our event.
		if err := unmarshalGatewayStruct(e.RawData, e.Struct); err != nil {
			s.log(LogError, "error unmarshalling %s event, %s", e.Type, err)
		}
	}
	if registered && decode == decodeAll {
		decodeStruct()
	}

	// Decode before locking, then apply sequence and internal state atomically
	// with the connection ownership check. Close/Open may replace the socket
	// while an old reader is decoding its final dispatch.
	s.Lock()
	if decode < s.stateDecodeLocked(e.Type) {
		// A State setting changed since the check.
		s.Unlock()
		decodeStruct()
		s.Lock()
	}
	if s.wsConn != wsConn {
		s.Unlock()
		return
	}
	atomic.StoreInt64(s.sequence, e.Sequence)
	var stateErr error
	if e.Struct != nil {
		if r, ok := e.Struct.(*Ready); ok && r != nil {
			s.onReadyLocked(r)
		}
		if update, ok := e.Struct.(*VoiceServerUpdate); ok {
			s.queueVoiceServerUpdate(wsConn, update)
		}
		if update, ok := e.Struct.(*VoiceStateUpdate); ok {
			s.callEventHandler(&eventHandlerInstance{voiceStateUpdateEventHandler((*Session).onVoiceStateUpdateLocked)}, update)
		}
		stateErr = s.onInterfaceData(e.Struct)
	}
	s.Unlock()
	if stateErr != nil {
		s.log(LogDebug, "error dispatching internal event, %s", stateErr)
	}
	if decode != decodeAll {
		if decode == decodeNever || !s.hasDispatchHandlers(e.Type) {
			return
		}
		// A handler was added since the check. It must not see a known event
		// with a nil or partial Struct, nor without the guild IDs that are
		// filled in along the way.
		partial, _ := e.Struct.(*MessageCreate)
		decodeStruct()
		if m, ok := e.Struct.(*MessageCreate); ok && partial != nil {
			// State has this message already.
			if m.Message != nil && m.GuildID == "" {
				m.GuildID = partial.GuildID
			}
		} else {
			s.Lock()
			stateErr = s.onInterfaceData(e.Struct)
			s.Unlock()
			if stateErr != nil {
				s.log(LogDebug, "error dispatching internal event, %s", stateErr)
			}
		}
	}

	if release != nil && s.SyncEvents {
		// Handlers run here and may block for long. Do not hold the buffer.
		e.RawData = bytes.Clone(e.RawData)
		ownsRawData = true
		release()
	}

	if e.Struct != nil {
		// Send event to any registered event handlers for it's type.
		// Because the above doesn't cancel this, in case of an error
		// the struct could be partially populated or at default values.
		// However, most errors are due to a single field and I feel
		// it's better to pass along what we received than nothing at all.
		// TODO: Think about that decision :)
		// Either way, READY events must fire, even with errors.
		// Application callbacks may acquire the session lock or call Close.
		s.handle(interfaceEventType, e.Struct)
		s.handle(e.Type, e.Struct)
	} else if s.LogLevel >= LogWarning {
		s.log(LogWarning, "unknown event: Op: %d, Seq: %d, Type: %s, Data: %s", e.Operation, e.Sequence, e.Type, redactedGatewayData(e.RawData))
	}

	// For legacy reasons, we send the raw event also, this could be useful for handling unknown events.
	for _, t := range [...]string{interfaceEventType, eventEventType} {
		handlers, onceHandlers := s.eventHandlers(t)
		if !ownsRawData && len(handlers)+len(onceHandlers) > 0 {
			e.RawData = bytes.Clone(e.RawData)
			ownsRawData = true
		}
		s.callEventHandlers(handlers, onceHandlers, e)
	}
}

// dispatchDecode is how much of a dispatch has to be decoded.
type dispatchDecode int

const (
	// decodeNever is for events that State has no use for. They go to no
	// handler that is added after the check.
	decodeNever dispatchDecode = iota
	// decodeNothing is for events that State ignores with its current settings.
	decodeNothing
	decodeMessageIDs
	decodeAll
)

// stateIgnoredEventTypes are registered dispatch types State.OnInterface has
// no case for. READY and VOICE_SERVER_UPDATE are left out because the session
// always consumes them. TestStateIgnoredEventTypesAreIgnoredByState guards the
// list against State gaining a case for one of these types.
var stateIgnoredEventTypes = map[string]bool{
	applicationCommandPermissionsUpdateEventType: true,
	autoModerationActionExecutionEventType:       true,
	autoModerationRuleCreateEventType:            true,
	autoModerationRuleDeleteEventType:            true,
	autoModerationRuleUpdateEventType:            true,
	channelInfoEventType:                         true,
	entitlementCreateEventType:                   true,
	entitlementDeleteEventType:                   true,
	entitlementUpdateEventType:                   true,
	guildAuditLogEntryCreateEventType:            true,
	guildBanAddEventType:                         true,
	guildBanRemoveEventType:                      true,
	guildIntegrationsUpdateEventType:             true,
	integrationCreateEventType:                   true,
	integrationDeleteEventType:                   true,
	integrationUpdateEventType:                   true,
	interactionCreateEventType:                   true,
	inviteCreateEventType:                        true,
	inviteDeleteEventType:                        true,
	presencesReplaceEventType:                    true,
	rateLimitedEventType:                         true,
	resumedEventType:                             true,
	subscriptionCreateEventType:                  true,
	subscriptionDeleteEventType:                  true,
	subscriptionUpdateEventType:                  true,
	typingStartEventType:                         true,
	voiceChannelEffectSendEventType:              true,
	voiceChannelStartTimeUpdateEventType:         true,
	voiceChannelStatusUpdateEventType:            true,
	webhooksUpdateEventType:                      true,
}

// dispatchDecode reports what will read the typed struct for a dispatch of
// type t: the session's own READY and voice handling, the state cache, or any
// typed, interface{}, or *Event handler, including once handlers. The handler
// check is one read under handlersMu, the same lock add and remove take, so it
// sees a consistent set of handlers. *Event handlers force decoding, so
// Event.Struct is never nil for a registered type when they run.
func (s *Session) dispatchDecode(t string) dispatchDecode {
	switch t {
	case readyEventType, voiceStateUpdateEventType, voiceServerUpdateEventType:
		return decodeAll
	}
	if s.hasDispatchHandlers(t) {
		return decodeAll
	}
	if stateIgnoredEventTypes[t] {
		return decodeNever
	}
	if !s.TryRLock() {
		// Someone may be changing the State settings. Decoding everything is
		// always right.
		return decodeAll
	}
	defer s.RUnlock()
	return s.stateDecodeLocked(t)
}

// stateDecodeLocked reports how much of a dispatch the state cache reads.
// Requires s.RLock.
func (s *Session) stateDecodeLocked(t string) dispatchDecode {
	if !s.StateEnabled || s.State == nil {
		return decodeNever
	}
	return s.State.dispatchDecode(t)
}

func (s *Session) hasDispatchHandlers(t string) bool {
	s.handlersMu.RLock()
	defer s.handlersMu.RUnlock()
	return len(s.handlers[t]) > 0 || len(s.onceHandlers[t]) > 0 ||
		len(s.handlers[interfaceEventType]) > 0 || len(s.onceHandlers[interfaceEventType]) > 0 ||
		len(s.handlers[eventEventType]) > 0 || len(s.onceHandlers[eventEventType]) > 0
}

// dispatchDecode reports what OnInterface reads from a dispatch of type t with
// the current settings. TestStateDispatchDecodeMatchesOnInterface guards it.
func (s *State) dispatchDecode(t string) dispatchDecode {
	if stateIgnoredEventTypes[t] {
		return decodeNever
	}
	used := true
	switch t {
	case messageCreateEventType:
		if s.MaxMessageCount == 0 {
			return decodeMessageIDs
		}
	case messageUpdateEventType, messageDeleteEventType, messageDeleteBulkEventType,
		messagePollVoteAddEventType, messagePollVoteRemoveEventType:
		used = s.MaxMessageCount != 0
	case messageReactionAddEventType, messageReactionRemoveEventType,
		messageReactionRemoveAllEventType, messageReactionRemoveEmojiEventType:
		used = s.MaxMessageCount != 0 && s.TrackMessageReactions
	case presenceUpdateEventType, guildMembersChunkEventType:
		used = s.TrackPresences || s.TrackMembers
	case guildMemberUpdateEventType:
		used = s.TrackMembers
	case guildRoleCreateEventType, guildRoleUpdateEventType, guildRoleDeleteEventType:
		used = s.TrackRoles
	case guildEmojisUpdateEventType:
		used = s.TrackEmojis
	case guildStickersUpdateEventType:
		used = s.TrackStickers
	case channelCreateEventType, channelUpdateEventType:
		used = s.TrackChannels
	case channelDeleteEventType, channelPinsUpdateEventType:
		used = s.TrackChannels || s.TrackThreads
	case threadUpdateEventType, threadDeleteEventType, threadListSyncEventType:
		used = s.TrackThreads
	case threadMemberUpdateEventType, threadMembersUpdateEventType:
		used = s.TrackThreads && s.TrackThreadMembers
	}
	if used {
		return decodeAll
	}
	return decodeNothing
}

func redactedGatewayData(data []byte) string {
	var v interface{}
	if err := json.Unmarshal(data, &v); err != nil {
		return string(data)
	}

	redactGatewayValue(v)

	b, err := json.Marshal(v)
	if err != nil {
		return string(data)
	}

	return string(b)
}

func redactGatewayValue(v interface{}) {
	switch value := v.(type) {
	case map[string]interface{}:
		for k, nested := range value {
			if isGatewaySecretKey(k) {
				value[k] = "[REDACTED]"
				continue
			}
			redactGatewayValue(nested)
		}
	case []interface{}:
		for _, nested := range value {
			redactGatewayValue(nested)
		}
	}
}

func isGatewaySecretKey(key string) bool {
	switch key {
	case "token", "access_token", "refresh_token":
		return true
	}

	return false
}

// ------------------------------------------------------------------------------------------------
// Code related to voice connections that initiate over the data websocket
// ------------------------------------------------------------------------------------------------

type voiceChannelJoinData struct {
	GuildID   *string `json:"guild_id"`
	ChannelID *string `json:"channel_id"`
	SelfMute  bool    `json:"self_mute"`
	SelfDeaf  bool    `json:"self_deaf"`
}

type voiceChannelJoinOp struct {
	Op   int                  `json:"op"`
	Data voiceChannelJoinData `json:"d"`
}

// ChannelVoiceJoin joins the session user to a voice channel.
//
//	gID     : Guild ID of the channel to join.
//	cID     : Channel ID of the channel to join.
//	mute    : If true, you will be set to muted upon joining.
//	deaf    : If true, you will be set to deafened upon joining.
func (s *Session) ChannelVoiceJoin(gID, cID string, mute, deaf bool) (voice *VoiceConnection, err error) {
	voice, _, err = s.channelVoiceJoin(gID, cID, mute, deaf, nil, 0)
	return
}

// channelVoiceJoin limits automatic recovery to its registered connection and request version.
// A nil retryVoice allows an explicit join to create a replacement.
// The returned version binds recovery's reset to this join attempt.
func (s *Session) channelVoiceJoin(gID, cID string, mute, deaf bool, retryVoice *VoiceConnection, retryVersion uint64) (voice *VoiceConnection, joinVersion uint64, err error) {

	s.log(LogInformational, "called")
	s.voiceMutex.Lock()

	var previousClose <-chan struct{}
	// A disconnect unregisters its connection before writing to the
	// gateway. Select and configure a registered connection in a loop
	// so a join racing that teardown switches to a replacement.
	for {
		s.Lock()
		if retryVoice != nil && s.VoiceConnections[gID] != retryVoice {
			s.Unlock()
			s.voiceMutex.Unlock()
			return nil, 0, ErrWSNotFound
		}
		if s.VoiceConnections == nil {
			s.VoiceConnections = make(map[string]*VoiceConnection)
		}
		voice = s.VoiceConnections[gID]
		if voice == nil {
			voice = &VoiceConnection{}
			s.VoiceConnections[gID] = voice
		}
		s.Unlock()

		voice.Lock()
		if retryVoice != nil && voice.joinVersion != retryVersion {
			voice.Unlock()
			s.voiceMutex.Unlock()
			return nil, retryVersion, ErrWSNotFound
		}
		if voice.disconnecting {
			voice.Unlock()

			s.Lock()
			if s.VoiceConnections[gID] == voice {
				delete(s.VoiceConnections, gID)
			}
			s.Unlock()
			continue
		}
		if voice.ChannelID != cID {
			voice.joinPreviousClose = voice.close
		}
		previousClose = voice.joinPreviousClose
		voice.GuildID = gID
		voice.ChannelID = cID
		voice.deaf = deaf
		voice.mute = mute
		voice.session = s
		voice.joinVersion++
		joinVersion = voice.joinVersion
		voice.Unlock()

		s.RLock()
		registered := s.VoiceConnections[gID] == voice
		s.RUnlock()
		voice.RLock()
		disconnecting := voice.disconnecting
		voice.RUnlock()
		if !registered || disconnecting {
			continue
		}

		err = s.channelVoiceJoinManual(gID, cID, mute, deaf)
		break
	}
	s.voiceMutex.Unlock()

	if err != nil {
		return
	}

	// doesn't exactly work perfect yet.. TODO
	err = voice.waitUntilConnected(cID, previousClose)
	if err != nil {
		s.log(LogWarning, "error waiting for voice to connect, %s", err)
		// Channel changes commit their join version after the gateway write.
		// Serialize cleanup with that commit before checking ownership.
		s.voiceMutex.Lock()
		voice.closeWithJoinVersion(&joinVersion)
		s.voiceMutex.Unlock()
		return
	}

	return
}

// ChannelVoiceJoinManual initiates a voice session to a voice channel, but does not complete it.
//
// This should only be used when the VoiceServerUpdate will be intercepted and used elsewhere.
//
//	gID     : Guild ID of the channel to join.
//	cID     : Channel ID of the channel to join, leave empty to disconnect.
//	mute    : If true, you will be set to muted upon joining.
//	deaf    : If true, you will be set to deafened upon joining.
func (s *Session) ChannelVoiceJoinManual(gID, cID string, mute, deaf bool) (err error) {

	s.log(LogInformational, "called")
	s.voiceMutex.Lock()
	err = s.channelVoiceJoinManual(gID, cID, mute, deaf)
	s.voiceMutex.Unlock()
	return
}

// channelVoiceJoinManual sends a voice state update.
// The caller must hold voiceMutex.
func (s *Session) channelVoiceJoinManual(gID, cID string, mute, deaf bool) (err error) {
	var channelID *string
	if cID == "" {
		channelID = nil
	} else {
		channelID = &cID
	}

	// Send the request to Discord that we want to join the voice channel
	data := voiceChannelJoinOp{4, voiceChannelJoinData{&gID, channelID, mute, deaf}}
	return s.gatewayWriteJSON(data)
}

// onVoiceStateUpdate handles Voice State Update events on the data websocket.
func (s *Session) onVoiceStateUpdate(st *VoiceStateUpdate) {
	s.RLock()
	defer s.RUnlock()
	s.onVoiceStateUpdateLocked(st)
}

// onVoiceStateUpdateLocked applies voice fields in dispatch order. The caller
// holds the session lock so a replacement cannot change the selected connection.
func (s *Session) onVoiceStateUpdateLocked(st *VoiceStateUpdate) {
	if st == nil || st.VoiceState == nil {
		return
	}

	// If we don't have a connection for the channel, don't bother
	if st.ChannelID == "" {
		return
	}

	// Check if we have a voice connection to update
	voice, exists := s.VoiceConnections[st.GuildID]
	state := s.State
	if !exists || voice == nil || state == nil {
		return
	}

	// We only care about events that are about us.
	state.RLock()
	user := state.User
	if user == nil {
		state.RUnlock()
		return
	}
	userID := user.ID
	state.RUnlock()
	if userID != st.UserID {
		return
	}

	// Store the SessionID for later use.
	voice.Lock()
	voice.UserID = st.UserID
	voice.sessionID = st.SessionID
	voice.ChannelID = st.ChannelID
	voice.voiceStateVersion++
	voice.Unlock()
}

// The caller holds the session lock so voice selection follows receive order.
func (s *Session) queueVoiceServerUpdate(wsConn *websocket.Conn, update *VoiceServerUpdate) {
	if update == nil {
		return
	}
	voice := s.VoiceConnections[update.GuildID]
	var version uint64
	if voice != nil {
		voice.Lock()
		voice.serverUpdateVersion++
		version = voice.serverUpdateVersion
		voice.Unlock()
	}
	go s.callEventHandler(&eventHandlerInstance{voiceServerUpdateEventHandler(func(s *Session, update *VoiceServerUpdate) {
		s.onVoiceServerUpdate(wsConn, update, voice, version)
	})}, update)
}

// onVoiceServerUpdate handles a Voice Server Update from the receiving websocket.
//
// This is also fired if the Guild's voice region changes while connected
// to a voice channel.  In that case, need to re-establish connection to
// the new region endpoint.
func (s *Session) onVoiceServerUpdate(wsConn *websocket.Conn, st *VoiceServerUpdate, voice *VoiceConnection, version uint64) {
	if st == nil {
		return
	}

	s.log(LogInformational, "called")

	s.RLock()
	// The queued handler must not select a voice connection belonging to a
	// gateway that replaced the event's source before this worker started.
	if s.wsConn != wsConn {
		s.RUnlock()
		return
	}
	registered := s.VoiceConnections[st.GuildID] == voice
	s.RUnlock()

	// If no VoiceConnection exists, just skip this
	if !registered || voice == nil {
		return
	}

	if !voice.applyVoiceServerUpdate(st, version) {
		return
	}

	// Open a connection to the voice server
	err := voice.open()
	if err != nil {
		s.log(LogError, "onVoiceServerUpdate voice.open, %s", err)
	}
}

// Discord allows max_concurrency IDENTIFY calls per 5 seconds for each
// rate_limit_key (shard_id % max_concurrency) of a bot and answers the rest
// with op 9. Discord measures at receipt, so a margin is added after each send.
// https://discord.com/developers/docs/events/gateway#sharding
const identifyConcurrencyMargin = 250 * time.Millisecond

// gatewayIdentifyLimiter paces IDENTIFY for the sharded sessions of each
// token in this process. Tests shorten its window.
var gatewayIdentifyLimiter = &identifyLimiter{window: 5 * time.Second}

var errIdentifySlotExpired = errors.New("gateway connection took too long to reach IDENTIFY")

type identifyLimiter struct {
	mu     sync.Mutex
	window time.Duration
	apps   map[string]*identifyApp

	// acquireHook runs after acquire has picked a bucket and before it
	// reserves it. Tests use it to force interleavings.
	acquireHook func(mapping int)
}

// identifyApp holds the identify state of one token. It is dropped once no
// session uses it and every bucket's cooldown has passed.
type identifyApp struct {
	refs           int
	gatewayURL     string
	maxConcurrency int           // from GET /gateway/bot, 0 when unknown
	fetching       chan struct{} // closed when an in-flight lookup ends
	buckets        map[identifyBucketKey]*identifyBucket
}

// identifyBucketKey names a bucket under one shard-to-bucket mapping. Shards
// that identified while max_concurrency was unknown used mapping 1, so their
// cooldowns live under a different key than the buckets used once the real
// value is known.
type identifyBucketKey struct {
	maxConcurrency int
	key            int
}

type identifyBucket struct {
	slot chan struct{} // holds a value while a session owns the bucket
	next time.Time     // earliest time the next IDENTIFY may be sent
}

func (l *identifyLimiter) join(token string) *identifyApp {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.apps == nil {
		l.apps = make(map[string]*identifyApp)
	}
	app := l.apps[token]
	if app == nil {
		app = &identifyApp{buckets: make(map[identifyBucketKey]*identifyBucket)}
		l.apps[token] = app
	}
	app.refs++
	return app
}

func (l *identifyLimiter) leave(token string, app *identifyApp) {
	l.mu.Lock()
	defer l.mu.Unlock()
	app.refs--
	l.dropIdleLocked(token, app)
}

// dropIdleLocked removes an unused app once its cooldowns end, so a new
// session of the token still waits out the last IDENTIFY.
func (l *identifyLimiter) dropIdleLocked(token string, app *identifyApp) {
	if app.refs > 0 || l.apps[token] != app {
		return
	}
	var last time.Time
	for _, b := range app.buckets {
		if b.next.After(last) {
			last = b.next
		}
	}
	if wait := time.Until(last); wait > 0 {
		time.AfterFunc(wait, func() {
			l.mu.Lock()
			defer l.mu.Unlock()
			l.dropIdleLocked(token, app)
		})
		return
	}
	delete(l.apps, token)
}

// gatewayBot returns the gateway URL and max_concurrency for the app, running
// fetch at most once at a time per token. A failed lookup returns "", 0 and
// is not cached.
func (l *identifyLimiter) gatewayBot(ctx context.Context, app *identifyApp, fetch func() (string, int, error)) (string, int) {
	l.mu.Lock()
	for app.maxConcurrency == 0 && app.fetching != nil {
		fetching := app.fetching
		l.mu.Unlock()
		select {
		case <-fetching:
		case <-ctx.Done():
			return "", 0
		}
		l.mu.Lock()
	}
	if app.maxConcurrency > 0 {
		defer l.mu.Unlock()
		return app.gatewayURL, app.maxConcurrency
	}
	fetching := make(chan struct{})
	app.fetching = fetching
	l.mu.Unlock()

	url, maxConcurrency, err := fetch()

	l.mu.Lock()
	defer l.mu.Unlock()
	app.fetching = nil
	close(fetching)
	if err != nil || maxConcurrency <= 0 {
		return "", 0
	}
	app.gatewayURL, app.maxConcurrency = url, maxConcurrency
	return url, maxConcurrency
}

// acquire waits until shard may IDENTIFY and returns the bucket slot. The
// caller must call sent once it writes IDENTIFY, and release in every case.
// If the slot is held longer than holdLimit it is taken back and beginSend
// reports false.
func (l *identifyLimiter) acquire(ctx context.Context, app *identifyApp, shard, maxConcurrency int, holdLimit time.Duration) (*identifySlot, error) {
	var b *identifyBucket
	for {
		l.mu.Lock()
		if app.maxConcurrency == 0 && maxConcurrency > 0 {
			// The session learned max_concurrency earlier. Share it so
			// sessions without it use the same mapping.
			app.maxConcurrency = maxConcurrency
		}
		mapping := l.mappingLocked(app)
		key := identifyBucketKey{maxConcurrency: mapping, key: shard % mapping}
		b = app.buckets[key]
		if b == nil {
			b = &identifyBucket{slot: make(chan struct{}, 1)}
			app.buckets[key] = b
		}
		// Buckets from another mapping may cover this shard too, for
		// example an IDENTIFY sent with the fallback mapping before
		// max_concurrency was learned. Wait until they are idle and cooled
		// down first.
		others := otherMappingBucketsLocked(app, mapping)
		l.mu.Unlock()
		if l.acquireHook != nil {
			l.acquireHook(mapping)
		}

		for _, other := range others {
			if err := l.drain(ctx, app, other); err != nil {
				return nil, err
			}
		}

		select {
		case b.slot <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err()
		}

		// The mapping may have changed, or a session on another mapping may
		// have taken its bucket, while this one was waiting. Give the slot
		// back and start over in that case. A session on the old mapping
		// always yields here, so the two cannot keep undoing each other.
		l.mu.Lock()
		stale := l.mappingLocked(app) != mapping
		if !stale {
			now := time.Now()
			for _, k := range otherMappingBucketsLocked(app, mapping) {
				if other := app.buckets[k]; len(other.slot) > 0 || other.next.After(now) {
					stale = true
					break
				}
			}
		}
		l.mu.Unlock()
		if !stale {
			break
		}
		<-b.slot
	}
	return l.waitCooldown(ctx, b, holdLimit)
}

// mappingLocked returns the max_concurrency used to map shards to buckets.
func (l *identifyLimiter) mappingLocked(app *identifyApp) int {
	if app.maxConcurrency > 0 {
		return app.maxConcurrency
	}
	return 1
}

func otherMappingBucketsLocked(app *identifyApp, mapping int) []identifyBucketKey {
	var others []identifyBucketKey
	for k := range app.buckets {
		if k.maxConcurrency != mapping {
			others = append(others, k)
		}
	}
	return others
}

// waitCooldown waits out the cooldown of the bucket whose slot the caller
// holds and returns the slot.
func (l *identifyLimiter) waitCooldown(ctx context.Context, b *identifyBucket, holdLimit time.Duration) (*identifySlot, error) {
	// Only the slot holder changes next.
	l.mu.Lock()
	wait := time.Until(b.next)
	l.mu.Unlock()
	if wait > 0 {
		timer := time.NewTimer(wait)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			<-b.slot
			return nil, ctx.Err()
		}
	}

	slot := &identifySlot{l: l, bucket: b}
	l.mu.Lock()
	slot.timer = time.AfterFunc(holdLimit, slot.expire)
	l.mu.Unlock()
	return slot, nil
}

// drain waits until no session holds the bucket at key and its cooldown has
// passed, without using it. A bucket left over from an old mapping is then
// removed, so later sessions do not wait on it again.
func (l *identifyLimiter) drain(ctx context.Context, app *identifyApp, key identifyBucketKey) error {
	l.mu.Lock()
	b := app.buckets[key]
	l.mu.Unlock()
	if b == nil {
		return nil
	}
	select {
	case b.slot <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-b.slot }()
	l.mu.Lock()
	wait := time.Until(b.next)
	l.mu.Unlock()
	if wait > 0 {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	l.mu.Lock()
	if app.buckets[key] == b && key.maxConcurrency != l.mappingLocked(app) && !b.next.After(time.Now()) {
		delete(app.buckets, key)
	}
	l.mu.Unlock()
	return nil
}

const (
	identifySlotHeld = iota
	identifySlotSending
	identifySlotDone
)

type identifySlot struct {
	l      *identifyLimiter
	bucket *identifyBucket
	timer  *time.Timer
	state  int
}

// endLocked frees the bucket, starting a new cooldown if IDENTIFY may have
// been sent.
func (s *identifySlot) endLocked(consumed bool) {
	if s.state == identifySlotDone {
		return
	}
	s.state = identifySlotDone
	s.timer.Stop()
	if consumed {
		s.bucket.next = time.Now().Add(s.l.window + identifyConcurrencyMargin)
	}
	<-s.bucket.slot
}

// expire takes the slot back from a connection that has not reached IDENTIFY
// in time. That connection may still be about to send, so it costs a cooldown.
func (s *identifySlot) expire() {
	s.l.mu.Lock()
	defer s.l.mu.Unlock()
	if s.state == identifySlotHeld {
		s.endLocked(true)
	}
}

// beginSend reports whether the slot is still held and keeps it until sent.
func (s *identifySlot) beginSend() bool {
	s.l.mu.Lock()
	defer s.l.mu.Unlock()
	if s.state != identifySlotHeld {
		return false
	}
	s.state = identifySlotSending
	s.timer.Stop()
	return true
}

// sent starts the cooldown after an IDENTIFY write, including a failed one.
func (s *identifySlot) sent() {
	s.l.mu.Lock()
	defer s.l.mu.Unlock()
	s.endLocked(true)
}

// release frees a slot whose IDENTIFY was never written without a cooldown.
func (s *identifySlot) release() {
	s.l.mu.Lock()
	defer s.l.mu.Unlock()
	s.endLocked(s.state == identifySlotSending)
}

// shardedIdentifyLocked returns the token and shard the next IDENTIFY will
// carry, and whether the session is sharded and must pace it.
func (s *Session) shardedIdentifyLocked() (token string, shard int, ok bool) {
	switch {
	case s.ShardCount > 1:
		if s.ShardID >= s.ShardCount {
			return "", 0, false // identify fails with ErrWSShardBounds
		}
		shard = s.ShardID
	case s.Identify.Shard != nil:
		shard = s.Identify.Shard[0]
	default:
		return "", 0, false
	}
	token = s.Identify.Token
	if token == "" {
		token = s.Token
	}
	return token, shard, true
}

type identifyOp struct {
	Op   int      `json:"op"`
	Data Identify `json:"d"`
}

// identify sends the identify packet to the gateway
func (s *Session) identify(wsConn *websocket.Conn) error {
	s.log(LogDebug, "called")

	// TODO: This is a temporary block of code to help
	// maintain backwards compatibility
	if s.Compress == false {
		s.Identify.Compress = false
	}

	// TODO: This is a temporary block of code to help
	// maintain backwards compatibility
	if s.Token != "" && s.Identify.Token == "" {
		s.Identify.Token = s.Token
	}

	// TODO: Below block should be refactored so ShardID and ShardCount
	// can be deprecated and their usage moved to the Session.Identify
	// struct
	if s.ShardCount > 1 {

		if s.ShardID >= s.ShardCount {
			return ErrWSShardBounds
		}

		s.Identify.Shard = &[2]int{s.ShardID, s.ShardCount}
	}

	// Send Identify packet to Discord
	op := identifyOp{2, s.Identify}
	s.log(LogDebug, "Identify Packet: \n%#v", redactedIdentify(op))

	return s.writeGatewayStartupPacket(wsConn, op)
}

// writeGatewayStartupPacket writes while Open temporarily drops the session lock.
func (s *Session) writeGatewayStartupPacket(wsConn *websocket.Conn, data interface{}) error {
	s.Unlock()
	s.wsMutex.Lock()
	err := writeGatewayJSONWithDeadline(wsConn, data)
	s.wsMutex.Unlock()
	s.Lock()
	if err != nil {
		return err
	}
	if s.wsConn != wsConn {
		return ErrWSNotFound
	}
	return nil
}

func redactedIdentify(op identifyOp) identifyOp {
	if op.Data.Token != "" {
		op.Data.Token = redactedValue
	}

	return op
}

// Keep the batch bound to its caller's session lifetime if Close/Open races it.
func (s *Session) reconnectVoiceConnections(cancel <-chan struct{}) {
	s.RLock()
	voiceConnections := make([]*VoiceConnection, 0, len(s.VoiceConnections))
	for _, voice := range s.VoiceConnections {
		if voice != nil {
			voiceConnections = append(voiceConnections, voice)
		}
	}
	s.RUnlock()

	for i, voice := range voiceConnections {
		if reconnectCanceled(cancel) {
			return
		}
		voice.RLock()
		guildID := voice.GuildID
		wsConn, closeChan := voice.wsConn, voice.close
		voice.RUnlock()
		s.log(LogInformational, "reconnecting voice connection to guild %s", guildID)
		go voice.reconnectWithResume(true, wsConn, closeChan)

		// This is here just to prevent violently spamming the
		// voice reconnects.
		if i < len(voiceConnections)-1 {
			timer := time.NewTimer(time.Second)
			select {
			case <-timer.C:
			case <-cancel:
				timer.Stop()
				return
			}
		}
	}
}

func (s *Session) disconnectVoiceConnections() {
	s.RLock()
	voiceConnections := make([]*VoiceConnection, 0, len(s.VoiceConnections))
	for _, voice := range s.VoiceConnections {
		if voice != nil {
			voiceConnections = append(voiceConnections, voice)
		}
	}
	s.RUnlock()

	for _, voice := range voiceConnections {
		_ = voice.Disconnect()
	}
}

func (s *Session) reconnect(cancel <-chan struct{}) {

	s.log(LogInformational, "called")

	var err error

	if s.ShouldReconnectOnError {

		// A healthy connection that drops is redialed at once. A gateway
		// that keeps dropping connections soon after they open gets a
		// growing delay instead, so a session cannot burn through its
		// daily Identify limit in a tight loop.
		if delay := s.gatewayFlapBackoff(); delay > 0 {
			s.log(LogWarning, "gateway connection dropped soon after opening, waiting %v before reconnecting", delay)
			if !waitForGatewayReconnect(delay, cancel) {
				s.log(LogInformational, "reconnect canceled during backoff")
				return
			}
		}

		wait := time.Duration(1)

		for {
			if reconnectCanceled(cancel) {
				s.log(LogInformational, "reconnect canceled")
				return
			}

			s.log(LogInformational, "trying to reconnect to gateway")

			err = s.open(cancel)
			if err == nil {
				if reconnectCanceled(cancel) {
					// Close() cancels the reconnect and tears down the
					// current connection in one critical section, so
					// the connection this Open created is already
					// closed - and the current one may belong to a
					// newer user-initiated Open() that must survive.
					s.log(LogInformational, "reconnect canceled after opening gateway")
					return
				}

				s.log(LogInformational, "successfully reconnected to gateway")

				// I'm not sure if this is actually needed.
				// if the gw reconnect works properly, voice should stay alive
				// However, there seems to be cases where something "weird"
				// happens.  So we're doing this for now just to improve
				// stability in those edge cases.
				if s.ShouldReconnectVoiceOnSessionError {
					s.reconnectVoiceConnections(cancel)
				}
				return
			}

			// Certain race conditions can call reconnect() twice. If this happens, we
			// just break out of the reconnect loop
			if err == ErrWSAlreadyOpen {
				s.log(LogInformational, "Websocket already exists, no need to reconnect")
				return
			}

			if !shouldReconnectOnGatewayClose(err) {
				s.log(LogInformational, "not reconnecting after terminal gateway close, %s", err)
				if !reconnectCanceled(cancel) {
					s.emitTerminalDisconnect(err)
				}
				return
			}

			s.log(LogError, "error reconnecting to gateway, %s", err)

			if !waitForGatewayReconnect(jitteredGatewayBackoff(wait*time.Second), cancel) {
				s.log(LogInformational, "reconnect canceled during backoff")
				return
			}
			wait *= 2
			if wait > 600 {
				wait = 600
			}
		}
	}
}

const (
	// defaultGatewayStableAfter is how long a gateway connection must stay
	// open before a drop counts as isolated and is redialed at once.
	defaultGatewayStableAfter = 30 * time.Second

	// Delays for redialing a gateway that keeps dropping connections soon
	// after they open. Every such cycle can cost an Identify, and Discord
	// allows 1000 a day (one per 86.4s), so the cap must stay well above
	// that. With jitter the capped delay is never shorter than 300s.
	minGatewayFlapDelay = time.Second
	maxGatewayFlapDelay = 600 * time.Second
)

// nextGatewayFlapDelay returns the delay before redialing a connection that
// stayed open for connected. Drops after a stable connection reset it to
// zero; repeated early drops double it from minGatewayFlapDelay up to
// maxGatewayFlapDelay.
func nextGatewayFlapDelay(previous, connected, stableAfter time.Duration) time.Duration {
	if connected >= stableAfter {
		return 0
	}
	return min(max(2*previous, minGatewayFlapDelay), maxGatewayFlapDelay)
}

// gatewayFlapBackoff updates the flap delay for the connection that just
// dropped and returns the jittered time to wait before redialing it.
func (s *Session) gatewayFlapBackoff() time.Duration {
	s.Lock()
	defer s.Unlock()

	if s.gatewayOpenedAt.IsZero() {
		// No connection opened since the last reconnect started.
		return 0
	}
	connected := time.Since(s.gatewayOpenedAt)
	s.gatewayOpenedAt = time.Time{}

	stableAfter := s.gatewayStableAfter
	if stableAfter <= 0 {
		stableAfter = defaultGatewayStableAfter
	}
	s.gatewayFlapDelay = nextGatewayFlapDelay(s.gatewayFlapDelay, connected, stableAfter)
	return jitteredGatewayBackoff(s.gatewayFlapDelay)
}

// waitForGatewayReconnect waits for d and reports false if cancel closed
// first.
func waitForGatewayReconnect(d time.Duration, cancel <-chan struct{}) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-cancel:
		return false
	}
}

// jitteredGatewayBackoff returns a delay in [d/2, 3d/2), so sessions that
// lost their connections together spread their retries out instead of
// redialing in lockstep. The mean delay stays d.
func jitteredGatewayBackoff(d time.Duration) time.Duration {
	if d <= 0 {
		return 0
	}
	return d/2 + mrand.N(d)
}

func (s *Session) reconnectCancelSignal() <-chan struct{} {
	s.Lock()
	defer s.Unlock()

	if s.reconnectCancel == nil {
		s.reconnectCancel = make(chan struct{})
	}

	return s.reconnectCancel
}

func (s *Session) ensureReconnectCancelLocked() {
	if s.reconnectCancel == nil || reconnectCanceled(s.reconnectCancel) {
		s.reconnectCancel = make(chan struct{})
	}
}

func reconnectCanceled(cancel <-chan struct{}) bool {
	if cancel == nil {
		return false
	}

	select {
	case <-cancel:
		return true
	default:
		return false
	}
}

func (s *Session) cancelReconnectLocked() {
	if s.reconnectCancel != nil {
		select {
		case <-s.reconnectCancel:
		default:
			close(s.reconnectCancel)
		}
	}
}

// Close closes the gateway and voice connections and stops their goroutines.
func (s *Session) Close() error {
	return s.CloseWithCode(websocket.CloseNormalClosure)
}

// CloseWithCode closes the gateway and voice connections using the provided
// gateway closeCode and stops their goroutines.
func (s *Session) CloseWithCode(closeCode int) (err error) {
	return s.closeWithCode(closeCode, true)
}

func (s *Session) closeWithCode(closeCode int, cancelReconnect bool) (err error) {
	_, _, err = s.closeGatewayConnection(nil, closeCode, cancelReconnect, false)
	return
}

// closeWithCodeForConnection closes the session only if wsConn is still the
// current gateway connection, and returns that connection's cancellation signal.
func (s *Session) closeWithCodeForConnection(wsConn *websocket.Conn, closeCode int, resetGatewayResume bool) (closed bool, cancel <-chan struct{}, err error) {
	return s.closeGatewayConnection(wsConn, closeCode, false, resetGatewayResume)
}

func (s *Session) closeGatewayConnection(wsConn *websocket.Conn, closeCode int, cancelReconnect, resetGatewayResume bool) (closed bool, cancel <-chan struct{}, err error) {

	s.log(LogInformational, "called")
	s.Lock()
	if wsConn != nil && s.wsConn != wsConn {
		s.Unlock()
		return false, nil, nil
	}
	// Capture before Disconnect callbacks can Close and explicitly Open again.
	cancel = s.reconnectCancel
	s.gatewayOpen = nil

	if cancelReconnect {
		s.cancelReconnectLocked()
	}

	s.DataReady = false

	if resetGatewayResume || shouldResetGatewayResumeStateOnCloseCode(closeCode) {
		s.resetGatewayResumeStateLocked()
	}

	s.stopListeningLocked()

	if s.wsConn != nil {
		s.gatewaySendRateLimiter.stop(s.wsConn)

		s.log(LogInformational, "sending close frame")
		// To cleanly close a connection, a client should send a close
		// frame and wait for the server to close the connection.
		err := writeWebsocketCloseFrame(s.wsConn, closeCode)
		if err != nil {
			s.log(LogInformational, "error closing websocket, %s", err)
		}

		s.log(LogInformational, "closing gateway websocket")
		err = s.wsConn.Close()
		if err != nil {
			s.log(LogInformational, "error closing websocket, %s", err)
		}

		s.wsConn = nil
	}

	s.Unlock()
	if cancelReconnect {
		s.disconnectVoiceConnections()
	}

	s.log(LogInformational, "emit disconnect event")
	s.handleEvent(disconnectEventType, &Disconnect{})

	return true, cancel, err
}
