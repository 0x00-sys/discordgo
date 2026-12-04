// Discordgo - Discord bindings for Go
// Available at https://github.com/bwmarrin/discordgo

// Copyright 2015-2016 Bruce Marriner <bruce@sqls.net>.  All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// This file contains code related to state tracking.  If enabled, state
// tracking will capture the initial READY packet and many other websocket
// events and maintain an in-memory state of guilds, channels, users, and
// so forth.  This information can be accessed through the Session.State struct.

package discordgo

import (
	"encoding/json"
	"errors"
	"sort"
	"sync"
	"time"
)

// ErrNilState is returned when the state is nil.
var ErrNilState = errors.New("state not instantiated, please use discordgo.New() or assign Session.State")

// ErrStateNotFound is returned when the state cache
// requested is not found
var ErrStateNotFound = errors.New("state cache not found")

// ErrStateInvalidData is returned when an event contains data that cannot be
// safely tracked in the state cache.
var ErrStateInvalidData = errors.New("state cache received invalid data")

// ErrMessageIncompletePermissions is returned when the message
// requested for permissions does not contain enough data to
// generate the permissions.
var ErrMessageIncompletePermissions = errors.New("message incomplete, unable to determine permissions")

// ErrChannelObfuscated is returned when permissions are requested for a
// channel that has ChannelFlagObfuscated set. Discord hides the permission
// overwrites of a channel the bot cannot view, so the permissions of other
// users there cannot be determined.
var ErrChannelObfuscated = errors.New("channel is obfuscated, unable to determine permissions")

// A State contains the current known state.
// As discord sends this in a READY blob, it seems reasonable to simply
// use that struct as the data store.
type State struct {
	sync.RWMutex
	Ready

	// MaxMessageCount represents how many messages per channel the state will store.
	// It must be non-negative; zero disables gateway message caching.
	MaxMessageCount       int
	TrackMessageReactions bool
	TrackChannels         bool
	TrackThreads          bool
	TrackEmojis           bool
	TrackStickers         bool
	TrackMembers          bool
	TrackThreadMembers    bool
	TrackRoles            bool
	TrackVoice            bool
	TrackPresences        bool

	guildMap   map[string]*Guild
	channelMap map[string]*Channel
	memberMap  map[string]map[string]*Member
	// guildSlot remembers each guild's index in Guilds once there are at
	// least guildSlotThreshold guilds. Guilds is exported and callers may
	// reorder it, so an entry is only a hint and is checked before use.
	guildSlot map[string]int
}

// NewState creates an empty state.
func NewState() *State {
	return &State{
		Ready: Ready{
			PrivateChannels: []*Channel{},
			Guilds:          []*Guild{},
		},
		TrackMessageReactions: true,
		TrackChannels:         true,
		TrackThreads:          true,
		TrackEmojis:           true,
		TrackStickers:         true,
		TrackMembers:          true,
		TrackThreadMembers:    true,
		TrackRoles:            true,
		TrackVoice:            true,
		TrackPresences:        true,
		guildMap:              make(map[string]*Guild),
		channelMap:            make(map[string]*Channel),
		memberMap:             make(map[string]map[string]*Member),
	}
}

func (s *State) createMemberMap(guild *Guild) {
	members := make(map[string]*Member)
	for _, m := range guild.Members {
		if m == nil || m.User == nil {
			continue
		}
		members[m.User.ID] = m
	}
	s.memberMap[guild.ID] = members
}

func (s *State) guildForTracking(guild *Guild) *Guild {
	if guild == nil {
		return nil
	}

	tracked := *guild
	if !s.TrackRoles {
		tracked.Roles = nil
	}
	if !s.TrackEmojis {
		tracked.Emojis = nil
	}
	if !s.TrackStickers {
		tracked.Stickers = nil
	}
	if !s.TrackMembers {
		tracked.Members = nil
	}
	if !s.TrackPresences {
		tracked.Presences = nil
	}
	if !s.TrackChannels {
		tracked.Channels = nil
	}
	if !s.TrackThreads {
		tracked.Threads = nil
	} else if !s.TrackThreadMembers {
		tracked.Threads = threadsWithoutMembers(tracked.Threads)
	}
	if !s.TrackVoice {
		tracked.VoiceStates = nil
	}

	return &tracked
}

func threadsWithoutMembers(threads []*Channel) []*Channel {
	if len(threads) == 0 {
		return threads
	}

	copied := make([]*Channel, len(threads))
	for i, thread := range threads {
		copied[i] = threadWithoutMembers(thread)
	}

	return copied
}

func threadWithoutMembers(thread *Channel) *Channel {
	if thread == nil {
		return nil
	}

	threadCopy := *thread
	threadCopy.Member = nil
	threadCopy.Members = nil
	return &threadCopy
}

func copyMember(member *Member) *Member {
	memberCopy := *member
	if member.User != nil {
		userCopy := *member.User
		memberCopy.User = &userCopy
	}
	return &memberCopy
}

func copyPresence(presence *Presence) *Presence {
	presenceCopy := *presence
	if presence.User != nil {
		userCopy := *presence.User
		presenceCopy.User = &userCopy
	}
	return &presenceCopy
}

func copySoundboardSound(sound *SoundboardSound) *SoundboardSound {
	soundCopy := *sound
	if sound.User != nil {
		user := *sound.User
		if user.AvatarDecorationData != nil {
			decoration := *user.AvatarDecorationData
			user.AvatarDecorationData = &decoration
		}
		if user.Collectibles != nil {
			collectibles := *user.Collectibles
			if collectibles.Nameplate != nil {
				nameplate := *collectibles.Nameplate
				collectibles.Nameplate = &nameplate
			}
			user.Collectibles = &collectibles
		}
		soundCopy.User = &user
	}
	return &soundCopy
}

func copyGuildScheduledEvent(event *GuildScheduledEvent) *GuildScheduledEvent {
	eventCopy := *event
	if event.ScheduledEndTime != nil {
		end := *event.ScheduledEndTime
		eventCopy.ScheduledEndTime = &end
	}
	if event.Creator != nil {
		creator := *event.Creator
		if creator.AvatarDecorationData != nil {
			decoration := *creator.AvatarDecorationData
			creator.AvatarDecorationData = &decoration
		}
		if creator.Collectibles != nil {
			collectibles := *creator.Collectibles
			if collectibles.Nameplate != nil {
				nameplate := *collectibles.Nameplate
				collectibles.Nameplate = &nameplate
			}
			creator.Collectibles = &collectibles
		}
		eventCopy.Creator = &creator
	}
	if event.RecurrenceRule != nil {
		rule := *event.RecurrenceRule
		if rule.End != nil {
			end := *rule.End
			rule.End = &end
		}
		if rule.Count != nil {
			count := *rule.Count
			rule.Count = &count
		}
		rule.ByWeekday = append([]GuildScheduledEventRecurrenceRuleWeekday(nil), rule.ByWeekday...)
		rule.ByNWeekday = append([]GuildScheduledEventRecurrenceRuleNWeekday(nil), rule.ByNWeekday...)
		rule.ByMonth = append([]GuildScheduledEventRecurrenceRuleMonth(nil), rule.ByMonth...)
		rule.ByMonthDay = append([]int(nil), rule.ByMonthDay...)
		rule.ByYearDay = append([]int(nil), rule.ByYearDay...)
		eventCopy.RecurrenceRule = &rule
	}
	return &eventCopy
}

func copyStageInstance(instance *StageInstance) *StageInstance {
	instanceCopy := *instance
	return &instanceCopy
}

// guildSlotThreshold is the number of guilds below which replaceGuild only
// scans Guilds. Below it a scan is cheap and the index would cost memory in
// every small Session.
const guildSlotThreshold = 32

func (s *State) replaceGuild(oldGuild, newGuild *Guild) {
	s.guildMap[newGuild.ID] = newGuild
	if i, ok := s.guildSlot[newGuild.ID]; ok && i < len(s.Guilds) {
		if guild := s.Guilds[i]; guild == oldGuild || (guild != nil && guild.ID == newGuild.ID) {
			s.Guilds[i] = newGuild
			return
		}
	}
	for i, guild := range s.Guilds {
		if guild == oldGuild || (guild != nil && guild.ID == newGuild.ID) {
			s.Guilds[i] = newGuild
			s.setGuildSlot(newGuild.ID, i)
			return
		}
	}
	s.setGuildSlot(newGuild.ID, len(s.Guilds))
	s.Guilds = append(s.Guilds, newGuild)
}

// setGuildSlot records that the guild with the given ID is at Guilds[i].
func (s *State) setGuildSlot(guildID string, i int) {
	if len(s.Guilds) < guildSlotThreshold {
		return
	}
	if s.guildSlot == nil {
		s.guildSlot = make(map[string]int, len(s.Guilds)+1)
	}
	s.guildSlot[guildID] = i
}

func (s *State) updateGuildMemberCount(guildID string, delta int) error {
	guild, ok := s.guildMap[guildID]
	if !ok {
		return ErrStateNotFound
	}

	updated := *guild
	updated.MemberCount += delta
	s.replaceGuild(guild, &updated)
	return nil
}

// GuildAdd adds a guild to the current world state, or
// updates it if it already exists.
func (s *State) GuildAdd(guild *Guild) error {
	return s.guildAdd(guild, false)
}

func (s *State) guildAdd(guild *Guild, preserveCreateFields bool) error {
	if s == nil {
		return ErrNilState
	}
	guild = s.guildForTracking(guild)
	if guild == nil {
		return ErrStateInvalidData
	}
	replaceChannels := guild.Channels != nil
	replaceThreads := guild.Threads != nil

	s.Lock()
	defer s.Unlock()

	// Update the channels to point to the right guild, adding them to the channelMap as we go
	for _, c := range guild.Channels {
		if c == nil {
			continue
		}
		s.channelMap[c.ID] = c
	}

	// Add all the threads to the state in case of thread sync list.
	for _, t := range guild.Threads {
		if t == nil {
			continue
		}
		s.channelMap[t.ID] = t
	}

	// If this guild contains a new member slice, we must regenerate the member map so the pointers stay valid
	if s.TrackMembers {
		if guild.Members != nil {
			s.createMemberMap(guild)
		} else if _, ok := s.memberMap[guild.ID]; !ok {
			// Even if we have no new member slice, we still initialize the member map for this guild if it doesn't exist
			s.memberMap[guild.ID] = make(map[string]*Member)
		}
	} else {
		delete(s.memberMap, guild.ID)
	}

	if g, ok := s.guildMap[guild.ID]; ok {
		if preserveCreateFields {
			// GUILD_UPDATE carries a guild object without these
			// GUILD_CREATE-only fields. Keep the cached session metadata.
			guild.JoinedAt = g.JoinedAt
			guild.Large = g.Large
			guild.Unavailable = g.Unavailable
		}
		// We are about to replace `g` in the state with `guild`, but first we need to
		// make sure we preserve any fields that the `guild` doesn't contain from `g`.
		if guild.MemberCount == 0 {
			guild.MemberCount = g.MemberCount
		}
		if guild.Roles == nil && s.TrackRoles {
			guild.Roles = g.Roles
		}
		if guild.Emojis == nil && s.TrackEmojis {
			guild.Emojis = g.Emojis
		}
		if guild.Stickers == nil && s.TrackStickers {
			guild.Stickers = g.Stickers
		}
		if guild.Members == nil && s.TrackMembers {
			guild.Members = g.Members
		}
		if guild.Presences == nil && s.TrackPresences {
			guild.Presences = g.Presences
		}
		if guild.Channels == nil && s.TrackChannels {
			guild.Channels = g.Channels
		}
		if guild.Threads == nil && s.TrackThreads {
			guild.Threads = g.Threads
			if !s.TrackThreadMembers {
				for _, thread := range guild.Threads {
					if thread != nil && (thread.Member != nil || thread.Members != nil) {
						guild.Threads = threadsWithoutMembers(guild.Threads)
						for _, filtered := range guild.Threads {
							if filtered != nil {
								s.channelMap[filtered.ID] = filtered
							}
						}
						break
					}
				}
			}
		}
		if guild.VoiceStates == nil && s.TrackVoice {
			guild.VoiceStates = g.VoiceStates
		}
		if guild.StageInstances == nil {
			guild.StageInstances = g.StageInstances
		}
		if guild.GuildScheduledEvents == nil {
			guild.GuildScheduledEvents = g.GuildScheduledEvents
		}
		if guild.SoundboardSounds == nil {
			guild.SoundboardSounds = g.SoundboardSounds
		}
		if replaceChannels {
			for _, c := range g.Channels {
				if c != nil {
					delete(s.channelMap, c.ID)
				}
			}
			for _, c := range guild.Channels {
				if c != nil {
					s.channelMap[c.ID] = c
				}
			}
		}
		if replaceThreads {
			for _, t := range g.Threads {
				if t != nil {
					delete(s.channelMap, t.ID)
				}
			}
			for _, t := range guild.Threads {
				if t != nil {
					s.channelMap[t.ID] = t
				}
			}
		}
		if !s.TrackChannels {
			for _, c := range g.Channels {
				if c != nil {
					delete(s.channelMap, c.ID)
				}
			}
		}
		if !s.TrackThreads {
			for _, t := range g.Threads {
				if t != nil {
					delete(s.channelMap, t.ID)
				}
			}
		}
		s.replaceGuild(g, guild)
		return nil
	}

	s.setGuildSlot(guild.ID, len(s.Guilds))
	s.Guilds = append(s.Guilds, guild)
	s.guildMap[guild.ID] = guild

	return nil
}

// GuildRemove removes a guild from current world state.
func (s *State) GuildRemove(guild *Guild) error {
	if s == nil {
		return ErrNilState
	}

	if guild == nil {
		return ErrStateInvalidData
	}

	s.Lock()
	defer s.Unlock()

	// Fetch the guild under the write lock; a pointer obtained earlier
	// could have been replaced by a concurrent update, leaking
	// channelMap entries for channels added in between.
	old, ok := s.guildMap[guild.ID]
	if !ok {
		return ErrStateNotFound
	}

	delete(s.guildMap, guild.ID)
	delete(s.memberMap, guild.ID)

	for _, channel := range old.Channels {
		if channel != nil {
			delete(s.channelMap, channel.ID)
		}
	}
	for _, thread := range old.Threads {
		if thread != nil {
			delete(s.channelMap, thread.ID)
		}
	}

	delete(s.guildSlot, guild.ID)
	for i, g := range s.Guilds {
		if g != nil && g.ID == guild.ID {
			copy(s.Guilds[i:], s.Guilds[i+1:])
			s.Guilds[len(s.Guilds)-1] = nil
			s.Guilds = s.Guilds[:len(s.Guilds)-1]
			// Guilds after i moved down by one.
			if s.guildSlot != nil {
				for j := i; j < len(s.Guilds); j++ {
					if g := s.Guilds[j]; g != nil {
						if k, ok := s.guildSlot[g.ID]; !ok || k > j {
							s.guildSlot[g.ID] = j
						}
					}
				}
			}
			return nil
		}
	}

	return nil
}

// Guild gets a guild by ID. This is useful for querying if @me is in a guild.
func (s *State) Guild(guildID string) (*Guild, error) {
	if s == nil {
		return nil, ErrNilState
	}

	s.RLock()
	defer s.RUnlock()

	if g, ok := s.guildMap[guildID]; ok {
		return g, nil
	}

	return nil, ErrStateNotFound
}

func (s *State) presenceAdd(guildID string, presence *Presence) error {
	guild, ok := s.guildMap[guildID]
	if !ok {
		return ErrStateNotFound
	}

	updated := *guild
	updated.Presences = append([]*Presence(nil), guild.Presences...)
	if err := presenceAddToGuild(&updated, presence); err != nil {
		return err
	}
	s.replaceGuild(guild, &updated)
	return nil
}

// presenceAddToGuild adds or merges a presence into a guild that was
// already copied for replacement; it must not be called on a guild
// pointer that has been handed out to callers.
func presenceAddToGuild(guild *Guild, presence *Presence) error {
	if presence == nil || presence.User == nil || presence.User.ID == "" {
		return ErrStateInvalidData
	}

	for i, p := range guild.Presences {
		if p == nil || p.User == nil {
			continue
		}

		if p.User.ID == presence.User.ID {
			guild.Presences[i] = mergePresence(p, presence)
			return nil
		}
	}

	guild.Presences = append(guild.Presences, copyPresence(presence))
	return nil
}

// mergePresence returns a copy of the cached presence p with the update
// applied. Neither argument is modified.
func mergePresence(p, presence *Presence) *Presence {
	updated := copyPresence(p)

	//Update status
	updated.Activities = presence.Activities
	if presence.Status != "" {
		updated.Status = presence.Status
	}
	// Missing platforms are offline or invisible, so this object
	// replaces the previous platform statuses rather than merging.
	updated.ClientStatus = presence.ClientStatus

	//Update the optionally sent user information
	//ID Is a mandatory field so you should not need to check if it is empty
	updated.User.ID = presence.User.ID

	if presence.avatarPresent || presence.User.Avatar != "" {
		updated.User.Avatar = presence.User.Avatar
	}
	if presence.globalNamePresent || presence.User.GlobalName != "" {
		updated.User.GlobalName = presence.User.GlobalName
	}
	if presence.User.Discriminator != "" {
		updated.User.Discriminator = presence.User.Discriminator
	}
	if presence.User.Email != "" {
		updated.User.Email = presence.User.Email
	}
	if presence.User.Token != "" {
		updated.User.Token = presence.User.Token
	}
	if presence.User.Username != "" {
		updated.User.Username = presence.User.Username
	}
	return updated
}

// chunkIndexThreshold is the batch size above which one indexed pass over
// a guild slice is cheaper than scanning the slice once per entry.
const chunkIndexThreshold = 16

// presencesAddToGuild applies presences in order, with the same result as
// calling presenceAddToGuild for each one, but finds existing entries with
// one pass over guild.Presences instead of one scan per presence.
func presencesAddToGuild(guild *Guild, presences []*Presence) (err error) {
	if len(presences) <= chunkIndexThreshold {
		for _, p := range presences {
			if perr := presenceAddToGuild(guild, p); perr != nil {
				err = perr
			}
		}
		return err
	}

	// slots holds the first index presenceAddToGuild would match for each
	// user ID, or -1. A matched slot keeps that user ID after the merge, and
	// other IDs only write their own slots, so the first match never moves.
	slots := make(map[string]int, len(presences))
	for _, p := range presences {
		if p != nil && p.User != nil && p.User.ID != "" {
			slots[p.User.ID] = -1
		}
	}
	for i, p := range guild.Presences {
		if p == nil || p.User == nil {
			continue
		}
		if slot, ok := slots[p.User.ID]; ok && slot < 0 {
			slots[p.User.ID] = i
		}
	}
	for _, p := range presences {
		if p == nil || p.User == nil || p.User.ID == "" {
			err = ErrStateInvalidData
			continue
		}
		if i := slots[p.User.ID]; i >= 0 {
			guild.Presences[i] = mergePresence(guild.Presences[i], p)
			continue
		}
		slots[p.User.ID] = len(guild.Presences)
		guild.Presences = append(guild.Presences, copyPresence(p))
	}
	return err
}

// PresenceAdd adds a presence to the current world state, or
// updates it if it already exists.
func (s *State) PresenceAdd(guildID string, presence *Presence) error {
	if s == nil {
		return ErrNilState
	}

	s.Lock()
	defer s.Unlock()

	return s.presenceAdd(guildID, presence)
}

// PresenceRemove removes a presence from the current world state.
func (s *State) PresenceRemove(guildID string, presence *Presence) error {
	if s == nil {
		return ErrNilState
	}

	if presence == nil || presence.User == nil || presence.User.ID == "" {
		return ErrStateInvalidData
	}

	s.Lock()
	defer s.Unlock()

	// Fetch the guild under the write lock; a pointer obtained earlier
	// could have been replaced by a concurrent update, losing this
	// removal in an orphaned snapshot.
	guild, ok := s.guildMap[guildID]
	if !ok {
		return ErrStateNotFound
	}

	updated := *guild
	updated.Presences = append([]*Presence(nil), guild.Presences...)
	for i, p := range updated.Presences {
		if p == nil || p.User == nil {
			continue
		}

		if p.User.ID == presence.User.ID {
			copy(updated.Presences[i:], updated.Presences[i+1:])
			updated.Presences[len(updated.Presences)-1] = nil
			updated.Presences = updated.Presences[:len(updated.Presences)-1]
			s.replaceGuild(guild, &updated)
			return nil
		}
	}

	return ErrStateNotFound
}

// Presence gets a presence by ID from a guild.
func (s *State) Presence(guildID, userID string) (*Presence, error) {
	if s == nil {
		return nil, ErrNilState
	}

	s.RLock()
	defer s.RUnlock()

	guild, ok := s.guildMap[guildID]
	if !ok {
		return nil, ErrStateNotFound
	}

	for _, p := range guild.Presences {
		if p == nil || p.User == nil {
			continue
		}

		if p.User.ID == userID {
			return p, nil
		}
	}

	return nil, ErrStateNotFound
}

// TODO: Consider moving Guild state update methods onto *Guild.

func (s *State) memberAdd(member *Member) error {
	guild, ok := s.guildMap[member.GuildID]
	if !ok {
		return ErrStateNotFound
	}

	members, ok := s.memberMap[member.GuildID]
	if !ok {
		return ErrStateNotFound
	}

	updated := *guild
	updated.Members = append([]*Member(nil), guild.Members...)
	memberAddToGuild(members, &updated, copyMember(member))
	s.replaceGuild(guild, &updated)
	return nil
}

// memberAddToGuild adds or replaces a member in the member map and in a
// guild that was already copied for replacement; it must not be called
// on a guild pointer that has been handed out to callers.
func memberAddToGuild(members map[string]*Member, guild *Guild, member *Member) {
	m, ok := members[member.User.ID]
	if !ok {
		members[member.User.ID] = member
		guild.Members = append(guild.Members, member)
		return
	}

	// We are about to replace `m` in the state with `member`, but first we need to
	// make sure we preserve any fields that the `member` doesn't contain from `m`.
	if member.JoinedAt.IsZero() {
		member.JoinedAt = m.JoinedAt
	}
	members[member.User.ID] = member
	for i, guildMember := range guild.Members {
		if guildMember == m || (guildMember != nil && guildMember.User != nil && guildMember.User.ID == member.User.ID) {
			guild.Members[i] = member
			return
		}
	}
	guild.Members = append(guild.Members, member)
}

// memberSlotMatches is the match memberAddToGuild uses when replacing the
// cached member m with a member for userID.
func memberSlotMatches(guildMember, m *Member, userID string) bool {
	return guildMember == m || (guildMember != nil && guildMember.User != nil && guildMember.User.ID == userID)
}

// membersAddToGuild applies copied members in order, with the same result
// as calling memberAddToGuild for each one, but finds existing entries with
// one pass over guild.Members instead of one scan per member. Every member
// in batch must have a non-nil User.
func membersAddToGuild(members map[string]*Member, guild *Guild, batch []*Member) {
	if len(batch) <= chunkIndexThreshold {
		for _, member := range batch {
			memberAddToGuild(members, guild, member)
		}
		return
	}

	// memberAddToGuild only scans guild.Members for users already in the
	// member map. Until the first such entry, members are just appended;
	// a chunk of new users never builds the index.
	var slots map[string]int
	for k, member := range batch {
		id := member.User.ID
		m, ok := members[id]
		if !ok {
			members[id] = member
			if slot, tracked := slots[id]; tracked && slot < 0 {
				slots[id] = len(guild.Members)
			}
			guild.Members = append(guild.Members, member)
			continue
		}

		if slots == nil {
			slots = memberSlots(members, guild.Members, batch[k:])
			if slots == nil {
				for _, member := range batch[k:] {
					memberAddToGuild(members, guild, member)
				}
				return
			}
		}

		if member.JoinedAt.IsZero() {
			member.JoinedAt = m.JoinedAt
		}
		members[id] = member

		// The slot was the first match when the index was built. Entries
		// before it can only have been overwritten with other users' new
		// members since, so if the slot still matches it is still the
		// first match. Otherwise fall back to the scan.
		i := slots[id]
		if i < 0 || !memberSlotMatches(guild.Members[i], m, id) {
			i = -1
			for j, guildMember := range guild.Members {
				if memberSlotMatches(guildMember, m, id) {
					i = j
					break
				}
			}
		}
		if i >= 0 {
			guild.Members[i] = member
		} else {
			i = len(guild.Members)
			guild.Members = append(guild.Members, member)
		}
		slots[id] = i
	}
}

// memberSlots returns, for each user in batch, the first index in list that
// memberAddToGuild would match, or -1. It returns nil if two of those users
// share one cached member pointer that doesn't carry either user's ID; the
// caller then applies the entries one at a time.
func memberSlots(members map[string]*Member, list []*Member, batch []*Member) map[string]int {
	slots := make(map[string]int, len(batch))
	for _, member := range batch {
		slots[member.User.ID] = -1
	}

	// memberAddToGuild also matches the cached member by pointer. When the
	// cached member carries its own user ID, the ID match already finds
	// that entry, so only members cached under another ID need the
	// pointer lookup. A consistent cache has none.
	var byPointer map[*Member]string
	for id := range slots {
		m, ok := members[id]
		if !ok || (m != nil && m.User != nil && m.User.ID == id) {
			continue
		}
		if byPointer == nil {
			byPointer = make(map[*Member]string)
		}
		if other, dup := byPointer[m]; dup && other != id {
			return nil
		}
		byPointer[m] = id
	}

	for i, guildMember := range list {
		if byPointer != nil {
			if id, ok := byPointer[guildMember]; ok && slots[id] < 0 {
				slots[id] = i
			}
		}
		if guildMember != nil && guildMember.User != nil {
			if slot, ok := slots[guildMember.User.ID]; ok && slot < 0 {
				slots[guildMember.User.ID] = i
			}
		}
	}
	return slots
}

// MemberAdd adds a member to the current world state, or
// updates it if it already exists.
func (s *State) MemberAdd(member *Member) error {
	if s == nil {
		return ErrNilState
	}
	if member == nil || member.User == nil {
		return ErrStateInvalidData
	}

	s.Lock()
	defer s.Unlock()

	return s.memberAdd(member)
}

// MemberRemove removes a member from current world state.
func (s *State) MemberRemove(member *Member) error {
	if s == nil {
		return ErrNilState
	}

	if member == nil || member.User == nil {
		return ErrStateInvalidData
	}

	s.Lock()
	defer s.Unlock()

	// Fetch the guild under the write lock; a pointer obtained earlier
	// could have been replaced by a concurrent update, losing this
	// removal in an orphaned snapshot.
	guild, ok := s.guildMap[member.GuildID]
	if !ok {
		return ErrStateNotFound
	}

	members, ok := s.memberMap[member.GuildID]
	if !ok {
		return ErrStateNotFound
	}

	_, ok = members[member.User.ID]
	if !ok {
		return ErrStateNotFound
	}
	delete(members, member.User.ID)

	updated := *guild
	updated.Members = append([]*Member(nil), guild.Members...)
	for i, m := range updated.Members {
		if m == nil || m.User == nil {
			continue
		}
		if m.User.ID == member.User.ID {
			copy(updated.Members[i:], updated.Members[i+1:])
			updated.Members[len(updated.Members)-1] = nil
			updated.Members = updated.Members[:len(updated.Members)-1]
			s.replaceGuild(guild, &updated)
			return nil
		}
	}

	return ErrStateNotFound
}

// Member gets a member by ID from a guild.
func (s *State) Member(guildID, userID string) (*Member, error) {
	if s == nil {
		return nil, ErrNilState
	}

	s.RLock()
	defer s.RUnlock()

	members, ok := s.memberMap[guildID]
	if !ok {
		return nil, ErrStateNotFound
	}

	m, ok := members[userID]
	if ok {
		return m, nil
	}

	return nil, ErrStateNotFound
}

// RoleAdd adds a role to the current world state, or
// updates it if it already exists.
func (s *State) RoleAdd(guildID string, role *Role) error {
	if s == nil {
		return ErrNilState
	}
	if role == nil {
		return ErrStateInvalidData
	}

	s.Lock()
	defer s.Unlock()

	guild, ok := s.guildMap[guildID]
	if !ok {
		return ErrStateNotFound
	}

	roleCopy := *role
	role = &roleCopy
	updated := *guild
	updated.Roles = append([]*Role(nil), guild.Roles...)
	for i, r := range guild.Roles {
		if r == nil {
			continue
		}
		if r.ID == role.ID {
			updated.Roles[i] = role
			s.replaceGuild(guild, &updated)
			return nil
		}
	}

	updated.Roles = append(updated.Roles, role)
	s.replaceGuild(guild, &updated)
	return nil
}

// RoleRemove removes a role from current world state by ID.
func (s *State) RoleRemove(guildID, roleID string) error {
	if s == nil {
		return ErrNilState
	}

	s.Lock()
	defer s.Unlock()

	guild, ok := s.guildMap[guildID]
	if !ok {
		return ErrStateNotFound
	}

	updated := *guild
	updated.Roles = append([]*Role(nil), guild.Roles...)
	for i, r := range guild.Roles {
		if r == nil {
			continue
		}
		if r.ID == roleID {
			copy(updated.Roles[i:], updated.Roles[i+1:])
			updated.Roles[len(updated.Roles)-1] = nil
			updated.Roles = updated.Roles[:len(updated.Roles)-1]
			s.replaceGuild(guild, &updated)
			return nil
		}
	}

	return ErrStateNotFound
}

// Role gets a role by ID from a guild.
func (s *State) Role(guildID, roleID string) (*Role, error) {
	if s == nil {
		return nil, ErrNilState
	}

	guild, err := s.Guild(guildID)
	if err != nil {
		return nil, err
	}

	s.RLock()
	defer s.RUnlock()

	for _, r := range guild.Roles {
		if r == nil {
			continue
		}
		if r.ID == roleID {
			return r, nil
		}
	}

	return nil, ErrStateNotFound
}

func (s *State) guildSoundboardSoundAdd(sound *SoundboardSound) (*SoundboardSound, error) {
	if sound == nil || sound.SoundID == "" || sound.GuildID == "" {
		return nil, ErrStateInvalidData
	}

	s.Lock()
	defer s.Unlock()

	guild, ok := s.guildMap[sound.GuildID]
	if !ok {
		return nil, nil
	}

	updated := *guild
	updated.SoundboardSounds = append([]*SoundboardSound(nil), guild.SoundboardSounds...)
	for i, cached := range guild.SoundboardSounds {
		if cached != nil && cached.SoundID == sound.SoundID {
			updated.SoundboardSounds[i] = copySoundboardSound(sound)
			s.replaceGuild(guild, &updated)
			return copySoundboardSound(cached), nil
		}
	}

	updated.SoundboardSounds = append(updated.SoundboardSounds, copySoundboardSound(sound))
	s.replaceGuild(guild, &updated)
	return nil, nil
}

func (s *State) guildStageInstanceAdd(instance *StageInstance) (*StageInstance, error) {
	if instance == nil || instance.ID == "" || instance.GuildID == "" {
		return nil, ErrStateInvalidData
	}

	s.Lock()
	defer s.Unlock()

	guild, ok := s.guildMap[instance.GuildID]
	if !ok {
		return nil, ErrStateNotFound
	}

	updated := *guild
	updated.StageInstances = append([]*StageInstance(nil), guild.StageInstances...)
	for i, cached := range guild.StageInstances {
		if cached != nil && cached.ID == instance.ID {
			updated.StageInstances[i] = copyStageInstance(instance)
			s.replaceGuild(guild, &updated)
			return copyStageInstance(cached), nil
		}
	}

	updated.StageInstances = append(updated.StageInstances, copyStageInstance(instance))
	s.replaceGuild(guild, &updated)
	return nil, nil
}

func (s *State) guildStageInstanceRemove(guildID, instanceID string) (*StageInstance, error) {
	if guildID == "" || instanceID == "" {
		return nil, ErrStateInvalidData
	}

	s.Lock()
	defer s.Unlock()

	guild, ok := s.guildMap[guildID]
	if !ok {
		return nil, ErrStateNotFound
	}

	updated := *guild
	updated.StageInstances = append([]*StageInstance(nil), guild.StageInstances...)
	for i, instance := range guild.StageInstances {
		if instance != nil && instance.ID == instanceID {
			copy(updated.StageInstances[i:], updated.StageInstances[i+1:])
			updated.StageInstances[len(updated.StageInstances)-1] = nil
			updated.StageInstances = updated.StageInstances[:len(updated.StageInstances)-1]
			s.replaceGuild(guild, &updated)
			return copyStageInstance(instance), nil
		}
	}

	return nil, ErrStateNotFound
}

func (s *State) guildSoundboardSoundRemove(guildID, soundID string) (*SoundboardSound, error) {
	if guildID == "" || soundID == "" {
		return nil, ErrStateInvalidData
	}

	s.Lock()
	defer s.Unlock()

	guild, ok := s.guildMap[guildID]
	if !ok {
		return nil, nil
	}

	for i, sound := range guild.SoundboardSounds {
		if sound == nil || sound.SoundID != soundID {
			continue
		}

		updated := *guild
		updated.SoundboardSounds = append([]*SoundboardSound(nil), guild.SoundboardSounds...)
		copy(updated.SoundboardSounds[i:], updated.SoundboardSounds[i+1:])
		updated.SoundboardSounds[len(updated.SoundboardSounds)-1] = nil
		updated.SoundboardSounds = updated.SoundboardSounds[:len(updated.SoundboardSounds)-1]
		s.replaceGuild(guild, &updated)
		return copySoundboardSound(sound), nil
	}

	return nil, nil
}

func (s *State) guildSoundboardSoundsReplace(guildID string, sounds []*SoundboardSound) error {
	if guildID == "" || sounds == nil {
		return ErrStateInvalidData
	}

	copied := make([]*SoundboardSound, len(sounds))
	for i, sound := range sounds {
		if sound == nil || sound.SoundID == "" {
			return ErrStateInvalidData
		}
		copied[i] = copySoundboardSound(sound)
	}

	s.Lock()
	defer s.Unlock()

	guild, ok := s.guildMap[guildID]
	if !ok {
		return nil
	}

	updated := *guild
	updated.SoundboardSounds = copied
	s.replaceGuild(guild, &updated)
	return nil
}

func (s *State) guildScheduledEventAdd(event *GuildScheduledEvent, preserveUserCount bool) (*GuildScheduledEvent, error) {
	if event == nil || event.ID == "" || event.GuildID == "" {
		return nil, ErrStateInvalidData
	}

	s.Lock()
	defer s.Unlock()

	guild, ok := s.guildMap[event.GuildID]
	if !ok {
		return nil, ErrStateNotFound
	}

	updated := *guild
	updated.GuildScheduledEvents = append([]*GuildScheduledEvent(nil), guild.GuildScheduledEvents...)
	for i, cached := range guild.GuildScheduledEvents {
		if cached != nil && cached.ID == event.ID {
			copied := copyGuildScheduledEvent(event)
			if preserveUserCount {
				copied.UserCount = cached.UserCount
			}
			updated.GuildScheduledEvents[i] = copied
			s.replaceGuild(guild, &updated)
			return copyGuildScheduledEvent(cached), nil
		}
	}

	updated.GuildScheduledEvents = append(updated.GuildScheduledEvents, copyGuildScheduledEvent(event))
	s.replaceGuild(guild, &updated)
	return nil, nil
}

func (s *State) guildScheduledEventRemove(guildID, eventID string) (*GuildScheduledEvent, error) {
	if guildID == "" || eventID == "" {
		return nil, ErrStateInvalidData
	}

	s.Lock()
	defer s.Unlock()

	guild, ok := s.guildMap[guildID]
	if !ok {
		return nil, ErrStateNotFound
	}

	updated := *guild
	updated.GuildScheduledEvents = append([]*GuildScheduledEvent(nil), guild.GuildScheduledEvents...)
	for i, event := range guild.GuildScheduledEvents {
		if event != nil && event.ID == eventID {
			copy(updated.GuildScheduledEvents[i:], updated.GuildScheduledEvents[i+1:])
			updated.GuildScheduledEvents[len(updated.GuildScheduledEvents)-1] = nil
			updated.GuildScheduledEvents = updated.GuildScheduledEvents[:len(updated.GuildScheduledEvents)-1]
			s.replaceGuild(guild, &updated)
			return copyGuildScheduledEvent(event), nil
		}
	}

	return nil, ErrStateNotFound
}

func (s *State) updateGuildScheduledEventUserCount(guildID, eventID string, delta int) error {
	if guildID == "" || eventID == "" {
		return ErrStateInvalidData
	}

	s.Lock()
	defer s.Unlock()

	guild, ok := s.guildMap[guildID]
	if !ok {
		return nil
	}

	for i, event := range guild.GuildScheduledEvents {
		if event == nil || event.ID != eventID {
			continue
		}

		updated := *guild
		updated.GuildScheduledEvents = append([]*GuildScheduledEvent(nil), guild.GuildScheduledEvents...)
		updatedEvent := copyGuildScheduledEvent(event)
		updatedEvent.UserCount += delta
		if updatedEvent.UserCount < 0 {
			updatedEvent.UserCount = 0
		}
		updated.GuildScheduledEvents[i] = updatedEvent
		s.replaceGuild(guild, &updated)
		return nil
	}

	return nil
}

func (s *State) replaceChannel(oldChannel, newChannel *Channel) {
	// Guild channels carry their guild ID; go straight to that guild and
	// only fall back to the full scan when the channel is not found there.
	if newChannel.GuildID != "" {
		if guild, ok := s.guildMap[newChannel.GuildID]; ok && guild != nil && s.replaceChannelInGuild(guild, oldChannel, newChannel) {
			return
		}
	}

	for i, channel := range s.PrivateChannels {
		if channel == oldChannel || (channel != nil && channel.ID == newChannel.ID) {
			s.PrivateChannels[i] = newChannel
			return
		}
	}

	for _, guild := range s.Guilds {
		if guild == nil {
			continue
		}
		if s.replaceChannelInGuild(guild, oldChannel, newChannel) {
			return
		}
	}
}

func (s *State) replaceChannelInGuild(guild *Guild, oldChannel, newChannel *Channel) bool {
	for i, channel := range guild.Channels {
		if channel == oldChannel || (channel != nil && channel.ID == newChannel.ID) {
			updated := *guild
			updated.Channels = append([]*Channel(nil), guild.Channels...)
			updated.Channels[i] = newChannel
			s.replaceGuild(guild, &updated)
			return true
		}
	}
	for i, thread := range guild.Threads {
		if thread == oldChannel || (thread != nil && thread.ID == newChannel.ID) {
			updated := *guild
			updated.Threads = append([]*Channel(nil), guild.Threads...)
			updated.Threads[i] = newChannel
			s.replaceGuild(guild, &updated)
			return true
		}
	}
	return false
}

// ChannelAdd adds a channel to the current world state, or
// updates it if it already exists.
// Channels may exist either as PrivateChannels or inside
// a guild.
func (s *State) ChannelAdd(channel *Channel) error {
	if s == nil {
		return ErrNilState
	}
	if channel == nil {
		return ErrStateInvalidData
	}

	s.Lock()
	defer s.Unlock()
	if channel.IsThread() && !s.TrackThreadMembers {
		channel = threadWithoutMembers(channel)
	}

	// If the channel exists, replace it
	if c, ok := s.channelMap[channel.ID]; ok {
		channelCopy := *channel
		if channelCopy.Messages == nil {
			channelCopy.Messages = c.Messages
		}
		// An obfuscated channel carries one synthetic overwrite, never the real ones,
		// so it must not leak into the channel once it is visible again.
		restored := c.Flags&ChannelFlagObfuscated != 0 && channelCopy.Flags&ChannelFlagObfuscated == 0
		if channelCopy.PermissionOverwrites == nil && !restored {
			channelCopy.PermissionOverwrites = c.PermissionOverwrites
		}
		if channelCopy.ThreadMetadata == nil && channelCopy.Flags&ChannelFlagObfuscated == 0 {
			channelCopy.ThreadMetadata = c.ThreadMetadata
		}
		if s.TrackThreadMembers && channelCopy.IsThread() && channelCopy.Flags&ChannelFlagObfuscated == 0 {
			if channelCopy.Member == nil {
				channelCopy.Member = c.Member
			}
			if channelCopy.Members == nil {
				channelCopy.Members = c.Members
			}
		}

		channel = &channelCopy
		s.channelMap[channel.ID] = channel
		s.replaceChannel(c, channel)
		return nil
	}

	if channel.Type == ChannelTypeDM || channel.Type == ChannelTypeGroupDM {
		s.PrivateChannels = append(s.PrivateChannels, channel)
		s.channelMap[channel.ID] = channel
		return nil
	}

	guild, ok := s.guildMap[channel.GuildID]
	if !ok {
		return ErrStateNotFound
	}

	updated := *guild
	if channel.IsThread() {
		updated.Threads = append([]*Channel(nil), guild.Threads...)
		updated.Threads = append(updated.Threads, channel)
	} else {
		updated.Channels = append([]*Channel(nil), guild.Channels...)
		updated.Channels = append(updated.Channels, channel)
	}

	s.channelMap[channel.ID] = channel
	s.replaceGuild(guild, &updated)

	return nil
}

// ChannelRemove removes a channel from current world state.
func (s *State) ChannelRemove(channel *Channel) error {
	if s == nil {
		return ErrNilState
	}
	if channel == nil {
		return ErrStateInvalidData
	}

	s.Lock()
	defer s.Unlock()

	cached, ok := s.channelMap[channel.ID]
	if !ok {
		return ErrStateNotFound
	}

	if cached.Type == ChannelTypeDM || cached.Type == ChannelTypeGroupDM {
		for i, c := range s.PrivateChannels {
			if c != nil && c.ID == channel.ID {
				copy(s.PrivateChannels[i:], s.PrivateChannels[i+1:])
				s.PrivateChannels[len(s.PrivateChannels)-1] = nil
				s.PrivateChannels = s.PrivateChannels[:len(s.PrivateChannels)-1]
				break
			}
		}
		delete(s.channelMap, channel.ID)
		return nil
	}

	guild, ok := s.guildMap[cached.GuildID]
	if !ok {
		return ErrStateNotFound
	}

	updated := *guild
	if cached.IsThread() {
		updated.Threads = append([]*Channel(nil), guild.Threads...)
		for i, t := range guild.Threads {
			if t != nil && t.ID == channel.ID {
				copy(updated.Threads[i:], updated.Threads[i+1:])
				updated.Threads[len(updated.Threads)-1] = nil
				updated.Threads = updated.Threads[:len(updated.Threads)-1]
				break
			}
		}
	} else {
		updated.Channels = append([]*Channel(nil), guild.Channels...)
		for i, c := range guild.Channels {
			if c != nil && c.ID == channel.ID {
				copy(updated.Channels[i:], updated.Channels[i+1:])
				updated.Channels[len(updated.Channels)-1] = nil
				updated.Channels = updated.Channels[:len(updated.Channels)-1]
				break
			}
		}
		s.removeChildThreads(&updated, cached.ID)
	}

	delete(s.channelMap, channel.ID)
	s.replaceGuild(guild, &updated)

	return nil
}

// removeChildThreads requires the state write lock and a private guild copy.
func (s *State) removeChildThreads(guild *Guild, parentID string) {
	// Drop both cache references, including messages retained by the threads.
	threads := guild.Threads
	guild.Threads = make([]*Channel, 0, len(threads))
	for _, thread := range threads {
		if thread != nil && thread.ParentID == parentID {
			delete(s.channelMap, thread.ID)
			continue
		}
		guild.Threads = append(guild.Threads, thread)
	}
}

func replaceThreadInGuild(guild *Guild, oldThread, newThread *Channel) bool {
	for i, thread := range guild.Threads {
		if thread == oldThread || (thread != nil && thread.ID == newThread.ID) {
			guild.Threads[i] = newThread
			return true
		}
	}
	return false
}

// ThreadListSync syncs guild threads with provided ones.
func (s *State) ThreadListSync(tls *ThreadListSync) error {
	if s == nil {
		return ErrNilState
	}
	if tls == nil {
		return ErrStateInvalidData
	}

	for _, t := range tls.Threads {
		if t == nil {
			return ErrStateInvalidData
		}
	}
	if s.TrackThreadMembers {
		for _, m := range tls.Members {
			if m == nil {
				return ErrStateInvalidData
			}
		}
	}

	s.Lock()
	defer s.Unlock()

	guild, ok := s.guildMap[tls.GuildID]
	if !ok {
		return ErrStateNotFound
	}

	// This algorithm filters out archived or
	// threads which are children of channels in channelIDs
	// and then it adds all synced threads to guild threads and cache
	updated := *guild
	updated.Threads = append([]*Channel(nil), guild.Threads...)
	updated.Threads = updated.Threads[:0]
outer:
	for _, t := range guild.Threads {
		if t == nil {
			continue
		}
		active := t.ThreadMetadata == nil || !t.ThreadMetadata.Archived
		if active && tls.ChannelIDs != nil {
			for _, v := range tls.ChannelIDs {
				if t.ParentID == v {
					delete(s.channelMap, t.ID)
					continue outer
				}
			}
			updated.Threads = append(updated.Threads, t)
		} else {
			delete(s.channelMap, t.ID)
		}
	}
	syncedThreads := make(map[string]*Channel, len(tls.Threads))
	for _, t := range tls.Threads {
		syncedThreads[t.ID] = t
		if !s.TrackThreadMembers {
			t = threadWithoutMembers(t)
		}
		s.channelMap[t.ID] = t
		updated.Threads = append(updated.Threads, t)
	}

	if s.TrackThreadMembers {
		for _, m := range tls.Members {
			if c, ok := s.channelMap[m.ID]; ok {
				if synced := syncedThreads[m.ID]; synced != nil {
					synced.Member = m
				}
				copied := *c
				copied.Member = m
				s.channelMap[m.ID] = &copied
				replaceThreadInGuild(&updated, c, &copied)
			}
		}
	}
	if len(updated.Threads) < len(guild.Threads) {
		threadSlots := updated.Threads[:len(guild.Threads)]
		for i := len(updated.Threads); i < len(threadSlots); i++ {
			threadSlots[i] = nil
		}
	}

	s.replaceGuild(guild, &updated)
	return nil
}

// ThreadMembersUpdate updates thread members list
func (s *State) ThreadMembersUpdate(tmu *ThreadMembersUpdate) error {
	if s == nil {
		return ErrNilState
	}
	if tmu == nil {
		return ErrStateInvalidData
	}

	for _, addedMember := range tmu.AddedMembers {
		if addedMember.ThreadMember == nil {
			return ErrStateInvalidData
		}
		if s.TrackMembers && addedMember.Member != nil && addedMember.Member.User == nil {
			return ErrStateInvalidData
		}
	}

	s.Lock()
	defer s.Unlock()

	thread, ok := s.channelMap[tmu.ID]
	if !ok {
		return ErrStateNotFound
	}
	updated := *thread
	updated.Members = append([]*ThreadMember(nil), thread.Members...)

	if len(tmu.RemovedMembers) > 0 {
		removedMembers := make(map[string]struct{}, len(tmu.RemovedMembers))
		for _, removedMember := range tmu.RemovedMembers {
			removedMembers[removedMember] = struct{}{}
		}
		if updated.Member != nil {
			userID := updated.Member.UserID
			// GUILD_CREATE omits the current member's user ID.
			if userID == "" && s.User != nil {
				userID = s.User.ID
			}
			if _, removed := removedMembers[userID]; removed {
				updated.Member = nil
			}
		}

		members := updated.Members[:0]
		for _, member := range updated.Members {
			if member == nil {
				members = append(members, member)
				continue
			}
			if _, ok := removedMembers[member.UserID]; ok {
				continue
			}
			members = append(members, member)
		}
		for i := len(members); i < len(updated.Members); i++ {
			updated.Members[i] = nil
		}
		updated.Members = members
	}

	for _, addedMember := range tmu.AddedMembers {
		updated.Members = append(updated.Members, addedMember.ThreadMember)
		if s.TrackMembers && addedMember.Member != nil {
			member := *addedMember.Member
			if member.GuildID == "" {
				member.GuildID = tmu.GuildID
			}
			if err := s.memberAdd(&member); err != nil {
				return err
			}
		}
		if s.TrackPresences && addedMember.Presence != nil {
			if err := s.presenceAdd(tmu.GuildID, addedMember.Presence); err != nil {
				return err
			}
		}
	}
	updated.MemberCount = tmu.MemberCount
	s.channelMap[tmu.ID] = &updated
	s.replaceChannel(thread, &updated)

	return nil
}

// ThreadMemberUpdate sets or updates member data for the current user.
func (s *State) ThreadMemberUpdate(mu *ThreadMemberUpdate) error {
	if s == nil {
		return ErrNilState
	}
	if mu == nil || mu.ThreadMember == nil {
		return ErrStateInvalidData
	}

	s.Lock()
	defer s.Unlock()

	thread, ok := s.channelMap[mu.ID]
	if !ok {
		return ErrStateNotFound
	}
	updated := *thread
	updated.Member = mu.ThreadMember
	s.channelMap[mu.ID] = &updated
	s.replaceChannel(thread, &updated)
	return nil
}

// Channel gets a channel by ID, it will look in all guilds and private channels.
func (s *State) Channel(channelID string) (*Channel, error) {
	if s == nil {
		return nil, ErrNilState
	}

	s.RLock()
	defer s.RUnlock()

	if c, ok := s.channelMap[channelID]; ok {
		return c, nil
	}

	return nil, ErrStateNotFound
}

// Emoji returns an emoji for a guild and emoji id.
func (s *State) Emoji(guildID, emojiID string) (*Emoji, error) {
	if s == nil {
		return nil, ErrNilState
	}

	guild, err := s.Guild(guildID)
	if err != nil {
		return nil, err
	}

	s.RLock()
	defer s.RUnlock()

	for _, e := range guild.Emojis {
		if e != nil && e.ID == emojiID {
			return e, nil
		}
	}

	return nil, ErrStateNotFound
}

// EmojiAdd adds an emoji to the current world state.
func (s *State) EmojiAdd(guildID string, emoji *Emoji) error {
	if s == nil {
		return ErrNilState
	}

	if emoji == nil {
		return ErrStateInvalidData
	}

	s.Lock()
	defer s.Unlock()

	// Fetch the guild under the write lock; a pointer obtained earlier
	// could have been replaced by a concurrent update, losing this
	// change in an orphaned snapshot.
	guild, ok := s.guildMap[guildID]
	if !ok {
		return ErrStateNotFound
	}

	updated := *guild
	updated.Emojis = append([]*Emoji(nil), guild.Emojis...)
	emojiAddToGuild(&updated, emoji)
	s.replaceGuild(guild, &updated)
	return nil
}

// emojiAddToGuild adds or replaces an emoji in a guild that was already
// copied for replacement; it must not be called on a guild pointer that
// has been handed out to callers.
func emojiAddToGuild(guild *Guild, emoji *Emoji) {
	for i, e := range guild.Emojis {
		if e != nil && e.ID == emoji.ID {
			guild.Emojis[i] = emoji
			return
		}
	}

	guild.Emojis = append(guild.Emojis, emoji)
}

// EmojisAdd adds multiple emojis to the world state.
func (s *State) EmojisAdd(guildID string, emojis []*Emoji) error {
	if s == nil {
		return ErrNilState
	}

	for _, e := range emojis {
		if e == nil {
			return ErrStateInvalidData
		}
	}

	s.Lock()
	defer s.Unlock()

	guild, ok := s.guildMap[guildID]
	if !ok {
		return ErrStateNotFound
	}

	// Copy the guild once for the whole batch.
	updated := *guild
	updated.Emojis = append([]*Emoji(nil), guild.Emojis...)
	for _, e := range emojis {
		emojiAddToGuild(&updated, e)
	}
	s.replaceGuild(guild, &updated)
	return nil
}

// channelLastMessageIDUpdate applies create events without requiring message caching.
// A newly created thread changes its parent's last_message_id only for forum/media channels.
func (s *State) channelLastMessageIDUpdate(channelID, messageID string, threadCreated bool) {
	if messageID == "" {
		return
	}
	s.Lock()
	defer s.Unlock()
	channel, ok := s.channelMap[channelID]
	if !ok {
		return
	}
	track := s.TrackChannels
	if channel.IsThread() {
		track = s.TrackThreads
	}
	if !track || (threadCreated && channel.Type != ChannelTypeGuildForum && channel.Type != ChannelTypeGuildMedia) {
		return
	}
	updated := *channel
	updated.LastMessageID = messageID
	s.channelMap[updated.ID] = &updated
	s.replaceChannel(channel, &updated)
}

// MessageAdd adds a message to the current world state, or updates it if it exists.
// If the channel cannot be found, the message is discarded.
// Messages are kept in state up to s.MaxMessageCount per channel.
func (s *State) MessageAdd(message *Message) error {
	if s == nil {
		return ErrNilState
	}

	if message == nil {
		return ErrStateInvalidData
	}

	s.Lock()
	defer s.Unlock()
	if s.MaxMessageCount < 0 {
		return ErrStateInvalidData
	}

	// Fetch the channel under the write lock; a pointer obtained
	// earlier could have been replaced by a concurrent update, losing
	// this change in an orphaned snapshot.
	c, ok := s.channelMap[message.ChannelID]
	if !ok {
		return ErrStateNotFound
	}

	updated := *c
	updated.Messages = append([]*Message(nil), c.Messages...)

	// If the message exists, merge in the new message contents into a
	// copy; the cached message is a shared snapshot.
	for i, m := range updated.Messages {
		if m == nil {
			continue
		}
		if m.ID == message.ID {
			merged := *m
			if message.Content != "" {
				merged.Content = message.Content
			}
			if message.EditedTimestamp != nil {
				merged.EditedTimestamp = message.EditedTimestamp
			}
			if message.Mentions != nil {
				merged.Mentions = message.Mentions
			}
			if message.Embeds != nil {
				merged.Embeds = message.Embeds
			}
			if message.Attachments != nil {
				merged.Attachments = message.Attachments
			}
			if !message.Timestamp.IsZero() {
				merged.Timestamp = message.Timestamp
			}
			if message.Author != nil {
				merged.Author = message.Author
			}
			if message.Components != nil {
				merged.Components = message.Components
			}

			updated.Messages[i] = &merged
			s.channelMap[updated.ID] = &updated
			s.replaceChannel(c, &updated)
			return nil
		}
	}

	updated.Messages = append(updated.Messages, message)

	if len(updated.Messages) > s.MaxMessageCount {
		overflow := len(updated.Messages) - s.MaxMessageCount
		for i := range overflow {
			updated.Messages[i] = nil
		}
		updated.Messages = updated.Messages[overflow:]
	}

	s.channelMap[updated.ID] = &updated
	s.replaceChannel(c, &updated)
	return nil
}

func mergeMessageUpdate(cached, update *Message, fields map[string]json.RawMessage) *Message {
	merged := *cached
	for field := range fields {
		switch field {
		case "id":
			merged.ID = update.ID
		case "channel_id":
			merged.ChannelID = update.ChannelID
		case "channel_type":
			merged.ChannelType = update.ChannelType
		case "guild_id":
			merged.GuildID = update.GuildID
		case "content":
			merged.Content = update.Content
		case "timestamp":
			merged.Timestamp = update.Timestamp
		case "edited_timestamp":
			merged.EditedTimestamp = update.EditedTimestamp
		case "mention_roles":
			merged.MentionRoles = update.MentionRoles
		case "tts":
			merged.TTS = update.TTS
		case "mention_everyone":
			merged.MentionEveryone = update.MentionEveryone
		case "author":
			merged.Author = update.Author
		case "attachments":
			merged.Attachments = update.Attachments
		case "components":
			merged.Components = update.Components
		case "embeds":
			merged.Embeds = update.Embeds
		case "mentions":
			merged.Mentions = update.Mentions
		case "reactions":
			merged.Reactions = update.Reactions
		case "nonce":
			merged.Nonce = update.Nonce
		case "pinned":
			merged.Pinned = update.Pinned
		case "type":
			merged.Type = update.Type
		case "webhook_id":
			merged.WebhookID = update.WebhookID
		case "member":
			merged.Member = update.Member
		case "mention_channels":
			merged.MentionChannels = update.MentionChannels
		case "activity":
			merged.Activity = update.Activity
		case "application":
			merged.Application = update.Application
		case "application_id":
			merged.ApplicationID = update.ApplicationID
		case "message_reference":
			merged.MessageReference = update.MessageReference
		case "referenced_message":
			merged.ReferencedMessage = update.ReferencedMessage
		case "message_snapshots":
			merged.MessageSnapshots = update.MessageSnapshots
		case "interaction":
			merged.Interaction = update.Interaction
		case "interaction_metadata":
			merged.InteractionMetadata = update.InteractionMetadata
		case "flags":
			merged.Flags = update.Flags
		case "thread":
			merged.Thread = update.Thread
		case "sticker_items":
			merged.StickerItems = update.StickerItems
		case "stickers":
			merged.Stickers = update.Stickers
		case "position":
			merged.Position = update.Position
		case "role_subscription_data":
			merged.RoleSubscriptionData = update.RoleSubscriptionData
		case "resolved":
			merged.Resolved = update.Resolved
		case "poll":
			merged.Poll = update.Poll
		case "call":
			merged.Call = update.Call
		case "shared_client_theme":
			merged.SharedClientTheme = update.SharedClientTheme
		case "actor":
			merged.Actor = update.Actor
		}
	}

	if merged.Member != nil {
		member := *merged.Member
		merged.Member = &member
	}
	linkMessageMemberUser(&merged)
	if merged.Interaction != nil && merged.Interaction.Member != nil {
		interaction := *merged.Interaction
		member := *interaction.Member
		interaction.Member = &member
		merged.Interaction = &interaction
	}
	linkMessageInteractionMemberUser(&merged)
	return &merged
}

func legacyMessageUpdateFields(message *Message) map[string]json.RawMessage {
	fields := make(map[string]json.RawMessage)
	if message.Content != "" {
		fields["content"] = nil
	}
	if message.EditedTimestamp != nil {
		fields["edited_timestamp"] = nil
	}
	if message.Mentions != nil {
		fields["mentions"] = nil
	}
	if message.Embeds != nil {
		fields["embeds"] = nil
	}
	if message.Attachments != nil {
		fields["attachments"] = nil
	}
	if !message.Timestamp.IsZero() {
		fields["timestamp"] = nil
	}
	if message.Author != nil {
		fields["author"] = nil
	}
	if message.Components != nil {
		fields["components"] = nil
	}
	return fields
}

func messageUpdateCopy(update *MessageUpdate) (*Message, error) {
	if update.fields == nil {
		return update.Message, nil
	}

	data, err := json.Marshal(update.fields)
	if err != nil {
		return nil, err
	}
	var message Message
	if err = json.Unmarshal(data, &message); err != nil {
		return nil, err
	}
	if message.GuildID == "" {
		message.GuildID = update.GuildID
	}
	linkMessageMemberUser(&message)
	return &message, nil
}

func (s *State) messageUpdate(update *MessageUpdate) error {
	if update == nil || update.Message == nil {
		return ErrStateInvalidData
	}

	message, err := messageUpdateCopy(update)
	if err != nil {
		return err
	}

	s.Lock()
	defer s.Unlock()
	if s.MaxMessageCount < 0 {
		return ErrStateInvalidData
	}

	c, ok := s.channelMap[update.ChannelID]
	if !ok {
		return ErrStateNotFound
	}

	updated := *c
	updated.Messages = append([]*Message(nil), c.Messages...)
	for i, cached := range updated.Messages {
		if cached == nil || cached.ID != update.ID {
			continue
		}

		before := *cached
		update.BeforeUpdate = &before
		fields := update.fields
		if fields == nil {
			fields = legacyMessageUpdateFields(message)
		}
		updated.Messages[i] = mergeMessageUpdate(cached, message, fields)
		s.channelMap[updated.ID] = &updated
		s.replaceChannel(c, &updated)
		return nil
	}

	updated.Messages = append(updated.Messages, message)
	if len(updated.Messages) > s.MaxMessageCount {
		overflow := len(updated.Messages) - s.MaxMessageCount
		for i := range overflow {
			updated.Messages[i] = nil
		}
		updated.Messages = updated.Messages[overflow:]
	}
	s.channelMap[updated.ID] = &updated
	s.replaceChannel(c, &updated)
	return nil
}

// MessageRemove removes a message from the world state.
func (s *State) MessageRemove(message *Message) error {
	if s == nil {
		return ErrNilState
	}
	if message == nil {
		return ErrStateInvalidData
	}

	return s.messageRemoveByID(message.ChannelID, message.ID)
}

// messageRemoveByID removes a message by channelID and messageID from the world state.
func (s *State) messageRemoveByID(channelID, messageID string) error {
	s.Lock()
	defer s.Unlock()

	// Fetch the channel under the write lock; a pointer obtained
	// earlier could have been replaced by a concurrent update, losing
	// this removal in an orphaned snapshot.
	c, ok := s.channelMap[channelID]
	if !ok {
		return ErrStateNotFound
	}

	updated := *c
	updated.Messages = append([]*Message(nil), c.Messages...)
	for i, m := range updated.Messages {
		if m == nil {
			continue
		}
		if m.ID == messageID {
			copy(updated.Messages[i:], updated.Messages[i+1:])
			updated.Messages[len(updated.Messages)-1] = nil
			updated.Messages = updated.Messages[:len(updated.Messages)-1]
			s.channelMap[updated.ID] = &updated
			s.replaceChannel(c, &updated)
			return nil
		}
	}

	return ErrStateNotFound
}

func (s *State) messagePollVoteUpdate(channelID, messageID, userID string, answerID int, adding bool) error {
	if channelID == "" || messageID == "" || userID == "" {
		return ErrStateInvalidData
	}

	s.Lock()
	defer s.Unlock()

	channel, ok := s.channelMap[channelID]
	if !ok || channel == nil {
		return nil
	}

	for messageIndex, message := range channel.Messages {
		if message == nil || message.ID != messageID {
			continue
		}
		if message.Poll == nil || message.Poll.Results == nil {
			return nil
		}

		answerIndex := -1
		var updatedAnswer PollAnswerCount
		for i, answer := range message.Poll.Results.AnswerCounts {
			if answer != nil && answer.ID == answerID {
				answerIndex = i
				updatedAnswer = *answer
				break
			}
		}
		if answerIndex < 0 {
			// With known results, an omitted answer count means zero votes.
			// Only create a count for an answer that belongs to this poll.
			knownAnswer := false
			for _, answer := range message.Poll.Answers {
				if answer.AnswerID == answerID {
					knownAnswer = true
					break
				}
			}
			if !adding || !knownAnswer {
				return nil
			}
			updatedAnswer.ID = answerID
		}

		changed := false
		if adding {
			updatedAnswer.Count++
			changed = true
		} else if updatedAnswer.Count > 0 {
			updatedAnswer.Count--
			changed = true
		}

		if s.User != nil && userID == s.User.ID && updatedAnswer.MeVoted != adding {
			updatedAnswer.MeVoted = adding
			changed = true
		}
		if !changed {
			return nil
		}

		updatedResults := *message.Poll.Results
		updatedResults.AnswerCounts = append([]*PollAnswerCount(nil), message.Poll.Results.AnswerCounts...)
		if answerIndex < 0 {
			updatedResults.AnswerCounts = append(updatedResults.AnswerCounts, &updatedAnswer)
		} else {
			updatedResults.AnswerCounts[answerIndex] = &updatedAnswer
		}
		updatedPoll := *message.Poll
		updatedPoll.Results = &updatedResults
		updatedMessage := *message
		updatedMessage.Poll = &updatedPoll
		updatedChannel := *channel
		updatedChannel.Messages = append([]*Message(nil), channel.Messages...)
		updatedChannel.Messages[messageIndex] = &updatedMessage
		s.channelMap[updatedChannel.ID] = &updatedChannel
		s.replaceChannel(channel, &updatedChannel)

		return nil
	}

	return nil
}

type messageReactionUpdateKind int

const (
	messageReactionAdd messageReactionUpdateKind = iota
	messageReactionRemove
	messageReactionRemoveAll
	messageReactionRemoveEmoji
)

func (s *State) messageReactionUpdate(reaction *MessageReaction, kind messageReactionUpdateKind) error {
	if reaction == nil || reaction.ChannelID == "" || reaction.MessageID == "" {
		return ErrStateInvalidData
	}

	switch kind {
	case messageReactionAdd, messageReactionRemove:
		if reaction.UserID == "" || !reactionEmojiValid(&reaction.Emoji) {
			return ErrStateInvalidData
		}
		if reaction.Type != ReactionTypeNormal && reaction.Type != ReactionTypeBurst {
			return ErrStateInvalidData
		}
	case messageReactionRemoveEmoji:
		if !reactionEmojiValid(&reaction.Emoji) {
			return ErrStateInvalidData
		}
	case messageReactionRemoveAll:
	default:
		return ErrStateInvalidData
	}

	s.Lock()
	defer s.Unlock()

	channel, ok := s.channelMap[reaction.ChannelID]
	if !ok {
		return nil
	}

	for messageIndex, message := range channel.Messages {
		if message == nil || message.ID != reaction.MessageID {
			continue
		}

		var reactions []*MessageReactions
		changed := false
		burst := reaction.Burst || reaction.Type == ReactionTypeBurst
		me := s.User != nil && reaction.UserID == s.User.ID

		switch kind {
		case messageReactionAdd:
			reactions = append([]*MessageReactions(nil), message.Reactions...)
			found := false
			for i, cached := range reactions {
				if cached == nil || !reactionEmojiEqual(cached.Emoji, &reaction.Emoji) {
					continue
				}

				found = true
				updatedReaction := *cached
				cached = &updatedReaction
				reactions[i] = cached
				if repairReactionCountDetails(cached, burst, false) {
					changed = true
				}
				if burst && reaction.BurstColors != nil {
					cached.BurstColors = append([]string(nil), reaction.BurstColors...)
					changed = true
				}

				if me && ((burst && cached.MeBurst) || (!burst && cached.Me)) {
					break
				}

				cached.Count++
				if burst {
					cached.CountDetails.Burst++
					cached.MeBurst = me || cached.MeBurst
				} else {
					cached.CountDetails.Normal++
					cached.Me = me || cached.Me
				}
				changed = true
				break
			}

			if !found {
				cached := &MessageReactions{
					Count: 1,
					Emoji: copyReactionEmoji(&reaction.Emoji),
				}
				if burst {
					cached.CountDetails.Burst = 1
					cached.MeBurst = me
					cached.BurstColors = append([]string(nil), reaction.BurstColors...)
				} else {
					cached.CountDetails.Normal = 1
					cached.Me = me
				}
				reactions = append(reactions, cached)
				changed = true
			}
		case messageReactionRemove:
			reactions = append([]*MessageReactions(nil), message.Reactions...)
			for i, cached := range reactions {
				if cached == nil || !reactionEmojiEqual(cached.Emoji, &reaction.Emoji) {
					continue
				}

				updatedReaction := *cached
				cached = &updatedReaction
				reactions[i] = cached
				if repairReactionCountDetails(cached, burst, true) {
					changed = true
				}
				if me {
					if burst {
						if !cached.MeBurst {
							break
						}
						cached.MeBurst = false
					} else {
						if !cached.Me {
							break
						}
						cached.Me = false
					}
				}

				if cached.Count > 0 {
					cached.Count--
				}
				if burst {
					if cached.CountDetails.Burst > 0 {
						cached.CountDetails.Burst--
					}
					if cached.CountDetails.Burst == 0 {
						cached.BurstColors = nil
					}
				} else if cached.CountDetails.Normal > 0 {
					cached.CountDetails.Normal--
				}

				if cached.Count == 0 {
					copy(reactions[i:], reactions[i+1:])
					reactions[len(reactions)-1] = nil
					reactions = reactions[:len(reactions)-1]
				}
				changed = true
				break
			}
		case messageReactionRemoveAll:
			if len(message.Reactions) != 0 {
				changed = true
			}
		case messageReactionRemoveEmoji:
			reactions = append([]*MessageReactions(nil), message.Reactions...)
			kept := reactions[:0]
			for _, cached := range reactions {
				if cached != nil && reactionEmojiEqual(cached.Emoji, &reaction.Emoji) {
					changed = true
					continue
				}
				kept = append(kept, cached)
			}
			for i := len(kept); i < len(reactions); i++ {
				reactions[i] = nil
			}
			reactions = kept
		}

		if !changed {
			return nil
		}

		updatedMessage := *message
		updatedMessage.Reactions = reactions
		updatedChannel := *channel
		updatedChannel.Messages = append([]*Message(nil), channel.Messages...)
		updatedChannel.Messages[messageIndex] = &updatedMessage
		s.channelMap[updatedChannel.ID] = &updatedChannel
		s.replaceChannel(channel, &updatedChannel)
		return nil
	}

	return nil
}

func repairReactionCountDetails(reaction *MessageReactions, burst, removing bool) bool {
	if reaction.CountDetails.Normal+reaction.CountDetails.Burst == reaction.Count {
		return false
	}

	burstCount := reaction.CountDetails.Burst
	if burstCount < 0 {
		burstCount = 0
	}
	if burstCount > reaction.Count {
		burstCount = reaction.Count
	}
	if removing && burst && burstCount == 0 && reaction.Count > 0 {
		burstCount = 1
	}
	reaction.CountDetails.Burst = burstCount
	reaction.CountDetails.Normal = reaction.Count - burstCount
	return true
}

func copyReactionEmoji(emoji *Emoji) *Emoji {
	if emoji == nil {
		return nil
	}

	emojiCopy := *emoji
	emojiCopy.Roles = append([]string(nil), emoji.Roles...)
	if emoji.User != nil {
		userCopy := *emoji.User
		emojiCopy.User = &userCopy
	}
	return &emojiCopy
}

func reactionEmojiValid(emoji *Emoji) bool {
	return emoji != nil && (emoji.ID != "" || emoji.Name != "")
}

func reactionEmojiEqual(a, b *Emoji) bool {
	if !reactionEmojiValid(a) || !reactionEmojiValid(b) {
		return false
	}
	if a.ID != "" || b.ID != "" {
		return a.ID != "" && a.ID == b.ID
	}
	return a.Name == b.Name
}

func (s *State) fillMessageGuildID(message *Message) {
	if message == nil || message.GuildID != "" || message.ChannelID == "" {
		return
	}

	s.RLock()
	defer s.RUnlock()

	if channel, ok := s.channelMap[message.ChannelID]; ok && channel != nil {
		message.GuildID = channel.GuildID
	}
}

func (s *State) voiceStateUpdate(update *VoiceStateUpdate) error {
	s.Lock()
	defer s.Unlock()

	// Fetch the guild under the write lock; a pointer obtained earlier
	// could have been replaced by a concurrent update, losing this
	// change in an orphaned snapshot.
	guild, ok := s.guildMap[update.GuildID]
	if !ok {
		return ErrStateNotFound
	}

	updated := *guild
	updated.VoiceStates = append([]*VoiceState(nil), guild.VoiceStates...)

	// Handle Leaving Channel
	if update.ChannelID == "" {
		for i, state := range updated.VoiceStates {
			if state != nil && state.UserID == update.UserID {
				copy(updated.VoiceStates[i:], updated.VoiceStates[i+1:])
				updated.VoiceStates[len(updated.VoiceStates)-1] = nil
				updated.VoiceStates = updated.VoiceStates[:len(updated.VoiceStates)-1]
				s.replaceGuild(guild, &updated)
				return nil
			}
		}
	} else {
		for i, state := range updated.VoiceStates {
			if state != nil && state.UserID == update.UserID {
				updated.VoiceStates[i] = update.VoiceState
				s.replaceGuild(guild, &updated)
				return nil
			}
		}

		updated.VoiceStates = append(updated.VoiceStates, update.VoiceState)
		s.replaceGuild(guild, &updated)
	}

	return nil
}

// VoiceState gets a VoiceState by guild and user ID.
func (s *State) VoiceState(guildID, userID string) (*VoiceState, error) {
	if s == nil {
		return nil, ErrNilState
	}

	s.RLock()
	defer s.RUnlock()

	guild, ok := s.guildMap[guildID]
	if !ok {
		return nil, ErrStateNotFound
	}

	for _, state := range guild.VoiceStates {
		if state != nil && state.UserID == userID {
			return state, nil
		}
	}

	return nil, ErrStateNotFound
}

// Message gets a message by channel and message ID.
func (s *State) Message(channelID, messageID string) (*Message, error) {
	if s == nil {
		return nil, ErrNilState
	}

	c, err := s.Channel(channelID)
	if err != nil {
		return nil, err
	}

	s.RLock()
	defer s.RUnlock()

	for _, m := range c.Messages {
		if m != nil && m.ID == messageID {
			return m, nil
		}
	}

	return nil, ErrStateNotFound
}

// OnReady takes a Ready event and updates all internal state.
func (s *State) onReady(se *Session, r *Ready) (err error) {
	if s == nil {
		return ErrNilState
	}

	s.Lock()
	defer s.Unlock()

	s.guildMap = make(map[string]*Guild, len(r.Guilds))
	s.channelMap = make(map[string]*Channel)
	s.memberMap = make(map[string]map[string]*Member, len(r.Guilds))
	s.guildSlot = nil

	// We must track at least the current user for Voice, even
	// if state is disabled, store the bare essentials.
	if !se.StateEnabled {
		ready := Ready{
			Version:     r.Version,
			SessionID:   r.SessionID,
			User:        r.User,
			Shard:       r.Shard,
			Application: r.Application,
		}

		s.Ready = ready

		return nil
	}

	ready := *r
	ready.Guilds = make([]*Guild, 0, len(r.Guilds))
	for _, g := range r.Guilds {
		tracked := s.guildForTracking(g)
		if tracked == nil {
			continue
		}
		ready.Guilds = append(ready.Guilds, tracked)
	}
	if !s.TrackChannels {
		ready.PrivateChannels = nil
	}
	s.Ready = ready

	for i, g := range s.Guilds {
		if g == nil {
			continue
		}
		s.guildMap[g.ID] = g
		if _, ok := s.guildSlot[g.ID]; !ok {
			// Keep the first index, which is the one replaceGuild's scan finds.
			s.setGuildSlot(g.ID, i)
		}
		if s.TrackMembers {
			s.createMemberMap(g)
		} else {
			delete(s.memberMap, g.ID)
		}

		for _, c := range g.Channels {
			if c == nil {
				continue
			}
			s.channelMap[c.ID] = c
		}

		for _, t := range g.Threads {
			if t == nil {
				continue
			}
			s.channelMap[t.ID] = t
		}
	}

	if s.TrackChannels {
		for _, c := range s.PrivateChannels {
			if c == nil {
				continue
			}
			s.channelMap[c.ID] = c
		}
	}

	return nil
}

// OnInterface handles all events related to states.
func (s *State) OnInterface(se *Session, i interface{}) (err error) {
	if s == nil {
		return ErrNilState
	}
	if se == nil || i == nil {
		return ErrStateInvalidData
	}

	r, ok := i.(*Ready)
	if ok {
		if r == nil {
			return ErrStateInvalidData
		}
		return s.onReady(se, r)
	}

	if !se.StateEnabled {
		return nil
	}

	switch t := i.(type) {
	case *GuildCreate:
		if t == nil {
			return ErrStateInvalidData
		}
		err = s.GuildAdd(t.Guild)
	case *GuildUpdate:
		if t == nil {
			return ErrStateInvalidData
		}
		err = s.guildAdd(t.Guild, true)
	case *GuildDelete:
		if t == nil || t.Guild == nil {
			return ErrStateInvalidData
		}

		var old *Guild
		old, err = s.Guild(t.ID)
		if err == nil {
			oldCopy := *old
			t.BeforeDelete = &oldCopy
		}

		if t.Unavailable {
			// An unavailable delete carries only {ID, Unavailable};
			// merging it through GuildAdd would zero every other field
			// of the cached guild. Keep the cached data and only flag
			// the guild as unavailable.
			s.Lock()
			if guild, ok := s.guildMap[t.ID]; ok {
				updated := *guild
				updated.Unavailable = true
				s.replaceGuild(guild, &updated)
				s.Unlock()
			} else {
				s.Unlock()
				err = s.GuildAdd(t.Guild)
			}
		} else {
			err = s.GuildRemove(t.Guild)
		}
	case *GuildMemberAdd:
		if t == nil || t.Member == nil || t.Member.GuildID == "" {
			return ErrStateInvalidData
		}
		if s.TrackMembers && t.Member.User == nil {
			return ErrStateInvalidData
		}

		// Discord can send this event for an existing guild member. Keep
		// the membership check, count update, and cache insertion atomic.
		s.Lock()
		defer s.Unlock()
		if !s.TrackMembers || s.memberMap[t.GuildID][t.User.ID] == nil {
			err = s.updateGuildMemberCount(t.GuildID, 1)
			if err != nil {
				return err
			}
		}

		// Caches member if tracking is enabled.
		if s.TrackMembers {
			err = s.memberAdd(t.Member)
		}
	case *GuildMemberUpdate:
		if s.TrackMembers {
			if t == nil || t.Member == nil || t.Member.GuildID == "" || t.Member.User == nil {
				return ErrStateInvalidData
			}

			s.Lock()
			defer s.Unlock()
			member := *t.Member
			if old := s.memberMap[t.GuildID][t.User.ID]; old != nil {
				t.BeforeUpdate = copyMember(old)
				if t.nickMissing {
					member.Nick = old.Nick
				}
				if t.pendingMissing {
					member.Pending = old.Pending
				}
			}

			err = s.memberAdd(&member)
		}
	case *GuildMemberRemove:
		if t == nil || t.Member == nil || t.Member.GuildID == "" {
			return ErrStateInvalidData
		}
		if (s.TrackMembers || s.TrackPresences) && (t.Member.User == nil || t.Member.User.ID == "") {
			return ErrStateInvalidData
		}

		// Updates the MemberCount of the guild.
		s.Lock()
		err = s.updateGuildMemberCount(t.Member.GuildID, -1)
		s.Unlock()
		if err != nil {
			return err
		}

		// Removes member from the cache if tracking is enabled.
		if s.TrackMembers {
			old, err := s.Member(t.Member.GuildID, t.Member.User.ID)
			if err == nil {
				oldCopy := *old
				t.BeforeDelete = &oldCopy
			}

			err = s.MemberRemove(t.Member)
		}
		if s.TrackPresences {
			presenceErr := s.PresenceRemove(t.Member.GuildID, &Presence{User: t.Member.User})
			if presenceErr != nil && !errors.Is(presenceErr, ErrStateNotFound) && err == nil {
				err = presenceErr
			}
		}
	case *GuildMembersChunk:
		if (s.TrackMembers || s.TrackPresences) && t == nil {
			return ErrStateInvalidData
		}
		if s.TrackMembers {
			for _, m := range t.Members {
				if m == nil || m.User == nil {
					return ErrStateInvalidData
				}
			}

			// Copy the guild once for the whole chunk; copying per
			// member would churn through one guild snapshot per entry.
			s.Lock()
			guild, gok := s.guildMap[t.GuildID]
			members, mok := s.memberMap[t.GuildID]
			if gok && mok {
				updated := *guild
				updated.Members = append([]*Member(nil), guild.Members...)
				batch := make([]*Member, len(t.Members))
				for i := range t.Members {
					t.Members[i].GuildID = t.GuildID
					batch[i] = copyMember(t.Members[i])
				}
				membersAddToGuild(members, &updated, batch)
				s.replaceGuild(guild, &updated)
			} else {
				err = ErrStateNotFound
			}
			s.Unlock()
		}

		if s.TrackPresences {
			s.Lock()
			guild, ok := s.guildMap[t.GuildID]
			if ok {
				updated := *guild
				updated.Presences = append([]*Presence(nil), guild.Presences...)
				if perr := presencesAddToGuild(&updated, t.Presences); perr != nil {
					err = perr
				}
				s.replaceGuild(guild, &updated)
			} else {
				err = ErrStateNotFound
			}
			s.Unlock()
		}
	case *GuildRoleCreate:
		if s.TrackRoles {
			if t == nil || t.GuildRole == nil || t.Role == nil {
				return ErrStateInvalidData
			}
			err = s.RoleAdd(t.GuildID, t.Role)
		}
	case *GuildRoleUpdate:
		if s.TrackRoles {
			if t == nil || t.GuildRole == nil || t.Role == nil {
				return ErrStateInvalidData
			}
			old, err := s.Role(t.GuildID, t.Role.ID)
			if err == nil {
				oldCopy := *old
				t.BeforeUpdate = &oldCopy
			}

			err = s.RoleAdd(t.GuildID, t.Role)
		}
	case *GuildRoleDelete:
		if s.TrackRoles {
			if t == nil {
				return ErrStateInvalidData
			}
			old, err := s.Role(t.GuildID, t.RoleID)
			if err == nil {
				oldCopy := *old
				t.BeforeDelete = &oldCopy
			}

			err = s.RoleRemove(t.GuildID, t.RoleID)
		}
	case *GuildEmojisUpdate:
		if s.TrackEmojis {
			if t == nil {
				return ErrStateInvalidData
			}
			s.Lock()
			defer s.Unlock()
			guild, ok := s.guildMap[t.GuildID]
			if !ok {
				return ErrStateNotFound
			}
			updated := *guild
			updated.Emojis = t.Emojis
			s.replaceGuild(guild, &updated)
		}
	case *GuildStickersUpdate:
		if s.TrackStickers {
			if t == nil {
				return ErrStateInvalidData
			}
			s.Lock()
			defer s.Unlock()
			guild, ok := s.guildMap[t.GuildID]
			if !ok {
				return ErrStateNotFound
			}
			updated := *guild
			updated.Stickers = t.Stickers
			s.replaceGuild(guild, &updated)
		}
	case *GuildSoundboardSoundCreate:
		if t == nil || t.SoundboardSound == nil {
			return ErrStateInvalidData
		}
		_, err = s.guildSoundboardSoundAdd(t.SoundboardSound)
	case *GuildSoundboardSoundUpdate:
		if t == nil || t.SoundboardSound == nil {
			return ErrStateInvalidData
		}
		t.BeforeUpdate, err = s.guildSoundboardSoundAdd(t.SoundboardSound)
	case *GuildSoundboardSoundDelete:
		if t == nil {
			return ErrStateInvalidData
		}
		t.BeforeDelete, err = s.guildSoundboardSoundRemove(t.GuildID, t.SoundID)
	case *GuildSoundboardSoundsUpdate:
		if t == nil {
			return ErrStateInvalidData
		}
		err = s.guildSoundboardSoundsReplace(t.GuildID, t.SoundboardSounds)
	case *SoundboardSounds:
		if t == nil {
			return ErrStateInvalidData
		}
		err = s.guildSoundboardSoundsReplace(t.GuildID, t.SoundboardSounds)
	case *StageInstanceEventCreate:
		if t == nil || t.StageInstance == nil {
			return ErrStateInvalidData
		}
		_, err = s.guildStageInstanceAdd(t.StageInstance)
	case *StageInstanceEventUpdate:
		if t == nil || t.StageInstance == nil {
			return ErrStateInvalidData
		}
		t.BeforeUpdate, err = s.guildStageInstanceAdd(t.StageInstance)
	case *StageInstanceEventDelete:
		if t == nil || t.StageInstance == nil {
			return ErrStateInvalidData
		}
		t.BeforeDelete, err = s.guildStageInstanceRemove(t.GuildID, t.ID)
	case *GuildScheduledEventCreate:
		if t == nil || t.GuildScheduledEvent == nil {
			return ErrStateInvalidData
		}
		_, err = s.guildScheduledEventAdd(t.GuildScheduledEvent, false)
	case *GuildScheduledEventUpdate:
		if t == nil || t.GuildScheduledEvent == nil {
			return ErrStateInvalidData
		}
		t.BeforeUpdate, err = s.guildScheduledEventAdd(t.GuildScheduledEvent, t.userCountMissing)
	case *GuildScheduledEventDelete:
		if t == nil || t.GuildScheduledEvent == nil {
			return ErrStateInvalidData
		}
		t.BeforeDelete, err = s.guildScheduledEventRemove(t.GuildID, t.ID)
	case *GuildScheduledEventUserAdd:
		if t == nil || t.UserID == "" {
			return ErrStateInvalidData
		}
		err = s.updateGuildScheduledEventUserCount(t.GuildID, t.GuildScheduledEventID, 1)
	case *GuildScheduledEventUserRemove:
		if t == nil || t.UserID == "" {
			return ErrStateInvalidData
		}
		err = s.updateGuildScheduledEventUserCount(t.GuildID, t.GuildScheduledEventID, -1)
	case *ChannelCreate:
		if s.TrackChannels {
			if t == nil || t.Channel == nil {
				return ErrStateInvalidData
			}
			err = s.ChannelAdd(t.Channel)
		}
	case *ChannelUpdate:
		if s.TrackChannels {
			if t == nil || t.Channel == nil {
				return ErrStateInvalidData
			}
			old, err := s.Channel(t.ID)
			if err == nil {
				oldCopy := *old
				t.BeforeUpdate = &oldCopy
			}
			err = s.ChannelAdd(t.Channel)
		}
	case *ChannelDelete:
		if s.TrackChannels {
			if t == nil || t.Channel == nil {
				return ErrStateInvalidData
			}
			old, err := s.Channel(t.ID)
			if err == nil {
				oldCopy := *old
				t.BeforeDelete = &oldCopy
			}
			err = s.ChannelRemove(t.Channel)
		} else if s.TrackThreads {
			if t == nil || t.Channel == nil || t.ID == "" {
				return ErrStateInvalidData
			}
			// Thread tracking can be enabled without caching parent channels.
			s.Lock()
			if guild, ok := s.guildMap[t.GuildID]; ok {
				updated := *guild
				s.removeChildThreads(&updated, t.ID)
				s.replaceGuild(guild, &updated)
			} else {
				err = ErrStateNotFound
			}
			s.Unlock()
		}
	case *ChannelPinsUpdate:
		track := s.TrackChannels
		if !track && s.TrackThreads && t != nil {
			channel, lookupErr := s.Channel(t.ChannelID)
			track = lookupErr == nil && channel.IsThread()
		}
		if track {
			if t == nil || t.ChannelID == "" {
				return ErrStateInvalidData
			}

			var lastPinTimestamp *time.Time
			if t.LastPinTimestamp != "" {
				parsed, parseErr := time.Parse(time.RFC3339, t.LastPinTimestamp)
				if parseErr != nil {
					return ErrStateInvalidData
				}
				lastPinTimestamp = &parsed
			}

			s.Lock()
			channel, ok := s.channelMap[t.ChannelID]
			if !ok {
				s.Unlock()
				return ErrStateNotFound
			}
			updated := *channel
			updated.LastPinTimestamp = lastPinTimestamp
			s.channelMap[updated.ID] = &updated
			s.replaceChannel(channel, &updated)
			s.Unlock()
		}
	case *ThreadCreate:
		if s.TrackThreads {
			if t == nil || t.Channel == nil {
				return ErrStateInvalidData
			}
			err = s.ChannelAdd(t.Channel)
		}
		if err == nil && t != nil && t.Channel != nil && t.NewlyCreated {
			s.channelLastMessageIDUpdate(t.ParentID, t.ID, true)
		}
	case *ThreadUpdate:
		if s.TrackThreads {
			if t == nil || t.Channel == nil {
				return ErrStateInvalidData
			}
			old, err := s.Channel(t.ID)
			if err == nil {
				oldCopy := *old
				t.BeforeUpdate = &oldCopy
			}
			if t.ThreadMetadata != nil && t.ThreadMetadata.Archived {
				_ = s.ChannelRemove(t.Channel)
			} else {
				_ = s.ChannelAdd(t.Channel)
			}
		}
	case *ThreadDelete:
		if s.TrackThreads {
			if t == nil || t.Channel == nil {
				return ErrStateInvalidData
			}
			old, err := s.Channel(t.ID)
			if err == nil {
				oldCopy := *old
				t.BeforeDelete = &oldCopy
			}
			err = s.ChannelRemove(t.Channel)
		}
	case *ThreadMemberUpdate:
		if s.TrackThreads && s.TrackThreadMembers {
			if t == nil || t.ThreadMember == nil {
				return ErrStateInvalidData
			}
			err = s.ThreadMemberUpdate(t)
		}
	case *ThreadMembersUpdate:
		if s.TrackThreads && s.TrackThreadMembers {
			err = s.ThreadMembersUpdate(t)
		}
	case *ThreadListSync:
		if s.TrackThreads {
			err = s.ThreadListSync(t)
		}
	case *MessageCreate:
		if t == nil || t.Message == nil {
			return ErrStateInvalidData
		}
		s.fillMessageGuildID(t.Message)
		if s.MaxMessageCount != 0 {
			err = s.MessageAdd(t.Message)
		}
		if err == nil {
			s.channelLastMessageIDUpdate(t.ChannelID, t.ID, false)
		}
	case *MessageUpdate:
		if t == nil || t.Message == nil {
			return ErrStateInvalidData
		}
		s.fillMessageGuildID(t.Message)
		if s.MaxMessageCount != 0 {
			err = s.messageUpdate(t)
		}
	case *MessageDelete:
		if t == nil || t.Message == nil {
			return ErrStateInvalidData
		}
		s.fillMessageGuildID(t.Message)
		if s.MaxMessageCount != 0 {
			var old *Message
			old, err = s.Message(t.ChannelID, t.ID)
			if err == nil {
				oldCopy := *old
				t.BeforeDelete = &oldCopy
			}

			err = s.MessageRemove(t.Message)
		}
	case *MessageDeleteBulk:
		if s.MaxMessageCount != 0 {
			if t == nil {
				return ErrStateInvalidData
			}
			for _, mID := range t.Messages {
				s.messageRemoveByID(t.ChannelID, mID)
			}
		}
	case *MessageReactionAdd:
		if s.MaxMessageCount != 0 && s.TrackMessageReactions {
			if t == nil {
				return ErrStateInvalidData
			}
			err = s.messageReactionUpdate(t.MessageReaction, messageReactionAdd)
		}
	case *MessageReactionRemove:
		if s.MaxMessageCount != 0 && s.TrackMessageReactions {
			if t == nil {
				return ErrStateInvalidData
			}
			err = s.messageReactionUpdate(t.MessageReaction, messageReactionRemove)
		}
	case *MessageReactionRemoveAll:
		if s.MaxMessageCount != 0 && s.TrackMessageReactions {
			if t == nil {
				return ErrStateInvalidData
			}
			err = s.messageReactionUpdate(t.MessageReaction, messageReactionRemoveAll)
		}
	case *MessageReactionRemoveEmoji:
		if s.MaxMessageCount != 0 && s.TrackMessageReactions {
			if t == nil {
				return ErrStateInvalidData
			}
			err = s.messageReactionUpdate(t.MessageReaction, messageReactionRemoveEmoji)
		}
	case *MessagePollVoteAdd:
		if s.MaxMessageCount != 0 {
			if t == nil {
				return ErrStateInvalidData
			}
			err = s.messagePollVoteUpdate(t.ChannelID, t.MessageID, t.UserID, t.AnswerID, true)
		}
	case *MessagePollVoteRemove:
		if s.MaxMessageCount != 0 {
			if t == nil {
				return ErrStateInvalidData
			}
			err = s.messagePollVoteUpdate(t.ChannelID, t.MessageID, t.UserID, t.AnswerID, false)
		}
	case *VoiceStateUpdate:
		if s.TrackVoice {
			if t == nil || t.VoiceState == nil {
				return ErrStateInvalidData
			}

			var old *VoiceState
			old, err = s.VoiceState(t.GuildID, t.UserID)
			if err == nil {
				oldCopy := *old
				t.BeforeUpdate = &oldCopy
			}

			err = s.voiceStateUpdate(t)
		}
	case *PresenceUpdate:
		if (s.TrackPresences || s.TrackMembers) && t == nil {
			return ErrStateInvalidData
		}
		if s.TrackPresences {
			err = s.PresenceAdd(t.GuildID, &t.Presence)
			if err != nil {
				return err
			}
		}
		if s.TrackMembers {
			if t.Status == StatusOffline && (t.User == nil ||
				(!t.avatarPresent && t.User.Avatar == "" && !t.globalNamePresent && t.User.GlobalName == "" && t.User.Discriminator == "")) {
				return
			}
			if t.User == nil || t.User.ID == "" {
				return ErrStateInvalidData
			}

			// Keep the lookup and replacement atomic with other member updates.
			s.Lock()
			defer s.Unlock()
			m := s.memberMap[t.GuildID][t.User.ID]

			if m == nil {
				if t.Status == StatusOffline {
					return
				}
				// Member not found; this is a user coming online
				m = &Member{
					GuildID: t.GuildID,
					User:    t.User,
				}
			} else {
				if !presenceChangesMemberUser(m.User, t) {
					// Most presence updates carry only the user ID; the
					// cached member is already current, so skip copying
					// the guild member slice.
					return
				}
				// The cached member is a shared snapshot; mutate a
				// copy and let memberAdd replace it.
				m = copyMember(m)
				if t.Status != StatusOffline && m.User != nil && t.User.Username != "" {
					m.User.Username = t.User.Username
				}
				if m.User != nil && t.User.Discriminator != "" {
					m.User.Discriminator = t.User.Discriminator
				}
				if m.User != nil && (t.avatarPresent || t.User.Avatar != "") {
					m.User.Avatar = t.User.Avatar
				}
				if m.User != nil && (t.globalNamePresent || t.User.GlobalName != "") {
					m.User.GlobalName = t.User.GlobalName
				}
			}

			err = s.memberAdd(m)
		}
	case *UserUpdate:
		if t == nil || t.User == nil || t.User.ID == "" {
			return ErrStateInvalidData
		}
		user := *t.User
		s.Lock()
		s.User = &user
		s.Unlock()
	}

	return
}

// presenceChangesMemberUser reports whether applying the presence update
// would change any cached member user field.
func presenceChangesMemberUser(cached *User, t *PresenceUpdate) bool {
	if cached == nil {
		return false
	}
	if t.Status != StatusOffline && t.User.Username != "" && t.User.Username != cached.Username {
		return true
	}
	if t.User.Discriminator != "" && t.User.Discriminator != cached.Discriminator {
		return true
	}
	if (t.avatarPresent || t.User.Avatar != "") && t.User.Avatar != cached.Avatar {
		return true
	}
	return (t.globalNamePresent || t.User.GlobalName != "") && t.User.GlobalName != cached.GlobalName
}

// UserChannelPermissions returns the permission of a user in a channel.
// userID    : The ID of the user to calculate permissions for.
// channelID : The ID of the channel to calculate permission for.
//
// A channel the bot cannot view arrives with ChannelFlagObfuscated set and
// without its real permission overwrites. On such a channel, and on its
// threads, only the bot itself, the guild owner and administrators have a
// known result. For any other user ErrChannelObfuscated is returned, and
// Discord offers no way to look their permissions up there.
func (s *State) UserChannelPermissions(userID, channelID string) (apermissions int64, err error) {
	if s == nil {
		return 0, ErrNilState
	}

	s.RLock()
	defer s.RUnlock()

	guild, channel, thread, err := s.channelPermissionContext(channelID)
	if err != nil {
		return
	}

	members, ok := s.memberMap[guild.ID]
	if !ok {
		return 0, ErrStateNotFound
	}

	member, ok := members[userID]
	if !ok {
		return 0, ErrStateNotFound
	}

	apermissions = memberPermissions(guild, channel, userID, member.Roles)
	if obfuscatedPermissionsUnknown(channel, apermissions, userID, s.userID()) {
		return 0, ErrChannelObfuscated
	}
	apermissions = finalizeChannelPermissions(apermissions, member, channel.Type, thread)
	return
}

// MessagePermissions returns the permissions of the author of the message
// in the channel in which it was sent.
// ErrChannelObfuscated is returned when the channel has ChannelFlagObfuscated
// set and the permissions of the author cannot be known.
// See UserChannelPermissions.
func (s *State) MessagePermissions(message *Message) (apermissions int64, err error) {
	if s == nil {
		return 0, ErrNilState
	}

	if message.Author == nil || message.Member == nil {
		return 0, ErrMessageIncompletePermissions
	}

	s.RLock()
	defer s.RUnlock()

	guild, channel, thread, err := s.channelPermissionContext(message.ChannelID)
	if err != nil {
		return
	}

	apermissions = memberPermissions(guild, channel, message.Author.ID, message.Member.Roles)
	if obfuscatedPermissionsUnknown(channel, apermissions, message.Author.ID, s.userID()) {
		return 0, ErrChannelObfuscated
	}
	apermissions = finalizeChannelPermissions(apermissions, message.Member, channel.Type, thread)
	return
}

// currentUserID returns the ID of the user the state belongs to, or "" before READY.
func (s *State) currentUserID() string {
	if s == nil {
		return ""
	}
	s.RLock()
	defer s.RUnlock()
	return s.userID()
}

// userID requires the state lock.
func (s *State) userID() string {
	if s.User == nil {
		return ""
	}
	return s.User.ID
}

func (s *State) channelPermissionContext(channelID string) (guild *Guild, channel *Channel, thread bool, err error) {
	var ok bool
	channel, ok = s.channelMap[channelID]
	if !ok {
		err = ErrStateNotFound
		return
	}

	thread = channel.IsThread()
	if thread && channel.ParentID != "" {
		channel, ok = s.channelMap[channel.ParentID]
		if !ok {
			err = ErrStateNotFound
			return
		}
	}

	guild, ok = s.guildMap[channel.GuildID]
	if !ok {
		err = ErrStateNotFound
	}
	return
}

// UserColor returns the color of a user in a channel.
// While colors are defined at a Guild level, determining for a channel is more useful in message handlers.
// 0 is returned in cases of error, which is the color of @everyone.
// userID    : The ID of the user to calculate the color for.
// channelID   : The ID of the channel to calculate the color for.
func (s *State) UserColor(userID, channelID string) int {
	if s == nil {
		return 0
	}

	s.RLock()
	defer s.RUnlock()

	channel, ok := s.channelMap[channelID]
	if !ok {
		return 0
	}

	guild, ok := s.guildMap[channel.GuildID]
	if !ok {
		return 0
	}

	members, ok := s.memberMap[guild.ID]
	if !ok {
		return 0
	}

	member, ok := members[userID]
	if !ok {
		return 0
	}

	return firstRoleColorColor(guild, member.Roles)
}

// MessageColor returns the color of the author's name as displayed
// in the client associated with this message.
func (s *State) MessageColor(message *Message) int {
	if s == nil {
		return 0
	}

	if message.Member == nil || message.Member.Roles == nil {
		return 0
	}

	s.RLock()
	defer s.RUnlock()

	channel, ok := s.channelMap[message.ChannelID]
	if !ok {
		return 0
	}

	guild, ok := s.guildMap[channel.GuildID]
	if !ok {
		return 0
	}

	return firstRoleColorColor(guild, message.Member.Roles)
}

func firstRoleColorColor(guild *Guild, memberRoles []string) int {
	roles := make(Roles, 0, len(guild.Roles))
	for _, role := range guild.Roles {
		if role != nil {
			roles = append(roles, role)
		}
	}
	sort.Sort(roles)

	for _, role := range roles {
		for _, roleID := range memberRoles {
			if role.ID == roleID {
				if role.Color != 0 {
					return role.Color
				}
			}
		}
	}

	for _, role := range roles {
		if role.ID == guild.ID {
			return role.Color
		}
	}

	return 0
}
