package hermes

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
)

// Open chats: Hermes sessions other than the Bot Chat that the Agent holds a
// subscription to on the same connection (session.resume), so their events
// flow like the Bot Chat's, tagged with their SessionID. The caller decides
// which chats are open and for how long (OpenChat, CloseChat); the Agent
// keeps them open across reconnects, resuming them after the Bot Chat.

// heldChats is how many closed chats' stream positions are kept, so a
// reopen replays what it missed (events.since) instead of starting over.
const heldChats = 64

// ErrChatNotOpen is returned by an action on a chat that is neither the Bot
// Chat nor open; no RPC is sent.
var ErrChatNotOpen = errors.New("hermes: the chat isn't open")

// openChat is one subscribed session's state: the Bot Chat's (sid "") or an
// open chat's.
type openChat struct {
	// sid is the session id, "" for the Bot Chat (its id is link.botChat).
	// It is the SessionID of the chat's events.
	sid string
	// pos and on are only touched by the Run goroutine (stream and setup).
	pos cursor
	// on is the connection an open chat was last resumed on, nil once
	// detached; only a subscription on the current connection is detached.
	on    *Conn
	asked promptMemory

	// Guarded by link.mu.
	revision int64 // last known, for archive (0: unknown)
	running  bool  // its session.info lists pending admissions
}

func newOpenChat(sid string) *openChat {
	return &openChat{sid: sid, pos: newCursor(), asked: newPromptMemory()}
}

// chatOpen is an OpenChat request, served by stream on the Run goroutine.
type chatOpen struct {
	sid  string
	done chan error
}

// chatClose is CloseChat's detach of a chat it closed, queued in
// link.closing and sent by stream on the Run goroutine.
type chatClose struct {
	ch   *openChat
	done chan error
}

// OpenChats lists the open chats' session ids, sorted (the Bot Chat is
// not among them).
func (a *Agent) OpenChats() []string {
	l := a.link
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]string, 0, len(l.open))
	for sid := range l.open {
		out = append(out, sid)
	}
	slices.Sort(out)
	return out
}

// OpenChat subscribes to session sid (session.resume, after events.since
// when an earlier open left a position), so its events arrive on Events
// with SessionID sid, and keeps it open across reconnects until CloseChat.
// It waits for a connection (bounded by ctx). Opening the Bot Chat ("" or
// its id) or an open chat does nothing. A resume refused by Hermes, or not
// done within link.openTimeout, is an error and leaves the chat closed.
func (a *Agent) OpenChat(ctx context.Context, sid string) error {
	if sid == "" {
		return nil
	}
	for {
		req := chatOpen{sid: sid, done: make(chan error, 1)}
		select {
		case a.opens <- req:
		case <-ctx.Done():
			return ctx.Err()
		}
		var err error
		select {
		case err = <-req.done:
		case <-ctx.Done():
			// It may still open: the chat counts as open from the start of
			// its resume, so a CloseChat now closes it (and its detach
			// waits for the resume).
			return ctx.Err()
		}
		if errors.Is(err, ErrClosed) && ctx.Err() == nil {
			continue // the connection dropped under it: open on the next
		}
		return err
	}
}

// openOn opens sid on c; it runs on the Run goroutine (stream). The chat is
// open from the start, so CloseChat can close it while it resumes.
func (a *Agent) openOn(ctx context.Context, c *Conn, sid string) error {
	if a.chat(sid) != nil {
		return nil // the Bot Chat, or open already
	}
	ch, ok := a.link.held.Get(sid)
	if ok {
		a.link.held.Delete(sid)
	} else {
		ch = newOpenChat(sid)
	}
	a.link.mu.Lock()
	a.link.open[sid] = ch
	a.link.mu.Unlock()
	if err := a.resumeOpen(ctx, c, ch, time.Now().Add(a.link.openTimeout)); err != nil {
		a.link.dropOpen(ch)
		a.link.held.Put(sid, ch)
		return fmt.Errorf("hermes open chat: %w", err)
	}
	if !a.link.isOpen(ch) {
		_ = a.detachChat(ctx, c, ch) // CloseChat ran during the resume
	}
	return nil
}

// resumeOpen (re)subscribes c to open chat ch by deadline: events.since
// from its position, if it has one, then session.resume. ctx is the
// connection's. A resume that ran out of time is detached in the
// background (Hermes may finish it), since Hermes is stalling that chat.
func (a *Agent) resumeOpen(ctx context.Context, c *Conn, ch *openChat, deadline time.Time) error {
	ch.on = nil
	cctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	s := sessionOn(c, ch.sid)
	err := a.catchUp(cctx, ch, s)
	resumeSent := false
	var snap ResumeSnapshot
	if err == nil {
		resumeSent = true
		snap, err = s.Resume(cctx)
	}
	if err == nil {
		ch.on = c
		err = a.resumed(cctx, ch, s, snap)
	}
	if err != nil && resumeSent && cctx.Err() != nil && ctx.Err() == nil && c.Err() == nil {
		ch.on = c
		a.detachLater(ctx, c, ch)
	}
	return err
}

// reopenChats resumes every open chat on c once the Bot Chat is ready
// (stream), all within one link.openTimeout, so the Bot Chat's live events
// wait at most that long. A chat Hermes refuses, or that isn't resumed in
// time, is closed and reported (ChatClosed "unreachable"); a failing
// connection stops it (the next connection tries again).
func (a *Agent) reopenChats(ctx context.Context, c *Conn) {
	a.link.mu.Lock()
	chats := make([]*openChat, 0, len(a.link.open))
	for _, ch := range a.link.open {
		chats = append(chats, ch)
	}
	a.link.mu.Unlock()
	slices.SortFunc(chats, func(x, y *openChat) int { return cmp.Compare(x.sid, y.sid) })

	deadline := time.Now().Add(a.link.openTimeout)
	for _, ch := range chats {
		if !a.link.isOpen(ch) {
			continue // CloseChat ran meanwhile
		}
		var err error
		if time.Now().Before(deadline) {
			err = a.resumeOpen(ctx, c, ch, deadline)
		} else {
			// No call with a spent deadline: it isn't sent at all.
			ch.on = nil
			err = fmt.Errorf("no time left to resume it: %w", context.DeadlineExceeded)
		}
		if err != nil && (ctx.Err() != nil || c.Err() != nil) {
			return
		}
		if err != nil {
			a.log.Warn("hermes open chat can't be resumed; closing it", "session", ch.sid, "err", err)
			if a.link.dropOpen(ch) {
				a.emit(Event{AgentID: a.id, SessionID: ch.sid, Body: ChatClosed{Reason: "unreachable"}})
			}
			continue
		}
		if !a.link.isOpen(ch) {
			_ = a.detachChat(ctx, c, ch) // CloseChat ran during the resume
		}
	}
}

// CloseChat ends the subscription to open chat sid (session.detach without
// end_reason: a viewer leaving). The chat is closed at once: its events are
// no longer delivered (not even a gap fill's) and its actions are refused
// (ErrChatNotOpen); its position is kept for a reopen. The detach is
// queued for the Run goroutine, which sends it whatever becomes of ctx;
// CloseChat waits for it (bounded by ctx), so no event of the chat is
// emitted after it returns nil. Closing a chat that isn't open does
// nothing; while disconnected there is no subscription to detach.
func (a *Agent) CloseChat(ctx context.Context, sid string) error {
	l := a.link
	l.mu.Lock()
	ch, ok := l.open[sid]
	if ok {
		delete(l.open, sid)
	}
	cur, changed := l.cur, l.curChanged
	req := chatClose{ch: ch, done: make(chan error, 1)}
	if ok && cur != nil {
		l.closing = append(l.closing, req)
	}
	l.mu.Unlock()
	if !ok {
		return nil
	}
	l.held.Put(sid, ch)
	if cur == nil {
		return nil // the next connection won't resume it
	}
	select {
	case a.closeWake <- struct{}{}:
	default: // a wake-up is pending already
	}
	select {
	case err := <-req.done:
		return err
	case <-changed:
		return nil // the connection, and the subscription with it, ended
	case <-ctx.Done():
		return ctx.Err() // the detach is still sent
	}
}

// drainCloses sends the detaches CloseChat queued (Run goroutine).
func (a *Agent) drainCloses(ctx context.Context, c *Conn) {
	a.link.mu.Lock()
	reqs := a.link.closing
	a.link.closing = nil
	a.link.mu.Unlock()
	for _, req := range reqs {
		req.done <- a.closeOn(ctx, c, req.ch)
	}
}

// closeOn detaches closed chat ch if it is subscribed on c; it runs on the
// Run goroutine (stream).
func (a *Agent) closeOn(ctx context.Context, c *Conn, ch *openChat) error {
	if ch.on != c {
		return nil
	}
	return a.detachChat(ctx, c, ch)
}

// detachChat sends session.detach for ch on c, within link.openTimeout
// (Run goroutine: no call there may wait forever).
func (a *Agent) detachChat(ctx context.Context, c *Conn, ch *openChat) error {
	ch.on = nil
	dctx, cancel := context.WithTimeout(ctx, a.link.openTimeout)
	defer cancel()
	if err := c.Call(dctx, "session.detach", sessionDetachParams{SessionID: ch.sid}, nil); err != nil {
		if ctx.Err() == nil {
			a.log.Warn("hermes session.detach failed", "session", ch.sid, "err", err)
		}
		return fmt.Errorf("session.detach: %w", err)
	}
	return nil
}

// detachLater is detachChat off the Run goroutine, for a chat Hermes is
// stalling: nothing waits for it.
func (a *Agent) detachLater(ctx context.Context, c *Conn, ch *openChat) {
	ch.on = nil
	sid, timeout := ch.sid, a.link.openTimeout
	go func() {
		dctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		if err := c.Call(dctx, "session.detach", sessionDetachParams{SessionID: sid}, nil); err != nil && ctx.Err() == nil {
			a.log.Warn("hermes session.detach failed", "session", sid, "err", err)
		}
	}()
}

// closeIfArchived closes open chat ch when its live event ev says it was
// archived (elsewhere: ArchiveSession closes a chat before archiving it),
// and reports it (ChatClosed "archived").
func (a *Agent) closeIfArchived(ctx context.Context, c *Conn, ch *openChat, ev sessionEvent) {
	if ev.Type != "session.updated" {
		return
	}
	var p struct {
		Archived bool `json:"archived"`
	}
	if json.Unmarshal(ev.Payload, &p) != nil || !p.Archived || !a.link.dropOpen(ch) {
		return
	}
	a.link.held.Put(ch.sid, ch)
	_ = a.detachChat(ctx, c, ch)
	a.emit(Event{AgentID: a.id, SessionID: ch.sid, Body: ChatClosed{Reason: "archived"}})
}

// chat is the state of session sid: the Bot Chat's, an open chat's, or nil.
func (a *Agent) chat(sid string) *openChat {
	l := a.link
	l.mu.Lock()
	defer l.mu.Unlock()
	switch {
	case sid == "":
		return nil
	case sid == l.botChat:
		return a.home
	}
	return l.open[sid]
}

// sessionOf is ch's session id.
func (a *Agent) sessionOf(ch *openChat) string {
	if ch.sid == "" {
		return a.BotChatID()
	}
	return ch.sid
}

// asked is chat's prompt memory ("" is the Bot Chat's); a fresh one for a
// chat that isn't open.
func (a *Agent) asked(chat string) promptMemory {
	if chat == "" {
		return a.home.asked
	}
	if ch := a.chat(chat); ch != nil {
		return ch.asked
	}
	return newPromptMemory()
}

// chatConn is a ready connection other than not (as link.conn gets it) and
// chat's session id: the Bot Chat's for "" (or its id), else chat's, which
// must be open (ErrChatNotOpen).
func (a *Agent) chatConn(ctx context.Context, chat string, pol callPolicy, not *Conn) (*Conn, string, error) {
	c, home, err := a.link.conn(ctx, pol, not)
	if err != nil {
		return nil, "", err
	}
	if chat == "" || chat == home {
		return c, home, nil
	}
	if a.chat(chat) == nil {
		return nil, "", ErrChatNotOpen
	}
	return c, chat, nil
}

// isOpen reports whether ch is (still) an open chat.
func (l *link) isOpen(ch *openChat) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.open[ch.sid] == ch
}

// dropOpen removes ch from the open chats and reports whether it was one.
func (l *link) dropOpen(ch *openChat) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.open[ch.sid] != ch {
		return false
	}
	delete(l.open, ch.sid)
	return true
}

// noteResume records ch's revision and whether it runs a turn, from a
// resume answer.
func (l *link) noteResume(ch *openChat, revision int64, running bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	ch.revision, ch.running = revision, running
}

// noteEvent updates ch's revision and running state from a delivered
// event: a session.info's pending list (running while it is not empty) and
// the revision a session.info or session.updated carries.
func (l *link) noteEvent(ch *openChat, ev sessionEvent, body EventBody) {
	if ev.Type != "session.info" && ev.Type != "session.updated" {
		return
	}
	var p struct {
		Revision *jsonInt `json:"revision"`
	}
	_ = json.Unmarshal(ev.Payload, &p)
	l.mu.Lock()
	defer l.mu.Unlock()
	if p.Revision != nil && *p.Revision > 0 {
		ch.revision = int64(*p.Revision)
	}
	if info, ok := body.(SessionInfo); ok && info.Pending != nil {
		ch.running = len(*info.Pending) > 0
	}
}

// openState is open chat sid's last known revision and running state, and
// whether it is open.
func (l *link) openState(sid string) (revision int64, running, open bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	ch, ok := l.open[sid]
	if !ok {
		return 0, false, false
	}
	return ch.revision, ch.running, true
}

// markOpen fills in Open, Running and Revision of catalog rows of open
// chats: an open chat's own session.info is fresher than the list.
func (l *link) markOpen(rows []SessionSummary) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := range rows {
		if ch, ok := l.open[rows[i].ID]; ok {
			rows[i].Open, rows[i].Running, rows[i].Revision = true, ch.running, ch.revision
		}
	}
}
