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
	"sync/atomic"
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
//
// Callers inspecting exported State fields directly must synchronize via
// State.RLock/State.Lock/State.TryRLock/State.TryLock/State.RLocker rather
// than bypassing them through the embedded sync.RWMutex field directly.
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

	// Sharded per-guild and per-channel caches with lock-free atomic read
	// snapshots so readers never contend on State.RWMutex. channelMap is
	// maintained in lockstep under State.RWMutex.Lock().
	stripes           [stateStripeCount]guildStripe
	chanStripes       [stateStripeCount]chanStripe
	activeStripes     uint64
	activeChanStripes uint64
	extLockedGuilds   []*guildCache
	channelMap        map[string]*Channel

	// Flat lock-free guild lookup snapshot lazily built from allGuilds.
	guildsSnapMu sync.Mutex
	allGuilds    map[string]*guildCache
	guildsSnap   atomic.Pointer[map[string]*guildCache]

	// Cached current user ID for lock-free obfuscated permission checks.
	cachedUserID atomic.Pointer[string]

	// External snapshot observation epochs incremented by State.RLock/Lock,
	// plus count of guilds queued with deferred slice patches or unsynced slots.
	externalEpoch        atomic.Uint64
	externalWriteEpoch   atomic.Uint64
	dirtyGuildCount      atomic.Int64
	publishedChanStripes atomic.Uint64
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
		channelMap:            make(map[string]*Channel),
	}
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

func (s *State) replaceGuildAtSlot(gc *guildCache, oldGuild, newGuild *Guild) {
	slot := gc.guildSlot
	if slot >= 0 && slot < len(s.Guilds) {
		if guild := s.Guilds[slot]; guild == oldGuild || (guild != nil && guild.ID == newGuild.ID) {
			s.Guilds[slot] = newGuild
			gc.guildSlotSynced = true
			return
		}
	}
	// Reachable only when holding s.RWMutex.Lock() (via lockGuildWrite upgrade
	// or a structural operation).
	for i, guild := range s.Guilds {
		if guild == oldGuild || (guild != nil && guild.ID == newGuild.ID) {
			s.Guilds[i] = newGuild
			gc.guildSlot = i
			gc.guildSlotSynced = true
			return
		}
	}
	gc.guildSlot = len(s.Guilds)
	gc.guildSlotSynced = true
	s.Guilds = append(s.Guilds, newGuild)
}

func (s *State) updateGuildMemberCount(guildID string, delta int) error {
	st := &s.stripes[stateStripeIndex(guildID)]
	gc, ok := st.guilds[guildID]
	if !ok {
		return ErrStateNotFound
	}

	g := gc.ensureGuildWritableLocked(s)
	g.MemberCount += delta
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
	replaceStage := guild.StageInstances != nil
	replaceScheduled := guild.GuildScheduledEvents != nil
	replaceSoundboard := guild.SoundboardSounds != nil

	s.RWMutex.Lock()
	defer s.RWMutex.Unlock()

	if s.channelMap == nil {
		s.channelMap = make(map[string]*Channel)
	}

	idx := stateStripeIndex(guild.ID)
	st := &s.stripes[idx]
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.guilds == nil {
		st.guilds = make(map[string]*guildCache)
	}

	if gc, ok := st.guilds[guild.ID]; ok {
		gc.mu.Lock()
		defer gc.unlockWrite()
		gc.observeExposureLocked(s)
		if len(gc.pendingMembers) > 0 || len(gc.pendingPresences) > 0 {
			gc.materializePendingIntoNewGuildLocked()
		}
		g := gc.guild

		// Update the channels to point to the right guild, adding them to the channelMap as we go
		for _, c := range guild.Channels {
			if c == nil {
				continue
			}
			s.setChannelLocked(c, gc)
		}

		// Add all the threads to the state in case of thread sync list.
		for _, t := range guild.Threads {
			if t == nil {
				continue
			}
			s.setChannelLocked(t, gc)
		}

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
		} else {
			gc.ownedSlices &^= sliceOwnedRoles
			gc.roles = nil
			if gc.permSnap.Load() != nil {
				gc.permSnap.Store(nil)
			}
			if gc.permView.Load() != nil {
				gc.permView.Store(nil)
			}
		}
		if guild.OwnerID != g.OwnerID {
			if gc.permSnap.Load() != nil {
				gc.permSnap.Store(nil)
			}
			if gc.permView.Load() != nil {
				gc.permView.Store(nil)
			}
		}
		if guild.Emojis == nil && s.TrackEmojis {
			guild.Emojis = g.Emojis
		} else {
			gc.ownedSlices &^= sliceOwnedEmojis
			gc.emojis = nil
		}
		if guild.Stickers == nil && s.TrackStickers {
			guild.Stickers = g.Stickers
		}
		if guild.Members == nil && s.TrackMembers {
			guild.Members = g.Members
			if gc.members == nil && !gc.membersDirty {
				gc.rebuildMembers(guild.Members)
			}
		} else {
			gc.ownedSlices &^= sliceOwnedMembers
			gc.membersBacking = nil
			gc.membersAppendable = false
			if s.TrackMembers {
				gc.rebuildMembers(guild.Members)
			} else {
				gc.members = nil
				gc.deltaMembers = nil
				gc.membersReadOnly = false
				gc.membersDirty = false
				if gc.memberView.Load() != nil {
					gc.memberView.Store(nil)
				}
				if gc.permView.Load() != nil {
					gc.permView.Store(nil)
				}
			}
		}
		if guild.Presences == nil && s.TrackPresences {
			guild.Presences = g.Presences
		} else {
			gc.ownedSlices &^= sliceOwnedPresences
			gc.presencesBacking = nil
			gc.presencesAppendable = false
			if s.TrackPresences {
				gc.rebuildPresences(guild.Presences)
			} else {
				gc.presences = nil
				gc.presencesDirty = false
			}
		}
		if guild.Channels == nil && s.TrackChannels {
			guild.Channels = g.Channels
		} else {
			gc.ownedSlices &^= sliceOwnedChannels
			gc.channelSlot = nil
		}
		if guild.Threads == nil && s.TrackThreads {
			guild.Threads = g.Threads
			if !s.TrackThreadMembers {
				for _, thread := range guild.Threads {
					if thread != nil && (thread.Member != nil || thread.Members != nil) {
						guild.Threads = threadsWithoutMembers(guild.Threads)
						gc.ownedSlices &^= sliceOwnedThreads
						gc.threadSlot = nil
						for _, filtered := range guild.Threads {
							if filtered != nil {
								s.setChannelLocked(filtered, gc)
							}
						}
						break
					}
				}
			}
		} else {
			gc.ownedSlices &^= sliceOwnedThreads
			gc.threadSlot = nil
		}
		if guild.VoiceStates == nil && s.TrackVoice {
			guild.VoiceStates = g.VoiceStates
		} else {
			gc.ownedSlices &^= sliceOwnedVoiceStates
			gc.voiceStates = nil
		}
		if guild.StageInstances == nil {
			guild.StageInstances = g.StageInstances
		} else if replaceStage {
			gc.ownedSlices &^= sliceOwnedStageInstances
		}
		if guild.GuildScheduledEvents == nil {
			guild.GuildScheduledEvents = g.GuildScheduledEvents
		} else if replaceScheduled {
			gc.ownedSlices &^= sliceOwnedScheduledEvents
		}
		if guild.SoundboardSounds == nil {
			guild.SoundboardSounds = g.SoundboardSounds
		} else if replaceSoundboard {
			gc.ownedSlices &^= sliceOwnedSoundboardSounds
		}

		if replaceChannels {
			// New channels were already overwritten via setChannelLocked above;
			// delete only IDs absent from the replacement so retained channels
			// never transiently disappear for concurrent readers.
			newIDs := make(map[string]struct{}, len(guild.Channels))
			for _, c := range guild.Channels {
				if c != nil {
					newIDs[c.ID] = struct{}{}
				}
			}
			for _, c := range g.Channels {
				if c != nil {
					if _, keep := newIDs[c.ID]; !keep {
						s.deleteChannelLocked(c.ID)
					}
				}
			}
		}
		if replaceThreads {
			newIDs := make(map[string]struct{}, len(guild.Threads))
			for _, t := range guild.Threads {
				if t != nil {
					newIDs[t.ID] = struct{}{}
				}
			}
			for _, t := range g.Threads {
				if t != nil {
					if _, keep := newIDs[t.ID]; !keep {
						s.deleteChannelLocked(t.ID)
					}
				}
			}
		}
		if !s.TrackChannels {
			for _, c := range g.Channels {
				if c != nil {
					s.deleteChannelLocked(c.ID)
				}
			}
		}
		if !s.TrackThreads {
			for _, t := range g.Threads {
				if t != nil {
					s.deleteChannelLocked(t.ID)
				}
			}
		}
		gc.guild = guild
		gc.ownedEpoch = s.externalEpoch.Load()
		writeEpoch := s.externalWriteEpoch.Load()
		gc.writeEpoch = writeEpoch
		gc.slotEpoch = writeEpoch
		s.replaceGuildAtSlot(gc, g, guild)
		return nil
	}

	gc := newGuildCache(guild, st, len(s.Guilds), s.TrackMembers, s.TrackPresences, s.externalEpoch.Load(), s.externalWriteEpoch.Load())
	st.guilds[guild.ID] = gc
	s.setAllGuildLocked(guild.ID, gc)
	s.activeStripes |= uint64(1) << idx
	s.Guilds = append(s.Guilds, guild)

	for _, c := range guild.Channels {
		if c == nil {
			continue
		}
		s.setChannelLocked(c, gc)
	}
	for _, t := range guild.Threads {
		if t == nil {
			continue
		}
		s.setChannelLocked(t, gc)
	}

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

	s.RWMutex.Lock()
	defer s.RWMutex.Unlock()

	idx := stateStripeIndex(guild.ID)
	st := &s.stripes[idx]
	st.mu.Lock()
	gc, ok := st.guilds[guild.ID]
	if !ok {
		st.mu.Unlock()
		return ErrStateNotFound
	}
	gc.mu.Lock()
	old := gc.guild
	wasDirty := gc.inDirtyList
	gc.inDirtyList = false
	gc.removed = true
	gc.pendingMembers = nil
	gc.pendingMembersView = nil
	gc.pendingPresences = nil
	gc.pendingPresencesView = nil
	gc.published.Store(nil)
	gc.guildView.Store(nil)
	gc.permSnap.Store(nil)
	gc.permView.Store(nil)
	gc.memberView.Store(nil)
	gc.mu.Unlock()
	if wasDirty {
		for i, d := range st.dirtyGuilds {
			if d == gc {
				last := len(st.dirtyGuilds) - 1
				st.dirtyGuilds[i] = st.dirtyGuilds[last]
				st.dirtyGuilds[last] = nil
				st.dirtyGuilds = st.dirtyGuilds[:last]
				s.dirtyGuildCount.Add(-1)
				break
			}
		}
	}
	delete(st.guilds, guild.ID)
	s.deleteAllGuildLocked(guild.ID)
	if len(st.guilds) == 0 {
		s.activeStripes &^= uint64(1) << idx
	}
	st.mu.Unlock()

	for _, channel := range old.Channels {
		if channel != nil {
			s.deleteChannelLocked(channel.ID)
		}
	}
	for _, thread := range old.Threads {
		if thread != nil {
			s.deleteChannelLocked(thread.ID)
		}
	}

	for i, g := range s.Guilds {
		if g != nil && g.ID == guild.ID {
			copy(s.Guilds[i:], s.Guilds[i+1:])
			s.Guilds[len(s.Guilds)-1] = nil
			s.Guilds = s.Guilds[:len(s.Guilds)-1]
			for j := i; j < len(s.Guilds); j++ {
				if sg := s.Guilds[j]; sg != nil {
					if sgc, exists := s.stripes[stateStripeIndex(sg.ID)].guilds[sg.ID]; exists && sgc.guildSlot > j {
						sgc.guildSlot = j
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

	for {
		gc, ok := s.lookupGuildLockFree(guildID)
		if !ok {
			return nil, ErrStateNotFound
		}
		if g := gc.published.Load(); g != nil {
			if !gc.readSincePublish.Load() {
				gc.readSincePublish.Store(true)
			}
			return g, nil
		}
		if vs := gc.guildView.Load(); vs != nil {
			if g := vs.materialized.Load(); g != nil {
				if !gc.readSincePublish.Load() {
					gc.readSincePublish.Store(true)
				}
				return g, nil
			}
			return vs.materialize(gc), nil
		}
		g, err := gc.readGuildCold()
		if err == ErrStateNotFound {
			if cur, ok := s.lookupGuildLockFree(guildID); ok && cur != gc {
				continue
			}
		}
		return g, err
	}
}

func (s *State) presenceAddLocked(guildID string, presence *Presence) error {
	st := &s.stripes[stateStripeIndex(guildID)]
	st.mu.Lock()
	defer st.mu.Unlock()
	gc, ok := st.guilds[guildID]
	if !ok {
		return ErrStateNotFound
	}
	gc.mu.Lock()
	defer gc.unlockWrite()
	return gc.addOrUpdatePresenceLocked(s, presence)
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
	if presence == nil || presence.User == nil || presence.User.ID == "" {
		return ErrStateInvalidData
	}

	gc, st, fullLock, ok := s.lockGuildWrite(guildID)
	if !ok {
		return ErrStateNotFound
	}
	defer s.unlockGuildWrite(gc, st, fullLock)

	return gc.addOrUpdatePresenceLocked(s, presence)
}

// PresenceRemove removes a presence from the current world state.
func (s *State) PresenceRemove(guildID string, presence *Presence) error {
	if s == nil {
		return ErrNilState
	}

	if presence == nil || presence.User == nil || presence.User.ID == "" {
		return ErrStateInvalidData
	}

	gc, st, fullLock, ok := s.lockGuildWrite(guildID)
	if !ok {
		return ErrStateNotFound
	}
	defer s.unlockGuildWrite(gc, st, fullLock)

	return gc.removePresenceLocked(s, presence.User.ID)
}

// Presence gets a presence by ID from a guild.
func (s *State) Presence(guildID, userID string) (*Presence, error) {
	if s == nil {
		return nil, ErrNilState
	}

	gc, ok := s.lookupGuildLockFree(guildID)
	if !ok {
		return nil, ErrStateNotFound
	}

	gc.mu.RLock()
	defer gc.mu.RUnlock()
	if gc.removed {
		return nil, ErrStateNotFound
	}

	if userID != "" && gc.presences != nil && !gc.presencesDirty && gc.writeEpoch == s.externalWriteEpoch.Load() {
		if entry, ok := gc.presences[userID]; ok {
			return entry.presence, nil
		}
		return nil, ErrStateNotFound
	}

	for _, p := range gc.guild.Presences {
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

func (s *State) memberAddLocked(member *Member) error {
	st := &s.stripes[stateStripeIndex(member.GuildID)]
	st.mu.Lock()
	defer st.mu.Unlock()
	gc, ok := st.guilds[member.GuildID]
	if !ok {
		return ErrStateNotFound
	}
	gc.mu.Lock()
	defer gc.unlockWrite()
	return gc.addOrUpdateMemberLocked(s, copyMember(member))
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

	gc, st, fullLock, ok := s.lockGuildWrite(member.GuildID)
	if !ok {
		return ErrStateNotFound
	}
	defer s.unlockGuildWrite(gc, st, fullLock)

	return gc.addOrUpdateMemberLocked(s, copyMember(member))
}

// MemberRemove removes a member from current world state.
func (s *State) MemberRemove(member *Member) error {
	if s == nil {
		return ErrNilState
	}

	if member == nil || member.User == nil {
		return ErrStateInvalidData
	}

	gc, st, fullLock, ok := s.lockGuildWrite(member.GuildID)
	if !ok {
		return ErrStateNotFound
	}
	defer s.unlockGuildWrite(gc, st, fullLock)

	_, err := gc.removeMemberLocked(s, member.User.ID)
	return err
}

// Member gets a member by ID from a guild.
func (s *State) Member(guildID, userID string) (*Member, error) {
	if s == nil {
		return nil, ErrNilState
	}

	for {
		gc, ok := s.lookupGuildLockFree(guildID)
		if !ok {
			return nil, ErrStateNotFound
		}

		if v := gc.memberView.Load(); v != nil {
			if member, found := v.lookup(userID); found {
				return member, nil
			}
			return nil, ErrStateNotFound
		}

		gc.mu.Lock()
		if gc.removed {
			gc.mu.Unlock()
			if cur, exists := s.lookupGuildLockFree(guildID); exists && cur != gc {
				continue
			}
			return nil, ErrStateNotFound
		}
		v := gc.publishMemberViewLocked(s)
		gc.mu.Unlock()

		if member, found := v.lookup(userID); found {
			return member, nil
		}
		return nil, ErrStateNotFound
	}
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

	gc, st, fullLock, ok := s.lockGuildWrite(guildID)
	if !ok {
		return ErrStateNotFound
	}
	defer s.unlockGuildWrite(gc, st, fullLock)

	gc.addOrUpdateRoleLocked(s, role)
	return nil
}

// RoleRemove removes a role from current world state by ID.
func (s *State) RoleRemove(guildID, roleID string) error {
	if s == nil {
		return ErrNilState
	}

	gc, st, fullLock, ok := s.lockGuildWrite(guildID)
	if !ok {
		return ErrStateNotFound
	}
	defer s.unlockGuildWrite(gc, st, fullLock)

	return gc.removeRoleLocked(s, roleID)
}

// Role gets a role by ID from a guild.
func (s *State) Role(guildID, roleID string) (*Role, error) {
	if s == nil {
		return nil, ErrNilState
	}

	gc, ok := s.lookupGuildLockFree(guildID)
	if !ok {
		return nil, ErrStateNotFound
	}

	gc.mu.RLock()
	defer gc.mu.RUnlock()
	if gc.removed {
		return nil, ErrStateNotFound
	}

	if gc.roles != nil && gc.writeEpoch == s.externalWriteEpoch.Load() {
		if entry, ok := gc.roles[roleID]; ok {
			return entry.role, nil
		}
		return nil, ErrStateNotFound
	}

	for _, r := range gc.guild.Roles {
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

	gc, st, fullLock, ok := s.lockGuildWrite(sound.GuildID)
	if !ok {
		return nil, nil
	}
	defer s.unlockGuildWrite(gc, st, fullLock)

	sounds := gc.ensureSoundboardSoundsWritableLocked(s)
	for i, cached := range sounds {
		if cached != nil && cached.SoundID == sound.SoundID {
			sounds[i] = copySoundboardSound(sound)
			return copySoundboardSound(cached), nil
		}
	}

	gc.guild.SoundboardSounds = append(sounds, copySoundboardSound(sound))
	return nil, nil
}

func (s *State) guildStageInstanceAdd(instance *StageInstance) (*StageInstance, error) {
	if instance == nil || instance.ID == "" || instance.GuildID == "" {
		return nil, ErrStateInvalidData
	}

	gc, st, fullLock, ok := s.lockGuildWrite(instance.GuildID)
	if !ok {
		return nil, ErrStateNotFound
	}
	defer s.unlockGuildWrite(gc, st, fullLock)

	instances := gc.ensureStageInstancesWritableLocked(s)
	for i, cached := range instances {
		if cached != nil && cached.ID == instance.ID {
			instances[i] = copyStageInstance(instance)
			return copyStageInstance(cached), nil
		}
	}

	gc.guild.StageInstances = append(instances, copyStageInstance(instance))
	return nil, nil
}

func (s *State) guildStageInstanceRemove(guildID, instanceID string) (*StageInstance, error) {
	if guildID == "" || instanceID == "" {
		return nil, ErrStateInvalidData
	}

	gc, st, fullLock, ok := s.lockGuildWrite(guildID)
	if !ok {
		return nil, ErrStateNotFound
	}
	defer s.unlockGuildWrite(gc, st, fullLock)

	for i, instance := range gc.guild.StageInstances {
		if instance != nil && instance.ID == instanceID {
			instances := gc.ensureStageInstancesWritableLocked(s)
			copy(instances[i:], instances[i+1:])
			instances[len(instances)-1] = nil
			gc.guild.StageInstances = instances[:len(instances)-1]
			return copyStageInstance(instance), nil
		}
	}

	return nil, ErrStateNotFound
}

func (s *State) guildSoundboardSoundRemove(guildID, soundID string) (*SoundboardSound, error) {
	if guildID == "" || soundID == "" {
		return nil, ErrStateInvalidData
	}

	gc, st, fullLock, ok := s.lockGuildWrite(guildID)
	if !ok {
		return nil, nil
	}
	defer s.unlockGuildWrite(gc, st, fullLock)

	for i, sound := range gc.guild.SoundboardSounds {
		if sound == nil || sound.SoundID != soundID {
			continue
		}

		sounds := gc.ensureSoundboardSoundsWritableLocked(s)
		copy(sounds[i:], sounds[i+1:])
		sounds[len(sounds)-1] = nil
		gc.guild.SoundboardSounds = sounds[:len(sounds)-1]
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

	gc, st, fullLock, ok := s.lockGuildWrite(guildID)
	if !ok {
		return nil
	}
	defer s.unlockGuildWrite(gc, st, fullLock)

	g := gc.ensureGuildWritableLocked(s)
	g.SoundboardSounds = copied
	gc.ownedSlices |= sliceOwnedSoundboardSounds
	return nil
}

func (s *State) guildScheduledEventAdd(event *GuildScheduledEvent, preserveUserCount bool) (*GuildScheduledEvent, error) {
	if event == nil || event.ID == "" || event.GuildID == "" {
		return nil, ErrStateInvalidData
	}

	gc, st, fullLock, ok := s.lockGuildWrite(event.GuildID)
	if !ok {
		return nil, ErrStateNotFound
	}
	defer s.unlockGuildWrite(gc, st, fullLock)

	events := gc.ensureScheduledEventsWritableLocked(s)
	for i, cached := range events {
		if cached != nil && cached.ID == event.ID {
			copied := copyGuildScheduledEvent(event)
			if preserveUserCount {
				copied.UserCount = cached.UserCount
			}
			events[i] = copied
			return copyGuildScheduledEvent(cached), nil
		}
	}

	gc.guild.GuildScheduledEvents = append(events, copyGuildScheduledEvent(event))
	return nil, nil
}

func (s *State) guildScheduledEventRemove(guildID, eventID string) (*GuildScheduledEvent, error) {
	if guildID == "" || eventID == "" {
		return nil, ErrStateInvalidData
	}

	gc, st, fullLock, ok := s.lockGuildWrite(guildID)
	if !ok {
		return nil, ErrStateNotFound
	}
	defer s.unlockGuildWrite(gc, st, fullLock)

	for i, event := range gc.guild.GuildScheduledEvents {
		if event != nil && event.ID == eventID {
			events := gc.ensureScheduledEventsWritableLocked(s)
			copy(events[i:], events[i+1:])
			events[len(events)-1] = nil
			gc.guild.GuildScheduledEvents = events[:len(events)-1]
			return copyGuildScheduledEvent(event), nil
		}
	}

	return nil, ErrStateNotFound
}

func (s *State) updateGuildScheduledEventUserCount(guildID, eventID string, delta int) error {
	if guildID == "" || eventID == "" {
		return ErrStateInvalidData
	}

	gc, st, fullLock, ok := s.lockGuildWrite(guildID)
	if !ok {
		return nil
	}
	defer s.unlockGuildWrite(gc, st, fullLock)

	for i, event := range gc.guild.GuildScheduledEvents {
		if event == nil || event.ID != eventID {
			continue
		}

		events := gc.ensureScheduledEventsWritableLocked(s)
		updatedEvent := copyGuildScheduledEvent(event)
		updatedEvent.UserCount += delta
		if updatedEvent.UserCount < 0 {
			updatedEvent.UserCount = 0
		}
		events[i] = updatedEvent
		return nil
	}

	return nil
}

func (s *State) replaceChannel(oldChannel, newChannel *Channel) *guildCache {
	// Guild channels carry their guild ID; go straight to that guild and
	// only fall back to the full scan when the channel is not found there.
	if newChannel.GuildID != "" {
		st := &s.stripes[stateStripeIndex(newChannel.GuildID)]
		st.mu.Lock()
		gc, ok := st.guilds[newChannel.GuildID]
		found := false
		if ok {
			gc.mu.Lock()
			found = gc.replaceChannelLocked(s, oldChannel, newChannel)
			gc.unlockWrite()
		}
		st.mu.Unlock()
		if found {
			return gc
		}
	}

	for i, channel := range s.PrivateChannels {
		if channel == oldChannel || (channel != nil && channel.ID == newChannel.ID) {
			s.PrivateChannels[i] = newChannel
			return nil
		}
	}

	for _, guild := range s.Guilds {
		if guild == nil {
			continue
		}
		st := &s.stripes[stateStripeIndex(guild.ID)]
		st.mu.Lock()
		gc, ok := st.guilds[guild.ID]
		found := false
		if ok {
			gc.mu.Lock()
			found = gc.replaceChannelLocked(s, oldChannel, newChannel)
			gc.unlockWrite()
		}
		st.mu.Unlock()
		if found {
			return gc
		}
	}
	return nil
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

	s.RWMutex.Lock()
	defer s.RWMutex.Unlock()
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
		gc := s.replaceChannel(c, channel)
		s.setChannelLocked(channel, gc)
		return nil
	}

	if channel.Type == ChannelTypeDM || channel.Type == ChannelTypeGroupDM {
		s.PrivateChannels = append(s.PrivateChannels, channel)
		s.setChannelLocked(channel, nil)
		return nil
	}

	st := &s.stripes[stateStripeIndex(channel.GuildID)]
	st.mu.Lock()
	gc, ok := st.guilds[channel.GuildID]
	if !ok {
		st.mu.Unlock()
		return ErrStateNotFound
	}
	gc.mu.Lock()

	if channel.IsThread() {
		threads := gc.ensureThreadsWritableLocked(s)
		slot := len(threads)
		threads = append(threads, channel)
		gc.guild.Threads = threads
		if gc.threadSlot != nil {
			gc.threadSlot[channel.ID] = slot
		}
	} else {
		channels := gc.ensureChannelsWritableLocked(s)
		slot := len(channels)
		channels = append(channels, channel)
		gc.guild.Channels = channels
		if gc.channelSlot != nil {
			gc.channelSlot[channel.ID] = slot
		}
	}
	gc.unlockWrite()
	st.mu.Unlock()

	s.setChannelLocked(channel, gc)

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

	s.RWMutex.Lock()
	defer s.RWMutex.Unlock()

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
		s.deleteChannelLocked(channel.ID)
		return nil
	}

	st := &s.stripes[stateStripeIndex(cached.GuildID)]
	st.mu.Lock()
	gc, ok := st.guilds[cached.GuildID]
	if !ok {
		st.mu.Unlock()
		return ErrStateNotFound
	}
	gc.mu.Lock()

	gc.beginOpLocked(s)
	if cached.IsThread() {
		threads := gc.ensureThreadsWritableLocked(s)
		slot := -1
		if gc.threadSlot != nil {
			if idx, ok := gc.threadSlot[channel.ID]; ok && idx >= 0 && idx < len(threads) && threads[idx] != nil && threads[idx].ID == channel.ID {
				slot = idx
			}
		}
		if slot < 0 {
			for i, t := range threads {
				if t != nil && t.ID == channel.ID {
					slot = i
					break
				}
			}
		}
		if slot >= 0 {
			copy(threads[slot:], threads[slot+1:])
			threads[len(threads)-1] = nil
			threads = threads[:len(threads)-1]
			gc.guild.Threads = threads
			if gc.threadSlot != nil {
				delete(gc.threadSlot, channel.ID)
				for i := slot; i < len(threads); i++ {
					if t := threads[i]; t != nil {
						if cur, exists := gc.threadSlot[t.ID]; !exists || cur == i+1 {
							gc.threadSlot[t.ID] = i
						}
					}
				}
			}
		}
	} else {
		channels := gc.ensureChannelsWritableLocked(s)
		slot := -1
		if gc.channelSlot != nil {
			if idx, ok := gc.channelSlot[channel.ID]; ok && idx >= 0 && idx < len(channels) && channels[idx] != nil && channels[idx].ID == channel.ID {
				slot = idx
			}
		}
		if slot < 0 {
			for i, c := range channels {
				if c != nil && c.ID == channel.ID {
					slot = i
					break
				}
			}
		}
		if slot >= 0 {
			copy(channels[slot:], channels[slot+1:])
			channels[len(channels)-1] = nil
			channels = channels[:len(channels)-1]
			gc.guild.Channels = channels
			if gc.channelSlot != nil {
				delete(gc.channelSlot, channel.ID)
				for i := slot; i < len(channels); i++ {
					if c := channels[i]; c != nil {
						if cur, exists := gc.channelSlot[c.ID]; !exists || cur == i+1 {
							gc.channelSlot[c.ID] = i
						}
					}
				}
			}
		}
		s.removeChildThreadsFromCache(gc, cached.ID)
	}
	gc.endOpLocked()
	gc.unlockWrite()
	st.mu.Unlock()

	s.deleteChannelLocked(channel.ID)

	return nil
}

// removeChildThreadsFromCache removes child threads of parentID from gc.
// Requires State.RWMutex.Lock() and the guild's stripe lock.
func (s *State) removeChildThreadsFromCache(gc *guildCache, parentID string) {
	g := gc.ensureGuildWritableLocked(s)
	threads := g.Threads
	hasChild := false
	for _, thread := range threads {
		if thread != nil && thread.ParentID == parentID {
			hasChild = true
			break
		}
	}
	if !hasChild {
		return
	}
	filtered := make([]*Channel, 0, len(threads))
	for _, thread := range threads {
		if thread != nil && thread.ParentID == parentID {
			s.deleteChannelLocked(thread.ID)
			continue
		}
		filtered = append(filtered, thread)
	}
	g.Threads = filtered
	gc.ownedSlices |= sliceOwnedThreads
	gc.threadSlot = nil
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

	s.RWMutex.Lock()
	defer s.RWMutex.Unlock()

	st := &s.stripes[stateStripeIndex(tls.GuildID)]
	st.mu.Lock()
	defer st.mu.Unlock()

	gc, ok := st.guilds[tls.GuildID]
	if !ok {
		return ErrStateNotFound
	}
	gc.mu.Lock()
	defer gc.unlockWrite()

	// This algorithm filters out archived or
	// threads which are children of channels in channelIDs
	// and then it adds all synced threads to guild threads and cache
	g := gc.beginOpLocked(s)
	defer gc.endOpLocked()
	oldThreads := g.Threads
	threads := gc.ensureThreadsWritableLocked(s)
	kept := threads[:0]
	var removedBuf [16]string
	removedIDs := removedBuf[:0]
outer:
	for _, t := range oldThreads {
		if t == nil {
			continue
		}
		active := t.ThreadMetadata == nil || !t.ThreadMetadata.Archived
		if active && tls.ChannelIDs != nil {
			for _, v := range tls.ChannelIDs {
				if t.ParentID == v {
					removedIDs = append(removedIDs, t.ID)
					continue outer
				}
			}
			kept = append(kept, t)
		} else {
			removedIDs = append(removedIDs, t.ID)
		}
	}
	var memberByID map[string]*ThreadMember
	if s.TrackThreadMembers && len(tls.Members) > 0 {
		memberByID = make(map[string]*ThreadMember, len(tls.Members))
		for _, m := range tls.Members {
			memberByID[m.ID] = m
		}
	}
	var syncedIDs map[string]struct{}
	if len(removedIDs) > 0 && len(tls.Threads) > 16 {
		syncedIDs = make(map[string]struct{}, len(tls.Threads))
	}
	for _, t := range tls.Threads {
		if syncedIDs != nil {
			syncedIDs[t.ID] = struct{}{}
		}
		if !s.TrackThreadMembers {
			t = threadWithoutMembers(t)
		} else if memberByID != nil {
			if m, ok := memberByID[t.ID]; ok {
				// Populate the caller's thread and publish a finalized copy so
				// concurrent Channel() readers never observe a half-updated thread.
				t.Member = m
				copied := *t
				copied.Member = m
				t = &copied
				delete(memberByID, t.ID)
			}
		}
		s.setChannelLocked(t, gc)
		kept = append(kept, t)
	}
	for _, id := range removedIDs {
		if syncedIDs != nil {
			if _, ok := syncedIDs[id]; ok {
				continue
			}
		} else {
			readded := false
			for _, t := range tls.Threads {
				if t.ID == id {
					readded = true
					break
				}
			}
			if readded {
				continue
			}
		}
		s.deleteChannelLocked(id)
	}
	g.Threads = kept

	for id, m := range memberByID {
		if c, ok := s.channelMap[id]; ok {
			copied := *c
			copied.Member = m
			s.setChannelLocked(&copied, gc)
			replaceThreadInGuild(g, c, &copied)
		}
	}
	if len(g.Threads) < len(threads) {
		threadSlots := g.Threads[:len(threads)]
		for i := len(g.Threads); i < len(threadSlots); i++ {
			threadSlots[i] = nil
		}
	}
	gc.threadSlot = nil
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

	s.RWMutex.Lock()
	defer s.RWMutex.Unlock()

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
			if err := s.memberAddLocked(&member); err != nil {
				return err
			}
		}
		if s.TrackPresences && addedMember.Presence != nil {
			if err := s.presenceAddLocked(tmu.GuildID, addedMember.Presence); err != nil {
				return err
			}
		}
	}
	updated.MemberCount = tmu.MemberCount
	gc := s.replaceChannel(thread, &updated)
	s.setChannelLocked(&updated, gc)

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

	s.RWMutex.Lock()
	defer s.RWMutex.Unlock()

	thread, ok := s.channelMap[mu.ID]
	if !ok {
		return ErrStateNotFound
	}
	updated := *thread
	updated.Member = mu.ThreadMember
	gc := s.replaceChannel(thread, &updated)
	s.setChannelLocked(&updated, gc)
	return nil
}

// Channel gets a channel by ID, it will look in all guilds and private channels.
func (s *State) Channel(channelID string) (*Channel, error) {
	if s == nil {
		return nil, ErrNilState
	}

	if c, ok := s.lookupChannel(channelID); ok {
		return c, nil
	}

	return nil, ErrStateNotFound
}

// Emoji returns an emoji for a guild and emoji id.
func (s *State) Emoji(guildID, emojiID string) (*Emoji, error) {
	if s == nil {
		return nil, ErrNilState
	}

	gc, ok := s.lookupGuildLockFree(guildID)
	if !ok {
		return nil, ErrStateNotFound
	}

	gc.mu.RLock()
	defer gc.mu.RUnlock()
	if gc.removed {
		return nil, ErrStateNotFound
	}

	if gc.emojis != nil && gc.writeEpoch == s.externalWriteEpoch.Load() {
		if entry, ok := gc.emojis[emojiID]; ok {
			return entry.emoji, nil
		}
		return nil, ErrStateNotFound
	}

	for _, e := range gc.guild.Emojis {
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

	gc, st, fullLock, ok := s.lockGuildWrite(guildID)
	if !ok {
		return ErrStateNotFound
	}
	defer s.unlockGuildWrite(gc, st, fullLock)

	gc.addOrUpdateEmojiLocked(s, emoji)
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

	gc, st, fullLock, ok := s.lockGuildWrite(guildID)
	if !ok {
		return ErrStateNotFound
	}
	defer s.unlockGuildWrite(gc, st, fullLock)

	gc.beginOpLocked(s)
	defer gc.endOpLocked()
	for _, e := range emojis {
		gc.addOrUpdateEmojiLocked(s, e)
	}
	return nil
}

// channelLastMessageIDUpdate applies create events without requiring message caching.
// A newly created thread changes its parent's last_message_id only for forum/media channels.
func (s *State) channelLastMessageIDUpdate(channelID, messageID string, threadCreated bool) {
	if messageID == "" {
		return
	}
	s.RWMutex.Lock()
	defer s.RWMutex.Unlock()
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
	gc := s.replaceChannel(channel, &updated)
	s.setChannelLocked(&updated, gc)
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

	s.RWMutex.Lock()
	defer s.RWMutex.Unlock()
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
			gc := s.replaceChannel(c, &updated)
			s.setChannelLocked(&updated, gc)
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

	gc := s.replaceChannel(c, &updated)
	s.setChannelLocked(&updated, gc)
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
	if update.raw == nil {
		return update.Message, nil
	}

	var message Message
	if err := json.Unmarshal(update.raw, &message); err != nil {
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

	s.RWMutex.Lock()
	defer s.RWMutex.Unlock()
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
		var fields map[string]json.RawMessage
		if update.raw == nil {
			fields = legacyMessageUpdateFields(message)
		} else if fields, err = jsonObjectFields(update.raw); err != nil {
			return err
		}
		updated.Messages[i] = mergeMessageUpdate(cached, message, fields)
		gc := s.replaceChannel(c, &updated)
		s.setChannelLocked(&updated, gc)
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
	gc := s.replaceChannel(c, &updated)
	s.setChannelLocked(&updated, gc)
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
	s.RWMutex.Lock()
	defer s.RWMutex.Unlock()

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
			gc := s.replaceChannel(c, &updated)
			s.setChannelLocked(&updated, gc)
			return nil
		}
	}

	return ErrStateNotFound
}

func (s *State) messagePollVoteUpdate(channelID, messageID, userID string, answerID int, adding bool) error {
	if channelID == "" || messageID == "" || userID == "" {
		return ErrStateInvalidData
	}

	s.RWMutex.Lock()
	defer s.RWMutex.Unlock()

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
		gc := s.replaceChannel(channel, &updatedChannel)
		s.setChannelLocked(&updatedChannel, gc)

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

	s.RWMutex.Lock()
	defer s.RWMutex.Unlock()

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
		gc := s.replaceChannel(channel, &updatedChannel)
		s.setChannelLocked(&updatedChannel, gc)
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

	if channel, ok := s.lookupChannel(message.ChannelID); ok && channel != nil {
		message.GuildID = channel.GuildID
	}
}

func (s *State) voiceStateUpdate(update *VoiceStateUpdate) error {
	gc, st, fullLock, ok := s.lockGuildWrite(update.GuildID)
	if !ok {
		return ErrStateNotFound
	}
	defer s.unlockGuildWrite(gc, st, fullLock)

	gc.updateVoiceStateLocked(s, update)
	return nil
}

// VoiceState gets a VoiceState by guild and user ID.
func (s *State) VoiceState(guildID, userID string) (*VoiceState, error) {
	if s == nil {
		return nil, ErrNilState
	}

	gc, ok := s.lookupGuildLockFree(guildID)
	if !ok {
		return nil, ErrStateNotFound
	}

	gc.mu.RLock()
	defer gc.mu.RUnlock()
	if gc.removed {
		return nil, ErrStateNotFound
	}

	if gc.voiceStates != nil && gc.writeEpoch == s.externalWriteEpoch.Load() {
		if entry, ok := gc.voiceStates[userID]; ok {
			return entry.state, nil
		}
		return nil, ErrStateNotFound
	}

	for _, state := range gc.guild.VoiceStates {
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

	s.RWMutex.Lock()
	defer s.RWMutex.Unlock()

	for i := range s.stripes {
		s.stripes[i].mu.Lock()
	}
	defer func() {
		for i := len(s.stripes) - 1; i >= 0; i-- {
			s.stripes[i].mu.Unlock()
		}
	}()

	// Collect old guild caches to mark removed after the replacement snapshots
	// are swapped in, preventing concurrent lock-free readers from observing an
	// intermediate empty cache for guilds/channels retained across READY.
	var oldGuilds []*guildCache
	for i := range s.stripes {
		for _, gc := range s.stripes[i].guilds {
			oldGuilds = append(oldGuilds, gc)
		}
	}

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
		s.syncCachedUserIDLocked()
		s.guildsSnapMu.Lock()
		s.allGuilds = nil
		s.guildsSnap.Store(&emptyGuildMap)
		s.guildsSnapMu.Unlock()
		for i := range s.chanStripes {
			cs := &s.chanStripes[i]
			cs.mu.Lock()
			cs.cells = nil
			cs.snap.Store(&emptyChanMap)
			cs.mu.Unlock()
		}
		s.publishedChanStripes.Store(0)
		s.activeChanStripes = 0
		s.activeStripes = 0
		s.dirtyGuildCount.Store(0)
		s.channelMap = make(map[string]*Channel)
		for i := range s.stripes {
			s.stripes[i].guilds = nil
			s.stripes[i].dirtyGuilds = nil
		}
		for _, gc := range oldGuilds {
			gc.mu.Lock()
			gc.removed = true
			gc.inDirtyList = false
			gc.pendingMembers = nil
			gc.pendingMembersView = nil
			gc.pendingPresences = nil
			gc.pendingPresencesView = nil
			gc.published.Store(nil)
			gc.guildView.Store(nil)
			gc.permSnap.Store(nil)
			gc.permView.Store(nil)
			gc.memberView.Store(nil)
			gc.mu.Unlock()
		}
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

	readEpoch := s.externalEpoch.Load()
	writeEpoch := s.externalWriteEpoch.Load()
	var (
		newStripeGuilds      [stateStripeCount]map[string]*guildCache
		newChanCells         [stateStripeCount]map[string]chanEntry
		newActiveStripes     uint64
		newActiveChanStripes uint64
		newChannelMap        = make(map[string]*Channel)
		newAllGuilds         = make(map[string]*guildCache, len(ready.Guilds))
	)
	stageChannel := func(c *Channel, gc *guildCache) {
		newChannelMap[c.ID] = c
		cIdx := stateStripeIndex(c.ID)
		if newChanCells[cIdx] == nil {
			newChanCells[cIdx] = make(map[string]chanEntry)
		}
		newChanCells[cIdx][c.ID] = makeChanEntry(c, gc)
		newActiveChanStripes |= uint64(1) << cIdx
	}

	for i, g := range ready.Guilds {
		if g == nil {
			continue
		}
		idx := stateStripeIndex(g.ID)
		if newStripeGuilds[idx] == nil {
			newStripeGuilds[idx] = make(map[string]*guildCache)
		}
		slot := i
		if prev, exists := newStripeGuilds[idx][g.ID]; exists {
			// Keep the first index, which is the one replaceGuild's scan finds.
			slot = prev.guildSlot
		}
		gc := newGuildCache(g, &s.stripes[idx], slot, s.TrackMembers, s.TrackPresences, readEpoch, writeEpoch)
		newStripeGuilds[idx][g.ID] = gc
		newAllGuilds[g.ID] = gc
		newActiveStripes |= uint64(1) << idx

		for _, c := range g.Channels {
			if c != nil {
				stageChannel(c, gc)
			}
		}
		for _, t := range g.Threads {
			if t != nil {
				stageChannel(t, gc)
			}
		}
	}
	if s.TrackChannels {
		for _, c := range ready.PrivateChannels {
			if c != nil {
				stageChannel(c, nil)
			}
		}
	}

	// Publish replacement state atomically before invalidating old caches.
	s.Ready = ready
	s.syncCachedUserIDLocked()
	s.channelMap = newChannelMap
	s.activeStripes = newActiveStripes
	s.activeChanStripes = newActiveChanStripes
	s.dirtyGuildCount.Store(0)
	for i := range s.stripes {
		s.stripes[i].guilds = newStripeGuilds[i]
		s.stripes[i].dirtyGuilds = nil
	}

	s.guildsSnapMu.Lock()
	s.allGuilds = newAllGuilds
	if len(newAllGuilds) == 0 {
		s.guildsSnap.Store(&emptyGuildMap)
	} else {
		snap := newAllGuilds
		// Clone only if future mutations touch s.allGuilds; make a distinct map
		// so s.allGuilds remains writer-private.
		snapCopy := make(map[string]*guildCache, len(snap))
		for k, v := range snap {
			snapCopy[k] = v
		}
		s.guildsSnap.Store(&snapCopy)
	}
	s.guildsSnapMu.Unlock()

	var pubChans uint64
	for i := range s.chanStripes {
		cs := &s.chanStripes[i]
		cs.mu.Lock()
		cs.cells = newChanCells[i]
		cs.metaWriteEpoch = writeEpoch
		if len(cs.cells) == 0 {
			cs.snap.Store(&emptyChanMap)
		} else {
			snapCopy := make(map[string]chanEntry, len(cs.cells))
			for k, v := range cs.cells {
				snapCopy[k] = v
			}
			cs.snap.Store(&snapCopy)
			pubChans |= uint64(1) << i
		}
		cs.mu.Unlock()
	}
	s.publishedChanStripes.Store(pubChans)

	for _, gc := range oldGuilds {
		gc.mu.Lock()
		gc.removed = true
		gc.inDirtyList = false
		gc.pendingMembers = nil
		gc.pendingMembersView = nil
		gc.pendingPresences = nil
		gc.pendingPresencesView = nil
		gc.published.Store(nil)
		gc.guildView.Store(nil)
		gc.permSnap.Store(nil)
		gc.permView.Store(nil)
		gc.memberView.Store(nil)
		gc.mu.Unlock()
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

		if t.Unavailable {
			// An unavailable delete carries only {ID, Unavailable};
			// merging it through GuildAdd would zero every other field
			// of the cached guild. Keep the cached data and only flag
			// the guild as unavailable.
			if gc, st, fullLock, ok := s.lockGuildWrite(t.ID); ok {
				if len(gc.pendingMembers) > 0 || len(gc.pendingPresences) > 0 {
					gc.materializePendingIntoNewGuildLocked()
				}
				oldCopy := *gc.guild
				t.BeforeDelete = &oldCopy
				// t.BeforeDelete retains slice headers from gc.guild, so
				// treat the current guild and its slices as externally exposed.
				gc.ownedSlices = 0
				gc.republishOnEnd = false
				if gc.published.Load() != nil {
					gc.published.Store(nil)
				}
				if gc.guildView.Load() != nil {
					gc.guildView.Store(nil)
				}
				g := gc.ensureGuildWritableLocked(s)
				g.Unavailable = true
				s.unlockGuildWrite(gc, st, fullLock)
			} else {
				err = s.GuildAdd(t.Guild)
			}
		} else {
			var old *Guild
			old, err = s.Guild(t.ID)
			if err == nil {
				oldCopy := *old
				t.BeforeDelete = &oldCopy
			}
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
		gc, st, fullLock, ok := s.lockGuildWrite(t.GuildID)
		if !ok {
			return ErrStateNotFound
		}
		defer s.unlockGuildWrite(gc, st, fullLock)
		g := gc.beginOpLocked(s)
		defer gc.endOpLocked()
		isNew := true
		if s.TrackMembers {
			existingMember, _ := gc.getMemberLocked(t.User.ID)
			isNew = existingMember.member == nil
		}
		if isNew {
			g.MemberCount++
		}

		// Caches member if tracking is enabled.
		if s.TrackMembers {
			err = gc.addOrUpdateMemberLocked(s, copyMember(t.Member))
		}
	case *GuildMemberUpdate:
		if s.TrackMembers {
			if t == nil || t.Member == nil || t.Member.GuildID == "" || t.Member.User == nil {
				return ErrStateInvalidData
			}

			gc, st, fullLock, ok := s.lockGuildWrite(t.GuildID)
			if !ok {
				return ErrStateNotFound
			}
			defer s.unlockGuildWrite(gc, st, fullLock)
			gc.observeExposureLocked(s)
			member := *t.Member
			if oldEntry, exists := gc.getMemberLocked(t.User.ID); exists && oldEntry.member != nil {
				old := oldEntry.member
				t.BeforeUpdate = copyMember(old)
				if t.nickMissing {
					member.Nick = old.Nick
				}
				if t.pendingMissing {
					member.Pending = old.Pending
				}
			}

			err = gc.addOrUpdateMemberLocked(s, copyMember(&member))
		}
	case *GuildMemberRemove:
		if t == nil || t.Member == nil || t.Member.GuildID == "" {
			return ErrStateInvalidData
		}
		if (s.TrackMembers || s.TrackPresences) && (t.Member.User == nil || t.Member.User.ID == "") {
			return ErrStateInvalidData
		}

		// Combine MemberCount update, BeforeDelete capture, member removal,
		// and presence removal under a single stripe write lock.
		gc, st, fullLock, ok := s.lockGuildWrite(t.GuildID)
		if !ok {
			return ErrStateNotFound
		}
		defer s.unlockGuildWrite(gc, st, fullLock)
		g := gc.beginOpLocked(s)
		defer gc.endOpLocked()
		g.MemberCount--

		if s.TrackMembers {
			if entry, exists := gc.getMemberLocked(t.User.ID); exists && entry.member != nil {
				oldCopy := *entry.member
				t.BeforeDelete = &oldCopy
				_, _ = gc.removeMemberLocked(s, t.User.ID)
			}
		}
		if s.TrackPresences {
			presenceErr := gc.removePresenceLocked(s, t.User.ID)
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
		}

		if s.TrackMembers || s.TrackPresences {
			gc, st, fullLock, ok := s.lockGuildWrite(t.GuildID)
			if !ok {
				err = ErrStateNotFound
			} else {
				gc.beginOpLocked(s)
				if s.TrackMembers {
					if merr := gc.addMembersChunkLocked(s, t.GuildID, t.Members); merr != nil {
						err = merr
					}
				}
				if s.TrackPresences {
					if perr := gc.addPresencesChunkLocked(s, t.Presences); perr != nil {
						err = perr
					}
				}
				gc.endOpLocked()
				s.unlockGuildWrite(gc, st, fullLock)
			}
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
			gc, st, fullLock, ok := s.lockGuildWrite(t.GuildID)
			if !ok {
				return ErrStateNotFound
			}
			defer s.unlockGuildWrite(gc, st, fullLock)
			gc.observeExposureLocked(s)
			index := gc.ensureRolesIndex()
			if entry, exists := index[t.Role.ID]; exists && entry.role != nil {
				oldCopy := *entry.role
				t.BeforeUpdate = &oldCopy
			}
			gc.addOrUpdateRoleLocked(s, t.Role)
		}
	case *GuildRoleDelete:
		if s.TrackRoles {
			if t == nil {
				return ErrStateInvalidData
			}
			gc, st, fullLock, ok := s.lockGuildWrite(t.GuildID)
			if !ok {
				return ErrStateNotFound
			}
			defer s.unlockGuildWrite(gc, st, fullLock)
			gc.observeExposureLocked(s)
			index := gc.ensureRolesIndex()
			if entry, exists := index[t.RoleID]; exists && entry.role != nil {
				oldCopy := *entry.role
				t.BeforeDelete = &oldCopy
			}
			err = gc.removeRoleLocked(s, t.RoleID)
		}
	case *GuildEmojisUpdate:
		if s.TrackEmojis {
			if t == nil {
				return ErrStateInvalidData
			}
			gc, st, fullLock, ok := s.lockGuildWrite(t.GuildID)
			if !ok {
				return ErrStateNotFound
			}
			defer s.unlockGuildWrite(gc, st, fullLock)
			g := gc.ensureGuildWritableLocked(s)
			g.Emojis = t.Emojis
			gc.ownedSlices &^= sliceOwnedEmojis
			gc.emojis = nil
		}
	case *GuildStickersUpdate:
		if s.TrackStickers {
			if t == nil {
				return ErrStateInvalidData
			}
			gc, st, fullLock, ok := s.lockGuildWrite(t.GuildID)
			if !ok {
				return ErrStateNotFound
			}
			defer s.unlockGuildWrite(gc, st, fullLock)
			g := gc.ensureGuildWritableLocked(s)
			g.Stickers = t.Stickers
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
			s.RWMutex.Lock()
			st := &s.stripes[stateStripeIndex(t.GuildID)]
			st.mu.Lock()
			if gc, ok := st.guilds[t.GuildID]; ok {
				gc.mu.Lock()
				s.removeChildThreadsFromCache(gc, t.ID)
				gc.unlockWrite()
			} else {
				err = ErrStateNotFound
			}
			st.mu.Unlock()
			s.RWMutex.Unlock()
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

			s.RWMutex.Lock()
			channel, ok := s.channelMap[t.ChannelID]
			if !ok {
				s.RWMutex.Unlock()
				return ErrStateNotFound
			}
			updated := *channel
			updated.LastPinTimestamp = lastPinTimestamp
			gc := s.replaceChannel(channel, &updated)
			s.setChannelLocked(&updated, gc)
			s.RWMutex.Unlock()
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

			gc, st, fullLock, ok := s.lockGuildWrite(t.GuildID)
			if !ok {
				return ErrStateNotFound
			}
			defer s.unlockGuildWrite(gc, st, fullLock)
			gc.observeExposureLocked(s)
			index := gc.ensureVoiceStatesIndex()
			if entry, exists := index[t.UserID]; exists && entry.state != nil {
				oldCopy := *entry.state
				t.BeforeUpdate = &oldCopy
			}
			gc.updateVoiceStateLocked(s, t)
		}
	case *PresenceUpdate:
		if (s.TrackPresences || s.TrackMembers) && t == nil {
			return ErrStateInvalidData
		}
		if !s.TrackPresences && !s.TrackMembers {
			return nil
		}
		if s.TrackPresences && (t.User == nil || t.User.ID == "") {
			return ErrStateInvalidData
		}
		if !s.TrackPresences && s.TrackMembers {
			if t.Status == StatusOffline && (t.User == nil ||
				(!t.avatarPresent && t.User.Avatar == "" && !t.globalNamePresent && t.User.GlobalName == "" && t.User.Discriminator == "")) {
				return
			}
			if t.User == nil || t.User.ID == "" {
				return ErrStateInvalidData
			}
		}

		gc, st, fullLock, ok := s.lockGuildWrite(t.GuildID)
		if !ok {
			if !s.TrackPresences && t.Status == StatusOffline {
				return nil
			}
			return ErrStateNotFound
		}
		defer s.unlockGuildWrite(gc, st, fullLock)

		if s.TrackPresences {
			err = gc.addOrUpdatePresenceLocked(s, &t.Presence)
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
			if !s.TrackPresences {
				gc.observeExposureLocked(s)
			}

			mEntry, _ := gc.getMemberLocked(t.User.ID)
			m := mEntry.member
			if m == nil {
				if t.Status == StatusOffline {
					return
				}
				// Member not found; this is a user coming online
				m = copyMember(&Member{
					GuildID: t.GuildID,
					User:    t.User,
				})
			} else {
				if !presenceChangesMemberUser(m.User, t) {
					// Most presence updates carry only the user ID; the
					// cached member is already current, so skip copying
					// the guild member slice.
					return
				}
				// The cached member is a shared snapshot; mutate a
				// copy and let addOrUpdateMemberLocked replace it.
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

			err = gc.addOrUpdateMemberLocked(s, m)
		}
	case *UserUpdate:
		if t == nil || t.User == nil || t.User.ID == "" {
			return ErrStateInvalidData
		}
		user := *t.User
		s.RWMutex.Lock()
		s.User = &user
		s.syncCachedUserIDLocked()
		s.RWMutex.Unlock()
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

	cEntry, ok := s.lookupChanEntry(channelID)
	if !ok || cEntry.ch == nil {
		return 0, ErrStateNotFound
	}
	if cEntry.simplePerm && cEntry.gc != nil {
		if pv := cEntry.gc.permView.Load(); pv != nil {
			mEntry, found := pv.members.lookupEntry(userID)
			if !found {
				return 0, ErrStateNotFound
			}
			if mEntry.roleCount >= 0 {
				apermissions = memberPermissionsSimple(pv.perms, userID, mEntry.roleCount, mEntry.firstRole, cEntry.everyoneDeny, cEntry.everyoneAllow)
				return finalizeChannelPermissions(apermissions, nil, ChannelType(cEntry.chanType), false), nil
			}
			apermissions = memberPermissionsSimpleRoles(pv.perms, userID, mEntry.member.Roles, cEntry.everyoneDeny, cEntry.everyoneAllow)
			return finalizeChannelPermissions(apermissions, mEntry.member, ChannelType(cEntry.chanType), false), nil
		}
	}

	channel, gc, thread, err := s.permissionContextFromEntry(cEntry)
	if err != nil {
		return
	}

	pv := gc.permView.Load()
	if pv == nil {
		gc.mu.Lock()
		if gc.removed {
			gc.mu.Unlock()
			return 0, ErrStateNotFound
		}
		pv = gc.publishPermViewLocked(s)
		gc.mu.Unlock()
	}

	entry, ok := pv.members.lookupEntry(userID)
	if !ok {
		return 0, ErrStateNotFound
	}

	// Synchronize reads of mutable channel fields (PermissionOverwrites/Flags)
	// against external State.Lock() mutations on the non-simple fallback path.
	gc.mu.RLock()
	if gc.removed {
		gc.mu.RUnlock()
		return 0, ErrStateNotFound
	}
	var member *Member
	if entry.roleCount >= 0 {
		apermissions = memberPermissionsFromSnapshotInline(pv.perms, channel, userID, entry.roleCount, entry.firstRole)
	} else {
		member = entry.member
		apermissions = memberPermissionsFromSnapshot(pv.perms, channel, userID, member.Roles)
	}
	obfuscated := channel.Flags&ChannelFlagObfuscated != 0
	chanType := channel.Type
	if obfuscated && apermissions&PermissionAdministrator == 0 {
		if obfuscatedPermissionsUnknown(channel, apermissions, userID, s.currentUserID()) {
			gc.mu.RUnlock()
			return 0, ErrChannelObfuscated
		}
	}
	gc.mu.RUnlock()

	apermissions = finalizeChannelPermissions(apermissions, member, chanType, thread)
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

	cEntry, ok := s.lookupChanEntry(message.ChannelID)
	if !ok || cEntry.ch == nil {
		return 0, ErrStateNotFound
	}
	if cEntry.simplePerm && cEntry.gc != nil {
		if permSnap := cEntry.gc.permSnap.Load(); permSnap != nil {
			apermissions = memberPermissionsSimpleRoles(permSnap, message.Author.ID, message.Member.Roles, cEntry.everyoneDeny, cEntry.everyoneAllow)
			return finalizeChannelPermissions(apermissions, message.Member, ChannelType(cEntry.chanType), false), nil
		}
	}

	channel, gc, thread, err := s.permissionContextFromEntry(cEntry)
	if err != nil {
		return
	}

	permSnap := gc.permSnap.Load()
	if permSnap == nil {
		gc.mu.Lock()
		if gc.removed {
			gc.mu.Unlock()
			return 0, ErrStateNotFound
		}
		permSnap = gc.permSnap.Load()
		if permSnap == nil {
			permSnap = buildGuildPermSnapshot(gc.guild)
			gc.permSnap.Store(permSnap)
		}
		gc.mu.Unlock()
	}

	gc.mu.RLock()
	if gc.removed {
		gc.mu.RUnlock()
		return 0, ErrStateNotFound
	}
	apermissions = memberPermissionsFromSnapshot(permSnap, channel, message.Author.ID, message.Member.Roles)
	chanType := channel.Type
	if channel.Flags&ChannelFlagObfuscated != 0 && apermissions&PermissionAdministrator == 0 {
		if obfuscatedPermissionsUnknown(channel, apermissions, message.Author.ID, s.currentUserID()) {
			gc.mu.RUnlock()
			return 0, ErrChannelObfuscated
		}
	}
	gc.mu.RUnlock()

	apermissions = finalizeChannelPermissions(apermissions, message.Member, chanType, thread)
	return
}

// currentUserID returns the ID of the user the state belongs to, or "" before READY.
func (s *State) currentUserID() string {
	if s == nil {
		return ""
	}
	if p := s.cachedUserID.Load(); p != nil {
		return *p
	}
	s.RWMutex.RLock()
	id := s.userID()
	s.RWMutex.RUnlock()
	return id
}

// userID requires State.RWMutex.RLock or Lock.
func (s *State) userID() string {
	if s.User == nil {
		return ""
	}
	return s.User.ID
}

func (s *State) permissionContextFromEntry(entry chanEntry) (channel *Channel, gc *guildCache, thread bool, err error) {
	channel = entry.ch

	thread = channel.IsThread()
	if thread && channel.ParentID != "" {
		var ok bool
		entry, ok = s.lookupChanEntry(channel.ParentID)
		if !ok || entry.ch == nil {
			err = ErrStateNotFound
			return
		}
		channel = entry.ch
	}

	gc = entry.gc
	if gc == nil {
		var ok bool
		gc, ok = s.lookupGuildLockFree(channel.GuildID)
		if !ok {
			err = ErrStateNotFound
			return
		}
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

	entry, ok := s.lookupChanEntry(channelID)
	if !ok || entry.ch == nil {
		return 0
	}

	gc := entry.gc
	if gc == nil {
		gc, ok = s.lookupGuildLockFree(entry.ch.GuildID)
		if !ok {
			return 0
		}
	}

	gc.mu.RLock()
	defer gc.mu.RUnlock()
	if gc.removed {
		return 0
	}

	member, ok := gc.lookupMemberRLocked(s, userID)
	if !ok {
		return 0
	}

	return firstRoleColorColor(gc.guild, member.Roles)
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

	entry, ok := s.lookupChanEntry(message.ChannelID)
	if !ok || entry.ch == nil {
		return 0
	}

	gc := entry.gc
	if gc == nil {
		gc, ok = s.lookupGuildLockFree(entry.ch.GuildID)
		if !ok {
			return 0
		}
	}

	gc.mu.RLock()
	defer gc.mu.RUnlock()
	if gc.removed {
		return 0
	}

	return firstRoleColorColor(gc.guild, message.Member.Roles)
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
