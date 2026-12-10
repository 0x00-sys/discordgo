package discordgo

import (
	"errors"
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
		presenceLen int
		firstPres   *Presence
		firstNick   string
		firstStatus Status
	}
	var snapMu sync.Mutex
	var snapshots []snapCheck
	recordSnap := func(g *Guild) {
		if g == nil || len(g.Members) == 0 || len(g.Presences) == 0 {
			return
		}
		snapMu.Lock()
		if len(snapshots) < 512 {
			snapshots = append(snapshots, snapCheck{
				guild:       g,
				memberLen:   len(g.Members),
				firstMember: g.Members[0],
				presenceLen: len(g.Presences),
				firstPres:   g.Presences[0],
				firstNick:   g.Members[0].Nick,
				firstStatus: g.Presences[0].Status,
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
		if len(sc.guild.Presences) != sc.presenceLen {
			t.Fatalf("snapshot %d Presences len mutated: got %d, want %d", i, len(sc.guild.Presences), sc.presenceLen)
		}
		if sc.guild.Presences[0] != sc.firstPres || sc.guild.Presences[0].Status != sc.firstStatus {
			t.Fatalf("snapshot %d Presences[0] mutated", i)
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
