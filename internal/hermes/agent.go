package hermes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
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
	ID        string // transcript row id
	Role      string // "user" | "assistant"
	Text      string
	CreatedAt time.Time
	// SubmissionID is the idempotency key the message was submitted with
	// (user messages only; Hermelien's clientId for its own sends).
	SubmissionID string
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
type Agent struct {
	id   string
	dial DialFunc
	log  *slog.Logger

	minBackoff, maxBackoff time.Duration
	recoverPerMinute       int
	pingEvery, pingTimeout time.Duration
	setupTimeout           time.Duration

	events    chan Event
	ready     chan struct{}
	readyOnce sync.Once

	mu         sync.Mutex
	botChat    string
	cur        *Conn         // ready connection, nil while (re)connecting
	curChanged chan struct{} // closed and replaced whenever cur changes
	pages      map[string]string
	recovers   []time.Time

	// What Hermes asked, for answering (prompts.go).
	multi       map[string]bool // question → multi-select
	cancelled   map[string]bool // settled server request ids
	cancelOrder []string

	// Stream position; only touched by the Run goroutine.
	epoch    string
	lastSeq  int64
	lastFill time.Time
	// gap: events may have been missed since the last resume (set at start
	// and by resync; reported and cleared by the next resume).
	gap bool
}

// NewAgent returns an agent for profile id. dial is called for every
// (re)connection.
func NewAgent(id string, dial func(ctx context.Context, mode AttachMode) (*Conn, error)) *Agent {
	return &Agent{
		id:               id,
		dial:             dial,
		log:              slog.Default().With("agent", id),
		minBackoff:       250 * time.Millisecond,
		maxBackoff:       30 * time.Second,
		recoverPerMinute: 3,
		pingEvery:        15 * time.Second,
		pingTimeout:      45 * time.Second,
		setupTimeout:     30 * time.Second,
		events:           make(chan Event, 256),
		ready:            make(chan struct{}),
		curChanged:       make(chan struct{}),
		pages:            map[string]string{},
		multi:            map[string]bool{},
		cancelled:        map[string]bool{},
		gap:              true,
	}
}

// ID is the agent (profile) id.
func (a *Agent) ID() string { return a.id }

// Events delivers the Bot Chat's events. It is closed when Run returns.
func (a *Agent) Events() <-chan Event { return a.events }

// Ready is closed once the Bot Chat has been found (or created) and opened
// for the first time.
func (a *Agent) Ready() <-chan struct{} { return a.ready }

// BotChatID is the Bot Chat's session id ("" until ready).
func (a *Agent) BotChatID() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.botChat
}

// Run connects, ensures the Bot Chat, streams its events and reconnects with
// backoff (250 ms doubling to 30 s) until ctx ends. After a reconnect it
// replays what it missed via session.events.since. Attach uses --recover at
// most 3 times per minute and plain discovery otherwise.
func (a *Agent) Run(ctx context.Context) error {
	defer close(a.events)
	backoff := a.minBackoff
	for {
		c, err := a.dial(ctx, a.attachMode(time.Now()))
		if err == nil {
			if a.serve(ctx, c) {
				backoff = a.minBackoff
			}
		} else if ctx.Err() == nil {
			a.log.Warn("hermes attach failed", "err", err)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		t := time.NewTimer(backoff)
		select {
		case <-t.C:
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		}
		backoff = a.nextBackoff(backoff)
	}
}

func (a *Agent) nextBackoff(b time.Duration) time.Duration {
	b *= 2
	if b > a.maxBackoff {
		b = a.maxBackoff
	}
	return b
}

// attachMode picks AttachRecover while the per-minute budget allows (it may
// start or replace the gateway), and AttachDiscover otherwise.
func (a *Agent) attachMode(now time.Time) AttachMode {
	a.mu.Lock()
	defer a.mu.Unlock()
	kept := a.recovers[:0]
	for _, t := range a.recovers {
		if now.Sub(t) < time.Minute {
			kept = append(kept, t)
		}
	}
	a.recovers = kept
	if len(a.recovers) < a.recoverPerMinute {
		a.recovers = append(a.recovers, now)
		return AttachRecover
	}
	return AttachDiscover
}

// serve runs one connection until it ends. It reports whether the
// connection got as far as an open Bot Chat.
func (a *Agent) serve(ctx context.Context, c *Conn) bool {
	connCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	closeConn := sync.OnceFunc(func() { c.Close() })
	defer closeConn()
	stop := context.AfterFunc(connCtx, closeConn)
	defer stop()

	setupCtx, cancelSetup := context.WithTimeout(connCtx, a.setupTimeout)
	err := a.setup(setupCtx, c)
	cancelSetup()
	if err != nil {
		if ctx.Err() == nil {
			a.log.Warn("hermes bot chat setup failed", "err", err)
		}
		return false
	}
	a.setCur(c)
	defer a.clearCur(c)
	a.readyOnce.Do(func() { close(a.ready) })

	go a.heartbeat(connCtx, c, closeConn)

	// Server requests are drained alongside notifications: they are never
	// answered here, only reported (prompts.go).
	notifs, sreqs := c.Notifications(), c.ServerRequests()
	for notifs != nil {
		var f Frame
		var ok bool
		select {
		case f, ok = <-notifs:
			if !ok {
				notifs = nil
				continue
			}
		case f, ok = <-sreqs:
			if !ok {
				sreqs = nil
			} else {
				a.serverRequest(connCtx, f)
			}
			continue
		}
		if f.Method != "event" {
			continue
		}
		var ev sessionEvent
		if json.Unmarshal(f.Params, &ev) != nil || ev.SessionID == "" || ev.SessionID != a.BotChatID() {
			continue // gateway.ready, global sessions.changed, other sessions
		}
		if ev.Seq > a.lastSeq+1 && a.lastSeq > 0 && (ev.ReplayEpoch == "" || ev.ReplayEpoch == a.epoch) &&
			time.Since(a.lastFill) > time.Second {
			// A hole in the live stream: fill it from the replay ring first.
			a.lastFill = time.Now()
			if err := a.replay(connCtx, c, true); err != nil && connCtx.Err() == nil {
				a.log.Warn("hermes replay to fill a gap failed", "err", err)
			}
		}
		a.deliver(connCtx, ev)
	}
	if err := c.Err(); err != nil && ctx.Err() == nil {
		a.log.Info("hermes connection ended", "err", err)
	}
	return true
}

func (a *Agent) heartbeat(ctx context.Context, c *Conn, closeConn func()) {
	t := time.NewTicker(a.pingEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.Done():
			return
		case <-t.C:
		}
		pctx, cancel := context.WithTimeout(ctx, a.pingTimeout)
		err := c.Call(pctx, "gateway.ping", nil, nil)
		cancel()
		var rpcErr *RPCError
		if err != nil && ctx.Err() == nil && !errors.As(err, &rpcErr) {
			a.log.Warn("hermes heartbeat failed; reconnecting", "err", err)
			closeConn()
			return
		}
	}
}

// setup announces the client, finds or creates the Bot Chat, replays what
// was missed and opens (resumes) the Bot Chat on c.
func (a *Agent) setup(ctx context.Context, c *Conn) error {
	if err := c.Call(ctx, "client.capabilities", clientCapabilitiesParams{
		ServerRequests: true,
		Client:         clientInfo{Name: "hermelien", Version: "0.1.0", Kind: "webapp"},
	}, nil); err != nil {
		var rpcErr *RPCError
		if !errors.As(err, &rpcErr) {
			return fmt.Errorf("client.capabilities: %w", err)
		}
		a.log.Warn("hermes client.capabilities refused", "err", err)
	}

	id, err := ensureBotChat(ctx, c)
	if err != nil {
		return err
	}
	a.mu.Lock()
	prev := a.botChat
	a.botChat = id
	a.mu.Unlock()
	if prev != "" && prev != id {
		// A different session: its sequence numbers are unrelated to ours.
		a.resync(ctx, "", 0)
	}

	// Replay before resuming: the authority treats events.since followed by
	// resume as a reconnect.
	if a.epoch != "" {
		if err := a.replay(ctx, c, false); err != nil {
			var rpcErr *RPCError
			if !errors.As(err, &rpcErr) {
				return err
			}
			a.log.Warn("hermes replay refused", "err", err)
			a.resync(ctx, "", 0)
		}
	}

	var res sessionResumeResult
	if err := c.Call(ctx, "session.resume", sessionResumeParams{SessionID: id, OmitMessages: true}, &res); err != nil {
		return fmt.Errorf("session.resume: %w", err)
	}
	switch {
	case a.epoch == "":
		a.epoch, a.lastSeq = res.ReplayEpoch, res.LastSequence
	case res.ReplayEpoch != "" && res.ReplayEpoch != a.epoch:
		a.resync(ctx, res.ReplayEpoch, res.LastSequence)
	case res.LastSequence > a.lastSeq:
		// Events landed between events.since and resume; we are subscribed
		// now, so a second replay closes the window (live duplicates are
		// dropped by cursor).
		if err := a.replay(ctx, c, false); err != nil {
			return err
		}
	}

	// What is open now, after the replay: the resume snapshot is
	// authoritative.
	open := res.openPrompts(id)
	for _, p := range open {
		a.rememberQuestions(p)
	}
	var pending []PendingAdmission
	for _, p := range res.Pending {
		if p.AdmissionID != "" {
			pending = append(pending, p)
		}
	}
	a.emit(ctx, Event{
		AgentID: a.id, Generation: jsonInt(res.ExecutionGeneration),
		Body: ResumeSnapshot{Prompts: open, Gap: a.gap, Running: res.Running, Pending: pending},
	})
	a.gap = false
	return nil
}

// ensureBotChat finds the session titled exactly "Bot Chat" (hidden, so
// include_hidden) and creates it only when the lookup succeeded and found
// none: a failed lookup never mints a second Bot Chat.
func ensureBotChat(ctx context.Context, c *Conn) (string, error) {
	var list sessionListResult
	if err := c.Call(ctx, "session.list", sessionListParams{Title: botChatTitle, IncludeHidden: true}, &list); err != nil {
		return "", fmt.Errorf("session.list: %w", err)
	}
	for _, s := range list.Sessions {
		if s.Title != botChatTitle {
			continue
		}
		for _, id := range []string{s.ResolvedID, s.SessionID, s.ID} {
			if id != "" {
				return id, nil // resolved_id is the compression-lineage tip
			}
		}
	}
	// session.create resolves the title first under a lock, so concurrent
	// creators (Hermes Desktop) converge on one Bot Chat. source "gui" gives
	// the session the desktop platform hint (rich output).
	var res sessionCreateResult
	if err := c.Call(ctx, "session.create", sessionCreateParams{
		Title: botChatTitle, Hidden: true, FollowProfileConfig: true, Source: botChatSource,
	}, &res); err != nil {
		return "", fmt.Errorf("session.create: %w", err)
	}
	if res.StoredSessionID != "" {
		return res.StoredSessionID, nil
	}
	if res.SessionID != "" {
		return res.SessionID, nil
	}
	return "", errors.New("session.create returned no session id")
}

// replay delivers the Bot Chat's events after our cursor via
// session.events.since. A gap fill (no resume follows) also reports the
// open server requests it lists; on (re)connect the resume reports them.
func (a *Agent) replay(ctx context.Context, c *Conn, gapFill bool) error {
	for i := 0; i < 1000; i++ {
		var res eventsSinceResult
		if err := c.Call(ctx, "session.events.since", eventsSinceParams{
			SessionID: a.BotChatID(), LastSeen: a.lastSeq, ReplayEpoch: a.epoch,
		}, &res); err != nil {
			return fmt.Errorf("session.events.since: %w", err)
		}
		if ep := res.epoch(); res.SnapshotRequired || (ep != "" && ep != a.epoch) {
			a.resync(ctx, ep, res.latest())
			return nil
		}
		progressed := false
		for _, ev := range res.Events {
			if a.deliver(ctx, ev) {
				progressed = true
			}
		}
		if gapFill {
			for _, or := range res.OpenRequests {
				if sid := sessionIDOf(or.Params); (sid != "" && sid != a.BotChatID()) || a.wasCancelled(or.ID) {
					continue
				}
				if p, ok := promptFromRequest(or.ID, or.Method, or.Params); ok {
					a.rememberQuestions(p)
					a.emit(ctx, Event{AgentID: a.id, Body: PromptOpened{Prompt: p}})
				}
			}
			gapFill = false // once per gap
		}
		if !res.Truncated || !progressed {
			return nil
		}
	}
	return nil
}

// resync emits Resync and moves the cursor to (epoch, seq). An empty
// epoch means "take the position from the next resume".
func (a *Agent) resync(ctx context.Context, epoch string, seq int64) {
	a.epoch, a.lastSeq = epoch, seq
	a.gap = true
	a.emit(ctx, Event{AgentID: a.id, Body: Resync{}})
}

// deliver emits ev unless it was already delivered. It reports whether it
// emitted.
func (a *Agent) deliver(ctx context.Context, ev sessionEvent) bool {
	if ev.Type == "" || (ev.SessionID != "" && ev.SessionID != a.BotChatID()) {
		return false
	}
	e := decodeEvent(ev)
	a.noteControl(ev.Type, e)
	cursor := ""
	if ev.Seq > 0 {
		if ev.ReplayEpoch != "" && a.epoch != "" && ev.ReplayEpoch != a.epoch {
			// The session's replay ring was reset (e.g. gateway restart
			// without a persisted ring): continuity is lost.
			a.resync(ctx, ev.ReplayEpoch, ev.Seq-1)
		}
		if ev.ReplayEpoch != "" && a.epoch == "" {
			a.epoch = ev.ReplayEpoch
		}
		if ev.Seq <= a.lastSeq {
			return false
		}
		a.lastSeq = ev.Seq
		cursor = a.epoch + ":" + strconv.FormatInt(ev.Seq, 10)
	}
	e.AgentID, e.Cursor = a.id, cursor
	a.emit(ctx, e)
	return true
}

func (a *Agent) emit(ctx context.Context, e Event) {
	select {
	case a.events <- e:
	case <-ctx.Done():
	}
}

func (a *Agent) setCur(c *Conn) {
	a.mu.Lock()
	a.cur = c
	close(a.curChanged)
	a.curChanged = make(chan struct{})
	a.mu.Unlock()
}

func (a *Agent) clearCur(c *Conn) {
	a.mu.Lock()
	if a.cur == c {
		a.cur = nil
		close(a.curChanged)
		a.curChanged = make(chan struct{})
	}
	a.mu.Unlock()
}

// callPolicy is how a session call gets its connection.
type callPolicy int

const (
	// noWait uses the ready connection, or fails with ErrNotConnected.
	noWait callPolicy = iota
	// waitConn waits for a ready connection (bounded by ctx).
	waitConn
	// retryNewConn waits like waitConn, and sends the call again on the next
	// connection when the current one drops under it. Only for calls Hermes
	// treats as idempotent.
	retryNewConn
)

// noResult discards a call's result, whatever its shape.
type noResult struct{}

func (*noResult) UnmarshalJSON([]byte) error { return nil }

// sessionCall calls method with the params made for the Bot Chat's session
// id, on a connection got by pol, and decodes its result. Errors are wrapped
// as "method: …".
func sessionCall[P, R any](ctx context.Context, a *Agent, pol callPolicy, method string, params func(sid string) P) (R, error) {
	var prev *Conn
	for {
		var res R
		c, sid, err := a.conn(ctx, pol, prev)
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

// conn is a ready connection other than not, and the Bot Chat's id. With
// noWait it fails with ErrNotConnected while there is none; otherwise it
// waits for one.
func (a *Agent) conn(ctx context.Context, pol callPolicy, not *Conn) (*Conn, string, error) {
	for {
		a.mu.Lock()
		c, id, ch := a.cur, a.botChat, a.curChanged
		a.mu.Unlock()
		if c != nil && c != not {
			return c, id, nil
		}
		if pol == noWait {
			return nil, "", ErrNotConnected
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return nil, "", ctx.Err()
		}
	}
}

// SubmitResult is Hermes's receipt for a submitted message.
type SubmitResult struct {
	// AdmissionID identifies the message in Hermes's queue and turn events.
	AdmissionID string
	// Queued is true when Hermes put the message behind a running turn
	// (a session that is idle runs it at once and reports false).
	Queued bool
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
	res, err := sessionCall[promptSubmitParams, promptSubmitResult](ctx, a, retryNewConn, "prompt.submit", func(sid string) promptSubmitParams {
		return promptSubmitParams{SessionID: sid, Text: text, SubmissionID: idempotencyKey, Queued: true}
	})
	if err != nil {
		return SubmitResult{}, err
	}
	return SubmitResult{AdmissionID: res.AdmissionID, Queued: res.Status == "queued"}, nil
}

const (
	transcriptMaxLimit = 500 // session.transcript's largest page
	historyMaxPages    = 20
	historySeekPages   = 50
	historyCacheMax    = 1000
)

var errCursorReset = errors.New("hermes transcript cursor was reset")

// History returns up to limit Bot Chat messages, oldest first. With before ==
// "" it returns the latest messages; otherwise the messages older than the
// message with ID before (an ID from an earlier History result).
// Only chat bubbles are returned: user and assistant rows with text.
func (a *Agent) History(ctx context.Context, before string, limit int) ([]RawMessage, error) {
	if limit <= 0 {
		limit = 50
	}
	c, sid, err := a.conn(ctx, waitConn, nil)
	if err != nil {
		return nil, fmt.Errorf("hermes history: %w", err)
	}
	msgs, err := a.history(ctx, c, sid, before, limit, true)
	if errors.Is(err, errCursorReset) {
		msgs, err = a.history(ctx, c, sid, before, limit, false)
	}
	return msgs, err
}

func (a *Agent) history(ctx context.Context, c *Conn, sid, before string, limit int, useCache bool) ([]RawMessage, error) {
	var out []RawMessage // oldest first
	cursor := ""
	if before != "" {
		key := sid + "\x00" + before
		a.mu.Lock()
		cached, ok := a.pages[key]
		if !useCache {
			delete(a.pages, key)
			ok = false
		}
		a.mu.Unlock()
		if ok {
			cursor = cached
		} else {
			// Unknown position (e.g. after a restart): walk back from the
			// latest page to the message.
			found := false
			for i := 0; i < historySeekPages && !found; i++ {
				msgs, next, err := a.transcriptPage(ctx, c, sid, cursor, transcriptMaxLimit)
				if err != nil {
					return nil, err
				}
				for j, m := range msgs {
					if m.ID == before {
						out, found = msgs[:j], true
						break
					}
				}
				cursor = next
				if cursor == "" {
					break
				}
			}
			if !found {
				return nil, nil
			}
			if len(out) >= limit {
				// Trimmed: no cursor lines up with the oldest returned
				// message, so the next page will seek again.
				return out[len(out)-limit:], nil
			}
			if cursor == "" {
				return out, nil
			}
		}
	}
	for i := 0; len(out) < limit && i < historyMaxPages; i++ {
		want := min(limit-len(out), transcriptMaxLimit)
		msgs, next, err := a.transcriptPage(ctx, c, sid, cursor, want)
		if err != nil {
			return nil, err
		}
		out = append(msgs, out...)
		cursor = next
		if cursor == "" {
			break
		}
	}
	if len(out) > 0 && cursor != "" {
		a.mu.Lock()
		if len(a.pages) >= historyCacheMax {
			a.pages = map[string]string{}
		}
		a.pages[sid+"\x00"+out[0].ID] = cursor
		a.mu.Unlock()
	}
	return out, nil
}

// transcriptPage fetches one session.transcript page (order "latest", so the
// cursor walks back in time) and returns its chat bubbles oldest first and
// the cursor of the next older page ("" at the start of the transcript).
func (a *Agent) transcriptPage(ctx context.Context, c *Conn, sid, cursor string, limit int) ([]RawMessage, string, error) {
	var res transcriptResult
	var raw struct {
		Reset bool `json:"reset"`
	}
	var body json.RawMessage
	if err := c.Call(ctx, "session.transcript", transcriptParams{
		SessionID: sid, Order: "latest", Limit: limit, Cursor: cursor,
	}, &body); err != nil {
		return nil, "", fmt.Errorf("session.transcript: %w", err)
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, "", fmt.Errorf("decode session.transcript: %w", err)
	}
	_ = json.Unmarshal(body, &raw)
	if cursor != "" && raw.Reset {
		return nil, "", errCursorReset
	}
	var msgs []RawMessage
	for _, r := range res.Rows {
		if m, ok := r.bubble(); ok {
			msgs = append(msgs, m)
		}
	}
	next := res.NextCursor
	if len(res.Rows) == 0 {
		next = ""
	}
	return msgs, next, nil
}

// bubble converts a transcript row to a chat message; tool rows, compaction
// markers, assistant rows without text (tool calls) and the user rows Hermes
// writes for automation turns (wake-ups after background work, which live
// show only their reply) are not bubbles.
func (r transcriptRow) bubble() (RawMessage, bool) {
	if (r.Role != "user" && r.Role != "assistant") || (r.RowKind != "" && r.RowKind != "message") ||
		(r.Role == "user" && r.DisplayKind != "") {
		return RawMessage{}, false
	}
	var text string
	if json.Unmarshal(r.Text, &text) != nil || text == "" {
		return RawMessage{}, false
	}
	var id json.Number
	if json.Unmarshal(r.RowID, &id) != nil || id == "" {
		var s string
		if json.Unmarshal(r.RowID, &s) != nil || s == "" {
			return RawMessage{}, false
		}
		id = json.Number(s)
	}
	sec := int64(r.Timestamp)
	m := RawMessage{
		ID:        id.String(),
		Role:      r.Role,
		Text:      text,
		CreatedAt: time.Unix(sec, int64((r.Timestamp-float64(sec))*1e9)).UTC(),
	}
	if r.DisplayMetadata != nil {
		m.SubmissionID = r.DisplayMetadata.SubmissionID
	}
	return m, true
}
