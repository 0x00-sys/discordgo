package discordgo

import (
	"encoding/json"
	"fmt"
	"strconv"
	"testing"
)

// buildLargeGuildState creates a realistic guild with size members and
// size presences, plus channels and roles, and returns the State, Session,
// and user IDs.
func buildLargeGuildState(b *testing.B, size int) (*State, *Session, []string) {
	b.Helper()

	members := make([]*Member, size)
	presences := make([]*Presence, size)
	userIDs := make([]string, size)
	const baseID int64 = 100000000000000000

	for i := 0; i < size; i++ {
		id := strconv.FormatInt(baseID+int64(i), 10)
		userIDs[i] = id
		members[i] = &Member{
			GuildID: "41771983423143937",
			Nick:    "nick-" + id,
			Roles:   []string{"41771983423143938"},
			User:    &User{ID: id, Username: "user-" + id, Discriminator: "0"},
		}
		presences[i] = &Presence{
			User:   &User{ID: id},
			Status: StatusOnline,
			ClientStatus: ClientStatus{
				Desktop: StatusOnline,
			},
		}
	}

	roles := make([]*Role, 20)
	for i := range roles {
		roles[i] = &Role{
			ID:          strconv.FormatInt(41771983423143937+int64(i), 10),
			Name:        "role-" + strconv.Itoa(i),
			Permissions: PermissionViewChannel | PermissionSendMessages,
		}
	}
	channels := make([]*Channel, 20)
	for i := range channels {
		channels[i] = &Channel{
			ID:      strconv.FormatInt(51771983423143937+int64(i), 10),
			GuildID: "41771983423143937",
			Type:    ChannelTypeGuildText,
			Name:    "chan-" + strconv.Itoa(i),
		}
	}

	state := NewState()
	if err := state.GuildAdd(&Guild{
		ID:          "41771983423143937",
		Name:        "Large Guild",
		MemberCount: size,
		Members:     members,
		Presences:   presences,
		Roles:       roles,
		Channels:    channels,
	}); err != nil {
		b.Fatal(err)
	}
	session := &Session{StateEnabled: true, State: state}
	return state, session, userIDs
}

// mustDecodeEventJSON unmarshals a realistic Discord gateway event JSON payload
// into dst so benchmarks exercise real JSON-decoded event structs.
func mustDecodeEventJSON(b *testing.B, raw string, dst any) {
	b.Helper()
	if err := json.Unmarshal([]byte(raw), dst); err != nil {
		b.Fatalf("unmarshal event fixture: %v", err)
	}
}

// BenchmarkStateLargeGuildMemberUpdate measures one GUILD_MEMBER_UPDATE through
// State.OnInterface at 10k, 100k, and 500k members (Targets 6 and 7).
func BenchmarkStateLargeGuildMemberUpdate(b *testing.B) {
	for _, size := range []int{10_000, 100_000, 500_000} {
		b.Run("members="+strconv.Itoa(size), func(b *testing.B) {
			state, session, userIDs := buildLargeGuildState(b, size)

			const sampleCount = 1024
			events := make([]*GuildMemberUpdate, sampleCount)
			for i := 0; i < sampleCount; i++ {
				uid := userIDs[(i*997)%size]
				var ev GuildMemberUpdate
				raw := fmt.Sprintf(`{"guild_id":"41771983423143937","nick":"updated-%d","roles":["41771983423143938"],"user":{"id":%q,"username":"user-%s","discriminator":"0"},"joined_at":"2026-01-01T00:00:00Z","deaf":false,"mute":false}`,
					i, uid, uid)
				mustDecodeEventJSON(b, raw, &ev)
				events[i] = &ev
			}

			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if err := state.OnInterface(session, events[i%sampleCount]); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkStateLargeGuildMemberAdd measures one GUILD_MEMBER_ADD through
// State.OnInterface at 10k, 100k, and 500k members (Targets 6 and 7).
// Every batchSize additions, the added members are removed with the timer
// paused so guild size stays bounded at ~size even when b.N is large.
func BenchmarkStateLargeGuildMemberAdd(b *testing.B) {
	const batchSize = 1000
	for _, size := range []int{10_000, 100_000, 500_000} {
		b.Run("members="+strconv.Itoa(size), func(b *testing.B) {
			state, session, _ := buildLargeGuildState(b, size)

			adds := make([]*GuildMemberAdd, batchSize)
			removes := make([]*GuildMemberRemove, batchSize)
			const extraBase int64 = 900000000000000000
			for i := 0; i < batchSize; i++ {
				uid := strconv.FormatInt(extraBase+int64(i), 10)
				var addEv GuildMemberAdd
				rawAdd := fmt.Sprintf(`{"guild_id":"41771983423143937","nick":"new-%d","roles":["41771983423143938"],"user":{"id":%q,"username":"new-%s","discriminator":"0"},"joined_at":"2026-06-01T00:00:00Z","deaf":false,"mute":false}`,
					i, uid, uid)
				mustDecodeEventJSON(b, rawAdd, &addEv)
				adds[i] = &addEv

				var remEv GuildMemberRemove
				rawRem := fmt.Sprintf(`{"guild_id":"41771983423143937","user":{"id":%q,"username":"new-%s","discriminator":"0"}}`, uid, uid)
				mustDecodeEventJSON(b, rawRem, &remEv)
				removes[i] = &remEv
			}

			inBatch := 0
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if inBatch == batchSize {
					b.StopTimer()
					for j := 0; j < batchSize; j++ {
						if err := state.OnInterface(session, removes[j]); err != nil {
							b.Fatal(err)
						}
					}
					inBatch = 0
					b.StartTimer()
				}
				if err := state.OnInterface(session, adds[inBatch]); err != nil {
					b.Fatal(err)
				}
				inBatch++
			}
		})
	}
}

// BenchmarkStateLargeGuildMemberRemove measures one GUILD_MEMBER_REMOVE through
// State.OnInterface at 10k, 100k, and 500k members (Targets 6 and 7).
// Targets are spread across the guild (average slot N/2) and restored in batches
// with the timer paused so guild size stays near size.
func BenchmarkStateLargeGuildMemberRemove(b *testing.B) {
	const batchSize = 1000
	for _, size := range []int{10_000, 100_000, 500_000} {
		b.Run("members="+strconv.Itoa(size), func(b *testing.B) {
			state, session, userIDs := buildLargeGuildState(b, size)

			adds := make([]*GuildMemberAdd, batchSize)
			presences := make([]*Presence, batchSize)
			removes := make([]*GuildMemberRemove, batchSize)
			step := size / batchSize
			for i := 0; i < batchSize; i++ {
				uid := userIDs[i*step]
				var addEv GuildMemberAdd
				rawAdd := fmt.Sprintf(`{"guild_id":"41771983423143937","nick":"nick-%s","roles":["41771983423143938"],"user":{"id":%q,"username":"user-%s","discriminator":"0"},"joined_at":"2026-01-01T00:00:00Z","deaf":false,"mute":false}`,
					uid, uid, uid)
				mustDecodeEventJSON(b, rawAdd, &addEv)
				adds[i] = &addEv
				presences[i] = &Presence{
					User:         &User{ID: uid},
					Status:       StatusOnline,
					ClientStatus: ClientStatus{Desktop: StatusOnline},
				}

				var remEv GuildMemberRemove
				rawRem := fmt.Sprintf(`{"guild_id":"41771983423143937","user":{"id":%q,"username":"user-%s","discriminator":"0"}}`, uid, uid)
				mustDecodeEventJSON(b, rawRem, &remEv)
				removes[i] = &remEv
			}

			inBatch := 0
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if inBatch == batchSize {
					b.StopTimer()
					for j := 0; j < batchSize; j++ {
						if err := state.OnInterface(session, adds[j]); err != nil {
							b.Fatal(err)
						}
						if err := state.PresenceAdd("41771983423143937", presences[j]); err != nil {
							b.Fatal(err)
						}
					}
					inBatch = 0
					b.StartTimer()
				}
				if err := state.OnInterface(session, removes[inBatch]); err != nil {
					b.Fatal(err)
				}
				inBatch++
			}
		})
	}
}

// BenchmarkStateLargeGuildPresenceUpdate measures one PRESENCE_UPDATE through
// State.OnInterface at 10k, 100k, and 500k members (Targets 6 and 7).
func BenchmarkStateLargeGuildPresenceUpdate(b *testing.B) {
	for _, size := range []int{10_000, 100_000, 500_000} {
		b.Run("members="+strconv.Itoa(size), func(b *testing.B) {
			state, session, userIDs := buildLargeGuildState(b, size)

			const sampleCount = 1024
			statuses := []string{"idle", "online", "dnd"}
			events := make([]*PresenceUpdate, sampleCount)
			for i := 0; i < sampleCount; i++ {
				uid := userIDs[(i*997)%size]
				var ev PresenceUpdate
				raw := fmt.Sprintf(`{"guild_id":"41771983423143937","user":{"id":%q},"status":%q,"client_status":{"desktop":%q},"activities":[]}`,
					uid, statuses[i%len(statuses)], statuses[i%len(statuses)])
				mustDecodeEventJSON(b, raw, &ev)
				events[i] = &ev
			}

			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if err := state.OnInterface(session, events[i%sampleCount]); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
