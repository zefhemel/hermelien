package hermes

import (
	"context"
	"errors"
	"fmt"
)

// The handshake that opens the Bot Chat on a connection, and typed calls on
// the opened session. The Agent and cmd/hermes-probe share them, so the
// recordings the probe makes are what the Agent sends.

// ClientInfo is how a client announces itself (client.capabilities).
type ClientInfo struct {
	Name, Version, Kind string
	// ServerRequests: the client accepts server→client requests (a batch
	// clarify, sudo, …).
	ServerRequests bool
}

// Session is the Bot Chat opened on one connection. Its calls use that
// connection only; they neither wait for nor retry on another.
type Session struct {
	// ID is the Bot Chat's stored session id, used by every session call.
	ID string
	// Epoch, LastSeq and Generation are the replay epoch, last sequence
	// number and execution_generation of the last Resume.
	Epoch      string
	LastSeq    int64
	Generation int64
	// Revision is the session's revision at the last Resume (it rises with
	// every turn and mutation).
	Revision int64
	// CapabilitiesRefused is the gateway's refusal of client.capabilities
	// (nil when it accepted); the session works without it.
	CapabilitiesRefused error

	c *Conn
}

// sessionOn is session id on c, for calls outside a handshake.
func sessionOn(c *Conn, id string) *Session { return &Session{ID: id, c: c} }

// Conn is the connection the session was opened on.
func (s *Session) Conn() *Conn { return s.c }

// SessionOption configures OpenSession.
type SessionOption func(*sessionOptions)

type sessionOptions struct {
	beforeResume func(context.Context, *Session) error
}

// BeforeResume runs fn once the Bot Chat is found (s.ID is set) and before
// it is resumed; an error from fn ends OpenSession. A reconnecting client
// replays what it missed there: the authority treats session.events.since
// followed by session.resume as a reconnect.
func BeforeResume(fn func(ctx context.Context, s *Session) error) SessionOption {
	return func(o *sessionOptions) { o.beforeResume = fn }
}

// Announce sends client.capabilities. A refusal is an *RPCError (wrapped).
func Announce(ctx context.Context, c *Conn, info ClientInfo) error {
	if err := c.Call(ctx, "client.capabilities", clientCapabilitiesParams{
		ServerRequests: info.ServerRequests,
		Client:         clientInfo{Name: info.Name, Version: info.Version, Kind: info.Kind},
	}, nil); err != nil {
		return fmt.Errorf("client.capabilities: %w", err)
	}
	return nil
}

// OpenSession opens the Bot Chat on c: it announces the client (a refusal
// is kept in CapabilitiesRefused, not an error), finds the session titled
// "Bot Chat" or creates it, runs BeforeResume, and resumes the session.
// The snapshot is the session's state at the resume; its Gap is left
// false (the caller knows whether it lost events).
func OpenSession(ctx context.Context, c *Conn, info ClientInfo, opts ...SessionOption) (*Session, ResumeSnapshot, error) {
	var o sessionOptions
	for _, opt := range opts {
		opt(&o)
	}
	s := &Session{c: c}
	if err := Announce(ctx, c, info); err != nil {
		if asRPCError(err) == nil {
			return nil, ResumeSnapshot{}, err
		}
		s.CapabilitiesRefused = err
	}
	id, err := ensureBotChat(ctx, c)
	if err != nil {
		return nil, ResumeSnapshot{}, err
	}
	s.ID = id
	if o.beforeResume != nil {
		if err := o.beforeResume(ctx, s); err != nil {
			return nil, ResumeSnapshot{}, err
		}
	}
	snap, err := s.Resume(ctx)
	if err != nil {
		return nil, ResumeSnapshot{}, err
	}
	return s, snap, nil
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
	return createSession(ctx, c, sessionCreateParams{
		Title: botChatTitle, Hidden: true, FollowProfileConfig: true, Source: botChatSource,
	})
}

// createSession sends session.create and returns the id chats are named by
// (the stored id, else the runtime one).
func createSession(ctx context.Context, c *Conn, p sessionCreateParams) (string, error) {
	var res sessionCreateResult
	if err := c.Call(ctx, "session.create", p, &res); err != nil {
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

// Resume (re)subscribes the connection to the session (session.resume,
// without its messages) and records its position in s. The snapshot lists
// what is open; its Gap is false.
func (s *Session) Resume(ctx context.Context) (ResumeSnapshot, error) {
	var res sessionResumeResult
	if err := s.c.Call(ctx, "session.resume", sessionResumeParams{SessionID: s.ID, OmitMessages: true}, &res); err != nil {
		return ResumeSnapshot{}, fmt.Errorf("session.resume: %w", err)
	}
	s.Epoch, s.LastSeq, s.Generation = res.ReplayEpoch, res.LastSequence, int64(res.ExecutionGeneration)
	s.Revision = int64(res.Revision)
	var pending []PendingAdmission
	for _, p := range res.Pending {
		if p.AdmissionID != "" {
			pending = append(pending, p)
		}
	}
	return ResumeSnapshot{Prompts: res.openPrompts(s.ID), Running: res.Running, Pending: pending}, nil
}

// Submission is one prompt.submit.
type Submission struct {
	Text string
	// SubmissionID is the idempotency key (required): Hermes admits each
	// once.
	SubmissionID string
	// Queued waits for a running turn instead of applying the profile's
	// busy-input mode; an idle session runs it at once.
	Queued bool
	// ClarifyBatch asks for the turn's clarify questions as one batch
	// "clarify" server request.
	ClarifyBatch bool
}

func (sub Submission) params(sid string) promptSubmitParams {
	return promptSubmitParams{SessionID: sid, Text: sub.Text, SubmissionID: sub.SubmissionID, Queued: sub.Queued, ClarifyBatch: sub.ClarifyBatch}
}

func (r promptSubmitResult) receipt() SubmitResult {
	return SubmitResult{AdmissionID: r.AdmissionID, Queued: r.Status == "queued", Status: r.Status}
}

// Submit sends a prompt to the session.
func (s *Session) Submit(ctx context.Context, sub Submission) (SubmitResult, error) {
	var res promptSubmitResult
	if err := s.c.Call(ctx, "prompt.submit", sub.params(s.ID), &res); err != nil {
		return SubmitResult{}, fmt.Errorf("prompt.submit: %w", err)
	}
	return res.receipt(), nil
}

// EventsPage is one session.events.since answer.
type EventsPage struct {
	// Epoch is the replay epoch the page belongs to.
	Epoch string
	// Latest is the session's latest sequence number.
	Latest int64
	// Truncated: more events follow; ask again after the last one.
	Truncated bool
	// SnapshotRequired: the ring cannot continue from the position asked
	// for; resume instead.
	SnapshotRequired bool

	events       []sessionEvent
	openRequests []openRequest
}

// Events are the page's events, decoded, in order (AgentID and Cursor are
// left empty).
func (p *EventsPage) Events() []Event {
	out := make([]Event, 0, len(p.events))
	for _, ev := range p.events {
		out = append(out, decodeEvent(ev))
	}
	return out
}

// EventsSince asks for the session's events after lastSeen of epoch ("" to
// let the gateway pick).
func (s *Session) EventsSince(ctx context.Context, epoch string, lastSeen int64) (*EventsPage, error) {
	var res eventsSinceResult
	if err := s.c.Call(ctx, "session.events.since", eventsSinceParams{
		SessionID: s.ID, LastSeen: lastSeen, ReplayEpoch: epoch,
	}, &res); err != nil {
		return nil, fmt.Errorf("session.events.since: %w", err)
	}
	return &EventsPage{
		Epoch: res.epoch(), Latest: res.latest(), Truncated: res.Truncated, SnapshotRequired: res.SnapshotRequired,
		events: res.Events, openRequests: res.OpenRequests,
	}, nil
}

// TranscriptQuery selects a session.transcript page; zero fields are left
// out (the gateway's defaults).
type TranscriptQuery struct {
	Order  string // "latest" walks back in time; "oldest" forward
	Limit  int
	Cursor string // a previous page's Next
}

// TranscriptPage is one session.transcript answer.
type TranscriptPage struct {
	// Messages are the page's chat bubbles, in the transcript's order
	// (oldest first); see RawMessage.
	Messages []RawMessage
	// Next is the cursor of the following page ("" when there is none).
	Next string
	// Reset: the gateway no longer knows the cursor asked for and started
	// over.
	Reset bool
}

// Transcript reads one page of the session's stored transcript.
func (s *Session) Transcript(ctx context.Context, q TranscriptQuery) (TranscriptPage, error) {
	var res transcriptResult
	if err := s.c.Call(ctx, "session.transcript", transcriptParams{
		SessionID: s.ID, Order: q.Order, Limit: q.Limit, Cursor: q.Cursor,
	}, &res); err != nil {
		return TranscriptPage{}, fmt.Errorf("session.transcript: %w", err)
	}
	page := TranscriptPage{Next: res.NextCursor, Reset: res.Reset}
	if len(res.Rows) == 0 {
		page.Next = ""
	}
	page.Messages = pageBubbles(res.Rows)
	return page, nil
}

// respondParams are the params answering control prompt p (an approval or
// one clarify question) with value: the approval choice, or the clarify
// answer as EncodeClarifyAnswer renders it.
func respondParams(sid string, p OpenPrompt, value string) (method string, params any, err error) {
	switch p.Kind {
	case PromptApproval:
		return "approval.respond", approvalRespondParams{SessionID: sid, ExecutionGeneration: p.Generation, PromptID: p.ID, Choice: value}, nil
	case PromptClarify:
		return "clarify.respond", clarifyRespondParams{SessionID: sid, ExecutionGeneration: p.Generation, PromptID: p.ID, Answer: value}, nil
	}
	return "", nil, fmt.Errorf("hermes respond: %s prompts are not answered with a response", p.Kind)
}

// Respond answers control prompt p (its ID, Kind and Generation) with
// value: an approval's choice (once, always or deny), or a clarify
// question's answer as EncodeClarifyAnswer renders it.
func (s *Session) Respond(ctx context.Context, p OpenPrompt, value string) (AnswerResult, error) {
	method, params, err := respondParams(s.ID, p, value)
	if err != nil {
		return "", err
	}
	var res promptResponseResult
	err = s.c.Call(ctx, method, params, &res)
	if err != nil {
		err = fmt.Errorf("%s: %w", method, err)
	}
	return controlResult(method, res, err)
}

// Lock answers one question of a batch clarify server request (clarify.lock;
// it names the request, not the session) with answer as EncodeClarifyAnswer
// renders it. AnswerResolved means the answer was taken.
func (s *Session) Lock(ctx context.Context, requestID, questionID, answer string) (AnswerResult, error) {
	var res clarifyLockResult
	if err := s.c.Call(ctx, "clarify.lock", clarifyLockParams{
		RequestID: requestID, QuestionID: questionID, Answer: answer,
	}, &res); err != nil {
		return "", fmt.Errorf("clarify.lock: %w", err)
	}
	switch res.Status {
	case "ok":
		return AnswerResolved, nil
	case "expired":
		return AnswerExpired, nil
	}
	return "", fmt.Errorf("clarify.lock: unexpected status %q", res.Status)
}

// CancelQueued removes a waiting message (prompt.cancel).
func (s *Session) CancelQueued(ctx context.Context, admissionID string) (QueueResult, error) {
	err := s.c.Call(ctx, "prompt.cancel", queueControl(admissionID)(s.ID), nil)
	if err != nil {
		err = fmt.Errorf("prompt.cancel: %w", err)
	}
	return queueOutcome(err)
}

// SteerQueued hands a waiting message to the running turn
// (prompt.steer_queued).
func (s *Session) SteerQueued(ctx context.Context, admissionID string) (QueueResult, error) {
	err := s.c.Call(ctx, "prompt.steer_queued", queueControl(admissionID)(s.ID), nil)
	if err != nil {
		err = fmt.Errorf("prompt.steer_queued: %w", err)
	}
	return queueOutcome(err)
}
