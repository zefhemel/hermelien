package hermes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"
)

// Event is one Hermes session event of an agent's Bot Chat, delivered in
// order and at most once (deduplicated by Cursor across reconnects), or a
// synthetic one (ResumeSnapshot, Resync, a server request's PromptOpened).
type Event struct {
	AgentID string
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

// Agent is the connection to one Hermes agent (profile) and its Bot Chat.
// Call Run once; the other methods are safe for concurrent use.
//
// It is a facade: link supervises the connection, pos tracks the stream
// position, asked remembers Hermes's questions, pager pages the transcript
// and titles caches other sessions' titles.
type Agent struct {
	id     string
	log    *slog.Logger
	events chan Event

	link   *link
	pos    cursor // only touched by the Run goroutine
	asked  promptMemory
	pager  transcriptPager
	titles *titleCache
}

// NewAgent returns an agent for profile id. dial is called for every
// (re)connection.
func NewAgent(id string, dial func(ctx context.Context, mode AttachMode) (*Conn, error)) *Agent {
	log := slog.Default().With("agent", id)
	return &Agent{
		id:     id,
		log:    log,
		events: make(chan Event, 256),
		link:   newLink(dial, log),
		pos:    newCursor(),
		asked:  newPromptMemory(),
		pager:  newTranscriptPager(),
		titles: newTitleCache(),
	}
}

// ID is the agent (profile) id.
func (a *Agent) ID() string { return a.id }

// Events delivers the Bot Chat's events. It is closed when Run returns.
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
	return a.link.run(ctx, a.setup, a.stream)
}

// stream reads c until it ends, delivering the Bot Chat's events.
func (a *Agent) stream(ctx context.Context, c *Conn) {
	for f := range c.Inbound() {
		if f.IsRequest() {
			// Never answered here, only reported (prompts.go).
			a.serverRequest(ctx, f)
			continue
		}
		if f.Method != "event" {
			continue
		}
		var ev sessionEvent
		if json.Unmarshal(f.Params, &ev) != nil || ev.SessionID == "" || ev.SessionID != a.BotChatID() {
			continue // gateway.ready, global sessions.changed, other sessions
		}
		if a.pos.fillDue(ev, time.Now()) {
			// A hole in the live stream: fill it from the replay ring first.
			if err := a.replay(ctx, sessionOn(c, a.BotChatID()), true); err != nil && ctx.Err() == nil {
				a.log.Warn("hermes replay to fill a gap failed", "err", err)
			}
		}
		a.deliver(ctx, ev)
	}
}

// agentClient is how the Agent announces itself.
var agentClient = ClientInfo{Name: "hermelien", Version: "0.1.0", Kind: "webapp", ServerRequests: true}

// setup opens (resumes) the Bot Chat on c (OpenSession). On a reconnect it
// first replays what was missed: the authority treats events.since followed
// by resume as a reconnect.
func (a *Agent) setup(ctx context.Context, c *Conn) error {
	s, snap, err := OpenSession(ctx, c, agentClient, BeforeResume(func(ctx context.Context, s *Session) error {
		if prev := a.link.setBotChat(s.ID); prev != "" && prev != s.ID {
			// A different session: its sequence numbers are unrelated to ours.
			a.resync(ctx, "", 0)
		}
		if epoch, _ := a.pos.since(); epoch == "" {
			return nil
		}
		if err := a.replay(ctx, s, false); err != nil {
			if asRPCError(err) == nil {
				return err
			}
			a.log.Warn("hermes replay refused", "err", err)
			a.resync(ctx, "", 0)
		}
		return nil
	}))
	if err != nil {
		return err
	}
	if s.CapabilitiesRefused != nil {
		a.log.Warn("hermes client.capabilities refused", "err", s.CapabilitiesRefused)
	}

	switch resync, replay := a.pos.resumed(s.Epoch, s.LastSeq); {
	case resync:
		a.resync(ctx, s.Epoch, s.LastSeq)
	case replay:
		// Events landed between events.since and resume; we are subscribed
		// now, so a second replay closes the window (live duplicates are
		// dropped by cursor).
		if err := a.replay(ctx, s, false); err != nil {
			return err
		}
	}

	// What is open now, after the replay: the resume snapshot is
	// authoritative.
	for _, p := range snap.Prompts {
		a.asked.remember(p)
	}
	snap.Gap = a.pos.takeGap()
	a.emit(ctx, Event{AgentID: a.id, Generation: s.Generation, Body: snap})
	return nil
}

// replay delivers the Bot Chat's events after our cursor via
// session.events.since. A gap fill (no resume follows) also reports the
// open server requests it lists; on (re)connect the resume reports them.
func (a *Agent) replay(ctx context.Context, s *Session, gapFill bool) error {
	for i := 0; i < 1000; i++ {
		epoch, seq := a.pos.since()
		page, err := s.EventsSince(ctx, epoch, seq)
		if err != nil {
			return err
		}
		if a.pos.stale(page.SnapshotRequired, page.Epoch) {
			a.resync(ctx, page.Epoch, page.Latest)
			return nil
		}
		progressed := false
		for _, ev := range page.events {
			if a.deliver(ctx, ev) {
				progressed = true
			}
		}
		if gapFill {
			for _, or := range page.openRequests {
				if sid := sessionIDOf(or.Params); (sid != "" && sid != s.ID) || a.asked.wasCancelled(or.ID) {
					continue
				}
				if p, ok := promptFromRequest(or.ID, or.Method, or.Params); ok {
					a.asked.remember(p)
					a.emit(ctx, Event{AgentID: a.id, Body: PromptOpened{Prompt: p}})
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

// resync emits Resync and moves the cursor to (epoch, seq). An empty
// epoch means "take the position from the next resume".
func (a *Agent) resync(ctx context.Context, epoch string, seq int64) {
	a.pos.reset(epoch, seq)
	a.emit(ctx, Event{AgentID: a.id, Body: Resync{}})
}

// deliver emits ev unless it was already delivered. It reports whether it
// emitted.
func (a *Agent) deliver(ctx context.Context, ev sessionEvent) bool {
	if ev.Type == "" || (ev.SessionID != "" && ev.SessionID != a.BotChatID()) {
		return false
	}
	e := decodeEvent(ev)
	a.asked.note(ev.Type, e)
	deliver, resync := a.pos.observe(ev)
	if resync {
		a.emit(ctx, Event{AgentID: a.id, Body: Resync{}})
	}
	if !deliver {
		return false
	}
	e.AgentID, e.Cursor = a.id, a.pos.position(ev)
	a.emit(ctx, e)
	return true
}

func (a *Agent) emit(ctx context.Context, e Event) {
	select {
	case a.events <- e:
	case <-ctx.Done():
	}
}

// noResult discards a call's result, whatever its shape.
type noResult struct{}

func (*noResult) UnmarshalJSON([]byte) error { return nil }

// sessionCall calls method with the params made for the Bot Chat's session
// id, on a connection got by pol, and decodes its result. Errors are wrapped
// as "method: …".
func sessionCall[R, P any](ctx context.Context, a *Agent, pol callPolicy, method string, params func(sid string) P) (R, error) {
	var prev *Conn
	for {
		var res R
		c, sid, err := a.link.conn(ctx, pol, prev)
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

// Submit sends text to the Bot Chat, always as a queued send: while a turn
// runs the message waits its turn, otherwise it runs at once. idempotencyKey
// (required) becomes Hermes's submission_id: Hermes admits each key once, so
// Submit safely retries on a new connection when the current one drops, and
// waits for a connection while disconnected (bounded by ctx).
func (a *Agent) Submit(ctx context.Context, text string, idempotencyKey string) (SubmitResult, error) {
	if idempotencyKey == "" {
		return SubmitResult{}, errors.New("hermes submit: idempotency key required")
	}
	sub := Submission{Text: text, SubmissionID: idempotencyKey, Queued: true}
	res, err := sessionCall[promptSubmitResult](ctx, a, retryNewConn, "prompt.submit", sub.params)
	if err != nil {
		return SubmitResult{}, err
	}
	return res.receipt(), nil
}

// History returns up to limit Bot Chat messages, oldest first. With before ==
// "" it returns the latest messages; otherwise the messages older than the
// message with ID before (an ID from an earlier History result).
// Only chat bubbles are returned: user and assistant rows with text.
func (a *Agent) History(ctx context.Context, before string, limit int) ([]RawMessage, error) {
	if limit <= 0 {
		limit = 50
	}
	c, sid, err := a.link.conn(ctx, waitConn, nil)
	if err != nil {
		return nil, fmt.Errorf("hermes history: %w", err)
	}
	return a.pager.history(ctx, sessionOn(c, sid), before, limit)
}
