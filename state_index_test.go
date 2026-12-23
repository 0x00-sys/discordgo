package discordgo

import (
	"fmt"
	"math/rand"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type guildSnapshotExpectation struct {
	guild       *Guild
	memberCount int
	memberIDs   []string
	memberNicks []string
	presenceIDs []string
	statuses    []Status
	roleIDs     []string
	roleNames   []string
	channelIDs  []string
	voiceUsers  []string
	emojiIDs    []string
}

func captureGuildSnapshot(g *Guild) guildSnapshotExpectation {
	exp := guildSnapshotExpectation{
		guild:       g,
		memberCount: g.MemberCount,
		memberIDs:   make([]string, len(g.Members)),
		memberNicks: make([]string, len(g.Members)),
		presenceIDs: make([]string, len(g.Presences)),
		statuses:    make([]Status, len(g.Presences)),
		roleIDs:     make([]string, len(g.Roles)),
		roleNames:   make([]string, len(g.Roles)),
		channelIDs:  make([]string, len(g.Channels)),
		voiceUsers:  make([]string, len(g.VoiceStates)),
		emojiIDs:    make([]string, len(g.Emojis)),
	}
	for i, m := range g.Members {
		if m != nil && m.User != nil {
			exp.memberIDs[i] = m.User.ID
			exp.memberNicks[i] = m.Nick
		}
	}
	for i, p := range g.Presences {
		if p != nil && p.User != nil {
			exp.presenceIDs[i] = p.User.ID
			exp.statuses[i] = p.Status
		}
	}
	for i, r := range g.Roles {
		if r != nil {
			exp.roleIDs[i] = r.ID
			exp.roleNames[i] = r.Name
		}
	}
	for i, c := range g.Channels {
		if c != nil {
			exp.channelIDs[i] = c.ID
		}
	}
	for i, v := range g.VoiceStates {
		if v != nil {
			exp.voiceUsers[i] = v.UserID
		}
	}
	for i, e := range g.Emojis {
		if e != nil {
			exp.emojiIDs[i] = e.ID
		}
	}
	return exp
}

func verifyGuildSnapshot(t *testing.T, exp guildSnapshotExpectation) {
	t.Helper()
	g := exp.guild
	if g.MemberCount != exp.memberCount {
		t.Errorf("snapshot MemberCount mutated: got %d, want %d", g.MemberCount, exp.memberCount)
		return
	}
	if len(g.Members) != len(exp.memberIDs) {
		t.Errorf("snapshot Members len mutated: got %d, want %d", len(g.Members), len(exp.memberIDs))
		return
	}
	for i, m := range g.Members {
		if m == nil || m.User == nil || m.User.ID != exp.memberIDs[i] || m.Nick != exp.memberNicks[i] {
			t.Errorf("snapshot Members[%d] mutated: got %+v, want id=%q nick=%q", i, m, exp.memberIDs[i], exp.memberNicks[i])
			return
		}
	}
	if len(g.Presences) != len(exp.presenceIDs) {
		t.Errorf("snapshot Presences len mutated: got %d, want %d", len(g.Presences), len(exp.presenceIDs))
		return
	}
	for i, p := range g.Presences {
		if p == nil || p.User == nil || p.User.ID != exp.presenceIDs[i] || p.Status != exp.statuses[i] {
			t.Errorf("snapshot Presences[%d] mutated: got %+v, want id=%q status=%q", i, p, exp.presenceIDs[i], exp.statuses[i])
			return
		}
	}
	if len(g.Roles) != len(exp.roleIDs) {
		t.Errorf("snapshot Roles len mutated: got %d, want %d", len(g.Roles), len(exp.roleIDs))
		return
	}
	for i, r := range g.Roles {
		if r == nil || r.ID != exp.roleIDs[i] || r.Name != exp.roleNames[i] {
			t.Errorf("snapshot Roles[%d] mutated: got %+v, want id=%q name=%q", i, r, exp.roleIDs[i], exp.roleNames[i])
			return
		}
	}
	if len(g.Channels) != len(exp.channelIDs) {
		t.Errorf("snapshot Channels len mutated: got %d, want %d", len(g.Channels), len(exp.channelIDs))
		return
	}
	for i, c := range g.Channels {
		if c == nil || c.ID != exp.channelIDs[i] {
			t.Errorf("snapshot Channels[%d] mutated: got %+v, want id=%q", i, c, exp.channelIDs[i])
			return
		}
	}
	if len(g.VoiceStates) != len(exp.voiceUsers) {
		t.Errorf("snapshot VoiceStates len mutated: got %d, want %d", len(g.VoiceStates), len(exp.voiceUsers))
		return
	}
	for i, v := range g.VoiceStates {
		if v == nil || v.UserID != exp.voiceUsers[i] {
			t.Errorf("snapshot VoiceStates[%d] mutated: got %+v, want user=%q", i, v, exp.voiceUsers[i])
			return
		}
	}
	if len(g.Emojis) != len(exp.emojiIDs) {
		t.Errorf("snapshot Emojis len mutated: got %d, want %d", len(g.Emojis), len(exp.emojiIDs))
		return
	}
	for i, e := range g.Emojis {
		if e == nil || e.ID != exp.emojiIDs[i] {
			t.Errorf("snapshot Emojis[%d] mutated: got %+v, want id=%q", i, e, exp.emojiIDs[i])
			return
		}
	}
}

func TestStateSnapshotImmutabilityStress(t *testing.T) {
	state := NewState()
	session := &Session{StateEnabled: true, State: state}

	const initialMembers = 64
	members := make([]*Member, initialMembers)
	presences := make([]*Presence, initialMembers)
	for i := range initialMembers {
		uid := fmt.Sprintf("u-%d", i)
		members[i] = &Member{
			GuildID: "g1",
			Nick:    fmt.Sprintf("init-%d", i),
			Roles:   []string{"r0"},
			User:    &User{ID: uid, Username: "name-" + uid},
		}
		presences[i] = &Presence{
			User:   &User{ID: uid},
			Status: StatusOnline,
		}
	}
	if err := state.GuildAdd(&Guild{
		ID:          "g1",
		Name:        "stress-guild",
		MemberCount: initialMembers,
		Members:     members,
		Presences:   presences,
		Roles:       []*Role{{ID: "g1", Name: "@everyone", Permissions: PermissionViewChannel}, {ID: "r0", Name: "role-0"}},
		Channels:    []*Channel{{ID: "c0", GuildID: "g1", Type: ChannelTypeGuildText, Name: "general"}},
		Emojis:      []*Emoji{{ID: "e0", Name: "smile"}},
		VoiceStates: []*VoiceState{{GuildID: "g1", ChannelID: "c0", UserID: "u-0"}},
	}); err != nil {
		t.Fatalf("GuildAdd: %v", err)
	}

	// Capture initial snapshots via BOTH State.Guild and direct external RLock iteration.
	var heldMu sync.Mutex
	var held []guildSnapshotExpectation

	g0, err := state.Guild("g1")
	if err != nil {
		t.Fatalf("Guild: %v", err)
	}
	held = append(held, captureGuildSnapshot(g0))

	state.RLock()
	for _, g := range state.Guilds {
		held = append(held, captureGuildSnapshot(g))
	}
	state.RUnlock()

	var stop atomic.Bool
	var readerWG sync.WaitGroup

	// 8 concurrent readers mixing State.Guild, external RLock/RLocker/TryRLock,
	// State.Member, State.Presence, State.Role, State.Emoji, State.VoiceState,
	// State.UserChannelPermissions, and continuous verification of held snapshots.
	readerWG.Add(8)
	defer func() {
		stop.Store(true)
		readerWG.Wait()
	}()
	for r := range 8 {
		readerID := r
		go func() {
			defer readerWG.Done()
			for i := 0; !stop.Load(); i++ {
				switch (readerID + i) % 7 {
				case 0:
					if g, err := state.Guild("g1"); err == nil {
						snap := captureGuildSnapshot(g)
						heldMu.Lock()
						if len(held) < 64 {
							held = append(held, snap)
						}
						heldMu.Unlock()
					}
				case 1:
					state.RLock()
					for _, g := range state.Guilds {
						_ = g.MemberCount
						for _, m := range g.Members {
							if m != nil && m.User != nil {
								_ = m.Nick
								_ = m.User.Username
							}
						}
						for _, p := range g.Presences {
							if p != nil && p.User != nil {
								_ = p.Status
							}
						}
					}
					state.RUnlock()
				case 2:
					locker := state.RLocker()
					locker.Lock()
					for _, g := range state.Guilds {
						_ = len(g.Members)
						_ = len(g.Presences)
					}
					locker.Unlock()
				case 3:
					if state.TryRLock() {
						for _, g := range state.Guilds {
							_ = len(g.Roles)
						}
						state.RUnlock()
					}
				case 4:
					uid := fmt.Sprintf("u-%d", i%initialMembers)
					_, _ = state.Member("g1", uid)
					_, _ = state.Presence("g1", uid)
					_, _ = state.VoiceState("g1", uid)
				case 5:
					_, _ = state.Role("g1", "r0")
					_, _ = state.Emoji("g1", "e0")
					_, _ = state.UserChannelPermissions("u-0", "c0")
				case 6:
					heldMu.Lock()
					snap := held[i%len(held)]
					heldMu.Unlock()
					verifyGuildSnapshot(t, snap)
				}
			}
		}()
	}

	// Stream a rich sequence of real State.OnInterface events.
	const rounds = 300
	statuses := []Status{StatusOnline, StatusIdle, StatusDoNotDisturb}
	for i := range rounds {
		uid := fmt.Sprintf("u-%d", i%initialMembers)
		dynUID := fmt.Sprintf("dyn-%d", i)

		if err := state.OnInterface(session, &GuildMemberUpdate{
			Member: &Member{
				GuildID: "g1",
				Nick:    fmt.Sprintf("upd-%d", i),
				Roles:   []string{"r0"},
				User:    &User{ID: uid, Username: fmt.Sprintf("uupd-%d", i)},
			},
		}); err != nil {
			t.Fatalf("GuildMemberUpdate %d: %v", i, err)
		}

		if err := state.OnInterface(session, &PresenceUpdate{
			GuildID: "g1",
			Presence: Presence{
				User:   &User{ID: uid},
				Status: statuses[i%len(statuses)],
			},
		}); err != nil {
			t.Fatalf("PresenceUpdate %d: %v", i, err)
		}

		if err := state.OnInterface(session, &GuildMemberAdd{
			Member: &Member{
				GuildID: "g1",
				Nick:    "dyn",
				User:    &User{ID: dynUID, Username: dynUID},
			},
		}); err != nil {
			t.Fatalf("GuildMemberAdd %d: %v", i, err)
		}

		if err := state.OnInterface(session, &PresenceUpdate{
			GuildID:  "g1",
			Presence: Presence{User: &User{ID: dynUID}, Status: StatusOnline},
		}); err != nil {
			t.Fatalf("PresenceUpdate dyn %d: %v", i, err)
		}

		if err := state.OnInterface(session, &GuildMemberRemove{
			Member: &Member{
				GuildID: "g1",
				User:    &User{ID: dynUID},
			},
		}); err != nil {
			t.Fatalf("GuildMemberRemove %d: %v", i, err)
		}

		if i%10 == 0 {
			if err := state.OnInterface(session, &GuildRoleUpdate{
				GuildRole: &GuildRole{
					GuildID: "g1",
					Role:    &Role{ID: "r0", Name: fmt.Sprintf("role-%d", i)},
				},
			}); err != nil {
				t.Fatalf("GuildRoleUpdate %d: %v", i, err)
			}
			if err := state.OnInterface(session, &VoiceStateUpdate{
				VoiceState: &VoiceState{GuildID: "g1", ChannelID: "c0", UserID: uid},
			}); err != nil {
				t.Fatalf("VoiceStateUpdate join %d: %v", i, err)
			}
			if err := state.OnInterface(session, &VoiceStateUpdate{
				VoiceState: &VoiceState{GuildID: "g1", ChannelID: "", UserID: uid},
			}); err != nil {
				t.Fatalf("VoiceStateUpdate leave %d: %v", i, err)
			}
			if err := state.EmojiAdd("g1", &Emoji{ID: fmt.Sprintf("e-%d", i), Name: "em"}); err != nil {
				t.Fatalf("EmojiAdd %d: %v", i, err)
			}
			if err := state.OnInterface(session, &GuildMembersChunk{
				GuildID:   "g1",
				Members:   []*Member{{Nick: fmt.Sprintf("chunk-%d", i), User: &User{ID: uid, Username: "chunk"}}},
				Presences: []*Presence{{User: &User{ID: uid}, Status: StatusOnline}},
			}); err != nil {
				t.Fatalf("GuildMembersChunk %d: %v", i, err)
			}
		}
	}

	stop.Store(true)
	readerWG.Wait()

	// Verify EVERY single held snapshot remained bit-for-bit identical.
	heldMu.Lock()
	for _, snap := range held {
		verifyGuildSnapshot(t, snap)
	}
	heldMu.Unlock()

	finalGuild, err := state.Guild("g1")
	if err != nil {
		t.Fatalf("final Guild: %v", err)
	}
	if len(finalGuild.Members) != initialMembers {
		t.Fatalf("final Members len = %d, want %d", len(finalGuild.Members), initialMembers)
	}
	if finalGuild.MemberCount != initialMembers {
		t.Fatalf("final MemberCount = %d, want %d", finalGuild.MemberCount, initialMembers)
	}
}

func TestStateExposedSnapshotAppendCannotRaceBackingArray(t *testing.T) {
	state := NewState()
	if err := state.GuildAdd(&Guild{
		ID: "g1",
		Members: []*Member{
			{GuildID: "g1", User: &User{ID: "u0", Username: "u0"}},
		},
		Presences: []*Presence{
			{User: &User{ID: "u0"}, Status: StatusOnline},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Trigger State-owned backing slices with spare capacity.
	if err := state.MemberAdd(&Member{GuildID: "g1", User: &User{ID: "u1", Username: "u1"}}); err != nil {
		t.Fatal(err)
	}
	if err := state.PresenceAdd("g1", &Presence{User: &User{ID: "u1"}, Status: StatusOnline}); err != nil {
		t.Fatal(err)
	}

	snap, err := state.Guild("g1")
	if err != nil {
		t.Fatal(err)
	}
	if cap(snap.Members) != len(snap.Members) {
		t.Fatalf("exposed snapshot cap(Members)=%d != len=%d", cap(snap.Members), len(snap.Members))
	}
	if cap(snap.Presences) != len(snap.Presences) {
		t.Fatalf("exposed snapshot cap(Presences)=%d != len=%d", cap(snap.Presences), len(snap.Presences))
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range 500 {
			// External caller appending to its snapshot must never race State's backing array.
			localM := append(snap.Members, &Member{GuildID: "g1", User: &User{ID: fmt.Sprintf("ext-%d", i)}})
			localP := append(snap.Presences, &Presence{User: &User{ID: fmt.Sprintf("ext-%d", i)}})
			if len(localM) != 3 || len(localP) != 3 {
				t.Errorf("unexpected local append len: %d %d", len(localM), len(localP))
				return
			}
		}
	}()

	for i := range 500 {
		id := fmt.Sprintf("w-%d", i)
		if err := state.MemberAdd(&Member{GuildID: "g1", User: &User{ID: id, Username: id}}); err != nil {
			t.Fatal(err)
		}
		if err := state.PresenceAdd("g1", &Presence{User: &User{ID: id}, Status: StatusOnline}); err != nil {
			t.Fatal(err)
		}
	}
	wg.Wait()

	if len(snap.Members) != 2 || len(snap.Presences) != 2 {
		t.Fatalf("snapshot mutated: members=%d presences=%d", len(snap.Members), len(snap.Presences))
	}
}

func TestStateCallerInputSlicesNeverMutated(t *testing.T) {
	callerMembers := make([]*Member, 2, 16)
	callerMembers[0] = &Member{GuildID: "g1", Nick: "m0", User: &User{ID: "u0", Username: "u0"}}
	callerMembers[1] = &Member{GuildID: "g1", Nick: "m1", User: &User{ID: "u1", Username: "u1"}}
	callerMembersFull := callerMembers[:cap(callerMembers)]

	callerPresences := make([]*Presence, 2, 16)
	callerPresences[0] = &Presence{User: &User{ID: "u0"}, Status: StatusOnline}
	callerPresences[1] = &Presence{User: &User{ID: "u1"}, Status: StatusOnline}
	callerPresencesFull := callerPresences[:cap(callerPresences)]

	state := NewState()
	if err := state.GuildAdd(&Guild{
		ID:        "g1",
		Members:   callerMembers,
		Presences: callerPresences,
	}); err != nil {
		t.Fatal(err)
	}

	// Mutate via add, update, and remove without ever calling State.Guild first.
	if err := state.MemberAdd(&Member{GuildID: "g1", Nick: "m2", User: &User{ID: "u2", Username: "u2"}}); err != nil {
		t.Fatal(err)
	}
	if err := state.MemberAdd(&Member{GuildID: "g1", Nick: "m0-new", User: &User{ID: "u0", Username: "u0"}}); err != nil {
		t.Fatal(err)
	}
	if err := state.MemberRemove(&Member{GuildID: "g1", User: &User{ID: "u1"}}); err != nil {
		t.Fatal(err)
	}
	if err := state.PresenceAdd("g1", &Presence{User: &User{ID: "u2"}, Status: StatusIdle}); err != nil {
		t.Fatal(err)
	}
	if err := state.PresenceAdd("g1", &Presence{User: &User{ID: "u0"}, Status: StatusDoNotDisturb}); err != nil {
		t.Fatal(err)
	}
	if err := state.PresenceRemove("g1", &Presence{User: &User{ID: "u1"}}); err != nil {
		t.Fatal(err)
	}

	if callerMembers[0].Nick != "m0" || callerMembers[1].Nick != "m1" {
		t.Fatalf("caller Members entries mutated: %+v %+v", callerMembers[0], callerMembers[1])
	}
	for i := 2; i < len(callerMembersFull); i++ {
		if callerMembersFull[i] != nil {
			t.Fatalf("caller Members spare slot %d overwritten with %+v", i, callerMembersFull[i])
		}
	}
	if callerPresences[0].Status != StatusOnline || callerPresences[1].Status != StatusOnline {
		t.Fatalf("caller Presences entries mutated: %+v %+v", callerPresences[0], callerPresences[1])
	}
	for i := 2; i < len(callerPresencesFull); i++ {
		if callerPresencesFull[i] != nil {
			t.Fatalf("caller Presences spare slot %d overwritten with %+v", i, callerPresencesFull[i])
		}
	}
}

func TestStateExternalLockDirectMutationRespected(t *testing.T) {
	state := NewState()
	if err := state.GuildAdd(&Guild{
		ID: "g1",
		Members: []*Member{
			{GuildID: "g1", Nick: "n0", User: &User{ID: "u0"}},
			{GuildID: "g1", Nick: "n1", User: &User{ID: "u1"}},
		},
		Presences: []*Presence{
			{User: &User{ID: "u0"}, Status: StatusOnline},
			{User: &User{ID: "u1"}, Status: StatusIdle},
		},
		Roles: []*Role{
			{ID: "r0", Name: "zero"},
			{ID: "r1", Name: "one"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Trigger State-owned slices first.
	if err := state.MemberAdd(&Member{GuildID: "g1", Nick: "n0-a", User: &User{ID: "u0"}}); err != nil {
		t.Fatal(err)
	}
	if err := state.PresenceAdd("g1", &Presence{User: &User{ID: "u0"}, Status: StatusDoNotDisturb}); err != nil {
		t.Fatal(err)
	}

	// External caller takes Lock() and directly reorders slices and appends entries.
	state.Lock()
	g := state.Guilds[0]
	g.Members[0], g.Members[1] = g.Members[1], g.Members[0]
	g.Members = append(g.Members, &Member{GuildID: "g1", Nick: "ext-n2", User: &User{ID: "u2"}})
	g.Presences[0], g.Presences[1] = g.Presences[1], g.Presences[0]
	g.Presences = append(g.Presences, &Presence{User: &User{ID: "u2"}, Status: StatusIdle})
	g.Roles[0], g.Roles[1] = g.Roles[1], g.Roles[0]
	state.Unlock()

	// Lookups and mutations must respect the external Lock() mutation cleanly.
	m2, err := state.Member("g1", "u2")
	if err != nil || m2.Nick != "ext-n2" {
		t.Fatalf("Member u2 after external Lock = %+v, %v", m2, err)
	}
	p2, err := state.Presence("g1", "u2")
	if err != nil || p2.Status != StatusIdle {
		t.Fatalf("Presence u2 after external Lock = %+v, %v", p2, err)
	}
	p, err := state.Presence("g1", "u0")
	if err != nil || p.Status != StatusDoNotDisturb {
		t.Fatalf("Presence after external Lock = %+v, %v", p, err)
	}
	r, err := state.Role("g1", "r1")
	if err != nil || r.Name != "one" {
		t.Fatalf("Role after external Lock = %+v, %v", r, err)
	}
	if err := state.MemberAdd(&Member{GuildID: "g1", Nick: "n0-b", User: &User{ID: "u0"}}); err != nil {
		t.Fatal(err)
	}
	if err := state.MemberRemove(&Member{GuildID: "g1", User: &User{ID: "u1"}}); err != nil {
		t.Fatal(err)
	}
	if err := state.MemberRemove(&Member{GuildID: "g1", User: &User{ID: "u2"}}); err != nil {
		t.Fatal(err)
	}
	if err := state.PresenceRemove("g1", &Presence{User: &User{ID: "u1"}}); err != nil {
		t.Fatal(err)
	}
	if err := state.PresenceRemove("g1", &Presence{User: &User{ID: "u2"}}); err != nil {
		t.Fatal(err)
	}
	if err := state.RoleAdd("g1", &Role{ID: "r1", Name: "one-updated"}); err != nil {
		t.Fatal(err)
	}

	// Verify old guild snapshot held before our mutations was not mutated.
	if len(g.Members) != 3 || len(g.Presences) != 3 {
		t.Fatalf("external Lock guild snapshot mutated: members=%d presences=%d", len(g.Members), len(g.Presences))
	}

	cur, err := state.Guild("g1")
	if err != nil {
		t.Fatal(err)
	}
	if len(cur.Members) != 1 || cur.Members[0].User.ID != "u0" || cur.Members[0].Nick != "n0-b" {
		t.Fatalf("unexpected current Members: %+v", cur.Members)
	}
	if len(cur.Presences) != 1 || cur.Presences[0].User.ID != "u0" {
		t.Fatalf("unexpected current Presences: %+v", cur.Presences)
	}
	r, err = state.Role("g1", "r1")
	if err != nil || r.Name != "one-updated" {
		t.Fatalf("unexpected Role r1: %+v, %v", r, err)
	}
}

func TestStateO1LookupParityAfterSwapRemove(t *testing.T) {
	state := NewState()
	session := &Session{StateEnabled: true, State: state}

	const total = 1000
	expectedMembers := make(map[string]string, total)
	expectedPresences := make(map[string]Status, total)
	members := make([]*Member, total)
	presences := make([]*Presence, total)
	for i := range total {
		id := strconv.Itoa(i)
		members[i] = &Member{GuildID: "g1", Nick: "nick-" + id, User: &User{ID: id, Username: "u-" + id}}
		presences[i] = &Presence{User: &User{ID: id}, Status: StatusOnline}
		expectedMembers[id] = "nick-" + id
		expectedPresences[id] = StatusOnline
	}
	if err := state.GuildAdd(&Guild{
		ID:          "g1",
		MemberCount: total,
		Members:     members,
		Presences:   presences,
	}); err != nil {
		t.Fatal(err)
	}

	// Remove every odd user via OnInterface.
	for i := 1; i < total; i += 2 {
		id := strconv.Itoa(i)
		if err := state.OnInterface(session, &GuildMemberRemove{
			Member: &Member{GuildID: "g1", User: &User{ID: id}},
		}); err != nil {
			t.Fatalf("remove %s: %v", id, err)
		}
		delete(expectedMembers, id)
		delete(expectedPresences, id)
	}

	// Update every remaining even user.
	for i := 0; i < total; i += 2 {
		id := strconv.Itoa(i)
		nick := "upd-" + id
		if err := state.OnInterface(session, &GuildMemberUpdate{
			Member: &Member{GuildID: "g1", Nick: nick, User: &User{ID: id, Username: "u-" + id}},
		}); err != nil {
			t.Fatalf("update %s: %v", id, err)
		}
		expectedMembers[id] = nick
		if err := state.OnInterface(session, &PresenceUpdate{
			GuildID:  "g1",
			Presence: Presence{User: &User{ID: id}, Status: StatusIdle},
		}); err != nil {
			t.Fatalf("presence %s: %v", id, err)
		}
		expectedPresences[id] = StatusIdle
	}

	// Add 250 brand-new users and remove half of them.
	for i := total; i < total+250; i++ {
		id := strconv.Itoa(i)
		if err := state.OnInterface(session, &GuildMemberAdd{
			Member: &Member{GuildID: "g1", Nick: "new-" + id, User: &User{ID: id, Username: "u-" + id}},
		}); err != nil {
			t.Fatal(err)
		}
		expectedMembers[id] = "new-" + id
	}
	for i := total; i < total+125; i++ {
		id := strconv.Itoa(i)
		if err := state.OnInterface(session, &GuildMemberRemove{
			Member: &Member{GuildID: "g1", User: &User{ID: id}},
		}); err != nil {
			t.Fatal(err)
		}
		delete(expectedMembers, id)
	}

	g, err := state.Guild("g1")
	if err != nil {
		t.Fatal(err)
	}
	if len(g.Members) != len(expectedMembers) || g.MemberCount != len(expectedMembers) {
		t.Fatalf("Members len=%d MemberCount=%d, want %d", len(g.Members), g.MemberCount, len(expectedMembers))
	}
	if len(g.Presences) != len(expectedPresences) {
		t.Fatalf("Presences len=%d, want %d", len(g.Presences), len(expectedPresences))
	}

	seenM := make(map[string]bool, len(expectedMembers))
	for _, m := range g.Members {
		if m == nil || m.User == nil {
			t.Fatal("nil member in guild.Members")
		}
		wantNick, ok := expectedMembers[m.User.ID]
		if !ok || m.Nick != wantNick {
			t.Fatalf("member %s nick=%q, want %q (ok=%v)", m.User.ID, m.Nick, wantNick, ok)
		}
		if seenM[m.User.ID] {
			t.Fatalf("duplicate member %s in guild.Members", m.User.ID)
		}
		seenM[m.User.ID] = true
		cached, err := state.Member("g1", m.User.ID)
		if err != nil || cached != m {
			t.Fatalf("State.Member(%s) = %p, %v; want %p", m.User.ID, cached, err, m)
		}
	}

	seenP := make(map[string]bool, len(expectedPresences))
	for _, p := range g.Presences {
		if p == nil || p.User == nil {
			t.Fatal("nil presence in guild.Presences")
		}
		wantStatus, ok := expectedPresences[p.User.ID]
		if !ok || p.Status != wantStatus {
			t.Fatalf("presence %s status=%q, want %q (ok=%v)", p.User.ID, p.Status, wantStatus, ok)
		}
		if seenP[p.User.ID] {
			t.Fatalf("duplicate presence %s in guild.Presences", p.User.ID)
		}
		seenP[p.User.ID] = true
		cached, err := state.Presence("g1", p.User.ID)
		if err != nil || cached != p {
			t.Fatalf("State.Presence(%s) = %p, %v; want %p", p.User.ID, cached, err, p)
		}
	}
}

func TestStateDuplicateEntryLookupAndRemovalConsistency(t *testing.T) {
	state := NewState()
	session := &Session{StateEnabled: true, State: state}

	if err := state.GuildAdd(&Guild{
		ID: "g1",
		Members: []*Member{
			{GuildID: "g1", Nick: "first-member", User: &User{ID: "u1"}},
			{GuildID: "g1", Nick: "second-member", User: &User{ID: "u1"}},
		},
		Presences: []*Presence{
			{User: &User{ID: "u1"}, Status: StatusOnline},
			{User: &User{ID: "u1"}, Status: StatusIdle},
			{User: &User{ID: ""}, Status: StatusDoNotDisturb},
		},
		Roles: []*Role{
			{ID: "r1", Name: "first-role"},
			{ID: "r1", Name: "second-role"},
		},
		VoiceStates: []*VoiceState{
			{GuildID: "g1", ChannelID: "c1", UserID: "u1"},
			{GuildID: "g1", ChannelID: "c2", UserID: "u1"},
		},
	}); err != nil {
		t.Fatalf("GuildAdd: %v", err)
	}

	// Empty-ID presence lookup must behave consistently before and after State.Lock.
	pEmptyBefore, err := state.Presence("g1", "")
	if err != nil || pEmptyBefore.Status != StatusDoNotDisturb {
		t.Fatalf("Presence(empty) before Lock = %+v, %v", pEmptyBefore, err)
	}

	// Duplicate member lookup must match before and after an untouched State.Lock.
	mBefore, err := state.Member("g1", "u1")
	if err != nil || mBefore.Nick != "second-member" {
		t.Fatalf("Member before Lock = %+v, %v; want second-member", mBefore, err)
	}
	state.Lock()
	_ = len(state.Guilds)
	state.Unlock()
	mAfter, err := state.Member("g1", "u1")
	if err != nil || mAfter.Nick != "second-member" {
		t.Fatalf("Member after Lock = %+v, %v; want second-member", mAfter, err)
	}
	pEmptyAfter, err := state.Presence("g1", "")
	if err != nil || pEmptyAfter.Status != StatusDoNotDisturb {
		t.Fatalf("Presence(empty) after Lock = %+v, %v", pEmptyAfter, err)
	}

	// Removing one duplicate role, presence, member, or voice state must keep the
	// surviving duplicate discoverable, and removing the second must return ErrStateNotFound.
	if err := state.RoleRemove("g1", "r1"); err != nil {
		t.Fatalf("RoleRemove #1: %v", err)
	}
	rSurv, err := state.Role("g1", "r1")
	if err != nil || rSurv.Name != "second-role" {
		t.Fatalf("Role after removing first duplicate = %+v, %v; want second-role", rSurv, err)
	}
	if err := state.RoleRemove("g1", "r1"); err != nil {
		t.Fatalf("RoleRemove #2: %v", err)
	}
	if _, err := state.Role("g1", "r1"); err != ErrStateNotFound {
		t.Fatalf("Role after removing both duplicates = %v; want ErrStateNotFound", err)
	}

	if err := state.PresenceRemove("g1", &Presence{User: &User{ID: "u1"}}); err != nil {
		t.Fatalf("PresenceRemove #1: %v", err)
	}
	pSurv, err := state.Presence("g1", "u1")
	if err != nil || pSurv.Status != StatusIdle {
		t.Fatalf("Presence after removing first duplicate = %+v, %v; want StatusIdle", pSurv, err)
	}
	if err := state.PresenceRemove("g1", &Presence{User: &User{ID: "u1"}}); err != nil {
		t.Fatalf("PresenceRemove #2: %v", err)
	}
	if _, err := state.Presence("g1", "u1"); err != ErrStateNotFound {
		t.Fatalf("Presence after removing both duplicates = %v; want ErrStateNotFound", err)
	}

	if err := state.MemberRemove(&Member{GuildID: "g1", User: &User{ID: "u1"}}); err != nil {
		t.Fatalf("MemberRemove #1: %v", err)
	}
	mSurv, err := state.Member("g1", "u1")
	if err != nil || mSurv.Nick != "second-member" {
		t.Fatalf("Member after removing first duplicate = %+v, %v; want second-member", mSurv, err)
	}
	if err := state.MemberRemove(&Member{GuildID: "g1", User: &User{ID: "u1"}}); err != nil {
		t.Fatalf("MemberRemove #2: %v", err)
	}
	if _, err := state.Member("g1", "u1"); err != ErrStateNotFound {
		t.Fatalf("Member after removing both duplicates = %v; want ErrStateNotFound", err)
	}

	if err := state.OnInterface(session, &VoiceStateUpdate{
		VoiceState: &VoiceState{GuildID: "g1", ChannelID: "", UserID: "u1"},
	}); err != nil {
		t.Fatalf("VoiceStateUpdate remove #1: %v", err)
	}
	vsSurv, err := state.VoiceState("g1", "u1")
	if err != nil || vsSurv.ChannelID != "c2" {
		t.Fatalf("VoiceState after removing first duplicate = %+v, %v; want c2", vsSurv, err)
	}
	if err := state.OnInterface(session, &VoiceStateUpdate{
		VoiceState: &VoiceState{GuildID: "g1", ChannelID: "", UserID: "u1"},
	}); err != nil {
		t.Fatalf("VoiceStateUpdate remove #2: %v", err)
	}
	if _, err := state.VoiceState("g1", "u1"); err != ErrStateNotFound {
		t.Fatalf("VoiceState after removing both duplicates = %v; want ErrStateNotFound", err)
	}
}

// A short list gets its index on the first lookup, also while others read and
// change the guild. A result must never come from an index without the change.
func TestStateFirstLookupBuildsShortIndex(t *testing.T) {
	for range 50 {
		state := NewState()
		guild := &Guild{ID: "g1", Roles: []*Role{{ID: "r1", Color: 7}}, Channels: []*Channel{{ID: "c1", GuildID: "g1"}}}
		for i := range 20 {
			user := &User{ID: strconv.Itoa(i)}
			guild.Members = append(guild.Members, &Member{GuildID: "g1", User: user, Roles: []string{"r1"}})
			guild.Presences = append(guild.Presences, &Presence{User: user, Status: StatusOnline})
		}
		if err := state.GuildAdd(guild); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		for i := range 4 {
			wg.Go(func() {
				id := strconv.Itoa(i)
				if p, err := state.Presence("g1", id); err != nil || p.User.ID != id {
					t.Errorf("Presence(%s) = %+v, %v", id, p, err)
				}
				if color := state.UserColor(id, "c1"); color != 7 {
					t.Errorf("UserColor(%s) = %d, want 7", id, color)
				}
				id = strconv.Itoa(100 + i)
				if err := state.MemberAdd(&Member{GuildID: "g1", User: &User{ID: id}, Roles: []string{"r1"}}); err != nil {
					t.Error(err)
				}
				if err := state.PresenceAdd("g1", &Presence{User: &User{ID: id}, Status: StatusIdle}); err != nil {
					t.Error(err)
				}
				if p, err := state.Presence("g1", id); err != nil || p.Status != StatusIdle {
					t.Errorf("Presence(%s) = %+v, %v after PresenceAdd", id, p, err)
				}
				if color := state.UserColor(id, "c1"); color != 7 {
					t.Errorf("UserColor(%s) = %d after MemberAdd, want 7", id, color)
				}
			})
		}
		wg.Wait()
		gc, _ := state.lookupGuildLockFree("g1")
		if gc.members == nil || gc.membersDirty || gc.presences == nil || gc.presencesDirty {
			t.Fatal("lookups left a list without an index")
		}
	}
}

func TestStateVoiceStateBeforeUpdateAfterExternalLockMutation(t *testing.T) {
	state := NewState()
	session := &Session{StateEnabled: true, State: state}

	if err := state.GuildAdd(&Guild{
		ID:          "g1",
		VoiceStates: []*VoiceState{{GuildID: "g1", ChannelID: "chan-a", UserID: "u1"}},
	}); err != nil {
		t.Fatalf("GuildAdd: %v", err)
	}

	// Prime the lazy voiceStates index first.
	if err := state.OnInterface(session, &VoiceStateUpdate{
		VoiceState: &VoiceState{GuildID: "g1", ChannelID: "chan-a", UserID: "u1"},
	}); err != nil {
		t.Fatalf("VoiceStateUpdate prime: %v", err)
	}

	// External caller updates VoiceStates directly under State.Lock().
	state.Lock()
	state.Guilds[0].VoiceStates = []*VoiceState{{GuildID: "g1", ChannelID: "chan-b", UserID: "u1"}}
	state.Unlock()

	upd := &VoiceStateUpdate{
		VoiceState: &VoiceState{GuildID: "g1", ChannelID: "chan-c", UserID: "u1"},
	}
	if err := state.OnInterface(session, upd); err != nil {
		t.Fatalf("VoiceStateUpdate: %v", err)
	}
	if upd.BeforeUpdate == nil || upd.BeforeUpdate.ChannelID != "chan-b" {
		t.Fatalf("BeforeUpdate = %+v; want chan-b", upd.BeforeUpdate)
	}
}

func TestStateSwapRemoveAndCompactionWithMovedDuplicates(t *testing.T) {
	state := NewState()
	session := &Session{StateEnabled: true, State: state}

	chX := &Channel{ID: "cx", GuildID: "g1", Type: ChannelTypeGuildText, Name: "x"}
	chD1 := &Channel{ID: "cd", GuildID: "g1", Type: ChannelTypeGuildText, Name: "d1"}
	chD2 := &Channel{ID: "cd", GuildID: "g1", Type: ChannelTypeGuildText, Name: "d2"}
	thX := &Channel{ID: "tx", GuildID: "g1", Type: ChannelTypeGuildPublicThread, Name: "tx"}
	thD1 := &Channel{ID: "td", GuildID: "g1", Type: ChannelTypeGuildPublicThread, Name: "td1"}
	thD2 := &Channel{ID: "td", GuildID: "g1", Type: ChannelTypeGuildPublicThread, Name: "td2"}

	if err := state.GuildAdd(&Guild{
		ID: "g1",
		Members: []*Member{
			{GuildID: "g1", Nick: "x", User: &User{ID: "ux"}},
			{GuildID: "g1", Nick: "a1", User: &User{ID: "ua"}},
			{GuildID: "g1", Nick: "a2", User: &User{ID: "ua"}},
		},
		Presences: []*Presence{
			{User: &User{ID: "ux"}, Status: StatusOffline},
			{User: &User{ID: "ua"}, Status: StatusOnline},
			{User: &User{ID: "ua"}, Status: StatusIdle},
		},
		VoiceStates: []*VoiceState{
			{GuildID: "g1", ChannelID: "cx", UserID: "ux"},
			{GuildID: "g1", ChannelID: "c1", UserID: "ua"},
			{GuildID: "g1", ChannelID: "c2", UserID: "ua"},
		},
		Channels: []*Channel{chX, chD1, chD2},
		Threads:  []*Channel{thX, thD1, thD2},
	}); err != nil {
		t.Fatalf("GuildAdd: %v", err)
	}

	// Prime channelSlot and threadSlot indices.
	if err := state.ChannelAdd(&Channel{ID: "cx", GuildID: "g1", Type: ChannelTypeGuildText, Name: "x-primed"}); err != nil {
		t.Fatalf("ChannelAdd prime: %v", err)
	}
	if err := state.ChannelAdd(&Channel{ID: "tx", GuildID: "g1", Type: ChannelTypeGuildPublicThread, Name: "tx-primed"}); err != nil {
		t.Fatalf("ThreadAdd prime: %v", err)
	}

	// Removing ux swaps the tail duplicate of ua into slot 0.
	if err := state.MemberRemove(&Member{GuildID: "g1", User: &User{ID: "ux"}}); err != nil {
		t.Fatalf("MemberRemove ux: %v", err)
	}
	if err := state.PresenceRemove("g1", &Presence{User: &User{ID: "ux"}}); err != nil {
		t.Fatalf("PresenceRemove ux: %v", err)
	}
	if err := state.OnInterface(session, &VoiceStateUpdate{
		VoiceState: &VoiceState{GuildID: "g1", ChannelID: "", UserID: "ux"},
	}); err != nil {
		t.Fatalf("VoiceStateUpdate leave ux: %v", err)
	}

	// Indexed lookups must match post-State.Lock() fallback scans.
	mIndexed, err := state.Member("g1", "ua")
	if err != nil {
		t.Fatalf("Member ua indexed: %v", err)
	}
	pIndexed, err := state.Presence("g1", "ua")
	if err != nil {
		t.Fatalf("Presence ua indexed: %v", err)
	}
	vsIndexed, err := state.VoiceState("g1", "ua")
	if err != nil {
		t.Fatalf("VoiceState ua indexed: %v", err)
	}

	state.Lock()
	_ = len(state.Guilds)
	state.Unlock()

	mFallback, err := state.Member("g1", "ua")
	if err != nil || mFallback.Nick != mIndexed.Nick {
		t.Fatalf("Member ua mismatch: indexed=%+v fallback=%+v err=%v", mIndexed, mFallback, err)
	}
	pFallback, err := state.Presence("g1", "ua")
	if err != nil || pFallback.Status != pIndexed.Status {
		t.Fatalf("Presence ua mismatch: indexed=%+v fallback=%+v err=%v", pIndexed, pFallback, err)
	}
	vsFallback, err := state.VoiceState("g1", "ua")
	if err != nil || vsFallback.ChannelID != vsIndexed.ChannelID {
		t.Fatalf("VoiceState ua mismatch: indexed=%+v fallback=%+v err=%v", vsIndexed, vsFallback, err)
	}

	// Removing unrelated channel/thread must keep first occurrence of duplicate IDs.
	if err := state.ChannelRemove(&Channel{ID: "cx", GuildID: "g1", Type: ChannelTypeGuildText}); err != nil {
		t.Fatalf("ChannelRemove cx: %v", err)
	}
	if err := state.ChannelAdd(&Channel{ID: "cd", GuildID: "g1", Type: ChannelTypeGuildText, Name: "d-updated"}); err != nil {
		t.Fatalf("ChannelAdd cd: %v", err)
	}
	if err := state.ChannelRemove(&Channel{ID: "tx", GuildID: "g1", Type: ChannelTypeGuildPublicThread}); err != nil {
		t.Fatalf("ChannelRemove tx: %v", err)
	}
	if err := state.ChannelAdd(&Channel{ID: "td", GuildID: "g1", Type: ChannelTypeGuildPublicThread, Name: "td-updated"}); err != nil {
		t.Fatalf("ChannelAdd td: %v", err)
	}

	g, err := state.Guild("g1")
	if err != nil {
		t.Fatalf("Guild: %v", err)
	}
	if len(g.Channels) != 2 || g.Channels[0].Name != "d-updated" || g.Channels[1].Name != "d2" {
		t.Fatalf("unexpected Channels after compaction+update: [%+v, %+v]", g.Channels[0], g.Channels[1])
	}
	if len(g.Threads) != 2 || g.Threads[0].Name != "td-updated" || g.Threads[1].Name != "td2" {
		t.Fatalf("unexpected Threads after compaction+update: [%+v, %+v]", g.Threads[0], g.Threads[1])
	}
}

func TestStateIndexMatchesMap(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	var index stateIndex
	want := map[string]*stateNode{}
	for op := 0; op < 50000; op++ {
		// A small key space makes deletes, reinserts and replacements common.
		id := strconv.Itoa(rng.Intn(300))
		if rng.Intn(5) < 2 {
			index.delete(id)
			delete(want, id)
		} else {
			n := &stateNode{id: id}
			index.set(n)
			want[id] = n
		}
		id = strconv.Itoa(rng.Intn(300))
		if got := index.lookup(id); got != want[id] {
			t.Fatalf("op %d: lookup(%s) = %p, want %p", op, id, got, want[id])
		}
		if index.live != len(want) {
			t.Fatalf("op %d: live = %d, want %d", op, index.live, len(want))
		}
	}
	seen := 0
	for n := range index.all {
		if want[n.id] != n {
			t.Fatalf("all yielded %q, which is not current", n.id)
		}
		seen++
	}
	if seen != len(want) {
		t.Fatalf("all yielded %d nodes, want %d", seen, len(want))
	}
}

func TestStateIndexEmptyID(t *testing.T) {
	var index stateIndex
	index.set(&stateNode{id: "a"})
	index.delete("a")
	if n := index.lookup(""); n != nil {
		t.Fatal("lookup of an empty ID returned the deleted marker")
	}
	n := &stateNode{}
	index.set(n)
	if index.lookup("") != n {
		t.Fatal("lookup of a stored empty ID failed")
	}
}

// A lookup must never miss a key that stays present, return another key's
// node, or return a value older than one it could already have seen.
func TestStateIndexConcurrentLookups(t *testing.T) {
	var index stateIndex
	var floor atomic.Int64
	index.set(&stateNode{id: "kept", everyoneAllow: 0})

	stop := make(chan struct{})
	var wg sync.WaitGroup
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				oldest := floor.Load()
				n := index.lookup("kept")
				if n == nil || n.id != "kept" || n.everyoneAllow < oldest {
					t.Errorf("lookup returned %+v, want at least version %d", n, oldest)
					return
				}
				id := strconv.Itoa(i % 500)
				if n := index.lookup(id); n != nil && n.id != id {
					t.Errorf("lookup(%s) returned node %s", id, n.id)
					return
				}
			}
		}()
	}
	for v := int64(1); v < 20000; v++ {
		index.set(&stateNode{id: "kept", everyoneAllow: v})
		floor.Store(v)
		id := strconv.FormatInt(v%500, 10)
		if v%3 == 0 {
			index.delete(id)
		} else {
			index.set(&stateNode{id: id})
		}
	}
	close(stop)
	wg.Wait()
}

func indexTestState(t *testing.T) *State {
	t.Helper()
	state := NewState()
	if err := state.GuildAdd(&Guild{
		ID:       "g1",
		Roles:    []*Role{{ID: "g1", Permissions: PermissionViewChannel | PermissionSendMessages}},
		Members:  []*Member{{GuildID: "g1", User: &User{ID: "u1"}}},
		Channels: []*Channel{{ID: "with", GuildID: "g1"}, {ID: "without"}},
	}); err != nil {
		t.Fatal(err)
	}
	return state
}

func TestStateChannelWithoutGuildID(t *testing.T) {
	state := indexTestState(t)
	check := func(state *State, step string) {
		t.Helper()
		want := int64(PermissionViewChannel | PermissionSendMessages)
		got, err := state.UserChannelPermissions("u1", "without")
		if err != nil || got&want != want {
			t.Fatalf("%s: permissions = %d, %v, want at least %d", step, got, err, want)
		}
	}
	check(state, "GuildAdd")
	if err := state.onReady(&Session{StateEnabled: true}, &Ready{Guilds: []*Guild{{
		ID:       "g1",
		Roles:    []*Role{{ID: "g1", Permissions: PermissionViewChannel | PermissionSendMessages}},
		Members:  []*Member{{GuildID: "g1", User: &User{ID: "u1"}}},
		Channels: []*Channel{{ID: "without"}},
	}}}); err != nil {
		t.Fatal(err)
	}
	check(state, "READY")
	if _, err := state.Channel("with"); err == nil {
		t.Fatal("a channel missing from READY is still cached")
	}
	if err := state.GuildRemove(&Guild{ID: "g1"}); err != nil {
		t.Fatal(err)
	}
	if len(state.channelMap)+len(state.channelOwners)+state.chanIndex.live+state.guildIndex.live != 0 {
		t.Fatal("GuildRemove left entries behind")
	}
}

func TestStateLookupsWhileLocked(t *testing.T) {
	state := indexTestState(t)
	if _, err := state.UserChannelPermissions("u1", "with"); err != nil {
		t.Fatal(err)
	}
	state.Lock()
	channel, err := state.Channel("with")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := state.Channel("without"); err != nil {
		t.Fatal(err)
	}
	channel.PermissionOverwrites = []*PermissionOverwrite{{ID: "g1", Type: PermissionOverwriteTypeRole, Deny: PermissionSendMessages}}
	state.Unlock()
	got, err := state.UserChannelPermissions("u1", "with")
	if err != nil || got&PermissionSendMessages != 0 {
		t.Fatalf("permissions after State.Lock = %d, %v, want no PermissionSendMessages", got, err)
	}
}

// A caller of State.Lock may write any channel field, so the first lookup of a
// channel must not read them meanwhile. The race detector checks that.
func TestStateFirstChannelLookupDuringExternalWrites(t *testing.T) {
	state := indexTestState(t)
	channel := state.channelMap["with"]
	done := make(chan struct{})
	go func() {
		defer close(done)
		for state.externalWriteEpoch.Load() == 0 {
			runtime.Gosched()
		}
		for i := 0; i < 1000; i++ {
			if got, err := state.Channel("with"); err != nil || got != channel {
				t.Errorf("Channel = %p, %v, want %p", got, err, channel)
				return
			}
		}
		// This one waits for State.Unlock.
		if _, err := state.UserChannelPermissions("u1", "with"); err != nil {
			t.Error(err)
		}
	}()
	state.Lock()
	for i := 0; i < 1000; i++ {
		channel.GuildID = "elsewhere"
		runtime.Gosched()
	}
	time.Sleep(20 * time.Millisecond)
	channel.GuildID = "g1"
	state.Unlock()
	<-done
}

// A permission check during READY sees the channel and the guild from before,
// or both from after.
func TestStateReadyKeepsChannelsWithTheirGuild(t *testing.T) {
	const before, after, overwrite = PermissionViewChannel | PermissionAddReactions, PermissionViewChannel | PermissionCreateInstantInvite, PermissionManageChannels
	ready := func(perms int64, overwrites ...*PermissionOverwrite) *Ready {
		return &Ready{Guilds: []*Guild{{
			ID:       "g1",
			Roles:    []*Role{{ID: "g1", Permissions: perms}},
			Members:  []*Member{{GuildID: "g1", User: &User{ID: "u1"}}},
			Channels: []*Channel{{ID: "c1", GuildID: "g1", PermissionOverwrites: overwrites}},
		}}}
	}
	state, session := NewState(), &Session{StateEnabled: true}
	stop := make(chan struct{})
	var readers sync.WaitGroup
	for i := 0; i < 4; i++ {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				got, err := state.UserChannelPermissions("u1", "c1")
				if err != nil {
					continue // The guild was just replaced.
				}
				if got &= before | after | overwrite; got != before|overwrite && got != after {
					t.Errorf("permissions = %d mix two READY events", got)
					return
				}
			}
		}()
	}
	for i := 0; i < 3000 && !t.Failed(); i++ {
		for _, r := range []*Ready{ready(before, &PermissionOverwrite{ID: "g1", Allow: overwrite}), ready(after)} {
			if err := state.onReady(session, r); err != nil {
				t.Error(err)
			}
		}
	}
	close(stop)
	readers.Wait()
}
