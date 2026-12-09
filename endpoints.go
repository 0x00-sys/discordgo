// Discordgo - Discord bindings for Go
// Available at https://github.com/bwmarrin/discordgo

// Copyright 2015-2016 Bruce Marriner <bruce@sqls.net>.  All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// This file contains variables for all known Discord end points.  All functions
// throughout the Discordgo package use these variables for all connections
// to Discord.  These are all exported and you may modify them if needed.
//
// Every Endpoint* function percent-encodes caller-supplied path segments so
// that path separators, dot-segments, query markers, and fragments cannot alter
// the target route. Empty segments are left empty so internal callers can build
// route-scoped rate-limit bucket keys (for example EndpointGuildMember(gID, "")).

package discordgo

import (
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"
)

// pathSegment encodes a single URL path segment so caller-supplied values
// cannot inject extra path segments, dot-segments ("." / ".."), query strings,
// or fragments. Empty strings are returned unchanged so bucket-key helpers
// such as EndpointGuildMember(gID, "") produce identical keys.
func pathSegment(s string) string {
	switch s {
	case "":
		return ""
	case ".":
		return "%2E"
	case "..":
		return "%2E%2E"
	}
	return url.PathEscape(s)
}

// isUnicodePathDotOrSlash reports whether r is a Unicode homoglyph commonly
// normalized to ASCII '.', '/', or '\' by proxies or filesystems.
func isUnicodePathDotOrSlash(r rune) bool {
	switch r {
	case '\uFF0E', // FULLWIDTH FULL STOP
		'\u2024', // ONE DOT LEADER
		'\uFE52', // SMALL FULL STOP
		'\u3002', // IDEOGRAPHIC FULL STOP
		'\uFF0F', // FULLWIDTH SOLIDUS
		'\u2215', // DIVISION SLASH
		'\u2044', // FRACTION SLASH
		'\u29F8', // BIG SOLIDUS
		'\uFF3C': // FULLWIDTH REVERSE SOLIDUS
		return true
	}
	return false
}

// isSafeDecodedEmoji reports whether a percent-decoded reaction emoji contains
// valid UTF-8 and no path traversal, query delimiter, or control characters.
func isSafeDecodedEmoji(s string) bool {
	if s == "" || s == "." || s == ".." || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == '/' || r == '\\' || r == '?' || isUnicodePathDotOrSlash(r) {
			return false
		}
	}
	return true
}

// emojiPathSegment encodes a reaction emoji path segment (unicode emoji,
// custom "name:id", or already percent-encoded unicode emoji such as
// "%F0%9F%91%8D") without double-encoding valid pre-encoded emoji while never
// decoding hostile traversal or control sequences.
func emojiPathSegment(eID string) string {
	if eID == "" {
		return ""
	}
	if strings.ContainsRune(eID, '%') {
		if decoded, err := url.PathUnescape(eID); err == nil && isSafeDecodedEmoji(decoded) {
			return pathSegment(decoded)
		}
	}
	return pathSegment(eID)
}

// APIVersion is the Discord API version used for the REST and Websocket API.
var APIVersion = "10"

// Known Discord API Endpoints.
var (
	EndpointStatus     = "https://status.discord.com/api/v2/"
	EndpointSm         = EndpointStatus + "scheduled-maintenances/"
	EndpointSmActive   = EndpointSm + "active.json"
	EndpointSmUpcoming = EndpointSm + "upcoming.json"

	EndpointDiscord        = "https://discord.com/"
	EndpointAPI            = EndpointDiscord + "api/v" + APIVersion + "/"
	EndpointGuilds         = EndpointAPI + "guilds/"
	EndpointChannels       = EndpointAPI + "channels/"
	EndpointUsers          = EndpointAPI + "users/"
	EndpointGateway        = EndpointAPI + "gateway"
	EndpointGatewayBot     = EndpointGateway + "/bot"
	EndpointWebhooks       = EndpointAPI + "webhooks/"
	EndpointStickers       = EndpointAPI + "stickers/"
	EndpointStageInstances = EndpointAPI + "stage-instances"
	EndpointSKUs           = EndpointAPI + "skus"

	EndpointCDN                  = "https://cdn.discordapp.com/"
	EndpointCDNAttachments       = EndpointCDN + "attachments/"
	EndpointCDNAvatars           = EndpointCDN + "avatars/"
	EndpointCDNAvatarDecorations = EndpointCDN + "avatar-decoration-presets/"
	EndpointCDNIcons             = EndpointCDN + "icons/"
	EndpointCDNSplashes          = EndpointCDN + "splashes/"
	EndpointCDNChannelIcons      = EndpointCDN + "channel-icons/"
	EndpointCDNBanners           = EndpointCDN + "banners/"
	EndpointCDNGuilds            = EndpointCDN + "guilds/"
	EndpointCDNRoleIcons         = EndpointCDN + "role-icons/"

	EndpointVoice        = EndpointAPI + "voice/"
	EndpointVoiceRegions = EndpointVoice + "regions"

	EndpointUser       = func(uID string) string { return EndpointUsers + pathSegment(uID) }
	EndpointUserAvatar = func(uID, aID string) string {
		return EndpointCDNAvatars + pathSegment(uID) + "/" + pathSegment(aID) + ".png"
	}
	EndpointUserAvatarAnimated = func(uID, aID string) string {
		return EndpointCDNAvatars + pathSegment(uID) + "/" + pathSegment(aID) + ".gif"
	}
	EndpointAvatarDecoration  = func(asset string) string { return EndpointCDNAvatarDecorations + pathSegment(asset) + ".png" }
	EndpointDefaultUserAvatar = func(idx int) string {
		return EndpointCDN + "embed/avatars/" + strconv.Itoa(idx) + ".png"
	}
	EndpointUserBanner = func(uID, cID string) string {
		return EndpointCDNBanners + pathSegment(uID) + "/" + pathSegment(cID) + ".png"
	}
	EndpointUserBannerAnimated = func(uID, cID string) string {
		return EndpointCDNBanners + pathSegment(uID) + "/" + pathSegment(cID) + ".gif"
	}

	EndpointUserGuilds                    = func(uID string) string { return EndpointUsers + pathSegment(uID) + "/guilds" }
	EndpointUserGuild                     = func(uID, gID string) string { return EndpointUsers + pathSegment(uID) + "/guilds/" + pathSegment(gID) }
	EndpointUserGuildMember               = func(uID, gID string) string { return EndpointUserGuild(uID, gID) + "/member" }
	EndpointUserChannels                  = func(uID string) string { return EndpointUsers + pathSegment(uID) + "/channels" }
	EndpointUserApplicationRoleConnection = func(aID string) string {
		return EndpointUsers + "@me/applications/" + pathSegment(aID) + "/role-connection"
	}
	EndpointUserApplicationEntitlements = func(aID string) string {
		return EndpointUsers + "@me/applications/" + pathSegment(aID) + "/entitlements"
	}
	EndpointUserConnections = func(uID string) string { return EndpointUsers + pathSegment(uID) + "/connections" }

	EndpointGuild                    = func(gID string) string { return EndpointGuilds + pathSegment(gID) }
	EndpointGuildAutoModeration      = func(gID string) string { return EndpointGuild(gID) + "/auto-moderation" }
	EndpointGuildAutoModerationRules = func(gID string) string { return EndpointGuildAutoModeration(gID) + "/rules" }
	EndpointGuildAutoModerationRule  = func(gID, rID string) string { return EndpointGuildAutoModerationRules(gID) + "/" + pathSegment(rID) }
	EndpointGuildThreads             = func(gID string) string { return EndpointGuild(gID) + "/threads" }
	EndpointGuildActiveThreads       = func(gID string) string { return EndpointGuildThreads(gID) + "/active" }
	EndpointGuildPreview             = func(gID string) string { return EndpointGuilds + pathSegment(gID) + "/preview" }
	EndpointGuildChannels            = func(gID string) string { return EndpointGuilds + pathSegment(gID) + "/channels" }
	EndpointGuildMembers             = func(gID string) string { return EndpointGuilds + pathSegment(gID) + "/members" }
	EndpointGuildMembersSearch       = func(gID string) string { return EndpointGuildMembers(gID) + "/search" }
	EndpointGuildMember              = func(gID, uID string) string {
		return EndpointGuilds + pathSegment(gID) + "/members/" + pathSegment(uID)
	}
	EndpointGuildCurrentMember = func(gID string) string { return EndpointGuildMember(gID, "@me") }
	EndpointGuildJoinRequests  = func(gID string) string { return EndpointGuild(gID) + "/requests" }
	EndpointGuildJoinRequest   = func(gID, rID string) string { return EndpointGuildJoinRequests(gID) + "/" + pathSegment(rID) }
	EndpointGuildMemberRole    = func(gID, uID, rID string) string {
		return EndpointGuilds + pathSegment(gID) + "/members/" + pathSegment(uID) + "/roles/" + pathSegment(rID)
	}
	EndpointGuildMessagesSearch = func(gID string) string { return EndpointGuild(gID) + "/messages/search" }
	EndpointGuildBans           = func(gID string) string { return EndpointGuilds + pathSegment(gID) + "/bans" }
	EndpointGuildBan            = func(gID, uID string) string { return EndpointGuilds + pathSegment(gID) + "/bans/" + pathSegment(uID) }
	EndpointGuildBulkBan        = func(gID string) string { return EndpointGuild(gID) + "/bulk-ban" }
	EndpointGuildIntegrations   = func(gID string) string { return EndpointGuilds + pathSegment(gID) + "/integrations" }
	EndpointGuildIntegration    = func(gID, iID string) string {
		return EndpointGuilds + pathSegment(gID) + "/integrations/" + pathSegment(iID)
	}
	EndpointGuildRoles             = func(gID string) string { return EndpointGuilds + pathSegment(gID) + "/roles" }
	EndpointGuildRole              = func(gID, rID string) string { return EndpointGuilds + pathSegment(gID) + "/roles/" + pathSegment(rID) }
	EndpointGuildRoleMemberCounts  = func(gID string) string { return EndpointGuildRoles(gID) + "/member-counts" }
	EndpointGuildMemberPermissions = func(gID, uID string) string { return EndpointGuild(gID) + "/permissions/member/" + pathSegment(uID) }
	EndpointGuildRolePermissions   = func(gID, rID string) string { return EndpointGuild(gID) + "/permissions/role/" + pathSegment(rID) }
	EndpointGuildInvites           = func(gID string) string { return EndpointGuilds + pathSegment(gID) + "/invites" }
	EndpointGuildVanityURL         = func(gID string) string { return EndpointGuilds + pathSegment(gID) + "/vanity-url" }
	EndpointGuildWidget            = func(gID string) string { return EndpointGuilds + pathSegment(gID) + "/widget" }
	EndpointGuildWidgetJSON        = func(gID string) string { return EndpointGuildWidget(gID) + ".json" }
	EndpointGuildWidgetImage       = func(gID string) string { return EndpointGuildWidget(gID) + ".png" }
	EndpointGuildEmbed             = EndpointGuildWidget
	EndpointGuildPrune             = func(gID string) string { return EndpointGuilds + pathSegment(gID) + "/prune" }
	EndpointGuildIcon              = func(gID, hash string) string {
		return EndpointCDNIcons + pathSegment(gID) + "/" + pathSegment(hash) + ".png"
	}
	EndpointGuildIconAnimated = func(gID, hash string) string {
		return EndpointCDNIcons + pathSegment(gID) + "/" + pathSegment(hash) + ".gif"
	}
	EndpointGuildSplash = func(gID, hash string) string {
		return EndpointCDNSplashes + pathSegment(gID) + "/" + pathSegment(hash) + ".png"
	}
	EndpointGuildWebhooks  = func(gID string) string { return EndpointGuilds + pathSegment(gID) + "/webhooks" }
	EndpointGuildAuditLogs = func(gID string) string { return EndpointGuilds + pathSegment(gID) + "/audit-logs" }
	EndpointGuildEmojis    = func(gID string) string { return EndpointGuilds + pathSegment(gID) + "/emojis" }
	EndpointGuildEmoji     = func(gID, eID string) string { return EndpointGuilds + pathSegment(gID) + "/emojis/" + pathSegment(eID) }
	EndpointGuildBanner    = func(gID, hash string) string {
		return EndpointCDNBanners + pathSegment(gID) + "/" + pathSegment(hash) + ".png"
	}
	EndpointGuildBannerAnimated = func(gID, hash string) string {
		return EndpointCDNBanners + pathSegment(gID) + "/" + pathSegment(hash) + ".gif"
	}
	EndpointGuildStickers = func(gID string) string { return EndpointGuilds + pathSegment(gID) + "/stickers" }
	EndpointGuildSticker  = func(gID, sID string) string {
		return EndpointGuilds + pathSegment(gID) + "/stickers/" + pathSegment(sID)
	}
	EndpointGuildSoundboardSounds = func(gID string) string { return EndpointGuild(gID) + "/soundboard-sounds" }
	EndpointGuildSoundboardSound  = func(gID, sID string) string { return EndpointGuildSoundboardSounds(gID) + "/" + pathSegment(sID) }
	EndpointStageInstance         = func(cID string) string { return EndpointStageInstances + "/" + pathSegment(cID) }
	EndpointGuildScheduledEvents  = func(gID string) string { return EndpointGuilds + pathSegment(gID) + "/scheduled-events" }
	EndpointGuildScheduledEvent   = func(gID, eID string) string {
		return EndpointGuilds + pathSegment(gID) + "/scheduled-events/" + pathSegment(eID)
	}
	EndpointGuildScheduledEventUsers = func(gID, eID string) string { return EndpointGuildScheduledEvent(gID, eID) + "/users" }

	EndpointGuildScheduledEventExceptions = func(gID, eID string) string {
		return EndpointGuildScheduledEvent(gID, eID) + "/exceptions"
	}
	EndpointGuildScheduledEventException = func(gID, eID, exceptionID string) string {
		return EndpointGuildScheduledEventExceptions(gID, eID) + "/" + pathSegment(exceptionID)
	}
	EndpointGuildScheduledEventExceptionUsers = func(gID, eID, exceptionID string) string {
		return EndpointGuildScheduledEvent(gID, eID) + "/" + pathSegment(exceptionID) + "/users"
	}
	EndpointGuildScheduledEventUserCounts = func(gID, eID string) string {
		return EndpointGuildScheduledEventUsers(gID, eID) + "/counts"
	}

	EndpointGuildWelcomeScreen    = func(gID string) string { return EndpointGuilds + pathSegment(gID) + "/welcome-screen" }
	EndpointGuildNewMemberWelcome = func(gID string) string { return EndpointGuilds + pathSegment(gID) + "/new-member-welcome" }
	EndpointGuildOnboarding       = func(gID string) string { return EndpointGuilds + pathSegment(gID) + "/onboarding" }
	EndpointGuildIncidentActions  = func(gID string) string { return EndpointGuilds + pathSegment(gID) + "/incident-actions" }
	EndpointGuildTemplate         = func(tID string) string { return EndpointGuilds + "templates/" + pathSegment(tID) }
	EndpointGuildTemplates        = func(gID string) string { return EndpointGuilds + pathSegment(gID) + "/templates" }
	EndpointGuildTemplateSync     = func(gID, tID string) string {
		return EndpointGuilds + pathSegment(gID) + "/templates/" + pathSegment(tID)
	}
	EndpointGuildMemberAvatar = func(gId, uID, aID string) string {
		return EndpointCDNGuilds + pathSegment(gId) + "/users/" + pathSegment(uID) + "/avatars/" + pathSegment(aID) + ".png"
	}
	EndpointGuildMemberAvatarAnimated = func(gId, uID, aID string) string {
		return EndpointCDNGuilds + pathSegment(gId) + "/users/" + pathSegment(uID) + "/avatars/" + pathSegment(aID) + ".gif"
	}
	EndpointGuildMemberBanner = func(gId, uID, hash string) string {
		return EndpointCDNGuilds + pathSegment(gId) + "/users/" + pathSegment(uID) + "/banners/" + pathSegment(hash) + ".png"
	}
	EndpointGuildMemberBannerAnimated = func(gId, uID, hash string) string {
		return EndpointCDNGuilds + pathSegment(gId) + "/users/" + pathSegment(uID) + "/banners/" + pathSegment(hash) + ".gif"
	}
	EndpointGuildMemberVoiceState = func(gID, uID string) string {
		return EndpointGuild(gID) + "/voice-states/" + pathSegment(uID)
	}

	EndpointRoleIcon = func(rID, hash string) string {
		return EndpointCDNRoleIcons + pathSegment(rID) + "/" + pathSegment(hash) + ".png"
	}

	EndpointChannel                             = func(cID string) string { return EndpointChannels + pathSegment(cID) }
	EndpointChannelThreads                      = func(cID string) string { return EndpointChannel(cID) + "/threads" }
	EndpointChannelActiveThreads                = func(cID string) string { return EndpointChannelThreads(cID) + "/active" }
	EndpointChannelThreadsSearch                = func(cID string) string { return EndpointChannelThreads(cID) + "/search" }
	EndpointChannelPublicArchivedThreads        = func(cID string) string { return EndpointChannelThreads(cID) + "/archived/public" }
	EndpointChannelPrivateArchivedThreads       = func(cID string) string { return EndpointChannelThreads(cID) + "/archived/private" }
	EndpointChannelJoinedPrivateArchivedThreads = func(cID string) string { return EndpointChannel(cID) + "/users/@me/threads/archived/private" }
	EndpointChannelPermissions                  = func(cID string) string { return EndpointChannels + pathSegment(cID) + "/permissions" }
	EndpointChannelPermission                   = func(cID, tID string) string {
		return EndpointChannels + pathSegment(cID) + "/permissions/" + pathSegment(tID)
	}
	EndpointChannelMemberPermissions = func(cID, uID string) string { return EndpointChannelPermissions(cID) + "/member/" + pathSegment(uID) }
	EndpointChannelRolePermissions   = func(cID, rID string) string { return EndpointChannelPermissions(cID) + "/role/" + pathSegment(rID) }
	EndpointChannelInvites           = func(cID string) string { return EndpointChannels + pathSegment(cID) + "/invites" }
	EndpointChannelVoiceStatus       = func(cID string) string { return EndpointChannel(cID) + "/voice-status" }
	EndpointChannelTyping            = func(cID string) string { return EndpointChannels + pathSegment(cID) + "/typing" }
	EndpointChannelMessages          = func(cID string) string { return EndpointChannels + pathSegment(cID) + "/messages" }
	EndpointChannelMessage           = func(cID, mID string) string {
		return EndpointChannels + pathSegment(cID) + "/messages/" + pathSegment(mID)
	}
	EndpointChannelMessageThread      = func(cID, mID string) string { return EndpointChannelMessage(cID, mID) + "/threads" }
	EndpointChannelMessagesBulkDelete = func(cID string) string { return EndpointChannel(cID) + "/messages/bulk-delete" }
	EndpointChannelMessagesPins       = func(cID string) string { return EndpointChannel(cID) + "/messages/pins" }
	EndpointChannelMessagePin         = func(cID, mID string) string { return EndpointChannel(cID) + "/messages/pins/" + pathSegment(mID) }
	EndpointChannelMessageCrosspost   = func(cID, mID string) string {
		return EndpointChannel(cID) + "/messages/" + pathSegment(mID) + "/crosspost"
	}
	EndpointChannelFollow              = func(cID string) string { return EndpointChannel(cID) + "/followers" }
	EndpointChannelSendSoundboardSound = func(cID string) string { return EndpointChannel(cID) + "/send-soundboard-sound" }
	EndpointThreadMembers              = func(tID string) string { return EndpointChannel(tID) + "/thread-members" }
	EndpointThreadMember               = func(tID, mID string) string { return EndpointThreadMembers(tID) + "/" + pathSegment(mID) }

	EndpointGroupIcon = func(cID, hash string) string {
		return EndpointCDNChannelIcons + pathSegment(cID) + "/" + pathSegment(hash) + ".png"
	}

	EndpointSticker                 = func(sID string) string { return EndpointStickers + pathSegment(sID) }
	EndpointStickerPacks            = EndpointAPI + "sticker-packs"
	EndpointStickerPack             = func(pID string) string { return EndpointStickerPacks + "/" + pathSegment(pID) }
	EndpointNitroStickersPacks      = EndpointStickerPacks
	EndpointSoundboardDefaultSounds = EndpointAPI + "soundboard-default-sounds"

	EndpointChannelWebhooks = func(cID string) string { return EndpointChannel(cID) + "/webhooks" }
	EndpointWebhook         = func(wID string) string { return EndpointWebhooks + pathSegment(wID) }
	EndpointWebhookToken    = func(wID, token string) string { return EndpointWebhooks + pathSegment(wID) + "/" + pathSegment(token) }
	EndpointWebhookMessage  = func(wID, token, messageID string) string {
		return EndpointWebhookToken(wID, token) + "/messages/" + pathSegment(messageID)
	}

	EndpointMessageReactionsAll = func(cID, mID string) string {
		return EndpointChannelMessage(cID, mID) + "/reactions"
	}
	EndpointMessageReactions = func(cID, mID, eID string) string {
		return EndpointChannelMessage(cID, mID) + "/reactions/" + emojiPathSegment(eID)
	}
	EndpointMessageReaction = func(cID, mID, eID, uID string) string {
		return EndpointMessageReactions(cID, mID, eID) + "/" + pathSegment(uID)
	}

	EndpointPoll = func(cID, mID string) string {
		return EndpointChannel(cID) + "/polls/" + pathSegment(mID)
	}
	EndpointPollAnswerVoters = func(cID, mID string, aID int) string {
		return EndpointPoll(cID, mID) + "/answers/" + strconv.Itoa(aID)
	}
	EndpointPollExpire = func(cID, mID string) string {
		return EndpointPoll(cID, mID) + "/expire"
	}

	EndpointApplicationSKUs = func(aID string) string {
		return EndpointApplication(aID) + "/skus"
	}

	EndpointEntitlements = func(aID string) string {
		return EndpointApplication(aID) + "/entitlements"
	}
	EndpointEntitlement = func(aID, eID string) string {
		return EndpointEntitlements(aID) + "/" + pathSegment(eID)
	}
	EndpointEntitlementConsume = func(aID, eID string) string {
		return EndpointEntitlement(aID, eID) + "/consume"
	}

	EndpointSubscriptions = func(skuID string) string {
		return EndpointSKUs + "/" + pathSegment(skuID) + "/subscriptions"
	}
	EndpointSubscription = func(skuID, subID string) string {
		return EndpointSubscriptions(skuID) + "/" + pathSegment(subID)
	}

	EndpointApplicationGlobalCommands = func(aID string) string {
		return EndpointApplication(aID) + "/commands"
	}
	EndpointApplicationGlobalCommand = func(aID, cID string) string {
		return EndpointApplicationGlobalCommands(aID) + "/" + pathSegment(cID)
	}

	EndpointApplicationGuildCommands = func(aID, gID string) string {
		return EndpointApplication(aID) + "/guilds/" + pathSegment(gID) + "/commands"
	}
	EndpointApplicationGuildCommand = func(aID, gID, cID string) string {
		return EndpointApplicationGuildCommands(aID, gID) + "/" + pathSegment(cID)
	}
	EndpointApplicationCommandPermissions = func(aID, gID, cID string) string {
		return EndpointApplicationGuildCommand(aID, gID, cID) + "/permissions"
	}
	EndpointApplicationCommandsGuildPermissions = func(aID, gID string) string {
		return EndpointApplicationGuildCommands(aID, gID) + "/permissions"
	}
	EndpointInteraction = func(aID, iToken string) string {
		return EndpointAPI + "interactions/" + pathSegment(aID) + "/" + pathSegment(iToken)
	}
	EndpointInteractionResponse = func(iID, iToken string) string {
		return EndpointInteraction(iID, iToken) + "/callback"
	}
	EndpointInteractionResponseActions = func(aID, iToken string) string {
		return EndpointWebhookMessage(aID, iToken, "@original")
	}
	EndpointFollowupMessage = func(aID, iToken string) string {
		return EndpointWebhookToken(aID, iToken)
	}
	EndpointFollowupMessageActions = func(aID, iToken, mID string) string {
		return EndpointWebhookMessage(aID, iToken, mID)
	}

	EndpointGuildCreate = EndpointAPI + "guilds"

	EndpointInvite                      = func(iID string) string { return EndpointAPI + "invites/" + pathSegment(iID) }
	EndpointInviteTargetUsers           = func(iID string) string { return EndpointInvite(iID) + "/target-users" }
	EndpointInviteTargetUsersJobStatus  = func(iID string) string { return EndpointInviteTargetUsers(iID) + "/job-status" }
	EndpointInviteTargetUser            = func(iID, uID string) string { return EndpointInviteTargetUsers(iID) + "/" + pathSegment(uID) }
	EndpointInviteTargetUsersBulkAdd    = func(iID string) string { return EndpointInviteTargetUsers(iID) + "/bulk-add" }
	EndpointInviteTargetUsersBulkDelete = func(iID string) string { return EndpointInviteTargetUsers(iID) + "/bulk-delete" }

	EndpointEmoji         = func(eID string) string { return EndpointCDN + "emojis/" + pathSegment(eID) + ".png" }
	EndpointEmojiAnimated = func(eID string) string { return EndpointCDN + "emojis/" + pathSegment(eID) + ".gif" }

	EndpointApplications                      = EndpointAPI + "applications"
	EndpointCurrentApplication                = EndpointApplications + "/@me"
	EndpointApplication                       = func(aID string) string { return EndpointApplications + "/" + pathSegment(aID) }
	EndpointApplicationAttachment             = func(aID string) string { return EndpointApplication(aID) + "/attachment" }
	EndpointApplicationRoleConnectionMetadata = func(aID string) string { return EndpointApplication(aID) + "/role-connections/metadata" }

	EndpointApplicationIdentityProfile = func(aID, uID, providerUserID string) string {
		return EndpointApplication(aID) + "/users/" + pathSegment(uID) + "/identities/" + pathSegment(providerUserID) + "/profile"
	}
	EndpointUserApplicationIdentities = func(uID, aID string) string {
		return EndpointUser(uID) + "/application-identities/" + pathSegment(aID)
	}
	EndpointApplicationIdentities = func(aID, providerType, providerUserID string) string {
		return EndpointApplication(aID) + "/application-identities/" + pathSegment(providerType) + "/" + pathSegment(providerUserID)
	}
	EndpointApplicationIdentityDelete = func(uID, aID, providerType, providerUserID string) string {
		return EndpointUserApplicationIdentities(uID, aID) + "/" + pathSegment(providerType) + "/" + pathSegment(providerUserID) + "/delete"
	}

	EndpointApplicationEmojis           = func(aID string) string { return EndpointApplication(aID) + "/emojis" }
	EndpointApplicationEmoji            = func(aID, eID string) string { return EndpointApplication(aID) + "/emojis/" + pathSegment(eID) }
	EndpointApplicationActivityInstance = func(aID, iID string) string {
		return EndpointApplication(aID) + "/activity-instances/" + pathSegment(iID)
	}

	EndpointLobbies                        = EndpointAPI + "lobbies"
	EndpointLobby                          = func(lID string) string { return EndpointLobbies + "/" + pathSegment(lID) }
	EndpointLobbyMembers                   = func(lID string) string { return EndpointLobby(lID) + "/members" }
	EndpointLobbyMembersBulk               = func(lID string) string { return EndpointLobbyMembers(lID) + "/bulk" }
	EndpointLobbyMember                    = func(lID, uID string) string { return EndpointLobbyMembers(lID) + "/" + pathSegment(uID) }
	EndpointLobbyChannelLinking            = func(lID string) string { return EndpointLobby(lID) + "/channel-linking" }
	EndpointLobbyMessages                  = func(lID string) string { return EndpointLobby(lID) + "/messages" }
	EndpointLobbyMessage                   = func(lID, mID string) string { return EndpointLobbyMessages(lID) + "/" + pathSegment(mID) }
	EndpointLobbyMessageModerationMetadata = func(lID, mID string) string {
		return EndpointLobbyMessage(lID, mID) + "/moderation-metadata"
	}
	EndpointLobbyMemberInvites = func(lID, uID string) string { return EndpointLobbyMember(lID, uID) + "/invites" }

	EndpointPartnerSDK                          = EndpointAPI + "partner-sdk/"
	EndpointGameDirectMessageModerationMetadata = func(uID1, uID2, mID string) string {
		return EndpointPartnerSDK + "dms/" + pathSegment(uID1) + "/" + pathSegment(uID2) + "/messages/" + pathSegment(mID) + "/moderation-metadata"
	}

	EndpointOAuth2                     = EndpointAPI + "oauth2/"
	EndpointOAuth2CurrentAuthorization = EndpointOAuth2 + "@me"
	EndpointOAuth2Keys                 = EndpointOAuth2 + "keys"
	EndpointOAuth2UserInfo             = EndpointOAuth2 + "userinfo"
	EndpointOAuth2Applications         = EndpointOAuth2 + "applications"
	EndpointOAuth2CurrentApplication   = EndpointOAuth2Applications + "/@me"
	EndpointOAuth2Application          = func(aID string) string { return EndpointOAuth2Applications + "/" + pathSegment(aID) }
	EndpointOAuth2ApplicationsBot      = func(aID string) string { return EndpointOAuth2Applications + "/" + pathSegment(aID) + "/bot" }
	EndpointOAuth2ApplicationAssets    = func(aID string) string { return EndpointOAuth2Applications + "/" + pathSegment(aID) + "/assets" }

	// TODO: Deprecated, remove in the next release
	EndpointOauth2                  = EndpointOAuth2
	EndpointOauth2Applications      = EndpointOAuth2Applications
	EndpointOauth2Application       = EndpointOAuth2Application
	EndpointOauth2ApplicationsBot   = EndpointOAuth2ApplicationsBot
	EndpointOauth2ApplicationAssets = EndpointOAuth2ApplicationAssets
)
