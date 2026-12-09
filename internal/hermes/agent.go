package hermes

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"
)

// Event is one Hermes session event of an agent's Bot Chat or of one of its
// open chats (SessionID), delivered in order and at most once per chat
// (deduplicated by Cursor across reconnects), or a synthetic one
// (ResumeSnapshot, Resync, a server request's PromptOpened, ChatClosed,
// SessionsChanged).
type Event struct {
	AgentID string
	// SessionID is the chat the event belongs to: "" for the Bot Chat (and
	// for SessionsChanged, which names none), else an open chat's session id.
	SessionID string
	// Cursor is the replay position "<replay_epoch>:<seq>"; opaque to callers
	// ("" for synthetic events).
	Cursor string
	// AdmissionID ties the event to the prompt submission that caused it.
	AdmissionID string
	// Generation is the turn's execution_generation (0 when the event has none).
	Generation int64
	// Body is what the event says (see EventBody).
	Body EventBody
}

// RawMessage is one chat bubble of the Bot Chat transcript.
type RawMessage struct {
	ID        string // transcript row id (a compaction marker without one: CompactionID)
	Role      string // "user" | "assistant" | "system" (a compaction marker)
	Text      string
	CreatedAt time.Time
	// SubmissionID is the idempotency key the message was submitted with
	// (user messages only; Hermelien's clientId for its own sends).
	SubmissionID string
	// Kind is what the row is beyond chat (see RowKind); Title is a
	// report's job name.
	Kind  RowKind
	Title string
	// Work is the finished background work a typed wake-up row reports
	// (RowWorkDone; nil for a legacy untyped one).
	Work *WakeUp
	// DisplayKind is the row's display_kind as Hermes wrote it ("" for an
	// untyped row); a user chat row's is "steer" (the owner's words handed
	// to the running turn) or "skill_invocation" (a slash skill command);
	// an assistant row's "failed_turn" is Hermes's notice of a failed turn.
	DisplayKind string
	// Steps are the tool calls the agent made for an assistant row, from
	// the tool rows before it in its turn (nil for a user row).
	Steps []ToolStep
}

// ToolStep is one tool call read from a transcript tool row: its call id,
// tool name and short context. The tool's arguments and output are never
// read.
type ToolStep struct {
	ID, Name, Context string
}

// DialFunc attaches to the gateway (a fresh single-use ticket every time) and
// dials it.
type DialFunc func(ctx context.Context, mode AttachMode) (*Conn, error)

// AttachDialer returns a DialFunc that runs `hermes -p <profile> gateway
// attach --json` and dials the result.
func AttachDialer(hermesBin, profile string, opts ...DialOption) DialFunc {
	return func(ctx context.Context, mode AttachMode) (*Conn, error) {
		actx, cancel := context.WithTimeout(ctx, 90*time.Second)
		defer cancel()
		ar, err := Attach(actx, hermesBin, profile, mode)
		if err != nil {
			return nil, err
		}
		dctx, cancel2 := context.WithTimeout(ctx, 15*time.Second)
		defer cancel2()
		return Dial(dctx, ar, opts...)
	}
}

// Agent is the connection to one Hermes agent (profile), its Bot Chat and
// the other chats it holds open (chats.go). Call Run once; the other methods
// are safe for concurrent use.
//
// It is a facade: link supervises the connection, home tracks the Bot
// Chat's stream position and remembers its questions (an open chat has its
// own), pager pages transcripts and titles caches other sessions' titles.
type Agent struct {
	id     string
	log    *slog.Logger
	events chan Event

	link      *link
	home      *openChat       // the Bot Chat (sid ""); its pos only touched by the Run goroutine
	opens     chan chatOpen   // OpenChat's requests, served by stream
	closeWake chan struct{}   // CloseChat queued a detach (link.closing), served by stream
	stop      <-chan struct{} // Run's ctx.Done(); set before anything emits
	pager     transcriptPager
	titles    *titleCache
}

// NewAgent returns an agent for profile id. dial is called for every
// (re)connection.
func NewAgent(id string, dial func(ctx context.Context, mode AttachMode) (*Conn, error)) *Agent {
	log := slog.Default().With("agent", id)
	return &Agent{
		id:        id,
		log:       log,
		events:    make(chan Event, 256),
		link:      newLink(dial, log),
		home:      newOpenChat(""),
		opens:     make(chan chatOpen),
		closeWake: make(chan struct{}, 1),
		pager:     newTranscriptPager(),
		titles:    newTitleCache(),
	}
}

// ID is the agent (profile) id.
func (a *Agent) ID() string { return a.id }

// Events delivers the events of the Bot Chat and the open chats. It is
// closed when Run returns.
func (a *Agent) Events() <-chan Event { return a.events }

// Ready is closed once the Bot Chat has been found (or created) and opened
// for the first time.
func (a *Agent) Ready() <-chan struct{} { return a.link.ready }

// BotChatID is the Bot Chat's session id ("" until ready).
func (a *Agent) BotChatID() string { return a.link.botChatID() }

// Run connects, ensures the Bot Chat, streams its events and reconnects with
// backoff (250 ms doubling to 30 s) until ctx ends. After a reconnect it
// replays what it missed via session.events.since. Attach uses --recover at
// most 3 times per minute and plain discovery otherwise.
func (a *Agent) Run(ctx context.Context) error {
	defer close(a.events)
	a.stop = ctx.Done()
	return a.link.run(ctx, a.setup, a.stream)
}

// stream first resumes the open chats on c (the Bot Chat is ready by
// then), then reads c until it ends, delivering the events of the Bot Chat
// and the open chats, and serves OpenChat's and CloseChat's requests (so
// every chat's position and subscription is only touched here and in
// setup).
func (a *Agent) stream(ctx context.Context, c *Conn) {
	a.drainCloses(ctx, c)
	a.reopenChats(ctx, c)
	in := c.Inbound()
	for {
		select {
		case f, ok := <-in:
			if !ok {
				return
			}
			a.frame(ctx, c, f)
		case req := <-a.opens:
			req.done <- a.openOn(ctx, c, req.sid)
		case <-a.closeWake:
			a.drainCloses(ctx, c)
		}
	}
}

// frame handles one inbound frame.
func (a *Agent) frame(ctx context.Context, c *Conn, f Frame) {
	if f.IsRequest() {
		// Never answered here, only reported (prompts.go).
		a.serverRequest(ctx, f)
		return
	}
	if f.Method != "event" {
		return
	}
	var ev sessionEvent
	if json.Unmarshal(f.Params, &ev) != nil {
		return
	}
	if ev.Type == "sessions.changed" {
		a.emit(Event{AgentID: a.id, Body: SessionsChanged{}})
		return
	}
	ch := a.chat(ev.SessionID)
	if ch == nil {
		return // gateway.ready, other global events, other sessions
	}
	if ch.pos.fillDue(ev, time.Now()) {
		// A hole in the live stream: fill it from the replay ring first.
		if err := a.replay(ctx, ch, sessionOn(c, ev.SessionID), true); err != nil && ctx.Err() == nil {
			a.log.Warn("hermes replay to fill a gap failed", "err", err)
		}
	}
	if a.deliver(ctx, ch, ev) && ch != a.home {
		a.closeIfArchived(ctx, c, ch, ev)
	}
}

// agentClient is how the Agent announces itself.
var agentClient = ClientInfo{Name: "hermelien", Version: "0.1.0", Kind: "webapp", ServerRequests: true}

// setup opens (resumes) the Bot Chat on c (OpenSession); the open chats are
// resumed once it is ready (stream), so they never fail it, and delay its
// live events by at most one link.openTimeout (their shared deadline). On a
// reconnect it first replays what was missed: the authority treats
// events.since followed by resume as a reconnect.
func (a *Agent) setup(ctx context.Context, c *Conn) error {
	s, snap, err := OpenSession(ctx, c, agentClient, BeforeResume(func(ctx context.Context, s *Session) error {
		if prev := a.link.setBotChat(s.ID); prev != "" && prev != s.ID {
			// A different session: its sequence numbers are unrelated to ours.
			a.resync(ctx, a.home, "", 0)
		}
		return a.catchUp(ctx, a.home, s)
	}))
	if err != nil {
		return err
	}
	if s.CapabilitiesRefused != nil {
		a.log.Warn("hermes client.capabilities refused", "err", s.CapabilitiesRefused)
	}
	return a.resumed(ctx, a.home, s, snap)
}

// catchUp replays what ch missed before it is resumed on s (nothing before
// its first resume). A refused replay is a Resync, not an error.
func (a *Agent) catchUp(ctx context.Context, ch *openChat, s *Session) error {
	if epoch, _ := ch.pos.since(); epoch == "" {
		return nil
	}
	if err := a.replay(ctx, ch, s, false); err != nil {
		if asRPCError(err) == nil {
			return err
		}
		a.log.Warn("hermes replay refused", "err", err)
		a.resync(ctx, ch, "", 0)
	}
	return nil
}

// resumed takes ch's resume on s (whose answer is snap): it reconciles the
// position, remembers the open prompts and emits the snapshot.
func (a *Agent) resumed(ctx context.Context, ch *openChat, s *Session, snap ResumeSnapshot) error {
	switch resync, replay := ch.pos.resumed(s.Epoch, s.LastSeq); {
	case resync:
		a.resync(ctx, ch, s.Epoch, s.LastSeq)
	case replay:
		// Events landed between events.since and resume; we are subscribed
		// now, so a second replay closes the window (live duplicates are
		// dropped by cursor).
		if err := a.replay(ctx, ch, s, false); err != nil {
			return err
		}
	}

	// What is open now, after the replay: the resume snapshot is
	// authoritative.
	for _, p := range snap.Prompts {
		ch.asked.remember(p)
	}
	a.link.noteResume(ch, s.Revision, len(snap.Pending) > 0)
	snap.Gap = ch.pos.takeGap()
	a.emitFor(ch, Event{AgentID: a.id, SessionID: ch.sid, Generation: s.Generation, Body: snap})
	return nil
}

// replay delivers ch's events after its cursor via session.events.since on
// s. A gap fill (no resume follows) also reports the open server requests
// it lists; on (re)connect the resume reports them.
func (a *Agent) replay(ctx context.Context, ch *openChat, s *Session, gapFill bool) error {
	for i := 0; i < 1000; i++ {
		epoch, seq := ch.pos.since()
		page, err := s.EventsSince(ctx, epoch, seq)
		if err != nil {
			return err
		}
		if ch.pos.stale(page.SnapshotRequired, page.Epoch) {
			a.resync(ctx, ch, page.Epoch, page.Latest)
			return nil
		}
		progressed := false
		for _, ev := range page.events {
			if a.deliver(ctx, ch, ev) {
				progressed = true
			}
		}
		if gapFill {
			for _, or := range page.openRequests {
				if sid := sessionIDOf(or.Params); (sid != "" && sid != s.ID) || ch.asked.wasCancelled(or.ID) {
					continue
				}
				if p, ok := promptFromRequest(or.ID, or.Method, or.Params); ok {
					ch.asked.remember(p)
					a.emitFor(ch, Event{AgentID: a.id, SessionID: ch.sid, Body: PromptOpened{Prompt: p}})
				}
			}
			gapFill = false // once per gap
		}
		if !page.Truncated || !progressed {
			return nil
		}
	}
	return nil
}

// resync emits ch's Resync and moves its cursor to (epoch, seq). An empty
// epoch means "take the position from the next resume".
func (a *Agent) resync(ctx context.Context, ch *openChat, epoch string, seq int64) {
	ch.pos.reset(epoch, seq)
	a.emitFor(ch, Event{AgentID: a.id, SessionID: ch.sid, Body: Resync{}})
}

// deliver emits ev as ch's unless it was already delivered or ch was
// closed meanwhile (a gap fill's page can outlive CloseChat). It reports
// whether it emitted.
func (a *Agent) deliver(ctx context.Context, ch *openChat, ev sessionEvent) bool {
	if ev.Type == "" || (ev.SessionID != "" && ev.SessionID != a.sessionOf(ch)) || !a.isLive(ch) {
		return false
	}
	e := decodeEvent(ev)
	ch.asked.note(ev.Type, e)
	deliver, resync := ch.pos.observe(ev)
	if resync {
		a.emitFor(ch, Event{AgentID: a.id, SessionID: ch.sid, Body: Resync{}})
	}
	if !deliver {
		return false
	}
	a.link.noteEvent(ch, ev, e.Body)
	e.AgentID, e.SessionID, e.Cursor = a.id, ch.sid, ch.pos.position(ev)
	a.emit(e)
	return true
}

// emit delivers e, waiting for the consumer until Run ends (not until a
// call's deadline: an open chat's resume timeout must not lose its events).
// Only the Run goroutine emits.
func (a *Agent) emit(e Event) {
	select {
	case a.events <- e:
	case <-a.stop:
	}
}

// emitFor emits e of chat ch unless ch is an open chat that was closed.
func (a *Agent) emitFor(ch *openChat, e Event) {
	if a.isLive(ch) {
		a.emit(e)
	}
}

// isLive reports whether ch's events are wanted: the Bot Chat's always,
// an open chat's while it is open.
func (a *Agent) isLive(ch *openChat) bool {
	return ch == a.home || a.link.isOpen(ch)
}

// noResult discards a call's result, whatever its shape.
type noResult struct{}

func (*noResult) UnmarshalJSON([]byte) error { return nil }

// sessionCall calls method with the params made for chat's session id (""
// is the Bot Chat; another chat must be open), on a connection got by pol,
// and decodes its result. Errors are wrapped as "method: …".
func sessionCall[R, P any](ctx context.Context, a *Agent, chat string, pol callPolicy, method string, params func(sid string) P) (R, error) {
	var prev *Conn
	for {
		var res R
		c, sid, err := a.chatConn(ctx, chat, pol, prev)
		if err != nil {
			return res, fmt.Errorf("%s: %w", method, err)
		}
		err = c.Call(ctx, method, params(sid), &res)
		if pol == retryNewConn && errors.Is(err, ErrClosed) && ctx.Err() == nil {
			prev = c
			continue
		}
		if err != nil {
			return res, fmt.Errorf("%s: %w", method, err)
		}
		return res, nil
	}
}

// SubmitResult is Hermes's receipt for a submitted message.
type SubmitResult struct {
	// AdmissionID identifies the message in Hermes's queue and turn events.
	AdmissionID string
	// Queued is true when Hermes put the message behind a running turn
	// (a session that is idle runs it at once and reports false).
	Queued bool
	// Status is Hermes's own word for the admission ("queued", "started",
	// …), for diagnostics.
	Status string
}

// Submit sends text to chat ("" is the Bot Chat; another chat must be
// open), always as a queued send: while a turn
// runs the message waits its turn, otherwise it runs at once. idempotencyKey
// (required) becomes Hermes's submission_id: Hermes admits each key once, so
// Submit safely retries on a new connection when the current one drops, and
// waits for a connection while disconnected (bounded by ctx).
func (a *Agent) Submit(ctx context.Context, chat, text, idempotencyKey string) (SubmitResult, error) {
	if idempotencyKey == "" {
		return SubmitResult{}, errors.New("hermes submit: idempotency key required")
	}
	sub := Submission{Text: text, SubmissionID: idempotencyKey, Queued: true}
	res, err := sessionCall[promptSubmitResult](ctx, a, chat, retryNewConn, "prompt.submit", sub.params)
	if err != nil {
		return SubmitResult{}, err
	}
	return res.receipt(), nil
}

// History returns up to limit messages of chat ("" is the Bot Chat; any
// other session, open or not, is read without attaching), oldest first. With before ==
// "" it returns the latest messages; otherwise the messages older than the
// message with ID before (an ID from an earlier History result).
// Only chat bubbles are returned: user and assistant rows with text.
func (a *Agent) History(ctx context.Context, chat, before string, limit int) ([]RawMessage, error) {
	if limit <= 0 {
		limit = 50
	}
	c, home, err := a.link.conn(ctx, waitConn, nil)
	if err != nil {
		return nil, fmt.Errorf("hermes history: %w", err)
	}
	return a.pager.history(ctx, c, cmp.Or(chat, home), before, limit)
}
