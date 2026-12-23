package discordgo

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"unsafe"

	"github.com/gorilla/websocket"
)

func TestGuildCreateReusesLocalIDs(t *testing.T) {
	for _, tc := range []struct {
		name, role, parent string
	}{
		{"matching", "role", "category"},
		{"missing", "other-role", "other-category"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			decode := func() *GuildCreate {
				var e GuildCreate
				if err := json.Unmarshal([]byte(`{
					"id":"guild","roles":[{"id":"guild","permissions":"1024"},{"id":"role"}],
					"members":[{"user":{"id":"user"},"roles":["role"]}],
					"channels":[{"id":"text","parent_id":"`+tc.parent+`","permission_overwrites":[
						{"type":0,"id":"`+tc.role+`","deny":"1024"},{"type":1,"id":"user"},null
					]},{"id":"category","type":4}],
					"threads":[{"id":"thread","type":11,"parent_id":"text"}]
				}`), &e); err != nil {
					t.Fatal(err)
				}
				if tc.name == "missing" {
					e.Threads[0].ParentID = "other-channel"
				}
				return &e
			}
			s, err := New("Bot token")
			if err != nil {
				t.Fatal(err)
			}
			s.SyncEvents = true
			var callback *GuildCreate
			s.AddHandler(func(_ *Session, e *GuildCreate) { callback = e })
			want := NewState()
			for range 2 { // A replay replaces the guild's channels.
				original := decode()
				setGuildIds(original.Guild)
				if err := want.OnInterface(s, original); err != nil {
					t.Fatal(err)
				}
				callback = nil
				s.handleEvent(guildCreateEventType, decode())
				if !reflect.DeepEqual(callback, original) {
					t.Fatal("guild create callback changed")
				}
				got, err := s.State.Guild("guild")
				expected, wantErr := want.Guild("guild")
				if err != nil || wantErr != nil || !reflect.DeepEqual(got, expected) {
					t.Fatalf("cached guild changed: %v, %v", err, wantErr)
				}
				if tc.name == "missing" {
					continue
				}
				p, err := s.State.UserChannelPermissions("user", "thread")
				q, wantErr := want.UserChannelPermissions("user", "thread")
				if err != nil || wantErr != nil || p != q {
					t.Fatalf("thread permissions = %d, %v; want %d, %v", p, err, q, wantErr)
				}
				ch := got.Channels[0]
				if unsafe.StringData(got.Threads[0].ParentID) != unsafe.StringData(ch.ID) {
					t.Fatal("thread did not reuse its parent ID")
				}
				if unsafe.StringData(ch.ParentID) != unsafe.StringData(got.Channels[1].ID) ||
					unsafe.StringData(ch.PermissionOverwrites[0].ID) != unsafe.StringData(got.Roles[1].ID) {
					t.Fatal("channel did not reuse category and role IDs")
				}
			}
		})
	}
}

func TestMembersShareRoleIDs(t *testing.T) {
	t.Parallel()
	const members = `"members":[{"user":{"id":"1"},"roles":["10","20"]},null,{"user":{"id":"2"},"roles":["20","10"]},{"user":{"id":"3"},"roles":["20"]}]`
	check := func(t *testing.T, members []*Member) {
		t.Helper()
		if len(members) != 4 || members[1] != nil || !slices.Equal(members[0].Roles, []string{"10", "20"}) ||
			!slices.Equal(members[2].Roles, []string{"20", "10"}) || !slices.Equal(members[3].Roles, []string{"20"}) {
			t.Fatal("role IDs changed")
		}
		first := members[0].Roles
		if unsafe.StringData(members[2].Roles[1]) != unsafe.StringData(first[0]) ||
			unsafe.StringData(members[2].Roles[0]) != unsafe.StringData(first[1]) ||
			unsafe.StringData(members[3].Roles[0]) != unsafe.StringData(first[1]) {
			t.Fatal("members did not share role IDs")
		}
	}
	s := &Session{SyncEvents: true, sequence: new(int64)}
	var created *GuildCreate
	var chunk *GuildMembersChunk
	s.AddHandler(func(_ *Session, e *GuildCreate) { created = e })
	s.AddHandler(func(_ *Session, e *GuildMembersChunk) { chunk = e })
	for _, message := range []string{
		`{"op":0,"s":1,"t":"GUILD_CREATE","d":{"id":"5","roles":[{"id":"10"}],` + members + `}}`,
		`{"op":0,"s":2,"t":"GUILD_MEMBERS_CHUNK","d":{"guild_id":"5",` + members + `}}`,
	} {
		if _, err := s.onEvent(websocket.TextMessage, []byte(message)); err != nil {
			t.Fatal(err)
		}
	}
	check(t, created.Members)
	if unsafe.StringData(created.Members[0].Roles[0]) != unsafe.StringData(created.Roles[0].ID) {
		t.Fatal("member did not reuse the ID of its role")
	}
	check(t, chunk.Members)
}
