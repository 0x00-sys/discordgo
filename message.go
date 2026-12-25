// Discordgo - Discord bindings for Go
// Available at https://github.com/bwmarrin/discordgo

// Copyright 2015-2016 Bruce Marriner <bruce@sqls.net>.  All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// This file contains code related to the Message struct

package discordgo

import (
	"encoding/json"
	"io"
	"regexp"
	"strings"
	"time"
)

// MessageType is the type of Message
// https://discord.com/developers/docs/resources/channel#message-object-message-types
type MessageType int

// Block contains the valid known MessageType values
const (
	MessageTypeDefault                                 MessageType = 0
	MessageTypeRecipientAdd                            MessageType = 1
	MessageTypeRecipientRemove                         MessageType = 2
	MessageTypeCall                                    MessageType = 3
	MessageTypeChannelNameChange                       MessageType = 4
	MessageTypeChannelIconChange                       MessageType = 5
	MessageTypeChannelPinnedMessage                    MessageType = 6
	MessageTypeGuildMemberJoin                         MessageType = 7
	MessageTypeUserPremiumGuildSubscription            MessageType = 8
	MessageTypeUserPremiumGuildSubscriptionTierOne     MessageType = 9
	MessageTypeUserPremiumGuildSubscriptionTierTwo     MessageType = 10
	MessageTypeUserPremiumGuildSubscriptionTierThree   MessageType = 11
	MessageTypeChannelFollowAdd                        MessageType = 12
	MessageTypeGuildDiscoveryDisqualified              MessageType = 14
	MessageTypeGuildDiscoveryRequalified               MessageType = 15
	MessageTypeGuildDiscoveryGracePeriodInitialWarning MessageType = 16
	MessageTypeGuildDiscoveryGracePeriodFinalWarning   MessageType = 17
	MessageTypeThreadCreated                           MessageType = 18
	MessageTypeReply                                   MessageType = 19
	MessageTypeChatInputCommand                        MessageType = 20
	MessageTypeThreadStarterMessage                    MessageType = 21
	MessageTypeGuildInviteReminder                     MessageType = 22
	MessageTypeContextMenuCommand                      MessageType = 23
	MessageTypeAutoModerationAction                    MessageType = 24
	MessageTypeRoleSubscriptionPurchase                MessageType = 25
	MessageTypeInteractionPremiumUpsell                MessageType = 26
	MessageTypeStageStart                              MessageType = 27
	MessageTypeStageEnd                                MessageType = 28
	MessageTypeStageSpeaker                            MessageType = 29
	MessageTypeStageTopic                              MessageType = 31
	MessageTypeGuildApplicationPremiumSubscription     MessageType = 32
	MessageTypeGuildIncidentAlertModeEnabled           MessageType = 36
	MessageTypeGuildIncidentAlertModeDisabled          MessageType = 37
	MessageTypeGuildIncidentReportRaid                 MessageType = 38
	MessageTypeGuildIncidentReportFalseAlarm           MessageType = 39
	MessageTypePurchaseNotification                    MessageType = 44
	MessageTypePollResult                              MessageType = 46
)

// MessageCall contains information about a call associated with a message.
// https://discord.com/developers/docs/resources/message#message-call-object
type MessageCall struct {
	// The IDs of the users who participated in the call.
	Participants []string `json:"participants"`

	// The time when the call ended, if it has ended.
	EndedTimestamp *time.Time `json:"ended_timestamp"`
}

// MessageRoleSubscriptionData contains information about a role subscription purchase or renewal.
// https://discord.com/developers/docs/resources/message#role-subscription-data-object
type MessageRoleSubscriptionData struct {
	// The ID of the SKU and listing the user is subscribed to.
	RoleSubscriptionListingID string `json:"role_subscription_listing_id"`

	// The name of the tier the user is subscribed to.
	TierName string `json:"tier_name"`

	// The cumulative number of months the user has been subscribed.
	TotalMonthsSubscribed int `json:"total_months_subscribed"`

	// Whether the notification is for a renewal rather than a new purchase.
	IsRenewal bool `json:"is_renewal"`
}

// BaseThemeType is the mode of a shared client theme.
// https://discord.com/developers/docs/resources/message#base-theme-types
type BaseThemeType int

// Valid BaseThemeType values.
const (
	// BaseThemeTypeUnset is equivalent to BaseThemeTypeDark.
	BaseThemeTypeUnset BaseThemeType = iota
	BaseThemeTypeDark
	BaseThemeTypeLight
	BaseThemeTypeDarker
	BaseThemeTypeMidnight
)

// MessageSharedClientTheme represents a custom client-side theme shared via a message.
type MessageSharedClientTheme struct {
	// The hexadecimal-encoded colors of the theme. Limited to 5 colors.
	Colors []string `json:"colors"`

	// The direction of the theme's colors. Limited to 360 degrees.
	GradientAngle int `json:"gradient_angle"`

	// The intensity of the theme's colors. Limited to 100.
	BaseMix int `json:"base_mix"`

	// The mode of the theme, if set.
	BaseTheme *BaseThemeType `json:"base_theme,omitempty"`
}

// A Message stores all data related to a specific Discord message.
type Message struct {
	// The ID of the message.
	ID string `json:"id"`

	// The ID of the channel in which the message was sent.
	ChannelID string `json:"channel_id"`

	// The type of channel the message was sent in, if provided by a gateway event.
	ChannelType ChannelType `json:"channel_type,omitempty"`

	// The ID of the guild in which the message was sent.
	GuildID string `json:"guild_id,omitempty"`

	// The content of the message.
	Content string `json:"content"`

	// The time at which the messsage was sent.
	// CAUTION: this field may be removed in a
	// future API version; it is safer to calculate
	// the creation time via the ID.
	Timestamp time.Time `json:"timestamp"`

	// The time at which the last edit of the message
	// occurred, if it has been edited.
	EditedTimestamp *time.Time `json:"edited_timestamp"`

	// The roles mentioned in the message.
	MentionRoles []string `json:"mention_roles"`

	// Whether the message is text-to-speech.
	TTS bool `json:"tts"`

	// Whether the message mentions everyone.
	MentionEveryone bool `json:"mention_everyone"`

	// The author of the message. This is not guaranteed to be a
	// valid user (webhook-sent messages do not possess a full author).
	Author *User `json:"author"`

	// A list of attachments present in the message.
	Attachments []*MessageAttachment `json:"attachments"`

	// A list of components attached to the message.
	// Filled by UnmarshalJSON below; the json tag only affects marshaling.
	Components []MessageComponent `json:"components,omitempty"`

	// A list of embeds present in the message.
	Embeds []*MessageEmbed `json:"embeds"`

	// A list of users mentioned in the message.
	Mentions []*User `json:"mentions"`

	// A list of reactions to the message.
	Reactions []*MessageReactions `json:"reactions"`

	// The nonce used for validating that the message was sent.
	// Discord sends it as either a string or an integer; it is
	// normalized to a string by UnmarshalJSON below to avoid losing
	// precision on large integer nonces.
	Nonce string `json:"nonce,omitempty"`

	// Whether the message is pinned or not.
	Pinned bool `json:"pinned"`

	// The type of the message.
	Type MessageType `json:"type"`

	// The webhook ID of the message, if it was generated by a webhook
	WebhookID string `json:"webhook_id"`

	// Member properties for this message's author,
	// contains only partial information
	Member *Member `json:"member"`

	// Channels specifically mentioned in this message
	// Not all channel mentions in a message will appear in mention_channels.
	// Only textual channels that are visible to everyone in a lurkable guild will ever be included.
	// Only crossposted messages (via Channel Following) currently include mention_channels at all.
	// If no mentions in the message meet these requirements, this field will not be sent.
	MentionChannels []*Channel `json:"mention_channels"`

	// Is sent with Rich Presence-related chat embeds
	Activity *MessageActivity `json:"activity"`

	// Is sent with Rich Presence-related chat embeds
	Application *MessageApplication `json:"application"`

	// The ID of the application associated with an interaction or application-owned webhook message.
	ApplicationID string `json:"application_id"`

	// MessageReference contains reference data sent with crossposted or reply messages.
	// This does not contain the reference *to* this message; this is for when *this* message references another.
	// To generate a reference to this message, use (*Message).Reference().
	MessageReference *MessageReference `json:"message_reference"`

	// The message associated with the message_reference
	// NOTE: This field is only returned for messages with a type of 19 (REPLY) or 21 (THREAD_STARTER_MESSAGE).
	// If the message is a reply but the referenced_message field is not present,
	// the backend did not attempt to fetch the message that was being replied to, so its state is unknown.
	// If the field exists but is null, the referenced message was deleted.
	ReferencedMessage *Message `json:"referenced_message"`

	// The message associated with the message_reference.
	// This is a minimal subset of fields in a message (e.g. Author is excluded)
	// NOTE: This field is only returned when referenced when MessageReference.Type is MessageReferenceTypeForward.
	MessageSnapshots []MessageSnapshot `json:"message_snapshots"`

	// Deprecated, use InteractionMetadata.
	// Is sent when the message is a response to an Interaction, without an existing message.
	// This means responses to message component interactions do not include this property,
	// instead including a MessageReference, as components exist on preexisting messages.
	Interaction *MessageInteraction `json:"interaction"`

	InteractionMetadata *MessageInteractionMetadata `json:"interaction_metadata"`

	// The flags of the message, which describe extra features of a message.
	// This is a combination of bit masks; the presence of a certain permission can
	// be checked by performing a bitwise AND between this int and the flag.
	Flags MessageFlags `json:"flags"`

	// The thread that was started from this message, includes thread member object
	Thread *Channel `json:"thread,omitempty"`

	// An array of StickerItem objects, representing sent stickers, if there were any.
	StickerItems []*StickerItem `json:"sticker_items"`

	// Stickers contains the legacy full sticker objects sent with the message.
	//
	// Deprecated: Use StickerItems instead.
	Stickers []*Sticker `json:"stickers"`

	// The approximate position of the message in a thread.
	Position *int `json:"position"`

	// Data for the role subscription purchase or renewal that prompted the message.
	RoleSubscriptionData *MessageRoleSubscriptionData `json:"role_subscription_data"`

	// Data for users, members, channels, roles, and attachments referenced in the message.
	Resolved *ComponentInteractionDataResolved `json:"resolved"`

	// A poll object.
	Poll *Poll `json:"poll"`

	// The call associated with the message.
	Call *MessageCall `json:"call"`

	// The custom client-side theme shared via the message.
	SharedClientTheme *MessageSharedClientTheme `json:"shared_client_theme"`

	// The user who triggered the message, if not the Author.
	// For example, the user who added the bot for a bot's
	// MessageTypeGuildMemberJoin message.
	Actor *User `json:"actor,omitempty"`
}

// UnmarshalJSON is a helper function to unmarshal the Message.
func (m *Message) UnmarshalJSON(data []byte) error {
	type message Message
	var v struct {
		message
		RawMember     *memberJSON                     `json:"member"`
		RawComponents []unmarshalableMessageComponent `json:"components"`
		RawNonce      stringNumber                    `json:"nonce"`
	}
	err := json.Unmarshal(data, &v)
	if err != nil {
		return err
	}
	*m = Message(v.message)
	m.Member = v.RawMember.toMember()
	m.Components = make([]MessageComponent, len(v.RawComponents))
	for i, v := range v.RawComponents {
		m.Components[i] = v.MessageComponent
	}
	m.Nonce = string(v.RawNonce)
	linkMessageInteractionMemberUser(m)
	if m.Resolved != nil {
		for _, member := range m.Resolved.Members {
			if member != nil {
				member.GuildID = m.GuildID
			}
		}
	}
	return err
}

func linkMessageInteractionMemberUser(m *Message) {
	if m == nil || m.Interaction == nil || m.Interaction.Member == nil {
		return
	}
	if m.Interaction.Member.User == nil {
		m.Interaction.Member.User = m.Interaction.User
	}
	if m.Interaction.Member.GuildID == "" {
		m.Interaction.Member.GuildID = m.GuildID
	}
}

// GetCustomEmojis pulls out all the custom (Non-unicode) emojis from a message and returns a Slice of the Emoji struct.
func (m *Message) GetCustomEmojis() []*Emoji {
	var toReturn []*Emoji
	emojis := EmojiRegex.FindAllString(m.Content, -1)
	if len(emojis) < 1 {
		return toReturn
	}
	for _, em := range emojis {
		parts := strings.Split(em, ":")
		toReturn = append(toReturn, &Emoji{
			ID:       parts[2][:len(parts[2])-1],
			Name:     parts[1],
			Animated: strings.HasPrefix(em, "<a:"),
		})
	}
	return toReturn
}

// MessageFlags is the flags of "message" (see MessageFlags* consts)
// https://discord.com/developers/docs/resources/channel#message-object-message-flags
type MessageFlags int

// Valid MessageFlags values
const (
	// MessageFlagsCrossPosted This message has been published to subscribed channels (via Channel Following).
	MessageFlagsCrossPosted MessageFlags = 1 << 0
	// MessageFlagsIsCrossPosted this message originated from a message in another channel (via Channel Following).
	MessageFlagsIsCrossPosted MessageFlags = 1 << 1
	// MessageFlagsSuppressEmbeds do not include any embeds when serializing this message.
	MessageFlagsSuppressEmbeds MessageFlags = 1 << 2
	// TODO: deprecated, remove when compatibility is not needed
	MessageFlagsSupressEmbeds MessageFlags = 1 << 2
	// MessageFlagsSourceMessageDeleted the source message for this crosspost has been deleted (via Channel Following).
	MessageFlagsSourceMessageDeleted MessageFlags = 1 << 3
	// MessageFlagsUrgent this message came from the urgent message system.
	MessageFlagsUrgent MessageFlags = 1 << 4
	// MessageFlagsHasThread this message has an associated thread, with the same id as the message.
	MessageFlagsHasThread MessageFlags = 1 << 5
	// MessageFlagsEphemeral this message is only visible to the user who invoked the Interaction.
	MessageFlagsEphemeral MessageFlags = 1 << 6
	// MessageFlagsLoading this message is an Interaction Response and the bot is "thinking".
	MessageFlagsLoading MessageFlags = 1 << 7
	// MessageFlagsFailedToMentionSomeRolesInThread this message failed to mention some roles and add their members to the thread.
	MessageFlagsFailedToMentionSomeRolesInThread MessageFlags = 1 << 8
	// MessageFlagsSuppressNotifications this message will not trigger push and desktop notifications.
	MessageFlagsSuppressNotifications MessageFlags = 1 << 12
	// MessageFlagsIsVoiceMessage this message is a voice message.
	MessageFlagsIsVoiceMessage MessageFlags = 1 << 13
	// MessageFlagsHasSnapshot this message has a snapshot of another message.
	MessageFlagsHasSnapshot MessageFlags = 1 << 14
	// MessageFlagsIsComponentsV2 this message uses the new components system. Disables the ability of sending `content` & `embeds`
	MessageFlagsIsComponentsV2 MessageFlags = 1 << 15
)

// File stores info about files you e.g. send in messages.
type File struct {
	Name        string
	ContentType string
	Reader      io.Reader
	FieldName   string
}

// MessageSend stores all parameters you can send with ChannelMessageSendComplex.
type MessageSend struct {
	Content           string                    `json:"content,omitempty"`
	Embeds            []*MessageEmbed           `json:"embeds"`
	TTS               bool                      `json:"tts"`
	Components        []MessageComponent        `json:"components"`
	Files             []*File                   `json:"-"`
	AllowedMentions   *MessageAllowedMentions   `json:"allowed_mentions,omitempty"`
	Reference         *MessageReference         `json:"message_reference,omitempty"`
	Nonce             interface{}               `json:"nonce,omitempty"`
	EnforceNonce      bool                      `json:"enforce_nonce,omitempty"`
	StickerIDs        []string                  `json:"sticker_ids"`
	Flags             MessageFlags              `json:"flags,omitempty"`
	Poll              *Poll                     `json:"poll,omitempty"`
	SharedClientTheme *MessageSharedClientTheme `json:"shared_client_theme,omitempty"`

	// TODO: Remove this when compatibility is not required.
	File *File `json:"-"`

	// TODO: Remove this when compatibility is not required.
	Embed *MessageEmbed `json:"-"`
}

// MessageEdit is used to chain parameters via ChannelMessageEditComplex, which
// is also where you should get the instance from.
type MessageEdit struct {
	Content         *string                 `json:"content,omitempty"`
	Components      *[]MessageComponent     `json:"components,omitempty"`
	Embeds          *[]*MessageEmbed        `json:"embeds,omitempty"`
	AllowedMentions *MessageAllowedMentions `json:"allowed_mentions,omitempty"`
	Flags           MessageFlags            `json:"flags,omitempty"`
	// FlagsSet sends Flags even when it is zero, allowing MessageFlagsSuppressEmbeds to be unset.
	FlagsSet bool `json:"-"`
	// Files to append to the message
	Files []*File `json:"-"`
	// Overwrite existing attachments
	Attachments *[]*MessageAttachment `json:"attachments,omitempty"`

	ID      string
	Channel string

	// TODO: Remove this when compatibility is not required.
	Embed *MessageEmbed `json:"-"`
}

// MarshalJSON ensures message edit flags can be explicitly cleared.
func (m MessageEdit) MarshalJSON() ([]byte, error) {
	type messageEdit MessageEdit

	var flags *MessageFlags
	if m.Flags != 0 || m.FlagsSet {
		flags = &m.Flags
	}

	return json.Marshal(struct {
		messageEdit
		Flags *MessageFlags `json:"flags,omitempty"`
	}{
		messageEdit: messageEdit(m),
		Flags:       flags,
	})
}

// NewMessageEdit returns a MessageEdit struct, initialized
// with the Channel and ID.
func NewMessageEdit(channelID string, messageID string) *MessageEdit {
	return &MessageEdit{
		Channel: channelID,
		ID:      messageID,
	}
}

// SetContent is the same as setting the variable Content,
// except it doesn't take a pointer.
func (m *MessageEdit) SetContent(str string) *MessageEdit {
	m.Content = &str
	return m
}

// SetEmbed is a convenience function for setting the embed,
// so you can chain commands.
func (m *MessageEdit) SetEmbed(embed *MessageEmbed) *MessageEdit {
	m.Embeds = &[]*MessageEmbed{embed}
	return m
}

// SetEmbeds is a convenience function for setting the embeds,
// so you can chain commands.
func (m *MessageEdit) SetEmbeds(embeds []*MessageEmbed) *MessageEdit {
	m.Embeds = &embeds
	return m
}

// AllowedMentionType describes the types of mentions used
// in the MessageAllowedMentions type.
type AllowedMentionType string

// The types of mentions used in MessageAllowedMentions.
const (
	AllowedMentionTypeRoles    AllowedMentionType = "roles"
	AllowedMentionTypeUsers    AllowedMentionType = "users"
	AllowedMentionTypeEveryone AllowedMentionType = "everyone"
)

// MessageAllowedMentions allows the user to specify which mentions
// Discord is allowed to parse in this message. This is useful when
// sending user input as a message, as it prevents unwanted mentions.
// If this type is used, all mentions must be explicitly whitelisted,
// either by putting an AllowedMentionType in the Parse slice
// (allowing all mentions of that type) or, in the case of roles and
// users, explicitly allowing those mentions on an ID-by-ID basis.
// For more information on this functionality, see:
// https://discordapp.com/developers/docs/resources/channel#allowed-mentions-object-allowed-mentions-reference
type MessageAllowedMentions struct {
	// The mention types that are allowed to be parsed in this message.
	// Please note that this is purposely **not** marked as omitempty,
	// so if a zero-value MessageAllowedMentions object is provided no
	// mentions will be allowed.
	Parse []AllowedMentionType `json:"parse"`

	// A list of role IDs to allow. This cannot be used when specifying
	// AllowedMentionTypeRoles in the Parse slice.
	Roles []string `json:"roles,omitempty"`

	// A list of user IDs to allow. This cannot be used when specifying
	// AllowedMentionTypeUsers in the Parse slice.
	Users []string `json:"users,omitempty"`

	// For replies, whether to mention the author of the message being replied to
	RepliedUser bool `json:"replied_user"`
}

// A MessageAttachment stores data for message attachments.
type MessageAttachment struct {
	ID  string `json:"id"`
	URL string `json:"url"`
	// ProxyURL supports images, videos, and audio. Other attachment types return
	// HTTP 415 Unsupported Media Type; use URL to download those files.
	ProxyURL           string                 `json:"proxy_url"`
	Filename           string                 `json:"filename"`
	Title              string                 `json:"title,omitempty"`
	Description        string                 `json:"description,omitempty"`
	ContentType        string                 `json:"content_type"`
	Width              int                    `json:"width"`
	Height             int                    `json:"height"`
	Size               int                    `json:"size"`
	Placeholder        string                 `json:"placeholder,omitempty"`
	PlaceholderVersion int                    `json:"placeholder_version,omitempty"`
	Ephemeral          bool                   `json:"ephemeral"`
	DurationSecs       float64                `json:"duration_secs"`
	Waveform           string                 `json:"waveform"`
	Flags              MessageAttachmentFlags `json:"flags"`
	ClipParticipants   []*User                `json:"clip_participants,omitempty"`
	ClipCreatedAt      *time.Time             `json:"clip_created_at,omitempty"`
	Application        *Application           `json:"application,omitempty"`

	// NOTE: Used in attachment request objects when creating or editing messages.
	IsSpoiler bool `json:"is_spoiler,omitempty"`
}

// MessageAttachmentFlags is the flags of a message attachment.
// Content scanning flags may arrive in a later MessageUpdate event and are not
// included in interaction resolved attachments before the media is sent in a message.
// https://docs.discord.com/developers/resources/message#attachment-flags
type MessageAttachmentFlags int

// Valid MessageAttachmentFlags values.
const (
	MessageAttachmentFlagsIsClip                  MessageAttachmentFlags = 1 << 0
	MessageAttachmentFlagsIsThumbnail             MessageAttachmentFlags = 1 << 1
	MessageAttachmentFlagsIsRemix                 MessageAttachmentFlags = 1 << 2
	MessageAttachmentFlagsIsSpoiler               MessageAttachmentFlags = 1 << 3
	MessageAttachmentFlagsContainsExplicitContent MessageAttachmentFlags = 1 << 4
	MessageAttachmentFlagsIsAnimated              MessageAttachmentFlags = 1 << 5
	MessageAttachmentFlagsContainsGoreContent     MessageAttachmentFlags = 1 << 6
	MessageAttachmentFlagsContainsSelfHarmContent MessageAttachmentFlags = 1 << 7
)

// GuildMessagesSearchOptions stores query parameters for guild message search.
type GuildMessagesSearchOptions struct {
	Limit                int
	Offset               int
	MaxID                string
	MinID                string
	Slop                 int
	Content              string
	ChannelIDs           []string
	AuthorTypes          []string
	AuthorIDs            []string
	Mentions             []string
	MentionRoleIDs       []string
	MentionEveryone      *bool
	RepliedToUserIDs     []string
	RepliedToMessageIDs  []string
	Pinned               *bool
	Has                  []string
	EmbedTypes           []string
	EmbedProviders       []string
	LinkHostnames        []string
	AttachmentFilenames  []string
	AttachmentExtensions []string
	SortBy               string
	SortOrder            string
	IncludeNSFW          *bool
}

// GuildMessagesSearchResult stores a guild message search response.
type GuildMessagesSearchResult struct {
	DoingDeepHistoricalIndex bool            `json:"doing_deep_historical_index"`
	DocumentsIndexed         int             `json:"documents_indexed,omitempty"`
	TotalResults             int             `json:"total_results"`
	Messages                 [][]*Message    `json:"messages"`
	Threads                  []*Channel      `json:"threads,omitempty"`
	Members                  []*ThreadMember `json:"members,omitempty"`
}

// MessageEmbedFooter is a part of a MessageEmbed struct.
type MessageEmbedFooter struct {
	Text         string `json:"text,omitempty"`
	IconURL      string `json:"icon_url,omitempty"`
	ProxyIconURL string `json:"proxy_icon_url,omitempty"`
}

// MessageEmbedImage is a part of a MessageEmbed struct.
// https://docs.discord.com/developers/resources/message#embed-object-embed-image-structure
type MessageEmbedImage struct {
	URL                string                 `json:"url"`
	ProxyURL           string                 `json:"proxy_url,omitempty"`
	Width              int                    `json:"width,omitempty"`
	Height             int                    `json:"height,omitempty"`
	ContentType        string                 `json:"content_type,omitempty"`
	Placeholder        string                 `json:"placeholder,omitempty"`
	PlaceholderVersion int                    `json:"placeholder_version,omitempty"`
	Description        string                 `json:"description,omitempty"`
	Flags              MessageEmbedMediaFlags `json:"flags,omitempty"`
}

// MessageEmbedThumbnail is a part of a MessageEmbed struct.
// Discord documents it with the same structure as MessageEmbedImage.
type MessageEmbedThumbnail struct {
	URL                string                 `json:"url"`
	ProxyURL           string                 `json:"proxy_url,omitempty"`
	Width              int                    `json:"width,omitempty"`
	Height             int                    `json:"height,omitempty"`
	ContentType        string                 `json:"content_type,omitempty"`
	Placeholder        string                 `json:"placeholder,omitempty"`
	PlaceholderVersion int                    `json:"placeholder_version,omitempty"`
	Description        string                 `json:"description,omitempty"`
	Flags              MessageEmbedMediaFlags `json:"flags,omitempty"`
}

// MessageEmbedVideo is a part of a MessageEmbed struct.
// https://docs.discord.com/developers/resources/message#embed-object-embed-video-structure
type MessageEmbedVideo struct {
	URL                string                 `json:"url,omitempty"`
	ProxyURL           string                 `json:"proxy_url,omitempty"`
	Width              int                    `json:"width,omitempty"`
	Height             int                    `json:"height,omitempty"`
	ContentType        string                 `json:"content_type,omitempty"`
	Placeholder        string                 `json:"placeholder,omitempty"`
	PlaceholderVersion int                    `json:"placeholder_version,omitempty"`
	Description        string                 `json:"description,omitempty"`
	Flags              MessageEmbedMediaFlags `json:"flags,omitempty"`
}

// MessageEmbedMediaFlags is the flags of an embed image, thumbnail or video.
// These are separate from MessageEmbedFlags, which apply to the whole embed.
// https://docs.discord.com/developers/resources/message#embed-object-embed-media-flags
type MessageEmbedMediaFlags int

// Valid MessageEmbedMediaFlags values.
const (
	MessageEmbedMediaFlagsIsAnimated MessageEmbedMediaFlags = 1 << 5
)

// MessageEmbedAudio is a part of a MessageEmbed struct. Discord fills it on
// EmbedTypeAudio embeds generated for direct links to audio files.
// https://docs.discord.com/developers/resources/message#embed-object-embed-audio-structure
type MessageEmbedAudio struct {
	URL         string `json:"url,omitempty"`
	ProxyURL    string `json:"proxy_url,omitempty"`
	ContentType string `json:"content_type,omitempty"`
	Description string `json:"description,omitempty"`
}

// MessageEmbedProvider is a part of a MessageEmbed struct.
type MessageEmbedProvider struct {
	URL  string `json:"url,omitempty"`
	Name string `json:"name,omitempty"`
}

// MessageEmbedAuthor is a part of a MessageEmbed struct.
type MessageEmbedAuthor struct {
	URL          string `json:"url,omitempty"`
	Name         string `json:"name"`
	IconURL      string `json:"icon_url,omitempty"`
	ProxyIconURL string `json:"proxy_icon_url,omitempty"`
}

// MessageEmbedField is a part of a MessageEmbed struct.
type MessageEmbedField struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Inline bool   `json:"inline,omitempty"`
}

// An MessageEmbed stores data for message embeds.
type MessageEmbed struct {
	URL         string                 `json:"url,omitempty"`
	Type        EmbedType              `json:"type,omitempty"`
	Title       string                 `json:"title,omitempty"`
	Description string                 `json:"description,omitempty"`
	Timestamp   string                 `json:"timestamp,omitempty"`
	Color       int                    `json:"color,omitempty"`
	Footer      *MessageEmbedFooter    `json:"footer,omitempty"`
	Image       *MessageEmbedImage     `json:"image,omitempty"`
	Thumbnail   *MessageEmbedThumbnail `json:"thumbnail,omitempty"`
	Video       *MessageEmbedVideo     `json:"video,omitempty"`
	Audio       *MessageEmbedAudio     `json:"audio,omitempty"`
	Provider    *MessageEmbedProvider  `json:"provider,omitempty"`
	Author      *MessageEmbedAuthor    `json:"author,omitempty"`
	Fields      []*MessageEmbedField   `json:"fields,omitempty"`
	Flags       MessageEmbedFlags      `json:"flags,omitempty"`

	// The components that make up the embed, only present on EmbedTypeComponents embeds.
	// These are link previews built by websites. Buttons and menu action items must use link styles.
	// Filled by UnmarshalJSON below; the json tag only affects marshaling.
	Components []MessageComponent `json:"components,omitempty"`
}

// MessageEmbedFlags is the flags of a message embed.
// Content scanning flags may arrive in a later MessageUpdate event.
// https://docs.discord.com/developers/resources/message#embed-flags
type MessageEmbedFlags int

// Valid MessageEmbedFlags values.
const (
	MessageEmbedFlagsContainsExplicitContent MessageEmbedFlags = 1 << 4
	MessageEmbedFlagsIsContentInventoryEntry MessageEmbedFlags = 1 << 5
	MessageEmbedFlagsContainsGoreContent     MessageEmbedFlags = 1 << 6
	MessageEmbedFlagsContainsSelfHarmContent MessageEmbedFlags = 1 << 7
)

// UnmarshalJSON is a helper function to unmarshal the MessageEmbed.
func (e *MessageEmbed) UnmarshalJSON(data []byte) error {
	type messageEmbed MessageEmbed
	var v struct {
		messageEmbed
		RawComponents []unmarshalableMessageComponent `json:"components"`
	}
	err := json.Unmarshal(data, &v)
	if err != nil {
		return err
	}
	*e = MessageEmbed(v.messageEmbed)
	if v.RawComponents != nil {
		e.Components = make([]MessageComponent, len(v.RawComponents))
		for i, v := range v.RawComponents {
			e.Components[i] = v.MessageComponent
		}
	}
	return nil
}

// EmbedType is the type of embed
// https://discord.com/developers/docs/resources/message#embed-object-embed-types
type EmbedType string

// Block of valid EmbedTypes
const (
	EmbedTypeRich    EmbedType = "rich"
	EmbedTypeImage   EmbedType = "image"
	EmbedTypeVideo   EmbedType = "video"
	EmbedTypeAudio   EmbedType = "audio" // direct audio file links, inline player
	EmbedTypeGifv    EmbedType = "gifv"
	EmbedTypeArticle EmbedType = "article"
	EmbedTypeLink    EmbedType = "link"
	// EmbedTypeComponents is a link preview built from Discord components.
	// https://discord.com/developers/docs/link-previews/component-embeds
	EmbedTypeComponents EmbedType = "components"
)

// ReactionType is the type of reaction.
type ReactionType int

// Valid ReactionType values.
const (
	ReactionTypeNormal ReactionType = iota
	ReactionTypeBurst
)

// MessageReactionCountDetails contains normal and burst reaction counts.
type MessageReactionCountDetails struct {
	Burst  int `json:"burst"`
	Normal int `json:"normal"`
}

// MessageReactions holds a reactions object for a message.
type MessageReactions struct {
	Count        int                         `json:"count"`
	CountDetails MessageReactionCountDetails `json:"count_details"`
	Me           bool                        `json:"me"`
	MeBurst      bool                        `json:"me_burst"`
	Emoji        *Emoji                      `json:"emoji"`
	BurstColors  []string                    `json:"burst_colors"`
}

// MessageActivity is sent with Rich Presence-related chat embeds
type MessageActivity struct {
	Type    MessageActivityType `json:"type"`
	PartyID string              `json:"party_id"`
}

// MessageActivityType is the type of message activity
type MessageActivityType int

// Constants for the different types of Message Activity
const (
	MessageActivityTypeJoin        MessageActivityType = 1
	MessageActivityTypeSpectate    MessageActivityType = 2
	MessageActivityTypeListen      MessageActivityType = 3
	MessageActivityTypeJoinRequest MessageActivityType = 5
)

// MessageApplication is sent with Rich Presence-related chat embeds
type MessageApplication struct {
	ID          string `json:"id"`
	CoverImage  string `json:"cover_image"`
	Description string `json:"description"`
	Icon        string `json:"icon"`
	Name        string `json:"name"`
}

// MessageSnapshot represents a snapshot of a forwarded message.
// https://discord.com/developers/docs/resources/message#message-snapshot-object
type MessageSnapshot struct {
	Message *Message `json:"message"`
}

// MessageReferenceType is a type of MessageReference
type MessageReferenceType int

// Known valid MessageReferenceType values
// https://discord.com/developers/docs/resources/message#message-reference-types
const (
	MessageReferenceTypeDefault MessageReferenceType = 0
	MessageReferenceTypeForward MessageReferenceType = 1
)

// MessageReference contains reference data sent with crossposted messages
type MessageReference struct {
	Type            MessageReferenceType `json:"type,omitempty"`
	MessageID       string               `json:"message_id"`
	ChannelID       string               `json:"channel_id,omitempty"`
	GuildID         string               `json:"guild_id,omitempty"`
	FailIfNotExists *bool                `json:"fail_if_not_exists,omitempty"`
}

func (m *Message) reference(refType MessageReferenceType, failIfNotExists bool) *MessageReference {
	return &MessageReference{
		Type:            refType,
		GuildID:         m.GuildID,
		ChannelID:       m.ChannelID,
		MessageID:       m.ID,
		FailIfNotExists: &failIfNotExists,
	}
}

// Reference returns a MessageReference of the given message.
func (m *Message) Reference() *MessageReference {
	return m.reference(MessageReferenceTypeDefault, true)
}

// SoftReference returns a MessageReference of the given message.
// If the message doesn't exist it will instead be sent as a non-reply message.
func (m *Message) SoftReference() *MessageReference {
	return m.reference(MessageReferenceTypeDefault, false)
}

// Forward returns a MessageReference for a forwarded message.
func (m *Message) Forward() *MessageReference {
	return m.reference(MessageReferenceTypeForward, true)
}

// ContentWithMentionsReplaced will replace all @<id> mentions with the
// username of the mention.
func (m *Message) ContentWithMentionsReplaced() (content string) {
	content = m.Content

	for _, user := range m.Mentions {
		content = strings.NewReplacer(
			"<@"+user.ID+">", "@"+user.Username,
			"<@!"+user.ID+">", "@"+user.Username,
		).Replace(content)
	}
	return
}

var patternChannels = regexp.MustCompile("<#[^>]*>")

// ContentWithMoreMentionsReplaced will replace all @<id> mentions with the
// username of the mention, but also role IDs and more.
func (m *Message) ContentWithMoreMentionsReplaced(s *Session) (content string, err error) {
	content = m.Content

	if !s.StateEnabled {
		content = m.ContentWithMentionsReplaced()
		return
	}

	channel, err := s.State.Channel(m.ChannelID)
	if err != nil {
		content = m.ContentWithMentionsReplaced()
		return
	}

	for _, user := range m.Mentions {
		nick := user.Username

		member, err := s.State.Member(channel.GuildID, user.ID)
		if err == nil && member.Nick != "" {
			nick = member.Nick
		}

		content = strings.NewReplacer(
			"<@"+user.ID+">", "@"+user.Username,
			"<@!"+user.ID+">", "@"+nick,
		).Replace(content)
	}
	for _, roleID := range m.MentionRoles {
		role, err := s.State.Role(channel.GuildID, roleID)
		if err != nil || !role.Mentionable {
			continue
		}

		content = strings.Replace(content, "<@&"+role.ID+">", "@"+role.Name, -1)
	}

	content = patternChannels.ReplaceAllStringFunc(content, func(mention string) string {
		channel, err := s.State.Channel(mention[2 : len(mention)-1])
		// An obfuscated channel only has the placeholder name "___hidden___".
		if err != nil || channel.Type == ChannelTypeGuildVoice || channel.Flags&ChannelFlagObfuscated != 0 {
			return mention
		}

		return "#" + channel.Name
	})
	return
}

// MessageInteraction contains information about the application command interaction which generated the message.
type MessageInteraction struct {
	ID   string          `json:"id"`
	Type InteractionType `json:"type"`
	Name string          `json:"name"`
	User *User           `json:"user"`

	// Member is only present when the interaction is from a guild.
	Member *Member `json:"member"`
}

// MessageInteractionMetadata contains metadata of an interaction, including relevant user info.
type MessageInteractionMetadata struct {
	// ID of the interaction.
	ID string `json:"id"`
	// Type of the interaction.
	Type InteractionType `json:"type"`
	// User who triggered the interaction.
	User *User `json:"user"`
	// IDs for installation context(s) related to an interaction.
	AuthorizingIntegrationOwners map[ApplicationIntegrationType]string `json:"authorizing_integration_owners"`
	// ID of the original response message.
	// NOTE: present only on followup messages.
	OriginalResponseMessageID string `json:"original_response_message_id,omitempty"`
	// ID of the message that contained interactive component.
	// NOTE: present only on message component interactions.
	InteractedMessageID string `json:"interacted_message_id,omitempty"`
	// User the command was run on.
	// NOTE: present only on user command interactions.
	TargetUser *User `json:"target_user,omitempty"`
	// ID of the message the command was run on.
	// NOTE: present only on message command interactions.
	TargetMessageID string `json:"target_message_id,omitempty"`
	// Metadata for interaction that was used to open a modal.
	// NOTE: present only on modal submit interactions.
	TriggeringInteractionMetadata *MessageInteractionMetadata `json:"triggering_interaction_metadata,omitempty"`
}
