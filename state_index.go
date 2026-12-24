package discordgo

import (
	"hash/maphash"
	"math/bits"
	"sync"
	"sync/atomic"
)

const stateStripeCount = 64

func stateStripeIndex(id string) int {
	n := len(id)
	if n == 0 {
		return 0
	}
	return int((uint32(id[n-1])*31 + uint32(id[n>>1])*17 + uint32(id[0]) + uint32(n)) & (stateStripeCount - 1))
}

// guildStripe exists only for stripes that have held a guild.
type guildStripe struct {
	mu          sync.RWMutex
	dirtyGuilds []*guildCache // guarded by mu.Lock(); flushed on State.RLock/Lock
	guildCount  int           // guarded by State.RWMutex
	_           [8]byte       // pad to 64-byte cache line
}

// stateNode is one immutable stateIndex entry. Guild entries use only id and gc.
type stateNode struct {
	id            string
	ch            *Channel
	gc            *guildCache
	everyoneDeny  int64
	everyoneAllow int64
	epoch         uint64 // externalWriteEpoch the permission fields were read at
	chanType      int32
	simplePerm    bool // true when !IsThread, !obfuscated, and overwrites are at most one @everyone
}

// stateIndex maps IDs to nodes. Lookups take no lock. Writers must be
// serialized by the caller. Slots hold immutable nodes, so a lookup that
// overlaps a write sees the old node or the new one, never a mix.
type stateIndex struct {
	table atomic.Pointer[[]atomic.Pointer[stateNode]] // length is a power of two
	live  int
	used  int // live nodes plus deleted markers
}

var (
	stateHashSeed    = maphash.MakeSeed()
	deletedStateNode stateNode // keeps probe chains intact after a delete
)

func (x *stateIndex) lookup(id string) *stateNode {
	p := x.table.Load()
	if p == nil {
		return nil
	}
	slots := *p
	// At least one slot is always empty, which ends the probe.
	for i := maphash.String(stateHashSeed, id); ; i++ {
		n := slots[i&uint64(len(slots)-1)].Load()
		if n == nil {
			return nil
		}
		if n.id == id && n != &deletedStateNode {
			return n
		}
	}
}

func (x *stateIndex) set(n *stateNode) {
	var slots []atomic.Pointer[stateNode]
	if p := x.table.Load(); p != nil {
		slots = *p
	}
	grow := (x.used+1)*4 > len(slots)*3
	if grow {
		size := 4
		for size < (x.live+1)*2 {
			size *= 2
		}
		grown := make([]atomic.Pointer[stateNode], size)
		for i := range slots {
			if old := slots[i].Load(); old != nil && old != &deletedStateNode {
				insertStateNode(grown, old)
			}
		}
		x.used = x.live
		slots = grown
	}
	added, usedEmpty := insertStateNode(slots, n)
	if added {
		x.live++
	}
	if usedEmpty {
		x.used++
	}
	if grow {
		// A copy, so that only growing allocates the slice header.
		published := slots
		x.table.Store(&published)
	}
}

func insertStateNode(slots []atomic.Pointer[stateNode], n *stateNode) (added, usedEmpty bool) {
	var free *atomic.Pointer[stateNode]
	for i := maphash.String(stateHashSeed, n.id); ; i++ {
		slot := &slots[i&uint64(len(slots)-1)]
		switch old := slot.Load(); {
		case old == nil:
			if free != nil {
				free.Store(n)
				return true, false
			}
			slot.Store(n)
			return true, true
		case old == &deletedStateNode:
			if free == nil {
				free = slot
			}
		case old.id == n.id:
			slot.Store(n)
			return false, false
		}
	}
}

func (x *stateIndex) delete(id string) {
	p := x.table.Load()
	if p == nil {
		return
	}
	slots := *p
	for i := maphash.String(stateHashSeed, id); ; i++ {
		slot := &slots[i&uint64(len(slots)-1)]
		n := slot.Load()
		if n == nil {
			return
		}
		if n.id == id && n != &deletedStateNode {
			slot.Store(&deletedStateNode)
			x.live--
			return
		}
	}
}

// replace swaps in the contents of y in one step.
func (x *stateIndex) replace(y *stateIndex) {
	x.live, x.used = y.live, y.used
	x.table.Store(y.table.Load())
}

// all calls yield for every node. Requires the writer's lock.
func (x *stateIndex) all(yield func(*stateNode) bool) {
	p := x.table.Load()
	if p == nil {
		return
	}
	for i := range *p {
		if n := (*p)[i].Load(); n != nil && n != &deletedStateNode && !yield(n) {
			return
		}
	}
}

type memberPatch struct {
	slot   int
	member *Member
}

type presencePatch struct {
	slot     int
	presence *Presence
}

const (
	deferSliceThreshold    = 256
	maxPendingSlicePatches = 64
)

type membersSliceView struct {
	base    []*Member
	patches []memberPatch
	ready   atomic.Pointer[[]*Member]
}

func (mv *membersSliceView) get() []*Member {
	if p := mv.ready.Load(); p != nil {
		return *p
	}
	n := len(mv.base)
	copied := make([]*Member, n)
	copy(copied, mv.base)
	for _, patch := range mv.patches {
		copied[patch.slot] = patch.member
	}
	res := copied[:n:n]
	if mv.ready.CompareAndSwap(nil, &res) {
		return res
	}
	if p := mv.ready.Load(); p != nil {
		return *p
	}
	return res
}

type presencesSliceView struct {
	base    []*Presence
	patches []presencePatch
	ready   atomic.Pointer[[]*Presence]
}

func (pv *presencesSliceView) get() []*Presence {
	if p := pv.ready.Load(); p != nil {
		return *p
	}
	n := len(pv.base)
	copied := make([]*Presence, n)
	copy(copied, pv.base)
	for _, patch := range pv.patches {
		copied[patch.slot] = patch.presence
	}
	res := copied[:n:n]
	if pv.ready.CompareAndSwap(nil, &res) {
		return res
	}
	if p := pv.ready.Load(); p != nil {
		return *p
	}
	return res
}

// guildViewState is an immutable generation snapshot for lock-free State.Guild()
// reads. base, members, and presences are immutable once published; each slice
// view materializes independently so a PresenceUpdate reuses an already
// materialized Members slice (and vice versa).
type guildViewState struct {
	base         *Guild
	members      *membersSliceView
	presences    *presencesSliceView
	materialized atomic.Pointer[Guild]
}

func (vs *guildViewState) materialize(gc *guildCache) *Guild {
	if vs.members == nil && vs.presences == nil {
		vs.materialized.Store(vs.base)
		return vs.base
	}
	updated := *vs.base
	if vs.members != nil {
		updated.Members = vs.members.get()
	}
	if vs.presences != nil {
		updated.Presences = vs.presences.get()
	}
	g := &updated
	if !gc.readSincePublish.Load() {
		gc.readSincePublish.Store(true)
	}
	if vs.materialized.CompareAndSwap(nil, g) {
		return g
	}
	if existing := vs.materialized.Load(); existing != nil {
		return existing
	}
	return g
}

func newChannelNode(ch *Channel, gc *guildCache, epoch uint64) *stateNode {
	n := &stateNode{id: ch.ID, ch: ch, gc: gc, epoch: epoch}
	if ch.IsThread() || ch.Flags&ChannelFlagObfuscated != 0 || ch.GuildID == "" {
		return n
	}
	var hasEveryone bool
	var deny, allow int64
	for _, ow := range ch.PermissionOverwrites {
		if ow == nil {
			continue
		}
		if !hasEveryone && ow.ID == ch.GuildID && ow.Type == PermissionOverwriteTypeRole {
			hasEveryone = true
			deny = ow.Deny
			allow = ow.Allow
			continue
		}
		return n
	}
	n.everyoneDeny = deny
	n.everyoneAllow = allow
	n.chanType = int32(ch.Type)
	n.simplePerm = true
	return n
}

type rolePermEntry struct {
	id    string
	perms int64
}

// guildPermSnapshot is an immutable, compact copy of the guild fields needed
// by memberPermissions so permission checks avoid chasing *Role pointers and
// can run completely outside any lock.
type guildPermSnapshot struct {
	guildID       string
	ownerID       string
	everyonePerms int64
	rolesSlice    []rolePermEntry
	rolesMap      map[string]int64
}

const rolePermSliceLimit = 16

func buildGuildPermSnapshot(g *Guild) *guildPermSnapshot {
	snap := &guildPermSnapshot{
		guildID: g.ID,
		ownerID: g.OwnerID,
	}
	hasEveryone := false
	if len(g.Roles) <= rolePermSliceLimit {
		entries := make([]rolePermEntry, 0, len(g.Roles))
		for _, r := range g.Roles {
			if r == nil {
				continue
			}
			if !hasEveryone && r.ID == g.ID {
				snap.everyonePerms = r.Permissions
				hasEveryone = true
			}
			merged := false
			for i := range entries {
				if entries[i].id == r.ID {
					entries[i].perms |= r.Permissions
					merged = true
					break
				}
			}
			if !merged {
				entries = append(entries, rolePermEntry{id: r.ID, perms: r.Permissions})
			}
		}
		snap.rolesSlice = entries
		return snap
	}

	m := make(map[string]int64, len(g.Roles))
	for _, r := range g.Roles {
		if r == nil {
			continue
		}
		if !hasEveryone && r.ID == g.ID {
			snap.everyonePerms = r.Permissions
			hasEveryone = true
		}
		m[r.ID] |= r.Permissions
	}
	snap.rolesMap = m
	return snap
}

func rolePermsFromSnapshot(snap *guildPermSnapshot, roleID string) int64 {
	if snap.rolesMap != nil {
		return snap.rolesMap[roleID]
	}
	for i := range snap.rolesSlice {
		if snap.rolesSlice[i].id == roleID {
			return snap.rolesSlice[i].perms
		}
	}
	return 0
}

func memberPermissionsFromSnapshot(snap *guildPermSnapshot, channel *Channel, userID string, roles []string) (apermissions int64) {
	if userID == snap.ownerID {
		return PermissionAll
	}

	apermissions = snap.everyonePerms
	if snap.rolesMap != nil {
		for _, roleID := range roles {
			apermissions |= snap.rolesMap[roleID]
		}
	} else {
		for _, roleID := range roles {
			apermissions |= rolePermsFromSnapshot(snap, roleID)
		}
	}

	if apermissions&PermissionAdministrator == PermissionAdministrator {
		return apermissions | PermissionAll
	}

	// Single pass over channel.PermissionOverwrites accumulating @everyone,
	// role, and member overwrites, then applying in exact Discord precedence order.
	var (
		hasEveryone   bool
		everyoneDeny  int64
		everyoneAllow int64
		roleDenies    int64
		roleAllows    int64
		hasMember     bool
		memberDeny    int64
		memberAllow   int64
	)
	for _, overwrite := range channel.PermissionOverwrites {
		if overwrite == nil {
			continue
		}
		if !hasEveryone && overwrite.ID == snap.guildID {
			hasEveryone = true
			everyoneDeny = overwrite.Deny
			everyoneAllow = overwrite.Allow
		}
		switch overwrite.Type {
		case PermissionOverwriteTypeRole:
			for _, roleID := range roles {
				if roleID == overwrite.ID {
					roleDenies |= overwrite.Deny
					roleAllows |= overwrite.Allow
					break
				}
			}
		case PermissionOverwriteTypeMember:
			if !hasMember && overwrite.ID == userID {
				hasMember = true
				memberDeny = overwrite.Deny
				memberAllow = overwrite.Allow
			}
		}
	}

	if hasEveryone {
		apermissions &= ^everyoneDeny
		apermissions |= everyoneAllow
	}
	apermissions &= ^roleDenies
	apermissions |= roleAllows
	if hasMember {
		apermissions &= ^memberDeny
		apermissions |= memberAllow
	}
	if apermissions&PermissionAdministrator == PermissionAdministrator {
		apermissions |= PermissionAllChannel
	}
	return apermissions
}

func memberPermissionsFromSnapshotInline(snap *guildPermSnapshot, channel *Channel, userID string, roleCount int8, firstRole string) (apermissions int64) {
	if userID == snap.ownerID {
		return PermissionAll
	}

	apermissions = snap.everyonePerms
	if roleCount == 1 {
		apermissions |= rolePermsFromSnapshot(snap, firstRole)
	}

	if apermissions&PermissionAdministrator == PermissionAdministrator {
		return apermissions | PermissionAll
	}

	var (
		hasEveryone   bool
		everyoneDeny  int64
		everyoneAllow int64
		roleDenies    int64
		roleAllows    int64
		hasMember     bool
		memberDeny    int64
		memberAllow   int64
	)
	for _, overwrite := range channel.PermissionOverwrites {
		if overwrite == nil {
			continue
		}
		if !hasEveryone && overwrite.ID == snap.guildID {
			hasEveryone = true
			everyoneDeny = overwrite.Deny
			everyoneAllow = overwrite.Allow
		}
		switch overwrite.Type {
		case PermissionOverwriteTypeRole:
			if roleCount == 1 && firstRole == overwrite.ID {
				roleDenies |= overwrite.Deny
				roleAllows |= overwrite.Allow
			}
		case PermissionOverwriteTypeMember:
			if !hasMember && overwrite.ID == userID {
				hasMember = true
				memberDeny = overwrite.Deny
				memberAllow = overwrite.Allow
			}
		}
	}

	if hasEveryone {
		apermissions &= ^everyoneDeny
		apermissions |= everyoneAllow
	}
	apermissions &= ^roleDenies
	apermissions |= roleAllows
	if hasMember {
		apermissions &= ^memberDeny
		apermissions |= memberAllow
	}
	if apermissions&PermissionAdministrator == PermissionAdministrator {
		apermissions |= PermissionAllChannel
	}
	return apermissions
}

func memberPermissionsSimple(snap *guildPermSnapshot, userID string, roleCount int8, firstRole string, everyoneDeny, everyoneAllow int64) (apermissions int64) {
	if userID == snap.ownerID {
		return PermissionAll
	}

	apermissions = snap.everyonePerms
	if roleCount == 1 {
		apermissions |= rolePermsFromSnapshot(snap, firstRole)
	}

	if apermissions&PermissionAdministrator == PermissionAdministrator {
		return apermissions | PermissionAll
	}

	apermissions &= ^everyoneDeny
	apermissions |= everyoneAllow
	if apermissions&PermissionAdministrator == PermissionAdministrator {
		apermissions |= PermissionAllChannel
	}
	return apermissions
}

func memberPermissionsSimpleRoles(snap *guildPermSnapshot, userID string, roles []string, everyoneDeny, everyoneAllow int64) (apermissions int64) {
	if userID == snap.ownerID {
		return PermissionAll
	}

	apermissions = snap.everyonePerms
	if snap.rolesMap != nil {
		for _, roleID := range roles {
			apermissions |= snap.rolesMap[roleID]
		}
	} else {
		for _, roleID := range roles {
			apermissions |= rolePermsFromSnapshot(snap, roleID)
		}
	}

	if apermissions&PermissionAdministrator == PermissionAdministrator {
		return apermissions | PermissionAll
	}

	apermissions &= ^everyoneDeny
	apermissions |= everyoneAllow
	if apermissions&PermissionAdministrator == PermissionAdministrator {
		apermissions |= PermissionAllChannel
	}
	return apermissions
}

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
	member    *Member
	firstRole string // populated when roleCount == 1 and CommunicationDisabledUntil == nil
	slot      int32
	roleCount int8 // 0 or 1 for inline fast path (not timed out), -1 for full fallback
}

func makeMemberEntry(member *Member, slot int) memberEntry {
	e := memberEntry{
		member:    member,
		slot:      int32(slot),
		roleCount: -1,
	}
	if member != nil && member.CommunicationDisabledUntil == nil {
		switch len(member.Roles) {
		case 0:
			e.roleCount = 0
		case 1:
			e.roleCount = 1
			e.firstRole = member.Roles[0]
		}
	}
	return e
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

// memberRemovedSentinel marks a deleted user ID inside memberReadView.delta.
var memberRemovedSentinel = new(Member)

// memberDeltaMask returns a 2-bit bloom filter mask for userID.
func memberDeltaMask(id string) uint64 {
	n := len(id)
	if n == 0 {
		return 1
	}
	h1 := uint32(id[n-1])*31 + uint32(id[n>>1])*17 + uint32(id[0]) + uint32(n)
	h2 := (h1 * 2654435761) >> 26
	return (uint64(1) << (h1 & 63)) | (uint64(1) << (h2 & 63))
}

// memberReadView provides lock-free O(1) member lookups. base is immutable once
// published; subsequent member adds, updates, and removals are written to delta
// by the single serialized guild writer and read lock-free by concurrent readers.
// deltaBloom is a 64-bit bloom filter updated after delta.Store so lookups for
// unmodified members skip the sync.Map probe entirely.
type memberReadView struct {
	base       map[string]memberEntry
	deltaBloom atomic.Uint64
	delta      sync.Map // map[string]*Member (memberRemovedSentinel = deleted)
}

func (v *memberReadView) lookupEntry(userID string) (memberEntry, bool) {
	if bloom := v.deltaBloom.Load(); bloom != 0 {
		mask := memberDeltaMask(userID)
		if bloom&mask == mask {
			if raw, ok := v.delta.Load(userID); ok {
				m := raw.(*Member)
				if m == memberRemovedSentinel {
					return memberEntry{}, false
				}
				return makeMemberEntry(m, -1), true
			}
		}
	}
	if v.base == nil {
		return memberEntry{}, false
	}
	entry, ok := v.base[userID]
	return entry, ok
}

func (v *memberReadView) lookup(userID string) (*Member, bool) {
	entry, ok := v.lookupEntry(userID)
	return entry.member, ok
}

// guildPermView pairs a memberReadView with a guildPermSnapshot published from
// the exact same guild generation so UserChannelPermissions never combines
// membership and role definitions across a guild refresh.
type guildPermView struct {
	members *memberReadView
	perms   *guildPermSnapshot
}

// guildCache stores per-guild O(1) lookup/slot indices and snapshot ownership
// metadata. Non-atomic fields are guarded by gc.mu (Level 3); writers also hold
// the guild's stripe lock (Level 2) and State.RWMutex.RLock or Lock (Level 1).
type guildCache struct {
	// Read-mostly lock-free pointers isolated on their own cache line so writer
	// mutations to mu/published/readSincePublish never invalidate them on readers.
	memberView atomic.Pointer[memberReadView]
	permSnap   atomic.Pointer[guildPermSnapshot]
	permView   atomic.Pointer[guildPermView]
	_          [40]byte

	// Hot guild snapshot + writer lock on a dedicated cache line.
	// published is set directly by the writer when no deferred slice patches
	// exist (1-load fast path); guildView is used when deferred patches exist.
	mu               sync.RWMutex
	published        atomic.Pointer[Guild]
	guildView        atomic.Pointer[guildViewState]
	readSincePublish atomic.Bool
	_                [16]byte

	guild                *Guild
	id                   string // immutable, unlike guild
	stripe               *guildStripe
	guildSlot            int    // hint for this guild's index in State.Guilds
	slotEpoch            uint64 // externalWriteEpoch at which guildSlot ownership was last verified
	guildSlotSynced      bool   // true when State.Guilds[guildSlot] == gc.guild
	inDirtyList          bool   // true while queued in stripe.dirtyGuilds
	removed              bool   // set under gc.mu.Lock() by GuildRemove / onReady
	observedInLock       bool   // true once observeExposureLocked ran during current gc.mu.Lock()
	republishOnEnd       bool   // true when writer should publish new *Guild on unlock
	idleGuildWrites      uint8  // consecutive writes with no State.Guild() call before dropping published
	opDepth              int    // > 0 during a multi-step single-lock operation that already cloned *guild
	ownedSlices          guildSliceBits
	ownedEpoch           uint64
	writeEpoch           uint64
	pendingMembers       []memberPatch
	pendingMembersView   *membersSliceView
	pendingPresences     []presencePatch
	pendingPresencesView *presencesSliceView

	// Backing slices retaining spare capacity while guild.Members / guild.Presences
	// are always sliced to [:len:len] so exposed snapshots cannot see or race with
	// future appends into spare capacity.
	membersBacking           []*Member
	membersAppendable        bool
	membersDirty             bool
	membersReadOnly          bool // true while gc.members is shared as memberView.base
	membersHasDuplicates     bool
	presencesBacking         []*Presence
	presencesAppendable      bool
	presencesDirty           bool
	presencesHasDuplicates   bool
	voiceStatesHasDuplicates bool

	// O(1) lookup and slot-hint indices. Slot hints are always verified before use.
	// When membersReadOnly is true, gc.members is immutable (shared with memberView)
	// and writer-side slot/member mutations live in deltaMembers + memberView.delta.
	members      map[string]memberEntry
	deltaMembers map[string]memberEntry
	presences    map[string]presenceEntry
	roles        map[string]roleEntry
	emojis       map[string]emojiEntry
	voiceStates  map[string]voiceStateEntry
	channelSlot  map[string]int
	threadSlot   map[string]int
}

type stateRLocker struct {
	s *State
}

func (l stateRLocker) Lock()   { l.s.RLock() }
func (l stateRLocker) Unlock() { l.s.RUnlock() }

// RLock acquires a shared read lock on State and marks any currently cached
// guild snapshots as potentially observed by callers inspecting State.Guilds
// directly, ensuring later mutations copy before modifying them.
// Callers locking State directly must use State.RLock/RUnlock/Lock/Unlock/
// TryRLock/TryLock/RLocker rather than bypassing them via State.RWMutex.
func (s *State) RLock() {
	for {
		if s.dirtyGuildCount.Load() != 0 {
			s.RWMutex.Lock()
			if s.dirtyGuildCount.Load() != 0 {
				s.flushDirtyGuildsUnderFullLock()
			}
			s.RWMutex.Unlock()
		}
		s.RWMutex.RLock()
		for m := s.activeStripes; m != 0; m &= m - 1 {
			s.stripes[bits.TrailingZeros64(m)].mu.RLock()
		}
		if s.dirtyGuildCount.Load() == 0 {
			if p := s.cachedUserID.Load(); p == nil || *p != s.userID() {
				s.syncCachedUserIDLocked()
			}
			s.externalEpoch.Add(1)
			return
		}
		for m := s.activeStripes; m != 0; {
			i := 63 - bits.LeadingZeros64(m)
			m &^= uint64(1) << i
			s.stripes[i].mu.RUnlock()
		}
		s.RWMutex.RUnlock()
	}
}

// RUnlock releases a shared read lock acquired via State.RLock or State.TryRLock.
func (s *State) RUnlock() {
	for m := s.activeStripes; m != 0; {
		i := 63 - bits.LeadingZeros64(m)
		m &^= uint64(1) << i
		s.stripes[i].mu.RUnlock()
	}
	s.RWMutex.RUnlock()
}

// TryRLock tries to acquire a shared read lock on State and records external
// snapshot observation if acquired.
func (s *State) TryRLock() bool {
	if s.dirtyGuildCount.Load() != 0 {
		if !s.RWMutex.TryLock() {
			return false
		}
		flushed := true
		if s.dirtyGuildCount.Load() != 0 {
			flushed = s.tryFlushDirtyGuildsUnderFullLock()
		}
		s.RWMutex.Unlock()
		if !flushed {
			return false
		}
	}
	if !s.RWMutex.TryRLock() {
		return false
	}
	var acquired uint64
	for m := s.activeStripes; m != 0; m &= m - 1 {
		i := bits.TrailingZeros64(m)
		if !s.stripes[i].mu.TryRLock() {
			for a := acquired; a != 0; {
				j := 63 - bits.LeadingZeros64(a)
				a &^= uint64(1) << j
				s.stripes[j].mu.RUnlock()
			}
			s.RWMutex.RUnlock()
			return false
		}
		acquired |= uint64(1) << i
	}
	if s.dirtyGuildCount.Load() != 0 {
		for a := acquired; a != 0; {
			j := 63 - bits.LeadingZeros64(a)
			a &^= uint64(1) << j
			s.stripes[j].mu.RUnlock()
		}
		s.RWMutex.RUnlock()
		return false
	}
	if p := s.cachedUserID.Load(); p == nil || *p != s.userID() {
		s.syncCachedUserIDLocked()
	}
	s.externalEpoch.Add(1)
	return true
}

// Lock acquires an exclusive write lock on State and records potential external
// inspection or direct mutation of exported State fields.
func (s *State) Lock() {
	s.RWMutex.Lock()
	// An odd externalWriteEpoch tells channel lookups that the caller may be
	// changing channel fields.
	s.externalWriteEpoch.Add(1)
	s.extLockedGuilds = s.extLockedGuilds[:0]
	for m := s.activeStripes; m != 0; m &= m - 1 {
		s.stripes[bits.TrailingZeros64(m)].mu.Lock()
	}
	for n := range s.guildIndex.all {
		n.gc.mu.Lock()
		s.extLockedGuilds = append(s.extLockedGuilds, n.gc)
	}
	s.exposeLockedGuilds()
	// Wait for a channel lookup that is still reading channel fields.
	s.chanMu.Lock()
	s.chanMu.Unlock() //nolint:staticcheck // empty on purpose, later lookups see the odd epoch
	s.externalEpoch.Add(1)
}

// exposeLockedGuilds flushes deferred changes into State.Guilds and drops every
// published snapshot, because the caller of State.Lock may change any field.
func (s *State) exposeLockedGuilds() {
	for m := s.activeStripes; m != 0; m &= m - 1 {
		st := s.stripes[bits.TrailingZeros64(m)]
		clear(st.dirtyGuilds)
		st.dirtyGuilds = st.dirtyGuilds[:0]
	}
	for _, gc := range s.extLockedGuilds {
		gc.inDirtyList = false
		old := gc.guild
		if len(gc.pendingMembers) > 0 || len(gc.pendingPresences) > 0 {
			gc.materializePendingIntoNewGuildLocked()
		}
		if !gc.guildSlotSynced {
			s.replaceGuildAtSlot(gc, old, gc.guild)
		}
		if gc.published.Load() != nil {
			gc.published.Store(nil)
		}
		if gc.guildView.Load() != nil {
			gc.guildView.Store(nil)
		}
		if gc.permSnap.Load() != nil {
			gc.permSnap.Store(nil)
		}
		if gc.permView.Load() != nil {
			gc.permView.Store(nil)
		}
		if gc.memberView.Load() != nil {
			gc.memberView.Store(nil)
		}
	}
	s.dirtyGuildCount.Store(0)
}

// Unlock releases an exclusive write lock acquired via State.Lock or State.TryLock.
func (s *State) Unlock() {
	s.syncCachedUserIDLocked()
	// Back to even. Channel nodes built before this epoch are now stale.
	s.externalWriteEpoch.Add(1)
	for i := len(s.extLockedGuilds) - 1; i >= 0; i-- {
		s.extLockedGuilds[i].observedInLock = false
		s.extLockedGuilds[i].mu.Unlock()
		s.extLockedGuilds[i] = nil
	}
	s.extLockedGuilds = s.extLockedGuilds[:0]
	for m := s.activeStripes; m != 0; {
		i := 63 - bits.LeadingZeros64(m)
		m &^= uint64(1) << i
		s.stripes[i].mu.Unlock()
	}
	s.RWMutex.Unlock()
}

// TryLock tries to acquire an exclusive write lock on State and records
// potential external inspection or direct mutation if acquired.
func (s *State) TryLock() bool {
	if !s.RWMutex.TryLock() {
		return false
	}
	var acqGuild uint64
	s.extLockedGuilds = s.extLockedGuilds[:0]
	for m := s.activeStripes; m != 0; m &= m - 1 {
		i := bits.TrailingZeros64(m)
		if !s.stripes[i].mu.TryLock() {
			s.rollbackTryLock(acqGuild)
			return false
		}
		acqGuild |= uint64(1) << i
	}
	for n := range s.guildIndex.all {
		if !n.gc.mu.TryLock() {
			s.rollbackTryLock(acqGuild)
			return false
		}
		s.extLockedGuilds = append(s.extLockedGuilds, n.gc)
	}
	if !s.chanMu.TryLock() {
		s.rollbackTryLock(acqGuild)
		return false
	}
	s.externalWriteEpoch.Add(1)
	s.chanMu.Unlock()
	s.exposeLockedGuilds()
	s.externalEpoch.Add(1)
	return true
}

func (s *State) syncCachedUserIDLocked() {
	id := s.userID()
	s.cachedUserID.Store(&id)
}

func (s *State) flushDirtyGuildsUnderFullLock() {
	for m := s.activeStripes; m != 0; m &= m - 1 {
		st := s.stripes[bits.TrailingZeros64(m)]
		st.mu.Lock()
		if len(st.dirtyGuilds) > 0 {
			for i, gc := range st.dirtyGuilds {
				st.dirtyGuilds[i] = nil
				gc.mu.Lock()
				gc.inDirtyList = false
				if !gc.removed {
					old := gc.guild
					if len(gc.pendingMembers) > 0 || len(gc.pendingPresences) > 0 {
						gc.materializePendingIntoNewGuildLocked()
					}
					if !gc.guildSlotSynced {
						s.replaceGuildAtSlot(gc, old, gc.guild)
					}
				}
				gc.mu.Unlock()
			}
			st.dirtyGuilds = st.dirtyGuilds[:0]
		}
		st.mu.Unlock()
	}
	s.dirtyGuildCount.Store(0)
}

func (s *State) tryFlushDirtyGuildsUnderFullLock() bool {
	for m := s.activeStripes; m != 0; m &= m - 1 {
		st := s.stripes[bits.TrailingZeros64(m)]
		if !st.mu.TryLock() {
			return false
		}
		if len(st.dirtyGuilds) > 0 {
			remaining := st.dirtyGuilds[:0]
			var flushed int64
			allFlushed := true
			for i, gc := range st.dirtyGuilds {
				st.dirtyGuilds[i] = nil
				if !gc.mu.TryLock() {
					remaining = append(remaining, gc)
					allFlushed = false
					continue
				}
				gc.inDirtyList = false
				flushed++
				if !gc.removed {
					old := gc.guild
					if len(gc.pendingMembers) > 0 || len(gc.pendingPresences) > 0 {
						gc.materializePendingIntoNewGuildLocked()
					}
					if !gc.guildSlotSynced {
						s.replaceGuildAtSlot(gc, old, gc.guild)
					}
				}
				gc.mu.Unlock()
			}
			st.dirtyGuilds = remaining
			if flushed > 0 {
				s.dirtyGuildCount.Add(-flushed)
			}
			if !allFlushed {
				st.mu.Unlock()
				return false
			}
		}
		st.mu.Unlock()
	}
	return s.dirtyGuildCount.Load() == 0
}

func (s *State) rollbackTryLock(acqGuild uint64) {
	for i := len(s.extLockedGuilds) - 1; i >= 0; i-- {
		s.extLockedGuilds[i].mu.Unlock()
		s.extLockedGuilds[i] = nil
	}
	s.extLockedGuilds = s.extLockedGuilds[:0]
	for a := acqGuild; a != 0; {
		j := 63 - bits.LeadingZeros64(a)
		a &^= uint64(1) << j
		s.stripes[j].mu.Unlock()
	}
	s.RWMutex.Unlock()
}

// RLocker returns a sync.Locker that locks State for reading via State.RLock
// and unlocks via State.RUnlock.
func (s *State) RLocker() sync.Locker {
	return stateRLocker{s: s}
}

func (gc *guildCache) guildSlotValid(s *State) bool {
	slot := gc.guildSlot
	if slot < 0 || slot >= len(s.Guilds) {
		return false
	}
	g := s.Guilds[slot]
	return g == gc.guild || (g != nil && g.ID == gc.guild.ID)
}

func (s *State) lookupGuildLockFree(guildID string) (*guildCache, bool) {
	if n := s.guildIndex.lookup(guildID); n != nil {
		return n.gc, true
	}
	return nil, false
}

// addGuildLocked indexes gc. Requires s.RWMutex.Lock().
func (s *State) addGuildLocked(gc *guildCache) {
	gc.stripe.guildCount++
	s.activeStripes |= uint64(1) << stateStripeIndex(gc.id)
	s.guildIndex.set(&stateNode{id: gc.id, gc: gc})
}

// removeGuildLocked drops gc from the index. Requires s.RWMutex.Lock().
func (s *State) removeGuildLocked(gc *guildCache) {
	gc.stripe.guildCount--
	if gc.stripe.guildCount == 0 {
		s.activeStripes &^= uint64(1) << stateStripeIndex(gc.id)
	}
	s.guildIndex.delete(gc.id)
}

// guildStripeLocked returns the stripe for guildID, creating it on first use.
// Requires s.RWMutex.Lock().
func (s *State) guildStripeLocked(guildID string) *guildStripe {
	idx := stateStripeIndex(guildID)
	if idx >= len(s.stripes) {
		grown := make([]*guildStripe, idx+1)
		copy(grown, s.stripes)
		s.stripes = grown
	}
	if s.stripes[idx] == nil {
		s.stripes[idx] = new(guildStripe)
	}
	return s.stripes[idx]
}

// lockGuildWrite acquires Level 1 (s.RWMutex.RLock) + Level 2 (stripe.mu.Lock)
// + Level 3 (gc.mu.Lock) for guildID. If the guild's slot in State.Guilds was
// externally reordered or removed, it upgrades to s.RWMutex.Lock() before returning.
func (s *State) lockGuildWrite(guildID string) (gc *guildCache, st *guildStripe, fullLock bool, ok bool) {
	s.RWMutex.RLock()
	gc, ok = s.lookupGuildLockFree(guildID)
	if !ok {
		s.RWMutex.RUnlock()
		return nil, nil, false, false
	}
	st = gc.stripe
	st.mu.Lock()
	gc.mu.Lock()
	if gc.slotEpoch == s.externalWriteEpoch.Load() && gc.guildSlotValid(s) {
		return gc, st, false, true
	}
	gc.mu.Unlock()
	st.mu.Unlock()
	s.RWMutex.RUnlock()
	s.RWMutex.Lock()
	gc, ok = s.lookupGuildLockFree(guildID)
	if !ok {
		s.RWMutex.Unlock()
		return nil, nil, false, false
	}
	st = gc.stripe
	st.mu.Lock()
	gc.mu.Lock()
	if !gc.guildSlotValid(s) {
		for i, g := range s.Guilds {
			if g == gc.guild || (g != nil && g.ID == gc.guild.ID) {
				gc.guildSlot = i
				break
			}
		}
	}
	gc.slotEpoch = s.externalWriteEpoch.Load()
	return gc, st, true, true
}

func (gc *guildCache) unlockWrite() {
	gc.observedInLock = false
	if gc.republishOnEnd {
		gc.republishOnEnd = false
		gc.ownedSlices = 0
		if gc.pendingMembersView == nil && gc.pendingPresencesView == nil {
			// Store published first, then clear guildView so concurrent readers
			// never observe both as nil during the transition.
			gc.published.Store(gc.guild)
			if gc.guildView.Load() != nil {
				gc.guildView.Store(nil)
			}
		} else {
			vs := &guildViewState{
				base:      gc.guild,
				members:   gc.pendingMembersView,
				presences: gc.pendingPresencesView,
			}
			// Store guildView first, then clear published so concurrent readers
			// fall through from published==nil directly onto the new guildView.
			gc.guildView.Store(vs)
			if gc.published.Load() != nil {
				gc.published.Store(nil)
			}
		}
	}
	gc.mu.Unlock()
}

func (gc *guildCache) readGuildCold() (*Guild, error) {
	// Cold path (first State.Guild() call, or after State.Lock() / idle drop):
	// freeze slice ownership under gc.mu.Lock() and publish directly.
	gc.mu.Lock()
	if gc.removed {
		gc.mu.Unlock()
		return nil, ErrStateNotFound
	}
	if g := gc.published.Load(); g != nil {
		gc.readSincePublish.Store(true)
		gc.mu.Unlock()
		return g, nil
	}
	if vs := gc.guildView.Load(); vs != nil {
		gc.readSincePublish.Store(true)
		gc.mu.Unlock()
		if g := vs.materialized.Load(); g != nil {
			return g, nil
		}
		return vs.materialize(gc), nil
	}
	g := gc.materializePendingIntoNewGuildLocked()
	gc.readSincePublish.Store(true)
	gc.published.Store(g)
	gc.mu.Unlock()
	return g, nil
}

func (gc *guildCache) markDirtyLocked(s *State) {
	if !gc.inDirtyList && gc.stripe != nil {
		gc.inDirtyList = true
		gc.stripe.dirtyGuilds = append(gc.stripe.dirtyGuilds, gc)
		s.dirtyGuildCount.Add(1)
	}
}

// materializePendingIntoNewGuildLocked applies any deferred member or presence
// patches into a freshly cloned *Guild snapshot without mutating State.Guilds.
// Requires gc.mu.Lock().
func (gc *guildCache) materializePendingIntoNewGuildLocked() *Guild {
	if len(gc.pendingMembers) == 0 && len(gc.pendingPresences) == 0 {
		gc.ownedSlices = 0
		return gc.guild
	}
	updated := *gc.guild
	if len(gc.pendingMembers) > 0 {
		n := len(updated.Members)
		var copied []*Member
		if gc.pendingMembersView != nil {
			if p := gc.pendingMembersView.ready.Load(); p != nil {
				copied = *p
			}
		}
		if copied == nil {
			copied = make([]*Member, n)
			copy(copied, updated.Members)
			for _, p := range gc.pendingMembers {
				copied[p.slot] = p.member
			}
		}
		gc.pendingMembers = nil
		gc.pendingMembersView = nil
		updated.Members = copied[:n:n]
		gc.membersBacking = copied
		gc.membersAppendable = true
	}
	if len(gc.pendingPresences) > 0 {
		n := len(updated.Presences)
		var copied []*Presence
		if gc.pendingPresencesView != nil {
			if p := gc.pendingPresencesView.ready.Load(); p != nil {
				copied = *p
			}
		}
		if copied == nil {
			copied = make([]*Presence, n)
			copy(copied, updated.Presences)
			for _, p := range gc.pendingPresences {
				copied[p.slot] = p.presence
			}
		}
		gc.pendingPresences = nil
		gc.pendingPresencesView = nil
		updated.Presences = copied[:n:n]
		gc.presencesBacking = copied
		gc.presencesAppendable = true
	}
	gc.guild = &updated
	gc.ownedSlices = 0
	gc.guildSlotSynced = false
	return gc.guild
}

func (s *State) unlockGuildWrite(gc *guildCache, st *guildStripe, fullLock bool) {
	gc.unlockWrite()
	st.mu.Unlock()
	if fullLock {
		s.RWMutex.Unlock()
	} else {
		s.RWMutex.RUnlock()
	}
}

// setChannelLocked stores ch in channelMap and refreshes its lookup node, if a
// reader has asked for the channel before. Requires s.RWMutex.Lock().
func (s *State) setChannelLocked(ch *Channel, gc *guildCache) {
	s.chanMu.Lock()
	defer s.chanMu.Unlock()
	if s.channelMap == nil {
		s.channelMap = make(map[string]*Channel)
	}
	s.channelMap[ch.ID] = ch
	s.channelOwners = setChannelOwner(s.channelOwners, ch, gc)
	if s.chanIndex.lookup(ch.ID) != nil {
		s.chanIndex.set(newChannelNode(ch, gc, s.externalWriteEpoch.Load()))
	}
}

// setChannelOwner records gc as the owner of ch when ch does not name that
// guild itself, and forgets an older owner otherwise. It returns owners, which
// is allocated on first use.
func setChannelOwner(owners map[string]*guildCache, ch *Channel, gc *guildCache) map[string]*guildCache {
	if gc == nil || gc.id == ch.GuildID {
		delete(owners, ch.ID)
		return owners
	}
	if owners == nil {
		owners = make(map[string]*guildCache)
	}
	owners[ch.ID] = gc
	return owners
}

// deleteChannelLocked removes channelID from channelMap and the lookup index.
// Requires s.RWMutex.Lock().
func (s *State) deleteChannelLocked(channelID string) {
	s.chanMu.Lock()
	delete(s.channelMap, channelID)
	delete(s.channelOwners, channelID)
	s.chanIndex.delete(channelID)
	s.chanMu.Unlock()
}

// lookupChannelNode returns the node of a channel with permission fields that
// are current. It takes only a leaf lock, unless a caller holds State.Lock: that
// caller may be changing the channel and holds the lock of its guild as well, so
// permission checks have to wait for it either way.
func (s *State) lookupChannelNode(channelID string) *stateNode {
	for {
		if n := s.chanIndex.lookup(channelID); n != nil && n.epoch == s.externalWriteEpoch.Load() {
			return n
		}
		s.chanMu.Lock()
		ch := s.channelMap[channelID]
		n := s.indexChannelLocked(ch)
		s.chanMu.Unlock()
		if ch == nil || n != nil {
			return n
		}
		s.RWMutex.RLock()
		s.RWMutex.RUnlock() //nolint:staticcheck // empty on purpose, waits for State.Unlock
	}
}

// indexChannelLocked builds the lookup node of ch, or returns the current one.
// It returns nil while a caller holds State.Lock and may be changing ch.
// Requires s.chanMu.
func (s *State) indexChannelLocked(ch *Channel) *stateNode {
	// State.Lock takes chanMu once after it made the epoch odd, so an even
	// epoch stays even for as long as this reads the channel.
	epoch := s.externalWriteEpoch.Load()
	if ch == nil || epoch&1 != 0 {
		return nil
	}
	if n := s.chanIndex.lookup(ch.ID); n != nil && n.epoch == epoch {
		return n
	}
	gc := s.channelOwners[ch.ID]
	if gc == nil && ch.GuildID != "" {
		gc, _ = s.lookupGuildLockFree(ch.GuildID)
	}
	n := newChannelNode(ch, gc, epoch)
	s.chanIndex.set(n)
	return n
}

// lookupChannel also works for a caller that holds State.Lock.
func (s *State) lookupChannel(channelID string) (*Channel, bool) {
	if n := s.chanIndex.lookup(channelID); n != nil {
		return n.ch, true
	}
	s.chanMu.Lock()
	defer s.chanMu.Unlock()
	ch := s.channelMap[channelID]
	s.indexChannelLocked(ch)
	return ch, ch != nil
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

func newGuildCache(guild *Guild, stripe *guildStripe, slot int, trackMembers, trackPresences bool, epoch, writeEpoch uint64) *guildCache {
	gc := &guildCache{
		guild:           guild,
		id:              guild.ID,
		stripe:          stripe,
		guildSlot:       slot,
		slotEpoch:       writeEpoch,
		guildSlotSynced: true,
		ownedEpoch:      epoch,
		writeEpoch:      writeEpoch,
	}
	if trackMembers {
		gc.replaceMembers(guild.Members)
	}
	if trackPresences {
		gc.replacePresences(guild.Presences)
	}
	return gc
}

// lazyIndexLimit is the longest list that waits for its first lookup or change
// before it gets an index. Most cached guilds never see one.
const lazyIndexLimit = 64

// replaceMembers prepares the member index for a guild that now has list.
func (gc *guildCache) replaceMembers(list []*Member) {
	if len(list) > lazyIndexLimit || gc.memberView.Load() != nil {
		gc.rebuildMembers(list)
		return
	}
	gc.members = nil
	gc.deltaMembers = nil
	gc.membersReadOnly = false
	gc.membersDirty = true
}

// replacePresences prepares the presence index for a guild that now has list.
func (gc *guildCache) replacePresences(list []*Presence) {
	if len(list) > lazyIndexLimit {
		gc.rebuildPresences(list)
		return
	}
	gc.presences = nil
	gc.presencesDirty = true
}

func (gc *guildCache) rebuildMembers(list []*Member) {
	members := make(map[string]memberEntry, len(list))
	hasDup := false
	for i, m := range list {
		if m == nil || m.User == nil {
			continue
		}
		if prev, exists := members[m.User.ID]; exists {
			members[m.User.ID] = makeMemberEntry(m, int(prev.slot))
			hasDup = true
		} else {
			members[m.User.ID] = makeMemberEntry(m, i)
		}
	}
	gc.members = members
	gc.deltaMembers = nil
	gc.membersReadOnly = false
	gc.membersDirty = false
	gc.membersHasDuplicates = hasDup
	if gc.memberView.Load() != nil {
		gc.membersReadOnly = true
		v := &memberReadView{base: members}
		gc.memberView.Store(v)
		if gc.permView.Load() != nil {
			if permSnap := gc.permSnap.Load(); permSnap != nil {
				gc.permView.Store(&guildPermView{members: v, perms: permSnap})
			} else {
				gc.permView.Store(nil)
			}
		}
	}
}

func (gc *guildCache) publishMemberViewLocked(s *State) *memberReadView {
	writeEpoch := s.externalWriteEpoch.Load()
	if gc.writeEpoch != writeEpoch {
		gc.writeEpoch = writeEpoch
		gc.ownedEpoch = s.externalEpoch.Load()
		gc.ownedSlices = 0
		gc.pendingMembers = nil
		gc.pendingMembersView = nil
		gc.pendingPresences = nil
		gc.pendingPresencesView = nil
		gc.membersBacking = nil
		gc.membersAppendable = false
		gc.presencesBacking = nil
		gc.presencesAppendable = false
		if s.TrackPresences || gc.presences != nil {
			gc.presencesDirty = true
		}
		gc.roles = nil
		gc.emojis = nil
		gc.voiceStates = nil
		gc.channelSlot = nil
		gc.threadSlot = nil
		gc.permSnap.Store(nil)
		gc.permView.Store(nil)
		gc.rebuildMembers(gc.guild.Members)
	} else if gc.membersDirty {
		// Only rebuild members when the write epoch already matches so an
		// already-rebuilt presence index (and any deferred presence patches)
		// stays intact.
		if len(gc.pendingMembers) > 0 {
			gc.materializePendingIntoNewGuildLocked()
		}
		gc.rebuildMembers(gc.guild.Members)
	}
	if v := gc.memberView.Load(); v != nil {
		return v
	}
	if gc.members == nil && len(gc.guild.Members) > 0 {
		gc.rebuildMembers(gc.guild.Members)
	}
	gc.membersReadOnly = true
	v := &memberReadView{base: gc.members}
	gc.memberView.Store(v)
	return v
}

func (gc *guildCache) publishPermViewLocked(s *State) *guildPermView {
	writeEpoch := s.externalWriteEpoch.Load()
	if pv := gc.permView.Load(); pv != nil && gc.writeEpoch == writeEpoch && !gc.membersDirty {
		return pv
	}
	v := gc.publishMemberViewLocked(s)
	permSnap := gc.permSnap.Load()
	if permSnap == nil {
		permSnap = buildGuildPermSnapshot(gc.guild)
		gc.permSnap.Store(permSnap)
	}
	pv := &guildPermView{members: v, perms: permSnap}
	gc.permView.Store(pv)
	return pv
}

func (gc *guildCache) ensureMembersIndexLocked() bool {
	if gc.membersDirty {
		gc.rebuildMembers(gc.guild.Members)
	}
	return gc.members != nil
}

func (gc *guildCache) getMemberLocked(userID string) (memberEntry, bool) {
	if gc.membersDirty {
		gc.rebuildMembers(gc.guild.Members)
	}
	if gc.membersReadOnly && gc.deltaMembers != nil {
		if entry, ok := gc.deltaMembers[userID]; ok {
			if entry.member == nil {
				return memberEntry{}, false
			}
			return entry, true
		}
	}
	if gc.members == nil {
		return memberEntry{}, false
	}
	entry, ok := gc.members[userID]
	return entry, ok
}

func (gc *guildCache) setMemberEntryLocked(userID string, entry memberEntry, publishDelta bool) {
	if !gc.membersReadOnly {
		gc.members[userID] = entry
		return
	}
	if gc.deltaMembers == nil {
		gc.deltaMembers = make(map[string]memberEntry, 16)
	}
	gc.deltaMembers[userID] = entry
	if publishDelta {
		if v := gc.memberView.Load(); v != nil {
			v.delta.Store(userID, entry.member)
			mask := memberDeltaMask(userID)
			if v.deltaBloom.Load()&mask != mask {
				v.deltaBloom.Or(mask)
			}
		}
	}
	if len(gc.deltaMembers) >= 1024 && len(gc.deltaMembers) >= len(gc.guild.Members) {
		if len(gc.pendingMembers) > 0 {
			gc.materializePendingIntoNewGuildLocked()
		}
		gc.rebuildMembers(gc.guild.Members)
	}
}

func (gc *guildCache) deleteMemberEntryLocked(userID string) {
	if !gc.membersReadOnly {
		delete(gc.members, userID)
		return
	}
	if gc.deltaMembers == nil {
		gc.deltaMembers = make(map[string]memberEntry, 16)
	}
	gc.deltaMembers[userID] = memberEntry{member: nil, slot: -1}
	if v := gc.memberView.Load(); v != nil {
		v.delta.Store(userID, memberRemovedSentinel)
		mask := memberDeltaMask(userID)
		if v.deltaBloom.Load()&mask != mask {
			v.deltaBloom.Or(mask)
		}
	}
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

func (gc *guildCache) ensurePresencesIndexLocked() map[string]presenceEntry {
	if gc.presencesDirty || (gc.presences == nil && len(gc.guild.Presences) > 0) {
		gc.rebuildPresences(gc.guild.Presences)
	}
	return gc.presences
}

// rLockForLookup takes gc.mu.RLock. A list that waits for its index, which dirty
// tells, gets it here: index runs with gc.mu.Lock held.
func (gc *guildCache) rLockForLookup(s *State, dirty *bool, index func()) {
	gc.mu.RLock()
	if !*dirty || gc.writeEpoch != s.externalWriteEpoch.Load() {
		return
	}
	gc.mu.RUnlock()
	gc.mu.Lock()
	if *dirty && gc.writeEpoch == s.externalWriteEpoch.Load() {
		index()
	}
	gc.mu.Unlock()
	gc.mu.RLock()
}

func (gc *guildCache) lookupMemberRLocked(s *State, userID string) (*Member, bool) {
	if gc.members != nil && !gc.membersDirty && gc.writeEpoch == s.externalWriteEpoch.Load() {
		if gc.membersReadOnly && gc.deltaMembers != nil {
			if entry, ok := gc.deltaMembers[userID]; ok {
				if entry.member == nil {
					return nil, false
				}
				return entry.member, true
			}
		}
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
// mutation. Must be called under gc.mu.Lock() and the guild's stripe lock.
func (gc *guildCache) observeExposureLocked(s *State) {
	if gc.observedInLock {
		return
	}
	gc.observedInLock = true
	writeEpoch := s.externalWriteEpoch.Load()
	readEpoch := s.externalEpoch.Load()
	if gc.writeEpoch != writeEpoch {
		gc.writeEpoch = writeEpoch
		gc.ownedEpoch = readEpoch
		if gc.published.Load() != nil {
			gc.published.Store(nil)
		}
		if gc.guildView.Load() != nil {
			gc.guildView.Store(nil)
		}
		if gc.permSnap.Load() != nil {
			gc.permSnap.Store(nil)
		}
		if gc.permView.Load() != nil {
			gc.permView.Store(nil)
		}
		if gc.memberView.Load() != nil {
			gc.memberView.Store(nil)
		}
		gc.republishOnEnd = false
		gc.idleGuildWrites = 0
		gc.ownedSlices = 0
		gc.pendingMembers = nil
		gc.pendingMembersView = nil
		gc.pendingPresences = nil
		gc.pendingPresencesView = nil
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
	if gc.published.Load() != nil || gc.guildView.Load() != nil {
		gc.ownedSlices = 0
		gc.ownedEpoch = readEpoch
		if gc.readSincePublish.Load() {
			gc.readSincePublish.Store(false)
			gc.idleGuildWrites = 0
			gc.republishOnEnd = true
		} else if gc.idleGuildWrites < 64 {
			gc.idleGuildWrites++
			gc.republishOnEnd = true
		} else {
			// 64 consecutive writes with no State.Guild() calls: drop the
			// published snapshot so idle guilds reclaim ownedSlices.
			gc.published.Store(nil)
			gc.guildView.Store(nil)
			gc.republishOnEnd = false
			gc.idleGuildWrites = 0
		}
	} else if gc.ownedEpoch != readEpoch {
		gc.ownedSlices = 0
		gc.ownedEpoch = readEpoch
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
// replaceGuildAtSlot, or the already-cloned header when inside an active multi-step
// single-lock operation.
func (gc *guildCache) ensureGuildWritableLocked(s *State) *Guild {
	if gc.opDepth > 0 {
		return gc.guild
	}
	gc.observeExposureLocked(s)
	old := gc.guild
	updated := *old
	gc.guild = &updated
	s.replaceGuildAtSlot(gc, old, gc.guild)
	return gc.guild
}

// replacesInPlaceLocked reports whether one element of slice can be replaced
// without publishing a new *Guild first: State owns the slice and Guilds still
// lists this guild. The *Guild itself never changes in place, because callers
// loop over State.Guilds without a lock.
func (gc *guildCache) replacesInPlaceLocked(s *State, slice guildSliceBits) bool {
	return gc.opDepth == 0 && gc.ownedSlices&slice != 0 &&
		gc.guildSlot >= 0 && gc.guildSlot < len(s.Guilds) && s.Guilds[gc.guildSlot] == gc.guild
}

func (gc *guildCache) ensureMembersWritableLocked(s *State, minCap int) []*Member {
	g := gc.ensureGuildWritableLocked(s)
	if gc.ownedSlices&sliceOwnedMembers != 0 && len(gc.pendingMembers) == 0 && cap(gc.membersBacking) >= minCap {
		return gc.membersBacking
	}
	n := len(g.Members)
	targetCap := minCap
	if targetCap < n {
		targetCap = n
	}
	if targetCap > n {
		targetCap = nextOwnedSliceCap(targetCap)
	}
	backing := make([]*Member, n, targetCap)
	copy(backing, g.Members)
	if len(gc.pendingMembers) > 0 {
		for _, p := range gc.pendingMembers {
			backing[p.slot] = p.member
		}
		gc.pendingMembers = nil
		gc.pendingMembersView = nil
	}
	gc.membersBacking = backing
	gc.membersAppendable = true
	gc.ownedSlices |= sliceOwnedMembers
	g.Members = backing[:n:n]
	return backing
}

func (gc *guildCache) ensurePresencesWritableLocked(s *State, minCap int) []*Presence {
	g := gc.ensureGuildWritableLocked(s)
	if gc.ownedSlices&sliceOwnedPresences != 0 && len(gc.pendingPresences) == 0 && cap(gc.presencesBacking) >= minCap {
		return gc.presencesBacking
	}
	n := len(g.Presences)
	targetCap := minCap
	if targetCap < n {
		targetCap = n
	}
	if targetCap > n {
		targetCap = nextOwnedSliceCap(targetCap)
	}
	backing := make([]*Presence, n, targetCap)
	copy(backing, g.Presences)
	if len(gc.pendingPresences) > 0 {
		for _, p := range gc.pendingPresences {
			backing[p.slot] = p.presence
		}
		gc.pendingPresences = nil
		gc.pendingPresencesView = nil
	}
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
	if len(gc.pendingMembers) == 0 && gc.membersAppendable && len(gc.membersBacking) == n && cap(gc.membersBacking) > n {
		gc.membersBacking = append(gc.membersBacking, member)
		g.Members = gc.membersBacking[: n+1 : n+1]
		gc.setMemberEntryLocked(member.User.ID, makeMemberEntry(member, n), true)
		return
	}
	backing := make([]*Member, n+1, nextOwnedSliceCap(n+1))
	copy(backing, g.Members)
	if len(gc.pendingMembers) > 0 {
		for _, p := range gc.pendingMembers {
			backing[p.slot] = p.member
		}
		gc.pendingMembers = nil
		gc.pendingMembersView = nil
	}
	backing[n] = member
	gc.membersBacking = backing
	gc.membersAppendable = true
	gc.ownedSlices |= sliceOwnedMembers
	g.Members = backing[: n+1 : n+1]
	gc.setMemberEntryLocked(member.User.ID, makeMemberEntry(member, n), true)
}

func (gc *guildCache) appendPresenceLocked(s *State, presence *Presence) {
	g := gc.ensureGuildWritableLocked(s)
	if gc.presences == nil {
		gc.presences = make(map[string]presenceEntry, 8)
	}
	n := len(g.Presences)
	if len(gc.pendingPresences) == 0 && gc.presencesAppendable && len(gc.presencesBacking) == n && cap(gc.presencesBacking) > n {
		gc.presencesBacking = append(gc.presencesBacking, presence)
		g.Presences = gc.presencesBacking[: n+1 : n+1]
		gc.presences[presence.User.ID] = presenceEntry{presence: presence, slot: n}
		return
	}
	backing := make([]*Presence, n+1, nextOwnedSliceCap(n+1))
	copy(backing, g.Presences)
	if len(gc.pendingPresences) > 0 {
		for _, p := range gc.pendingPresences {
			backing[p.slot] = p.presence
		}
		gc.pendingPresences = nil
		gc.pendingPresencesView = nil
	}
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
	if !gc.ensureMembersIndexLocked() {
		return ErrStateNotFound
	}
	id := member.User.ID
	entry, ok := gc.getMemberLocked(id)
	if !ok {
		gc.appendMemberLocked(s, member)
		return nil
	}

	if member.JoinedAt.IsZero() && entry.member != nil {
		member.JoinedAt = entry.member.JoinedAt
	}

	// For guilds with >= deferSliceThreshold members whose Members slice is
	// shared with an exposed snapshot, defer the slice copy until State.Guild()
	// or State.RLock() reads it (or pending patches reach maxPendingSlicePatches).
	if gc.ownedSlices&sliceOwnedMembers == 0 && len(gc.guild.Members) >= deferSliceThreshold && len(gc.pendingMembers) < maxPendingSlicePatches {
		slot := int(entry.slot)
		if slot >= 0 && slot < len(gc.guild.Members) && memberSlotMatches(gc.guild.Members[slot], entry.member, id) {
			if gc.pendingMembers == nil {
				gc.pendingMembers = make([]memberPatch, 0, maxPendingSlicePatches)
			}
			gc.pendingMembers = append(gc.pendingMembers, memberPatch{slot: slot, member: member})
			mLen := len(gc.pendingMembers)
			gc.pendingMembersView = &membersSliceView{
				base:    gc.guild.Members,
				patches: gc.pendingMembers[:mLen:mLen],
			}
			gc.setMemberEntryLocked(id, makeMemberEntry(member, slot), true)
			gc.markDirtyLocked(s)
			return nil
		}
	}

	members := gc.guild.Members
	if len(gc.pendingMembers) > 0 || !gc.replacesInPlaceLocked(s, sliceOwnedMembers) {
		members = gc.ensureMembersWritableLocked(s, len(gc.guild.Members))
	}
	slot := int(entry.slot)
	if slot >= 0 && slot < len(members) && memberSlotMatches(members[slot], entry.member, id) {
		members[slot] = member
		gc.setMemberEntryLocked(id, makeMemberEntry(member, slot), true)
		return nil
	}

	// Fallback if external Lock() code reordered guild.Members.
	for i, m := range members {
		if memberSlotMatches(m, entry.member, id) {
			members[i] = member
			gc.setMemberEntryLocked(id, makeMemberEntry(member, i), true)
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
	if !gc.ensureMembersIndexLocked() {
		return nil, ErrStateNotFound
	}
	entry, ok := gc.getMemberLocked(userID)
	if !ok {
		return nil, ErrStateNotFound
	}
	gc.deleteMemberEntryLocked(userID)

	members := gc.ensureMembersWritableLocked(s, len(gc.guild.Members))
	slot := -1
	entrySlot := int(entry.slot)
	if entrySlot >= 0 && entrySlot < len(members) {
		m := members[entrySlot]
		if m != nil && m.User != nil && m.User.ID == userID {
			slot = entrySlot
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
			if cur, exists := gc.getMemberLocked(moved.User.ID); exists && cur.member == moved {
				cur.slot = int32(slot)
				// Only the slice slot moved; the *Member pointer did not change,
				// so readers' lock-free delta does not need an update.
				gc.setMemberEntryLocked(moved.User.ID, cur, false)
			}
		}
	}
	members[last] = nil
	members = members[:last]
	gc.membersBacking = members
	gc.guild.Members = members[:last:last]
	if gc.membersHasDuplicates || (gc.membersReadOnly && ((len(members) == 0 && len(gc.members) > 0) || (len(gc.deltaMembers) >= 1024 && len(gc.deltaMembers) >= len(members)))) {
		gc.rebuildMembers(members)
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
	if gc.ownedSlices&sliceOwnedPresences == 0 && len(gc.guild.Presences) >= deferSliceThreshold && len(gc.pendingPresences) < maxPendingSlicePatches {
		slot := entry.slot
		if slot >= 0 && slot < len(gc.guild.Presences) && gc.guild.Presences[slot] != nil && gc.guild.Presences[slot].User != nil && gc.guild.Presences[slot].User.ID == id {
			if gc.pendingPresences == nil {
				gc.pendingPresences = make([]presencePatch, 0, maxPendingSlicePatches)
			}
			gc.pendingPresences = append(gc.pendingPresences, presencePatch{slot: slot, presence: merged})
			pLen := len(gc.pendingPresences)
			gc.pendingPresencesView = &presencesSliceView{
				base:    gc.guild.Presences,
				patches: gc.pendingPresences[:pLen:pLen],
			}
			gc.presences[id] = presenceEntry{presence: merged, slot: slot}
			gc.markDirtyLocked(s)
			return nil
		}
	}

	presences := gc.guild.Presences
	if len(gc.pendingPresences) > 0 || !gc.replacesInPlaceLocked(s, sliceOwnedPresences) {
		presences = gc.ensurePresencesWritableLocked(s, len(gc.guild.Presences))
	}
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
		gc.rebuildPresences(presences)
	}
	return nil
}

func (gc *guildCache) addMembersChunkLocked(s *State, guildID string, chunk []*Member) error {
	if gc.opDepth == 0 {
		gc.observeExposureLocked(s)
	}
	if !gc.ensureMembersIndexLocked() {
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
		if _, ok := gc.getMemberLocked(m.User.ID); ok {
			hasExisting = true
		} else {
			newCount++
		}
	}
	needed := len(g.Members) + newCount
	if hasExisting || len(gc.pendingMembers) > 0 {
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
	if hasExisting || len(gc.pendingPresences) > 0 {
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
	if gc.permSnap.Load() != nil {
		gc.permSnap.Store(nil)
	}
	if gc.permView.Load() != nil {
		gc.permView.Store(nil)
	}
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
	if gc.permSnap.Load() != nil {
		gc.permSnap.Store(nil)
	}
	if gc.permView.Load() != nil {
		gc.permView.Store(nil)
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
			gc.voiceStates = nil
			gc.voiceStatesHasDuplicates = false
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
			channels := gc.guild.Channels
			if !gc.replacesInPlaceLocked(s, sliceOwnedChannels) {
				channels = gc.ensureChannelsWritableLocked(s)
			}
			channels[i] = newChannel
			return true
		}
	}
	// Check the thread slot hint before scanning Channels when oldChannel shares
	// the same ID (the normal case) so thread updates stay O(1).
	tSlots := gc.ensureThreadSlots()
	if oldChannel == nil || oldChannel.ID == newChannel.ID {
		if i, ok := tSlots[newChannel.ID]; ok && i >= 0 && i < len(gc.guild.Threads) {
			th := gc.guild.Threads[i]
			if th == oldChannel || (th != nil && th.ID == newChannel.ID) {
				threads := gc.guild.Threads
				if !gc.replacesInPlaceLocked(s, sliceOwnedThreads) {
					threads = gc.ensureThreadsWritableLocked(s)
				}
				threads[i] = newChannel
				return true
			}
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
