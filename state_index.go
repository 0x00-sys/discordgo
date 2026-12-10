package discordgo

import (
	"sync"
	"sync/atomic"
)

// guildSliceBits tracks which slice fields on Guild are privately owned by State
// (not shared with any externally observed *Guild snapshot or caller input).
type guildSliceBits uint16

const (
	sliceOwnedMembers guildSliceBits = 1 << iota
	sliceOwnedPresences
	sliceOwnedRoles
	sliceOwnedChannels
	sliceOwnedThreads
	sliceOwnedEmojis
	sliceOwnedVoiceStates
	sliceOwnedStageInstances
	sliceOwnedScheduledEvents
	sliceOwnedSoundboardSounds
)

type memberEntry struct {
	member *Member
	slot   int
}

type presenceEntry struct {
	presence *Presence
	slot     int
}

type roleEntry struct {
	role *Role
	slot int
}

type emojiEntry struct {
	emoji *Emoji
	slot  int
}

type voiceStateEntry struct {
	state *VoiceState
	slot  int
}

// guildCache stores per-guild O(1) lookup/slot indices and snapshot ownership
// metadata. All non-atomic fields are guarded by State.RWMutex.
type guildCache struct {
	guild       *Guild
	exposed     atomic.Bool // set by State.Guild(); cleared under State write lock
	opDepth     int         // > 0 during a multi-step single-lock operation that already cloned *guild
	ownedSlices guildSliceBits
	ownedEpoch  uint64
	writeEpoch  uint64

	// Backing slices retaining spare capacity while guild.Members / guild.Presences
	// are always sliced to [:len:len] so exposed snapshots cannot see or race with
	// future appends into spare capacity.
	membersBacking           []*Member
	membersAppendable        bool
	membersDirty             bool
	membersHasDuplicates     bool
	presencesBacking         []*Presence
	presencesAppendable      bool
	presencesDirty           bool
	presencesHasDuplicates   bool
	voiceStatesHasDuplicates bool

	// O(1) lookup and slot-hint indices. Slot hints are always verified before use.
	members     map[string]memberEntry
	presences   map[string]presenceEntry
	roles       map[string]roleEntry
	emojis      map[string]emojiEntry
	voiceStates map[string]voiceStateEntry
	channelSlot map[string]int
	threadSlot  map[string]int
}

type stateRLocker struct {
	s *State
}

func (l stateRLocker) Lock()   { l.s.RLock() }
func (l stateRLocker) Unlock() { l.s.RUnlock() }

// RLock acquires a shared read lock on State and marks any currently cached
// guild snapshots as potentially observed by callers inspecting State.Guilds
// directly, ensuring later mutations copy before modifying them.
// Callers locking State directly must use State.RLock/Lock/TryRLock/TryLock/RLocker
// rather than bypassing them via the embedded State.RWMutex field.
func (s *State) RLock() {
	s.RWMutex.RLock()
	if !s.externalReadObserved.Load() {
		s.externalReadObserved.Store(true)
	}
}

// TryRLock tries to acquire a shared read lock on State and records external
// snapshot observation if acquired.
func (s *State) TryRLock() bool {
	if !s.RWMutex.TryRLock() {
		return false
	}
	if !s.externalReadObserved.Load() {
		s.externalReadObserved.Store(true)
	}
	return true
}

// Lock acquires an exclusive write lock on State and records potential external
// inspection or direct mutation of exported State fields.
func (s *State) Lock() {
	s.RWMutex.Lock()
	s.externalReadObserved.Store(true)
	s.externalWriteObserved.Store(true)
}

// TryLock tries to acquire an exclusive write lock on State and records
// potential external inspection or direct mutation if acquired.
func (s *State) TryLock() bool {
	if !s.RWMutex.TryLock() {
		return false
	}
	s.externalReadObserved.Store(true)
	s.externalWriteObserved.Store(true)
	return true
}

// RLocker returns a sync.Locker that locks State for reading via State.RLock
// and unlocks via State.RUnlock.
func (s *State) RLocker() sync.Locker {
	return stateRLocker{s: s}
}

// syncExternalEpochLocked advances external read/write observation epochs under
// State.RWMutex.Lock().
func (s *State) syncExternalEpochLocked() {
	if s.externalWriteObserved.Load() {
		s.externalWriteObserved.Store(false)
		s.externalWriteEpoch++
		s.externalEpoch++
		s.externalReadObserved.Store(false)
		return
	}
	if s.externalReadObserved.Load() {
		s.externalReadObserved.Store(false)
		s.externalEpoch++
	}
}

func nextOwnedSliceCap(needed int) int {
	if needed <= 0 {
		return 0
	}
	if needed < 8 {
		return 8
	}
	extra := needed / 8
	if extra < 8 {
		extra = 8
	}
	return needed + extra
}

func newGuildCache(guild *Guild, trackMembers, trackPresences bool, epoch, writeEpoch uint64) *guildCache {
	gc := &guildCache{
		guild:      guild,
		ownedEpoch: epoch,
		writeEpoch: writeEpoch,
	}
	if trackMembers {
		gc.rebuildMembers(guild.Members)
	}
	if trackPresences {
		gc.rebuildPresences(guild.Presences)
	}
	return gc
}

func (gc *guildCache) rebuildMembers(list []*Member) {
	members := make(map[string]memberEntry, len(list))
	hasDup := false
	for i, m := range list {
		if m == nil || m.User == nil {
			continue
		}
		if prev, exists := members[m.User.ID]; exists {
			members[m.User.ID] = memberEntry{member: m, slot: prev.slot}
			hasDup = true
		} else {
			members[m.User.ID] = memberEntry{member: m, slot: i}
		}
	}
	gc.members = members
	gc.membersDirty = false
	gc.membersHasDuplicates = hasDup
}

func (gc *guildCache) rebuildPresences(list []*Presence) {
	if len(list) == 0 {
		gc.presences = nil
		gc.presencesDirty = false
		gc.presencesHasDuplicates = false
		return
	}
	presences := make(map[string]presenceEntry, len(list))
	hasDup := false
	for i, p := range list {
		if p == nil || p.User == nil || p.User.ID == "" {
			continue
		}
		if _, exists := presences[p.User.ID]; !exists {
			presences[p.User.ID] = presenceEntry{presence: p, slot: i}
		} else {
			hasDup = true
		}
	}
	gc.presences = presences
	gc.presencesDirty = false
	gc.presencesHasDuplicates = hasDup
}

func (gc *guildCache) ensureMembersIndexLocked() map[string]memberEntry {
	if gc.membersDirty {
		gc.rebuildMembers(gc.guild.Members)
	}
	return gc.members
}

func (gc *guildCache) ensurePresencesIndexLocked() map[string]presenceEntry {
	if gc.presencesDirty || (gc.presences == nil && len(gc.guild.Presences) > 0) {
		gc.rebuildPresences(gc.guild.Presences)
	}
	return gc.presences
}

func (gc *guildCache) lookupMemberRLocked(s *State, userID string) (*Member, bool) {
	if gc.members != nil && !gc.membersDirty && !s.externalWriteObserved.Load() && gc.writeEpoch == s.externalWriteEpoch {
		entry, ok := gc.members[userID]
		return entry.member, ok
	}
	// Scan from the end to match rebuildMembers' last-member-wins semantics for duplicate IDs.
	for i := len(gc.guild.Members) - 1; i >= 0; i-- {
		if m := gc.guild.Members[i]; m != nil && m.User != nil && m.User.ID == userID {
			return m, true
		}
	}
	return nil, false
}

func (gc *guildCache) ensureRolesIndex() map[string]roleEntry {
	if gc.roles != nil {
		return gc.roles
	}
	roles := make(map[string]roleEntry, len(gc.guild.Roles))
	for i, r := range gc.guild.Roles {
		if r == nil {
			continue
		}
		if _, exists := roles[r.ID]; !exists {
			roles[r.ID] = roleEntry{role: r, slot: i}
		}
	}
	gc.roles = roles
	return roles
}

func (gc *guildCache) ensureEmojisIndex() map[string]emojiEntry {
	if gc.emojis != nil {
		return gc.emojis
	}
	emojis := make(map[string]emojiEntry, len(gc.guild.Emojis))
	for i, e := range gc.guild.Emojis {
		if e == nil {
			continue
		}
		if _, exists := emojis[e.ID]; !exists {
			emojis[e.ID] = emojiEntry{emoji: e, slot: i}
		}
	}
	gc.emojis = emojis
	return emojis
}

func (gc *guildCache) ensureVoiceStatesIndex() map[string]voiceStateEntry {
	if gc.voiceStates != nil {
		return gc.voiceStates
	}
	states := make(map[string]voiceStateEntry, len(gc.guild.VoiceStates))
	hasDup := false
	for i, vs := range gc.guild.VoiceStates {
		if vs == nil {
			continue
		}
		if _, exists := states[vs.UserID]; !exists {
			states[vs.UserID] = voiceStateEntry{state: vs, slot: i}
		} else {
			hasDup = true
		}
	}
	gc.voiceStates = states
	gc.voiceStatesHasDuplicates = hasDup
	return states
}

func (gc *guildCache) ensureChannelSlots() map[string]int {
	if gc.channelSlot != nil {
		return gc.channelSlot
	}
	slots := make(map[string]int, len(gc.guild.Channels))
	for i, c := range gc.guild.Channels {
		if c == nil {
			continue
		}
		if _, exists := slots[c.ID]; !exists {
			slots[c.ID] = i
		}
	}
	gc.channelSlot = slots
	return slots
}

func (gc *guildCache) ensureThreadSlots() map[string]int {
	if gc.threadSlot != nil {
		return gc.threadSlot
	}
	slots := make(map[string]int, len(gc.guild.Threads))
	for i, t := range gc.guild.Threads {
		if t == nil {
			continue
		}
		if _, exists := slots[t.ID]; !exists {
			slots[t.ID] = i
		}
	}
	gc.threadSlot = slots
	return slots
}

// observeExposureLocked reconciles guild/slice ownership against any
// State.Guild() or external State.RLock()/State.Lock() calls since the last
// mutation. Must be called under State.RWMutex.Lock().
func (gc *guildCache) observeExposureLocked(s *State) {
	s.syncExternalEpochLocked()
	if gc.writeEpoch != s.externalWriteEpoch {
		gc.writeEpoch = s.externalWriteEpoch
		gc.ownedEpoch = s.externalEpoch
		if gc.exposed.Load() {
			gc.exposed.Store(false)
		}
		gc.ownedSlices = 0
		gc.membersBacking = nil
		gc.membersAppendable = false
		gc.presencesBacking = nil
		gc.presencesAppendable = false
		if s.TrackMembers || gc.members != nil {
			gc.membersDirty = true
		}
		if s.TrackPresences || gc.presences != nil {
			gc.presencesDirty = true
		}
		gc.roles = nil
		gc.emojis = nil
		gc.voiceStates = nil
		gc.channelSlot = nil
		gc.threadSlot = nil
		return
	}
	if gc.exposed.Load() {
		gc.exposed.Store(false)
		gc.ownedSlices = 0
		gc.ownedEpoch = s.externalEpoch
	} else if gc.ownedEpoch != s.externalEpoch {
		gc.ownedSlices = 0
		gc.ownedEpoch = s.externalEpoch
	}
}

// beginOpLocked starts a single-lock operation on gc so multiple mutations
// within one event share a single *Guild header clone and replaceGuild call.
func (gc *guildCache) beginOpLocked(s *State) *Guild {
	g := gc.ensureGuildWritableLocked(s)
	gc.opDepth++
	return g
}

func (gc *guildCache) endOpLocked() {
	gc.opDepth--
}

// ensureGuildWritableLocked returns a fresh *Guild header published via
// replaceGuild, or the already-cloned header when inside an active multi-step
// single-lock operation.
func (gc *guildCache) ensureGuildWritableLocked(s *State) *Guild {
	if gc.opDepth > 0 {
		return gc.guild
	}
	gc.observeExposureLocked(s)
	old := gc.guild
	updated := *old
	gc.guild = &updated
	s.replaceGuild(old, gc.guild)
	return gc.guild
}

func (gc *guildCache) ensureMembersWritableLocked(s *State, minCap int) []*Member {
	g := gc.ensureGuildWritableLocked(s)
	if gc.ownedSlices&sliceOwnedMembers != 0 && cap(gc.membersBacking) >= minCap {
		return gc.membersBacking
	}
	n := len(g.Members)
	targetCap := minCap
	if targetCap < n {
		targetCap = n
	}
	if targetCap > 0 {
		targetCap = nextOwnedSliceCap(targetCap)
	}
	backing := make([]*Member, n, targetCap)
	copy(backing, g.Members)
	gc.membersBacking = backing
	gc.membersAppendable = true
	gc.ownedSlices |= sliceOwnedMembers
	g.Members = backing[:n:n]
	return backing
}

func (gc *guildCache) ensurePresencesWritableLocked(s *State, minCap int) []*Presence {
	g := gc.ensureGuildWritableLocked(s)
	if gc.ownedSlices&sliceOwnedPresences != 0 && cap(gc.presencesBacking) >= minCap {
		return gc.presencesBacking
	}
	n := len(g.Presences)
	targetCap := minCap
	if targetCap < n {
		targetCap = n
	}
	if targetCap > 0 {
		targetCap = nextOwnedSliceCap(targetCap)
	}
	backing := make([]*Presence, n, targetCap)
	copy(backing, g.Presences)
	gc.presencesBacking = backing
	gc.presencesAppendable = true
	gc.ownedSlices |= sliceOwnedPresences
	g.Presences = backing[:n:n]
	return backing
}

// appendMemberLocked appends a brand-new member to gc. When membersBacking is
// State-owned and has spare capacity, this writes strictly past any exposed
// snapshot's [:len:len] cap without copying existing elements.
func (gc *guildCache) appendMemberLocked(s *State, member *Member) {
	g := gc.ensureGuildWritableLocked(s)
	n := len(g.Members)
	if gc.membersAppendable && len(gc.membersBacking) == n && cap(gc.membersBacking) > n {
		gc.membersBacking = append(gc.membersBacking, member)
		g.Members = gc.membersBacking[: n+1 : n+1]
		gc.members[member.User.ID] = memberEntry{member: member, slot: n}
		return
	}
	backing := make([]*Member, n+1, nextOwnedSliceCap(n+1))
	copy(backing, g.Members)
	backing[n] = member
	gc.membersBacking = backing
	gc.membersAppendable = true
	gc.ownedSlices |= sliceOwnedMembers
	g.Members = backing[: n+1 : n+1]
	gc.members[member.User.ID] = memberEntry{member: member, slot: n}
}

func (gc *guildCache) appendPresenceLocked(s *State, presence *Presence) {
	g := gc.ensureGuildWritableLocked(s)
	if gc.presences == nil {
		gc.presences = make(map[string]presenceEntry, 8)
	}
	n := len(g.Presences)
	if gc.presencesAppendable && len(gc.presencesBacking) == n && cap(gc.presencesBacking) > n {
		gc.presencesBacking = append(gc.presencesBacking, presence)
		g.Presences = gc.presencesBacking[: n+1 : n+1]
		gc.presences[presence.User.ID] = presenceEntry{presence: presence, slot: n}
		return
	}
	backing := make([]*Presence, n+1, nextOwnedSliceCap(n+1))
	copy(backing, g.Presences)
	backing[n] = presence
	gc.presencesBacking = backing
	gc.presencesAppendable = true
	gc.ownedSlices |= sliceOwnedPresences
	g.Presences = backing[: n+1 : n+1]
	gc.presences[presence.User.ID] = presenceEntry{presence: presence, slot: n}
}

func (gc *guildCache) addOrUpdateMemberLocked(s *State, member *Member) error {
	if gc.opDepth == 0 {
		gc.observeExposureLocked(s)
	}
	membersIndex := gc.ensureMembersIndexLocked()
	if membersIndex == nil {
		return ErrStateNotFound
	}
	id := member.User.ID
	entry, ok := membersIndex[id]
	if !ok {
		gc.appendMemberLocked(s, member)
		return nil
	}

	if member.JoinedAt.IsZero() && entry.member != nil {
		member.JoinedAt = entry.member.JoinedAt
	}

	members := gc.ensureMembersWritableLocked(s, len(gc.guild.Members))
	slot := entry.slot
	if slot >= 0 && slot < len(members) && memberSlotMatches(members[slot], entry.member, id) {
		members[slot] = member
		gc.members[id] = memberEntry{member: member, slot: slot}
		return nil
	}

	// Fallback if external Lock() code reordered guild.Members.
	for i, m := range members {
		if memberSlotMatches(m, entry.member, id) {
			members[i] = member
			gc.members[id] = memberEntry{member: member, slot: i}
			return nil
		}
	}

	// Present in map but missing from slice: append.
	gc.appendMemberLocked(s, member)
	return nil
}

func (gc *guildCache) removeMemberLocked(s *State, userID string) (*Member, error) {
	if gc.opDepth == 0 {
		gc.observeExposureLocked(s)
	}
	membersIndex := gc.ensureMembersIndexLocked()
	if membersIndex == nil {
		return nil, ErrStateNotFound
	}
	entry, ok := membersIndex[userID]
	if !ok {
		return nil, ErrStateNotFound
	}
	delete(gc.members, userID)

	members := gc.ensureMembersWritableLocked(s, len(gc.guild.Members))
	slot := -1
	if entry.slot >= 0 && entry.slot < len(members) {
		m := members[entry.slot]
		if m != nil && m.User != nil && m.User.ID == userID {
			slot = entry.slot
		}
	}
	if slot < 0 {
		for i, m := range members {
			if m != nil && m.User != nil && m.User.ID == userID {
				slot = i
				break
			}
		}
	}
	if slot < 0 {
		return entry.member, ErrStateNotFound
	}

	last := len(members) - 1
	if slot != last {
		moved := members[last]
		members[slot] = moved
		if moved != nil && moved.User != nil {
			if cur, exists := gc.members[moved.User.ID]; exists && cur.member == moved {
				cur.slot = slot
				gc.members[moved.User.ID] = cur
			}
		}
	}
	members[last] = nil
	members = members[:last]
	gc.membersBacking = members
	gc.guild.Members = members[:last:last]
	if gc.membersHasDuplicates {
		firstSlot := -1
		var lastMatch *Member
		for i, m := range members {
			if m != nil && m.User != nil && m.User.ID == userID {
				if firstSlot < 0 {
					firstSlot = i
				}
				lastMatch = m
			}
		}
		if firstSlot >= 0 {
			gc.members[userID] = memberEntry{member: lastMatch, slot: firstSlot}
		}
	}
	return entry.member, nil
}

func (gc *guildCache) addOrUpdatePresenceLocked(s *State, presence *Presence) error {
	if presence == nil || presence.User == nil || presence.User.ID == "" {
		return ErrStateInvalidData
	}
	if gc.opDepth == 0 {
		gc.observeExposureLocked(s)
	}
	presencesIndex := gc.ensurePresencesIndexLocked()
	id := presence.User.ID
	entry, ok := presencesIndex[id]
	if !ok {
		gc.appendPresenceLocked(s, copyPresence(presence))
		return nil
	}

	merged := mergePresence(entry.presence, presence)
	presences := gc.ensurePresencesWritableLocked(s, len(gc.guild.Presences))
	slot := entry.slot
	if slot >= 0 && slot < len(presences) && presences[slot] != nil && presences[slot].User != nil && presences[slot].User.ID == id {
		presences[slot] = merged
		gc.presences[id] = presenceEntry{presence: merged, slot: slot}
		return nil
	}

	for i, p := range presences {
		if p != nil && p.User != nil && p.User.ID == id {
			presences[i] = merged
			gc.presences[id] = presenceEntry{presence: merged, slot: i}
			return nil
		}
	}

	gc.appendPresenceLocked(s, copyPresence(presence))
	return nil
}

func (gc *guildCache) removePresenceLocked(s *State, userID string) error {
	if gc.opDepth == 0 {
		gc.observeExposureLocked(s)
	}
	presencesIndex := gc.ensurePresencesIndexLocked()
	entry, ok := presencesIndex[userID]
	if !ok {
		return ErrStateNotFound
	}
	delete(gc.presences, userID)

	presences := gc.ensurePresencesWritableLocked(s, len(gc.guild.Presences))
	slot := -1
	if entry.slot >= 0 && entry.slot < len(presences) {
		p := presences[entry.slot]
		if p != nil && p.User != nil && p.User.ID == userID {
			slot = entry.slot
		}
	}
	if slot < 0 {
		for i, p := range presences {
			if p != nil && p.User != nil && p.User.ID == userID {
				slot = i
				break
			}
		}
	}
	if slot < 0 {
		return ErrStateNotFound
	}

	last := len(presences) - 1
	if slot != last {
		moved := presences[last]
		presences[slot] = moved
		if moved != nil && moved.User != nil {
			if cur, exists := gc.presences[moved.User.ID]; exists && cur.presence == moved {
				cur.slot = slot
				gc.presences[moved.User.ID] = cur
			}
		}
	}
	presences[last] = nil
	presences = presences[:last]
	gc.presencesBacking = presences
	gc.guild.Presences = presences[:last:last]
	if gc.presencesHasDuplicates {
		for i, p := range presences {
			if p != nil && p.User != nil && p.User.ID == userID {
				gc.presences[userID] = presenceEntry{presence: p, slot: i}
				break
			}
		}
	}
	return nil
}

func (gc *guildCache) addMembersChunkLocked(s *State, guildID string, chunk []*Member) error {
	if gc.opDepth == 0 {
		gc.observeExposureLocked(s)
	}
	if gc.ensureMembersIndexLocked() == nil {
		return ErrStateNotFound
	}
	if len(chunk) == 0 {
		return nil
	}

	// Pre-grow once when adding a batch of new members so chunk loading is O(N)
	// instead of O(N^2) across chunks.
	g := gc.beginOpLocked(s)
	defer gc.endOpLocked()
	hasExisting := false
	newCount := 0
	for _, m := range chunk {
		if _, ok := gc.members[m.User.ID]; ok {
			hasExisting = true
		} else {
			newCount++
		}
	}
	needed := len(g.Members) + newCount
	if hasExisting {
		gc.ensureMembersWritableLocked(s, needed)
	} else if !gc.membersAppendable || len(gc.membersBacking) != len(g.Members) || cap(gc.membersBacking) < needed {
		backing := make([]*Member, len(g.Members), nextOwnedSliceCap(needed))
		copy(backing, g.Members)
		gc.membersBacking = backing
		gc.membersAppendable = true
		gc.ownedSlices |= sliceOwnedMembers
		g.Members = backing[:len(g.Members):len(g.Members)]
	}

	for _, raw := range chunk {
		raw.GuildID = guildID
		m := copyMember(raw)
		if err := gc.addOrUpdateMemberLocked(s, m); err != nil {
			return err
		}
	}
	return nil
}

func (gc *guildCache) addPresencesChunkLocked(s *State, chunk []*Presence) (err error) {
	if len(chunk) == 0 {
		return nil
	}
	if gc.opDepth == 0 {
		gc.observeExposureLocked(s)
	}
	gc.ensurePresencesIndexLocked()
	g := gc.beginOpLocked(s)
	defer gc.endOpLocked()
	hasExisting := false
	newCount := 0
	for _, p := range chunk {
		if p == nil || p.User == nil || p.User.ID == "" {
			continue
		}
		if _, ok := gc.presences[p.User.ID]; ok {
			hasExisting = true
		} else {
			newCount++
		}
	}
	needed := len(g.Presences) + newCount
	if hasExisting {
		gc.ensurePresencesWritableLocked(s, needed)
	} else if newCount > 0 && (!gc.presencesAppendable || len(gc.presencesBacking) != len(g.Presences) || cap(gc.presencesBacking) < needed) {
		backing := make([]*Presence, len(g.Presences), nextOwnedSliceCap(needed))
		copy(backing, g.Presences)
		gc.presencesBacking = backing
		gc.presencesAppendable = true
		gc.ownedSlices |= sliceOwnedPresences
		g.Presences = backing[:len(g.Presences):len(g.Presences)]
	}

	for _, p := range chunk {
		if perr := gc.addOrUpdatePresenceLocked(s, p); perr != nil {
			err = perr
		}
	}
	return err
}

func (gc *guildCache) ensureRolesWritableLocked(s *State) []*Role {
	g := gc.ensureGuildWritableLocked(s)
	if gc.ownedSlices&sliceOwnedRoles != 0 {
		return g.Roles
	}
	copied := make([]*Role, len(g.Roles), nextOwnedSliceCap(len(g.Roles)))
	copy(copied, g.Roles)
	g.Roles = copied
	gc.ownedSlices |= sliceOwnedRoles
	return copied
}

func (gc *guildCache) addOrUpdateRoleLocked(s *State, role *Role) {
	if gc.opDepth == 0 {
		gc.observeExposureLocked(s)
	}
	roleCopy := *role
	role = &roleCopy
	index := gc.ensureRolesIndex()
	roles := gc.ensureRolesWritableLocked(s)
	if entry, ok := index[role.ID]; ok {
		if entry.slot >= 0 && entry.slot < len(roles) && roles[entry.slot] != nil && roles[entry.slot].ID == role.ID {
			roles[entry.slot] = role
			index[role.ID] = roleEntry{role: role, slot: entry.slot}
			return
		}
		for i, r := range roles {
			if r != nil && r.ID == role.ID {
				roles[i] = role
				index[role.ID] = roleEntry{role: role, slot: i}
				return
			}
		}
	}
	slot := len(roles)
	roles = append(roles, role)
	gc.guild.Roles = roles
	index[role.ID] = roleEntry{role: role, slot: slot}
}

func (gc *guildCache) removeRoleLocked(s *State, roleID string) error {
	if gc.opDepth == 0 {
		gc.observeExposureLocked(s)
	}
	index := gc.ensureRolesIndex()
	entry, ok := index[roleID]
	if !ok {
		return ErrStateNotFound
	}
	roles := gc.ensureRolesWritableLocked(s)
	slot := -1
	if entry.slot >= 0 && entry.slot < len(roles) && roles[entry.slot] != nil && roles[entry.slot].ID == roleID {
		slot = entry.slot
	} else {
		for i, r := range roles {
			if r != nil && r.ID == roleID {
				slot = i
				break
			}
		}
	}
	if slot < 0 {
		delete(index, roleID)
		return ErrStateNotFound
	}
	delete(index, roleID)
	copy(roles[slot:], roles[slot+1:])
	roles[len(roles)-1] = nil
	roles = roles[:len(roles)-1]
	gc.guild.Roles = roles
	for i := slot; i < len(roles); i++ {
		if r := roles[i]; r != nil {
			if r.ID == roleID {
				if _, exists := index[roleID]; !exists {
					index[roleID] = roleEntry{role: r, slot: i}
				}
				continue
			}
			if cur, exists := index[r.ID]; exists && cur.role == r {
				cur.slot = i
				index[r.ID] = cur
			}
		}
	}
	return nil
}

func (gc *guildCache) ensureEmojisWritableLocked(s *State) []*Emoji {
	g := gc.ensureGuildWritableLocked(s)
	if gc.ownedSlices&sliceOwnedEmojis != 0 {
		return g.Emojis
	}
	copied := make([]*Emoji, len(g.Emojis), nextOwnedSliceCap(len(g.Emojis)))
	copy(copied, g.Emojis)
	g.Emojis = copied
	gc.ownedSlices |= sliceOwnedEmojis
	return copied
}

func (gc *guildCache) addOrUpdateEmojiLocked(s *State, emoji *Emoji) {
	if gc.opDepth == 0 {
		gc.observeExposureLocked(s)
	}
	index := gc.ensureEmojisIndex()
	emojis := gc.ensureEmojisWritableLocked(s)
	if entry, ok := index[emoji.ID]; ok {
		if entry.slot >= 0 && entry.slot < len(emojis) && emojis[entry.slot] != nil && emojis[entry.slot].ID == emoji.ID {
			emojis[entry.slot] = emoji
			index[emoji.ID] = emojiEntry{emoji: emoji, slot: entry.slot}
			return
		}
		for i, e := range emojis {
			if e != nil && e.ID == emoji.ID {
				emojis[i] = emoji
				index[emoji.ID] = emojiEntry{emoji: emoji, slot: i}
				return
			}
		}
	}
	slot := len(emojis)
	emojis = append(emojis, emoji)
	gc.guild.Emojis = emojis
	index[emoji.ID] = emojiEntry{emoji: emoji, slot: slot}
}

func (gc *guildCache) ensureVoiceStatesWritableLocked(s *State) []*VoiceState {
	g := gc.ensureGuildWritableLocked(s)
	if gc.ownedSlices&sliceOwnedVoiceStates != 0 {
		return g.VoiceStates
	}
	copied := make([]*VoiceState, len(g.VoiceStates), nextOwnedSliceCap(len(g.VoiceStates)))
	copy(copied, g.VoiceStates)
	g.VoiceStates = copied
	gc.ownedSlices |= sliceOwnedVoiceStates
	return copied
}

func (gc *guildCache) updateVoiceStateLocked(s *State, update *VoiceStateUpdate) {
	if gc.opDepth == 0 {
		gc.observeExposureLocked(s)
	}
	index := gc.ensureVoiceStatesIndex()
	if update.ChannelID == "" {
		entry, ok := index[update.UserID]
		if !ok {
			return
		}
		states := gc.ensureVoiceStatesWritableLocked(s)
		slot := -1
		if entry.slot >= 0 && entry.slot < len(states) && states[entry.slot] != nil && states[entry.slot].UserID == update.UserID {
			slot = entry.slot
		} else {
			for i, st := range states {
				if st != nil && st.UserID == update.UserID {
					slot = i
					break
				}
			}
		}
		delete(index, update.UserID)
		if slot < 0 {
			return
		}
		last := len(states) - 1
		if slot != last {
			moved := states[last]
			states[slot] = moved
			if moved != nil {
				if cur, exists := index[moved.UserID]; exists && cur.state == moved {
					cur.slot = slot
					index[moved.UserID] = cur
				}
			}
		}
		states[last] = nil
		states = states[:last]
		gc.guild.VoiceStates = states
		if gc.voiceStatesHasDuplicates {
			for i, st := range states {
				if st != nil && st.UserID == update.UserID {
					index[update.UserID] = voiceStateEntry{state: st, slot: i}
					break
				}
			}
		}
		return
	}

	states := gc.ensureVoiceStatesWritableLocked(s)
	if entry, ok := index[update.UserID]; ok {
		if entry.slot >= 0 && entry.slot < len(states) && states[entry.slot] != nil && states[entry.slot].UserID == update.UserID {
			states[entry.slot] = update.VoiceState
			index[update.UserID] = voiceStateEntry{state: update.VoiceState, slot: entry.slot}
			return
		}
		for i, st := range states {
			if st != nil && st.UserID == update.UserID {
				states[i] = update.VoiceState
				index[update.UserID] = voiceStateEntry{state: update.VoiceState, slot: i}
				return
			}
		}
	}
	slot := len(states)
	states = append(states, update.VoiceState)
	gc.guild.VoiceStates = states
	index[update.UserID] = voiceStateEntry{state: update.VoiceState, slot: slot}
}

func (gc *guildCache) ensureChannelsWritableLocked(s *State) []*Channel {
	g := gc.ensureGuildWritableLocked(s)
	if gc.ownedSlices&sliceOwnedChannels != 0 {
		return g.Channels
	}
	copied := make([]*Channel, len(g.Channels), nextOwnedSliceCap(len(g.Channels)))
	copy(copied, g.Channels)
	g.Channels = copied
	gc.ownedSlices |= sliceOwnedChannels
	return copied
}

func (gc *guildCache) ensureThreadsWritableLocked(s *State) []*Channel {
	g := gc.ensureGuildWritableLocked(s)
	if gc.ownedSlices&sliceOwnedThreads != 0 {
		return g.Threads
	}
	copied := make([]*Channel, len(g.Threads), nextOwnedSliceCap(len(g.Threads)))
	copy(copied, g.Threads)
	g.Threads = copied
	gc.ownedSlices |= sliceOwnedThreads
	return copied
}

func (gc *guildCache) replaceChannelLocked(s *State, oldChannel, newChannel *Channel) bool {
	if gc.opDepth == 0 {
		gc.observeExposureLocked(s)
	}
	cSlots := gc.ensureChannelSlots()
	if i, ok := cSlots[newChannel.ID]; ok && i >= 0 && i < len(gc.guild.Channels) {
		ch := gc.guild.Channels[i]
		if ch == oldChannel || (ch != nil && ch.ID == newChannel.ID) {
			channels := gc.ensureChannelsWritableLocked(s)
			channels[i] = newChannel
			return true
		}
	}
	for i, ch := range gc.guild.Channels {
		if ch == oldChannel || (ch != nil && ch.ID == newChannel.ID) {
			channels := gc.ensureChannelsWritableLocked(s)
			channels[i] = newChannel
			cSlots[newChannel.ID] = i
			return true
		}
	}

	tSlots := gc.ensureThreadSlots()
	if i, ok := tSlots[newChannel.ID]; ok && i >= 0 && i < len(gc.guild.Threads) {
		th := gc.guild.Threads[i]
		if th == oldChannel || (th != nil && th.ID == newChannel.ID) {
			threads := gc.ensureThreadsWritableLocked(s)
			threads[i] = newChannel
			return true
		}
	}
	for i, th := range gc.guild.Threads {
		if th == oldChannel || (th != nil && th.ID == newChannel.ID) {
			threads := gc.ensureThreadsWritableLocked(s)
			threads[i] = newChannel
			tSlots[newChannel.ID] = i
			return true
		}
	}
	return false
}

func (gc *guildCache) ensureStageInstancesWritableLocked(s *State) []*StageInstance {
	g := gc.ensureGuildWritableLocked(s)
	if gc.ownedSlices&sliceOwnedStageInstances != 0 {
		return g.StageInstances
	}
	copied := append([]*StageInstance(nil), g.StageInstances...)
	g.StageInstances = copied
	gc.ownedSlices |= sliceOwnedStageInstances
	return copied
}

func (gc *guildCache) ensureScheduledEventsWritableLocked(s *State) []*GuildScheduledEvent {
	g := gc.ensureGuildWritableLocked(s)
	if gc.ownedSlices&sliceOwnedScheduledEvents != 0 {
		return g.GuildScheduledEvents
	}
	copied := append([]*GuildScheduledEvent(nil), g.GuildScheduledEvents...)
	g.GuildScheduledEvents = copied
	gc.ownedSlices |= sliceOwnedScheduledEvents
	return copied
}

func (gc *guildCache) ensureSoundboardSoundsWritableLocked(s *State) []*SoundboardSound {
	g := gc.ensureGuildWritableLocked(s)
	if gc.ownedSlices&sliceOwnedSoundboardSounds != 0 {
		return g.SoundboardSounds
	}
	copied := append([]*SoundboardSound(nil), g.SoundboardSounds...)
	g.SoundboardSounds = copied
	gc.ownedSlices |= sliceOwnedSoundboardSounds
	return copied
}
