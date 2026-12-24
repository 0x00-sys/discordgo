//go:build linux || darwin

package discordgo

// Fleet measurements: thousands of sessions from New against a fake gateway
// that runs in a second process, over loopback TLS. Everything here skips
// unless DISCORDGO_FLEET=1. See docs/perf/2026-12-23-fleet-scale/REPORT.md for
// the commands. Nothing connects to Discord.

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"math"
	"math/big"
	mrand "math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"runtime/debug"
	"runtime/pprof"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

const (
	fleetSeed            = 20261223
	fleetPorts           = 4
	fleetConcurrentOpens = 64 // identical in every run
	fleetWorkers         = 8  // gateway event senders
	fleetEventIDBase     = int64(1200000000000000000)
	fleetUsersPerGuild   = 20 // users that send replay events in one guild
)

// ---------------------------------------------------------------------------
// Fixture layout. Both processes derive it from the same code and seed.
// ---------------------------------------------------------------------------

func fleetMix(parts ...uint64) uint64 {
	h := uint64(fleetSeed)
	for _, p := range parts {
		h += p + 0x9e3779b97f4a7c15
		h = (h ^ (h >> 30)) * 0xbf58476d1ce4e5b9
		h = (h ^ (h >> 27)) * 0x94d049bb133111eb
		h ^= h >> 31
	}
	return h
}

// fleetID returns a unique looking 18 or 19 digit snowflake.
func fleetID(kind string, parts ...int) string {
	p := []uint64{uint64(kind[0])<<8 | uint64(kind[len(kind)-1])}
	for _, v := range parts {
		p = append(p, uint64(v))
	}
	return strconv.FormatUint(700000000000000000+fleetMix(p...)%500000000000000000, 10)
}

func fleetHash(parts ...int) string {
	p := []uint64{'h'}
	for _, v := range parts {
		p = append(p, uint64(v))
	}
	var b [16]byte
	binary.LittleEndian.PutUint64(b[:], fleetMix(p...))
	binary.LittleEndian.PutUint64(b[8:], fleetMix(append(p, 1)...))
	return hex.EncodeToString(b[:])
}

type fleetLayout struct {
	Fixture   string // small, mixed, wide, solo, digest
	Bots      int
	Channels  int // fixed guild size, 0 picks the mixed distribution
	Interval  int // heartbeat interval in ms
	BigRecord bool
}

// guilds returns the guild numbers bot belongs to.
func (l fleetLayout) guilds(bot int) []int {
	if l.Fixture != "mixed" {
		return []int{bot}
	}
	span := func(first, n int) []int {
		g := make([]int, n)
		for i := range g {
			g[i] = first + i
		}
		return g
	}
	switch {
	case bot < 700:
		return []int{bot / 4} // four bots of one platform per guild
	case bot < 7000:
		return []int{bot}
	case bot < 9500:
		return span(10000+(bot-7000)*5, 5)
	case bot < 9990:
		return span(30000+(bot-9500)*20, 20)
	default:
		return span(50000+(bot-9990)*500, 500)
	}
}

func (l fleetLayout) channels(guild int) int {
	if l.Channels != 0 {
		return l.Channels
	}
	switch n := fleetMix('s', uint64(guild)) % 10; {
	case n < 6:
		return 12
	case n < 9:
		return 50
	default:
		return 150
	}
}

// handled lists the event types bot has a typed handler for: interactions on
// every bot plus one more, so each bot has two handlers.
func (l fleetLayout) handled(bot int) [2]string {
	if l.Fixture == "mixed" {
		switch bot % 4 {
		case 2:
			return [2]string{interactionCreateEventType, messageReactionAddEventType}
		case 3:
			return [2]string{interactionCreateEventType, guildMemberUpdateEventType}
		}
	}
	return [2]string{interactionCreateEventType, messageCreateEventType}
}

// ---------------------------------------------------------------------------
// Payloads
// ---------------------------------------------------------------------------

var fleetWords = strings.Fields(`general chat support tickets staff logs welcome rules news updates music gaming art memes voice lounge
bots commands trading market events giveaways suggestions feedback bugs reports dev design admin moderation archive media clips screenshots`)

func fleetWord(parts ...int) string {
	p := []uint64{'w'}
	for _, v := range parts {
		p = append(p, uint64(v))
	}
	h := fleetMix(p...)
	n := uint64(len(fleetWords))
	return fleetWords[h%n] + "-" + fleetWords[(h>>16)%n]
}

func fleetUser(g, u int) string {
	name := fleetWord(g, u, 7)
	return `{"username":"` + name + `","public_flags":0,"primary_guild":null,"id":"` + fleetID("user", g, u) + `","global_name":"` + name + ` ` + strconv.Itoa(u) +
		`","display_name_styles":null,"discriminator":"0","collectibles":null,"clan":null,"avatar_decoration_data":null,"avatar":"` + fleetHash(g, u, 1) + `"}`
}

func fleetMemberFields(g, u int, nick string) string {
	return `"roles":["` + fleetID("role", g, 1+u%29) + `","` + fleetID("role", g, 1+(u*7)%29) + `"],"premium_since":null,"pending":false,"nick":` + nick +
		`,"mute":false,"joined_at":"2024-03-01T12:34:56.789000+00:00","flags":0,"deaf":false,"communication_disabled_until":null,"banner":null,"avatar":null`
}

// fleetGuildJSON is a GUILD_CREATE body with 30 roles, 50 emojis and 2
// members. With 50 channels it is about 31 KB.
func fleetGuildJSON(guild, channels int) []byte {
	b := make([]byte, 0, 18<<10+channels*300)
	id := fleetID("guild", guild)
	b = fmt.Appendf(b, `{"id":%q,"name":%q,"icon":%q,"splash":null,"discovery_splash":null,"owner_id":%q,"region":"us-east","afk_channel_id":null,"afk_timeout":300,"widget_enabled":false,"verification_level":1,"default_message_notifications":1,"explicit_content_filter":2,"mfa_level":0,"application_id":null,"system_channel_id":%q,"system_channel_flags":0,"rules_channel_id":%q,"public_updates_channel_id":%q,"joined_at":"2025-05-01T12:34:56.789000+00:00","large":false,"unavailable":false,"member_count":%d,"max_presences":null,"max_members":500000,"vanity_url_code":null,"description":null,"banner":null,"premium_tier":1,"premium_subscription_count":3,"preferred_locale":"en-US","nsfw_level":0,"premium_progress_bar_enabled":false,"features":["COMMUNITY","NEWS","ANIMATED_ICON","INVITE_SPLASH"],"voice_states":[],"threads":[],"presences":[],"stage_instances":[],"guild_scheduled_events":[],"stickers":[],"soundboard_sounds":[]`,
		id, fleetWord(guild), fleetHash(guild), fleetID("user", guild, 0), fleetID("chan", guild, 1), fleetID("chan", guild, 2), fleetID("chan", guild, 3), 50+guild%900)
	b = append(b, `,"roles":[`...)
	for r := range 30 {
		rid, perms := fleetID("role", guild, r), "0"
		name := fleetWord(guild, r, 2)
		if r == 0 {
			rid, perms, name = id, "2248473465835073", "@everyone"
		} else {
			b = append(b, ',')
			if r < 4 {
				perms = "1099511627775"
			}
		}
		color := fleetMix('c', uint64(guild), uint64(r)) % 0xffffff
		b = fmt.Appendf(b, `{"id":%q,"name":%q,"permissions":%q,"position":%d,"color":%d,"hoist":false,"managed":false,"mentionable":false,"icon":null,"unicode_emoji":null,"flags":0}`,
			rid, name, perms, r, color)
	}
	b = append(b, `],"emojis":[`...)
	for e := range 50 {
		if e > 0 {
			b = append(b, ',')
		}
		b = fmt.Appendf(b, `{"roles":[],"require_colons":true,"name":"%s_%d","managed":false,"id":%q,"available":true,"animated":%t}`,
			strings.ReplaceAll(fleetWord(guild, e, 3), "-", "_"), e, fleetID("emoji", guild, e), e%5 == 0)
	}
	b = append(b, `],"members":[`...)
	for u := range 2 {
		if u > 0 {
			b = append(b, ',')
		}
		b = fmt.Appendf(b, `{"user":%s,%s}`, fleetUser(guild, u), fleetMemberFields(guild, u, "null"))
	}
	b = append(b, `],"channels":[`...)
	for c := range channels {
		if c > 0 {
			b = append(b, ',')
		}
		b = append(b, fleetChannelJSON(guild, c)...)
	}
	return append(b, `]}`...)
}

func fleetChannelJSON(guild, c int) string {
	parent, typ, last, topic := "null", 0, `"`+fleetID("msg", guild, c)+`"`, "null"
	if c%10 == 0 {
		typ, last = 4, "null"
	} else {
		parent = `"` + fleetID("chan", guild, c-c%10) + `"`
		if c%10 == 9 {
			typ = 2
		}
		if c%8 == 1 {
			topic = `"` + fleetWord(guild, c, 5) + ` and more about ` + fleetWord(guild, c, 6) + `"`
		}
	}
	overwrites := fmt.Sprintf(`{"type":0,"id":%q,"deny":"1024","allow":"0"}`, fleetID("guild", guild))
	if c%5 == 0 {
		overwrites += fmt.Sprintf(`,{"type":0,"id":%q,"deny":"0","allow":"1024"}`, fleetID("role", guild, 1+c%29))
	}
	return fmt.Sprintf(`{"type":%d,"topic":%s,"rate_limit_per_user":0,"position":%d,"permission_overwrites":[%s],"parent_id":%s,"nsfw":false,"name":%q,"last_message_id":%s,"id":%q,"flags":0}`,
		typ, topic, c, overwrites, parent, fleetWord(guild, c, 4), last, fleetID("chan", guild, c))
}

func fleetReadyJSON(l fleetLayout, bot int, session, resumeURL string) []byte {
	var b []byte
	b = fmt.Appendf(b, `{"v":10,"user_settings":{},"user":{"verified":true,"username":"bot-%d","primary_guild":null,"mfa_enabled":true,"id":%q,"global_name":null,"flags":0,"email":null,"discriminator":"1234","clan":null,"bot":true,"avatar":%q},"session_type":"normal","session_id":%q,"resume_gateway_url":%q,"relationships":[],"private_channels":[],"presences":[],"guilds":[`,
		bot, fleetID("bot", bot), fleetHash(bot, 9), session, resumeURL)
	for i, g := range l.guilds(bot) {
		if i > 0 {
			b = append(b, ',')
		}
		b = fmt.Appendf(b, `{"unavailable":true,"id":%q}`, fleetID("guild", g))
	}
	return fmt.Appendf(b, `],"guild_join_requests":[],"geo_ordered_rtc_regions":["newark","us-east"],"application":{"id":%q,"flags":565248},"_trace":["[\"gateway-prd-us-east1-b-0000\",{\"micros\":100000}]"]}`,
		fleetID("bot", bot))
}

// fleetEventJSON is a realistic dispatch body. idx is recoverable from every
// type that has a handler, see fleetEventIndex.
func fleetEventJSON(typ string, guild, channels, user, idx int) string {
	gid := fleetID("guild", guild)
	cid := fleetID("chan", guild, 1+(idx*7)%(channels-1))
	eid := strconv.FormatInt(fleetEventIDBase+int64(idx), 10)
	switch typ {
	case messageCreateEventType, messageUpdateEventType:
		edited := "null"
		if typ == messageUpdateEventType {
			edited = `"2026-12-23T10:00:05.000000+00:00"`
		}
		return `{"type":0,"tts":false,"timestamp":"2026-12-23T10:00:00.000000+00:00","pinned":false,"nonce":"` + eid + `","mentions":[],"mention_roles":[],"mention_everyone":false,"member":{` +
			fleetMemberFields(guild, user, "null") + `},"id":"` + eid + `","flags":0,"embeds":[],"edited_timestamp":` + edited + `,"content":"hey ` + fleetWord(idx) + `, did anyone look at ` + fleetWord(idx, 1) +
			` yet? I think it broke","components":[],"channel_type":0,"channel_id":"` + cid + `","author":` + fleetUser(guild, user) + `,"attachments":[],"guild_id":"` + gid + `"}`
	case typingStartEventType:
		return `{"user_id":"` + fleetID("user", guild, user) + `","timestamp":1766484000,"member":{"user":` + fleetUser(guild, user) + `,` + fleetMemberFields(guild, user, "null") +
			`},"channel_id":"` + cid + `","guild_id":"` + gid + `"}`
	case messageReactionAddEventType:
		return `{"user_id":"` + fleetID("user", guild, user) + `","type":0,"message_id":"` + eid + `","message_author_id":"` + fleetID("user", guild, 1) + `","member":{"user":` + fleetUser(guild, user) + `,` +
			fleetMemberFields(guild, user, "null") + `},"emoji":{"name":"🔥","id":null},"channel_id":"` + cid + `","burst":false,"guild_id":"` + gid + `"}`
	case voiceStateUpdateEventType:
		channel := `"` + cid + `"`
		if idx%3 == 0 {
			channel = "null"
		}
		return `{"member":{"user":` + fleetUser(guild, user) + `,` + fleetMemberFields(guild, user, "null") + `},"user_id":"` + fleetID("user", guild, user) + `","suppress":false,"session_id":"` + fleetHash(idx, 3) +
			`","self_video":false,"self_mute":` + strconv.FormatBool(idx%2 == 0) + `,"self_deaf":false,"request_to_speak_timestamp":null,"mute":false,"guild_id":"` + gid + `","deaf":false,"channel_id":` + channel + `}`
	case guildMemberUpdateEventType:
		return `{"user":` + fleetUser(guild, user) + `,` + fleetMemberFields(guild, user, `"n`+strconv.Itoa(idx)+`"`) + `,"guild_id":"` + gid + `"}`
	case presenceUpdateEventType:
		return `{"user":{"id":"` + fleetID("user", guild, user) + `"},"status":"` + []string{"online", "idle", "dnd"}[idx%3] + `","guild_id":"` + gid +
			`","client_status":{"desktop":"online"},"activities":[{"type":0,"timestamps":{"start":1766484000000},"state":"In a match","session_id":"` + fleetHash(idx, 4) + `","name":"Some Game","id":"` + fleetHash(idx, 5)[:15] +
			`","details":"Ranked","created_at":1766484000123,"assets":{"large_text":"Map","large_image":"mp:external/` + fleetHash(idx, 6) + `/def.png"},"application_id":"356875570916753438"}]}`
	case interactionCreateEventType:
		return `{"version":1,"type":2,"token":"` + fleetHash(idx, 7) + fleetHash(idx, 8) + `","member":{"user":` + fleetUser(guild, user) + `,` + fleetMemberFields(guild, user, "null") + `,"permissions":"2248473465835073"},"locale":"en-US","id":"` + eid +
			`","guild_locale":"en-US","guild_id":"` + gid + `","guild":{"locale":"en-US","id":"` + gid + `","features":["COMMUNITY","NEWS"]},"entitlements":[],"entitlement_sku_ids":[],"data":{"type":1,"options":[{"value":"` + fleetWord(idx, 2) +
			`","type":3,"name":"query"},{"value":5,"type":4,"name":"count"}],"name":"search","id":"` + fleetID("cmd", 1) + `"},"context":0,"channel_id":"` + cid + `","channel":{"type":0,"topic":null,"rate_limit_per_user":0,"position":1,"permissions":"2248473465835073","parent_id":null,"nsfw":false,"name":"` +
			fleetWord(guild, 1, 4) + `","last_message_id":"` + eid + `","id":"` + cid + `","guild_id":"` + gid + `","flags":0},"authorizing_integration_owners":{"0":"` + gid + `"},"attachment_size_limit":10485760,"application_id":"` + fleetID("bot", guild) + `","app_permissions":"2248473465835073"}`
	}
	panic("no fleet payload for " + typ)
}

func fleetEventIndex(i any) int {
	id := ""
	switch e := i.(type) {
	case *MessageCreate:
		id = e.ID
	case *InteractionCreate:
		id = e.ID
	case *MessageReactionAdd:
		id = e.MessageID
	case *PresenceUpdate:
		return -1
	case *GuildMemberUpdate:
		n, err := strconv.Atoi(strings.TrimPrefix(e.Nick, "n"))
		if err != nil {
			return -1
		}
		return n
	}
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return -1
	}
	return int(n - fleetEventIDBase)
}

// fleetReplayType picks from the replay mix, in percent.
func fleetReplayType(rng *mrand.Rand) string {
	switch n := rng.IntN(100); {
	case n < 40:
		return messageCreateEventType
	case n < 60:
		return typingStartEventType
	case n < 70:
		return messageReactionAddEventType
	case n < 80:
		return voiceStateUpdateEventType
	case n < 85:
		return messageUpdateEventType
	case n < 90:
		return guildMemberUpdateEventType
	case n < 95:
		return presenceUpdateEventType
	default:
		return interactionCreateEventType
	}
}

// ---------------------------------------------------------------------------
// Fake gateway process
// ---------------------------------------------------------------------------

type fleetCommand struct {
	Cmd    string // events, drop, forget, stats
	Type   string // event type, or "replay"
	Count  int
	Rate   int // events per second, 0 sends as fast as the client reads
	Bots   int // events go to the first Bots bots, 0 means all
	Op7    bool
	Reject bool // every tenth resume gets a non-resumable Op 9
}

type fleetReply struct {
	Seqs     []int64 // last sequence sent to each bot
	Handled  int     // events a typed handler must have received
	TimesTo  string  // file with one send time per event
	Gateway  int64   // GET /gateway calls so far
	Identify int64
	Resume   int64
	Peak     int64 // most accepted connections without a finished handshake
	Missed   int64 // heartbeats that did not come, on the current connections
	Beats    int64
	MinBeats int64 // fewest heartbeats on one open connection
	Conns    int64
}

type fleetConn struct {
	mu    sync.Mutex
	ws    *websocket.Conn
	bot   int
	seq   *int64
	ready bool

	beat          sync.Mutex
	last          time.Time // of the last heartbeat, or of Identify
	beats, missed int64
}

// overdue counts the heartbeats that should have come since the last one. A
// heartbeat may be half an interval late. Requires c.beat.
func (c *fleetConn) overdue(interval time.Duration) int64 {
	if c.last.IsZero() {
		return 0 // not identified yet
	}
	return max(int64((time.Since(c.last)+interval/2)/interval)-1, 0)
}

// alive notes a sign of life, which is a heartbeat or Identify.
func (c *fleetConn) alive(interval time.Duration, heartbeat bool) {
	c.beat.Lock()
	defer c.beat.Unlock()
	c.missed += c.overdue(interval)
	c.last = time.Now()
	if heartbeat {
		c.beats++
	}
}

type fleetServer struct {
	layout   fleetLayout
	urls     []string
	dir      string
	upgrader websocket.Upgrader

	mu       sync.Mutex
	conns    []*fleetConn // current connection per bot
	seqs     []int64      // survives a resume
	rejected []bool
	reject   bool
	dropped  []bool // bots that have to come back
	waiting  int    // number of them
	back     chan struct{}

	gateway, identify, resume, beats, live atomic.Int64
	inflight, peak                         atomic.Int64
}

type fleetHandshake struct {
	net.Conn
	server *fleetServer
	done   atomic.Bool
}

func (h *fleetHandshake) finish() {
	if h.done.CompareAndSwap(false, true) {
		h.server.inflight.Add(-1)
	}
}

func (h *fleetHandshake) Close() error {
	h.finish()
	return h.Conn.Close()
}

type fleetListener struct {
	net.Listener
	server *fleetServer
}

func (l fleetListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	n := l.server.inflight.Add(1)
	for {
		p := l.server.peak.Load()
		if n <= p || l.server.peak.CompareAndSwap(p, n) {
			break
		}
	}
	return &fleetHandshake{Conn: c, server: l.server}, nil
}

type fleetConnKey struct{}

var fleetZlibPool = sync.Pool{New: func() any { return zlib.NewWriter(io.Discard) }}

func fleetFrame(op int, seq int64, typ string, data []byte) []byte {
	b := make([]byte, 0, len(data)+80)
	if op != 0 {
		return fmt.Appendf(b, `{"t":null,"s":null,"op":%d,"d":%s}`, op, data)
	}
	return fmt.Appendf(b, `{"t":%q,"s":%d,"op":0,"d":%s}`, typ, seq, data)
}

func fleetDeflate(b []byte) []byte {
	var out bytes.Buffer
	z := fleetZlibPool.Get().(*zlib.Writer)
	z.Reset(&out)
	_, _ = z.Write(b)
	_ = z.Close()
	fleetZlibPool.Put(z)
	return out.Bytes()
}

// send writes one frame. stamp, when not nil, gets the time just before the
// socket write.
func (c *fleetConn) send(op int, typ string, data []byte, compress bool, stamp *int64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if op == 0 {
		*c.seq++
	}
	frame := fleetFrame(op, *c.seq, typ, data)
	mt := websocket.TextMessage
	if compress {
		frame, mt = fleetDeflate(frame), websocket.BinaryMessage
	}
	if stamp != nil {
		*stamp = time.Now().UnixNano()
	}
	return c.ws.WriteMessage(mt, frame)
}

func (f *fleetServer) serveWS(w http.ResponseWriter, r *http.Request) {
	ws, err := f.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = ws.Close() }()
	f.live.Add(1)
	defer f.live.Add(-1)
	interval := time.Duration(f.layout.Interval) * time.Millisecond
	c := &fleetConn{ws: ws, seq: new(int64)}
	if err = c.send(10, "", fmt.Appendf(nil, `{"heartbeat_interval":%d,"_trace":["[\"gateway-prd\",{\"micros\":0.0}]"]}`, f.layout.Interval), false, nil); err != nil {
		return
	}
	for {
		_, data, err := ws.ReadMessage()
		if err != nil {
			return
		}
		var op struct {
			Op int `json:"op"`
			D  json.RawMessage
		}
		if err = json.Unmarshal(data, &op); err != nil {
			return
		}
		switch op.Op {
		case 1:
			c.alive(interval, true)
			f.beats.Add(1)
			_ = c.send(11, "", []byte("null"), false, nil)
		case 2, 6:
			var hello struct {
				Token     string `json:"token"`
				SessionID string `json:"session_id"`
			}
			if err = json.Unmarshal(op.D, &hello); err != nil {
				return
			}
			if c.bot, err = strconv.Atoi(strings.TrimPrefix(hello.Token, "Bot ")); err != nil {
				return
			}
			c.alive(interval, false)
			if !f.start(c, op.Op == 6) {
				return
			}
		}
	}
}

func (f *fleetServer) start(c *fleetConn, resume bool) bool {
	f.mu.Lock()
	if resume && f.reject && c.bot%10 == 0 && !f.rejected[c.bot] {
		f.rejected[c.bot] = true
		f.mu.Unlock()
		_ = c.send(9, "", []byte("false"), false, nil)
		return true
	}
	c.seq = &f.seqs[c.bot]
	if !resume {
		*c.seq = 0
	}
	f.mu.Unlock()

	if resume {
		f.resume.Add(1)
		if c.send(0, resumedEventType, []byte(`{"_trace":["[\"gateway-prd\",{\"micros\":0.0}]"]}`), true, nil) != nil {
			return false
		}
	} else {
		n := f.identify.Add(1)
		ready := fleetReadyJSON(f.layout, c.bot, fmt.Sprintf("s%d-%d", c.bot, n), f.urls[int(n)%len(f.urls)])
		if c.send(0, readyEventType, ready, true, nil) != nil {
			return false
		}
		if f.layout.Fixture == "digest" {
			for i, frame := range fleetDigestFrames() {
				if c.send(0, frame[0], []byte(frame[1]), i%2 == 0, nil) != nil {
					return false
				}
			}
		} else {
			for _, g := range f.layout.guilds(c.bot) {
				if c.send(0, guildCreateEventType, fleetGuildJSON(g, f.layout.channels(g)), true, nil) != nil {
					return false
				}
			}
		}
	}

	f.mu.Lock()
	c.ready = true
	f.conns[c.bot] = c
	if f.dropped[c.bot] {
		f.dropped[c.bot] = false
		if f.waiting--; f.waiting == 0 {
			f.back <- struct{}{}
		}
	}
	f.mu.Unlock()
	return true
}

func (f *fleetServer) events(cmd fleetCommand) fleetReply {
	bots := cmd.Bots
	if bots == 0 {
		bots = f.layout.Bots
	}
	times := make([]int64, cmd.Count)
	var handled atomic.Int64
	var wg sync.WaitGroup
	for w := range fleetWorkers {
		wg.Go(func() {
			// Every guild membership is equally likely, so a bot in many
			// guilds gets more events. One worker owns a bot, which keeps
			// its events in order.
			type membership struct{ bot, guild int }
			var members []membership
			for bot := w; bot < bots; bot += fleetWorkers {
				for _, g := range f.layout.guilds(bot) {
					members = append(members, membership{bot, g})
				}
			}
			if len(members) == 0 {
				return
			}
			rng := mrand.New(mrand.NewPCG(fleetSeed, uint64(w)))
			begin := time.Now()
			workers := min(fleetWorkers, bots)
			for n, idx := 0, w; idx < cmd.Count; n, idx = n+1, idx+workers {
				m := members[rng.IntN(len(members))]
				typ := cmd.Type
				if typ == "replay" {
					typ = fleetReplayType(rng)
				}
				data := fleetEventJSON(typ, m.guild, f.layout.channels(m.guild), rng.IntN(fleetUsersPerGuild), idx)
				if cmd.Rate > 0 {
					due := begin.Add(time.Duration(n) * time.Second * time.Duration(workers) / time.Duration(cmd.Rate))
					if d := time.Until(due); d > 0 {
						time.Sleep(d)
					}
				}
				if h := f.layout.handled(m.bot); h[0] == typ || h[1] == typ {
					handled.Add(1)
				}
				f.mu.Lock()
				c := f.conns[m.bot]
				f.mu.Unlock()
				if err := c.send(0, typ, []byte(data), rng.IntN(2) == 0, &times[idx]); err != nil {
					log.Printf("bot %d: %v", m.bot, err)
				}
			}
		})
	}
	wg.Wait()
	file, err := os.CreateTemp(f.dir, "times")
	if err != nil {
		log.Fatal(err)
	}
	out := bufio.NewWriter(file)
	_ = binary.Write(out, binary.LittleEndian, times)
	_ = out.Flush()
	_ = file.Close()
	return fleetReply{Handled: int(handled.Load()), TimesTo: file.Name()}
}

func (f *fleetServer) drop(cmd fleetCommand) fleetReply {
	f.peak.Store(f.inflight.Load())
	n := cmd.Bots
	if n == 0 {
		n = f.layout.Bots
	}
	f.mu.Lock()
	f.reject = cmd.Reject
	clear(f.rejected)
	f.waiting = n
	for i := range n {
		f.dropped[i] = true
	}
	conns := slices.Clone(f.conns[:n])
	f.mu.Unlock()
	for _, c := range conns {
		if cmd.Op7 {
			_ = c.send(7, "", []byte("null"), false, nil)
		} else {
			// Drop the TCP connection without a close frame, like an outage.
			_ = c.ws.NetConn().(*tls.Conn).NetConn().Close()
		}
	}
	<-f.back
	return fleetReply{}
}

// TestFleetServer is the fake gateway. The fleet tests start it as a child
// process; it is not a test of its own.
func TestFleetServer(t *testing.T) {
	dir := os.Getenv("DISCORDGO_FLEET_SERVER")
	if dir == "" {
		t.Skip("child process of the fleet tests")
	}
	f := &fleetServer{dir: dir, back: make(chan struct{}, 1), upgrader: websocket.Upgrader{ReadBufferSize: 512, WriteBufferSize: 64 << 10, WriteBufferPool: &sync.Pool{}}} // one frame per message
	if err := json.Unmarshal([]byte(os.Getenv("DISCORDGO_FLEET_LAYOUT")), &f.layout); err != nil {
		t.Fatal(err)
	}
	f.conns = make([]*fleetConn, f.layout.Bots)
	f.seqs = make([]int64, f.layout.Bots)
	f.rejected = make([]bool, f.layout.Bots)
	f.dropped = make([]bool, f.layout.Bots)
	cert, err := tls.LoadX509KeyPair(filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem"))
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/{version}/gateway", func(w http.ResponseWriter, _ *http.Request) {
		n := f.gateway.Add(1)
		_, _ = fmt.Fprintf(w, `{"url":%q}`, f.urls[int(n)%len(f.urls)])
	})
	mux.HandleFunc("/", f.serveWS)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Context().Value(fleetConnKey{}).(*fleetHandshake).finish()
		mux.ServeHTTP(w, r)
	})
	var ports []string
	config := &tls.Config{Certificates: []tls.Certificate{cert}, NextProtos: []string{"h2", "http/1.1"}, DynamicRecordSizingDisabled: f.layout.BigRecord}
	forget := func() {
		var key [32]byte
		_, _ = rand.Read(key[:])
		config.SetSessionTicketKeys([][32]byte{key})
	}
	forget()
	var listeners []net.Listener
	for range fleetPorts {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		listeners = append(listeners, l)
		ports = append(ports, l.Addr().String())
		f.urls = append(f.urls, "wss://"+l.Addr().String())
	}
	for _, l := range listeners {
		srv := &http.Server{
			Handler: handler, ErrorLog: log.New(io.Discard, "", 0),
			ConnContext: func(ctx context.Context, c net.Conn) context.Context {
				return context.WithValue(ctx, fleetConnKey{}, c.(*tls.Conn).NetConn())
			},
		}
		// The ports stand for one host. They share one config, so a TLS session
		// from one port resumes on the others. ServeTLS would copy it.
		go func() { _ = srv.Serve(tls.NewListener(fleetListener{l, f}, config)) }()
	}
	out := json.NewEncoder(os.NewFile(3, "replies"))
	if err = out.Encode(ports); err != nil {
		t.Fatal(err)
	}
	in := json.NewDecoder(os.Stdin)
	for {
		var cmd fleetCommand
		if err = in.Decode(&cmd); err != nil {
			os.Exit(0)
		}
		var reply fleetReply
		switch cmd.Cmd {
		case "events":
			reply = f.events(cmd)
		case "drop":
			reply = f.drop(cmd)
		case "forget":
			forget()
		}
		reply.MinBeats = math.MaxInt64
		f.mu.Lock()
		for i := range f.seqs {
			if c := f.conns[i]; c != nil {
				c.beat.Lock()
				reply.MinBeats = min(reply.MinBeats, c.beats)
				reply.Missed += c.missed + c.overdue(time.Duration(f.layout.Interval)*time.Millisecond)
				c.beat.Unlock()
				c.mu.Lock()
				reply.Seqs = append(reply.Seqs, f.seqs[i])
				c.mu.Unlock()
			} else {
				reply.Seqs = append(reply.Seqs, 0)
			}
		}
		f.mu.Unlock()
		reply.Gateway, reply.Identify, reply.Resume = f.gateway.Load(), f.identify.Load(), f.resume.Load()
		reply.Peak, reply.Beats, reply.Conns = f.peak.Load(), f.beats.Load(), f.live.Load()
		if err = out.Encode(reply); err != nil {
			os.Exit(1)
		}
	}
}

// ---------------------------------------------------------------------------
// Client side
// ---------------------------------------------------------------------------

type fleetClient struct {
	t        *testing.T
	layout   fleetLayout
	in       *json.Encoder
	out      *json.Decoder
	sessions []*Session
	drops    atomic.Int64
	started  []int64 // handler start time per event
	received atomic.Int64
	gateway  string // EndpointGateway for this run
}

func fleetCertificates(t *testing.T, dir string) {
	t.Helper()
	write := func(name, kind string, blocks ...[]byte) {
		var b []byte
		for _, der := range blocks {
			b = append(b, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der})...)
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Root, intermediate and leaf, like a public endpoint.
	var parent *x509.Certificate
	var parentKey *ecdsa.PrivateKey
	var ders [][]byte
	for i, name := range []string{"Fleet Root", "Fleet Intermediate", "127.0.0.1"} {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		cert := &x509.Certificate{
			SerialNumber: big.NewInt(int64(i + 1)), Subject: pkix.Name{CommonName: name},
			NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
			BasicConstraintsValid: true, IsCA: i < 2, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		}
		if i == 2 {
			cert.KeyUsage, cert.ExtKeyUsage = x509.KeyUsageDigitalSignature, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
			cert.IPAddresses = []net.IP{net.IPv4(127, 0, 0, 1)}
			cert.DNSNames = []string{fleetAPIHost}
		}
		if parent == nil {
			parent, parentKey = cert, key
		}
		der, err := x509.CreateCertificate(rand.Reader, cert, parent, &key.PublicKey, parentKey)
		if err != nil {
			t.Fatal(err)
		}
		ders = append(ders, der)
		if parent, err = x509.ParseCertificate(der); err != nil {
			t.Fatal(err)
		}
		parentKey = key
	}
	key, err := x509.MarshalECPrivateKey(parentKey)
	if err != nil {
		t.Fatal(err)
	}
	write("ca.pem", "CERTIFICATE", ders[0])
	write("cert.pem", "CERTIFICATE", ders[2], ders[1])
	write("key.pem", "EC PRIVATE KEY", key)
}

func fleetLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	return err == nil && net.ParseIP(host).IsLoopback()
}

// The Linux runs have no network, so they keep EndpointGateway as it is and find
// this host on loopback. Elsewhere the harness changes EndpointGateway.
const fleetAPIHost = "discord.com"

var (
	fleetDir string
	fleetAPI string // address of the fake API, the REST client is shared by all fleets
)

// startFleet starts the fake gateway process and points the package at it.
func startFleet(t *testing.T, layout fleetLayout) *fleetClient {
	t.Helper()
	if os.Getenv("DISCORDGO_FLEET") != "1" {
		t.Skip("set DISCORDGO_FLEET=1 to run fleet measurements")
	}
	// The REST transport and the system roots are read once per process, so all
	// fleets of a process share one certificate authority.
	if fleetDir == "" {
		dir, err := os.MkdirTemp("", "fleet")
		if err != nil {
			t.Fatal(err)
		}
		fleetCertificates(t, dir)
		fleetDir = dir
	}
	dir := fleetDir

	transport := http.DefaultTransport.(*http.Transport)
	dial := (&net.Dialer{Timeout: 30 * time.Second}).DialContext
	guard := func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr == fleetAPIHost+":443" {
			addr = fleetAPI
		}
		if !fleetLoopback(addr) {
			t.Errorf("dial to non-loopback address %s", addr)
			return nil, fmt.Errorf("fleet: refusing to dial %s", addr)
		}
		return dial(ctx, network, addr)
	}
	transport.Proxy, transport.DialContext = nil, guard
	if runtime.GOOS == "linux" {
		// Go reads this once, at the first verification. The websocket dialer
		// stays the untouched default, so open checks its remote address.
		if err := os.Setenv("SSL_CERT_FILE", filepath.Join(dir, "ca.pem")); err != nil {
			t.Fatal(err)
		}
	} else {
		pem, err := os.ReadFile(filepath.Join(dir, "ca.pem"))
		if err != nil {
			t.Fatal(err)
		}
		roots := x509.NewCertPool()
		roots.AppendCertsFromPEM(pem)
		transport.TLSClientConfig = &tls.Config{RootCAs: roots}
		old := *websocket.DefaultDialer
		t.Cleanup(func() { *websocket.DefaultDialer = old })
		websocket.DefaultDialer.TLSClientConfig = &tls.Config{RootCAs: roots}
		websocket.DefaultDialer.NetDialContext = guard
	}

	encoded, err := json.Marshal(layout)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestFleetServer$", "-test.timeout=0")
	cmd.Env = append(os.Environ(), "DISCORDGO_FLEET_SERVER="+dir, "DISCORDGO_FLEET_LAYOUT="+string(encoded))
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	replies, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.ExtraFiles = []*os.File{w}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	c := &fleetClient{t: t, layout: layout, in: json.NewEncoder(stdin), out: json.NewDecoder(replies)}
	var ports []string
	if err = c.out.Decode(&ports); err != nil {
		t.Fatal(err)
	}
	fleetAPI = ports[0]
	oldGateway := EndpointGateway
	t.Cleanup(func() { EndpointGateway = oldGateway })
	if runtime.GOOS != "linux" {
		EndpointGateway = "https://" + fleetAPI + "/api/v" + APIVersion + "/gateway"
	}
	c.gateway = EndpointGateway
	return c
}

// forget makes the server resume no TLS session from before.
func (c *fleetClient) forget() {
	c.t.Helper()
	c.command(fleetCommand{Cmd: "forget"})
}

func (c *fleetClient) command(cmd fleetCommand) fleetReply {
	c.t.Helper()
	if err := c.in.Encode(cmd); err != nil {
		c.t.Fatal(err)
	}
	var r fleetReply
	if err := c.out.Decode(&r); err != nil {
		c.t.Fatal(err)
	}
	return r
}

func (c *fleetClient) observe(i any) {
	now := time.Now().UnixNano()
	if idx := fleetEventIndex(i); idx >= 0 && idx < len(c.started) {
		atomic.StoreInt64(&c.started[idx], now)
	}
	c.received.Add(1)
}

// add creates sessions with New for bots that do not have one yet.
func (c *fleetClient) add(n int, handlers bool) {
	c.t.Helper()
	for range n {
		bot := len(c.sessions)
		s, err := New("Bot " + strconv.Itoa(bot))
		if err != nil {
			c.t.Fatal(err)
		}
		s.LogLevel = -1
		s.gatewayStableAfter = time.Nanosecond // every drop counts as isolated
		if handlers {
			for _, typ := range c.layout.handled(bot) {
				switch typ {
				case interactionCreateEventType:
					s.AddHandler(func(_ *Session, i *InteractionCreate) { c.observe(i) })
				case messageCreateEventType:
					s.AddHandler(func(_ *Session, i *MessageCreate) { c.observe(i) })
				case messageReactionAddEventType:
					s.AddHandler(func(_ *Session, i *MessageReactionAdd) { c.observe(i) })
				case guildMemberUpdateEventType:
					s.AddHandler(func(_ *Session, i *GuildMemberUpdate) { c.observe(i) })
				}
			}
		}
		c.sessions = append(c.sessions, s)
	}
}

// open opens sessions[from:] and waits until every guild has arrived.
func (c *fleetClient) open(from int) {
	c.t.Helper()
	var wg sync.WaitGroup
	next := make(chan *Session)
	for range fleetConcurrentOpens {
		wg.Go(func() {
			for s := range next {
				if err := s.Open(); err != nil {
					c.t.Error(err)
					continue
				}
				s.RLock()
				addr := s.wsConn.RemoteAddr().String()
				s.RUnlock()
				if !fleetLoopback(addr) {
					c.t.Errorf("gateway connection to non-loopback address %s", addr)
				}
			}
		})
	}
	for _, s := range c.sessions[from:] {
		next <- s
	}
	close(next)
	wg.Wait()
	if c.t.Failed() {
		c.t.FailNow()
	}
	want := make([]int64, len(c.sessions))
	for i := from; i < len(c.sessions); i++ {
		want[i] = 1 + int64(len(c.layout.guilds(i)))
	}
	c.wait(want)
}

// wait blocks until every session has processed its sequence number. A session
// stores the number before it updates State, but holds its lock until then.
func (c *fleetClient) wait(seqs []int64) {
	c.t.Helper()
	deadline := time.Now().Add(3 * time.Minute)
	for i := 0; i < len(c.sessions) && i < len(seqs); {
		if atomic.LoadInt64(c.sessions[i].sequence) >= seqs[i] {
			c.sessions[i].RLock()
			c.sessions[i].RUnlock() //nolint:staticcheck // waits for the event being processed
			i++
			continue
		}
		if time.Now().After(deadline) {
			c.t.Fatalf("bot %d is at sequence %d, want %d", i, atomic.LoadInt64(c.sessions[i].sequence), seqs[i])
		}
		time.Sleep(2 * time.Millisecond)
	}
}

type fleetUsage struct {
	cpu           time.Duration
	wall          time.Time
	bytes, allocs uint64
}

func fleetNow() fleetUsage {
	var ru syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &ru)
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return fleetUsage{time.Duration(ru.Utime.Nano() + ru.Stime.Nano()), time.Now(), m.TotalAlloc, m.Mallocs}
}

type fleetMemory struct {
	heap, stack float64
	goroutines  int
	rss         float64
}

func fleetStatus(key string) float64 {
	if runtime.GOOS != "linux" {
		if key != "VmRSS" {
			return 0
		}
		out, err := exec.Command("ps", "-o", "rss=", "-p", strconv.Itoa(os.Getpid())).Output()
		if err != nil {
			return 0
		}
		kb, _ := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
		return kb * 1024
	}
	b, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0
	}
	for line := range strings.Lines(string(b)) {
		if rest, ok := strings.CutPrefix(line, key+":"); ok {
			kb, _ := strconv.ParseFloat(strings.Fields(rest)[0], 64)
			return kb * 1024
		}
	}
	return 0
}

// fleetSettle collects garbage, returns free pages to the system and reads
// what is left: the live set.
func fleetSettle() fleetMemory {
	for range 3 {
		runtime.GC() // also shrinks goroutine stacks and clears sync.Pools
	}
	debug.FreeOSMemory()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return fleetMemory{float64(m.HeapAlloc), float64(m.StackInuse), runtime.NumGoroutine(), fleetStatus("VmRSS")}
}

type fleetReport struct {
	t    *testing.T
	name string
	keys []string
	vals map[string]float64
}

func newFleetReport(t *testing.T, name string) *fleetReport {
	r := &fleetReport{t: t, name: name, vals: map[string]float64{}}
	t.Cleanup(func() {
		if t.Failed() || t.Skipped() {
			return
		}
		var b strings.Builder
		for i, k := range r.keys {
			if i > 0 {
				b.WriteString(", ")
			}
			fmt.Fprintf(&b, "%q: %s", k, strconv.FormatFloat(r.vals[k], 'f', -1, 64))
		}
		fmt.Printf("FLEET {\"suite\": %q, \"os\": %q, \"go\": %q, %s}\n", name, runtime.GOOS, runtime.Version(), b.String())
	})
	return r
}

func (r *fleetReport) add(key string, v float64) {
	if _, ok := r.vals[key]; !ok {
		r.keys = append(r.keys, key)
	}
	r.vals[key] = float64(int64(v*1000+0.5)) / 1000
}

func (r *fleetReport) cost(prefix string, from, to fleetUsage, n int) {
	r.add(prefix+"_cpu_us", float64((to.cpu-from.cpu).Nanoseconds())/1e3/float64(n))
	r.add(prefix+"_bytes", float64(to.bytes-from.bytes)/float64(n))
	r.add(prefix+"_allocs", float64(to.allocs-from.allocs)/float64(n))
}

// fleetProfile writes a profile when DISCORDGO_FLEET_PROFILE names a folder.
func fleetProfile(name string) (stop func()) {
	dir := os.Getenv("DISCORDGO_FLEET_PROFILE")
	if dir == "" {
		return func() {}
	}
	file, err := os.Create(filepath.Join(dir, name+".cpu"))
	if err != nil {
		return func() {}
	}
	_ = pprof.StartCPUProfile(file)
	return func() {
		pprof.StopCPUProfile()
		_ = file.Close()
		if heap, err := os.Create(filepath.Join(dir, name+".mem")); err == nil {
			_ = pprof.Lookup("allocs").WriteTo(heap, 0)
			_ = heap.Close()
		}
	}
}

// events runs one batch and reports its cost and its send to handler latency.
func (c *fleetClient) events(r *fleetReport, prefix string, cmd fleetCommand) {
	c.t.Helper()
	cmd.Cmd = "events"
	c.started = make([]int64, cmd.Count)
	c.received.Store(0)
	runtime.GC()
	stop := fleetProfile(r.name + "-" + prefix)
	from := fleetNow()
	reply := c.command(cmd)
	c.wait(reply.Seqs)
	handled := 0
	if len(c.sessions) > 0 && len(c.sessions[0].handlers) > 0 {
		handled = reply.Handled
	}
	for deadline := time.Now().Add(time.Minute); c.received.Load() < int64(handled) && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}
	to := fleetNow()
	stop()
	if got := c.received.Load(); got != int64(handled) {
		c.t.Fatalf("%s: handlers got %d events, want %d", prefix, got, handled)
	}
	r.cost(prefix, from, to, cmd.Count)

	raw, err := os.ReadFile(reply.TimesTo)
	if err != nil {
		c.t.Fatal(err)
	}
	var lat []int64
	for i, start := range c.started {
		if start != 0 {
			lat = append(lat, start-int64(binary.LittleEndian.Uint64(raw[i*8:])))
		}
	}
	if len(lat) != handled {
		c.t.Fatalf("%s: %d events have a handler time, want %d", prefix, len(lat), handled)
	}
	if len(lat) > 0 && cmd.Rate > 0 {
		slices.Sort(lat)
		r.add(prefix+"_p50_us", float64(lat[len(lat)/2])/1e3)
		r.add(prefix+"_p99_us", float64(lat[len(lat)*99/100])/1e3)
	}
}

// storm drops the first n connections and waits until every bot is back.
func (c *fleetClient) storm(r *fleetReport, prefix string, n int, cmd fleetCommand) {
	c.t.Helper()
	cmd.Cmd, cmd.Bots = "drop", n
	before := c.command(fleetCommand{Cmd: "stats"})
	settled := fleetSettle()
	_ = os.WriteFile("/proc/self/clear_refs", []byte("5"), 0) // resets VmHWM
	stop := fleetProfile(r.name + "-" + prefix)
	from := fleetNow()
	reply := c.command(cmd)
	c.wait(reply.Seqs)
	for _, s := range c.sessions[:n] {
		for !fleetConnected(s) {
			time.Sleep(time.Millisecond)
		}
	}
	back := time.Since(from.wall)
	to := fleetNow()
	stop()
	r.cost(prefix, from, to, n)
	r.add(prefix+"_back_ms", float64(back.Microseconds())/1e3)
	r.add(prefix+"_gateway_calls", float64(reply.Gateway-before.Gateway))
	r.add(prefix+"_identifies", float64(reply.Identify-before.Identify))
	r.add(prefix+"_resumes", float64(reply.Resume-before.Resume))
	if n > 1 {
		r.add(prefix+"_peak_handshakes", float64(reply.Peak))
	}
	if peak := fleetStatus("VmHWM"); peak > 0 && n > 1 {
		r.add(prefix+"_peak_rss_mb", peak/1e6)
		r.add(prefix+"_peak_ratio", peak/settled.rss)
	}
}

func fleetConnected(s *Session) bool {
	s.RLock()
	defer s.RUnlock()
	return s.wsConn != nil && s.gatewayOpen == nil && s.listening != nil
}

func (r *fleetReport) memory(prefix string, from, to fleetMemory, n int) {
	r.add(prefix+"_heap", (to.heap-from.heap)/float64(n))
	r.add(prefix+"_stack", (to.stack-from.stack)/float64(n))
	r.add(prefix+"_total", (to.heap+to.stack-from.heap-from.stack)/float64(n))
	r.add(prefix+"_goroutines", float64(to.goroutines-from.goroutines)/float64(n))
	r.add(prefix+"_rss", (to.rss-from.rss)/float64(n))
}

// warm opens and keeps one extra process-wide set of pools, the REST
// connection and the root store, so they are not charged to the fleet.
func (c *fleetClient) warm() {
	c.t.Helper()
	c.add(1, true)
	c.open(0)
	if err := c.sessions[0].Close(); err != nil {
		c.t.Fatal(err)
	}
	c.sessions = nil
	for time.Sleep(20 * time.Millisecond); c.command(fleetCommand{Cmd: "stats"}).Conns > 0; {
		time.Sleep(time.Millisecond)
	}
	c.forget()
}

func testFleetSmall(t *testing.T, name string, layout fleetLayout) {
	c := startFleet(t, layout)
	r := newFleetReport(t, name)
	c.warm()
	empty := fleetSettle()
	from := fleetNow()
	c.add(layout.Bots, true)
	to := fleetNow()
	r.add("new_bytes", float64(to.bytes-from.bytes)/float64(layout.Bots))
	r.add("new_heap", (fleetSettle().heap-empty.heap)/float64(layout.Bots))

	stop := fleetProfile(name + "-open")
	from = fleetNow()
	c.open(0)
	to = fleetNow()
	stop()
	r.cost("open", from, to, layout.Bots)
	idle := fleetSettle()
	r.memory("idle", empty, idle, layout.Bots)
	if dir := os.Getenv("DISCORDGO_FLEET_PROFILE"); dir != "" {
		if file, err := os.Create(filepath.Join(dir, name+"-idle.heap")); err == nil {
			_ = pprof.Lookup("heap").WriteTo(file, 0)
			_ = file.Close()
		}
	}
	c.storm(r, "reconnect", layout.Bots, fleetCommand{Reject: true})
	r.memory("after", empty, fleetSettle(), layout.Bots)
}

func TestFleetSmall12(t *testing.T) {
	testFleetSmall(t, "small12", fleetLayout{Fixture: "small", Bots: 1000, Channels: 12, Interval: 41250})
}

func TestFleetSmall50(t *testing.T) {
	testFleetSmall(t, "small50", fleetLayout{Fixture: "small", Bots: 1000, Channels: 50, Interval: 41250})
}

// TestFleetRecords repeats the 12-channel fixture against a server that always
// writes full size TLS records.
func TestFleetRecords(t *testing.T) {
	testFleetSmall(t, "records", fleetLayout{Fixture: "small", Bots: 1000, Channels: 12, Interval: 41250, BigRecord: true})
}

// testFleetEvents measures one event type at a time, half zlib and half text,
// as fast as 100 bots can take them.
func testFleetEvents(t *testing.T, mode string) {
	const count = 60000
	layout := fleetLayout{Fixture: "small", Bots: 100, Channels: 12, Interval: 41250}
	c := startFleet(t, layout)
	r := newFleetReport(t, "events_"+mode)
	c.add(layout.Bots, false)
	var received atomic.Int64
	if mode == "handled" {
		for _, s := range c.sessions {
			s.AddHandler(func(*Session, *MessageCreate) { received.Add(1) })
			s.AddHandler(func(*Session, *PresenceUpdate) { received.Add(1) })
		}
	}
	c.open(0)
	for _, typ := range []string{messageCreateEventType, presenceUpdateEventType, typingStartEventType, voiceStateUpdateEventType, messageReactionAddEventType, messageUpdateEventType, guildMemberUpdateEventType, interactionCreateEventType} {
		handled := typ == messageCreateEventType || typ == presenceUpdateEventType
		if mode == "handled" && !handled {
			continue
		}
		// The first batch fills caches and is not reported.
		for _, n := range []int{count / 10, count} {
			received.Store(0)
			runtime.GC()
			stop := func() {}
			if n == count {
				stop = fleetProfile("events_" + mode + "-" + typ)
			}
			from := fleetNow()
			c.wait(c.command(fleetCommand{Cmd: "events", Type: typ, Count: n}).Seqs)
			for mode == "handled" && received.Load() < int64(n) {
				time.Sleep(time.Millisecond)
			}
			to := fleetNow()
			stop()
			if n == count {
				r.cost(strings.ToLower(typ), from, to, n)
			}
		}
	}
}

func TestFleetEventsPlain(t *testing.T)   { testFleetEvents(t, "plain") }
func TestFleetEventsHandled(t *testing.T) { testFleetEvents(t, "handled") }

// TestFleetGuild measures one cached guild per State without a connection.
func TestFleetGuild(t *testing.T) {
	if os.Getenv("DISCORDGO_FLEET") != "1" {
		t.Skip("set DISCORDGO_FLEET=1 to run fleet measurements")
	}
	r := newFleetReport(t, "guild")
	const n = 500
	// The first round only warms the process and is overwritten by the second.
	for _, channels := range []int{12, 12, 50, 150} {
		sessions := make([]*Session, n)
		for i := range sessions {
			var err error
			if sessions[i], err = New("Bot " + strconv.Itoa(i)); err != nil {
				t.Fatal(err)
			}
			sessions[i].LogLevel = -1
			sessions[i].SyncEvents = true
		}
		prefix := "ch" + strconv.Itoa(channels)
		empty := fleetSettle()
		size := 0
		for i, s := range sessions {
			body := fleetGuildJSON(i, channels)
			size += len(body)
			if _, err := s.onEvent(websocket.TextMessage, fleetFrame(0, 1, guildCreateEventType, body)); err != nil {
				t.Fatal(err)
			}
		}
		cached := fleetSettle()
		r.add(prefix+"_json", float64(size)/n)
		r.add(prefix+"_cached", (cached.heap-empty.heap)/n)
		for i, s := range sessions {
			if _, err := s.State.Guild(fleetID("guild", i)); err != nil {
				t.Fatal(err)
			}
			for ch := range channels {
				id := fleetID("chan", i, ch)
				if _, err := s.State.Channel(id); err != nil {
					t.Fatal(err)
				}
				if _, err := s.State.UserChannelPermissions(fleetID("user", i, 1), id); err != nil {
					t.Fatal(err)
				}
			}
		}
		r.add(prefix+"_read", (fleetSettle().heap-empty.heap)/n)
		runtime.KeepAlive(sessions)
	}
}

func TestFleetMixed(t *testing.T) {
	c := startFleet(t, fleetLayout{Fixture: "mixed", Bots: 10000, Interval: 41250})
	r := newFleetReport(t, "mixed")
	empty := fleetSettle()
	c.add(c.layout.Bots, true)
	from := fleetNow()
	c.open(0)
	to := fleetNow()
	r.cost("open", from, to, len(c.sessions))
	r.add("open_wall_ms", float64(to.wall.Sub(from.wall).Milliseconds()))
	r.add("open_gateway_calls", float64(c.command(fleetCommand{Cmd: "stats"}).Gateway))
	r.add("open_rss_mb", fleetStatus("VmRSS")/1e6) // before any forced GC
	r.add("open_peak_rss_mb", fleetStatus("VmHWM")/1e6)
	idle := fleetSettle()
	r.add("settled_rss_mb", idle.rss/1e6)
	r.memory("idle", empty, idle, len(c.sessions))

	c.events(r, "replay", fleetCommand{Type: "replay", Count: 500000, Rate: 25000})
	r.add("replay_rss_mb", fleetStatus("VmRSS")/1e6) // before any forced GC
	r.add("replay_settled_rss_mb", fleetSettle().rss/1e6)
	c.storm(r, "storm", len(c.sessions), fleetCommand{Reject: true})
	r.add("storm_settled_rss_mb", fleetSettle().rss/1e6)
}

func TestFleetWide(t *testing.T) {
	c := startFleet(t, fleetLayout{Fixture: "wide", Bots: 25000, Channels: 12, Interval: 5000})
	r := newFleetReport(t, "wide")
	c.warm()
	empty := fleetSettle()
	c.add(c.layout.Bots, true)
	for _, s := range c.sessions {
		s.AddHandler(func(*Session, *Disconnect) { c.drops.Add(1) })
	}
	from := fleetNow()
	c.open(0)
	r.cost("open", from, fleetNow(), len(c.sessions))
	idle := fleetSettle()
	r.add("settled_rss_mb", idle.rss/1e6)
	r.memory("idle", empty, idle, len(c.sessions))

	start := c.command(fleetCommand{Cmd: "stats"})
	from = fleetNow()
	reply := start
	for reply.Beats-start.Beats < int64(6*len(c.sessions)) {
		time.Sleep(250 * time.Millisecond)
		reply = c.command(fleetCommand{Cmd: "stats"})
	}
	r.add("beat_cpu_us", float64((fleetNow().cpu-from.cpu).Microseconds())/float64(reply.Beats-start.Beats))
	r.add("beats_missed", float64(reply.Missed))
	r.add("beats_min", float64(reply.MinBeats))
	r.add("reconnects", float64(c.drops.Load()))
	r.add("connected", float64(reply.Conns))
	if reply.Conns != int64(len(c.sessions)) || c.drops.Load() != 0 || reply.Identify != int64(len(c.sessions))+1 {
		t.Fatalf("connected %d, disconnects %d, identifies %d", reply.Conns, c.drops.Load(), reply.Identify)
	}
}

// TestFleetSolo guards the single bot: open time, event latency and how fast
// one isolated drop comes back.
func TestFleetSolo(t *testing.T) {
	c := startFleet(t, fleetLayout{Fixture: "solo", Bots: 1, Channels: 50, Interval: 41250})
	r := newFleetReport(t, "solo")
	var opens []float64
	for i := range 100 {
		c.sessions = nil
		c.add(1, true)
		// Every open is a cold one, with a gateway lookup of its own.
		c.forget()
		EndpointGateway = c.gateway + "?" + strconv.Itoa(i)
		start := time.Now()
		c.open(0)
		opens = append(opens, float64(time.Since(start).Microseconds()))
		if len(opens) < 100 {
			if err := c.sessions[0].Close(); err != nil {
				t.Fatal(err)
			}
			for c.command(fleetCommand{Cmd: "stats"}).Conns > 0 {
				time.Sleep(time.Millisecond)
			}
		}
	}
	EndpointGateway = c.gateway
	slices.Sort(opens)
	r.add("open_p50_us", opens[50])
	r.add("open_p90_us", opens[90])
	c.events(r, "paced", fleetCommand{Type: messageCreateEventType, Count: 10000, Rate: 1000})
	var backs []float64
	back := make(chan time.Time, 1)
	c.sessions[0].AddHandler(func(*Session, *Connect) { back <- time.Now() })
	for range 50 {
		reply := c.command(fleetCommand{Cmd: "stats"})
		start := time.Now()
		dropped := c.command(fleetCommand{Cmd: "drop"})
		backs = append(backs, float64((<-back).Sub(start).Microseconds()))
		if dropped.Resume != reply.Resume+1 {
			t.Fatalf("resumes went from %d to %d", reply.Resume, dropped.Resume)
		}
		c.wait(dropped.Seqs)
		for !fleetConnected(c.sessions[0]) {
			time.Sleep(time.Millisecond)
		}
	}
	slices.Sort(backs)
	r.add("drop_p50_us", backs[25])
	r.add("drop_p90_us", backs[45])
}

// ---------------------------------------------------------------------------
// Behavior digest
// ---------------------------------------------------------------------------

// fleetCanon writes v as canonical JSON. It ignores json tags, so fields that
// encoding/json hides, such as Channel.Messages and BeforeUpdate, count too.
// Nil and empty slices differ.
func fleetCanon(w io.Writer, v reflect.Value) {
	if !v.IsValid() {
		_, _ = io.WriteString(w, "null")
		return
	}
	switch x := v.Interface().(type) {
	case time.Time:
		_, _ = fmt.Fprintf(w, "%q", x.UTC().Format(time.RFC3339Nano)+" "+x.Location().String())
		return
	case json.RawMessage:
		_, _ = fmt.Fprintf(w, "%q", x)
		return
	}
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if v.IsNil() {
			_, _ = io.WriteString(w, "null")
			return
		}
		if v.Kind() == reflect.Interface {
			_, _ = fmt.Fprintf(w, "%q:", v.Elem().Type())
		}
		fleetCanon(w, v.Elem())
	case reflect.Struct:
		_, _ = io.WriteString(w, "{")
		for i := range v.NumField() {
			if f := v.Type().Field(i); f.IsExported() {
				_, _ = fmt.Fprintf(w, "%q:", f.Name)
				fleetCanon(w, v.Field(i))
				_, _ = io.WriteString(w, ",")
			}
		}
		_, _ = io.WriteString(w, "}")
	case reflect.Slice, reflect.Array:
		if v.Kind() == reflect.Slice && v.IsNil() {
			_, _ = io.WriteString(w, "null")
			return
		}
		_, _ = io.WriteString(w, "[")
		for i := range v.Len() {
			fleetCanon(w, v.Index(i))
			_, _ = io.WriteString(w, ",")
		}
		_, _ = io.WriteString(w, "]")
	case reflect.Map:
		if v.IsNil() {
			_, _ = io.WriteString(w, "null")
			return
		}
		keys := v.MapKeys()
		slices.SortFunc(keys, func(a, b reflect.Value) int { return strings.Compare(fmt.Sprint(a), fmt.Sprint(b)) })
		_, _ = io.WriteString(w, "{")
		for _, k := range keys {
			_, _ = fmt.Fprintf(w, "%q:", fmt.Sprint(k))
			fleetCanon(w, v.MapIndex(k))
			_, _ = io.WriteString(w, ",")
		}
		_, _ = io.WriteString(w, "}")
	case reflect.String:
		_, _ = fmt.Fprintf(w, "%q", v.String())
	default:
		_, _ = fmt.Fprintf(w, "%v", v)
	}
}

func fleetCanonString(v any) string {
	var b strings.Builder
	fleetCanon(&b, reflect.ValueOf(v))
	return b.String()
}

func fleetSum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:12])
}

// fleetStateDump covers the exported cache and every lookup into it.
func fleetStateDump(s *State) string {
	var b strings.Builder
	s.RLock()
	b.WriteString(fleetCanonString(s.Ready))
	var guilds, channels, users, roles, emojis []string
	for _, g := range s.Guilds {
		guilds = append(guilds, g.ID)
		for _, c := range append(slices.Clone(g.Channels), g.Threads...) {
			channels = append(channels, c.ID)
		}
		for _, m := range g.Members {
			users = append(users, m.User.ID)
		}
		for _, r := range g.Roles {
			roles = append(roles, r.ID)
		}
		for _, e := range g.Emojis {
			emojis = append(emojis, e.ID)
		}
	}
	for _, c := range s.PrivateChannels {
		channels = append(channels, c.ID)
	}
	s.RUnlock()
	for u := range 6 {
		users = append(users, fleetID("user", 0, u))
	}
	guilds = append(guilds, "404", fleetID("guild", 0), fleetID("guild", 1), fleetID("guild", 2), fleetID("guild", 3))
	channels = append(channels, "404", "", fleetID("chan", 0, 3), fleetID("chan", 0, 99), fleetID("thread", 0, 1), fleetID("thread", 0, 2), fleetID("dm", 1))
	look := func(v any, err error) { fmt.Fprintf(&b, "\n%s %v", fleetCanonString(v), err) }
	for _, id := range guilds {
		g, err := s.Guild(id)
		look(g, err)
		for _, u := range users {
			m, err := s.Member(id, u)
			look(m, err)
			p, err := s.Presence(id, u)
			look(p, err)
			v, err := s.VoiceState(id, u)
			look(v, err)
		}
		for _, r := range roles {
			v, err := s.Role(id, r)
			look(v, err)
		}
		for _, e := range emojis {
			v, err := s.Emoji(id, e)
			look(v, err)
		}
	}
	for _, id := range channels {
		c, err := s.Channel(id)
		look(c, err)
		for _, u := range users {
			p, err := s.UserChannelPermissions(u, id)
			look(p, err)
			look(s.UserColor(u, id), nil)
		}
		for i := range 40 {
			m, err := s.Message(id, strconv.FormatInt(fleetEventIDBase+int64(i), 10))
			look(m, err)
		}
	}
	return b.String()
}

// fleetDigestFrames is the fixed stream: every state event with ordinary,
// partial, unknown-target and malformed bodies.
func fleetDigestFrames() [][2]string {
	const g0Channels, g1Channels = 12, 50
	g0, g1 := fleetID("guild", 0), fleetID("guild", 1)
	ch := func(c int) string { return fleetID("chan", 0, c) }
	user := func(u int) string { return fleetID("user", 0, u) }
	msg := func(n int) string { return strconv.FormatInt(fleetEventIDBase+int64(n), 10) }
	thread := func(n int, name, extra string) string {
		return fmt.Sprintf(`{"id":%q,"guild_id":%q,"parent_id":%q,"owner_id":%q,"type":11,"name":%q,"last_message_id":null,"message_count":1,"member_count":2,"rate_limit_per_user":0,"thread_metadata":{"archived":false,"archive_timestamp":"2026-01-01T00:00:00+00:00","auto_archive_duration":1440,"locked":false}%s}`,
			fleetID("thread", 0, n), g0, ch(1), user(1), name, extra)
	}
	forum := strings.Replace(fleetChannelJSON(0, 13), `"type":0`, `"type":15`, 1)
	inGuild := func(body string) string { return `{"guild_id":"` + g0 + `",` + body[1:] }
	event := func(typ string, u, n int) string { return fleetEventJSON(typ, 0, g0Channels, u, n) }

	frames := [][2]string{
		{guildCreateEventType, string(fleetGuildJSON(0, g0Channels))},
		{guildCreateEventType, string(fleetGuildJSON(1, g1Channels))},
		{guildCreateEventType, string(fleetGuildJSON(2, g0Channels))},
		{channelCreateEventType, inGuild(forum)},
		{channelCreateEventType, fmt.Sprintf(`{"id":%q,"type":1,"last_message_id":null,"recipients":[%s]}`, fleetID("dm", 1), fleetUser(0, 3))},
		{messageCreateEventType, fmt.Sprintf(`{"id":%q,"channel_id":%q,"author":%s,"content":"dm","timestamp":"2026-12-23T10:00:00+00:00","type":0}`, msg(900), fleetID("dm", 1), fleetUser(0, 3))},
	}
	for i := range 8 {
		frames = append(frames, [2]string{messageCreateEventType, event(messageCreateEventType, i%4, i)})
	}
	bare := func(channel, id, extra string) string {
		return fmt.Sprintf(`{"id":%q,"channel_id":%q,"content":"x"%s}`, id, channel, extra)
	}
	frames = append(frames, [][2]string{
		// Bodies that a partial decoder could read differently.
		{messageCreateEventType, bare(ch(2), msg(20), "")},                                                                      // no guild_id
		{messageCreateEventType, bare("404", msg(21), "")},                                                                      // unknown channel
		{messageCreateEventType, fmt.Sprintf(`{"ID":%q,"Channel_ID":%q,"content":"case"}`, msg(22), ch(2))},                     // folded keys
		{messageCreateEventType, fmt.Sprintf(`{"\u0069d":%q,"channel\u005fid":%q,"content":"\ud83d\ude00\""}`, msg(23), ch(2))}, // escaped keys
		{messageCreateEventType, fmt.Sprintf(`{"id":"1","id":%q,"channel_id":"404","channel_id":%q}`, msg(24), ch(4))},          // repeated keys
		{messageCreateEventType, fmt.Sprintf(`{"id":null,"channel_id":%q}`, ch(5))},
		{messageCreateEventType, fmt.Sprintf(`{"id":%q,"id":null,"channel_id":%q}`, msg(25), ch(5))},
		{messageCreateEventType, fmt.Sprintf(`{"author":{"id":"1"},"embeds":[{"fields":[{"name":"id","value":"channel_id"}]}],"id":%q,"referenced_message":%s,"channel_id":%q}`,
			msg(26), event(messageCreateEventType, 2, 3), ch(6))},
		{messageCreateEventType, fmt.Sprintf(`{"id":5,"channel_id":%q}`, ch(7))}, // wrong type
		{messageCreateEventType, `null`},
		{messageCreateEventType, `[]`},
		{messageCreateEventType, `{}`},
		{messageCreateEventType, bare(ch(1), msg(27), `,"components":[{"type":1,"components":[{"type":2,"style":1,"label":"b","custom_id":"c"}]}],"nonce":12345,"poll":{"question":{"text":"q"},"answers":[{"answer_id":1,"poll_media":{"text":"a"}}],"expiry":null,"allow_multiselect":false,"layout_type":1,"results":{"is_finalized":false,"answer_counts":[]}},"interaction":{"id":"1","type":2,"name":"n","user":{"id":"9"},"member":{"nick":"i"}},"member":{"nick":"m","unusual_dm_activity_until":"bad"},"author":{"id":"7"}`)},
		{messageUpdateEventType, event(messageUpdateEventType, 1, 1)},
		{messageUpdateEventType, bare(ch(2), msg(20), `,"embeds":[{"title":"t","type":"rich"}]`)},
		{messageUpdateEventType, bare(ch(2), msg(28), "")}, // not cached
		{messageUpdateEventType, bare("404", msg(29), "")},
		{messageUpdateEventType, `null`},
		{messageReactionAddEventType, fmt.Sprintf(`{"user_id":%q,"message_id":%q,"channel_id":%q,"guild_id":%q,"type":0,"burst":false,"emoji":{"id":null,"name":"🔥"},"member":{"user":%s,"nick":"r"}}`, user(2), msg(20), ch(2), g0, fleetUser(0, 2))},
		{messageReactionAddEventType, fmt.Sprintf(`{"user_id":%q,"message_id":%q,"channel_id":%q,"type":0,"emoji":{"id":null,"name":"🔥"}}`, user(3), msg(20), ch(2))},
		{messageReactionAddEventType, event(messageReactionAddEventType, 1, 2)},
		{messageReactionRemoveEventType, fmt.Sprintf(`{"user_id":%q,"message_id":%q,"channel_id":%q,"guild_id":%q,"type":0,"emoji":{"id":null,"name":"🔥"}}`, user(3), msg(20), ch(2), g0)},
		{messageReactionRemoveEmojiEventType, fmt.Sprintf(`{"message_id":%q,"channel_id":%q,"guild_id":%q,"emoji":{"id":null,"name":"🔥"}}`, msg(23), ch(2), g0)},
		{messageReactionRemoveAllEventType, fmt.Sprintf(`{"message_id":%q,"channel_id":%q,"guild_id":%q}`, msg(22), ch(2), g0)},
		{messagePollVoteAddEventType, fmt.Sprintf(`{"user_id":%q,"message_id":%q,"channel_id":%q,"guild_id":%q,"answer_id":1}`, user(1), msg(27), ch(1), g0)},
		{messagePollVoteRemoveEventType, fmt.Sprintf(`{"user_id":%q,"message_id":%q,"channel_id":%q,"guild_id":%q,"answer_id":1}`, user(1), msg(27), ch(1), g0)},
		{messageDeleteEventType, fmt.Sprintf(`{"id":%q,"channel_id":%q,"guild_id":%q}`, msg(22), ch(2), g0)},
		{messageDeleteEventType, fmt.Sprintf(`{"id":%q,"channel_id":%q}`, msg(30), ch(2))},
		{messageDeleteBulkEventType, fmt.Sprintf(`{"ids":[%q,%q],"channel_id":%q,"guild_id":%q}`, msg(23), msg(1), ch(2), g0)},
		{typingStartEventType, event(typingStartEventType, 1, 3)},
		{guildMemberAddEventType, fmt.Sprintf(`{"user":%s,%s,"guild_id":%q}`, fleetUser(0, 4), fleetMemberFields(0, 4, "null"), g0)},
		{guildMemberAddEventType, fmt.Sprintf(`{"user":%s,%s,"guild_id":%q}`, fleetUser(0, 4), fleetMemberFields(0, 4, `"again"`), g0)},
		{guildMemberAddEventType, fmt.Sprintf(`{"user":%s,"guild_id":"404"}`, fleetUser(0, 5))},
		{guildMemberUpdateEventType, event(guildMemberUpdateEventType, 1, 4)},
		{guildMemberUpdateEventType, fmt.Sprintf(`{"user":{"id":%q},"roles":[%q],"guild_id":%q,"communication_disabled_until":"2027-01-01T00:00:00+00:00"}`, user(4), fleetID("role", 0, 3), g0)},
		{presenceUpdateEventType, event(presenceUpdateEventType, 1, 5)},
		{presenceUpdateEventType, event(presenceUpdateEventType, 5, 6)}, // comes online, not a member yet
		{presenceUpdateEventType, fmt.Sprintf(`{"user":{"id":%q,"username":"renamed","avatar":null,"global_name":"New"},"status":"online","guild_id":%q,"activities":[],"client_status":{"mobile":"idle"}}`, user(1), g0)},
		{presenceUpdateEventType, fmt.Sprintf(`{"user":{"id":%q},"status":"offline","guild_id":%q,"activities":[],"client_status":{}}`, user(1), g0)},
		{presenceUpdateEventType, fmt.Sprintf(`{"user":{"id":%q},"status":"online","guild_id":"404","activities":[]}`, user(1))},
		{presenceUpdateEventType, fmt.Sprintf(`{"user":{"id":%q},"status":7,"guild_id":%q}`, user(1), g0)},
		{guildMembersChunkEventType, fmt.Sprintf(`{"guild_id":%q,"chunk_index":0,"chunk_count":1,"nonce":"n","members":[{"user":%s,%s},{"user":%s,"nick":"c"}],"presences":[{"user":{"id":%q},"status":"dnd","activities":[]}]}`,
			g1, fleetUser(1, 1), fleetMemberFields(1, 1, "null"), fleetUser(0, 2), user(2))},
		{guildMemberRemoveEventType, fmt.Sprintf(`{"user":%s,"guild_id":%q}`, fleetUser(0, 4), g0)},
		{guildMemberRemoveEventType, fmt.Sprintf(`{"user":{"id":"404"},"guild_id":%q}`, g0)},
		{voiceStateUpdateEventType, event(voiceStateUpdateEventType, 1, 1)},
		{voiceStateUpdateEventType, event(voiceStateUpdateEventType, 2, 2)},
		{voiceStateUpdateEventType, event(voiceStateUpdateEventType, 1, 4)},
		{voiceStateUpdateEventType, event(voiceStateUpdateEventType, 2, 3)}, // leaves
		{voiceServerUpdateEventType, fmt.Sprintf(`{"token":"t","guild_id":%q,"endpoint":"e"}`, g0)},
		{guildRoleCreateEventType, fmt.Sprintf(`{"guild_id":%q,"role":{"id":%q,"name":"new","permissions":"8","position":31,"color":5}}`, g0, fleetID("role", 0, 40))},
		{guildRoleUpdateEventType, fmt.Sprintf(`{"guild_id":%q,"role":{"id":%q,"name":"all","permissions":"1024","position":0}}`, g0, g0)},
		{guildRoleDeleteEventType, fmt.Sprintf(`{"guild_id":%q,"role_id":%q}`, g0, fleetID("role", 0, 2))},
		{guildRoleDeleteEventType, fmt.Sprintf(`{"guild_id":%q,"role_id":"404"}`, g0)},
		{guildEmojisUpdateEventType, fmt.Sprintf(`{"guild_id":%q,"emojis":[{"id":%q,"name":"only","roles":[]}]}`, g0, fleetID("emoji", 0, 1))},
		{guildStickersUpdateEventType, fmt.Sprintf(`{"guild_id":%q,"stickers":[{"id":"1","name":"s"}]}`, g0)},
		{guildSoundboardSoundCreateEventType, fmt.Sprintf(`{"guild_id":%q,"sound_id":"5","name":"horn","volume":1.0}`, g0)},
		{guildSoundboardSoundUpdateEventType, fmt.Sprintf(`{"guild_id":%q,"sound_id":"5","name":"horn2","volume":0.5}`, g0)},
		{guildSoundboardSoundsUpdateEventType, fmt.Sprintf(`{"guild_id":%q,"soundboard_sounds":[{"sound_id":"6","name":"a","guild_id":%q}]}`, g1, g1)},
		{guildSoundboardSoundDeleteEventType, fmt.Sprintf(`{"guild_id":%q,"sound_id":"5"}`, g0)},
		{stageInstanceEventCreateEventType, fmt.Sprintf(`{"id":"70","guild_id":%q,"channel_id":%q,"topic":"t"}`, g0, ch(9))},
		{stageInstanceEventUpdateEventType, fmt.Sprintf(`{"id":"70","guild_id":%q,"channel_id":%q,"topic":"t2"}`, g0, ch(9))},
		{stageInstanceEventDeleteEventType, fmt.Sprintf(`{"id":"70","guild_id":%q,"channel_id":%q,"topic":"t2"}`, g0, ch(9))},
		{guildScheduledEventCreateEventType, fmt.Sprintf(`{"id":"80","guild_id":%q,"name":"party","user_count":1}`, g0)},
		{guildScheduledEventUserAddEventType, fmt.Sprintf(`{"guild_scheduled_event_id":"80","guild_id":%q,"user_id":"9"}`, g0)},
		{guildScheduledEventUpdateEventType, fmt.Sprintf(`{"id":"80","guild_id":%q,"name":"party2"}`, g0)},
		{guildScheduledEventUserRemoveEventType, fmt.Sprintf(`{"guild_scheduled_event_id":"80","guild_id":%q,"user_id":"9"}`, g0)},
		{channelUpdateEventType, inGuild(strings.Replace(fleetChannelJSON(0, 2), `"name":"`, `"name":"renamed-`, 1))},
		{channelUpdateEventType, fmt.Sprintf(`{"id":%q,"guild_id":%q,"type":0,"name":"private","flags":131072,"permission_overwrites":[{"id":%q,"type":0,"allow":"0","deny":"1024"}]}`, ch(5), g0, g0)},
		{channelDeleteEventType, inGuild(fleetChannelJSON(0, 3))},
		{channelPinsUpdateEventType, fmt.Sprintf(`{"guild_id":%q,"channel_id":%q,"last_pin_timestamp":"2026-02-02T00:00:00+00:00"}`, g0, ch(4))},
		{threadCreateEventType, thread(1, "one", `,"newly_created":true`)},
		{threadCreateEventType, thread(2, "two", `,"member":{"id":"1","user_id":"2","join_timestamp":"2026-01-01T00:00:00+00:00","flags":0}`)},
		{threadCreateEventType, strings.ReplaceAll(thread(3, "post", `,"newly_created":true`), ch(1), ch(13))},
		{messageCreateEventType, bare(fleetID("thread", 0, 1), msg(31), `,"guild_id":"`+g0+`"`)},
		{messageCreateEventType, bare(fleetID("thread", 0, 1), msg(32), "")},
		{threadMemberUpdateEventType, fmt.Sprintf(`{"id":%q,"user_id":"2","guild_id":%q,"join_timestamp":"2026-01-01T00:00:00+00:00","flags":1}`, fleetID("thread", 0, 1), g0)},
		{threadMembersUpdateEventType, fmt.Sprintf(`{"id":%q,"guild_id":%q,"member_count":3,"added_members":[{"id":%q,"user_id":"3","join_timestamp":"2026-01-01T00:00:00+00:00","flags":0,"member":{"user":{"id":"3"}},"presence":null}],"removed_member_ids":["2"]}`,
			fleetID("thread", 0, 2), g0, fleetID("thread", 0, 2))},
		{threadUpdateEventType, thread(2, "two-renamed", "")},
		{threadListSyncEventType, fmt.Sprintf(`{"guild_id":%q,"channel_ids":[%q],"threads":[%s],"members":[]}`, g0, ch(1), thread(1, "synced", ""))},
		{threadUpdateEventType, strings.Replace(thread(3, "post", ""), `"archived":false`, `"archived":true`, 1)},
		{threadDeleteEventType, fmt.Sprintf(`{"id":%q,"guild_id":%q,"parent_id":%q,"type":11}`, fleetID("thread", 0, 1), g0, ch(1))},
		{guildUpdateEventType, fmt.Sprintf(`{"id":%q,"name":"renamed","owner_id":%q,"roles":[{"id":%q,"name":"@everyone","permissions":"1024"}],"emojis":[],"stickers":[],"features":[]}`, g1, fleetID("user", 1, 1), g1)},
		{guildUpdateEventType, fmt.Sprintf(`{"id":%q,"name":"partial"}`, g0)},
		{userUpdateEventType, fmt.Sprintf(`{"id":%q,"username":"me","discriminator":"0"}`, fleetID("bot", 0))},
		{interactionCreateEventType, event(interactionCreateEventType, 1, 50)},
		{guildBanAddEventType, fmt.Sprintf(`{"guild_id":%q,"user":%s}`, g0, fleetUser(0, 4))},
		{guildDeleteEventType, fmt.Sprintf(`{"id":%q,"unavailable":true}`, fleetID("guild", 2))},
		{messageCreateEventType, fleetEventJSON(messageCreateEventType, 2, g0Channels, 1, 33)},
		{guildCreateEventType, string(fleetGuildJSON(2, g1Channels))},
		{guildDeleteEventType, fmt.Sprintf(`{"id":%q}`, fleetID("guild", 2))},
		{guildDeleteEventType, `{"id":"404"}`},
		{"SOMETHING_NEW", `{"a":1}`},
	}...)
	for i := range 40 {
		typ := []string{messageCreateEventType, voiceStateUpdateEventType, presenceUpdateEventType, guildMemberUpdateEventType, messageReactionAddEventType}[i%5]
		frames = append(frames, [2]string{typ, fleetEventJSON(typ, 1, g1Channels, i%7, 100+i)})
	}
	return append(frames, [2]string{"FLEET_END", "{}"})
}

type fleetAnyHandler struct {
	typ    string
	handle func(any)
}

func (h fleetAnyHandler) Type() string             { return h.typ }
func (h fleetAnyHandler) Handle(_ *Session, i any) { h.handle(i) }

// TestFleetDigest prints one line per configuration. The lines of two
// revisions must match exactly.
func TestFleetDigest(t *testing.T) {
	c := startFleet(t, fleetLayout{Fixture: "digest", Bots: 1, Channels: 12, Interval: 41250})
	configs := []struct {
		name string
		set  func(*Session)
	}{
		{"default", func(*Session) {}},
		{"messages-2", func(s *Session) { s.State.MaxMessageCount = 2 }},
		{"messages-100", func(s *Session) { s.State.MaxMessageCount = 100 }},
		{"no-reactions", func(s *Session) { s.State.MaxMessageCount, s.State.TrackMessageReactions = 100, false }},
		{"no-channels", func(s *Session) { s.State.TrackChannels = false }},
		{"no-threads", func(s *Session) { s.State.TrackThreads = false }},
		{"no-emojis", func(s *Session) { s.State.TrackEmojis = false }},
		{"no-stickers", func(s *Session) { s.State.TrackStickers = false }},
		{"no-members", func(s *Session) { s.State.TrackMembers = false }},
		{"no-thread-members", func(s *Session) { s.State.TrackThreadMembers = false }},
		{"no-roles", func(s *Session) { s.State.TrackRoles = false }},
		{"no-voice", func(s *Session) { s.State.TrackVoice = false }},
		{"no-presences", func(s *Session) { s.State.TrackPresences = false }},
		{"no-state", func(s *Session) { s.StateEnabled = false }},
		{"zero-state", func(s *Session) { s.State = &State{} }},
	}
	want := int64(1 + len(fleetDigestFrames()))
	dir := os.Getenv("DISCORDGO_FLEET_PROFILE")
	all := sha256.New()
	for _, config := range configs {
		for _, mode := range []string{"none", "typed", "typed-reads", "interface", "event"} {
			c.sessions = nil
			c.add(1, false)
			s := c.sessions[0]
			s.SyncEvents = true
			config.set(s)
			got := map[string]*strings.Builder{}
			record := func(key string, i any) {
				if e, ok := i.(*Event); ok && e.Type == "FLEET_END" {
					return
				}
				line := fmt.Sprintf("%T %s\n", i, fleetCanonString(i))
				// The second one keeps the order between event types.
				for _, k := range []string{key, "stream"} {
					if got[k] == nil {
						got[k] = &strings.Builder{}
					}
					got[k].WriteString(line)
				}
			}
			// Snapshots taken during the stream must still read the same at
			// the end.
			type held struct {
				v    any
				then string
			}
			var snapshots []held
			hold := func(v any, err error) {
				if err == nil {
					snapshots = append(snapshots, held{v, fleetCanonString(v)})
				}
			}
			switch mode {
			case "typed", "typed-reads":
				for typ := range registeredInterfaceProviders {
					s.addEventHandler(fleetAnyHandler{typ, func(i any) {
						record(typ, i)
						if mode == "typed-reads" {
							hold(s.State.Guild(fleetID("guild", 0)))
							hold(s.State.Channel(fleetID("chan", 0, 2)))
							hold(s.State.Channel(fleetID("thread", 0, 1)))
							hold(s.State.Member(fleetID("guild", 0), fleetID("user", 0, 1)))
							p, err := s.State.UserChannelPermissions(fleetID("user", 0, 1), fleetID("chan", 0, 2))
							record("permissions", []any{p, fmt.Sprint(err)})
							s.State.RLock()
							for _, g := range s.State.Guilds {
								hold(g, nil)
							}
							s.State.RUnlock()
						}
					}})
				}
			case "interface":
				s.addEventHandler(fleetAnyHandler{interfaceEventType, func(i any) { record("interface", i) }})
			case "event":
				s.addEventHandler(fleetAnyHandler{eventEventType, func(i any) { record("event", i) }})
			}
			c.sessions[0] = s
			if err := s.Open(); err != nil {
				t.Fatal(err)
			}
			c.wait([]int64{want})
			state := fleetStateDump(s.State)
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			for i, h := range snapshots {
				if now := fleetCanonString(h.v); now != h.then {
					t.Fatalf("%s/%s: snapshot %d changed\nthen %s\nnow  %s", config.name, mode, i, h.then, now)
				}
			}
			for c.command(fleetCommand{Cmd: "stats"}).Conns > 0 {
				time.Sleep(time.Millisecond)
			}
			var lines strings.Builder
			// Session IDs count connections, so take them out.
			clean := func(v string) string {
				for n := range len(configs) * 5 {
					v = strings.ReplaceAll(v, fmt.Sprintf("s0-%d\"", len(configs)*5-n), `s0"`)
				}
				return fleetHidePorts(v)
			}
			keys := make([]string, 0, len(got))
			for k := range got {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			for _, k := range keys {
				body := clean(got[k].String())
				fmt.Fprintf(&lines, " %s:%d:%s", k, strings.Count(body, "\n"), fleetSum(body))
				if dir != "" {
					_ = os.WriteFile(filepath.Join(dir, "digest-"+config.name+"-"+mode+"-"+k), []byte(body), 0o600)
				}
			}
			state = clean(state)
			if dir != "" {
				_ = os.WriteFile(filepath.Join(dir, "digest-"+config.name+"-"+mode+"-state"), []byte(state), 0o600)
			}
			line := fmt.Sprintf("%s/%s state:%s snapshots:%d%s", config.name, mode, fleetSum(state), len(snapshots), lines.String())
			fmt.Println("DIGEST", line)
			_, _ = io.WriteString(all, line)
		}
	}
	fmt.Println("DIGEST total", hex.EncodeToString(all.Sum(nil)))
}

// fleetHidePorts removes the random port from resume URLs.
func fleetHidePorts(v string) string {
	const prefix = "wss://127.0.0.1:"
	var b strings.Builder
	for {
		i := strings.Index(v, prefix)
		if i < 0 {
			b.WriteString(v)
			return b.String()
		}
		b.WriteString(v[:i+len(prefix)])
		v = strings.TrimLeft(v[i+len(prefix):], "0123456789")
	}
}
