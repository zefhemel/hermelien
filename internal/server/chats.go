package server

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"hermelien/internal/hermes"
	"hermelien/internal/protocol"
	"hermelien/internal/translate"
)

// Open chats: the chats of an agent besides its Bot Chat that the server
// holds a subscription to (hermes.Agent.OpenChat), so they are translated
// and journaled like the Bot Chat. They follow what devices show: a chat
// some visible socket views (view frame) is opened; one no visible socket
// views any more is closed after a grace period, longer while a turn sent
// from Hermelien runs in it. At most maxOpenChats are open per agent.

const (
	// maxOpenChats is how many chats per agent are open besides the Bot Chat.
	maxOpenChats = 3
	// chatGrace is how long a chat stays open after the last visible socket
	// stopped viewing it; chatGraceCap how long at most while a turn sent
	// from Hermelien runs in it (from when it stopped being viewed).
	chatGrace    = 2 * time.Minute
	chatGraceCap = 15 * time.Minute
	// sessionsChangedEvery throttles sessionsChanged frames, per agent.
	sessionsChangedEvery = 5 * time.Second

	openChatTimeout  = time.Minute
	closeChatTimeout = 30 * time.Second
	lookupTimeout    = 30 * time.Second
)

// errChatLimit: a chat could not be opened because maxOpenChats are open
// and none of them may be closed.
var errChatLimit = errors.New("too many open chats")

// clock is time for the subscription set (injected in tests).
type clock interface {
	Now() time.Time
	AfterFunc(d time.Duration, f func()) stopper
}

type stopper interface{ Stop() bool }

type realClock struct{}

func (realClock) Now() time.Time                              { return time.Now() }
func (realClock) AfterFunc(d time.Duration, f func()) stopper { return time.AfterFunc(d, f) }

// chatRef names a chat: an agent and a session id ("" the Bot Chat).
type chatRef struct{ agentID, sid string }

// openChat is the server's state of an open (or opening) chat.
type openChat struct {
	opening bool          // its OpenChat runs
	done    chan struct{} // closed when the OpenChat returned
	err     error         // what it returned (read after done)

	lastViewed time.Time // when a visible socket last viewed it
	leftAt     time.Time // when it stopped being viewed (zero while viewed)
	ownTurn    bool      // a turn sent from Hermelien runs in it
	timer      stopper   // its grace timer, nil if none
}

// agentChats is one agent's open chats and what its devices view.
type agentChats struct {
	open   map[string]*openChat // by session id
	viewed map[string]bool      // the chats some visible socket views
	// readOnly is each listed chat's verdict (messaging lane), by session id.
	readOnly map[string]bool
	// changed is the pending (throttled) sessionsChanged frame, nil if none.
	changed stopper
}

// chatSubs is the subscription set: which chats each socket views, and
// each agent's open chats. Its mutex is never held while an agent's or the
// hub's is taken, nor during Hermes calls.
type chatSubs struct {
	s     *Server
	clock clock

	mu      sync.Mutex
	views   map[*session]chatRef
	visible map[*session]bool
	agents  map[string]*agentChats
}

func newChatSubs(s *Server) *chatSubs {
	return &chatSubs{s: s, clock: realClock{}, views: map[*session]chatRef{}, visible: map[*session]bool{}, agents: map[string]*agentChats{}}
}

// agent is agentID's state (made on first use); callers hold mu.
func (c *chatSubs) agent(agentID string) *agentChats {
	ac := c.agents[agentID]
	if ac == nil {
		ac = &agentChats{open: map[string]*openChat{}, viewed: map[string]bool{}, readOnly: map[string]bool{}}
		c.agents[agentID] = ac
	}
	return ac
}

// chatID is the session id a client frame names for agent a, "" for the
// Bot Chat (named by its own id too).
func (s *Server) chatID(a *agent, sid string) string {
	if sid != "" && sid == a.port.BotChatID() {
		return ""
	}
	return sid
}

// view records the chat sess shows (a view frame).
func (c *chatSubs) view(sess *session, agentID, sid string) {
	a := c.s.agents[agentID]
	if a == nil {
		return
	}
	sid = c.s.chatID(a, sid)
	c.mu.Lock()
	old, had := c.views[sess]
	c.views[sess] = chatRef{agentID, sid}
	var acts []func()
	if had && old.agentID != agentID {
		acts = c.resyncLocked(old.agentID)
	}
	acts = append(acts, c.resyncLocked(agentID)...)
	c.mu.Unlock()
	run(acts)
}

// visibility records whether sess's page is visible: a hidden socket views
// nothing.
func (c *chatSubs) visibility(sess *session, visible bool) {
	c.mu.Lock()
	c.visible[sess] = visible
	var acts []func()
	if ref, ok := c.views[sess]; ok {
		acts = c.resyncLocked(ref.agentID)
	}
	c.mu.Unlock()
	run(acts)
}

// gone forgets a closed socket.
func (c *chatSubs) gone(sess *session) {
	c.mu.Lock()
	ref, ok := c.views[sess]
	delete(c.views, sess)
	delete(c.visible, sess)
	var acts []func()
	if ok {
		acts = c.resyncLocked(ref.agentID)
	}
	c.mu.Unlock()
	run(acts)
}

func run(acts []func()) {
	for _, act := range acts {
		act()
	}
}

// resyncLocked brings agentID's viewed set up to date with the sockets: a
// chat that enters it is opened (if it isn't), one that leaves it starts
// its grace period. It returns what to do once mu is released. Callers
// hold mu.
func (c *chatSubs) resyncLocked(agentID string) []func() {
	ac := c.agent(agentID)
	now := c.clock.Now()
	viewed := map[string]bool{}
	for sess, ref := range c.views {
		if ref.agentID == agentID && ref.sid != "" && c.visible[sess] {
			viewed[ref.sid] = true
		}
	}
	var acts []func()
	for _, sid := range sortedKeys(viewed) {
		if st := ac.open[sid]; st != nil {
			st.lastViewed, st.leftAt = now, time.Time{}
			stopTimer(st)
		} else if !ac.viewed[sid] {
			if act, _, _ := c.openLocked(agentID, sid, nil); act != nil {
				acts = append(acts, act)
			}
		}
	}
	for sid := range ac.viewed {
		if st := ac.open[sid]; st != nil && !viewed[sid] {
			st.lastViewed, st.leftAt = now, now
			c.armLocked(agentID, sid, st, chatGrace)
		}
	}
	ac.viewed = viewed
	return acts
}

// openLocked starts opening chat sid of agentID, unless it is open or
// opening. When maxOpenChats are open, the least recently viewed one that
// no visible socket views and runs no turn sent from Hermelien is closed
// first; without one, it is refused (errChatLimit) and the refusal is told
// to requester (nil: the chat's viewers) by chatClosed{limit}. act (nil if
// none) does it once mu is released. Callers hold mu.
func (c *chatSubs) openLocked(agentID, sid string, requester *session) (act func(), st *openChat, err error) {
	ac := c.agent(agentID)
	if st := ac.open[sid]; st != nil {
		return nil, st, nil
	}
	victim := ""
	if len(ac.open) >= maxOpenChats {
		var best *openChat
		for _, id := range sortedKeys(ac.open) {
			o := ac.open[id]
			if o.opening || o.ownTurn || ac.viewed[id] {
				continue
			}
			if best == nil || o.lastViewed.Before(best.lastViewed) {
				victim, best = id, o
			}
		}
		if victim == "" {
			to := []*session{requester}
			if requester == nil {
				to = c.viewersLocked(agentID, sid)
			}
			return func() { c.s.tellClosed(to, agentID, sid, protocol.ChatLimit) }, nil, errChatLimit
		}
		stopTimer(best)
		delete(ac.open, victim)
	}
	now := c.clock.Now()
	st = &openChat{opening: true, done: make(chan struct{}), lastViewed: now}
	if !ac.viewed[sid] {
		st.leftAt = now
	}
	ac.open[sid] = st
	a := c.s.agents[agentID]
	return func() {
		c.s.wg.Add(1)
		go func() {
			defer c.s.wg.Done()
			c.s.runOpen(a, sid, st, victim)
		}()
	}, st, nil
}

// runOpen closes victim (if any), then opens chat sid, and records the
// outcome: a chat Hermes would not open is dropped and its viewers are told
// (chatClosed{unreachable}); an opened one is reconciled with its
// transcript, and starts its grace period if no visible socket views it.
func (s *Server) runOpen(a *agent, sid string, st *openChat, victim string) {
	if victim != "" {
		s.closeChat(a, victim)
	}
	ctx, cancel := context.WithTimeout(s.ctx, openChatTimeout)
	err := a.port.OpenChat(ctx, sid)
	cancel()
	c := s.chats
	c.mu.Lock()
	ac := c.agent(a.id)
	st.opening, st.err = false, err
	current := ac.open[sid] == st
	var viewers []*session
	switch {
	case err != nil && current:
		delete(ac.open, sid)
		stopTimer(st)
		viewers = c.viewersLocked(a.id, sid)
	case err == nil && current && !ac.viewed[sid]:
		if st.leftAt.IsZero() {
			st.leftAt = c.clock.Now()
		}
		c.armLocked(a.id, sid, st, chatGrace)
	}
	close(st.done)
	c.mu.Unlock()
	switch {
	case err != nil:
		if s.ctx.Err() == nil {
			s.log.Warn("opening a chat failed", "agent", a.id, "err", err)
		}
		s.closeChat(a, sid) // it may open still, after its deadline
		s.tellClosed(viewers, a.id, sid, protocol.ChatUnreachable)
	case !current:
		s.closeChat(a, sid) // closed while it opened
	default:
		s.reconcileLater(a, sid, gapAt(a, sid, nil))
	}
}

// ensureOpen opens chat sid of agent a (a send into it) unless it is open,
// and waits for it (bounded by ctx). A refusal (errChatLimit) is told to
// requester.
func (s *Server) ensureOpen(ctx context.Context, a *agent, sid string, requester *session) error {
	c := s.chats
	c.mu.Lock()
	act, st, err := c.openLocked(a.id, sid, requester)
	c.mu.Unlock()
	if act != nil {
		act()
	}
	if err != nil {
		return err
	}
	select {
	case <-st.done:
		return st.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// armLocked (re)starts chat sid's grace timer to fire after d. Callers
// hold mu.
func (c *chatSubs) armLocked(agentID, sid string, st *openChat, d time.Duration) {
	stopTimer(st)
	st.timer = c.clock.AfterFunc(d, func() { c.expire(agentID, sid, st) })
}

func stopTimer(st *openChat) {
	if st.timer != nil {
		st.timer.Stop()
		st.timer = nil
	}
}

// expire ends chat sid's grace period: it is closed, unless a visible
// socket views it again, it is still opening, or a turn sent from
// Hermelien runs in it (then it waits for the turn, up to chatGraceCap
// after it stopped being viewed).
func (c *chatSubs) expire(agentID, sid string, st *openChat) {
	c.mu.Lock()
	ac := c.agent(agentID)
	if ac.open[sid] != st || ac.viewed[sid] {
		c.mu.Unlock()
		return
	}
	now := c.clock.Now()
	if st.opening {
		c.armLocked(agentID, sid, st, chatGrace)
		c.mu.Unlock()
		return
	}
	if capAt := st.leftAt.Add(chatGraceCap); st.ownTurn && now.Before(capAt) {
		c.armLocked(agentID, sid, st, min(chatGrace, capAt.Sub(now)))
		c.mu.Unlock()
		return
	}
	stopTimer(st)
	delete(ac.open, sid)
	c.mu.Unlock()
	c.s.closeChatLater(c.s.agents[agentID], sid)
}

// ownTurn records that a turn sent from Hermelien runs in chat sid.
func (c *chatSubs) ownTurn(agentID, sid string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if st := c.agent(agentID).open[sid]; st != nil {
		st.ownTurn = true
	}
}

// turnIdle records that chat sid went idle: a turn sent from Hermelien
// ended. A chat past its grace period then closes.
func (c *chatSubs) turnIdle(agentID, sid string) {
	c.mu.Lock()
	ac := c.agent(agentID)
	st := ac.open[sid]
	if st == nil || !st.ownTurn {
		c.mu.Unlock()
		return
	}
	st.ownTurn = false
	if ac.viewed[sid] || st.opening || st.leftAt.IsZero() || c.clock.Now().Before(st.leftAt.Add(chatGrace)) {
		c.mu.Unlock()
		return
	}
	stopTimer(st)
	delete(ac.open, sid)
	c.mu.Unlock()
	c.s.closeChatLater(c.s.agents[agentID], sid)
}

// isOpen reports whether chat sid of agentID is open or opening.
func (c *chatSubs) isOpen(agentID, sid string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.agent(agentID).open[sid] != nil
}

// openChats lists agentID's open chats (not those still opening), sorted.
func (c *chatSubs) openChats(agentID string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for sid, st := range c.agent(agentID).open {
		if !st.opening {
			out = append(out, sid)
		}
	}
	slices.Sort(out)
	return out
}

// dropLocked forgets open chat sid (closed by Hermes or by an archive) and
// returns its viewers, or reports false if it wasn't open. Callers hold mu.
func (c *chatSubs) dropLocked(agentID, sid string) ([]*session, bool) {
	ac := c.agent(agentID)
	st := ac.open[sid]
	if st == nil {
		return nil, false
	}
	stopTimer(st)
	delete(ac.open, sid)
	return c.viewersLocked(agentID, sid), true
}

// viewersLocked lists the sockets that view chat sid of agentID (visible
// or not). Callers hold mu.
func (c *chatSubs) viewersLocked(agentID, sid string) []*session {
	var out []*session
	for sess, ref := range c.views {
		if ref == (chatRef{agentID, sid}) {
			out = append(out, sess)
		}
	}
	return out
}

// sessionsChanged sends sessionsChanged{agentID} to the clients that speak
// about chats, at most once per sessionsChangedEvery: changes within that
// time after the first are sent together at its end.
func (c *chatSubs) sessionsChanged(agentID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ac := c.agent(agentID)
	if ac.changed != nil {
		return
	}
	ac.changed = c.clock.AfterFunc(sessionsChangedEvery, func() {
		c.mu.Lock()
		ac.changed = nil
		c.mu.Unlock()
		c.s.hub.toChats(protocol.SessionsChangedFrame{AgentID: agentID})
	})
}

// noteSessions remembers the read-only verdicts of listed chats.
func (c *chatSubs) noteSessions(agentID string, sessions []hermes.SessionSummary) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ac := c.agent(agentID)
	for _, sum := range sessions {
		if !sum.Home {
			ac.readOnly[sum.ID] = sum.ReadOnly
		}
	}
}

// readOnly is chat sid's verdict (a messaging lane), and false if it was
// never listed.
func (c *chatSubs) readOnly(agentID, sid string) (readOnly, known bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	readOnly, known = c.agent(agentID).readOnly[sid]
	return readOnly, known
}

// lookupReadOnly asks Hermes whether chat sid is a messaging lane: the
// sessions list filtered by its id, then the first page. A chat neither
// lists is taken as read-only (fail closed).
func (s *Server) lookupReadOnly(ctx context.Context, a *agent, sid string) (bool, error) {
	for _, q := range []hermes.SessionQuery{{Query: sid}, {}} {
		page, err := a.port.Sessions(ctx, q)
		if err != nil {
			return true, err
		}
		s.chats.noteSessions(a.id, page.Sessions)
		if readOnly, known := s.chats.readOnly(a.id, sid); known {
			return readOnly, nil
		}
	}
	return true, nil
}

// closeChat ends the subscription to chat sid (already dropped from the
// set) and settles what it shows: its open prompts expire ("Open this chat
// to answer") and its status goes idle.
func (s *Server) closeChat(a *agent, sid string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(s.ctx), closeChatTimeout)
	err := a.port.CloseChat(ctx, sid)
	cancel()
	if err != nil && s.ctx.Err() == nil {
		s.log.Warn("closing a chat failed", "agent", a.id, "err", err)
	}
	s.settleClosed(a, sid)
}

// closeChatLater runs closeChat in the background.
func (s *Server) closeChatLater(a *agent, sid string) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.closeChat(a, sid)
	}()
}

// settleClosed journals what closing chat sid settles (see
// translate.Translator.CloseChat).
func (s *Server) settleClosed(a *agent, sid string) {
	if a.tr(sid) == nil {
		return
	}
	a.commit(s, sid, func(tr *translate.Translator) []protocol.Event { return tr.CloseChat() })
}

// chatClosedByAgent follows a close the Agent made itself (hermes
// ChatClosed: its resume failed on a reconnect, or it was archived
// elsewhere): the chat leaves the set, what it shows is settled and its
// viewers are told.
func (s *Server) chatClosedByAgent(a *agent, sid string, reason protocol.ChatClosedReason) {
	s.chats.mu.Lock()
	viewers, ok := s.chats.dropLocked(a.id, sid)
	s.chats.mu.Unlock()
	if !ok {
		return
	}
	s.settleClosed(a, sid)
	s.tellClosed(viewers, a.id, sid, cmp.Or(reason, protocol.ChatUnreachable))
}

// tellClosed sends chatClosed to sockets.
func (s *Server) tellClosed(to []*session, agentID, sid string, reason protocol.ChatClosedReason) {
	for _, sess := range to {
		if sess != nil {
			sess.enqueue(protocol.ChatClosedFrame{AgentID: agentID, SessionID: sid, Reason: reason})
		}
	}
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
