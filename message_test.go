package discordgo

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestContentWithMoreMentionsReplaced(t *testing.T) {
	s := &Session{StateEnabled: true, State: NewState()}

	user := &User{
		ID:       "user",
		Username: "User Name",
	}

	s.State.GuildAdd(&Guild{ID: "guild"})
	s.State.RoleAdd("guild", &Role{
		ID:          "role",
		Name:        "Role Name",
		Mentionable: true,
	})
	s.State.MemberAdd(&Member{
		User:    user,
		Nick:    "User Nick",
		GuildID: "guild",
	})
	s.State.ChannelAdd(&Channel{
		Name:    "Channel Name",
		GuildID: "guild",
		ID:      "channel",
	})
	m := &Message{
		Content:      "<@&role> <@!user> <@user> <#channel>",
		ChannelID:    "channel",
		MentionRoles: []string{"role"},
		Mentions:     []*User{user},
	}
	if result, _ := m.ContentWithMoreMentionsReplaced(s); result != "@Role Name @User Nick @User Name #Channel Name" {
		t.Error(result)
	}
}

func TestContentWithMoreMentionsReplacedObfuscatedChannel(t *testing.T) {
	s := &Session{StateEnabled: true, State: NewState()}
	if err := s.State.GuildAdd(&Guild{ID: "guild"}); err != nil {
		t.Fatal(err)
	}
	for _, channel := range []*Channel{
		{ID: "visible", GuildID: "guild", Name: "general"},
		{
			ID: "hidden", GuildID: "guild", Name: "___hidden___", Flags: ChannelFlagObfuscated,
			PermissionOverwrites: []*PermissionOverwrite{{ID: "guild", Type: PermissionOverwriteTypeRole, Deny: PermissionViewChannel}},
		},
	} {
		if err := s.State.ChannelAdd(channel); err != nil {
			t.Fatal(err)
		}
	}

	m := &Message{Content: "see <#visible> and <#hidden>", ChannelID: "visible"}
	got, err := m.ContentWithMoreMentionsReplaced(s)
	if err != nil {
		t.Fatal(err)
	}
	if want := "see #general and <#hidden>"; got != want {
		t.Fatalf("content = %q, want %q", got, want)
	}
}

func TestGettingEmojisFromMessage(t *testing.T) {
	msg := "test test <:kitty14:811736565172011058> <:kitty4:811736468812595260>"
	m := &Message{
		Content: msg,
	}
	emojis := m.GetCustomEmojis()
	if len(emojis) < 1 {
		t.Error("No emojis found.")
		return
	}

}

func TestMessage_Reference(t *testing.T) {
	m := &Message{
		ID:        "811736565172011001",
		GuildID:   "811736565172011002",
		ChannelID: "811736565172011003",
	}

	ref := m.Reference()

	if ref.Type != 0 {
		t.Error("Default reference type should be 0")
	}

	if ref.MessageID != m.ID {
		t.Error("Message ID should be the same")
	}

	if ref.GuildID != m.GuildID {
		t.Error("Guild ID should be the same")
	}

	if ref.ChannelID != m.ChannelID {
		t.Error("Channel ID should be the same")
	}
}

func TestMessage_Forward(t *testing.T) {
	m := &Message{
		ID:        "811736565172011001",
		GuildID:   "811736565172011002",
		ChannelID: "811736565172011003",
	}

	ref := m.Forward()

	if ref.Type != MessageReferenceTypeForward {
		t.Error("Reference type should be 1 (forward)")
	}

	if ref.MessageID != m.ID {
		t.Error("Message ID should be the same")
	}

	if ref.GuildID != m.GuildID {
		t.Error("Guild ID should be the same")
	}

	if ref.ChannelID != m.ChannelID {
		t.Error("Channel ID should be the same")
	}
}

func TestMessageReference_DefaultTypeIsDefault(t *testing.T) {
	r := MessageReference{}
	if r.Type != MessageReferenceTypeDefault {
		t.Error("Default message type should be MessageReferenceTypeDefault")
	}
}

func TestMessageAttachmentCurrentFieldsAndFlags(t *testing.T) {
	data := []byte(`{
		"id":"attachment",
		"filename":"clip.mp4",
		"title":"clip",
		"description":"alt text",
		"content_type":"video/mp4",
		"size":42,
		"url":"https://cdn.example/clip.mp4",
		"proxy_url":"https://proxy.example/clip.mp4",
		"height":720,
		"width":1280,
		"placeholder":"thumbhash",
		"placeholder_version":1,
		"ephemeral":true,
		"duration_secs":5.2,
		"waveform":"wave",
		"flags":9,
		"clip_participants":[{"id":"user","username":"User"}],
		"clip_created_at":"2026-06-24T12:00:00Z",
		"application":{"id":"app","name":"App","description":"desc","verify_key":"key"}
	}`)

	var attachment MessageAttachment
	if err := json.Unmarshal(data, &attachment); err != nil {
		t.Fatalf("json.Unmarshal returned error: %v", err)
	}
	if attachment.Title != "clip" || attachment.Description != "alt text" {
		t.Fatalf("attachment title/description = %q/%q", attachment.Title, attachment.Description)
	}
	if attachment.Placeholder != "thumbhash" || attachment.PlaceholderVersion != 1 {
		t.Fatalf("placeholder fields = %q/%d", attachment.Placeholder, attachment.PlaceholderVersion)
	}
	wantFlags := MessageAttachmentFlagsIsClip | MessageAttachmentFlagsIsSpoiler
	if attachment.Flags != wantFlags {
		t.Fatalf("Flags = %d, want %d", attachment.Flags, wantFlags)
	}
	if len(attachment.ClipParticipants) != 1 || attachment.ClipParticipants[0].ID != "user" {
		t.Fatalf("ClipParticipants = %#v", attachment.ClipParticipants)
	}
	if attachment.ClipCreatedAt == nil || attachment.ClipCreatedAt.Year() != 2026 {
		t.Fatalf("ClipCreatedAt = %v", attachment.ClipCreatedAt)
	}
	if attachment.Application == nil || attachment.Application.ID != "app" {
		t.Fatalf("Application = %#v", attachment.Application)
	}

	request := MessageAttachment{
		ID:          "0",
		Filename:    "spoiler.png",
		Description: "updated alt",
		IsSpoiler:   true,
	}
	encoded, err := json.Marshal(request)
	if err != nil {
		t.Fatalf("json.Marshal returned error: %v", err)
	}
	encodedText := string(encoded)
	if !strings.Contains(encodedText, `"description":"updated alt"`) || !strings.Contains(encodedText, `"is_spoiler":true`) {
		t.Fatalf("attachment request JSON missing edit fields: %s", encodedText)
	}
}

func TestCurrentMessageTypeAndFlagConstants(t *testing.T) {
	tests := []struct {
		name string
		got  interface{}
		want interface{}
	}{
		{"MessageTypePollResult", MessageTypePollResult, MessageType(46)},
		{"MessageTypePurchaseNotification", MessageTypePurchaseNotification, MessageType(44)},
		{"MessageTypeGuildIncidentReportRaid", MessageTypeGuildIncidentReportRaid, MessageType(38)},
		{"MessageFlagsHasSnapshot", MessageFlagsHasSnapshot, MessageFlags(1 << 14)},
		{"MessageAttachmentFlagsIsSpoiler", MessageAttachmentFlagsIsSpoiler, MessageAttachmentFlags(1 << 3)},
		{"MessageAttachmentFlagsIsAnimated", MessageAttachmentFlagsIsAnimated, MessageAttachmentFlags(1 << 5)},
		{"ReactionTypeNormal", ReactionTypeNormal, ReactionType(0)},
		{"ReactionTypeBurst", ReactionTypeBurst, ReactionType(1)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.got != tt.want {
				t.Fatalf("%s = %v, want %v", tt.name, tt.got, tt.want)
			}
		})
	}
}

func TestMessageReactionsCurrentFields(t *testing.T) {
	tests := []struct {
		name             string
		data             string
		wantCountDetails MessageReactionCountDetails
		wantMeBurst      bool
		wantBurstColors  []string
	}{
		{
			name:             "burst reaction",
			data:             `{"count":3,"count_details":{"burst":2,"normal":1},"me":true,"me_burst":true,"emoji":{"name":"sparkle"},"burst_colors":["#ff00ff","#00ffff"]}`,
			wantCountDetails: MessageReactionCountDetails{Burst: 2, Normal: 1},
			wantMeBurst:      true,
			wantBurstColors:  []string{"#ff00ff", "#00ffff"},
		},
		{
			name: "omitted burst fields",
			data: `{"count":1,"me":false,"emoji":{"name":"wave"}}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var reaction MessageReactions
			if err := json.Unmarshal([]byte(tt.data), &reaction); err != nil {
				t.Fatalf("json.Unmarshal returned error: %v", err)
			}
			if reaction.CountDetails != tt.wantCountDetails {
				t.Fatalf("CountDetails = %#v, want %#v", reaction.CountDetails, tt.wantCountDetails)
			}
			if reaction.MeBurst != tt.wantMeBurst {
				t.Fatalf("MeBurst = %t, want %t", reaction.MeBurst, tt.wantMeBurst)
			}
			if len(reaction.BurstColors) != len(tt.wantBurstColors) {
				t.Fatalf("BurstColors = %#v, want %#v", reaction.BurstColors, tt.wantBurstColors)
			}
			for i, color := range tt.wantBurstColors {
				if reaction.BurstColors[i] != color {
					t.Fatalf("BurstColors[%d] = %q, want %q", i, reaction.BurstColors[i], color)
				}
			}
		})
	}
}

func TestMessageInteractionMetadataCommandTargets(t *testing.T) {
	tests := []struct {
		name                string
		data                string
		wantTargetUserID    string
		wantTargetMessageID string
	}{
		{
			name:                "application command targets",
			data:                `{"id":"interaction","type":2,"user":{"id":"invoker"},"authorizing_integration_owners":{"0":"guild"},"target_user":{"id":"target"},"target_message_id":"message"}`,
			wantTargetUserID:    "target",
			wantTargetMessageID: "message",
		},
		{
			name: "targets omitted",
			data: `{"id":"interaction","type":3,"user":{"id":"invoker"},"authorizing_integration_owners":{"0":"guild"},"interacted_message_id":"source"}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var metadata MessageInteractionMetadata
			if err := json.Unmarshal([]byte(tt.data), &metadata); err != nil {
				t.Fatalf("json.Unmarshal returned error: %v", err)
			}
			gotTargetUserID := ""
			if metadata.TargetUser != nil {
				gotTargetUserID = metadata.TargetUser.ID
			}
			if gotTargetUserID != tt.wantTargetUserID || metadata.TargetMessageID != tt.wantTargetMessageID {
				t.Fatalf("targets = %q/%q, want %q/%q", gotTargetUserID, metadata.TargetMessageID, tt.wantTargetUserID, tt.wantTargetMessageID)
			}
		})
	}
}

func TestMessageCreateUnknownComponentType(t *testing.T) {
	var m MessageCreate
	err := json.Unmarshal([]byte(`{
		"id":"message",
		"channel_id":"channel",
		"content":"content",
		"components":[{"type":20,"id":1,"custom":"value"}]
	}`), &m)
	if err != nil {
		t.Fatalf("json.Unmarshal returned error: %v", err)
	}
	if m.Message == nil {
		t.Fatal("Message is nil")
	}
	if m.ChannelType != 0 {
		t.Fatalf("ChannelType = %d, want zero when omitted", m.ChannelType)
	}
	if len(m.Components) != 1 {
		t.Fatalf("len(Components) = %d, want 1", len(m.Components))
	}
	if m.Components[0].Type() != ComponentType(20) {
		t.Fatalf("component type = %d, want 20", m.Components[0].Type())
	}

	raw, err := m.Components[0].MarshalJSON()
	if err != nil {
		t.Fatalf("MarshalJSON returned error: %v", err)
	}

	var component struct {
		Type   ComponentType `json:"type"`
		ID     int           `json:"id"`
		Custom string        `json:"custom"`
	}
	if err := json.Unmarshal(raw, &component); err != nil {
		t.Fatalf("json.Unmarshal component returned error: %v", err)
	}
	if component.Type != ComponentType(20) || component.ID != 1 || component.Custom != "value" {
		t.Fatalf("component = %#v, want type 20 with original fields", component)
	}
}

func TestMessageCreateLinksMemberUser(t *testing.T) {
	var m MessageCreate
	err := json.Unmarshal([]byte(`{
		"id":"message",
		"channel_id":"channel",
		"channel_type":11,
		"guild_id":"guild",
		"author":{"id":"user","username":"User"},
		"member":{"roles":["role"],"nick":"Nick"}
	}`), &m)
	if err != nil {
		t.Fatalf("json.Unmarshal returned error: %v", err)
	}
	if m.Member == nil {
		t.Fatal("Member is nil")
	}
	if m.ChannelType != ChannelTypeGuildPublicThread {
		t.Fatalf("ChannelType = %d, want %d", m.ChannelType, ChannelTypeGuildPublicThread)
	}
	if m.Member.User != m.Author {
		t.Fatal("Member.User was not linked to Author")
	}
	if m.Member.GuildID != "guild" {
		t.Fatalf("Member.GuildID = %q, want guild", m.Member.GuildID)
	}
	if mention := m.Member.Mention(); mention != "<@!user>" {
		t.Fatalf("Member.Mention() = %q, want %q", mention, "<@!user>")
	}
	if displayName := m.Member.DisplayName(); displayName != "Nick" {
		t.Fatalf("Member.DisplayName() = %q, want Nick", displayName)
	}
}

func TestMessageUpdateLinksMemberUser(t *testing.T) {
	var m MessageUpdate
	err := json.Unmarshal([]byte(`{
		"id":"message",
		"channel_id":"channel",
		"channel_type":2,
		"guild_id":"guild",
		"author":{"id":"user","username":"User"},
		"member":{"roles":["role"]}
	}`), &m)
	if err != nil {
		t.Fatalf("json.Unmarshal returned error: %v", err)
	}
	if m.Member == nil {
		t.Fatal("Member is nil")
	}
	if m.ChannelType != ChannelTypeGuildVoice {
		t.Fatalf("ChannelType = %d, want %d", m.ChannelType, ChannelTypeGuildVoice)
	}
	if m.Member.User != m.Author {
		t.Fatal("Member.User was not linked to Author")
	}
	if displayName := m.Member.DisplayName(); displayName != "User" {
		t.Fatalf("Member.DisplayName() = %q, want User", displayName)
	}
}

func TestMessageSendNonce(t *testing.T) {
	payload, err := Marshal(&MessageSend{
		Content:      "hello",
		Nonce:        "ticket-123",
		EnforceNonce: true,
	})
	if err != nil {
		t.Fatalf("Marshal() returned error: %v", err)
	}

	var got map[string]interface{}
	if err := json.Unmarshal(payload, &got); err != nil {
		t.Fatalf("json.Unmarshal() returned error: %v", err)
	}
	if got["nonce"] != "ticket-123" {
		t.Fatalf("nonce = %v, want %q", got["nonce"], "ticket-123")
	}
	if got["enforce_nonce"] != true {
		t.Fatalf("enforce_nonce = %v, want true", got["enforce_nonce"])
	}
}

func TestMessageMarshalJSONIncludesComponents(t *testing.T) {
	m := &Message{
		ID:        "811736565172011001",
		ChannelID: "811736565172011003",
		Components: []MessageComponent{
			ActionsRow{
				Components: []MessageComponent{
					Button{
						Label:    "Open",
						Style:    PrimaryButton,
						CustomID: "open-ticket",
					},
				},
			},
		},
	}

	data, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("Marshal() error = %v", err)
	}

	var unmarshaled Message
	if err = json.Unmarshal(data, &unmarshaled); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}

	if len(unmarshaled.Components) != 1 {
		t.Fatalf("Components len = %d, want 1", len(unmarshaled.Components))
	}

	row, ok := unmarshaled.Components[0].(*ActionsRow)
	if !ok {
		t.Fatalf("Component type = %T, want *ActionsRow", unmarshaled.Components[0])
	}
	if len(row.Components) != 1 {
		t.Fatalf("row.Components len = %d, want 1", len(row.Components))
	}

	button, ok := row.Components[0].(*Button)
	if !ok {
		t.Fatalf("row component type = %T, want *Button", row.Components[0])
	}
	if button.CustomID != "open-ticket" {
		t.Fatalf("button.CustomID = %q, want open-ticket", button.CustomID)
	}
}

func TestMessageNonceUnmarshal(t *testing.T) {
	tests := []struct {
		name string
		data string
		want string
	}{
		{name: "large integer nonce", data: `{"id":"1","nonce":1234567890123456789}`, want: "1234567890123456789"},
		{name: "string nonce", data: `{"id":"1","nonce":"ticket-123"}`, want: "ticket-123"},
		{name: "missing nonce", data: `{"id":"1"}`, want: ""},
		{name: "null nonce", data: `{"id":"1","nonce":null}`, want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var m Message
			if err := json.Unmarshal([]byte(tt.data), &m); err != nil {
				t.Fatalf("Unmarshal() error = %v", err)
			}
			if m.Nonce != tt.want {
				t.Fatalf("Nonce = %q, want %q", m.Nonce, tt.want)
			}
		})
	}
}

func TestMessageNonceMarshalRoundTrip(t *testing.T) {
	var m Message
	if err := json.Unmarshal([]byte(`{"id":"1","nonce":1234567890123456789}`), &m); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}

	data, err := json.Marshal(&m)
	if err != nil {
		t.Fatalf("Marshal() error = %v", err)
	}
	if !strings.Contains(string(data), `"nonce":"1234567890123456789"`) {
		t.Fatalf("Marshal() = %s, want lossless nonce", data)
	}
}

func TestMessageSharedClientThemeJSON(t *testing.T) {
	data := []byte(`{"id":"1","shared_client_theme":{"colors":["5865F2","7258F2","9858F2"],"gradient_angle":45,"base_mix":58,"base_theme":1}}`)

	var message Message
	if err := json.Unmarshal(data, &message); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if message.SharedClientTheme == nil {
		t.Fatal("SharedClientTheme = nil")
	}
	theme := message.SharedClientTheme
	if len(theme.Colors) != 3 || theme.Colors[0] != "5865F2" || theme.GradientAngle != 45 || theme.BaseMix != 58 {
		t.Fatalf("SharedClientTheme = %#v", theme)
	}
	if theme.BaseTheme == nil || *theme.BaseTheme != BaseThemeTypeDark {
		t.Fatalf("BaseTheme = %#v, want %d", theme.BaseTheme, BaseThemeTypeDark)
	}

	payload, err := json.Marshal(&MessageSend{SharedClientTheme: theme})
	if err != nil {
		t.Fatalf("Marshal() error = %v", err)
	}
	for _, want := range []string{`"shared_client_theme":`, `"colors":["5865F2","7258F2","9858F2"]`, `"gradient_angle":45`, `"base_mix":58`, `"base_theme":1`} {
		if !strings.Contains(string(payload), want) {
			t.Fatalf("MessageSend JSON = %s, want %s", payload, want)
		}
	}
}

func TestMessageSharedClientThemeNullableFields(t *testing.T) {
	var message Message
	if err := json.Unmarshal([]byte(`{"shared_client_theme":{"colors":[],"gradient_angle":0,"base_mix":0,"base_theme":null}}`), &message); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if message.SharedClientTheme == nil {
		t.Fatal("SharedClientTheme = nil")
	}
	if message.SharedClientTheme.BaseTheme != nil {
		t.Fatalf("BaseTheme = %#v, want nil", message.SharedClientTheme.BaseTheme)
	}

	payload, err := json.Marshal(&MessageSend{})
	if err != nil {
		t.Fatalf("Marshal() error = %v", err)
	}
	if strings.Contains(string(payload), `"shared_client_theme"`) {
		t.Fatalf("MessageSend JSON = %s, want shared_client_theme omitted", payload)
	}
}

func TestMessageCallJSON(t *testing.T) {
	data := []byte(`{"id":"1","call":{"participants":["111","222"],"ended_timestamp":"2026-07-10T08:30:45.123Z"}}`)

	var message Message
	if err := json.Unmarshal(data, &message); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if message.Call == nil {
		t.Fatal("Call = nil")
	}
	if len(message.Call.Participants) != 2 || message.Call.Participants[0] != "111" || message.Call.Participants[1] != "222" {
		t.Fatalf("Participants = %#v, want [111 222]", message.Call.Participants)
	}
	wantEndedTimestamp := time.Date(2026, time.July, 10, 8, 30, 45, 123000000, time.UTC)
	if message.Call.EndedTimestamp == nil || !message.Call.EndedTimestamp.Equal(wantEndedTimestamp) {
		t.Fatalf("EndedTimestamp = %#v, want %s", message.Call.EndedTimestamp, wantEndedTimestamp)
	}
}

func TestMessageCallNullableFields(t *testing.T) {
	var message Message
	if err := json.Unmarshal([]byte(`{"call":{"participants":[],"ended_timestamp":null}}`), &message); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if message.Call == nil {
		t.Fatal("Call = nil")
	}
	if message.Call.Participants == nil || len(message.Call.Participants) != 0 {
		t.Fatalf("Participants = %#v, want empty non-nil slice", message.Call.Participants)
	}
	if message.Call.EndedTimestamp != nil {
		t.Fatalf("EndedTimestamp = %#v, want nil", message.Call.EndedTimestamp)
	}

	if err := json.Unmarshal([]byte(`{"call":{"participants":["111"]}}`), &message); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if message.Call == nil || len(message.Call.Participants) != 1 || message.Call.Participants[0] != "111" {
		t.Fatalf("Call = %#v, want participant 111", message.Call)
	}
	if message.Call.EndedTimestamp != nil {
		t.Fatalf("missing EndedTimestamp = %#v, want nil", message.Call.EndedTimestamp)
	}

	if err := json.Unmarshal([]byte(`{"call":null}`), &message); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if message.Call != nil {
		t.Fatalf("Call = %#v, want nil", message.Call)
	}

	if err := json.Unmarshal([]byte(`{}`), &message); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if message.Call != nil {
		t.Fatalf("Call = %#v, want nil", message.Call)
	}
}

func TestMessageApplicationIDJSON(t *testing.T) {
	var message Message
	if err := json.Unmarshal([]byte(`{"application_id":"1234567890123456789"}`), &message); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if message.ApplicationID != "1234567890123456789" {
		t.Fatalf("ApplicationID = %q, want %q", message.ApplicationID, "1234567890123456789")
	}

	if err := json.Unmarshal([]byte(`{"application_id":null}`), &message); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if message.ApplicationID != "" {
		t.Fatalf("ApplicationID = %q after null, want empty", message.ApplicationID)
	}

	message.ApplicationID = "stale"
	if err := json.Unmarshal([]byte(`{}`), &message); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if message.ApplicationID != "" {
		t.Fatalf("ApplicationID = %q after omission, want empty", message.ApplicationID)
	}
}

func TestMessagePositionJSON(t *testing.T) {
	var message Message
	if err := json.Unmarshal([]byte(`{"position":0}`), &message); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if message.Position == nil || *message.Position != 0 {
		t.Fatalf("Position = %#v, want pointer to 0", message.Position)
	}

	if err := json.Unmarshal([]byte(`{"position":42}`), &message); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if message.Position == nil || *message.Position != 42 {
		t.Fatalf("Position = %#v, want pointer to 42", message.Position)
	}

	if err := json.Unmarshal([]byte(`{"position":null}`), &message); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if message.Position != nil {
		t.Fatalf("Position = %#v after null, want nil", message.Position)
	}

	stale := 7
	message.Position = &stale
	if err := json.Unmarshal([]byte(`{}`), &message); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if message.Position != nil {
		t.Fatalf("Position = %#v after omission, want nil", message.Position)
	}
}

func TestMessageRoleSubscriptionDataJSON(t *testing.T) {
	data := []byte(`{"type":25,"role_subscription_data":{"role_subscription_listing_id":"1234567890123456789","tier_name":"Premium","total_months_subscribed":18,"is_renewal":true}}`)

	var message Message
	if err := json.Unmarshal(data, &message); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if message.RoleSubscriptionData == nil {
		t.Fatal("RoleSubscriptionData = nil")
	}
	roleSubscription := message.RoleSubscriptionData
	if roleSubscription.RoleSubscriptionListingID != "1234567890123456789" || roleSubscription.TierName != "Premium" || roleSubscription.TotalMonthsSubscribed != 18 || !roleSubscription.IsRenewal {
		t.Fatalf("RoleSubscriptionData = %#v", roleSubscription)
	}

	if err := json.Unmarshal([]byte(`{"role_subscription_data":{"role_subscription_listing_id":"111","tier_name":"Starter","total_months_subscribed":0,"is_renewal":false}}`), &message); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if message.RoleSubscriptionData == nil || message.RoleSubscriptionData.TotalMonthsSubscribed != 0 || message.RoleSubscriptionData.IsRenewal {
		t.Fatalf("zero-value RoleSubscriptionData = %#v", message.RoleSubscriptionData)
	}
}

func TestMessageRoleSubscriptionDataNullableFields(t *testing.T) {
	message := Message{RoleSubscriptionData: &MessageRoleSubscriptionData{RoleSubscriptionListingID: "stale"}}
	if err := json.Unmarshal([]byte(`{"role_subscription_data":null}`), &message); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if message.RoleSubscriptionData != nil {
		t.Fatalf("RoleSubscriptionData = %#v after null, want nil", message.RoleSubscriptionData)
	}

	message.RoleSubscriptionData = &MessageRoleSubscriptionData{RoleSubscriptionListingID: "stale"}
	if err := json.Unmarshal([]byte(`{}`), &message); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if message.RoleSubscriptionData != nil {
		t.Fatalf("RoleSubscriptionData = %#v after omission, want nil", message.RoleSubscriptionData)
	}
}

func TestMessageResolvedDataJSON(t *testing.T) {
	data := []byte(`{
		"resolved":{
			"users":{"100":{"id":"100","username":"User"}},
			"members":{"100":{"nick":"Nick","roles":["200"],"permissions":"8"}},
			"roles":{"200":{"id":"200","name":"Role","permissions":"8"}},
			"channels":{"300":{"id":"300","name":"channel","type":0,"permissions":"8"}},
			"attachments":{"400":{"id":"400","filename":"file.txt","size":1,"url":"https://example.com/file.txt","proxy_url":"https://example.com/file.txt"}}
		}
	}`)

	var message Message
	if err := json.Unmarshal(data, &message); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if message.Resolved == nil {
		t.Fatal("Resolved = nil")
	}
	resolved := message.Resolved
	if resolved.Users["100"] == nil || resolved.Users["100"].ID != "100" {
		t.Fatalf("resolved users = %#v", resolved.Users)
	}
	if resolved.Members["100"] == nil || resolved.Members["100"].User != resolved.Users["100"] {
		t.Fatalf("resolved member user = %#v, want linked user", resolved.Members["100"])
	}
	if resolved.Roles["200"] == nil || resolved.Roles["200"].ID != "200" {
		t.Fatalf("resolved roles = %#v", resolved.Roles)
	}
	if resolved.Channels["300"] == nil || resolved.Channels["300"].ID != "300" {
		t.Fatalf("resolved channels = %#v", resolved.Channels)
	}
	if resolved.Attachments["400"] == nil || resolved.Attachments["400"].ID != "400" {
		t.Fatalf("resolved attachments = %#v", resolved.Attachments)
	}
}

func TestMessageResolvedDataNullableFields(t *testing.T) {
	message := Message{Resolved: &ComponentInteractionDataResolved{Users: map[string]*User{"stale": {ID: "stale"}}}}
	if err := json.Unmarshal([]byte(`{"resolved":null}`), &message); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if message.Resolved != nil {
		t.Fatalf("Resolved = %#v after null, want nil", message.Resolved)
	}

	message.Resolved = &ComponentInteractionDataResolved{Users: map[string]*User{"stale": {ID: "stale"}}}
	if err := json.Unmarshal([]byte(`{}`), &message); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if message.Resolved != nil {
		t.Fatalf("Resolved = %#v after omission, want nil", message.Resolved)
	}
}

func TestMessageLegacyStickersJSON(t *testing.T) {
	data := []byte(`{
		"sticker_items":[{"id":"item","name":"Wave","format_type":1}],
		"stickers":[{"id":"legacy","name":"Wave","description":null,"tags":"wave","type":1,"format_type":1}]
	}`)

	var message Message
	if err := json.Unmarshal(data, &message); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if len(message.StickerItems) != 1 || message.StickerItems[0] == nil || message.StickerItems[0].ID != "item" {
		t.Fatalf("StickerItems = %#v", message.StickerItems)
	}
	if len(message.Stickers) != 1 || message.Stickers[0] == nil || message.Stickers[0].ID != "legacy" || message.Stickers[0].Type != StickerTypeStandard {
		t.Fatalf("Stickers = %#v", message.Stickers)
	}
}

func TestMessageLegacyStickersNullableFields(t *testing.T) {
	message := Message{Stickers: []*Sticker{{ID: "stale"}}}
	if err := json.Unmarshal([]byte(`{"stickers":null}`), &message); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if message.Stickers != nil {
		t.Fatalf("Stickers = %#v after null, want nil", message.Stickers)
	}

	message.Stickers = []*Sticker{{ID: "stale"}}
	if err := json.Unmarshal([]byte(`{}`), &message); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if message.Stickers != nil {
		t.Fatalf("Stickers = %#v after omission, want nil", message.Stickers)
	}
}

func TestBaseThemeTypeValues(t *testing.T) {
	tests := []struct {
		theme BaseThemeType
		want  int
	}{
		{theme: BaseThemeTypeUnset, want: 0},
		{theme: BaseThemeTypeDark, want: 1},
		{theme: BaseThemeTypeLight, want: 2},
		{theme: BaseThemeTypeDarker, want: 3},
		{theme: BaseThemeTypeMidnight, want: 4},
	}

	for _, tt := range tests {
		if got := int(tt.theme); got != tt.want {
			t.Errorf("theme = %d, want %d", got, tt.want)
		}
	}
}

func TestMessageValueMarshalJSONIncludesComponents(t *testing.T) {
	m := Message{
		ID: "811736565172011001",
		Components: []MessageComponent{
			ActionsRow{
				Components: []MessageComponent{
					Button{
						Label:    "Open",
						Style:    PrimaryButton,
						CustomID: "open-ticket",
					},
				},
			},
		},
	}

	data, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("Marshal() error = %v", err)
	}
	if !strings.Contains(string(data), `"custom_id":"open-ticket"`) {
		t.Fatalf("Marshal() = %s, want components included", data)
	}
}

func TestEventStructsMarshalWithNilMessage(t *testing.T) {
	tests := []struct {
		name  string
		event interface{}
	}{
		{name: "message create", event: &MessageCreate{}},
		{name: "message update", event: &MessageUpdate{}},
		{name: "message delete", event: &MessageDelete{}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("Marshal panicked: %v", r)
				}
			}()

			data, err := json.Marshal(tt.event)
			if err != nil {
				t.Fatalf("Marshal() error = %v", err)
			}
			if string(data) != "{}" {
				t.Fatalf("Marshal() = %s, want {}", data)
			}
		})
	}
}

func TestMessageEmbedComponentsUnmarshal(t *testing.T) {
	var m Message
	err := json.Unmarshal([]byte(`{
		"id":"message",
		"channel_id":"channel",
		"content":"https://watchanimeattheoffice.com/posts/version2",
		"embeds":[
			{
				"type":"components",
				"url":"https://watchanimeattheoffice.com/posts/version2",
				"components":[
					{
						"type":17,
						"id":1,
						"accent_color":1752220,
						"spoiler":false,
						"components":[
							{
								"type":9,
								"components":[{"type":10,"content":"# New version out!"}],
								"accessory":{"type":2,"style":5,"url":"https://watchanimeattheoffice.com/posts/version2","label":"Open"}
							},
							{
								"type":12,
								"items":[
									{"media":{"url":"https://watchanimeattheoffice.com/photos/1.png","proxy_url":"https://media.discordapp.net/1.png","width":1280,"height":720,"content_type":"image/png"},"description":"The main character entering the dungeon"},
									{"media":{"url":"https://watchanimeattheoffice.com/photos/2.png"}}
								]
							},
							{"type":14,"spacing":1},
							{
								"type":1,
								"components":[
									{"type":2,"style":5,"url":"https://watchanimeattheoffice.com/store","label":"Store"},
									{"type":2,"style":5,"url":"https://watchanimeattheoffice.com/community","label":"Community"},
									{"type":25,"groups":[{"components":[
										{"type":26,"style":3,"label":"Docs","url":"https://example.com/docs"}
									]}]}
								]
							},
							{
								"type":9,
								"components":[{"type":10,"content":"Who could this be?"}],
								"accessory":{"type":11,"media":{"url":"https://watchanimeattheoffice.com/new-boss.png"},"spoiler":true}
							},
							{"type":24,"items":[{"label":"Details","components":[{"type":10,"content":"Coming soon"}]}]}
						]
					}
				]
			},
			{"type":"rich","title":"Plain embed"}
		]
	}`), &m)
	if err != nil {
		t.Fatalf("json.Unmarshal returned error: %v", err)
	}
	if len(m.Embeds) != 2 {
		t.Fatalf("len(Embeds) = %d, want 2", len(m.Embeds))
	}

	embed := m.Embeds[0]
	if embed.Type != EmbedTypeComponents {
		t.Fatalf("embed.Type = %q, want %q", embed.Type, EmbedTypeComponents)
	}
	if embed.URL != "https://watchanimeattheoffice.com/posts/version2" {
		t.Fatalf("embed.URL = %q", embed.URL)
	}
	if len(embed.Components) != 1 {
		t.Fatalf("len(embed.Components) = %d, want 1", len(embed.Components))
	}

	container, ok := embed.Components[0].(*Container)
	if !ok {
		t.Fatalf("embed component type = %T, want *Container", embed.Components[0])
	}
	if container.ID != 1 || container.AccentColor == nil || *container.AccentColor != 1752220 {
		t.Fatalf("container = %#v, want id 1 with accent color 1752220", container)
	}
	if len(container.Components) != 6 {
		t.Fatalf("len(container.Components) = %d, want 6", len(container.Components))
	}

	section, ok := container.Components[0].(*Section)
	if !ok {
		t.Fatalf("container.Components[0] type = %T, want *Section", container.Components[0])
	}
	text, ok := section.Components[0].(*TextDisplay)
	if !ok || text.Content != "# New version out!" {
		t.Fatalf("section text = %#v, want TextDisplay with heading", section.Components[0])
	}
	open, ok := section.Accessory.(*Button)
	if !ok || open.Style != LinkButton || open.URL != "https://watchanimeattheoffice.com/posts/version2" || open.Label != "Open" {
		t.Fatalf("section accessory = %#v, want link Button labelled Open", section.Accessory)
	}

	gallery, ok := container.Components[1].(*MediaGallery)
	if !ok {
		t.Fatalf("container.Components[1] type = %T, want *MediaGallery", container.Components[1])
	}
	if len(gallery.Items) != 2 {
		t.Fatalf("len(gallery.Items) = %d, want 2", len(gallery.Items))
	}
	media := gallery.Items[0].Media
	if media.ProxyURL != "https://media.discordapp.net/1.png" || media.Width != 1280 || media.Height != 720 || media.ContentType != "image/png" {
		t.Fatalf("gallery.Items[0].Media = %#v, want unfurled media fields", media)
	}
	if gallery.Items[0].Description == nil || *gallery.Items[0].Description != "The main character entering the dungeon" {
		t.Fatalf("gallery.Items[0].Description = %v", gallery.Items[0].Description)
	}

	separator, ok := container.Components[2].(*Separator)
	if !ok || separator.Spacing == nil || *separator.Spacing != SeparatorSpacingSizeSmall {
		t.Fatalf("container.Components[2] = %#v, want small Separator", container.Components[2])
	}

	row, ok := container.Components[3].(*ActionsRow)
	if !ok || len(row.Components) != 3 {
		t.Fatalf("container.Components[3] = %#v, want ActionsRow with 2 buttons and a menu", container.Components[3])
	}
	store, ok := row.Components[0].(*Button)
	if !ok || store.Style != LinkButton || store.URL != "https://watchanimeattheoffice.com/store" || store.Label != "Store" {
		t.Fatalf("row.Components[0] = %#v, want Store link Button", row.Components[0])
	}

	menu, ok := row.Components[2].(*OverflowMenu)
	if !ok || len(menu.Groups) != 1 || len(menu.Groups[0].Components) != 1 {
		t.Fatalf("expected an overflow menu with one link, got %#v", row.Components[2])
	}
	link := menu.Groups[0].Components[0]
	if link.Style != MenuActionItemStyleLink || link.URL != "https://example.com/docs" || link.CustomID != "" {
		t.Fatalf("unexpected menu link: %#v", link)
	}

	boss, ok := container.Components[4].(*Section)
	if !ok {
		t.Fatalf("container.Components[4] type = %T, want *Section", container.Components[4])
	}
	thumbnail, ok := boss.Accessory.(*Thumbnail)
	if !ok || !thumbnail.Spoiler || thumbnail.Media.URL != "https://watchanimeattheoffice.com/new-boss.png" {
		t.Fatalf("section accessory = %#v, want spoilered Thumbnail", boss.Accessory)
	}

	details, ok := container.Components[5].(*Collapsible)
	if !ok || len(details.Items) != 1 || len(details.Items[0].Components) != 1 {
		t.Fatalf("expected a collapsible with one child, got %#v", container.Components[5])
	}
	child, ok := details.Items[0].Components[0].(*TextDisplay)
	if !ok || child.Content != "Coming soon" {
		t.Fatalf("unexpected collapsible child: %#v", details.Items[0].Components[0])
	}

	plain := m.Embeds[1]
	if plain.Type != EmbedTypeRich || plain.Title != "Plain embed" {
		t.Fatalf("plain embed = %#v, want rich embed titled Plain embed", plain)
	}
	if plain.Components != nil {
		t.Fatalf("plain.Components = %#v, want nil when omitted", plain.Components)
	}
}

func TestMessageEmbedComponentsMarshal(t *testing.T) {
	plain, err := json.Marshal(&MessageEmbed{Type: EmbedTypeRich, Title: "Plain embed"})
	if err != nil {
		t.Fatalf("json.Marshal returned error: %v", err)
	}
	if strings.Contains(string(plain), `"components"`) {
		t.Fatalf("plain embed JSON = %s, want no components key", plain)
	}

	accent := 5793266
	data, err := json.Marshal(&MessageEmbed{
		Type: EmbedTypeComponents,
		Components: []MessageComponent{
			Container{
				AccentColor: &accent,
				Components: []MessageComponent{
					TextDisplay{Content: "# Patch Notes"},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("json.Marshal returned error: %v", err)
	}

	var embed MessageEmbed
	if err := json.Unmarshal(data, &embed); err != nil {
		t.Fatalf("json.Unmarshal returned error: %v", err)
	}
	if embed.Type != EmbedTypeComponents {
		t.Fatalf("embed.Type = %q, want %q", embed.Type, EmbedTypeComponents)
	}
	if len(embed.Components) != 1 {
		t.Fatalf("len(embed.Components) = %d, want 1", len(embed.Components))
	}
	container, ok := embed.Components[0].(*Container)
	if !ok {
		t.Fatalf("embed component type = %T, want *Container", embed.Components[0])
	}
	if container.AccentColor == nil || *container.AccentColor != accent {
		t.Fatalf("container.AccentColor = %v, want %d", container.AccentColor, accent)
	}
	if len(container.Components) != 1 {
		t.Fatalf("len(container.Components) = %d, want 1", len(container.Components))
	}
	text, ok := container.Components[0].(*TextDisplay)
	if !ok || text.Content != "# Patch Notes" {
		t.Fatalf("container.Components[0] = %#v, want TextDisplay with Patch Notes", container.Components[0])
	}
}

func TestInteractionRespondPreservesExplicitNullAllowedMentions(t *testing.T) {
	tests := []struct {
		name         string
		responseType InteractionResponseType
		mentions     *MessageAllowedMentions
		set          bool
		want         string
	}{
		{"update_null", InteractionResponseUpdateMessage, nil, true, `null`},
		{"update_omitted", InteractionResponseUpdateMessage, nil, false, `{"parse":["everyone"],"replied_user":false}`},
		{"update_policy", InteractionResponseUpdateMessage, &MessageAllowedMentions{Parse: []AllowedMentionType{}}, true, `{"parse":[],"replied_user":false}`},
		{"create_ignores_update_flag", InteractionResponseChannelMessageWithSource, nil, true, `{"parse":["everyone"],"replied_user":false}`},
	}
	for _, tt := range tests {
		for _, withResponse := range []bool{false, true} {
			for _, withFile := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/response=%t/file=%t", tt.name, withResponse, withFile), func(t *testing.T) {
					s, err := New("")
					if err != nil {
						t.Fatal(err)
					}
					s.AllowedMentions = &MessageAllowedMentions{Parse: []AllowedMentionType{AllowedMentionTypeEveryone}}
					response := &InteractionResponse{
						Type: tt.responseType,
						Data: &InteractionResponseData{Content: "updated", AllowedMentions: tt.mentions, AllowedMentionsSet: tt.set},
					}
					if withFile {
						response.Data.Files = []*File{{Name: "note.txt", Reader: strings.NewReader("attachment")}}
					}
					var payload []byte
					requests := 0
					s.Client.Transport = roundTripperFunc(func(r *http.Request) (*http.Response, error) {
						requests++
						if withFile {
							if err := r.ParseMultipartForm(1 << 20); err != nil {
								return nil, err
							}
							defer func() {
								if err := r.MultipartForm.RemoveAll(); err != nil {
									t.Error(err)
								}
							}()
							payload = []byte(r.FormValue("payload_json"))
						} else {
							var err error
							payload, err = io.ReadAll(r.Body)
							if err != nil {
								return nil, err
							}
						}
						return &http.Response{
							StatusCode: http.StatusOK,
							Header:     make(http.Header),
							Body:       io.NopCloser(strings.NewReader(`{"interaction":{"id":"interaction","type":3}}`)),
						}, nil
					})
					interaction := &Interaction{ID: "interaction", Token: "token"}
					if withResponse {
						_, err = s.InteractionRespondWithResponse(interaction, response)
					} else {
						err = s.InteractionRespond(interaction, response)
					}
					if err != nil {
						t.Fatal(err)
					}
					if requests != 1 {
						t.Fatalf("requests = %d, want 1", requests)
					}
					var got struct {
						Type InteractionResponseType `json:"type"`
						Data struct {
							Content         string          `json:"content"`
							AllowedMentions json.RawMessage `json:"allowed_mentions"`
						} `json:"data"`
					}
					if err := json.Unmarshal(payload, &got); err != nil {
						t.Fatal(err)
					}
					if got.Type != tt.responseType || got.Data.Content != "updated" {
						t.Fatalf("unexpected response payload: %s", payload)
					}
					assertJSONEqual(t, got.Data.AllowedMentions, []byte(tt.want))
					if response.Data.AllowedMentions != tt.mentions || response.Data.AllowedMentionsSet != tt.set {
						t.Fatal("request changed caller mention settings")
					}
				})
			}
		}
	}
}

func TestMessageInteractionLinksMemberUser(t *testing.T) {
	var m Message
	err := json.Unmarshal([]byte(`{
		"id":"message",
		"channel_id":"channel",
		"guild_id":"guild",
		"author":{"id":"bot","username":"Bot"},
		"interaction":{
			"id":"interaction",
			"type":2,
			"name":"command",
			"user":{"id":"user","username":"User"},
			"member":{"roles":["role"],"nick":"Nick"}
		}
	}`), &m)
	if err != nil {
		t.Fatalf("json.Unmarshal returned error: %v", err)
	}
	if m.Interaction == nil {
		t.Fatal("Interaction is nil")
	}
	if m.Interaction.Member == nil {
		t.Fatal("Interaction.Member is nil")
	}
	if m.Interaction.Member.User != m.Interaction.User {
		t.Fatal("Interaction.Member.User was not linked to Interaction.User")
	}
	if m.Interaction.Member.GuildID != "guild" {
		t.Fatalf("Interaction.Member.GuildID = %q, want guild", m.Interaction.Member.GuildID)
	}
	if mention := m.Interaction.Member.Mention(); mention != "<@!user>" {
		t.Fatalf("Interaction.Member.Mention() = %q, want %q", mention, "<@!user>")
	}
	if displayName := m.Interaction.Member.DisplayName(); displayName != "Nick" {
		t.Fatalf("Interaction.Member.DisplayName() = %q, want Nick", displayName)
	}
}

func TestMessageEmbedAudioUnmarshal(t *testing.T) {
	data := []byte(`{
		"id": "1",
		"channel_id": "2",
		"content": "https://cdn.example.com/track.mp3",
		"embeds": [{
			"type": "audio",
			"url": "https://cdn.example.com/track.mp3",
			"audio": {
				"url": "https://cdn.example.com/track.mp3",
				"proxy_url": "https://media.discordapp.net/external/abc/track.mp3",
				"content_type": "audio/mpeg",
				"description": "Track"
			}
		}]
	}`)

	var m Message
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("json.Unmarshal returned error: %v", err)
	}
	if len(m.Embeds) != 1 {
		t.Fatalf("len(m.Embeds) = %d, want 1", len(m.Embeds))
	}
	embed := m.Embeds[0]
	if embed.Type != EmbedTypeAudio {
		t.Fatalf("embed.Type = %q, want %q", embed.Type, EmbedTypeAudio)
	}
	want := MessageEmbedAudio{
		URL:         "https://cdn.example.com/track.mp3",
		ProxyURL:    "https://media.discordapp.net/external/abc/track.mp3",
		ContentType: "audio/mpeg",
		Description: "Track",
	}
	if embed.Audio == nil || *embed.Audio != want {
		t.Fatalf("embed.Audio = %#v, want %#v", embed.Audio, want)
	}

	out, err := json.Marshal(&MessageEmbed{Type: EmbedTypeRich, Title: "No audio"})
	if err != nil {
		t.Fatalf("json.Marshal returned error: %v", err)
	}
	if strings.Contains(string(out), `"audio"`) {
		t.Fatalf("embed JSON = %s, want no audio key when unset", out)
	}
}

func TestMessageEmbedMediaFieldsUnmarshal(t *testing.T) {
	data := []byte(`{
		"id": "1",
		"channel_id": "2",
		"embeds": [{
			"type": "gifv",
			"url": "https://example.com/cat",
			"image": {
				"url": "https://example.com/cat.gif",
				"proxy_url": "https://media.discordapp.net/external/a/cat.gif",
				"width": 320,
				"height": 240,
				"content_type": "image/gif",
				"placeholder": "3PcNNYSFeXh/k0oABQAAAAAAAAAA",
				"placeholder_version": 1,
				"description": "A cat",
				"flags": 32
			},
			"thumbnail": {
				"url": "https://example.com/cat.png",
				"proxy_url": "https://media.discordapp.net/external/b/cat.png",
				"content_type": "image/png",
				"placeholder": "1QcSHQRnh493V4dIh4eXh1h4kJUI",
				"placeholder_version": 1,
				"description": "Cat thumbnail"
			},
			"video": {
				"url": "https://example.com/cat.mp4",
				"proxy_url": "https://media.discordapp.net/external/c/cat.mp4",
				"width": 320,
				"height": 240,
				"content_type": "video/mp4",
				"placeholder": "3PcNNYSFeXh/k0oABQAAAAAAAAAA",
				"placeholder_version": 1,
				"description": "Cat video",
				"flags": 32
			}
		}]
	}`)

	var m Message
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("json.Unmarshal returned error: %v", err)
	}
	if len(m.Embeds) != 1 {
		t.Fatalf("len(m.Embeds) = %d, want 1", len(m.Embeds))
	}
	embed := m.Embeds[0]

	wantImage := MessageEmbedImage{
		URL:                "https://example.com/cat.gif",
		ProxyURL:           "https://media.discordapp.net/external/a/cat.gif",
		Width:              320,
		Height:             240,
		ContentType:        "image/gif",
		Placeholder:        "3PcNNYSFeXh/k0oABQAAAAAAAAAA",
		PlaceholderVersion: 1,
		Description:        "A cat",
		Flags:              MessageEmbedMediaFlagsIsAnimated,
	}
	if embed.Image == nil || *embed.Image != wantImage {
		t.Fatalf("embed.Image = %#v, want %#v", embed.Image, wantImage)
	}

	wantThumbnail := MessageEmbedThumbnail{
		URL:                "https://example.com/cat.png",
		ProxyURL:           "https://media.discordapp.net/external/b/cat.png",
		ContentType:        "image/png",
		Placeholder:        "1QcSHQRnh493V4dIh4eXh1h4kJUI",
		PlaceholderVersion: 1,
		Description:        "Cat thumbnail",
	}
	if embed.Thumbnail == nil || *embed.Thumbnail != wantThumbnail {
		t.Fatalf("embed.Thumbnail = %#v, want %#v", embed.Thumbnail, wantThumbnail)
	}

	wantVideo := MessageEmbedVideo{
		URL:                "https://example.com/cat.mp4",
		ProxyURL:           "https://media.discordapp.net/external/c/cat.mp4",
		Width:              320,
		Height:             240,
		ContentType:        "video/mp4",
		Placeholder:        "3PcNNYSFeXh/k0oABQAAAAAAAAAA",
		PlaceholderVersion: 1,
		Description:        "Cat video",
		Flags:              MessageEmbedMediaFlagsIsAnimated,
	}
	if embed.Video == nil || *embed.Video != wantVideo {
		t.Fatalf("embed.Video = %#v, want %#v", embed.Video, wantVideo)
	}
}

func TestMessageEmbedMediaFieldsMarshalOmitEmpty(t *testing.T) {
	out, err := json.Marshal(&MessageEmbed{
		Image:     &MessageEmbedImage{URL: "https://example.com/a.png"},
		Thumbnail: &MessageEmbedThumbnail{URL: "https://example.com/b.png"},
		Video:     &MessageEmbedVideo{URL: "https://example.com/c.mp4"},
	})
	if err != nil {
		t.Fatalf("json.Marshal returned error: %v", err)
	}
	for _, key := range []string{`"content_type"`, `"placeholder"`, `"placeholder_version"`, `"description"`, `"flags"`, `"proxy_url"`} {
		if strings.Contains(string(out), key) {
			t.Fatalf("embed JSON = %s, want no %s key when unset", out, key)
		}
	}
}

func TestMessageActorJSON(t *testing.T) {
	var message Message
	if err := json.Unmarshal([]byte(`{
		"id":"1","channel_id":"2","type":7,
		"author":{"id":"3","username":"new-bot","bot":true},
		"actor":{"id":"4","username":"installer"}
	}`), &message); err != nil {
		t.Fatalf("json.Unmarshal returned error: %v", err)
	}
	if message.Type != MessageTypeGuildMemberJoin || message.Author == nil || message.Author.ID != "3" {
		t.Fatalf("message = %#v, want a join message authored by the bot", message)
	}
	if message.Actor == nil || message.Actor.ID != "4" || message.Actor.Username != "installer" {
		t.Fatalf("Actor = %#v, want the user who added the bot", message.Actor)
	}

	out, err := json.Marshal(&Message{ID: "1"})
	if err != nil {
		t.Fatalf("json.Marshal returned error: %v", err)
	}
	if strings.Contains(string(out), `"actor"`) {
		t.Fatalf("message JSON = %s, want no actor key when unset", out)
	}
}
