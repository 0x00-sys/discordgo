package discordgo

import (
	"encoding/json"
)

// This file contains all the possible structs that can be
// handled by AddHandler/EventHandler.
// DO NOT ADD ANYTHING BUT EVENT HANDLER STRUCTS TO THIS FILE.
//go:generate go run tools/cmd/eventhandlers/main.go

// Connect is the data for a Connect event.
// This is a synthetic event and is not dispatched by Discord.
type Connect struct{}

// Disconnect is the data for a Disconnect event.
// This is a synthetic event and is not dispatched by Discord.
type Disconnect struct{}

// TerminalDisconnect is the data for a TerminalDisconnect event. It is
// dispatched when the gateway closes the session with a code it cannot
// recover from (4004, 4010-4014). After it, the session does not reconnect
// by itself; call Open to start a new one. A close like this during Open is
// returned by Open instead. It is dispatched even when ShouldReconnectOnError
// is false, and other close codes never dispatch it. Unless SyncEvents is
// set, its handlers may run before those of the Disconnect for the same close.
// This is a synthetic event and is not dispatched by Discord.
type TerminalDisconnect struct {
	// CloseCode is the gateway close code that ended the session.
	CloseCode int
	// Err is the error that ended the session.
	Err error
}

// RateLimit is the data for a RateLimit event.
// This is a synthetic event and is not dispatched by Discord.
type RateLimit struct {
	*TooManyRequests
	URL string
}

// RateLimited is the data for a RateLimited gateway event.
type RateLimited struct {
	Opcode     int              `json:"opcode"`
	RetryAfter float64          `json:"retry_after"`
	Meta       *RateLimitedMeta `json:"meta"`
}

// RateLimitedMeta is metadata for a gateway rate limit event.
type RateLimitedMeta struct {
	GuildID string `json:"guild_id"`
	Nonce   string `json:"nonce,omitempty"`
}

// Event provides a basic initial struct for all websocket events.
type Event struct {
	Operation int             `json:"op"`
	Sequence  int64           `json:"s"`
	Type      string          `json:"t"`
	RawData   json.RawMessage `json:"d"`
	// Struct contains one of the other types in this file.
	Struct interface{} `json:"-"`
}

// A Ready stores all data for the websocket READY event.
type Ready struct {
	Version          int          `json:"v"`
	SessionID        string       `json:"session_id"`
	User             *User        `json:"user"`
	Shard            *[2]int      `json:"shard"`
	ResumeGatewayURL string       `json:"resume_gateway_url"`
	Application      *Application `json:"application"`
	Guilds           []*Guild     `json:"guilds"`
	PrivateChannels  []*Channel   `json:"private_channels"`
}

// ChannelCreate is the data for a ChannelCreate event.
type ChannelCreate struct {
	*Channel
}

// ChannelUpdate is the data for a ChannelUpdate event.
type ChannelUpdate struct {
	*Channel
	BeforeUpdate *Channel `json:"-"`
}

// ChannelDelete is the data for a ChannelDelete event.
type ChannelDelete struct {
	*Channel
	BeforeDelete *Channel `json:"-"`
}

// ChannelInfo is the data for a ChannelInfo event.
type ChannelInfo struct {
	GuildID  string                `json:"guild_id"`
	Channels []*ChannelInfoChannel `json:"channels"`
}

// ChannelInfoChannel stores ephemeral channel data returned by ChannelInfo events.
type ChannelInfoChannel struct {
	ID             string  `json:"id"`
	Status         *string `json:"status"`
	VoiceStartTime *int64  `json:"voice_start_time"`
}

// VoiceChannelStatusUpdate is the data for a VoiceChannelStatusUpdate event.
type VoiceChannelStatusUpdate struct {
	ID      string  `json:"id"`
	GuildID string  `json:"guild_id"`
	Status  *string `json:"status"`
}

// VoiceChannelStartTimeUpdate is the data for a VoiceChannelStartTimeUpdate event.
type VoiceChannelStartTimeUpdate struct {
	ID             string `json:"id"`
	GuildID        string `json:"guild_id"`
	VoiceStartTime *int64 `json:"voice_start_time"`
}

// ChannelPinsUpdate stores data for a ChannelPinsUpdate event.
type ChannelPinsUpdate struct {
	LastPinTimestamp string `json:"last_pin_timestamp"`
	ChannelID        string `json:"channel_id"`
	GuildID          string `json:"guild_id,omitempty"`
}

// ThreadCreate is the data for a ThreadCreate event.
type ThreadCreate struct {
	*Channel
	NewlyCreated bool `json:"newly_created"`
}

// ThreadUpdate is the data for a ThreadUpdate event.
type ThreadUpdate struct {
	*Channel
	BeforeUpdate *Channel `json:"-"`
}

// ThreadDelete is the data for a ThreadDelete event.
type ThreadDelete struct {
	*Channel
	BeforeDelete *Channel `json:"-"`
}

// ThreadListSync is the data for a ThreadListSync event.
type ThreadListSync struct {
	// The id of the guild
	GuildID string `json:"guild_id"`
	// The parent channel ids whose threads are being synced.
	// If omitted, then threads were synced for the entire guild.
	// This array may contain channel_ids that have no active threads as well, so you know to clear that data.
	ChannelIDs []string `json:"channel_ids"`
	// All active threads in the given channels that the current user can access
	Threads []*Channel `json:"threads"`
	// All thread member objects from the synced threads for the current user,
	// indicating which threads the current user has been added to
	Members []*ThreadMember `json:"members"`
}

// ThreadMemberUpdate is the data for a ThreadMemberUpdate event.
type ThreadMemberUpdate struct {
	*ThreadMember
	GuildID string `json:"guild_id"`
}

// ThreadMembersUpdate is the data for a ThreadMembersUpdate event.
type ThreadMembersUpdate struct {
	ID             string              `json:"id"`
	GuildID        string              `json:"guild_id"`
	MemberCount    int                 `json:"member_count"`
	AddedMembers   []AddedThreadMember `json:"added_members"`
	RemovedMembers []string            `json:"removed_member_ids"`
}

// GuildCreate is the data for a GuildCreate event.
type GuildCreate struct {
	*Guild
}

// GuildUpdate is the data for a GuildUpdate event.
type GuildUpdate struct {
	*Guild
}

// GuildDelete is the data for a GuildDelete event.
type GuildDelete struct {
	*Guild
	BeforeDelete *Guild `json:"-"`
}

// GuildBanAdd is the data for a GuildBanAdd event.
type GuildBanAdd struct {
	User    *User  `json:"user"`
	GuildID string `json:"guild_id"`
}

// GuildBanRemove is the data for a GuildBanRemove event.
type GuildBanRemove struct {
	User    *User  `json:"user"`
	GuildID string `json:"guild_id"`
}

// GuildMemberAdd is the data for a GuildMemberAdd event.
type GuildMemberAdd struct {
	*Member
}

// UnmarshalJSON is a helper function to unmarshal GuildMemberAdd object.
// It keeps the embedded Member's UnmarshalJSON from being promoted onto a nil Member.
func (e *GuildMemberAdd) UnmarshalJSON(b []byte) error {
	return json.Unmarshal(b, &e.Member)
}

// GuildMemberUpdate is the data for a GuildMemberUpdate event.
type GuildMemberUpdate struct {
	*Member
	BeforeUpdate *Member `json:"-"`

	// Omission is distinct from an explicit nickname clear or pending=false.
	nickMissing    bool
	pendingMissing bool
}

// UnmarshalJSON is a helper function to unmarshal GuildMemberUpdate object.
// It keeps the embedded Member's UnmarshalJSON from being promoted onto a nil Member.
func (e *GuildMemberUpdate) UnmarshalJSON(b []byte) error {
	if err := json.Unmarshal(b, &e.Member); err != nil {
		return err
	}
	var fields struct {
		Nick    json.RawMessage `json:"nick"`
		Pending json.RawMessage `json:"pending"`
	}
	if err := json.Unmarshal(b, &fields); err != nil {
		return err
	}
	e.nickMissing = len(fields.Nick) == 0
	e.pendingMissing = len(fields.Pending) == 0
	return nil
}

// GuildMemberRemove is the data for a GuildMemberRemove event.
type GuildMemberRemove struct {
	*Member
	BeforeDelete *Member `json:"-"`
}

// UnmarshalJSON is a helper function to unmarshal GuildMemberRemove object.
// It keeps the embedded Member's UnmarshalJSON from being promoted onto a nil Member.
func (e *GuildMemberRemove) UnmarshalJSON(b []byte) error {
	return json.Unmarshal(b, &e.Member)
}

// GuildRoleCreate is the data for a GuildRoleCreate event.
type GuildRoleCreate struct {
	*GuildRole
}

// GuildRoleUpdate is the data for a GuildRoleUpdate event.
type GuildRoleUpdate struct {
	*GuildRole
	BeforeUpdate *Role `json:"-"`
}

// A GuildRoleDelete is the data for a GuildRoleDelete event.
type GuildRoleDelete struct {
	RoleID       string `json:"role_id"`
	GuildID      string `json:"guild_id"`
	BeforeDelete *Role  `json:"-"`
}

// A GuildEmojisUpdate is the data for a guild emoji update event.
type GuildEmojisUpdate struct {
	GuildID string   `json:"guild_id"`
	Emojis  []*Emoji `json:"emojis"`
}

// A GuildStickersUpdate is the data for a GuildStickersUpdate event.
type GuildStickersUpdate struct {
	GuildID  string     `json:"guild_id"`
	Stickers []*Sticker `json:"stickers"`
}

// GuildSoundboardSoundCreate is the data for a GuildSoundboardSoundCreate event.
type GuildSoundboardSoundCreate struct {
	*SoundboardSound
}

// GuildSoundboardSoundUpdate is the data for a GuildSoundboardSoundUpdate event.
type GuildSoundboardSoundUpdate struct {
	*SoundboardSound
	// BeforeUpdate will be nil if the sound was not previously cached in the state cache.
	BeforeUpdate *SoundboardSound `json:"-"`
}

// GuildSoundboardSoundDelete is the data for a GuildSoundboardSoundDelete event.
type GuildSoundboardSoundDelete struct {
	SoundID string `json:"sound_id"`
	GuildID string `json:"guild_id"`
	// BeforeDelete will be nil if the sound was not previously cached in the state cache.
	BeforeDelete *SoundboardSound `json:"-"`
}

// GuildSoundboardSoundsUpdate is the data for a GuildSoundboardSoundsUpdate event.
type GuildSoundboardSoundsUpdate struct {
	SoundboardSounds []*SoundboardSound `json:"soundboard_sounds"`
	GuildID          string             `json:"guild_id"`
}

// SoundboardSounds is the data for a SoundboardSounds event.
type SoundboardSounds struct {
	SoundboardSounds []*SoundboardSound `json:"soundboard_sounds"`
	GuildID          string             `json:"guild_id"`
}

// A GuildMembersChunk is the data for a GuildMembersChunk event.
type GuildMembersChunk struct {
	GuildID    string      `json:"guild_id"`
	Members    []*Member   `json:"members"`
	ChunkIndex int         `json:"chunk_index"`
	ChunkCount int         `json:"chunk_count"`
	NotFound   []string    `json:"not_found,omitempty"`
	Presences  []*Presence `json:"presences,omitempty"`
	Nonce      string      `json:"nonce,omitempty"`
}

// GuildIntegrationsUpdate is the data for a GuildIntegrationsUpdate event.
type GuildIntegrationsUpdate struct {
	GuildID string `json:"guild_id"`
}

// StageInstanceEventCreate is the data for a StageInstanceEventCreate event.
type StageInstanceEventCreate struct {
	*StageInstance
}

// StageInstanceEventUpdate is the data for a StageInstanceEventUpdate event.
type StageInstanceEventUpdate struct {
	*StageInstance
	// BeforeUpdate will be nil if the Stage instance was not previously cached.
	BeforeUpdate *StageInstance `json:"-"`
}

// StageInstanceEventDelete is the data for a StageInstanceEventDelete event.
type StageInstanceEventDelete struct {
	*StageInstance
	// BeforeDelete will be nil if the Stage instance was not previously cached.
	BeforeDelete *StageInstance `json:"-"`
}

// GuildScheduledEventCreate is the data for a GuildScheduledEventCreate event.
type GuildScheduledEventCreate struct {
	*GuildScheduledEvent
}

// GuildScheduledEventUpdate is the data for a GuildScheduledEventUpdate event.
type GuildScheduledEventUpdate struct {
	*GuildScheduledEvent
	// BeforeUpdate will be nil if the scheduled event was not previously cached in the state cache.
	BeforeUpdate *GuildScheduledEvent `json:"-"`

	// Omission is distinct from an explicit subscriber count of zero.
	userCountMissing bool
}

// UnmarshalJSON preserves whether the optional subscriber count was supplied.
func (e *GuildScheduledEventUpdate) UnmarshalJSON(data []byte) error {
	type event GuildScheduledEventUpdate
	e.userCountMissing = false
	if err := json.Unmarshal(data, (*event)(e)); err != nil {
		return err
	}
	var fields struct {
		UserCount json.RawMessage `json:"user_count"`
	}
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	e.userCountMissing = len(fields.UserCount) == 0
	return nil
}

// GuildScheduledEventDelete is the data for a GuildScheduledEventDelete event.
type GuildScheduledEventDelete struct {
	*GuildScheduledEvent
	// BeforeDelete will be nil if the scheduled event was not previously cached in the state cache.
	BeforeDelete *GuildScheduledEvent `json:"-"`
}

// GuildScheduledEventUserAdd is the data for a GuildScheduledEventUserAdd event.
type GuildScheduledEventUserAdd struct {
	GuildScheduledEventID string `json:"guild_scheduled_event_id"`
	UserID                string `json:"user_id"`
	GuildID               string `json:"guild_id"`
}

// GuildScheduledEventUserRemove is the data for a GuildScheduledEventUserRemove event.
type GuildScheduledEventUserRemove struct {
	GuildScheduledEventID string `json:"guild_scheduled_event_id"`
	UserID                string `json:"user_id"`
	GuildID               string `json:"guild_id"`
}

// IntegrationCreate is the data for a IntegrationCreate event.
type IntegrationCreate struct {
	*Integration
	GuildID string `json:"guild_id"`
}

// IntegrationUpdate is the data for a IntegrationUpdate event.
type IntegrationUpdate struct {
	*Integration
	GuildID string `json:"guild_id"`
}

// IntegrationDelete is the data for a IntegrationDelete event.
type IntegrationDelete struct {
	ID            string `json:"id"`
	GuildID       string `json:"guild_id"`
	ApplicationID string `json:"application_id,omitempty"`
}

// MessageCreate is the data for a MessageCreate event.
type MessageCreate struct {
	*Message
}

// UnmarshalJSON is a helper function to unmarshal MessageCreate object.
func (m *MessageCreate) UnmarshalJSON(b []byte) error {
	if err := json.Unmarshal(b, &m.Message); err != nil {
		return err
	}

	linkMessageMemberUser(m.Message)
	return nil
}

// MessageUpdate is the data for a MessageUpdate event.
type MessageUpdate struct {
	*Message
	// BeforeUpdate will be nil if the Message was not previously cached in the state cache.
	BeforeUpdate *Message `json:"-"`
	fields       map[string]json.RawMessage
}

// UnmarshalJSON is a helper function to unmarshal MessageUpdate object.
func (m *MessageUpdate) UnmarshalJSON(b []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(b, &fields); err != nil {
		return err
	}

	var message *Message
	if err := json.Unmarshal(b, &message); err != nil {
		return err
	}

	m.Message = message
	m.fields = fields
	linkMessageMemberUser(m.Message)
	return nil
}

func linkMessageMemberUser(m *Message) {
	if m == nil || m.Member == nil {
		return
	}
	if m.Member.User == nil {
		m.Member.User = m.Author
	}
	if m.Member.GuildID == "" {
		m.Member.GuildID = m.GuildID
	}
}

// MessageDelete is the data for a MessageDelete event.
type MessageDelete struct {
	*Message
	BeforeDelete *Message `json:"-"`
}

// UnmarshalJSON is a helper function to unmarshal MessageDelete object.
func (m *MessageDelete) UnmarshalJSON(b []byte) error {
	return json.Unmarshal(b, &m.Message)
}

// MessageReactionAdd is the data for a MessageReactionAdd event.
type MessageReactionAdd struct {
	*MessageReaction
	Member *Member `json:"member,omitempty"`
}

// MessageReactionRemove is the data for a MessageReactionRemove event.
type MessageReactionRemove struct {
	*MessageReaction
}

// MessageReactionRemoveAll is the data for a MessageReactionRemoveAll event.
type MessageReactionRemoveAll struct {
	*MessageReaction
}

// MessageReactionRemoveEmoji is the data for a MessageReactionRemoveEmoji event.
type MessageReactionRemoveEmoji struct {
	*MessageReaction
}

// PresencesReplace is the data for a PresencesReplace event.
type PresencesReplace []*Presence

// PresenceUpdate is the data for a PresenceUpdate event.
type PresenceUpdate struct {
	Presence
	GuildID string `json:"guild_id"`
}

// UnmarshalJSON retains which nullable fields the partial user supplied.
func (p *PresenceUpdate) UnmarshalJSON(data []byte) error {
	type presenceUpdate PresenceUpdate
	var decoded presenceUpdate
	err := json.Unmarshal(data, &decoded)
	// Gateway handlers also receive partially decoded events after a type error.
	*p = PresenceUpdate(decoded)
	if err != nil {
		return err
	}
	// Most presence updates carry only the user ID. Skip the second pass
	// when the payload cannot contain either key.
	if !presenceMayHaveUserFields(data) {
		return nil
	}
	var fields struct {
		User struct {
			Avatar     json.RawMessage `json:"avatar"`
			GlobalName json.RawMessage `json:"global_name"`
		} `json:"user"`
	}
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	p.avatarPresent = len(fields.User.Avatar) != 0
	p.globalNamePresent = len(fields.User.GlobalName) != 0
	return nil
}

// presenceMayHaveUserFields reports whether data might hold an "avatar" or
// "global_name" key anywhere. encoding/json matches keys case-insensitively,
// so the check ignores ASCII case; no non-ASCII rune folds to a letter of
// either name. Any backslash may be an escaped key, so it also counts. False
// positives only cost the slower full check.
func presenceMayHaveUserFields(data []byte) bool {
	for i := 0; i < len(data); i++ {
		switch data[i] {
		case '\\':
			return true
		case '"':
			rest := data[i+1:]
			if quotedJSONNameFold(rest, "avatar") || quotedJSONNameFold(rest, "global_name") {
				return true
			}
		}
	}
	return false
}

// quotedJSONNameFold reports whether data starts with name, in any ASCII
// case, followed by a closing quote. name must be lower case.
func quotedJSONNameFold(data []byte, name string) bool {
	if len(data) <= len(name) || data[len(name)] != '"' {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := data[i]
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != name[i] {
			return false
		}
	}
	return true
}

// Resumed is the data for a Resumed event.
type Resumed struct {
	Trace []string `json:"_trace"`
}

// TypingStart is the data for a TypingStart event.
type TypingStart struct {
	UserID    string `json:"user_id"`
	ChannelID string `json:"channel_id"`
	GuildID   string `json:"guild_id,omitempty"`
	Timestamp int    `json:"timestamp"`
}

// UserUpdate is the data for a UserUpdate event.
type UserUpdate struct {
	*User
}

// VoiceServerUpdate is the data for a VoiceServerUpdate event.
type VoiceServerUpdate struct {
	Token    string `json:"token"`
	GuildID  string `json:"guild_id"`
	Endpoint string `json:"endpoint"`
}

// VoiceStateUpdate is the data for a VoiceStateUpdate event.
type VoiceStateUpdate struct {
	*VoiceState
	// BeforeUpdate will be nil if the VoiceState was not previously cached in the state cache.
	BeforeUpdate *VoiceState `json:"-"`
}

// VoiceChannelEffectSend is the data for a VoiceChannelEffectSend event.
type VoiceChannelEffectSend struct {
	ChannelID     string  `json:"channel_id"`
	GuildID       string  `json:"guild_id"`
	UserID        string  `json:"user_id"`
	Emoji         *Emoji  `json:"emoji"`
	AnimationType *int    `json:"animation_type"`
	AnimationID   int     `json:"animation_id"`
	SoundID       string  `json:"sound_id"`
	SoundVolume   float64 `json:"sound_volume"`
}

// UnmarshalJSON handles sound_id values encoded as either strings or numbers.
func (v *VoiceChannelEffectSend) UnmarshalJSON(data []byte) error {
	type voiceChannelEffectSend VoiceChannelEffectSend
	temp := struct {
		voiceChannelEffectSend
		SoundID stringNumber `json:"sound_id"`
	}{}
	if err := json.Unmarshal(data, &temp); err != nil {
		return err
	}

	*v = VoiceChannelEffectSend(temp.voiceChannelEffectSend)
	v.SoundID = string(temp.SoundID)
	return nil
}

// MessageDeleteBulk is the data for a MessageDeleteBulk event
type MessageDeleteBulk struct {
	Messages  []string `json:"ids"`
	ChannelID string   `json:"channel_id"`
	GuildID   string   `json:"guild_id"`
}

// WebhooksUpdate is the data for a WebhooksUpdate event
type WebhooksUpdate struct {
	GuildID   string `json:"guild_id"`
	ChannelID string `json:"channel_id"`
}

// InteractionCreate is the data for a InteractionCreate event
type InteractionCreate struct {
	*Interaction
}

// UnmarshalJSON is a helper function to unmarshal Interaction object.
func (i *InteractionCreate) UnmarshalJSON(b []byte) error {
	return json.Unmarshal(b, &i.Interaction)
}

// InviteCreate is the data for a InviteCreate event
type InviteCreate struct {
	*Invite
	ChannelID string `json:"channel_id"`
	GuildID   string `json:"guild_id"`
}

// InviteDelete is the data for a InviteDelete event
type InviteDelete struct {
	ChannelID string `json:"channel_id"`
	GuildID   string `json:"guild_id"`
	Code      string `json:"code"`
}

// ApplicationCommandPermissionsUpdate is the data for an ApplicationCommandPermissionsUpdate event
type ApplicationCommandPermissionsUpdate struct {
	*GuildApplicationCommandPermissions
}

// AutoModerationRuleCreate is the data for an AutoModerationRuleCreate event.
type AutoModerationRuleCreate struct {
	*AutoModerationRule
}

// AutoModerationRuleUpdate is the data for an AutoModerationRuleUpdate event.
type AutoModerationRuleUpdate struct {
	*AutoModerationRule
}

// AutoModerationRuleDelete is the data for an AutoModerationRuleDelete event.
type AutoModerationRuleDelete struct {
	*AutoModerationRule
}

// AutoModerationActionExecution is the data for an AutoModerationActionExecution event.
type AutoModerationActionExecution struct {
	GuildID              string                        `json:"guild_id"`
	Action               AutoModerationAction          `json:"action"`
	RuleID               string                        `json:"rule_id"`
	RuleTriggerType      AutoModerationRuleTriggerType `json:"rule_trigger_type"`
	UserID               string                        `json:"user_id"`
	ChannelID            string                        `json:"channel_id"`
	MessageID            string                        `json:"message_id"`
	AlertSystemMessageID string                        `json:"alert_system_message_id"`
	Content              string                        `json:"content"`
	MatchedKeyword       string                        `json:"matched_keyword"`
	MatchedContent       string                        `json:"matched_content"`
}

// GuildAuditLogEntryCreate is the data for a GuildAuditLogEntryCreate event.
type GuildAuditLogEntryCreate struct {
	*AuditLogEntry
	GuildID string `json:"guild_id"`
}

// MessagePollVoteAdd is the data for a MessagePollVoteAdd event.
type MessagePollVoteAdd struct {
	UserID    string `json:"user_id"`
	ChannelID string `json:"channel_id"`
	MessageID string `json:"message_id"`
	GuildID   string `json:"guild_id,omitempty"`
	AnswerID  int    `json:"answer_id"`
}

// MessagePollVoteRemove is the data for a MessagePollVoteRemove event.
type MessagePollVoteRemove struct {
	UserID    string `json:"user_id"`
	ChannelID string `json:"channel_id"`
	MessageID string `json:"message_id"`
	GuildID   string `json:"guild_id,omitempty"`
	AnswerID  int    `json:"answer_id"`
}

// EntitlementCreate is the data for an EntitlementCreate event.
type EntitlementCreate struct {
	*Entitlement
}

// EntitlementUpdate is the data for an EntitlementUpdate event.
type EntitlementUpdate struct {
	*Entitlement
}

// EntitlementDelete is the data for an EntitlementDelete event.
// NOTE: Entitlements are not deleted when they expire.
type EntitlementDelete struct {
	*Entitlement
}

// SubscriptionCreate is the data for an SubscriptionCreate event.
// https://discord.com/developers/docs/monetization/implementing-app-subscriptions#using-subscription-events-for-the-subscription-lifecycle
type SubscriptionCreate struct {
	*Subscription
}

// SubscriptionUpdate is the data for an SubscriptionUpdate event.
// https://discord.com/developers/docs/monetization/implementing-app-subscriptions#using-subscription-events-for-the-subscription-lifecycle
type SubscriptionUpdate struct {
	*Subscription
}

// SubscriptionDelete is the data for an SubscriptionDelete event.
// https://discord.com/developers/docs/monetization/implementing-app-subscriptions#using-subscription-events-for-the-subscription-lifecycle
type SubscriptionDelete struct {
	*Subscription
}
