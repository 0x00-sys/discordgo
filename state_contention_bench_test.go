package discordgo

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	contentionGuildCount       = 2000
	contentionChannelsPerGuild = 10
	contentionRolesPerGuild    = 10
	contentionReaders          = 64
	contentionStreamLen        = 20_000
	contentionTargetWriteRate  = 5000 // events/s for Target 8
)

// contentionGuildSize returns a realistic tiered member count across 2,000 guilds
// (total 475,000 members: 10 large guilds of 10k, 40 medium-large of 2.5k,
// 200 medium of 500, and 1,750 small of 100).
func contentionGuildSize(g int) int {
	switch {
	case g < 10:
		return 10_000
	case g < 50:
		return 2_500
	case g < 250:
		return 500
	default:
		return 100
	}
}

type contentionFixture struct {
	state       *State
	session     *Session
	guildIDs    []string
	channelIDs  []string
	userIDs     [][]string // [guildIdx][memberIdx]
	events      []any
	writerIndex int64
}

func buildContentionFixture(tb testing.TB) *contentionFixture {
	tb.Helper()

	state := NewState()
	guildIDs := make([]string, contentionGuildCount)
	channelIDs := make([]string, 0, contentionGuildCount*contentionChannelsPerGuild)
	userIDs := make([][]string, contentionGuildCount)
	cumWeights := make([]int, contentionGuildCount)

	const guildBase int64 = 200000000000000000
	const chanBase int64 = 300000000000000000
	const roleBase int64 = 400000000000000000
	const userBase int64 = 500000000000000000

	var nextUserSeq int64
	totalMembers := 0

	for g := 0; g < contentionGuildCount; g++ {
		gid := strconv.FormatInt(guildBase+int64(g), 10)
		guildIDs[g] = gid
		size := contentionGuildSize(g)
		totalMembers += size
		cumWeights[g] = totalMembers

		roles := make([]*Role, contentionRolesPerGuild)
		for r := 0; r < contentionRolesPerGuild; r++ {
			rid := gid
			if r > 0 {
				rid = strconv.FormatInt(roleBase+int64(g*contentionRolesPerGuild+r), 10)
			}
			roles[r] = &Role{
				ID:          rid,
				Name:        "role-" + strconv.Itoa(r),
				Permissions: PermissionViewChannel | PermissionSendMessages | PermissionReadMessageHistory,
				Position:    r,
			}
		}

		channels := make([]*Channel, contentionChannelsPerGuild)
		for c := 0; c < contentionChannelsPerGuild; c++ {
			cid := strconv.FormatInt(chanBase+int64(g*contentionChannelsPerGuild+c), 10)
			channelIDs = append(channelIDs, cid)
			channels[c] = &Channel{
				ID:      cid,
				GuildID: gid,
				Type:    ChannelTypeGuildText,
				Name:    "chan-" + strconv.Itoa(c),
				PermissionOverwrites: []*PermissionOverwrite{
					{ID: gid, Type: PermissionOverwriteTypeRole, Allow: PermissionViewChannel},
				},
			}
		}

		members := make([]*Member, size)
		presences := make([]*Presence, size)
		uids := make([]string, size)
		for m := 0; m < size; m++ {
			uid := strconv.FormatInt(userBase+nextUserSeq, 10)
			nextUserSeq++
			uids[m] = uid
			members[m] = &Member{
				GuildID: gid,
				Nick:    "nick-" + strconv.Itoa(m),
				Roles:   []string{roles[1].ID},
				User:    &User{ID: uid, Username: "u-" + uid, Discriminator: "0"},
			}
			presences[m] = &Presence{
				User:         &User{ID: uid},
				Status:       StatusOnline,
				ClientStatus: ClientStatus{Desktop: StatusOnline},
			}
		}
		userIDs[g] = uids

		if err := state.GuildAdd(&Guild{
			ID:          gid,
			Name:        "guild-" + strconv.Itoa(g),
			OwnerID:     uids[0],
			MemberCount: size,
			Roles:       roles,
			Channels:    channels,
			Members:     members,
			Presences:   presences,
		}); err != nil {
			tb.Fatal(err)
		}
	}

	// Pick a guild proportional to member count (every member equally likely to emit an event).
	pickWeightedGuild := func(rng *rand.Rand) int {
		target := rng.IntN(totalMembers)
		idx, _ := slices.BinarySearch(cumWeights, target+1)
		if idx >= contentionGuildCount {
			idx = contentionGuildCount - 1
		}
		return idx
	}

	// Build a deterministic recorded stream of JSON-decoded member & presence
	// events across all 2,000 guilds (60% PRESENCE_UPDATE, 30% GUILD_MEMBER_UPDATE,
	// 5% GUILD_MEMBER_ADD, 5% GUILD_MEMBER_REMOVE paired cleanly).
	rng := rand.New(rand.NewPCG(20261209, 42))
	events := make([]any, 0, contentionStreamLen+contentionGuildCount)
	statuses := []string{"online", "idle", "dnd"}
	extraActive := make(map[int]string)
	var extraSeq int64 = 900000000000000000

	for i := 0; i < contentionStreamLen; i++ {
		g := pickWeightedGuild(rng)
		gid := guildIDs[g]
		uids := userIDs[g]
		uid := uids[rng.IntN(len(uids))]
		roll := rng.IntN(100)

		switch {
		case roll < 60:
			var ev PresenceUpdate
			st := statuses[i%len(statuses)]
			raw := fmt.Sprintf(`{"guild_id":%q,"user":{"id":%q},"status":%q,"client_status":{"desktop":%q},"activities":[]}`,
				gid, uid, st, st)
			if err := json.Unmarshal([]byte(raw), &ev); err != nil {
				tb.Fatal(err)
			}
			events = append(events, &ev)
		case roll < 90:
			var ev GuildMemberUpdate
			raw := fmt.Sprintf(`{"guild_id":%q,"nick":"n-%d","roles":[%q],"user":{"id":%q,"username":"u-%s","discriminator":"0"},"joined_at":"2026-01-01T00:00:00Z"}`,
				gid, i, strconv.FormatInt(roleBase+int64(g*contentionRolesPerGuild+1), 10), uid, uid)
			if err := json.Unmarshal([]byte(raw), &ev); err != nil {
				tb.Fatal(err)
			}
			events = append(events, &ev)
		default:
			if existing, ok := extraActive[g]; ok {
				var ev GuildMemberRemove
				raw := fmt.Sprintf(`{"guild_id":%q,"user":{"id":%q,"username":"ex","discriminator":"0"}}`, gid, existing)
				if err := json.Unmarshal([]byte(raw), &ev); err != nil {
					tb.Fatal(err)
				}
				delete(extraActive, g)
				events = append(events, &ev)
			} else {
				extraSeq++
				euid := strconv.FormatInt(extraSeq, 10)
				var ev GuildMemberAdd
				raw := fmt.Sprintf(`{"guild_id":%q,"nick":"ex","roles":[%q],"user":{"id":%q,"username":"ex","discriminator":"0"},"joined_at":"2026-06-01T00:00:00Z"}`,
					gid, strconv.FormatInt(roleBase+int64(g*contentionRolesPerGuild+1), 10), euid)
				if err := json.Unmarshal([]byte(raw), &ev); err != nil {
					tb.Fatal(err)
				}
				extraActive[g] = euid
				events = append(events, &ev)
			}
		}
	}

	// Flush all remaining active extra users with GuildMemberRemove so the stream
	// is perfectly balanced and wraps around cleanly across iterations.
	for g := 0; g < contentionGuildCount; g++ {
		if existing, ok := extraActive[g]; ok {
			var ev GuildMemberRemove
			raw := fmt.Sprintf(`{"guild_id":%q,"user":{"id":%q,"username":"ex","discriminator":"0"}}`, guildIDs[g], existing)
			if err := json.Unmarshal([]byte(raw), &ev); err != nil {
				tb.Fatal(err)
			}
			events = append(events, &ev)
		}
	}

	session := &Session{StateEnabled: true, State: state}
	return &contentionFixture{
		state:      state,
		session:    session,
		guildIDs:   guildIDs,
		channelIDs: channelIDs,
		userIDs:    userIDs,
		events:     events,
	}
}

func runContentionWindow(b *testing.B, fx *contentionFixture, window time.Duration, paceEventsPerSec int) (readsPerSec, writesPerSec float64, samples []int64) {
	b.Helper()

	var (
		stopFlag  atomic.Bool
		readOps   atomic.Int64
		writeOps  atomic.Int64
		readyWG   sync.WaitGroup
		readerWG  sync.WaitGroup
		writerWG  sync.WaitGroup
		samplesMu sync.Mutex
		startGate = make(chan struct{})
	)
	samples = make([]int64, 0, contentionReaders*4096)

	// Start 64 concurrent reader goroutines calling Guild, Member, Channel, and UserChannelPermissions.
	readyWG.Add(contentionReaders + 1)
	readerWG.Add(contentionReaders)
	for r := 0; r < contentionReaders; r++ {
		seed := uint64(r + 1)
		go func() {
			defer readerWG.Done()
			rng := rand.New(rand.NewPCG(seed, seed*31+7))
			localSamples := make([]int64, 0, 4096)
			var localOps int64

			readyWG.Done()
			<-startGate

			for !stopFlag.Load() {
				gIdx := rng.IntN(contentionGuildCount)
				gid := fx.guildIDs[gIdx]
				uids := fx.userIDs[gIdx]
				uid := uids[rng.IntN(len(uids))]
				cid := fx.channelIDs[gIdx*contentionChannelsPerGuild+rng.IntN(contentionChannelsPerGuild)]

				// Sample every 16th read while rotating across all 4 operations
				// (Guild, Member, Channel, UserChannelPermissions) equally.
				measure := (localOps & 15) == ((localOps >> 4) & 3)
				var start time.Time
				if measure {
					start = time.Now()
				}

				switch localOps & 3 {
				case 0:
					if _, err := fx.state.Guild(gid); err != nil {
						b.Errorf("State.Guild(%s): %v", gid, err)
						return
					}
				case 1:
					if _, err := fx.state.Member(gid, uid); err != nil {
						b.Errorf("State.Member(%s,%s): %v", gid, uid, err)
						return
					}
				case 2:
					if _, err := fx.state.Channel(cid); err != nil {
						b.Errorf("State.Channel(%s): %v", cid, err)
						return
					}
				case 3:
					if _, err := fx.state.UserChannelPermissions(uid, cid); err != nil {
						b.Errorf("State.UserChannelPermissions(%s,%s): %v", uid, cid, err)
						return
					}
				}

				if measure {
					localSamples = append(localSamples, time.Since(start).Nanoseconds())
				}
				localOps++
			}

			readOps.Add(localOps)
			samplesMu.Lock()
			samples = append(samples, localSamples...)
			samplesMu.Unlock()
		}()
	}

	// Start 1 writer goroutine replaying the recorded event stream.
	var startTime time.Time
	writerWG.Add(1)
	go func() {
		defer writerWG.Done()
		var wOps int64
		var interval time.Duration
		if paceEventsPerSec > 0 {
			interval = time.Second / time.Duration(paceEventsPerSec)
		}
		readyWG.Done()
		<-startGate
		nextTarget := time.Now()
		for !stopFlag.Load() {
			if interval > 0 {
				nextTarget = nextTarget.Add(interval)
				if wait := time.Until(nextTarget); wait > 0 {
					time.Sleep(wait)
					if stopFlag.Load() {
						break
					}
				}
			}
			ev := fx.events[int(fx.writerIndex)%len(fx.events)]
			fx.writerIndex++
			if err := fx.state.OnInterface(fx.session, ev); err != nil {
				b.Errorf("State.OnInterface(%T): %v", ev, err)
				return
			}
			wOps++
		}
		writeOps.Store(wOps)
	}()

	readyWG.Wait()
	startTime = time.Now()
	close(startGate)

	time.Sleep(window)
	stopFlag.Store(true)
	writerWG.Wait()
	readerWG.Wait()
	elapsed := time.Since(startTime).Seconds()

	readsPerSec = float64(readOps.Load()) / elapsed
	writesPerSec = float64(writeOps.Load()) / elapsed
	return readsPerSec, writesPerSec, samples
}

func reportContentionMetrics(b *testing.B, sumReads, sumWrites float64, allSamples []int64) {
	b.Helper()
	n := float64(b.N)
	var p50ns, p99ns float64
	if len(allSamples) > 0 {
		slices.Sort(allSamples)
		p50ns = float64(allSamples[len(allSamples)/2])
		p99Idx := int(float64(len(allSamples)-1) * 0.99)
		p99ns = float64(allSamples[p99Idx])
	}
	b.ReportMetric(sumReads/n, "reads/s")
	b.ReportMetric(sumWrites/n, "writes/s")
	b.ReportMetric(p50ns, "read-p50-ns")
	b.ReportMetric(p99ns, "read-p99-ns")
}

// BenchmarkStateContentionPaced5k measures Target 8: 64 readers calling
// Guild/Member/Channel/UserChannelPermissions while 1 writer replays a 5,000
// events/s member and presence stream across 2,000 guilds.
func BenchmarkStateContentionPaced5k(b *testing.B) {
	fx := buildContentionFixture(b)
	const window = 1 * time.Second

	var sumReads, sumWrites float64
	var allSamples []int64
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		r, w, samples := runContentionWindow(b, fx, window, contentionTargetWriteRate)
		sumReads += r
		sumWrites += w
		allSamples = append(allSamples, samples...)
	}
	b.StopTimer()

	reportContentionMetrics(b, sumReads, sumWrites, allSamples)
}

// BenchmarkStateContentionMaxWriter measures Target 9: writer throughput and
// reader throughput/latency under 64 concurrent readers across 2,000 guilds
// with an unpaced writer running at full speed.
func BenchmarkStateContentionMaxWriter(b *testing.B) {
	fx := buildContentionFixture(b)
	const window = 1 * time.Second

	var sumReads, sumWrites float64
	var allSamples []int64
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		r, w, samples := runContentionWindow(b, fx, window, 0)
		sumReads += r
		sumWrites += w
		allSamples = append(allSamples, samples...)
	}
	b.StopTimer()

	reportContentionMetrics(b, sumReads, sumWrites, allSamples)
}
