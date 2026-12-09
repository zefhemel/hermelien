package hermes

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// The session catalog: every Hermes session of the agent, listed from the
// live (mounted) and stored (closed) scopes, read by transcript without
// attaching, and archived.

const (
	// liveListLimit is how many mounted sessions the first page lists.
	liveListLimit = 200
	// storedListLimit is a stored page's size when the query names none.
	storedListLimit = 50
)

// Local refusals of ArchiveSession: no RPC is sent.
var (
	// ErrHomeChat: the Bot Chat is never archived (Hermelien would mint a
	// new one).
	ErrHomeChat = errors.New("hermes: the Bot Chat can't be archived")
	// ErrChatRunning: a chat with a running turn is not archived. Only an
	// open chat's turn is known locally (from its session.info events).
	ErrChatRunning = errors.New("hermes: the chat has a running turn")
)

// SessionQuery selects a page of the catalog. Query filters by title (and,
// for mounted sessions, id); Cursor is a previous page's Next ("" for the
// first page); Limit is the stored page's size (0: 50).
type SessionQuery struct {
	Query, Cursor string
	Limit         int
}

// SessionSummary is one session of the agent.
type SessionSummary struct {
	// ID names the session (the lineage tip); RootID is its lineage root.
	ID, RootID, Title, Preview, LastReply, Source string
	StartedAt, LastActiveAt                       time.Time
	Messages                                      int
	// Running: a turn is executing (known for mounted sessions only).
	Running bool
	// Home: the Bot Chat. Open: Hermelien holds a subscription now.
	Home, Open bool
	// ReadOnly: a messaging-lane session (see IsLocalSource).
	ReadOnly bool
	// Revision is the last known revision, for archive (0 if unknown).
	Revision int64
}

// SessionPage is one page of the catalog, the Bot Chat first on the first
// page, the rest newest first. Next continues it ("" at the end).
type SessionPage struct {
	Sessions []SessionSummary
	Next     string
}

// IsLocalSource reports whether a session started in a local app
// (Desktop, the terminal UI, the CLI, a GUI client), where Hermelien may
// write. Messaging lanes (telegram, discord, …) are not, and neither is an
// unknown or missing source (fail closed).
func IsLocalSource(source string) bool {
	switch strings.ToLower(source) {
	case "desktop", "local", "gui", "tui", "terminal", "cli":
		return true
	}
	return false
}

// Sessions lists a page of the agent's sessions. The first page (no
// Cursor) merges the live and stored scopes by lineage root, takes Running
// from live only and puts the Bot Chat on top; later pages continue the
// stored scope. With a Query, stored sessions are Hermes's answer to it and
// live ones are filtered here by title or id. Hidden sessions are left out.
// A chat Hermelien holds open is Open, and its Running and Revision come
// from its own events.
func (a *Agent) Sessions(ctx context.Context, q SessionQuery) (SessionPage, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = storedListLimit
	}
	home := a.BotChatID()
	stored, err := a.listSessions(ctx, sessionListParams{Scope: "stored", Picker: true, Limit: limit, Query: q.Query, Cursor: q.Cursor})
	if err != nil {
		return SessionPage{}, fmt.Errorf("hermes sessions: %w", err)
	}
	page := SessionPage{Next: stored.NextCursor}
	byRoot := map[string]int{} // root → index in rows
	var rows []SessionSummary
	add := func(r sessionRow, live bool) {
		s := r.summary()
		if r.Hidden || s.ID == "" || s.ID == home || s.RootID == home {
			return
		}
		if !live {
			s.Running = false // stored rows' running isn't a turn
		}
		if i, ok := byRoot[s.RootID]; ok {
			rows[i] = rows[i].merge(s)
			return
		}
		byRoot[s.RootID] = len(rows)
		rows = append(rows, s)
	}
	if q.Cursor == "" {
		live, err := a.listSessions(ctx, sessionListParams{Scope: "live", Picker: true, Limit: liveListLimit})
		if err != nil {
			return SessionPage{}, fmt.Errorf("hermes sessions: %w", err)
		}
		for _, r := range live.Sessions {
			if q.Query == "" || r.matches(q.Query) {
				add(r, true)
			}
		}
	}
	for _, r := range stored.Sessions {
		add(r, false)
	}
	a.link.markOpen(rows)
	slices.SortStableFunc(rows, func(x, y SessionSummary) int { return y.activeAt().Compare(x.activeAt()) })
	if q.Cursor == "" && home != "" && (q.Query == "" || matchesQuery(q.Query, botChatTitle, home)) {
		page.Sessions = append(page.Sessions, SessionSummary{ID: home, RootID: home, Title: botChatTitle, Home: true, Open: true})
	}
	page.Sessions = append(page.Sessions, rows...)
	return page, nil
}

// listSessions makes one picker session.list on the current connection,
// waiting for one (bounded by ctx).
func (a *Agent) listSessions(ctx context.Context, p sessionListParams) (sessionPickerResult, error) {
	var res sessionPickerResult
	c, _, err := a.link.conn(ctx, waitConn, nil)
	if err != nil {
		return res, err
	}
	if err := c.Call(ctx, "session.list", p, &res); err != nil {
		return res, fmt.Errorf("session.list: %w", err)
	}
	return res, nil
}

// summary is the row as a catalog entry; the live merge sets Running.
func (r sessionRow) summary() SessionSummary {
	return SessionSummary{
		ID:           cmp.Or(r.ResolvedID, r.SessionID, r.ID),
		RootID:       cmp.Or(r.ID, r.SessionID, r.ResolvedID),
		Title:        r.Title,
		Preview:      r.Preview,
		LastReply:    r.LastReply,
		Source:       r.Source,
		StartedAt:    time.Time(r.StartedAt),
		LastActiveAt: time.Time(r.LastActiveAt),
		Messages:     r.MessageCount,
		Running:      r.Running,
		ReadOnly:     !IsLocalSource(r.Source),
	}
}

// merge folds o, a row of the same lineage listed later (stored after
// live), into s: s's fields win, o fills those s lacks, and the newer
// activity counts.
func (s SessionSummary) merge(o SessionSummary) SessionSummary {
	s.Title = cmp.Or(s.Title, o.Title)
	s.Preview = cmp.Or(s.Preview, o.Preview)
	s.LastReply = cmp.Or(s.LastReply, o.LastReply)
	if s.Source == "" {
		s.Source, s.ReadOnly = o.Source, o.ReadOnly
	}
	if s.StartedAt.IsZero() {
		s.StartedAt = o.StartedAt
	}
	if o.LastActiveAt.After(s.LastActiveAt) {
		s.LastActiveAt = o.LastActiveAt
	}
	s.Messages = max(s.Messages, o.Messages)
	return s
}

// activeAt is when the session was last active, else when it started.
func (s SessionSummary) activeAt() time.Time {
	if s.LastActiveAt.IsZero() {
		return s.StartedAt
	}
	return s.LastActiveAt
}

// matches reports whether a live row matches query by title or any id.
func (r sessionRow) matches(query string) bool {
	return matchesQuery(query, r.Title, r.ID, r.SessionID, r.ResolvedID)
}

// matchesQuery reports whether any of fields contains query, ignoring case.
func matchesQuery(query string, fields ...string) bool {
	q := strings.ToLower(query)
	for _, f := range fields {
		if f != "" && strings.Contains(strings.ToLower(f), q) {
			return true
		}
	}
	return false
}

// SessionTranscript returns up to limit chat bubbles of session sid ("" is
// the Bot Chat), oldest first: the latest with before == "", otherwise
// those older than the message with ID before. It reads without attaching.
func (a *Agent) SessionTranscript(ctx context.Context, sid, before string, limit int) ([]RawMessage, error) {
	if limit <= 0 {
		limit = 50
	}
	c, home, err := a.link.conn(ctx, waitConn, nil)
	if err != nil {
		return nil, fmt.Errorf("hermes transcript: %w", err)
	}
	return a.pager.history(ctx, c, cmp.Or(sid, home), before, limit)
}

// ArchiveSession archives (or, with archived false, unarchives) session
// sid. requestID is the mutation's idempotency key ("" makes one). The
// first try expects the open chat's last known revision, else 0; revisions
// rise with every turn, so a revision_conflict is expected, and it is
// retried once with the revision the conflict names. The Bot Chat is
// refused (ErrHomeChat), and so is an open chat whose turn runs
// (ErrChatRunning); another open chat is closed first (CloseChat, which
// reports nothing).
func (a *Agent) ArchiveSession(ctx context.Context, sid string, archived bool, requestID string) error {
	if sid == "" {
		return ErrHomeChat
	}
	c, home, err := a.link.conn(ctx, waitConn, nil)
	if err != nil {
		return fmt.Errorf("hermes archive: %w", err)
	}
	// Checked against the connection's Bot Chat: once connected its id is
	// known, so the Bot Chat can't slip through as an id not yet learnt.
	if sid == home {
		return ErrHomeChat
	}
	revision, running, open := a.link.openState(sid)
	if running {
		return ErrChatRunning
	}
	if open {
		if err := a.CloseChat(ctx, sid); err != nil {
			return fmt.Errorf("hermes archive: %w", err)
		}
	}
	if requestID == "" {
		requestID = newRequestID()
	}
	p := sessionMutateParams{
		SessionID: sid, RequestID: requestID, ExpectedRevision: revision,
		Operation: "archive", Payload: map[string]bool{"archived": archived},
	}
	err = c.Call(ctx, "session.mutate", p, nil)
	if rev, ok := conflictRevision(err); ok {
		// A new key: Hermes keys mutation receipts by request_id, so the
		// first key would answer the recorded conflict again.
		p.RequestID, p.ExpectedRevision = requestID+":retry", rev
		err = c.Call(ctx, "session.mutate", p, nil)
	}
	if err != nil {
		return fmt.Errorf("session.mutate: %w", err)
	}
	return nil
}

// CreateChat creates a new chat (session.create, untitled: Hermes titles it
// from its first message) and returns its id. Its source is the Bot Chat's,
// so it gets rich output too. requestID is the create's idempotency key
// ("" makes one): a retry with the same key answers with the same session.
// Hermes subscribes the connection to it as it creates it, but the Agent
// doesn't hold it open (its events are dropped) until OpenChat, which the
// first view or send of it does (Hermes reuses the subscription). A chat
// created but never opened stays subscribed until the connection drops.
func (a *Agent) CreateChat(ctx context.Context, requestID string) (string, error) {
	c, _, err := a.link.conn(ctx, waitConn, nil)
	if err != nil {
		return "", fmt.Errorf("hermes create: %w", err)
	}
	if requestID == "" {
		requestID = newRequestID()
	}
	return createSession(ctx, c, sessionCreateParams{
		FollowProfileConfig: true, Source: botChatSource, RequestID: requestID,
	})
}

// conflictRevision is the current revision a revision_conflict refusal
// names, and whether err is one that names it.
func conflictRevision(err error) (int64, bool) {
	e := asRPCError(err)
	if !e.HasReason("revision_conflict") {
		return 0, false
	}
	var d struct {
		Revision *int64 `json:"revision"`
	}
	if json.Unmarshal(e.Data, &d) != nil || d.Revision == nil {
		return 0, false
	}
	return *d.Revision, true
}

func newRequestID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
