package discordgo

import (
	"errors"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestStateContentionRaceAndSnapshotImmutability(t *testing.T) {
	state := NewState()
	session := &Session{StateEnabled: true, State: state}
	state.User = &User{ID: "bot-user"}

	// Mix small guilds (< deferSliceThreshold) and large guilds (>= deferSliceThreshold)
	// so both the direct published path and deferred guildView path are exercised.
	guildSizes := []int{64, 64, 320, 320}
	guildIDs := make([]string, len(guildSizes))
	chanIDs := make([]string, len(guildSizes))
	complexChanIDs := make([]string, len(guildSizes))
	userIDs := make([][]string, len(guildSizes))

	for gi, sz := range guildSizes {
		gid := "g-" + strconv.Itoa(gi)
		guildIDs[gi] = gid
		role1 := &Role{ID: gid, Name: "@everyone", Permissions: PermissionViewChannel | PermissionSendMessages}
		role2 := &Role{ID: "r-" + strconv.Itoa(gi) + "-1", Name: "member", Permissions: PermissionReadMessageHistory, Color: 0x112233}
		role3 := &Role{ID: "r-" + strconv.Itoa(gi) + "-2", Name: "mod", Permissions: PermissionManageMessages, Color: 0x445566}

		simpleCh := &Channel{
			ID:      "c-" + strconv.Itoa(gi) + "-simple",
			GuildID: gid,
			Type:    ChannelTypeGuildText,
			PermissionOverwrites: []*PermissionOverwrite{
				{ID: gid, Type: PermissionOverwriteTypeRole, Allow: PermissionViewChannel},
			},
		}
		complexCh := &Channel{
			ID:      "c-" + strconv.Itoa(gi) + "-complex",
			GuildID: gid,
			Type:    ChannelTypeGuildText,
			PermissionOverwrites: []*PermissionOverwrite{
				{ID: gid, Type: PermissionOverwriteTypeRole, Allow: PermissionViewChannel},
				{ID: role3.ID, Type: PermissionOverwriteTypeRole, Allow: PermissionManageMessages},
			},
		}
		chanIDs[gi] = simpleCh.ID
		complexChanIDs[gi] = complexCh.ID

		members := make([]*Member, sz)
		presences := make([]*Presence, sz)
		uids := make([]string, sz)
		for i := 0; i < sz; i++ {
			uid := "u-" + strconv.Itoa(gi) + "-" + strconv.Itoa(i)
			uids[i] = uid
			var roles []string
			switch i % 3 {
			case 0:
				roles = []string{role2.ID}
			case 1:
				roles = []string{role2.ID, role3.ID}
			}
			members[i] = &Member{
				GuildID: gid,
				Nick:    "init-" + strconv.Itoa(i),
				Roles:   roles,
				User:    &User{ID: uid, Username: uid},
			}
			presences[i] = &Presence{
				User:   &User{ID: uid},
				Status: StatusOnline,
			}
		}
		userIDs[gi] = uids

		if err := state.GuildAdd(&Guild{
			ID:          gid,
			Name:        "guild-" + strconv.Itoa(gi),
			OwnerID:     uids[0],
			MemberCount: sz,
			Roles:       []*Role{role1, role2, role3},
			Channels:    []*Channel{simpleCh, complexCh},
			Members:     members,
			Presences:   presences,
			Emojis:      []*Emoji{{ID: "e-" + strconv.Itoa(gi), Name: "ok"}},
			VoiceStates: []*VoiceState{{GuildID: gid, ChannelID: simpleCh.ID, UserID: uids[0]}},
		}); err != nil {
			t.Fatalf("GuildAdd(%s): %v", gid, err)
		}
	}

	// Capture initial snapshots before concurrent mutations begin.
	type snapCheck struct {
		guild       *Guild
		memberLen   int
		firstMember *Member
		slot8Member *Member
		presenceLen int
		firstPres   *Presence
		slot8Pres   *Presence
		firstNick   string
		slot8Nick   string
		firstStatus Status
		slot8Status Status
	}
	var snapMu sync.Mutex
	var snapshots []snapCheck
	recordSnap := func(g *Guild) {
		if g == nil || len(g.Members) <= 8 || len(g.Presences) <= 8 {
			return
		}
		snapMu.Lock()
		if len(snapshots) < 512 {
			snapshots = append(snapshots, snapCheck{
				guild:       g,
				memberLen:   len(g.Members),
				firstMember: g.Members[0],
				slot8Member: g.Members[8],
				presenceLen: len(g.Presences),
				firstPres:   g.Presences[0],
				slot8Pres:   g.Presences[8],
				firstNick:   g.Members[0].Nick,
				slot8Nick:   g.Members[8].Nick,
				firstStatus: g.Presences[0].Status,
				slot8Status: g.Presences[8].Status,
			})
		}
		snapMu.Unlock()
	}

	var stop atomic.Bool
	var wg sync.WaitGroup

	// 16 concurrent API readers hitting every read method.
	for r := 0; r < 16; r++ {
		rid := r
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; !stop.Load(); i++ {
				gi := (rid + i) % len(guildIDs)
				gid := guildIDs[gi]
				uid := userIDs[gi][(rid*7+i)%len(userIDs[gi])]
				cid := chanIDs[gi]
				if i&1 == 1 {
					cid = complexChanIDs[gi]
				}
				if g, err := state.Guild(gid); err == nil {
					if i%31 == 0 {
						recordSnap(g)
					}
					_ = len(g.Members)
					_ = len(g.Presences)
				}
				if m, err := state.Member(gid, uid); err == nil {
					_ = m.Nick
				}
				if ch, err := state.Channel(cid); err == nil {
					_ = ch.ID
				}
				_, _ = state.UserChannelPermissions(uid, cid)
				_, _ = state.Presence(gid, uid)
				_, _ = state.Role(gid, "r-"+strconv.Itoa(gi)+"-1")
				_, _ = state.Emoji(gid, "e-"+strconv.Itoa(gi))
				_, _ = state.VoiceState(gid, userIDs[gi][0])
				_ = state.UserColor(uid, cid)
				_, _ = state.MessagePermissions(&Message{
					ChannelID: cid,
					Author:    &User{ID: uid},
					Member:    &Member{Roles: []string{"r-" + strconv.Itoa(gi) + "-1"}},
				})
				_ = state.MessageColor(&Message{
					ChannelID: cid,
					Member:    &Member{Roles: []string{"r-" + strconv.Itoa(gi) + "-1"}},
				})
			}
		}()
	}

	// External State.RLock / TryRLock / RLocker callers iterating State.Guilds
	// AND invoking State API methods inside State.RLock (must not deadlock).
	for r := 0; r < 4; r++ {
		rid := r
		wg.Add(1)
		go func() {
			defer wg.Done()
			locker := state.RLocker()
			for i := 0; !stop.Load(); i++ {
				switch (rid + i) % 3 {
				case 0:
					state.RLock()
				case 1:
					if !state.TryRLock() {
						continue
					}
				default:
					locker.Lock()
				}
				for _, g := range state.Guilds {
					if g == nil {
						continue
					}
					_ = len(g.Members)
					_ = len(g.Presences)
					if i%17 == 0 {
						recordSnap(g)
					}
				}
				gid := guildIDs[i%len(guildIDs)]
				uid := userIDs[i%len(guildIDs)][0]
				_, _ = state.Guild(gid)
				_, _ = state.Member(gid, uid)
				_, _ = state.Channel(chanIDs[i%len(guildIDs)])
				_, _ = state.UserChannelPermissions(uid, chanIDs[i%len(guildIDs)])
				if (rid+i)%3 == 2 {
					locker.Unlock()
				} else {
					state.RUnlock()
				}
			}
		}()
	}

	// Periodic external State.Lock / TryLock caller.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; !stop.Load(); i++ {
			if i%2 == 0 {
				state.Lock()
			} else if !state.TryLock() {
				continue
			}
			for _, g := range state.Guilds {
				if g != nil {
					_ = g.MemberCount
				}
			}
			state.Unlock()
			time.Sleep(2 * time.Millisecond)
		}
	}()

	// Event writers hammering member, presence, role, voice, and channel events.
	wg.Add(1)
	go func() {
		defer wg.Done()
		statuses := []Status{StatusOnline, StatusIdle, StatusDoNotDisturb}
		for i := 0; !stop.Load(); i++ {
			gi := i % len(guildIDs)
			gid := guildIDs[gi]
			uid := userIDs[gi][i%len(userIDs[gi])]
			switch i % 6 {
			case 0, 1:
				_ = state.OnInterface(session, &PresenceUpdate{
					GuildID: gid,
					Presence: Presence{
						User:   &User{ID: uid},
						Status: statuses[i%len(statuses)],
					},
				})
			case 2, 3:
				_ = state.OnInterface(session, &GuildMemberUpdate{
					Member: &Member{
						GuildID: gid,
						Nick:    "upd-" + strconv.Itoa(i),
						Roles:   []string{"r-" + strconv.Itoa(gi) + "-1"},
						User:    &User{ID: uid, Username: uid},
					},
				})
			case 4:
				tmpUID := "tmp-" + strconv.Itoa(gi) + "-" + strconv.Itoa(i)
				_ = state.OnInterface(session, &GuildMemberAdd{
					Member: &Member{
						GuildID: gid,
						Nick:    "tmp",
						Roles:   []string{"r-" + strconv.Itoa(gi) + "-1"},
						User:    &User{ID: tmpUID, Username: tmpUID},
					},
				})
				_ = state.OnInterface(session, &GuildMemberRemove{
					Member: &Member{
						GuildID: gid,
						User:    &User{ID: tmpUID, Username: tmpUID},
					},
				})
			case 5:
				_ = state.OnInterface(session, &GuildRoleUpdate{
					GuildRole: &GuildRole{
						GuildID: gid,
						Role: &Role{
							ID:          "r-" + strconv.Itoa(gi) + "-1",
							Name:        "member",
							Permissions: PermissionReadMessageHistory | PermissionSendMessages,
							Color:       0x112233 + (i & 7),
						},
					},
				})
			}
		}
	}()

	time.Sleep(350 * time.Millisecond)
	stop.Store(true)
	wg.Wait()

	// Verify every recorded snapshot remained completely immutable.
	for i, sc := range snapshots {
		if len(sc.guild.Members) != sc.memberLen {
			t.Fatalf("snapshot %d Members len mutated: got %d, want %d", i, len(sc.guild.Members), sc.memberLen)
		}
		if sc.guild.Members[0] != sc.firstMember || sc.guild.Members[0].Nick != sc.firstNick {
			t.Fatalf("snapshot %d Members[0] mutated", i)
		}
		if sc.guild.Members[8] != sc.slot8Member || sc.guild.Members[8].Nick != sc.slot8Nick {
			t.Fatalf("snapshot %d Members[8] mutated", i)
		}
		if len(sc.guild.Presences) != sc.presenceLen {
			t.Fatalf("snapshot %d Presences len mutated: got %d, want %d", i, len(sc.guild.Presences), sc.presenceLen)
		}
		if sc.guild.Presences[0] != sc.firstPres || sc.guild.Presences[0].Status != sc.firstStatus {
			t.Fatalf("snapshot %d Presences[0] mutated", i)
		}
		if sc.guild.Presences[8] != sc.slot8Pres || sc.guild.Presences[8].Status != sc.slot8Status {
			t.Fatalf("snapshot %d Presences[8] mutated", i)
		}
	}
}

func TestStateDeferredPatchCoalescingAndSync(t *testing.T) {
	state := NewState()
	session := &Session{StateEnabled: true, State: state}

	const n = deferSliceThreshold + 64
	members := make([]*Member, n)
	presences := make([]*Presence, n)
	for i := 0; i < n; i++ {
		uid := "u-" + strconv.Itoa(i)
		members[i] = &Member{GuildID: "g1", Nick: "orig-" + strconv.Itoa(i), User: &User{ID: uid, Username: uid}}
		presences[i] = &Presence{User: &User{ID: uid}, Status: StatusOnline}
	}
	if err := state.GuildAdd(&Guild{
		ID:          "g1",
		MemberCount: n,
		Members:     members,
		Presences:   presences,
	}); err != nil {
		t.Fatal(err)
	}

	// Publish initial snapshot via State.Guild().
	snap0, err := state.Guild("g1")
	if err != nil {
		t.Fatal(err)
	}
	origMember0 := snap0.Members[0]
	origPres0 := snap0.Presences[0]

	// Apply more than maxPendingSlicePatches updates without reading State.Guild()
	// to exercise both deferred queueing and cap-triggered flush.
	total := maxPendingSlicePatches + 25
	for i := 0; i < total; i++ {
		idx := i % 10
		uid := "u-" + strconv.Itoa(idx)
		if err := state.OnInterface(session, &GuildMemberUpdate{
			Member: &Member{
				GuildID: "g1",
				Nick:    "v-" + strconv.Itoa(i),
				User:    &User{ID: uid, Username: uid},
			},
		}); err != nil {
			t.Fatalf("MemberUpdate %d: %v", i, err)
		}
		if err := state.OnInterface(session, &PresenceUpdate{
			GuildID: "g1",
			Presence: Presence{
				User:   &User{ID: uid},
				Status: StatusIdle,
			},
		}); err != nil {
			t.Fatalf("PresenceUpdate %d: %v", i, err)
		}
	}

	// Original snapshot must remain untouched.
	if snap0.Members[0] != origMember0 || snap0.Members[0].Nick != "orig-0" {
		t.Fatalf("snap0.Members[0] mutated: %+v", snap0.Members[0])
	}
	if snap0.Presences[0] != origPres0 || snap0.Presences[0].Status != StatusOnline {
		t.Fatalf("snap0.Presences[0] mutated: %+v", snap0.Presences[0])
	}

	// State.Guild() must see the final values.
	snap1, err := state.Guild("g1")
	if err != nil {
		t.Fatal(err)
	}
	lastFor0 := ((total - 1) / 10) * 10
	wantNick0 := "v-" + strconv.Itoa(lastFor0)
	if snap1.Members[0].Nick != wantNick0 {
		t.Fatalf("snap1.Members[0].Nick = %q, want %q", snap1.Members[0].Nick, wantNick0)
	}
	if snap1.Presences[0].Status != StatusIdle {
		t.Fatalf("snap1.Presences[0].Status = %q, want %q", snap1.Presences[0].Status, StatusIdle)
	}

	// Apply one more deferred update, then verify State.RLock() flushes State.Guilds[0].
	if err := state.OnInterface(session, &GuildMemberUpdate{
		Member: &Member{GuildID: "g1", Nick: "after-rlock", User: &User{ID: "u-0", Username: "u-0"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := state.OnInterface(session, &PresenceUpdate{
		GuildID:  "g1",
		Presence: Presence{User: &User{ID: "u-0"}, Status: StatusDoNotDisturb},
	}); err != nil {
		t.Fatal(err)
	}

	state.RLock()
	if len(state.Guilds) != 1 || state.Guilds[0].Members[0].Nick != "after-rlock" || state.Guilds[0].Presences[0].Status != StatusDoNotDisturb {
		state.RUnlock()
		t.Fatalf("State.RLock did not flush deferred patches onto State.Guilds[0]")
	}
	state.RUnlock()

	// Previous snap1 must still be immutable.
	if snap1.Members[0].Nick != wantNick0 || snap1.Presences[0].Status != StatusIdle {
		t.Fatalf("snap1 mutated after RLock flush")
	}

	// One more deferred update followed by GuildDelete{Unavailable: true} must capture BeforeDelete accurately.
	if err := state.OnInterface(session, &GuildMemberUpdate{
		Member: &Member{GuildID: "g1", Nick: "before-unavail", User: &User{ID: "u-0", Username: "u-0"}},
	}); err != nil {
		t.Fatal(err)
	}
	ev := &GuildDelete{Guild: &Guild{ID: "g1", Unavailable: true}}
	if err := state.OnInterface(session, ev); err != nil {
		t.Fatal(err)
	}
	if ev.BeforeDelete == nil || ev.BeforeDelete.Members[0].Nick != "before-unavail" {
		t.Fatalf("GuildDelete.BeforeDelete missed deferred member update: %+v", ev.BeforeDelete)
	}
}

func TestStateMemberReadViewCompactionAndBloom(t *testing.T) {
	state := NewState()
	session := &Session{StateEnabled: true, State: state}

	const n = 1100
	members := make([]*Member, n)
	for i := 0; i < n; i++ {
		uid := "m-" + strconv.Itoa(i)
		members[i] = &Member{GuildID: "g1", Nick: "init", User: &User{ID: uid, Username: uid}}
	}
	if err := state.GuildAdd(&Guild{
		ID:          "g1",
		MemberCount: n,
		Members:     members,
	}); err != nil {
		t.Fatal(err)
	}

	// Publish memberReadView via State.Member.
	if m, err := state.Member("g1", "m-0"); err != nil || m.Nick != "init" {
		t.Fatalf("initial Member lookup failed: %+v, %v", m, err)
	}

	// Mutate all 1100 distinct members to trigger deltaMembers >= 1024 && >= len(Members) compaction.
	for i := 0; i < n; i++ {
		uid := "m-" + strconv.Itoa(i)
		if err := state.OnInterface(session, &GuildMemberUpdate{
			Member: &Member{GuildID: "g1", Nick: "compacted-" + strconv.Itoa(i), User: &User{ID: uid, Username: uid}},
		}); err != nil {
			t.Fatalf("update %d: %v", i, err)
		}
	}

	// Remove one member and verify sentinel + lookup.
	if err := state.OnInterface(session, &GuildMemberRemove{
		Member: &Member{GuildID: "g1", User: &User{ID: "m-500", Username: "m-500"}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := state.Member("g1", "m-500"); !errors.Is(err, ErrStateNotFound) {
		t.Fatalf("removed member lookup = %v, want ErrStateNotFound", err)
	}
	for _, i := range []int{0, 1, 499, 501, n - 1} {
		uid := "m-" + strconv.Itoa(i)
		m, err := state.Member("g1", uid)
		if err != nil || m.Nick != "compacted-"+strconv.Itoa(i) {
			t.Fatalf("Member(%s) = %+v, %v; want nick compacted-%d", uid, m, err, i)
		}
	}
}

func TestStatePermissionFastPathParity(t *testing.T) {
	now := time.Now()
	future := now.Add(time.Hour)
	past := now.Add(-time.Hour)

	for _, roleCount := range []int{4, 24} { // exercise both rolesSlice and rolesMap paths
		t.Run("roles="+strconv.Itoa(roleCount), func(t *testing.T) {
			state := NewState()
			state.User = &User{ID: "bot"}

			roles := make([]*Role, roleCount)
			roles[0] = &Role{ID: "g1", Name: "@everyone", Permissions: PermissionViewChannel | PermissionSendMessages}
			roles[1] = &Role{ID: "r1", Name: "r1", Permissions: PermissionReadMessageHistory | PermissionEmbedLinks}
			roles[2] = &Role{ID: "r2", Name: "r2", Permissions: PermissionManageMessages}
			roles[3] = &Role{ID: "r-admin", Name: "admin", Permissions: PermissionAdministrator}
			for i := 4; i < roleCount; i++ {
				roles[i] = &Role{ID: "rx-" + strconv.Itoa(i), Permissions: PermissionAddReactions}
			}

			chSimple := &Channel{
				ID:      "ch-simple",
				GuildID: "g1",
				Type:    ChannelTypeGuildText,
				PermissionOverwrites: []*PermissionOverwrite{
					{ID: "g1", Type: PermissionOverwriteTypeRole, Deny: PermissionSendMessages, Allow: PermissionAddReactions},
				},
			}
			chComplex := &Channel{
				ID:      "ch-complex",
				GuildID: "g1",
				Type:    ChannelTypeGuildText,
				PermissionOverwrites: []*PermissionOverwrite{
					{ID: "g1", Type: PermissionOverwriteTypeRole, Deny: PermissionSendMessages},
					{ID: "r1", Type: PermissionOverwriteTypeRole, Allow: PermissionSendMessages},
					{ID: "u-mem-ow", Type: PermissionOverwriteTypeMember, Deny: PermissionEmbedLinks, Allow: PermissionAttachFiles},
				},
			}
			chVoice := &Channel{
				ID:      "ch-voice",
				GuildID: "g1",
				Type:    ChannelTypeGuildVoice,
			}
			chThread := &Channel{
				ID:       "ch-thread",
				GuildID:  "g1",
				ParentID: "ch-complex",
				Type:     ChannelTypeGuildPublicThread,
			}
			chObf := &Channel{
				ID:      "ch-obf",
				GuildID: "g1",
				Type:    ChannelTypeGuildText,
				Flags:   ChannelFlagObfuscated,
			}

			members := []*Member{
				{GuildID: "g1", User: &User{ID: "owner"}},
				{GuildID: "g1", User: &User{ID: "bot"}, Roles: []string{"r1"}},
				{GuildID: "g1", User: &User{ID: "u-0role"}},
				{GuildID: "g1", User: &User{ID: "u-1role"}, Roles: []string{"r1"}},
				{GuildID: "g1", User: &User{ID: "u-2role"}, Roles: []string{"r1", "r2"}},
				{GuildID: "g1", User: &User{ID: "u-admin"}, Roles: []string{"r-admin"}},
				{GuildID: "g1", User: &User{ID: "u-mem-ow"}, Roles: []string{"r1"}},
				{GuildID: "g1", User: &User{ID: "u-timeout"}, Roles: []string{"r1"}, CommunicationDisabledUntil: &future},
				{GuildID: "g1", User: &User{ID: "u-expired"}, Roles: []string{"r1"}, CommunicationDisabledUntil: &past},
			}

			guild := &Guild{
				ID:       "g1",
				OwnerID:  "owner",
				Roles:    roles,
				Channels: []*Channel{chSimple, chComplex, chVoice, chObf},
				Threads:  []*Channel{chThread},
				Members:  members,
			}
			if err := state.GuildAdd(guild); err != nil {
				t.Fatal(err)
			}

			channels := []*Channel{chSimple, chComplex, chVoice, chThread, chObf}
			for _, ch := range channels {
				parent := ch
				isThread := ch.IsThread()
				if isThread {
					parent = chComplex
				}
				for _, m := range members {
					got, err := state.UserChannelPermissions(m.User.ID, ch.ID)
					want := memberPermissions(guild, parent, m.User.ID, m.Roles)
					wantObf := parent.Flags&ChannelFlagObfuscated != 0 && obfuscatedPermissionsUnknown(parent, want, m.User.ID, "bot")
					if wantObf {
						if !errors.Is(err, ErrChannelObfuscated) {
							t.Fatalf("UserChannelPermissions(%s, %s) err = %v, want ErrChannelObfuscated", m.User.ID, ch.ID, err)
						}
						continue
					}
					if err != nil {
						t.Fatalf("UserChannelPermissions(%s, %s) unexpected err: %v", m.User.ID, ch.ID, err)
					}
					want = finalizeChannelPermissions(want, m, parent.Type, isThread)
					if got != want {
						t.Fatalf("UserChannelPermissions(%s, %s) = %#x, want %#x", m.User.ID, ch.ID, got, want)
					}

					gotMsg, err := state.MessagePermissions(&Message{ChannelID: ch.ID, Author: m.User, Member: m})
					if err != nil || gotMsg != want {
						t.Fatalf("MessagePermissions(%s, %s) = (%#x, %v), want (%#x, nil)", m.User.ID, ch.ID, gotMsg, err, want)
					}
				}
			}

			// Verify external State.Lock() direct mutation invalidates cached permSnap, memberView, and chanEntry metadata.
			state.Lock()
			state.Guilds[0].Channels[0].PermissionOverwrites = []*PermissionOverwrite{
				{ID: "g1", Type: PermissionOverwriteTypeRole, Allow: PermissionManageChannels},
			}
			state.Guilds[0].Members[3].Roles = []string{"r2"}
			state.Guilds[0].Roles[2].Permissions |= PermissionKickMembers
			state.Unlock()

			got, err := state.UserChannelPermissions("u-1role", "ch-simple")
			if err != nil {
				t.Fatalf("after Lock mutation: %v", err)
			}
			if got&PermissionManageChannels == 0 || got&PermissionKickMembers == 0 {
				t.Fatalf("after Lock mutation got perms %#x, missing updated channel/role/member perms", got)
			}
		})
	}
}

func TestStateStructuralChurnRace(t *testing.T) {
	state := NewState()
	session := &Session{StateEnabled: true, State: state}

	makeGuild := func(id string) *Guild {
		return &Guild{
			ID:      id,
			OwnerID: "owner-" + id,
			Roles: []*Role{
				{ID: id, Permissions: PermissionViewChannel | PermissionSendMessages},
				{ID: "r-" + id, Permissions: PermissionReadMessageHistory},
			},
			Channels: []*Channel{
				{ID: "c-" + id, GuildID: id, Type: ChannelTypeGuildText},
			},
			Threads: []*Channel{
				{ID: "t-" + id, GuildID: id, ParentID: "c-" + id, Type: ChannelTypeGuildPublicThread, ThreadMetadata: &ThreadMetadata{}},
			},
			Members: []*Member{
				{GuildID: id, User: &User{ID: "u-" + id, Username: "u"}, Roles: []string{"r-" + id}},
			},
			Presences: []*Presence{
				{User: &User{ID: "u-" + id}, Status: StatusOnline},
			},
		}
	}

	var stop atomic.Bool
	var wg sync.WaitGroup

	// Concurrent readers hitting guilds and channels that are continuously added, updated, and removed.
	for r := 0; r < 8; r++ {
		rid := r
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; !stop.Load(); i++ {
				id := "churn-" + strconv.Itoa((rid+i)%6)
				_, _ = state.Guild(id)
				_, _ = state.Member(id, "u-"+id)
				_, _ = state.Channel("c-" + id)
				_, _ = state.Channel("t-" + id)
				_, _ = state.UserChannelPermissions("u-"+id, "c-"+id)
				_, _ = state.UserChannelPermissions("u-"+id, "t-"+id)
				_, _ = state.Presence(id, "u-"+id)
				if i%10 == 0 {
					state.RLock()
					for _, g := range state.Guilds {
						if g != nil {
							_ = g.ID
						}
					}
					state.RUnlock()
				}
			}
		}()
	}

	// Structural writer cycling GuildAdd, ChannelAdd, ChannelRemove, ThreadListSync, GuildRemove, and onReady.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; !stop.Load(); i++ {
			id := "churn-" + strconv.Itoa(i%6)
			_ = state.GuildAdd(makeGuild(id))
			_ = state.ChannelAdd(&Channel{ID: "cx-" + id, GuildID: id, Type: ChannelTypeGuildText})
			_ = state.ThreadListSync(&ThreadListSync{
				GuildID: id,
				Threads: []*Channel{
					{ID: "t-" + id, GuildID: id, ParentID: "c-" + id, Type: ChannelTypeGuildPublicThread, ThreadMetadata: &ThreadMetadata{}},
				},
			})
			_ = state.ChannelRemove(&Channel{ID: "cx-" + id, GuildID: id})
			if i%5 == 0 {
				_ = state.GuildRemove(&Guild{ID: id})
			}
			if i%23 == 0 {
				_ = state.onReady(session, &Ready{
					User:   &User{ID: "bot"},
					Guilds: []*Guild{makeGuild("churn-0"), makeGuild("churn-1")},
				})
			}
		}
	}()

	time.Sleep(250 * time.Millisecond)
	stop.Store(true)
	wg.Wait()

	// Verify state remains consistent and queryable after heavy structural churn.
	if err := state.GuildAdd(makeGuild("post-churn")); err != nil {
		t.Fatalf("post-churn GuildAdd: %v", err)
	}
	if _, err := state.Guild("post-churn"); err != nil {
		t.Fatalf("post-churn Guild: %v", err)
	}
	if perms, err := state.UserChannelPermissions("u-post-churn", "c-post-churn"); err != nil || perms&PermissionReadMessageHistory == 0 {
		t.Fatalf("post-churn UserChannelPermissions = (%#x, %v)", perms, err)
	}
}

func TestStateGuildMemberAddTrackMembersDisabledNilUser(t *testing.T) {
	state := NewState()
	state.TrackMembers = false
	session := &Session{StateEnabled: true, State: state}

	if err := state.GuildAdd(&Guild{ID: "g1", MemberCount: 5}); err != nil {
		t.Fatal(err)
	}
	if err := state.OnInterface(session, &GuildMemberAdd{
		Member: &Member{GuildID: "g1", User: nil},
	}); err != nil {
		t.Fatalf("GuildMemberAdd with TrackMembers=false and nil User failed: %v", err)
	}
	g, err := state.Guild("g1")
	if err != nil {
		t.Fatal(err)
	}
	if g.MemberCount != 6 {
		t.Fatalf("MemberCount = %d, want 6", g.MemberCount)
	}
}

func TestStateThreadListSyncFinalizesMemberBeforePublish(t *testing.T) {
	state := NewState()
	if err := state.GuildAdd(&Guild{ID: "g1"}); err != nil {
		t.Fatal(err)
	}

	var stop atomic.Bool
	var nilMember atomic.Int64
	var wg sync.WaitGroup
	t.Cleanup(func() {
		stop.Store(true)
		wg.Wait()
	})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for !stop.Load() {
			if ch, err := state.Channel("t1"); err == nil {
				if ch.Member == nil {
					nilMember.Add(1)
				} else {
					_ = ch.Member.Flags
				}
			}
		}
	}()

	for i := 0; i < 200; i++ {
		if err := state.ThreadListSync(&ThreadListSync{
			GuildID: "g1",
			Threads: []*Channel{{ID: "t1", GuildID: "g1", Type: ChannelTypeGuildPublicThread, ThreadMetadata: &ThreadMetadata{}}},
			Members: []*ThreadMember{{ID: "t1", UserID: "bot", Flags: i}},
		}); err != nil {
			t.Fatalf("ThreadListSync %d: %v", i, err)
		}
	}
	stop.Store(true)
	wg.Wait()
	if got := nilMember.Load(); got != 0 {
		t.Fatalf("Channel(t1) observed %d published threads with nil Member", got)
	}

	ch, err := state.Channel("t1")
	if err != nil || ch.Member == nil || ch.Member.Flags != 199 {
		t.Fatalf("final thread channel = %+v, err=%v", ch, err)
	}
}

func TestStateGuildAddRetainsChannelsWithoutTransientGap(t *testing.T) {
	state := NewState()
	makeG := func(name string) *Guild {
		return &Guild{
			ID:       "g1",
			Name:     name,
			Channels: []*Channel{{ID: "c-retained", GuildID: "g1", Name: name, Type: ChannelTypeGuildText}},
			Threads:  []*Channel{{ID: "t-retained", GuildID: "g1", ParentID: "c-retained", Name: name, Type: ChannelTypeGuildPublicThread}},
		}
	}
	if err := state.GuildAdd(makeG("v0")); err != nil {
		t.Fatal(err)
	}

	var stop atomic.Bool
	var missed atomic.Int64
	var wg sync.WaitGroup
	t.Cleanup(func() {
		stop.Store(true)
		wg.Wait()
	})
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stop.Load() {
				if _, err := state.Channel("c-retained"); err != nil {
					missed.Add(1)
				}
				if _, err := state.Channel("t-retained"); err != nil {
					missed.Add(1)
				}
			}
		}()
	}

	for i := 1; i <= 200; i++ {
		if err := state.GuildAdd(makeG("v" + strconv.Itoa(i))); err != nil {
			t.Fatal(err)
		}
	}
	stop.Store(true)
	wg.Wait()
	if got := missed.Load(); got != 0 {
		t.Fatalf("concurrent Channel() observed %d transient misses during GuildAdd refresh", got)
	}
}

func TestStatePublishMemberViewPreservesPresenceIndex(t *testing.T) {
	state := NewState()
	const n = deferSliceThreshold + 16
	members := make([]*Member, n)
	presences := make([]*Presence, n)
	for i := 0; i < n; i++ {
		uid := "u-" + strconv.Itoa(i)
		members[i] = &Member{GuildID: "g1", User: &User{ID: uid, Username: uid}}
		presences[i] = &Presence{User: &User{ID: uid}, Status: StatusOnline}
	}
	if err := state.GuildAdd(&Guild{
		ID:        "g1",
		Members:   members,
		Presences: presences,
	}); err != nil {
		t.Fatal(err)
	}

	// Simulate external State.Lock/Unlock which advances externalWriteEpoch and invalidates indices.
	state.Lock()
	state.Guilds[0].MemberCount = n
	state.Unlock()

	// Publish guild snapshot so PresenceAdd takes the deferred-patch path after rebuilding presences.
	if _, err := state.Guild("g1"); err != nil {
		t.Fatal(err)
	}
	if err := state.PresenceAdd("g1", &Presence{User: &User{ID: "u-0"}, Status: StatusIdle}); err != nil {
		t.Fatal(err)
	}

	// Now Member() publishes memberView while membersDirty is true (writeEpoch already matches).
	// It must NOT invalidate the presence index or lose the deferred idle update.
	if _, err := state.Member("g1", "u-0"); err != nil {
		t.Fatal(err)
	}
	p, err := state.Presence("g1", "u-0")
	if err != nil {
		t.Fatal(err)
	}
	if p.Status != StatusIdle {
		t.Fatalf("Presence(g1, u-0).Status = %q, want %q", p.Status, StatusIdle)
	}
}

func TestStateOnReadyRetainsSharedGuildWithoutEmptyGap(t *testing.T) {
	state := NewState()
	session := &Session{StateEnabled: true, State: state}
	makeReady := func(extra string) *Ready {
		guilds := []*Guild{
			{
				ID:       "g-shared",
				Channels: []*Channel{{ID: "c-shared", GuildID: "g-shared", Type: ChannelTypeGuildText}},
			},
		}
		if extra != "" {
			guilds = append(guilds, &Guild{
				ID:       extra,
				Channels: []*Channel{{ID: "c-" + extra, GuildID: extra, Type: ChannelTypeGuildText}},
			})
		}
		return &Ready{User: &User{ID: "bot"}, Guilds: guilds}
	}
	if err := state.onReady(session, makeReady("g-old")); err != nil {
		t.Fatal(err)
	}

	var stop atomic.Bool
	var missed atomic.Int64
	var wg sync.WaitGroup
	t.Cleanup(func() {
		stop.Store(true)
		wg.Wait()
	})
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stop.Load() {
				if _, err := state.Guild("g-shared"); err != nil {
					missed.Add(1)
				}
				if _, err := state.Channel("c-shared"); err != nil {
					missed.Add(1)
				}
			}
		}()
	}

	for i := 0; i < 100; i++ {
		if err := state.onReady(session, makeReady("g-"+strconv.Itoa(i))); err != nil {
			t.Fatal(err)
		}
	}
	stop.Store(true)
	wg.Wait()

	if got := missed.Load(); got != 0 {
		t.Fatalf("concurrent lookups observed %d transient misses for shared guild/channel during onReady", got)
	}
	if _, err := state.Guild("g-old"); !errors.Is(err, ErrStateNotFound) {
		t.Fatalf("removed guild g-old lookup = %v, want ErrStateNotFound", err)
	}
}

func TestStateGuildRemoveUnqueuesDirtyGuild(t *testing.T) {
	state := NewState()
	const n = deferSliceThreshold + 16
	members := make([]*Member, n)
	presences := make([]*Presence, n)
	for i := 0; i < n; i++ {
		uid := "u-" + strconv.Itoa(i)
		members[i] = &Member{GuildID: "g-only", User: &User{ID: uid, Username: uid}}
		presences[i] = &Presence{User: &User{ID: uid}, Status: StatusOnline}
	}
	if err := state.GuildAdd(&Guild{
		ID:        "g-only",
		Members:   members,
		Presences: presences,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := state.Guild("g-only"); err != nil {
		t.Fatal(err)
	}
	// Deferred presence update queues g-only into its stripe's dirtyGuilds.
	if err := state.PresenceAdd("g-only", &Presence{User: &User{ID: "u-0"}, Status: StatusIdle}); err != nil {
		t.Fatal(err)
	}
	if state.dirtyGuildCount.Load() != 1 {
		t.Fatalf("dirtyGuildCount = %d, want 1", state.dirtyGuildCount.Load())
	}

	idx := stateStripeIndex("g-only")
	if err := state.GuildRemove(&Guild{ID: "g-only"}); err != nil {
		t.Fatal(err)
	}
	if state.dirtyGuildCount.Load() != 0 {
		t.Fatalf("dirtyGuildCount after GuildRemove = %d, want 0", state.dirtyGuildCount.Load())
	}
	if len(state.stripes[idx].dirtyGuilds) != 0 {
		t.Fatalf("stripe dirtyGuilds still retains %d entries after GuildRemove", len(state.stripes[idx].dirtyGuilds))
	}
}

func TestStateExternalLockChannelOverwriteRace(t *testing.T) {
	state := NewState()
	if err := state.GuildAdd(&Guild{
		ID: "g1",
		Roles: []*Role{
			{ID: "g1", Permissions: PermissionViewChannel},
		},
		Channels: []*Channel{
			{
				ID:      "c1",
				GuildID: "g1",
				Type:    ChannelTypeGuildText,
				PermissionOverwrites: []*PermissionOverwrite{
					{ID: "g1", Type: PermissionOverwriteTypeRole, Allow: PermissionSendMessages},
				},
			},
		},
		Members: []*Member{
			{GuildID: "g1", User: &User{ID: "u1"}},
		},
	}); err != nil {
		t.Fatal(err)
	}

	var stop atomic.Bool
	var wg sync.WaitGroup
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stop.Load() {
				_, _ = state.UserChannelPermissions("u1", "c1")
				_, _ = state.Channel("c1")
			}
		}()
	}

	for i := 0; i < 100; i++ {
		state.Lock()
		allow := int64(PermissionSendMessages)
		if i%2 == 1 {
			allow = PermissionManageChannels
		}
		state.Guilds[0].Channels[0].PermissionOverwrites = []*PermissionOverwrite{
			{ID: "g1", Type: PermissionOverwriteTypeRole, Allow: allow},
		}
		state.Unlock()
	}
	stop.Store(true)
	wg.Wait()

	// Final iteration (i=99, odd) set PermissionManageChannels.
	perms, err := state.UserChannelPermissions("u1", "c1")
	if err != nil {
		t.Fatal(err)
	}
	if perms&PermissionManageChannels == 0 || perms&PermissionSendMessages != 0 {
		t.Fatalf("after Lock channel overwrite mutation perms = %#x, want ManageChannels without SendMessages", perms)
	}
}

func TestStateExternalGuildSwapSlotRace(t *testing.T) {
	state := NewState()
	session := &Session{StateEnabled: true, State: state}

	// Pick two guild IDs guaranteed to map to different stripes.
	gidA := "swap-guild-0"
	gidB := "swap-guild-1"
	for i := 1; stateStripeIndex(gidA) == stateStripeIndex(gidB); i++ {
		gidB = "swap-guild-" + strconv.Itoa(i)
	}
	for _, gid := range []string{gidA, gidB} {
		if err := state.GuildAdd(&Guild{
			ID:      gid,
			Members: []*Member{{GuildID: gid, User: &User{ID: "u1", Username: "u1"}}},
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Externally swap State.Guilds[0] and State.Guilds[1] under State.Lock().
	state.Lock()
	state.Guilds[0], state.Guilds[1] = state.Guilds[1], state.Guilds[0]
	state.Unlock()

	var wg sync.WaitGroup
	for _, gid := range []string{gidA, gidB} {
		target := gid
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				_ = state.OnInterface(session, &GuildMemberUpdate{
					Member: &Member{
						GuildID: target,
						Nick:    target + "-" + strconv.Itoa(i),
						User:    &User{ID: "u1", Username: "u1"},
					},
				})
			}
		}()
	}
	wg.Wait()

	state.RLock()
	defer state.RUnlock()
	if len(state.Guilds) != 2 {
		t.Fatalf("len(State.Guilds) = %d, want 2", len(state.Guilds))
	}
	if state.Guilds[0].ID != gidB || state.Guilds[0].Members[0].Nick != gidB+"-49" {
		t.Fatalf("State.Guilds[0] = (%s, %q), want (%s, %q)", state.Guilds[0].ID, state.Guilds[0].Members[0].Nick, gidB, gidB+"-49")
	}
	if state.Guilds[1].ID != gidA || state.Guilds[1].Members[0].Nick != gidA+"-49" {
		t.Fatalf("State.Guilds[1] = (%s, %q), want (%s, %q)", state.Guilds[1].ID, state.Guilds[1].Members[0].Nick, gidA, gidA+"-49")
	}
}

func TestStateObfuscatedPermissionsUnderRLockWithPendingWriter(t *testing.T) {
	state := NewState()
	state.User = &User{ID: "bot"}
	if err := state.GuildAdd(&Guild{
		ID: "g1",
		Roles: []*Role{
			{ID: "g1", Permissions: PermissionViewChannel},
		},
		Channels: []*Channel{
			{ID: "c-obf", GuildID: "g1", Type: ChannelTypeGuildText, Flags: ChannelFlagObfuscated},
		},
		Members: []*Member{
			{GuildID: "g1", User: &User{ID: "bot"}},
			{GuildID: "g1", User: &User{ID: "other"}},
		},
	}); err != nil {
		t.Fatal(err)
	}

	state.RLock()
	writerStarted := make(chan struct{})
	writerDone := make(chan struct{})
	go func() {
		close(writerStarted)
		state.Lock()
		state.Guilds[0].MemberCount++
		state.Unlock()
		close(writerDone)
	}()
	<-writerStarted
	// Wait until the pending writer is observably queued on state.RWMutex.Lock()
	// (causing TryRLock on the underlying RWMutex to return false).
	deadline := time.Now().Add(2 * time.Second)
	for state.RWMutex.TryRLock() {
		state.RWMutex.RUnlock()
		if time.Now().After(deadline) {
			state.RUnlock()
			<-writerDone
			t.Fatal("timed out waiting for pending writer to block on State.RWMutex.Lock")
		}
		time.Sleep(time.Millisecond)
	}

	done := make(chan error, 1)
	go func() {
		if _, err := state.UserChannelPermissions("bot", "c-obf"); err != nil {
			done <- err
			return
		}
		if _, err := state.UserChannelPermissions("other", "c-obf"); !errors.Is(err, ErrChannelObfuscated) {
			done <- errors.New("expected ErrChannelObfuscated for other user")
			return
		}
		if _, err := state.MessagePermissions(&Message{
			ChannelID: "c-obf",
			Author:    &User{ID: "bot"},
			Member:    &Member{},
		}); err != nil {
			done <- err
			return
		}
		done <- nil
	}()

	select {
	case err := <-done:
		if err != nil {
			state.RUnlock()
			<-writerDone
			t.Fatalf("obfuscated permission check under RLock failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		state.RUnlock()
		<-writerDone
		t.Fatal("deadlock in obfuscated permission check while holding State.RLock with pending writer")
	}

	state.RUnlock()
	<-writerDone
}

func TestStatePermissionGenerationConsistency(t *testing.T) {
	state := NewState()
	ch := &Channel{ID: "c1", GuildID: "g1", Type: ChannelTypeGuildText}
	// State A: user has role R, role R does NOT grant SendMessages.
	// State B: user does NOT have role R, role R DOES grant SendMessages.
	// Neither complete state grants user SendMessages.
	guildA := func() *Guild {
		return &Guild{
			ID:       "g1",
			Roles:    []*Role{{ID: "g1", Permissions: PermissionViewChannel}, {ID: "r1", Permissions: PermissionReadMessageHistory}},
			Channels: []*Channel{ch},
			Members:  []*Member{{GuildID: "g1", User: &User{ID: "u1"}, Roles: []string{"r1"}}},
		}
	}
	guildB := func() *Guild {
		return &Guild{
			ID:       "g1",
			Roles:    []*Role{{ID: "g1", Permissions: PermissionViewChannel}, {ID: "r1", Permissions: PermissionSendMessages}},
			Channels: []*Channel{ch},
			Members:  []*Member{{GuildID: "g1", User: &User{ID: "u1"}, Roles: nil}},
		}
	}
	if err := state.GuildAdd(guildA()); err != nil {
		t.Fatal(err)
	}

	var stop atomic.Bool
	var invalid atomic.Int64
	var lookupErrs atomic.Int64
	var observations atomic.Int64
	var wg sync.WaitGroup
	t.Cleanup(func() {
		stop.Store(true)
		wg.Wait()
	})
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stop.Load() {
				perms, err := state.UserChannelPermissions("u1", "c1")
				if err != nil {
					lookupErrs.Add(1)
					continue
				}
				observations.Add(1)
				if perms&PermissionSendMessages != 0 {
					invalid.Add(1)
				}
			}
		}()
	}

	// On a busy machine every write can finish before a reader first runs.
	for observations.Load()+lookupErrs.Load() == 0 {
		runtime.Gosched()
	}
	for i := 0; i < 300; i++ {
		if i%2 == 0 {
			_ = state.GuildAdd(guildB())
		} else {
			_ = state.GuildAdd(guildA())
		}
	}
	stop.Store(true)
	wg.Wait()

	if got := lookupErrs.Load(); got != 0 {
		t.Fatalf("UserChannelPermissions observed %d lookup errors during guild refresh", got)
	}
	if got := observations.Load(); got == 0 {
		t.Fatalf("expected at least one successful UserChannelPermissions observation")
	}
	if got := invalid.Load(); got != 0 {
		t.Fatalf("UserChannelPermissions observed mixed-generation SendMessages %d times", got)
	}
}

func TestStateMemberReadViewCompactsAfterTailRemovals(t *testing.T) {
	state := NewState()
	session := &Session{StateEnabled: true, State: state}

	const n = 1100
	members := make([]*Member, n)
	for i := 0; i < n; i++ {
		uid := "tail-" + strconv.Itoa(i)
		members[i] = &Member{GuildID: "g1", User: &User{ID: uid, Username: uid}}
	}
	if err := state.GuildAdd(&Guild{
		ID:          "g1",
		MemberCount: n,
		Members:     members,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := state.Member("g1", "tail-0"); err != nil {
		t.Fatal(err)
	}

	// Remove from the tail so no element is swapped/moved during removal.
	for i := n - 1; i >= 0; i-- {
		uid := "tail-" + strconv.Itoa(i)
		if err := state.OnInterface(session, &GuildMemberRemove{
			Member: &Member{GuildID: "g1", User: &User{ID: uid, Username: uid}},
		}); err != nil {
			t.Fatalf("remove %d: %v", i, err)
		}
	}

	gc, ok := state.lookupGuildLockFree("g1")
	if !ok {
		t.Fatal("guild g1 missing")
	}
	gc.mu.RLock()
	deltaLen := len(gc.deltaMembers)
	baseLen := len(gc.memberView.Load().base)
	gc.mu.RUnlock()
	if deltaLen != 0 || baseLen != 0 {
		t.Fatalf("memberReadView not compacted after tail removals: deltaLen=%d, baseLen=%d", deltaLen, baseLen)
	}
}
