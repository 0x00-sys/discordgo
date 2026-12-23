package discordgo

import (
	"encoding/json"
	"reflect"
	"testing"
	"unsafe"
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
