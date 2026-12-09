package hermes

import (
	"encoding/json"
	"time"
)

// Raw Hermes payloads that Hermelien uses, as observed on the session-authority
// /api/ws path (docs/hermes-protocol-notes.md). Only the fields we read.

const (
	botChatTitle = "Bot Chat"
	// botChatSource is the session_create source label that maps to the
	// "desktop" platform hint (GFM, rich output).
	botChatSource = "gui"
)

type clientCapabilitiesParams struct {
	ServerRequests bool       `json:"server_requests"`
	Client         clientInfo `json:"client"`
}

type clientInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Kind    string `json:"kind"`
}

// sessionListParams: Title filters by exact title (the Bot Chat lookup);
// Limit caps the answer. Scope is "live" (mounted now) or "stored" (closed);
// Picker asks for the picker fields (last_active_at, preview, last_reply);
// Query searches titles; Cursor is a stored page's next_cursor. Zero fields
// are left out, so the Bot Chat lookup sends what the recordings hold.
type sessionListParams struct {
	Title         string `json:"title,omitempty"`
	IncludeHidden bool   `json:"include_hidden,omitempty"`
	Limit         int    `json:"limit,omitempty"`
	Scope         string `json:"scope,omitempty"`
	Picker        bool   `json:"picker,omitempty"`
	Query         string `json:"query,omitempty"`
	Cursor        string `json:"cursor,omitempty"`
}

// sessionPickerResult is a picker session.list answer (the catalog).
// NextCursor is null (so "") when the stored scope is exhausted.
type sessionPickerResult struct {
	Sessions   []sessionRow `json:"sessions"`
	NextCursor string       `json:"next_cursor"`
}

// sessionRow is one picker row. ID is the lineage root; ResolvedID (else
// SessionID) is the tip, the id a chat is named by. Running means "a turn
// is executing" only in the live scope.
type sessionRow struct {
	ID           string      `json:"id"`
	SessionID    string      `json:"session_id"`
	ResolvedID   string      `json:"resolved_id"`
	Title        string      `json:"title"`
	Preview      string      `json:"preview"`    // string or null
	LastReply    string      `json:"last_reply"` // string or null
	Source       string      `json:"source"`
	StartedAt    unixSeconds `json:"started_at"`
	LastActiveAt unixSeconds `json:"last_active_at"`
	MessageCount int         `json:"message_count"`
	Running      bool        `json:"running"`
	Hidden       bool        `json:"hidden"`
}

// sessionMutateParams is a session.mutate (archive: Payload
// {"archived": bool}). ExpectedRevision is required, so never left out.
type sessionMutateParams struct {
	SessionID        string `json:"session_id"`
	RequestID        string `json:"request_id"`
	ExpectedRevision int64  `json:"expected_revision"`
	Operation        string `json:"operation"`
	Payload          any    `json:"payload"`
}

type sessionListResult struct {
	Sessions []listedSession `json:"sessions"`
}

type listedSession struct {
	ID         string `json:"id"`
	SessionID  string `json:"session_id"`
	ResolvedID string `json:"resolved_id"`
	Title      string `json:"title"`
}

// sessionCreateParams: an empty Title is left out (Hermes titles the
// session from its first message); RequestID makes a retried create answer
// with the session the first attempt made.
type sessionCreateParams struct {
	Title               string `json:"title,omitempty"`
	Hidden              bool   `json:"hidden"`
	FollowProfileConfig bool   `json:"follow_profile_config"`
	Source              string `json:"source"`
	RequestID           string `json:"request_id,omitempty"`
}

type sessionCreateResult struct {
	SessionID       string `json:"session_id"`
	StoredSessionID string `json:"stored_session_id"`
}

type sessionResumeParams struct {
	SessionID    string `json:"session_id"`
	OmitMessages bool   `json:"omit_messages"`
}

type sessionResumeResult struct {
	SessionID       string             `json:"session_id"`
	StoredSessionID string             `json:"stored_session_id"`
	LastSequence    int64              `json:"last_sequence"`
	ReplayEpoch     string             `json:"replay_epoch"`
	Revision        jsonInt            `json:"revision"`
	Running         bool               `json:"running"`
	Pending         []PendingAdmission `json:"pending"`

	ExecutionGeneration jsonInt           `json:"execution_generation"`
	Prompts             []json.RawMessage `json:"prompts"`       // open controls, shaped like their events' payloads
	OpenRequests        []openRequest     `json:"open_requests"` // open server requests
	PendingConnection   json.RawMessage   `json:"pending_connection"`
}

// sessionDetachParams are session.detach's: without end_reason it is a
// viewer leaving, not the session ending.
type sessionDetachParams struct {
	SessionID string `json:"session_id"`
}

type eventsSinceParams struct {
	SessionID   string `json:"session_id"`
	LastSeen    int64  `json:"last_seen"`
	ReplayEpoch string `json:"replay_epoch,omitempty"`
}

type eventsSinceResult struct {
	Events           []sessionEvent `json:"events"`
	LatestSeq        int64          `json:"latest_seq"`
	LastSequence     int64          `json:"last_sequence"`
	Epoch            string         `json:"epoch"`
	ReplayEpoch      string         `json:"replay_epoch"`
	Truncated        bool           `json:"truncated"`
	SnapshotRequired bool           `json:"snapshot_required"`
	OpenRequests     []openRequest  `json:"open_requests"`
}

func (r eventsSinceResult) epoch() string {
	if r.ReplayEpoch != "" {
		return r.ReplayEpoch
	}
	return r.Epoch
}

func (r eventsSinceResult) latest() int64 {
	if r.LatestSeq != 0 {
		return r.LatestSeq
	}
	return r.LastSequence
}

// sessionEvent is the params object of an "event" notification, and one entry
// of session.events.since's events array.
type sessionEvent struct {
	Type        string          `json:"type"`
	SessionID   string          `json:"session_id"`
	Seq         int64           `json:"seq"`
	ReplayEpoch string          `json:"replay_epoch"`
	AdmissionID string          `json:"admission_id"`
	Payload     json.RawMessage `json:"payload"`
	// ExecutionGeneration is the turn's generation (a number, or null).
	ExecutionGeneration jsonInt `json:"execution_generation"`
}

// generation is the event's execution_generation, from its params or, when
// absent there, its payload.
func (e sessionEvent) generation() int64 {
	if g := int64(e.ExecutionGeneration); g != 0 {
		return g
	}
	var pl struct {
		ExecutionGeneration jsonInt `json:"execution_generation"`
	}
	if json.Unmarshal(e.Payload, &pl) != nil {
		return 0
	}
	return int64(pl.ExecutionGeneration)
}

type promptSubmitParams struct {
	SessionID    string `json:"session_id"`
	Text         string `json:"text"`
	SubmissionID string `json:"submission_id"`
	// Queued asks Hermes to wait for a running turn instead of applying the
	// profile's busy-input mode; an idle session runs it at once.
	Queued bool `json:"queued,omitempty"`
	// ClarifyBatch asks for clarify questions as one batch server request.
	ClarifyBatch bool `json:"clarify_batch,omitempty"`
}

type promptSubmitResult struct {
	AdmissionID string `json:"admission_id"`
	Status      string `json:"status"`
}

// queueControlParams are the params of prompt.cancel and prompt.steer_queued.
type queueControlParams struct {
	SessionID   string `json:"session_id"`
	AdmissionID string `json:"admission_id"`
}

type transcriptParams struct {
	SessionID string `json:"session_id"`
	Order     string `json:"order,omitempty"`
	Limit     int    `json:"limit,omitempty"`
	Cursor    string `json:"cursor,omitempty"`
}

type transcriptResult struct {
	Rows       []transcriptRow `json:"rows"`
	NextCursor string          `json:"next_cursor"`
	Reset      bool            `json:"reset"`
}

type transcriptRow struct {
	Role      string          `json:"role"`
	Text      json.RawMessage `json:"text"` // string or null
	Timestamp unixSeconds     `json:"timestamp"`
	RowID     jsonID          `json:"row_id"` // number, string or null
	RowKind   string          `json:"row_kind"`
	// DisplayKind marks an automation turn's user row (e.g.
	// "async_delegation_complete", "process_complete"): Hermes wrote it.
	DisplayKind     string `json:"display_kind"`
	DisplayMetadata *struct {
		SubmissionID string `json:"submission_id"`
		DisplayText  string `json:"display_text"` // a wake-up row's line naming the finished work
	} `json:"display_metadata"`
	// A tool row's tool name, short context and call id (its args and
	// content, the tool's input and output, are never read).
	Name       string `json:"name"`
	Context    string `json:"context"`
	ToolCallID string `json:"tool_call_id"`
	// Labels name the tool when Name is Hermes's generic "tool_call".
	Labels []struct {
		Name string `json:"name"`
	} `json:"labels"`
}

// Answers to prompts: exactly the keys the authority accepts.

type approvalRespondParams struct {
	SessionID           string `json:"session_id"`
	ExecutionGeneration int64  `json:"execution_generation"`
	PromptID            string `json:"prompt_id"`
	Choice              string `json:"choice"`
}

type clarifyRespondParams struct {
	SessionID           string `json:"session_id"`
	ExecutionGeneration int64  `json:"execution_generation"`
	PromptID            string `json:"prompt_id"`
	Answer              string `json:"answer"`
}

type promptResponseResult struct {
	Status   string `json:"status"`
	PromptID string `json:"prompt_id"`
}

// clarifyLockParams carries no session_id: the contract refuses unknown keys.
type clarifyLockParams struct {
	RequestID  string `json:"request_id"`
	QuestionID string `json:"question_id"`
	Answer     string `json:"answer"`
}

type clarifyLockResult struct {
	Status    string   `json:"status"`
	Remaining []string `json:"remaining"`
}

// The wire types below decode leniently: null, a missing field or a value of
// the wrong kind leaves the zero value and is never an error.

// jsonID is an identifier Hermes sends as a number or a string: a string
// decodes to its text, a number to its literal (1.0 stays "1.0"); null or
// any other kind leaves it as it was ("" in a fresh value).
type jsonID string

func (id *jsonID) UnmarshalJSON(b []byte) error {
	var s string
	var n json.Number
	if json.Unmarshal(b, &s) == nil {
		*id = jsonID(s)
	} else if json.Unmarshal(b, &n) == nil {
		*id = jsonID(n)
	}
	return nil
}

// unixSeconds is a Unix time in seconds, with a fraction; 0, null or
// anything else is the zero time. Convert with time.Time(u).
type unixSeconds time.Time

func (u *unixSeconds) UnmarshalJSON(b []byte) error {
	var f float64
	if json.Unmarshal(b, &f) != nil || f <= 0 {
		return nil
	}
	sec := int64(f)
	*u = unixSeconds(time.Unix(sec, int64((f-float64(sec))*1e9)).UTC())
	return nil
}

// jsonInt is an integer Hermes sends as a number or a numeric string; 0 for
// null or anything else.
type jsonInt int64

func (n *jsonInt) UnmarshalJSON(b []byte) error {
	var num json.Number
	if json.Unmarshal(b, &num) != nil {
		var s string
		if json.Unmarshal(b, &s) != nil {
			return nil
		}
		num = json.Number(s)
	}
	if i, err := num.Int64(); err == nil {
		*n = jsonInt(i)
	} else if f, err := num.Float64(); err == nil {
		*n = jsonInt(f)
	}
	return nil
}
