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
	// after is the chat's closes pending when it was decided (nil if
	// none): its OpenChat waits for them, so Hermes gets the chat's opens
	// and closes in the order they were decided.
	after chan struct{}
	// dropped is the close decided for it by dropLocked while it opened
	// (runOpen closes it once its OpenChat returns), nil if none.
	dropped func()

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
	// closing are the chats whose decided closes are still on their way
	// (CloseChat, then settling what they show), by session id.
	closing map[string]*pendingClose
}

// pendingClose counts a chat's closes on their way; done is closed when
// the last one finished.
type pendingClose struct {
	n    int
	done chan struct{}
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
		ac = &agentChats{open: map[string]*openChat{}, viewed: map[string]bool{}, readOnly: map[string]bool{}, closing: map[string]*pendingClose{}}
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
		victim = ac.victim()
		if victim == "" {
			to := []*session{requester}
			if requester == nil {
				to = c.viewersLocked(agentID, sid)
			}
			return func() { c.s.tellClosed(to, agentID, sid, protocol.ChatLimit) }, nil, errChatLimit
		}
		stopTimer(ac.open[victim])
		delete(ac.open, victim)
	}
	var victimClosed func()
	if victim != "" {
		victimClosed = c.closingLocked(agentID, victim)
	}
	now := c.clock.Now()
	st = &openChat{opening: true, done: make(chan struct{}), lastViewed: now}
	if pc := ac.closing[sid]; pc != nil {
		st.after = pc.done
	}
	if !ac.viewed[sid] {
		st.leftAt = now
	}
	ac.open[sid] = st
	a := c.s.agents[agentID]
	return func() {
		if !c.s.spawn(func() { c.s.runOpen(a, sid, st, victim, victimClosed) }) {
			c.abandonOpen(st, victimClosed)
		}
	}, st, nil
}

// abandonOpen settles an open decided after Run stopped, which never runs:
// it fails (the server is stopping), and the close of its victim, if any,
// says it finished.
func (c *chatSubs) abandonOpen(st *openChat, victimClosed func()) {
	if victimClosed != nil {
		victimClosed()
	}
	c.mu.Lock()
	st.opening, st.err = false, context.Canceled
	close(st.done)
	c.mu.Unlock()
}

// runOpen closes victim (if any; victimClosed says it finished), waits for
// the chat's own closes decided before, then opens chat sid, and records
// the outcome: a chat Hermes would not open is dropped and its viewers are
// told (chatClosed{unreachable}); an opened one is reconciled with its
// transcript, and starts its grace period if no visible socket views it.
func (s *Server) runOpen(a *agent, sid string, st *openChat, victim string, victimClosed func()) {
	if victim != "" {
		s.closeChat(a, victim, victimClosed)
	}
	ctx, cancel := context.WithTimeout(s.ctx, openChatTimeout)
	err := ctx.Err()
	if st.after != nil {
		select {
		case <-st.after:
		case <-ctx.Done():
			err = ctx.Err()
		}
	}
	if err == nil {
		err = a.port.OpenChat(ctx, sid)
	}
	cancel()
	c := s.chats
	c.mu.Lock()
	ac := c.agent(a.id)
	st.opening, st.err = false, err
	current := ac.open[sid] == st
	var viewers []*session
	// The close dropLocked decided, if any: a chat that left the set while
	// it opened (not current) always has one, as only dropLocked removes
	// an opening chat.
	closed := st.dropped
	switch {
	case err != nil && current:
		delete(ac.open, sid)
		stopTimer(st)
		viewers = c.viewersLocked(a.id, sid)
		closed = c.closingLocked(a.id, sid)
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
		s.closeChat(a, sid, closed) // it may open still, after its deadline
		s.tellClosed(viewers, a.id, sid, protocol.ChatUnreachable)
	case !current:
		s.closeChat(a, sid, closed) // closed while it opened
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
	if st != nil {
		// In the same hold as the decision: it can't be evicted before
		// the send is submitted.
		st.ownTurn = true
	}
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
	closed := c.closingLocked(agentID, sid)
	c.mu.Unlock()
	c.s.closeChatLater(c.s.agents[agentID], sid, closed)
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
	closed := c.closingLocked(agentID, sid)
	c.mu.Unlock()
	c.s.closeChatLater(c.s.agents[agentID], sid, closed)
}

// closingLocked records a decided close of chat sid; the returned func says
// it finished. An open decided meanwhile waits for it (openChat.after).
// Callers hold mu; the func takes it.
func (c *chatSubs) closingLocked(agentID, sid string) func() {
	ac := c.agent(agentID)
	pc := ac.closing[sid]
	if pc == nil {
		pc = &pendingClose{done: make(chan struct{})}
		ac.closing[sid] = pc
	}
	pc.n++
	var once sync.Once
	return func() {
		once.Do(func() {
			c.mu.Lock()
			defer c.mu.Unlock()
			if pc.n--; pc.n == 0 {
				close(pc.done)
				if ac.closing[sid] == pc {
					delete(ac.closing, sid)
				}
			}
		})
	}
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
	if st.opening {
		st.dropped = c.closingLocked(agentID, sid)
	}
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

// noteCreated remembers that chat sid, made by Hermelien, is writable.
func (c *chatSubs) noteCreated(agentID, sid string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.agent(agentID).readOnly[sid] = false
}

// full reports whether another chat of agentID would be refused now
// (openLocked's errChatLimit): maxOpenChats are open and none may be closed.
func (c *chatSubs) full(agentID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	ac := c.agent(agentID)
	return len(ac.open) >= maxOpenChats && ac.victim() == ""
}

// victim is the open chat to close to make room for another: the least
// recently viewed one that no visible socket views, opening or running no
// turn sent from Hermelien; "" if none. Callers hold mu.
func (ac *agentChats) victim() string {
	victim := ""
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
	return victim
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
// to answer"), its status goes idle and its streaming text is forgotten.
// closed (from closingLocked) is called when it is done.
func (s *Server) closeChat(a *agent, sid string, closed func()) {
	defer closed()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(s.ctx), closeChatTimeout)
	err := a.port.CloseChat(ctx, sid)
	cancel()
	if err != nil && s.ctx.Err() == nil {
		s.log.Warn("closing a chat failed", "agent", a.id, "err", err)
	}
	s.settleClosed(a, sid)
}

// closeChatLater runs closeChat in the background; once Run stopped, it
// only says the close finished.
func (s *Server) closeChatLater(a *agent, sid string, closed func()) {
	if !s.spawn(func() { s.closeChat(a, sid, closed) }) {
		closed()
	}
}

// settleClosed journals what closing chat sid settles (see
// translate.Translator.CloseChat), and drops its streaming text from the
// hub (a client syncing later is not sent it again).
func (s *Server) settleClosed(a *agent, sid string) {
	s.hub.dropStreaming(a.id, sid)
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
	var closed func()
	if ok {
		closed = s.chats.closingLocked(a.id, sid)
	}
	s.chats.mu.Unlock()
	if !ok {
		return
	}
	s.settleClosed(a, sid)
	closed()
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
