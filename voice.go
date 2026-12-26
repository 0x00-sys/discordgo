// Discordgo - Discord bindings for Go
// Available at https://github.com/bwmarrin/discordgo

// Copyright 2015-2016 Bruce Marriner <bruce@sqls.net>.  All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// This file contains code related to Discord voice suppport

package discordgo

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"golang.org/x/crypto/chacha20poly1305"
)

// ------------------------------------------------------------------------------------------------
// Code related to both VoiceConnection Websocket and UDP connections.
// ------------------------------------------------------------------------------------------------

// A VoiceConnection struct holds all the data and functions related to a Discord Voice Connection.
type VoiceConnection struct {
	sync.RWMutex
	lifecycleMu sync.Mutex
	opening     *voiceOpenAttempt

	Debug     bool // If true, print extra logging -- DEPRECATED
	LogLevel  int
	Ready     bool // If true, voice is ready to send/receive audio
	UserID    string
	GuildID   string
	ChannelID string
	// MaxMessageBytes limits the wire size of a single incoming voice WebSocket
	// message. Zero falls back to Session.MaxVoiceMessageBytes (or
	// DefaultMaxVoiceMessageBytes); a negative value disables the limit.
	MaxMessageBytes int64
	deaf            bool
	mute            bool
	speaking        bool
	reconnecting    bool // If true, voice connection is trying to reconnect
	reconnectAgain  bool // If true, the active reconnect must retry after teardown
	disconnecting   bool // If true, voice connection is being permanently torn down

	OpusSend chan []byte // Chan for sending opus audio
	// OpusRecv receives Opus audio from other users. It is nil when the
	// connection joined deafened. Read it continuously; it buffers only a
	// few packets, and receiving pauses while it is full.
	OpusRecv chan *Packet

	wsConn  *websocket.Conn
	wsMutex sync.Mutex
	udpConn *net.UDPConn
	session *Session

	sessionID string
	token     string
	endpoint  string

	// Assigned in gateway receive order before server-update workers run.
	serverUpdateVersion uint64
	// Counts accepted self voice-state updates so local sends cannot overwrite them.
	voiceStateVersion uint64
	// Identifies the latest join or successful channel change.
	joinVersion uint64
	// Identifies the join request that queued another recovery.
	reconnectAgainVersion uint64
	// Keep the old transport excluded across requests for a pending channel change.
	joinPreviousClose <-chan struct{}

	// Used to send a close signal to goroutines
	close chan struct{}

	// Permanent Disconnect cancels recovery; transport Close leaves it active.
	disconnectCancel chan struct{}

	// Used to allow blocking until connected
	connected chan bool
	// Created by a waiting join and closed when Ready is published, so the
	// join wakes at once instead of at its next poll.
	readyChanged chan struct{}

	// Used to pass the sessionid from onVoiceStateUpdate
	// sessionRecv chan string UNUSED ATM

	aead           cipher.AEAD
	encryptionMode string
	nonceCounter   uint32
	sequence       int64
	sequenceSet    bool
	// Counts heartbeat ACKs (op 6) received while their websocket was
	// current, so an ACK on a replaced websocket never vouches for a new one.
	heartbeatAcks uint64

	daveMu                      sync.Mutex
	dave                        VoiceDAVESession
	daveGeneration              uint64
	daveMaxProtocolVersion      int
	daveProtocolVersion         uint16
	davePreparedProtocolVersion uint16
	davePendingTransitions      map[uint16]uint16
	daveUsers                   map[string]struct{}
	daveSSRCToUserID            map[uint32]string

	op4 voiceOP4
	op2 voiceOP2

	// Last value passed to MediaSinkWants, sent again on each new session.
	mediaSinkWants *VoiceMediaSinkWants

	// Tracks consecutive oversized voice frames so a hostile voice server
	// cannot force a tight reconnect/resume spin.
	lastOversizedAt  time.Time
	oversizedBackoff time.Duration

	voiceSpeakingUpdateHandlers []VoiceSpeakingUpdateHandler
}

type voiceOpenAttempt struct {
	cancel   context.CancelFunc
	conn     *websocket.Conn
	done     chan struct{}
	canceled chan struct{}
}

// VoiceSpeakingUpdateHandler type provides a function definition for the
// VoiceSpeakingUpdate event
type VoiceSpeakingUpdateHandler func(vc *VoiceConnection, vs *VoiceSpeakingUpdate)

const (
	voiceGatewayVersion               = 8
	voiceModeAES256GCMRTPSize         = "aead_aes256_gcm_rtpsize"
	voiceModeXChaCha20Poly1305RTPSize = "aead_xchacha20_poly1305_rtpsize"
	voiceOpusSilenceFrame             = "\xf8\xff\xfe"
	voiceOpusSilenceFrameCount        = 5
)

// VoiceSpeakingFlags describes the type of audio being transmitted.
type VoiceSpeakingFlags int

// Valid VoiceSpeakingFlags values.
const (
	VoiceSpeakingFlagMicrophone VoiceSpeakingFlags = 1 << iota
	VoiceSpeakingFlagSoundshare
	VoiceSpeakingFlagPriority
)

// Speaking sends a speaking notification to Discord over the voice websocket.
// This must be sent as true prior to sending audio and should be set to false
// once finished sending audio.
// b : Send true if speaking, false if not.
func (v *VoiceConnection) Speaking(b bool) (err error) {
	flags := VoiceSpeakingFlags(0)
	if b {
		flags = VoiceSpeakingFlagMicrophone
	}
	return v.SpeakingFlags(flags)
}

// SpeakingFlags sends a speaking notification with the provided audio flags.
func (v *VoiceConnection) SpeakingFlags(flags VoiceSpeakingFlags) (err error) {
	return v.speakingFlags(flags, nil, nil)
}

// A non-nil udpConn binds an audio sender's notification to its transport.
func (v *VoiceConnection) speakingFlags(flags VoiceSpeakingFlags, udpConn *net.UDPConn, closeChan <-chan struct{}) (err error) {
	v.log(LogDebug, "called (%d)", flags)

	type voiceSpeakingData struct {
		Speaking VoiceSpeakingFlags `json:"speaking"`
		Delay    int                `json:"delay"`
		SSRC     uint32             `json:"ssrc"`
	}

	type voiceSpeakingOp struct {
		Op   int               `json:"op"` // Always 5
		Data voiceSpeakingData `json:"d"`
	}

	// Snapshot the connection instead of holding the write lock across
	// the blocking websocket write; a stalled write must not wedge
	// Close(), reconnect() and the heartbeat behind v.Lock.
	v.RLock()
	if udpConn != nil && (v.udpConn != udpConn || v.close != closeChan) {
		v.RUnlock()
		return ErrWSNotFound
	}
	wsConn := v.wsConn
	ssrc := v.op2.SSRC
	v.RUnlock()
	if wsConn == nil {
		return fmt.Errorf("no VoiceConnection websocket")
	}

	data := voiceSpeakingOp{5, voiceSpeakingData{flags, 0, ssrc}}
	v.wsMutex.Lock()
	defer v.wsMutex.Unlock() // Keep the local speaking state in websocket write order.
	err = wsConn.SetWriteDeadline(time.Now().Add(websocketWriteTimeout))
	if err == nil {
		err = wsConn.WriteJSON(data)
	}
	if err == nil {
		err = wsConn.SetWriteDeadline(time.Time{})
	}

	v.Lock()
	defer v.Unlock()
	if v.wsConn != wsConn {
		return ErrWSNotFound
	}
	if err != nil {
		v.speaking = false
		v.log(LogError, "Speaking() write json error, %s", err)
		return
	}

	v.speaking = flags != 0

	return
}

const voiceOpMediaSinkWants = 15

// VoiceMediaSinkWants selects which voice data the voice server sends to a
// connection over UDP. Each value ranges from 0 (send nothing) to 100 (send
// everything). Values in between only lower video quality and do nothing for
// audio.
//
// Any applies to every SSRC not listed in SSRCs, and its zero value means
// nothing is sent. To stop one user's audio and keep everyone else's, use
// VoiceMediaSinkWants{Any: 100, SSRCs: map[uint32]int{ssrc: 0}}. SSRCs come
// from VoiceSpeakingUpdate.
// https://docs.discord.com/developers/topics/voice-connections#media-sink-wants
type VoiceMediaSinkWants struct {
	Any   int
	SSRCs map[uint32]int
}

// MarshalJSON encodes the wants as the opcode 15 payload, for example
// {"2":0,"any":100}.
func (w VoiceMediaSinkWants) MarshalJSON() ([]byte, error) {
	payload := make(map[string]int, len(w.SSRCs)+1)
	for ssrc, value := range w.SSRCs {
		payload[strconv.FormatUint(uint64(ssrc), 10)] = value
	}
	payload["any"] = w.Any
	return json.Marshal(payload)
}

func (w VoiceMediaSinkWants) validate() error {
	if w.Any < 0 || w.Any > 100 {
		return fmt.Errorf("discordgo: media sink wants any = %d, must be between 0 and 100", w.Any)
	}
	for ssrc, value := range w.SSRCs {
		if value < 0 || value > 100 {
			return fmt.Errorf("discordgo: media sink wants for SSRC %d = %d, must be between 0 and 100", ssrc, value)
		}
	}
	return nil
}

// MediaSinkWants tells the voice server which voice data to send to this
// connection (voice opcode 15). Bots that only play audio can pass
// VoiceMediaSinkWants{} to stop receiving everyone's audio and save bandwidth.
//
// Discord sends all voice data until this is called. The last value is kept
// and sent again whenever the connection starts a new voice session, so it
// survives reconnects. If there is no voice websocket yet, it is sent once
// the connection is established.
func (v *VoiceConnection) MediaSinkWants(wants VoiceMediaSinkWants) error {
	if err := wants.validate(); err != nil {
		return err
	}
	// Copy the map so later changes by the caller can't alter what is resent.
	stored := VoiceMediaSinkWants{Any: wants.Any}
	if len(wants.SSRCs) > 0 {
		stored.SSRCs = make(map[uint32]int, len(wants.SSRCs))
		for ssrc, value := range wants.SSRCs {
			stored.SSRCs[ssrc] = value
		}
	}

	// Holding wsMutex across the store and the write keeps a concurrent
	// resend from overwriting this value with an older one.
	v.wsMutex.Lock()
	defer v.wsMutex.Unlock()
	v.Lock()
	v.mediaSinkWants = &stored
	wsConn := v.wsConn
	v.Unlock()
	if wsConn == nil {
		return nil
	}
	return writeVoiceMediaSinkWants(wsConn, &stored)
}

// resendMediaSinkWants sends the stored wants on a new session's websocket.
func (v *VoiceConnection) resendMediaSinkWants(wsConn *websocket.Conn, closeChan <-chan struct{}) {
	v.wsMutex.Lock()
	defer v.wsMutex.Unlock()
	v.RLock()
	wants := v.mediaSinkWants
	current := v.wsConn == wsConn && v.close == closeChan
	v.RUnlock()
	if wants == nil || !current {
		return
	}
	if err := writeVoiceMediaSinkWants(wsConn, wants); err != nil {
		v.log(LogWarning, "error resending media sink wants, %s", err)
	}
}

// writeVoiceMediaSinkWants must be called with wsMutex held.
func writeVoiceMediaSinkWants(wsConn *websocket.Conn, wants *VoiceMediaSinkWants) error {
	type voiceMediaSinkWantsOp struct {
		Op   int                  `json:"op"`
		Data *VoiceMediaSinkWants `json:"d"`
	}
	err := wsConn.SetWriteDeadline(time.Now().Add(websocketWriteTimeout))
	if err == nil {
		err = wsConn.WriteJSON(voiceMediaSinkWantsOp{voiceOpMediaSinkWants, wants})
	}
	if err == nil {
		err = wsConn.SetWriteDeadline(time.Time{})
	}
	return err
}

// ChangeChannel sends Discord a request to change channels within a Guild
// !!! NOTE !!! This function may be removed in favour of just using ChannelVoiceJoin
func (v *VoiceConnection) ChangeChannel(channelID string, mute, deaf bool) (err error) {

	v.log(LogInformational, "called")

	for {
		v.RLock()
		session := v.session
		v.RUnlock()
		if session == nil {
			return ErrWSNotFound
		}

		session.voiceMutex.Lock()
		v.RLock()
		if v.session != session {
			v.RUnlock()
			session.voiceMutex.Unlock()
			continue
		}
		if v.disconnecting {
			v.RUnlock()
			session.voiceMutex.Unlock()
			return ErrWSNotFound
		}
		guildID := v.GuildID
		stateVersion := v.voiceStateVersion
		previousClose := v.joinPreviousClose
		if v.ChannelID != channelID {
			previousClose = v.close
		}
		v.RUnlock()

		session.RLock()
		current := session.VoiceConnections[guildID] == v
		session.RUnlock()
		if !current {
			session.voiceMutex.Unlock()
			return ErrWSNotFound
		}

		err = session.channelVoiceJoinManual(guildID, channelID, mute, deaf)
		if err == nil {
			v.Lock()
			v.joinVersion++
			v.joinPreviousClose = previousClose
			if v.voiceStateVersion == stateVersion {
				v.ChannelID = channelID
			}
			v.deaf = deaf
			v.mute = mute
			v.speaking = false
			v.Unlock()
		}
		session.voiceMutex.Unlock()
		return
	}
}

// Disconnect disconnects from this voice channel and closes the websocket
// and udp connections to Discord.
func (v *VoiceConnection) Disconnect() (err error) {

	var session *Session
	var sessionID, guildID string
	for {
		// Wait for the voice state operation slot without holding the voice
		// lock. A stalled voice lock must not block unrelated gateway writes.
		v.RLock()
		session = v.session
		v.RUnlock()
		if session != nil {
			session.voiceMutex.Lock()
		}

		v.Lock()
		if v.session != session {
			v.Unlock()
			if session != nil {
				session.voiceMutex.Unlock()
			}
			continue
		}

		sessionID = v.sessionID
		guildID = v.GuildID
		v.sessionID = ""
		if !v.disconnecting && v.disconnectCancel != nil {
			close(v.disconnectCancel)
		}
		v.disconnecting = true
		v.Unlock()
		break
	}

	// Unregister before the blocking gateway write so a new join uses a
	// replacement connection. Only remove this connection's own entry.
	if session != nil {
		session.Lock()
		if session.VoiceConnections[guildID] == v {
			delete(session.VoiceConnections, guildID)
		} else {
			// A stale handle must not disconnect a newer guild voice session.
			sessionID = ""
		}
		session.Unlock()
	}

	// Send an OP4 with a nil channel to disconnect.
	if sessionID != "" {
		if session == nil {
			err = ErrWSNotFound
		} else {
			err = session.channelVoiceJoinManual(guildID, "", true, true)
		}
	}
	if session != nil {
		session.voiceMutex.Unlock()
	}

	// Close websocket and udp connections
	v.Close()

	// The connection is being torn down for good; drop the opus
	// channels so a future join starts fresh. Internal reconnects go
	// through Close() directly and must keep the channels stable for
	// any user pipelines attached to them.
	v.Lock()
	v.OpusSend = nil
	v.OpusRecv = nil
	v.Unlock()

	v.log(LogInformational, "Deleting VoiceConnection %s", guildID)

	return
}

// Close closes the voice ws and udp connections
func (v *VoiceConnection) Close() {
	v.closeWithJoinVersion(nil)
}

func (v *VoiceConnection) closeWithJoinVersion(joinVersion *uint64) bool {
	v.lifecycleMu.Lock()
	defer v.lifecycleMu.Unlock()
	return v.closeLocked(joinVersion)
}

// A nil joinVersion permits unconditional teardown.
// The result reports whether this request still owned the teardown.
func (v *VoiceConnection) closeLocked(joinVersion *uint64) bool {

	v.log(LogInformational, "called")

	v.Lock()
	if joinVersion != nil && v.joinVersion != *joinVersion {
		v.Unlock()
		return false
	}
	attempt := v.opening
	v.opening = nil
	if attempt != nil {
		close(attempt.canceled)
	}

	v.Ready = false
	v.speaking = false
	v.joinPreviousClose = nil

	if v.close != nil {
		v.log(LogInformational, "closing v.close")
		close(v.close)
		v.close = nil
	}

	if v.udpConn != nil {
		v.log(LogInformational, "closing udp")
		err := v.udpConn.Close()
		if err != nil {
			v.log(LogError, "error closing udp connection, %s", err)
		}
		v.udpConn = nil
	}

	if v.wsConn != nil {
		v.log(LogInformational, "sending close frame")

		err := writeWebsocketCloseFrame(v.wsConn, websocket.CloseNormalClosure)
		if err != nil {
			v.log(LogError, "error closing websocket, %s", err)
		}

		v.log(LogInformational, "closing websocket")
		err = v.wsConn.Close()
		if err != nil {
			v.log(LogError, "error closing websocket, %s", err)
		}

		v.wsConn = nil
	}
	v.Unlock()
	if attempt != nil {
		attempt.cancel()
		if attempt.conn != nil {
			_ = attempt.conn.Close()
		}
	}

	// Media goroutines must be stopped before the DAVE session is cleared;
	// otherwise an in-flight sender could observe protocol version 0 and leak
	// a plaintext frame during teardown.
	v.closeVoiceDAVE()
	return true
}

// AddHandler adds a Handler for VoiceSpeakingUpdate events.
func (v *VoiceConnection) AddHandler(h VoiceSpeakingUpdateHandler) {
	v.Lock()
	defer v.Unlock()

	v.voiceSpeakingUpdateHandlers = append(v.voiceSpeakingUpdateHandlers, h)
}

// VoiceSpeakingUpdate is a struct for a VoiceSpeakingUpdate event.
type VoiceSpeakingUpdate struct {
	UserID        string             `json:"user_id"`
	SSRC          int                `json:"ssrc"`
	Speaking      bool               `json:"-"`
	SpeakingFlags VoiceSpeakingFlags `json:"speaking"`
}

// UnmarshalJSON supports current integer speaking flags and legacy boolean payloads.
func (v *VoiceSpeakingUpdate) UnmarshalJSON(data []byte) error {
	var payload struct {
		UserID   string          `json:"user_id"`
		SSRC     int             `json:"ssrc"`
		Speaking json.RawMessage `json:"speaking"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return err
	}

	var flags VoiceSpeakingFlags
	if len(payload.Speaking) > 0 {
		if payload.Speaking[0] == 't' || payload.Speaking[0] == 'f' {
			var speaking bool
			if err := json.Unmarshal(payload.Speaking, &speaking); err != nil {
				return err
			}
			if speaking {
				flags = VoiceSpeakingFlagMicrophone
			}
		} else if err := json.Unmarshal(payload.Speaking, &flags); err != nil {
			return err
		}
	}

	v.UserID = payload.UserID
	v.SSRC = payload.SSRC
	v.SpeakingFlags = flags
	v.Speaking = flags != 0
	return nil
}

// ------------------------------------------------------------------------------------------------
// Unexported Internal Functions Below.
// ------------------------------------------------------------------------------------------------

// A voiceOP4 stores the data for the voice operation 4 websocket event
// which provides the negotiated transport encryption key.
type voiceOP4 struct {
	SecretKey           []int  `json:"secret_key"`
	Mode                string `json:"mode"`
	DAVEProtocolVersion uint16 `json:"dave_protocol_version"`
}

// A voiceOP2 stores the data for the voice operation 2 websocket event
// which is sort of like the voice READY packet
type voiceOP2 struct {
	SSRC              uint32        `json:"ssrc"`
	Port              int           `json:"port"`
	Modes             []string      `json:"modes"`
	HeartbeatInterval time.Duration `json:"heartbeat_interval"`
	IP                string        `json:"ip"`
}

type voiceOP8 struct {
	HeartbeatInterval time.Duration `json:"heartbeat_interval"`
}

var voiceJoinTimeout = 11 * time.Second

// waitUntilConnected waits for the requested channel to become ready.
// If it does not become ready, it returns an error.
// A non-nil previousClose excludes the previous channel's transport.
func (v *VoiceConnection) waitUntilConnected(channelID string, previousClose <-chan struct{}) error {

	v.log(LogInformational, "called")

	v.Lock()
	if v.disconnecting {
		v.Unlock()
		return ErrWSNotFound
	}
	if v.disconnectCancel == nil {
		v.disconnectCancel = make(chan struct{})
	}
	disconnectCancel := v.disconnectCancel
	v.Unlock()

	deadline := time.NewTimer(voiceJoinTimeout)
	defer deadline.Stop()
	// Readiness can also be reached without publishing Ready, for example
	// when the channel changes on a transport that is already ready, so
	// keep polling as a fallback.
	poll := time.NewTicker(time.Second)
	defer poll.Stop()
	expired := false
	for {
		// Recheck ownership on every wake: a notification only means some
		// transport became ready, not that it serves this channel.
		v.Lock()
		ready := v.Ready && v.ChannelID == channelID && (previousClose == nil || v.close != previousClose)
		if !ready && v.readyChanged == nil {
			v.readyChanged = make(chan struct{})
		}
		readyChanged := v.readyChanged
		v.Unlock()
		if ready {
			return nil
		}
		if expired {
			return fmt.Errorf("timeout waiting for voice")
		}

		select {
		case <-readyChanged:
		case <-poll.C:
		case <-deadline.C:
			expired = true
		case <-disconnectCancel:
			return ErrWSNotFound
		}
	}
}

// publishReadyLocked marks the transport ready and wakes waiting joins.
// The caller must hold v's lock.
func (v *VoiceConnection) publishReadyLocked() {
	v.Ready = true
	if v.readyChanged != nil {
		close(v.readyChanged)
		v.readyChanged = nil
	}
}

func (v *VoiceConnection) applyVoiceServerUpdate(st *VoiceServerUpdate, version uint64) bool {
	v.lifecycleMu.Lock()
	defer v.lifecycleMu.Unlock()

	v.RLock()
	current := v.serverUpdateVersion == version
	v.RUnlock()
	if !current {
		return false
	}
	v.closeLocked(nil)

	v.Lock()
	defer v.Unlock()
	// Backend teardown can yield to a newer update before credentials apply.
	if v.serverUpdateVersion != version {
		return false
	}
	v.token = st.Token
	v.endpoint = st.Endpoint
	v.GuildID = st.GuildID
	return true
}

// Open opens a voice connection.  This should be called
// after VoiceChannelJoin is used and the data VOICE websocket events
// are captured.
func (v *VoiceConnection) open() (err error) {
	v.log(LogInformational, "called")

	var (
		attempt *voiceOpenAttempt
		ctx     context.Context
		cancel  context.CancelFunc
	)
	for {
		v.lifecycleMu.Lock()
		v.Lock()
		if v.wsConn != nil {
			v.log(LogWarning, "refusing to overwrite non-nil websocket")
			v.Unlock()
			v.lifecycleMu.Unlock()
			return nil
		}
		if opening := v.opening; opening != nil {
			v.Unlock()
			v.lifecycleMu.Unlock()
			select {
			case <-opening.canceled:
				return ErrWSNotFound
			case <-opening.done:
				select {
				case <-opening.canceled:
					return ErrWSNotFound
				default:
					continue
				}
			}
		}
		if v.disconnecting {
			v.Unlock()
			v.lifecycleMu.Unlock()
			return ErrWSNotFound
		}
		ctx, cancel = context.WithCancel(context.Background())
		attempt = &voiceOpenAttempt{
			cancel:   cancel,
			done:     make(chan struct{}),
			canceled: make(chan struct{}),
		}
		v.opening = attempt
		v.Unlock()
		v.lifecycleMu.Unlock()

		defer cancel()
		defer func() {
			v.Lock()
			if v.opening == attempt {
				v.opening = nil
			}
			close(attempt.done)
			v.Unlock()
		}()
		break
	}

	// TODO temp? loop to wait for the SessionID
	i := 0
	for {
		v.RLock()
		if v.opening != attempt || v.disconnecting {
			v.RUnlock()
			return ErrWSNotFound
		}
		if v.sessionID != "" {
			break
		}

		if i > 20 { // only loop for up to 1 second total
			v.RUnlock()
			return fmt.Errorf("did not receive voice Session ID in time")
		}
		v.RUnlock()
		time.Sleep(50 * time.Millisecond)
		i++
	}
	session := v.session
	userID := v.UserID
	channelID := v.ChannelID
	guildID := v.GuildID
	sessionID := v.sessionID
	token := v.token
	endpoint := v.endpoint
	v.RUnlock()
	if session == nil {
		return ErrWSNotFound
	}

	session.RLock()
	factory := session.VoiceDAVESessionFactory
	dialer := session.Dialer
	session.RUnlock()
	if dialer == nil {
		return ErrWSNotFound
	}

	daveSession, daveCallbacks, maxDAVEVersion, err := v.newVoiceDAVESession(factory, userID, channelID)
	if err != nil {
		return err
	}
	closeUninstalledDAVE := func() {
		if daveSession == nil {
			return
		}
		if closeErr := daveSession.Close(); closeErr != nil {
			v.log(LogError, "DAVE close error, %s", closeErr)
		}
		daveSession = nil
	}
	defer closeUninstalledDAVE()

	isCurrentLocked := func() bool {
		return v.opening == attempt && v.wsConn == nil && !v.disconnecting &&
			v.session == session && v.UserID == userID && v.ChannelID == channelID &&
			v.GuildID == guildID && v.sessionID == sessionID && v.token == token && v.endpoint == endpoint
	}
	isCurrent := func() bool {
		v.RLock()
		current := isCurrentLocked()
		v.RUnlock()
		return current
	}

	// Connect to VoiceConnection Websocket
	vg := "wss://" + strings.TrimSuffix(endpoint, ":80") + "?v=" + strconv.Itoa(voiceGatewayVersion)
	v.log(LogInformational, "connecting to voice endpoint %s", vg)
	wsConn, err := dialWebsocket(ctx, dialer, vg, nil)
	if err != nil {
		if !isCurrent() {
			return ErrWSNotFound
		}
		v.log(LogWarning, "error connecting to voice endpoint %s, %s", vg, err)
		v.log(LogDebug, "voice struct: %p (details redacted)\n", v)
		return
	}
	applyWebsocketReadLimit(wsConn, v.maxMessageBytes())
	defer func() {
		if wsConn != nil {
			_ = wsConn.Close()
		}
	}()

	v.Lock()
	if !isCurrentLocked() {
		v.Unlock()
		return ErrWSNotFound
	}
	attempt.conn = wsConn
	v.Unlock()

	type voiceHandshakeData struct {
		ServerID               string `json:"server_id"`
		UserID                 string `json:"user_id"`
		SessionID              string `json:"session_id"`
		Token                  string `json:"token"`
		MaxDAVEProtocolVersion int    `json:"max_dave_protocol_version"`
	}
	type voiceHandshakeOp struct {
		Op   int                `json:"op"` // Always 0
		Data voiceHandshakeData `json:"d"`
	}
	data := voiceHandshakeOp{0, voiceHandshakeData{guildID, userID, sessionID, token, maxDAVEVersion}}

	v.wsMutex.Lock()
	err = wsConn.SetWriteDeadline(time.Now().Add(websocketWriteTimeout))
	if err == nil {
		err = wsConn.WriteJSON(data)
	}
	if err == nil {
		err = wsConn.SetWriteDeadline(time.Time{})
	}
	v.wsMutex.Unlock()
	if err != nil {
		if !isCurrent() {
			return ErrWSNotFound
		}
		v.log(LogWarning, "error sending init packet, %s", err)
		return
	}

	v.lifecycleMu.Lock()
	v.Lock()
	if !isCurrentLocked() {
		v.Unlock()
		v.lifecycleMu.Unlock()
		return ErrWSNotFound
	}
	v.sequence = 0
	v.sequenceSet = false
	v.wsConn = wsConn
	v.installVoiceDAVESessionLocked(daveSession, daveCallbacks, maxDAVEVersion)
	daveSession = nil
	v.close = make(chan struct{})
	closeChan := v.close
	attempt.conn = nil
	v.Unlock()
	v.lifecycleMu.Unlock()
	installedConn := wsConn
	wsConn = nil
	go v.wsListen(installedConn, closeChan)

	// add loop/check for Ready bool here?
	// then return false if not ready?
	// but then wsListen will also err.

	return
}

// wsListen listens on the voice websocket for messages and passes them
// to the voice event handler.  This is automatically called by the Open func
func (v *VoiceConnection) wsListen(wsConn *websocket.Conn, closeChan <-chan struct{}) {

	v.log(LogInformational, "called")
	defer wsConn.Close()

	limit := v.maxMessageBytes()
	applyWebsocketReadLimit(wsConn, limit)

	for {
		messageType, message, err := readWebsocketMessageLimited(wsConn, limit, "voice")
		if err != nil {
			select {
			case <-closeChan:
				return
			default:
			}

			closeErr, isCloseErr := err.(*websocket.CloseError)

			// 4014 indicates a manual disconnection by someone in the guild;
			// 4017 indicates that the server requires DAVE support;
			// 4021 indicates that the voice connection was dropped due to rate limiting;
			// 4022 indicates that the call was terminated.
			// we shouldn't reconnect.
			if isCloseErr && (closeErr.Code == 4014 || closeErr.Code == 4017 || closeErr.Code == 4021 || closeErr.Code == 4022) {
				v.log(LogInformational, "received %d manual disconnection", closeErr.Code)

				// Abandon the voice WS connection
				v.Lock()
				if v.wsConn != wsConn || v.close != closeChan {
					v.Unlock()
					return
				}
				v.wsConn = nil
				v.Unlock()

				if closeErr.Code == 4014 {
					// Wait for VOICE_SERVER_UPDATE.
					// When the bot is moved by the user to another voice channel,
					// VOICE_SERVER_UPDATE is received after the code 4014.
					for i := 0; i < 5; i++ { // TODO: temp, wait for VoiceServerUpdate.
						timer := time.NewTimer(time.Second)
						select {
						case <-timer.C:
						case <-closeChan:
							timer.Stop()
							return
						}

						v.RLock()
						reconnected := v.wsConn != nil
						v.RUnlock()
						if !reconnected {
							continue
						}
						v.log(LogInformational, "successfully reconnected after 4014 manual disconnection")
						return
					}
				}

				// When VOICE_SERVER_UPDATE is not received, disconnect as usual.
				v.log(LogInformational, "disconnect due to %d manual disconnection", closeErr.Code)

				// A server update can install (or begin opening) a replacement
				// on this same VoiceConnection while the old listener unwinds.
				// Serialize the ownership check and teardown with open/Close.
				v.lifecycleMu.Lock()
				v.RLock()
				current := v.close == closeChan && v.wsConn == nil && v.opening == nil
				session := v.session
				guildID := v.GuildID
				v.RUnlock()
				if current {
					session.Lock()
					if session.VoiceConnections[guildID] == v {
						delete(session.VoiceConnections, guildID)
					}
					session.Unlock()
					v.Lock()
					if !v.disconnecting && v.disconnectCancel != nil {
						close(v.disconnectCancel)
					}
					v.disconnecting = true
					v.Unlock()
					v.closeLocked(nil)
				}
				v.lifecycleMu.Unlock()

				return
			}

			// Detect if we have been closed manually. If a Close() has already
			// happened, the websocket we are listening on will be different to the
			// current session.
			var oversizedDelay time.Duration
			var disconnectCancel <-chan struct{}
			v.Lock()
			sameConnection := v.wsConn == wsConn
			endpoint := v.endpoint
			if sameConnection {
				v.wsConn = nil
				if errors.Is(err, ErrPayloadTooLarge) {
					now := time.Now()
					if !v.lastOversizedAt.IsZero() && now.Sub(v.lastOversizedAt) < defaultGatewayStableAfter {
						if v.oversizedBackoff <= 0 {
							v.oversizedBackoff = time.Second
						} else {
							v.oversizedBackoff = min(v.oversizedBackoff*2, 60*time.Second)
						}
						oversizedDelay = v.oversizedBackoff
					} else {
						v.oversizedBackoff = 0
					}
					v.lastOversizedAt = now
					disconnectCancel = v.disconnectCancel
				} else {
					v.lastOversizedAt = time.Time{}
					v.oversizedBackoff = 0
				}
			}
			v.Unlock()
			if sameConnection {

				v.log(LogError, "voice endpoint %s websocket closed unexpectedly, %s", endpoint, err)

				// Start reconnect goroutine then exit.
				canResume := !isCloseErr || closeErr.Code == 4015 || closeErr.Code < 4000
				go func() {
					if oversizedDelay > 0 {
						timer := time.NewTimer(oversizedDelay)
						select {
						case <-timer.C:
						case <-closeChan:
							timer.Stop()
							return
						case <-disconnectCancel:
							timer.Stop()
							return
						}
					}
					v.reconnectWithResume(canResume, nil, closeChan)
				}()
			}
			return
		}

		// Pass received message to voice event handler
		select {
		case <-closeChan:
			return
		default:
			v.dispatchVoiceMessage(wsConn, closeChan, messageType, message)
		}
	}
}

func (v *VoiceConnection) updateSequence(wsConn *websocket.Conn, eventClose <-chan struct{}, message []byte) {
	var payload struct {
		Sequence *int64 `json:"seq"`
	}
	if err := json.Unmarshal(message, &payload); err != nil || payload.Sequence == nil {
		return
	}
	v.updateVoiceSequence(wsConn, eventClose, *payload.Sequence)
}

func (v *VoiceConnection) updateVoiceSequence(wsConn *websocket.Conn, eventClose <-chan struct{}, sequence int64) {
	v.Lock()
	defer v.Unlock()
	if v.wsConn != wsConn || v.close != eventClose {
		return
	}
	v.sequence = sequence
	v.sequenceSet = true
}

func (v *VoiceConnection) voiceSequenceAck() int64 {
	v.RLock()
	defer v.RUnlock()
	if !v.sequenceSet {
		return -1
	}
	return v.sequence
}

// onEvent handles a voice event against the currently installed transport.
func (v *VoiceConnection) onEvent(message []byte) {
	v.RLock()
	wsConn, eventClose := v.wsConn, v.close
	v.RUnlock()
	v.onEventForConnection(wsConn, eventClose, message)
}

func (v *VoiceConnection) onEventForConnection(wsConn *websocket.Conn, eventClose <-chan struct{}, message []byte) {

	if v.LogLevel >= LogDebug {
		v.log(LogDebug, "received: %s", redactedVoiceData(message))
	}

	var e Event
	if err := json.Unmarshal(message, &e); err != nil {
		v.log(LogError, "unmarshall error, %s", err)
		return
	}

	switch e.Operation {

	case 2: // READY

		op2 := voiceOP2{}
		if err := json.Unmarshal(e.RawData, &op2); err != nil {
			v.log(LogError, "OP2 unmarshall error, %s, %s", err, redactedVoiceData(e.RawData))
			v.failVoiceEncryption(wsConn, eventClose)
			return
		}
		mode, err := selectVoiceEncryptionMode(op2.Modes)
		if err != nil {
			v.log(LogError, "OP2 encryption mode error, %s", err)
			v.failVoiceEncryption(wsConn, eventClose)
			return
		}

		v.Lock()
		if v.wsConn != wsConn || v.close != eventClose {
			v.Unlock()
			return
		}
		v.op2 = op2
		v.aead = nil
		v.encryptionMode = mode
		v.nonceCounter = 0
		v.op4 = voiceOP4{}
		v.Ready = false
		v.Unlock()
		v.onDAVELocalSSRC(wsConn, eventClose, op2.SSRC)

		// Start the UDP connection
		err = v.udpOpen(wsConn, eventClose)
		if err != nil {
			v.log(LogError, "error opening udp connection, %s", err)
			// Wake the listener's existing cleanup and reconnect path.
			if wsConn != nil {
				_ = wsConn.Close()
			}
			return
		}

		return

	case 3: // HEARTBEAT response
		// add code to use this to track latency?
		// TODO: maybe actually implement this, seems cool
		return

	case 6: // HEARTBEAT ACK
		v.Lock()
		if wsConn != nil && v.wsConn == wsConn && v.close == eventClose {
			v.heartbeatAcks++
		}
		v.Unlock()
		return

	case 4: // udp encryption secret key
		op4 := voiceOP4{}
		if err := json.Unmarshal(e.RawData, &op4); err != nil {
			v.log(LogError, "OP4 unmarshall error, %s, %s", err, redactedVoiceData(e.RawData))
			v.failVoiceEncryption(wsConn, eventClose)
			return
		}

		var udpConn *net.UDPConn
		var closeChan chan struct{}
		var opusSend chan []byte
		var opusRecv chan *Packet
		startTransport := false
		receive := false

		v.Lock()
		if v.wsConn != wsConn || v.close != eventClose {
			v.Unlock()
			return
		}
		if op4.Mode != v.encryptionMode {
			selectedMode := v.encryptionMode
			v.Unlock()
			v.log(LogError, "OP4 encryption mode %q does not match selected mode %q", op4.Mode, selectedMode)
			v.failVoiceEncryption(wsConn, eventClose)
			return
		}

		aead, err := newVoiceAEAD(op4.Mode, op4.SecretKey)
		if err != nil {
			v.Unlock()
			v.log(LogError, "OP4 encryption setup error, %s", err)
			v.failVoiceEncryption(wsConn, eventClose)
			return
		}

		v.op4 = op4
		v.aead = aead
		if !v.Ready && v.udpConn != nil && v.close != nil {
			if v.OpusSend == nil {
				v.OpusSend = make(chan []byte, 2)
			}
			if !v.deaf && v.OpusRecv == nil {
				v.OpusRecv = make(chan *Packet, 2)
			}

			udpConn = v.udpConn
			closeChan = v.close
			opusSend = v.OpusSend
			opusRecv = v.OpusRecv
			receive = !v.deaf
			startTransport = true
		}
		v.Unlock()
		if err := v.onDAVESessionDescription(wsConn, eventClose, op4.DAVEProtocolVersion); err != nil {
			v.log(LogError, "OP4 DAVE setup error, %s", err)
			v.failVoiceEncryption(wsConn, eventClose)
			return
		}

		if startTransport {
			// Publish readiness only once setup succeeded, and only if this
			// transport still owns the connection. A join must not report
			// success for a transport that is failing or was replaced.
			v.Lock()
			startTransport = !v.Ready && v.wsConn == wsConn && v.close == eventClose && v.udpConn == udpConn
			if startTransport {
				v.publishReadyLocked()
			}
			v.Unlock()
		}
		if startTransport {
			// A new session starts with Discord's default of sending
			// everything, so restore what the caller asked for.
			v.resendMediaSinkWants(wsConn, eventClose)
			go v.opusSender(udpConn, closeChan, opusSend, 48000, 960)
			if receive {
				go v.opusReceiver(udpConn, closeChan, opusRecv)
			}
		}

		return

	case 5:
		voiceSpeakingUpdate := &VoiceSpeakingUpdate{}
		if err := json.Unmarshal(e.RawData, voiceSpeakingUpdate); err != nil {
			v.log(LogError, "OP5 unmarshall error, %s, %s", err, redactedVoiceData(e.RawData))
			return
		}
		if !v.onDAVESpeakingUpdate(wsConn, eventClose, voiceSpeakingUpdate) {
			return
		}

		v.RLock()
		handlers := append([]VoiceSpeakingUpdateHandler(nil), v.voiceSpeakingUpdateHandlers...)
		v.RUnlock()

		if len(handlers) == 0 {
			return
		}

		// Participant state is updated in wire order, but user callbacks
		// must not block the reader from processing later voice events.
		go func() {
			for _, h := range handlers {
				v.callVoiceSpeakingUpdateHandler(h, voiceSpeakingUpdate)
			}
		}()

	case 9: // RESUMED
		return

	case 11: // CLIENTS CONNECT
		v.onDAVEClientsConnect(wsConn, eventClose, e.RawData)
		return

	case 13: // CLIENT DISCONNECT
		v.onDAVEClientDisconnect(wsConn, eventClose, e.RawData)
		return

	case voiceOpDAVEPrepareTransition:
		v.onDAVEPrepareTransition(wsConn, eventClose, e.RawData)
		return

	case voiceOpDAVEExecuteTransition:
		v.onDAVEExecuteTransition(wsConn, eventClose, e.RawData)
		return

	case voiceOpDAVEPrepareEpoch:
		v.onDAVEPrepareEpoch(wsConn, eventClose, e.RawData)
		return

	case 8:
		hello := voiceOP8{}
		if err := json.Unmarshal(e.RawData, &hello); err != nil {
			v.log(LogError, "OP8 unmarshall error, %s, %s", err, redactedVoiceData(e.RawData))
			return
		}
		if hello.HeartbeatInterval <= 0 || hello.HeartbeatInterval > maxGatewayHeartbeatIntervalMsec {
			v.log(LogError, "invalid voice heartbeat interval %d", hello.HeartbeatInterval)
			return
		}

		// Start the voice websocket heartbeat to keep the connection alive
		go v.wsHeartbeat(wsConn, eventClose, hello.HeartbeatInterval)
		// TODO monitor a chan/bool to verify this was successful

	default:
		if v.LogLevel >= LogDebug {
			v.log(LogDebug, "unknown voice operation, %d, %s", e.Operation, redactedVoiceData(e.RawData))
		}
	}

	return
}

func (v *VoiceConnection) callVoiceSpeakingUpdateHandler(h VoiceSpeakingUpdateHandler, vs *VoiceSpeakingUpdate) {
	defer func() {
		if err := recover(); err != nil {
			v.log(LogError, "panic in VoiceSpeakingUpdate handler, %v", err)
		}
	}()

	h(v, vs)
}

func (v *VoiceConnection) failVoiceEncryption(wsConn *websocket.Conn, eventClose <-chan struct{}) {
	v.lifecycleMu.Lock()
	defer v.lifecycleMu.Unlock()
	v.Lock()
	if v.wsConn != wsConn || v.close != eventClose {
		v.Unlock()
		return
	}
	v.aead = nil
	v.encryptionMode = ""
	v.nonceCounter = 0
	v.op4 = voiceOP4{}
	v.Unlock()
	v.closeLocked(nil)
}

func selectVoiceEncryptionMode(modes []string) (string, error) {
	hasXChaCha := false
	for _, mode := range modes {
		switch mode {
		case voiceModeAES256GCMRTPSize:
			return mode, nil
		case voiceModeXChaCha20Poly1305RTPSize:
			hasXChaCha = true
		}
	}
	if hasXChaCha {
		return voiceModeXChaCha20Poly1305RTPSize, nil
	}
	return "", fmt.Errorf("no supported voice encryption mode")
}

func newVoiceAEAD(mode string, secretKey []int) (cipher.AEAD, error) {
	if len(secretKey) != chacha20poly1305.KeySize {
		return nil, fmt.Errorf("invalid voice secret key length %d", len(secretKey))
	}

	key := make([]byte, len(secretKey))
	for i, value := range secretKey {
		if value < 0 || value > 255 {
			return nil, fmt.Errorf("invalid voice secret key byte at index %d", i)
		}
		key[i] = byte(value)
	}

	switch mode {
	case voiceModeAES256GCMRTPSize:
		block, err := aes.NewCipher(key)
		if err != nil {
			return nil, fmt.Errorf("creating aes cipher: %w", err)
		}
		aead, err := cipher.NewGCM(block)
		if err != nil {
			return nil, fmt.Errorf("creating aes-gcm: %w", err)
		}
		return aead, nil
	case voiceModeXChaCha20Poly1305RTPSize:
		aead, err := chacha20poly1305.NewX(key)
		if err != nil {
			return nil, fmt.Errorf("creating xchacha20-poly1305: %w", err)
		}
		return aead, nil
	default:
		return nil, fmt.Errorf("unsupported voice encryption mode %q", mode)
	}
}

func setVoiceNonce(nonce []byte, counter uint32) {
	binary.BigEndian.PutUint32(nonce[:4], counter)
}

// encryptVoicePacket writes the sealed RTP packet into dst, growing it when it
// is too small, and returns the packet. dst must not overlap opus, nonce or
// header. The UDP write copies the packet, so a sender reuses dst per frame.
func encryptVoicePacket(dst []byte, aead cipher.AEAD, nonce, opus, header []byte) []byte {
	if need := len(header) + len(opus) + aead.Overhead() + 4; cap(dst) < need {
		dst = make([]byte, 0, need)
	}
	packet := append(dst[:0], header...)
	packet = aead.Seal(packet, nonce, opus, header)
	return append(packet, nonce[:4]...)
}

func redactedVoiceData(data []byte) string {
	var v interface{}
	if err := json.Unmarshal(data, &v); err != nil {
		return string(data)
	}

	redactVoiceValue(v)

	b, err := json.Marshal(v)
	if err != nil {
		return string(data)
	}

	return string(b)
}

func redactVoiceValue(v interface{}) {
	switch value := v.(type) {
	case map[string]interface{}:
		for k, nested := range value {
			if isVoiceSecretKey(k) {
				value[k] = "[REDACTED]"
				continue
			}
			redactVoiceValue(nested)
		}
	case []interface{}:
		for _, nested := range value {
			redactVoiceValue(nested)
		}
	}
}

func isVoiceSecretKey(key string) bool {
	switch key {
	case "token", "secret_key", "access_token", "refresh_token":
		return true
	}

	return false
}

type voiceHeartbeatOp struct {
	Op   int                `json:"op"` // Always 3
	Data voiceHeartbeatData `json:"d"`
}

type voiceHeartbeatData struct {
	Timestamp   int64 `json:"t"`
	SequenceAck int64 `json:"seq_ack"`
}

// NOTE :: When a guild voice server changes how do we shut this down
// properly, so a new connection can be setup without fuss?
//
// wsHeartbeat sends regular heartbeats to voice Discord so it knows the client
// is still connected.  If you do not send these heartbeats Discord will
// disconnect the websocket connection after a few seconds.
// A heartbeat that is not acknowledged (op 6) within one interval closes the
// websocket so the listener can resume on a fresh one.
func (v *VoiceConnection) wsHeartbeat(wsConn *websocket.Conn, close <-chan struct{}, i time.Duration) {

	if close == nil || wsConn == nil || i <= 0 || i > maxGatewayHeartbeatIntervalMsec {
		return
	}

	interval := i * time.Millisecond
	var err error
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	// A dead peer can keep accepting writes into kernel buffers, so only a
	// missing ACK reveals it. Each written heartbeat gets one full interval,
	// measured from the end of its write, for an ACK to arrive.
	ackTimer := time.NewTimer(interval)
	ackTimer.Stop()
	defer ackTimer.Stop()
	var ackDeadline <-chan time.Time
	var acksBefore uint64
	for {
		v.RLock()
		current := v.wsConn == wsConn && v.close == close
		endpoint := v.endpoint
		acks := v.heartbeatAcks
		v.RUnlock()
		if !current {
			return
		}
		if ackDeadline != nil && acks > acksBefore {
			ackTimer.Stop()
			ackDeadline = nil
		}
		if ackDeadline == nil {
			acksBefore = acks
		}

		v.log(LogDebug, "sending heartbeat packet")
		sequenceAck := v.voiceSequenceAck()
		v.wsMutex.Lock()
		err = wsConn.SetWriteDeadline(time.Now().Add(websocketWriteTimeout))
		if err == nil {
			err = wsConn.WriteJSON(voiceHeartbeatOp{3, voiceHeartbeatData{
				Timestamp:   time.Now().UnixNano() / int64(time.Millisecond),
				SequenceAck: sequenceAck,
			}})
		}
		if err == nil {
			err = wsConn.SetWriteDeadline(time.Time{})
		}
		v.wsMutex.Unlock()
		if err != nil {
			_ = wsConn.Close()
			v.log(LogError, "error sending heartbeat to voice endpoint %s, %s", endpoint, err)
			return
		}
		if ackDeadline == nil {
			// While an earlier heartbeat is still unacknowledged, keep its
			// deadline so a dead peer is not given extra time.
			ackTimer.Reset(interval)
			ackDeadline = ackTimer.C
		}

		for waiting := true; waiting; {
			select {
			case <-ticker.C:
				// continue loop and send heartbeat
				waiting = false
			case <-ackDeadline:
				v.RLock()
				acks = v.heartbeatAcks
				v.RUnlock()
				if acks <= acksBefore {
					// The listener sees the closed socket and resumes.
					_ = wsConn.Close()
					v.log(LogError, "voice endpoint %s did not acknowledge a heartbeat within %v, reconnecting", endpoint, interval)
					return
				}
				ackDeadline = nil
			case <-close:
				return
			}
		}
	}
}

// ------------------------------------------------------------------------------------------------
// Code related to the VoiceConnection UDP connection
// ------------------------------------------------------------------------------------------------

type voiceUDPData struct {
	Address string `json:"address"` // Public IP of machine running this code
	Port    uint16 `json:"port"`    // UDP Port of machine running this code
	Mode    string `json:"mode"`
}

type voiceUDPD struct {
	Protocol string       `json:"protocol"` // Always "udp" ?
	Data     voiceUDPData `json:"data"`
}

type voiceUDPOp struct {
	Op   int       `json:"op"` // Always 1
	Data voiceUDPD `json:"d"`
}

var voiceUDPReadTimeout = 5 * time.Second

// udpOpen opens a UDP connection to the voice server and completes the
// initial required handshake.  This connection is left open in the session
// and can be used to send or receive audio.  This should only be called
// from voice.wsEvent OP2
func (v *VoiceConnection) udpOpen(wsConn *websocket.Conn, closeChan <-chan struct{}) (err error) {
	v.RLock()
	if v.wsConn != wsConn || v.close != closeChan {
		v.RUnlock()
		return ErrWSNotFound
	}
	udpAlreadyOpen := v.udpConn != nil
	endpoint := v.endpoint
	encryptionMode := v.encryptionMode
	op2 := v.op2
	v.RUnlock()

	if wsConn == nil {
		return fmt.Errorf("nil voice websocket")
	}
	if udpAlreadyOpen {
		return fmt.Errorf("udp connection already open")
	}
	if closeChan == nil {
		return fmt.Errorf("nil close channel")
	}
	if endpoint == "" {
		return fmt.Errorf("empty endpoint")
	}
	if encryptionMode == "" {
		return fmt.Errorf("empty voice encryption mode")
	}

	host := op2.IP + ":" + strconv.Itoa(op2.Port)
	addr, err := net.ResolveUDPAddr("udp", host)
	if err != nil {
		v.log(LogWarning, "error resolving udp host %s, %s", host, err)
		return
	}

	v.log(LogInformational, "connecting to udp addr %s", addr.String())
	udpConn, err := net.DialUDP("udp", nil, addr)
	if err != nil {
		v.log(LogWarning, "error connecting to udp addr %s, %s", addr.String(), err)
		return
	}
	defer func() {
		if err != nil {
			_ = udpConn.Close()
			v.Lock()
			if v.udpConn == udpConn {
				v.udpConn = nil
			}
			v.Unlock()
		}
	}()

	v.Lock()
	current := v.wsConn == wsConn &&
		v.close == closeChan &&
		v.udpConn == nil &&
		v.encryptionMode == encryptionMode &&
		v.op2.IP == op2.IP &&
		v.op2.Port == op2.Port &&
		v.op2.SSRC == op2.SSRC
	if !current {
		v.Unlock()
		return ErrWSNotFound
	}
	v.udpConn = udpConn
	v.Unlock()

	isCurrent := func() bool {
		v.RLock()
		defer v.RUnlock()
		return v.wsConn == wsConn && v.udpConn == udpConn && v.close == closeChan
	}

	// Create a 74 byte array to store the packet data
	sb := make([]byte, 74)
	binary.BigEndian.PutUint16(sb, 1)            // Packet type (0x1 is request, 0x2 is response)
	binary.BigEndian.PutUint16(sb[2:], 70)       // Packet length (excluding type and length fields)
	binary.BigEndian.PutUint32(sb[4:], op2.SSRC) // The SSRC code from the Op 2 VoiceConnection event

	// And send that data over the UDP connection to Discord.
	_, err = udpConn.Write(sb)
	if err != nil {
		v.log(LogWarning, "udp write error to %s, %s", addr.String(), err)
		return
	}

	// Create a 74-byte array and listen for the initial handshake response
	// from Discord.  Once we get it parse the IP and PORT information out
	// of the response.  This should be our public IP and PORT as Discord
	// saw us.
	rb := make([]byte, 74)
	err = udpConn.SetReadDeadline(time.Now().Add(voiceUDPReadTimeout))
	if err != nil {
		v.log(LogWarning, "udp read deadline error, %s, %s", addr.String(), err)
		return
	}

	rlen, _, err := udpConn.ReadFromUDP(rb)
	if deadlineErr := udpConn.SetReadDeadline(time.Time{}); deadlineErr != nil && err == nil {
		err = deadlineErr
	}
	if err != nil {
		v.log(LogWarning, "udp read error, %s, %s", addr.String(), err)
		return
	}

	if rlen < 74 {
		v.log(LogWarning, "received udp packet too small")
		return fmt.Errorf("received udp packet too small")
	}

	// Loop over position 8 through 71 to grab the IP address.
	var ip string
	for i := 8; i < len(rb)-2; i++ {
		if rb[i] == 0 {
			break
		}
		ip += string(rb[i])
	}

	// Grab port from position 72 and 73
	port := binary.BigEndian.Uint16(rb[len(rb)-2:])

	// Take the data from above and send it back to Discord to finalize
	// the UDP connection handshake.

	data := voiceUDPOp{1, voiceUDPD{"udp", voiceUDPData{ip, port, encryptionMode}}}

	if !isCurrent() {
		return ErrWSNotFound
	}
	v.wsMutex.Lock()
	err = wsConn.SetWriteDeadline(time.Now().Add(websocketWriteTimeout))
	if err == nil {
		err = wsConn.WriteJSON(data)
	}
	if err == nil {
		err = wsConn.SetWriteDeadline(time.Time{})
	}
	v.wsMutex.Unlock()
	if err != nil {
		_ = wsConn.Close()
		v.log(LogWarning, "udp write error, %#v, %s", data, err)
		return
	}
	if !isCurrent() {
		return ErrWSNotFound
	}

	// start udpKeepAlive
	go v.udpKeepAlive(udpConn, closeChan, 5*time.Second)
	// TODO: find a way to check that it fired off okay

	return
}

// udpKeepAlive sends a udp packet to keep the udp connection open
// This is still a bit of a "proof of concept"
func (v *VoiceConnection) udpKeepAlive(udpConn *net.UDPConn, close <-chan struct{}, i time.Duration) {

	if udpConn == nil || close == nil {
		return
	}

	var err error
	var sequence uint64

	packet := make([]byte, 8)

	ticker := time.NewTicker(i)
	defer ticker.Stop()
	for {

		binary.LittleEndian.PutUint64(packet, sequence)
		sequence++

		_, err = udpConn.Write(packet)
		if err != nil {
			v.RLock()
			sameConnection := v.udpConn == udpConn && v.close == close
			v.RUnlock()
			if sameConnection {
				v.log(LogError, "write error, %s", err)
				go v.reconnectUDPIfCurrent(udpConn, close)
			}
			return
		}

		select {
		case <-ticker.C:
			// continue loop and send keepalive
		case <-close:
			return
		}
	}
}

// opusSender will listen on the given channel and send any
// pre-encoded opus audio to Discord.  Supposedly.
func (v *VoiceConnection) opusSender(udpConn *net.UDPConn, close <-chan struct{}, opus <-chan []byte, rate, size int) {

	if udpConn == nil || close == nil || rate <= 0 || size <= 0 {
		return
	}
	frameDuration := time.Second * time.Duration(size) / time.Duration(rate)
	if frameDuration <= 0 {
		return
	}

	defer func() {
		v.Lock()
		if v.udpConn == udpConn && v.close == close {
			v.Ready = false
		}
		v.Unlock()
	}()

	var sequence uint16
	var timestamp uint32
	var recvbuf []byte
	var ok bool
	var err error
	udpHeader := make([]byte, 12)
	var nonce []byte
	// Reused for every packet. It never leaves this goroutine: only the
	// AEAD from newVoiceAEAD and the UDP write, which copies it, see it.
	var sendbuf []byte
	var lastPacketAt time.Time
	sentAudio := false
	silenceFrames := 0

	// build the parts that don't change in the udpHeader
	udpHeader[0] = 0x80
	udpHeader[1] = 0x78
	v.RLock()
	ssrc := v.op2.SSRC
	v.RUnlock()
	binary.BigEndian.PutUint32(udpHeader[8:], ssrc)

	// start a send loop that loops until buf chan is closed
	ticker := time.NewTicker(frameDuration)
	defer ticker.Stop()
	for {
		received := false
		paced := false
		trailingSilence := false
		var silenceTick <-chan time.Time
		if sentAudio && silenceFrames < voiceOpusSilenceFrameCount {
			silenceTick = ticker.C
		}

		// Prefer queued audio on each send tick. When the source pauses or
		// closes, send the five silence frames required by Discord before
		// stopping transmission.
		select {
		case <-close:
			return
		case recvbuf, ok = <-opus:
			received = true
		case <-silenceTick:
			paced = true
			select {
			case recvbuf, ok = <-opus:
				received = true
			default:
			}
		}

		if !received || !ok {
			if !sentAudio || silenceFrames >= voiceOpusSilenceFrameCount {
				if received && !ok {
					return
				}
				continue
			}
			recvbuf = []byte(voiceOpusSilenceFrame)
			trailingSilence = true
		}

		v.RLock()
		speaking := v.speaking
		v.RUnlock()
		if !speaking {
			err := v.speakingFlags(VoiceSpeakingFlagMicrophone, udpConn, close)
			if err != nil {
				v.log(LogError, "error sending speaking packet, %s", err)
			}
		}

		var daveFrame []byte
		waitedForDAVE := false
		for {
			daveFrame, err = v.encryptDAVEFrame(ssrc, recvbuf)
			if !errors.Is(err, errDAVETransitionPending) {
				break
			}
			waitedForDAVE = true
			select {
			case <-close:
				return
			case <-ticker.C:
			}
		}
		if err != nil {
			v.log(LogDebug, "DAVE encrypt error, %s", err)
			if !waitedForDAVE {
				select {
				case <-close:
					return
				case <-ticker.C:
				}
			}
			continue
		}
		recvbuf = daveFrame

		// Block until this frame's send time unless the ticker or a pending
		// DAVE transition already provided the pacing delay.
		if !paced && !waitedForDAVE {
			select {
			case <-close:
				return
			case <-ticker.C:
			}
		} else {
			select {
			case <-close:
				return
			default:
			}
		}

		packetAt := time.Now()
		if !lastPacketAt.IsZero() {
			timestamp = interpolateVoiceTimestamp(
				timestamp,
				packetAt.Sub(lastPacketAt),
				frameDuration,
				uint32(size),
			)
		}

		// Add sequence and timestamp to udpPacket.
		binary.BigEndian.PutUint16(udpHeader[2:], sequence)
		binary.BigEndian.PutUint32(udpHeader[4:], timestamp)

		// encrypt the opus data
		// add incrementing nonce counter as per discord's requirements
		v.Lock()
		aead := v.aead
		nonceCounter := v.nonceCounter
		if aead != nil {
			v.nonceCounter++
		}
		v.Unlock()
		if aead == nil {
			continue
		}

		if len(nonce) != aead.NonceSize() {
			nonce = make([]byte, aead.NonceSize())
		}
		setVoiceNonce(nonce, nonceCounter)

		sendbuf = encryptVoicePacket(sendbuf, aead, nonce, recvbuf, udpHeader)

		_, err = udpConn.Write(sendbuf)

		if err != nil {
			v.RLock()
			sameConnection := v.udpConn == udpConn
			v.RUnlock()
			if sameConnection {
				v.log(LogError, "udp write error, %s", err)
				v.log(LogDebug, "voice struct: %p (details redacted)\n", v)
				go v.reconnectUDPIfCurrent(udpConn, close)
			}
			return
		}
		lastPacketAt = packetAt

		sequence++
		timestamp += uint32(size)
		if trailingSilence {
			silenceFrames++
			if silenceFrames == voiceOpusSilenceFrameCount {
				if err := v.speakingFlags(0, udpConn, close); err != nil {
					v.log(LogError, "error sending stop speaking packet, %s", err)
				}
			}
		} else {
			sentAudio = true
			silenceFrames = 0
		}
	}
}

func interpolateVoiceTimestamp(timestamp uint32, elapsed, frameDuration time.Duration, frameSize uint32) uint32 {
	if frameDuration <= 0 {
		return timestamp
	}

	elapsedFrames := elapsed / frameDuration
	if elapsedFrames < 2 {
		return timestamp
	}

	missedFrames := uint64(elapsedFrames - 1)
	return timestamp + uint32(missedFrames*uint64(frameSize))
}

// A Packet contains the headers and content of a received voice packet.
type Packet struct {
	SSRC      uint32
	Sequence  uint16
	Timestamp uint32
	Type      []byte
	Opus      []byte
	PCM       []int16
}

// opusReceiver listens on the UDP socket for incoming packets
// and sends them across the given channel
// NOTE :: This function may change names later.
func (v *VoiceConnection) opusReceiver(udpConn *net.UDPConn, close <-chan struct{}, c chan *Packet) {

	if udpConn == nil || close == nil {
		return
	}

	recvbuf := make([]byte, 2048)
	var nonce []byte
	var daveDrops daveDropReporter

	for {
		rlen, err := udpConn.Read(recvbuf)
		if err != nil {
			// Detect if we have been closed manually. If a Close() has already
			// happened, the udp connection we are listening on will be different
			// to the current session.
			v.RLock()
			sameConnection := v.udpConn == udpConn
			endpoint := v.endpoint
			v.RUnlock()
			if sameConnection {

				v.log(LogError, "udp read error, %s, %s", endpoint, err)
				v.log(LogDebug, "voice struct: %p (details redacted)\n", v)

				go v.reconnectUDPIfCurrent(udpConn, close)
			}
			return
		}

		select {
		case <-close:
			return
		default:
			// continue loop
		}

		// For now, skip anything except RTP v2 packets (audio).
		// RTP v2 => top two bits are 10 (0x80).
		if rlen < 12 || (recvbuf[0]&0xC0) != 0x80 {
			continue
		}

		// build a audio packet struct
		p := Packet{}
		p.Type = append([]byte(nil), recvbuf[0:2]...)
		p.Sequence = binary.BigEndian.Uint16(recvbuf[2:4])
		p.Timestamp = binary.BigEndian.Uint32(recvbuf[4:8])
		p.SSRC = binary.BigEndian.Uint32(recvbuf[8:12])

		// RTP header parsing for *_rtpsize AEAD modes:
		// - base RTP header is 12 bytes + 4 bytes per CSRC (CC).
		// - if extension bit (X) is set, ONLY the 4-byte extension preamble is unencrypted/AAD;
		//   the extension payload is encrypted and must be stripped after decryption.
		cc := int(recvbuf[0] & 0x0F)
		hasExt := (recvbuf[0] & 0x10) != 0

		baseHeaderLen := 12 + (4 * cc)
		if rlen < baseHeaderLen {
			continue
		}

		aadLen := baseHeaderLen
		extPayloadBytes := 0
		if hasExt {
			if rlen < baseHeaderLen+4 {
				continue
			}
			// Extension length is in 32-bit words at the end of the extension preamble.
			extLenWords := int(binary.BigEndian.Uint16(recvbuf[baseHeaderLen+2 : baseHeaderLen+4]))
			extPayloadBytes = extLenWords * 4
			aadLen = baseHeaderLen + 4
		}

		if rlen < aadLen+4 {
			continue
		}

		// decrypt opus data
		payload := recvbuf[aadLen:rlen]
		if len(payload) < 4 {
			continue
		}
		nonceCounter := payload[len(payload)-4:]
		cipherTextPayload := payload[:len(payload)-4]

		v.RLock()
		aead := v.aead
		v.RUnlock()
		if aead == nil {
			continue
		}
		if len(nonce) != aead.NonceSize() {
			nonce = make([]byte, aead.NonceSize())
		}
		setVoiceNonce(nonce, binary.BigEndian.Uint32(nonceCounter))
		// AAD must cover the unencrypted header portion.
		if plain, err := aead.Open(nil, nonce, cipherTextPayload, recvbuf[:aadLen]); err == nil {
			// If header extensions are present, strip decrypted extension payload to get to Opus.
			if extPayloadBytes > 0 {
				if len(plain) < extPayloadBytes {
					continue
				}
				plain = plain[extPayloadBytes:]
			}
			p.Opus = plain
		} else {
			continue
		}

		p.Opus, err = v.decryptDAVEFrame(p.SSRC, p.Opus)
		if err != nil {
			v.logDAVEDrop(&daveDrops, p.SSRC, err)
			continue
		}
		daveDrops.decrypted(p.SSRC)

		if c != nil {
			select {
			case c <- &p:
			case <-close:
				return
			}
		}
	}
}

// Reconnect will close down a voice connection then immediately try to
// reconnect to that session.
// NOTE : This func is messy and a WIP while I find what works.
// It will be cleaned up once a proven stable option is flushed out.
// aka: this is ugly shit code, please don't judge too harshly.
func (v *VoiceConnection) reconnectWithResume(canResume bool, wsConn *websocket.Conn, closeChan <-chan struct{}) {

	v.log(LogInformational, "called")

	v.Lock()
	// The listener may have queued this work before a replacement was installed.
	// A resumed websocket retains the close signal, so check both identities.
	if v.wsConn != wsConn || v.close != closeChan {
		v.Unlock()
		return
	}
	if v.reconnecting {
		if !canResume {
			v.reconnectAgain = true
			v.reconnectAgainVersion = v.joinVersion
		}
		v.log(LogInformational, "already reconnecting to channel %s, exiting", v.ChannelID)
		v.Unlock()
		return
	}
	v.reconnecting = true
	v.reconnectAgain = false
	v.Unlock()

	var joinVersion *uint64
	if canResume && v.canResumeVoice() && v.isSessionVoiceConnection() {
		if err := v.resumeVoice(); err == nil {
			v.log(LogInformational, "successfully resumed voice websocket")
			version, again := v.continueReconnect()
			if !again {
				return
			}
			joinVersion = &version
		} else {
			v.log(LogWarning, "could not resume voice websocket, %s", err)
		}
	}

	// A server update can replace the transport while resume is in flight.
	// Check ownership and close atomically with open/Close. A nil close
	// signal still permits recovery after an intervening UDP failure.
	v.lifecycleMu.Lock()
	v.Lock()
	if v.opening != nil || (v.close != nil && v.close != closeChan) {
		v.reconnecting = false
		v.reconnectAgain = false
		v.Unlock()
		v.lifecycleMu.Unlock()
		return
	}
	v.Unlock()
	closed := v.closeLocked(joinVersion)
	v.lifecycleMu.Unlock()
	v.reconnectUntilStable(closed)
}

func (v *VoiceConnection) reconnectUDPIfCurrent(udpConn *net.UDPConn, close <-chan struct{}) {
	v.lifecycleMu.Lock()
	v.Lock()
	if v.udpConn != udpConn || v.close != close {
		v.Unlock()
		v.lifecycleMu.Unlock()
		return
	}
	if v.reconnecting {
		v.reconnectAgain = true
		v.reconnectAgainVersion = v.joinVersion
		v.Unlock()
		v.closeLocked(nil)
		v.lifecycleMu.Unlock()
		return
	}
	v.reconnecting = true
	v.reconnectAgain = false
	v.Unlock()
	v.closeLocked(nil)
	v.lifecycleMu.Unlock()

	v.reconnectUntilStable(true)
}

func (v *VoiceConnection) reconnectUntilStable(closed bool) {
	for {
		if closed {
			v.reconnectAfterClose()
		}
		version, again := v.continueReconnect()
		if !again {
			return
		}
		// A public join can supersede queued work before teardown. If its
		// version no longer owns the close, recheck without starting recovery.
		closed = v.closeWithJoinVersion(&version)
	}
}

func (v *VoiceConnection) continueReconnect() (uint64, bool) {
	v.Lock()
	defer v.Unlock()
	if v.reconnectAgain {
		v.reconnectAgain = false
		if v.reconnectAgainVersion == v.joinVersion {
			return v.reconnectAgainVersion, true
		}
	}
	v.reconnecting = false
	return 0, false
}

func (v *VoiceConnection) reconnectAfterClose() {

	v.Lock()
	session := v.session
	if session == nil || v.disconnecting {
		v.Unlock()
		return
	}
	if v.disconnectCancel == nil {
		v.disconnectCancel = make(chan struct{})
	}
	disconnectCancel := v.disconnectCancel
	v.Unlock()
	if !v.isSessionVoiceConnection() {
		return
	}
	cancel := session.reconnectCancelSignal()

	wait := time.Duration(1)
	for {

		timer := time.NewTimer(wait * time.Second)
		select {
		case <-timer.C:
		case <-cancel:
			timer.Stop()
			return
		case <-disconnectCancel:
			timer.Stop()
			return
		}
		wait *= 2
		if wait > 600 {
			wait = 600
		}

		v.RLock()
		session := v.session
		guildID := v.GuildID
		channelID := v.ChannelID
		mute := v.mute
		deaf := v.deaf
		retryVersion := v.joinVersion
		v.RUnlock()
		if session == nil {
			return
		}

		session.RLock()
		current := session.VoiceConnections[guildID] == v
		dataReady := session.DataReady
		wsConn := session.wsConn
		session.RUnlock()
		if !current {
			return
		}
		if !dataReady || wsConn == nil {
			v.log(LogInformational, "cannot reconnect to channel %s with unready session", channelID)
			continue
		}

		v.log(LogInformational, "trying to reconnect to channel %s", channelID)

		_, joinVersion, err := session.channelVoiceJoin(guildID, channelID, mute, deaf, v, retryVersion)
		if err == nil {
			v.log(LogInformational, "successfully reconnected to channel %s", channelID)
			return
		}

		v.log(LogInformational, "error reconnecting to channel %s, %s", channelID, err)

		// if the reconnect above didn't work lets just send a disconnect
		// packet to reset things.
		sent, err := v.sendDisconnectIfCurrent(joinVersion)
		if !sent {
			return
		}
		if err != nil {
			v.log(LogError, "error sending disconnect packet, %s", err)
		}

	}
}

// sendDisconnectIfCurrent sends a voice state reset only while this
// connection and join attempt still own its guild entry. The check and OP4
// write are serialized with joins and permanent disconnects.
func (v *VoiceConnection) sendDisconnectIfCurrent(joinVersion uint64) (sent bool, err error) {
	v.RLock()
	session := v.session
	guildID := v.GuildID
	v.RUnlock()
	if session == nil {
		return false, nil
	}

	session.voiceMutex.Lock()
	v.RLock()
	current := v.session == session && v.GuildID == guildID && !v.disconnecting && v.joinVersion == joinVersion
	v.RUnlock()
	if current {
		session.RLock()
		current = session.VoiceConnections[guildID] == v
		session.RUnlock()
	}
	if current {
		err = session.channelVoiceJoinManual(guildID, "", true, true)
		sent = true
	}
	session.voiceMutex.Unlock()
	return
}

func (v *VoiceConnection) isSessionVoiceConnection() bool {
	v.RLock()
	session := v.session
	guildID := v.GuildID
	v.RUnlock()
	if session == nil {
		return false
	}

	session.RLock()
	defer session.RUnlock()

	return session.VoiceConnections[guildID] == v
}
