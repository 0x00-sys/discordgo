package discordgo

// EventHandler is an interface for Discord events.
type EventHandler interface {
	// Type returns the type of event this handler belongs to.
	Type() string

	// Handle is called whenever an event of Type() happens.
	// It is the receivers responsibility to type assert that the interface
	// is the expected struct.
	Handle(*Session, interface{})
}

// EventInterfaceProvider is an interface for providing empty interfaces for
// Discord events.
type EventInterfaceProvider interface {
	// Type is the type of event this handler belongs to.
	Type() string

	// New returns a new instance of the struct this event handler handles.
	// This is called once per event.
	// The struct is provided to all handlers of the same Type().
	New() interface{}
}

// interfaceEventType is the event handler type for interface{} events.
const interfaceEventType = "__INTERFACE__"

// interfaceEventHandler is an event handler for interface{} events.
type interfaceEventHandler func(*Session, interface{})

// Type returns the event type for interface{} events.
func (eh interfaceEventHandler) Type() string {
	return interfaceEventType
}

// Handle is the handler for an interface{} event.
func (eh interfaceEventHandler) Handle(s *Session, i interface{}) {
	eh(s, i)
}

var registeredInterfaceProviders = map[string]EventInterfaceProvider{}

// registerInterfaceProvider registers a provider so that DiscordGo can
// access it's New() method.
func registerInterfaceProvider(eh EventInterfaceProvider) {
	if _, ok := registeredInterfaceProviders[eh.Type()]; ok {
		return
		// XXX:
		// if we should error here, we need to do something with it.
		// fmt.Errorf("event %s already registered", eh.Type())
	}
	registeredInterfaceProviders[eh.Type()] = eh
	return
}

// eventHandlerInstance is a wrapper around an event handler, as functions
// cannot be compared directly.
type eventHandlerInstance struct {
	eventHandler EventHandler
}

// addEventHandler adds an event handler that will be fired anytime
// the Discord WSAPI matching eventHandler.Type() fires.
func (s *Session) addEventHandler(eventHandler EventHandler) func() {
	s.handlersMu.Lock()
	defer s.handlersMu.Unlock()

	if s.handlers == nil {
		s.handlers = map[string][]*eventHandlerInstance{}
	}

	ehi := &eventHandlerInstance{eventHandler}
	// Published slices are never modified, so dispatch can use them without
	// copying. Force append to copy instead of writing into spare capacity.
	current := s.handlers[eventHandler.Type()]
	s.handlers[eventHandler.Type()] = append(current[:len(current):len(current)], ehi)

	return func() {
		s.removeEventHandlerInstance(eventHandler.Type(), ehi)
	}
}

// addEventHandler adds an event handler that will be fired the next time
// the Discord WSAPI matching eventHandler.Type() fires.
func (s *Session) addEventHandlerOnce(eventHandler EventHandler) func() {
	s.handlersMu.Lock()
	defer s.handlersMu.Unlock()

	if s.onceHandlers == nil {
		s.onceHandlers = map[string][]*eventHandlerInstance{}
	}

	ehi := &eventHandlerInstance{eventHandler}
	s.onceHandlers[eventHandler.Type()] = append(s.onceHandlers[eventHandler.Type()], ehi)

	return func() {
		s.removeEventHandlerInstance(eventHandler.Type(), ehi)
	}
}

// AddHandler allows you to add an event handler that will be fired anytime
// the Discord WSAPI event that matches the function fires.
// The first parameter is a *Session, and the second parameter is a pointer
// to a struct corresponding to the event for which you want to listen.
//
// eg:
//
//	Session.AddHandler(func(s *discordgo.Session, m *discordgo.MessageCreate) {
//	})
//
// or:
//
//	Session.AddHandler(func(s *discordgo.Session, m *discordgo.PresenceUpdate) {
//	})
//
// List of events can be found at this page, with corresponding names in the
// library for each event: https://discord.com/developers/docs/topics/gateway#event-names
// There are also synthetic events fired by the library internally which are
// available for handling, like Connect, Disconnect, and RateLimit.
// events.go contains all of the Discord WSAPI and synthetic events that can be handled.
//
// The return value of this method is a function, that when called will remove the
// event handler.
func (s *Session) AddHandler(handler interface{}) func() {
	eh := handlerForInterface(handler)

	if eh == nil {
		s.log(LogError, "Invalid handler type, handler will never be called")
		return func() {}
	}

	return s.addEventHandler(eh)
}

// AddHandlerOnce allows you to add an event handler that will be fired the next time
// the Discord WSAPI event that matches the function fires.
// See AddHandler for more details.
func (s *Session) AddHandlerOnce(handler interface{}) func() {
	eh := handlerForInterface(handler)

	if eh == nil {
		s.log(LogError, "Invalid handler type, handler will never be called")
		return func() {}
	}

	return s.addEventHandlerOnce(eh)
}

// removeEventHandler instance removes an event handler instance.
func (s *Session) removeEventHandlerInstance(t string, ehi *eventHandlerInstance) {
	s.handlersMu.Lock()
	defer s.handlersMu.Unlock()

	handlers := s.handlers[t]
	for i := range handlers {
		if handlers[i] == ehi {
			if len(handlers) == 1 {
				delete(s.handlers, t)
			} else {
				replacement := make([]*eventHandlerInstance, 0, len(handlers)-1)
				replacement = append(replacement, handlers[:i]...)
				s.handlers[t] = append(replacement, handlers[i+1:]...)
			}
			break
		}
	}

	onceHandlers := s.onceHandlers[t]
	for i := range onceHandlers {
		if onceHandlers[i] == ehi {
			copy(onceHandlers[i:], onceHandlers[i+1:])
			onceHandlers[len(onceHandlers)-1] = nil
			onceHandlers = onceHandlers[:len(onceHandlers)-1]
			if len(onceHandlers) == 0 {
				delete(s.onceHandlers, t)
			} else {
				s.onceHandlers[t] = onceHandlers
			}
			break
		}
	}
}

// Handles calling permanent and once handlers for an event type.
func (s *Session) handle(t string, i interface{}) {
	handlers, onceHandlers := s.eventHandlers(t)
	s.callEventHandlers(handlers, onceHandlers, i)
}

func (s *Session) callEventHandlers(handlers, onceHandlers []*eventHandlerInstance, i interface{}) {
	for _, eh := range handlers {
		if s.SyncEvents {
			s.callEventHandler(eh, i)
		} else {
			go s.callEventHandler(eh, i)
		}
	}

	for _, eh := range onceHandlers {
		if s.SyncEvents {
			s.callEventHandler(eh, i)
		} else {
			go s.callEventHandler(eh, i)
		}
	}
}

func (s *Session) callEventHandler(eh *eventHandlerInstance, i interface{}) {
	defer func() {
		if err := recover(); err != nil {
			s.log(LogError, "panic in %s handler, %v", eh.eventHandler.Type(), err)
		}
	}()

	eh.eventHandler.Handle(s, i)
}

// eventHandlers returns the handlers for t and takes its once handlers. The
// handlers slice is shared with s.handlers and must not be modified; add and
// remove replace published slices instead of changing them. The once
// handlers are removed from the map, so each one is returned to exactly one
// caller.
func (s *Session) eventHandlers(t string) (handlers, onceHandlers []*eventHandlerInstance) {
	s.handlersMu.RLock()
	handlers = s.handlers[t]
	hasOnce := len(s.onceHandlers[t]) > 0
	s.handlersMu.RUnlock()
	if !hasOnce {
		return handlers, nil
	}

	s.handlersMu.Lock()
	defer s.handlersMu.Unlock()
	handlers = s.handlers[t]
	onceHandlers = s.onceHandlers[t]
	delete(s.onceHandlers, t)
	return handlers, onceHandlers
}

// Handles an event type by calling internal methods, firing handlers and firing the
// interface{} event.
func (s *Session) handleEvent(t string, i interface{}) {
	// All events are dispatched internally first.
	s.onInterface(i)

	// Then they are dispatched to anyone handling interface{} events.
	s.handle(interfaceEventType, i)

	// Finally they are dispatched to any typed handlers.
	s.handle(t, i)
}

// setGuildIds will set the GuildID on all the members of a guild.
// This is done as event data does not have it set.
func setGuildIds(g *Guild) {
	if g == nil {
		return
	}

	for _, c := range g.Channels {
		if c == nil {
			continue
		}
		c.GuildID = g.ID
	}

	for _, t := range g.Threads {
		if t == nil {
			continue
		}
		t.GuildID = g.ID
	}

	for _, m := range g.Members {
		if m == nil {
			continue
		}
		m.GuildID = g.ID
	}

	for _, vs := range g.VoiceStates {
		setVoiceStateGuildID(vs, g.ID)
	}
}

// Reuse strings already owned by this GUILD_CREATE before state and handlers
// see it. A thread's parent can be a regular channel rather than a category.
func reuseGuildIDs(g *Guild) {
	if g == nil || (len(g.Channels) == 0 && len(g.Members) == 0) {
		return
	}
	roles := make(map[string]string, len(g.Roles))
	for _, r := range g.Roles {
		if r != nil {
			roles[r.ID] = r.ID
		}
	}
	reuseMemberRoleIDs(g.Members, roles)
	parents := make(map[string]string, len(g.Channels))
	for _, c := range g.Channels {
		if c != nil {
			parents[c.ID] = c.ID
		}
	}
	for _, channels := range [][]*Channel{g.Channels, g.Threads} {
		for _, c := range channels {
			if c == nil {
				continue
			}
			if id, ok := parents[c.ParentID]; ok {
				c.ParentID = id
			}
			for _, ow := range c.PermissionOverwrites {
				if ow != nil && ow.Type == PermissionOverwriteTypeRole {
					if id, ok := roles[ow.ID]; ok {
						ow.ID = id
					}
				}
			}
		}
	}
}

// reuseMemberRoleIDs makes members with the same role share one copy of its ID.
// ids holds the known copies and gains the ones it did not have.
func reuseMemberRoleIDs(members []*Member, ids map[string]string) {
	for _, m := range members {
		if m == nil {
			continue
		}
		for i, id := range m.Roles {
			if known, ok := ids[id]; ok {
				m.Roles[i] = known
			} else {
				ids[id] = id
			}
		}
	}
}

func setVoiceStateGuildID(state *VoiceState, guildID string) {
	if state == nil {
		return
	}
	state.GuildID = guildID
	if state.Member != nil {
		state.Member.GuildID = guildID
	}
}

// onInterface handles all internal events and routes them to the appropriate internal handler.
func (s *Session) onInterface(i interface{}) {
	if r, ok := i.(*Ready); ok && r != nil {
		s.Lock()
		s.onReadyLocked(r)
		s.Unlock()
	}
	if update, ok := i.(*VoiceServerUpdate); ok {
		s.RLock()
		wsConn := s.wsConn
		s.queueVoiceServerUpdate(wsConn, update)
		s.RUnlock()
	}
	if update, ok := i.(*VoiceStateUpdate); ok {
		s.callEventHandler(&eventHandlerInstance{voiceStateUpdateEventHandler((*Session).onVoiceStateUpdate)}, update)
	}
	if err := s.onInterfaceData(i); err != nil {
		s.log(LogDebug, "error dispatching internal event, %s", err)
	}
}

// onInterfaceData updates cached event data.
// The caller applies session and voice connection fields separately.
func (s *Session) onInterfaceData(i interface{}) error {
	switch t := i.(type) {
	case *Ready:
		if t == nil {
			break
		}
		for _, g := range t.Guilds {
			setGuildIds(g)
		}
	case *GuildCreate:
		if t != nil {
			setGuildIds(t.Guild)
			reuseGuildIDs(t.Guild)
		}
	case *GuildUpdate:
		if t != nil {
			setGuildIds(t.Guild)
		}
	case *GuildMembersChunk:
		if t != nil {
			for _, member := range t.Members {
				if member != nil {
					member.GuildID = t.GuildID
				}
			}
			reuseMemberRoleIDs(t.Members, make(map[string]string))
		}
	case *VoiceStateUpdate:
		if t != nil && t.VoiceState != nil {
			setVoiceStateGuildID(t.VoiceState, t.GuildID)
		}
	case *MessageReactionAdd:
		if t != nil && t.MessageReaction != nil && t.Member != nil {
			t.Member.GuildID = t.GuildID
		}
	case *ThreadMembersUpdate:
		if t != nil {
			for _, added := range t.AddedMembers {
				if added.Member != nil {
					added.Member.GuildID = t.GuildID
				}
			}
		}
	}
	return s.State.OnInterface(s, i)
}

// onReadyLocked handles the ready event with the session lock held.
func (s *Session) onReadyLocked(r *Ready) {

	// Store the SessionID within the Session struct.
	s.sessionID = r.SessionID

	// Store the ResumeGatewayURL within the Session struct.
	s.resumeGatewayURL = r.ResumeGatewayURL
}
