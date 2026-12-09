package hermes

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
)

// Typed session events. decodeEvent is the one place that reads a Hermes
// event's payload (docs/hermes-protocol-notes.md, "Turn events", "Prompts,
// server requests and background work"); consumers switch on Event.Body.

// EventBody is what an Event says: one of MessageStart, WakeUp, MessageDelta,
// MessageComplete, ThinkingDelta, ToolCall, BackgroundStarted, SessionInfo,
// SubagentEvent, TodoList, PromptOpened, PromptClosed, ResumeSnapshot, Resync,
// ChatClosed, SessionsChanged or Unknown.
type EventBody interface{ isEvent() }

// MessageStart: a turn starts (message.start).
type MessageStart struct{}

// WakeUp: a turn starts that Hermes began because background work finished
// (a message.start with display_kind process_complete or
// async_delegation_complete). Exactly one of Process and Delegation is set.
type WakeUp struct {
	Process    *ProcEnd
	Delegation *DelegEnd
}

// ProcEnd is a background command that finished.
type ProcEnd struct {
	ProcID   string // "proc_…"; "" when the wake-up text does not name it
	Command  string
	ExitCode *int // nil when the wake-up text gives none
}

// DelegEnd is a background delegation that finished.
type DelegEnd struct {
	ID string // "deleg_…"; "" when the wake-up text does not name it
	// Interrupted: it was stopped before it finished (Hermes's
	// "Subagent Task Interrupted"); otherwise it completed.
	Interrupted bool
	Text        string // the delegation's goal
}

// MessageDelta is a chunk of a turn's reply text (message.delta).
type MessageDelta struct {
	Text string
	// Boundary: the chunk is a segment boundary (Hermes sent text null);
	// Text is empty.
	Boundary bool
	// Segment numbers the reply's text segments (split by tool calls).
	Segment int
	// Offset is how many UTF-16 units of the segment were sent before this
	// chunk (nil when Hermes did not say).
	Offset *int
}

// Outcome is how a turn's admission ended.
type Outcome int

const (
	OutcomeCompleted Outcome = iota
	OutcomeFailed
	// OutcomeCancelled: cancelled, while waiting in the queue or while
	// running.
	OutcomeCancelled
	// OutcomeSteered: a waiting message handed to the running turn; it runs
	// no turn of its own.
	OutcomeSteered
)

// MessageComplete: an admission ended (message.complete).
type MessageComplete struct {
	Outcome Outcome
	// Text is the reply's final text ("" keeps what streamed). For a turn
	// that did not complete it is the partial text Hermes kept, if any.
	Text string
	// Failed: the admission did not complete (it failed, or was cancelled
	// or steered); Text is what it wrote before it ended.
	Failed bool
}

// ThinkingDelta is a chunk of the model's thinking line (thinking.delta).
type ThinkingDelta struct{ Text string }

// ToolCall is a tool call starting or finishing (tool.start, tool.complete).
type ToolCall struct {
	ID      string
	Name    string
	Context string // what it works on, as Hermes summarizes it
	// Done: it finished (tool.complete); Failed and DurationS say how.
	Done      bool
	Failed    bool
	DurationS *float64
}

// BackgroundStarted is a finished tool call that started a command in the
// background (the terminal tool with background:true).
type BackgroundStarted struct {
	Tool    ToolCall
	ProcID  string // "proc_…"
	Command string
}

// SessionInfo is the session's state (session.info). A partial session.info
// leaves out what did not change.
type SessionInfo struct {
	Running *bool               // nil: not reported
	Pending *[]PendingAdmission // nil: not reported
}

// SubagentPhase says what a SubagentEvent reports.
type SubagentPhase int

const (
	SubagentStarted  SubagentPhase = iota + 1 // subagent.spawn_requested, subagent.start
	SubagentTool                              // subagent.tool
	SubagentComplete                          // subagent.complete
)

// SubagentEvent is progress of a delegated subagent.
type SubagentEvent struct {
	Phase        SubagentPhase
	ID           string
	Goal         string
	DelegationID string
	ToolName     string
	ToolPreview  string
	Text         string
	Status       SubagentStatus // SubagentComplete: how it ended
	Summary      string
}

// SubagentStatus is a subagent's status, normalised from Hermes's word
// (subagent.complete's status, subagent.list's status).
type SubagentStatus int

const (
	// SubagentStatusOther: not given, or a word Hermelien does not know.
	SubagentStatusOther       SubagentStatus = iota
	SubagentStatusRunning                    // "running"
	SubagentStatusCompleted                  // "completed"
	SubagentStatusInterrupted                // "interrupted"
	SubagentStatusFailed                     // "failed", "error", "timeout"
)

func (s SubagentStatus) String() string {
	switch s {
	case SubagentStatusRunning:
		return "running"
	case SubagentStatusCompleted:
		return "completed"
	case SubagentStatusInterrupted:
		return "interrupted"
	case SubagentStatusFailed:
		return "failed"
	}
	return "other"
}

func subagentStatus(word string) SubagentStatus {
	switch word {
	case "running":
		return SubagentStatusRunning
	case "completed":
		return SubagentStatusCompleted
	case "interrupted":
		return SubagentStatusInterrupted
	case "failed", "error", "timeout":
		return SubagentStatusFailed
	}
	return SubagentStatusOther
}

// TodoList is a turn's checklist (todo.updated).
type TodoList struct{ Todos []Todo }

// Todo is one checklist item.
type Todo struct {
	ID, Content string
	Status      TodoStatus
}

// TodoStatus is a checklist item's status, normalised from Hermes's word.
type TodoStatus int

const (
	TodoOther      TodoStatus = iota // "cancelled", or a word Hermelien does not know
	TodoPending                      // "pending"
	TodoInProgress                   // "in_progress"
	TodoCompleted                    // "completed"
)

func (s TodoStatus) String() string {
	switch s {
	case TodoPending:
		return "pending"
	case TodoInProgress:
		return "in_progress"
	case TodoCompleted:
		return "completed"
	}
	return "other"
}

func todoStatus(word string) TodoStatus {
	switch word {
	case "pending":
		return TodoPending
	case "in_progress":
		return TodoInProgress
	case "completed":
		return TodoCompleted
	}
	return TodoOther
}

// PromptOpened: a prompt is open (approval.request, clarify.request,
// connection.request, or a server request the translator should show; a
// server request's event is synthetic, without Cursor, and the request may
// also appear in a later ResumeSnapshot with the same ID).
type PromptOpened struct{ Prompt OpenPrompt }

// CloseReason is why a prompt closed (PromptClosed.Reason). The zero value
// is unset: decoding always picks one of the constants.
type CloseReason int

const (
	// CloseCancelled: withdrawn for another reason (a request.cancel for
	// shutdown, session_closed, or a reason Hermelien does not know).
	CloseCancelled CloseReason = iota + 1
	// CloseSettled: approval.settled / clarify.settled; answered by some
	// client, or its wait ran out.
	CloseSettled
	CloseResolved    // answered
	CloseTimeout     // its wait ran out
	CloseInterrupted // its turn was stopped
)

func (r CloseReason) String() string {
	switch r {
	case CloseCancelled:
		return "cancelled"
	case CloseSettled:
		return "settled"
	case CloseResolved:
		return "resolved"
	case CloseTimeout:
		return "timeout"
	case CloseInterrupted:
		return "interrupted"
	}
	return "unset"
}

// cancelReason normalises a request.cancel reason.
func cancelReason(word string) CloseReason {
	switch word {
	case "resolved":
		return CloseResolved
	case "timeout":
		return CloseTimeout
	case "interrupted":
		return CloseInterrupted
	}
	return CloseCancelled
}

// PromptClosed: a prompt is no longer open (approval.settled,
// clarify.settled, request.cancel, a settled connection.update).
type PromptClosed struct {
	ID     string // the prompt's OpenPrompt.ID
	Reason CloseReason
}

// ResumeSnapshot is a synthetic event emitted after every (re)resume of the
// Bot Chat: the session's state at that moment.
type ResumeSnapshot struct {
	// Prompts lists every open prompt (session.resume's prompts,
	// open_requests and pending_connection); the list is authoritative: a
	// prompt not in it is no longer open.
	Prompts []OpenPrompt
	// Gap is set when events may be missing before it: the first resume
	// since the agent started (nothing replays what happened while it was
	// down) or one after a Resync.
	Gap bool
	// Running and Pending say which turns the session still runs or queues;
	// a consumer reconciles the rest with History.
	Running bool
	Pending []PendingAdmission
}

// Resync is a synthetic event: the agent could not replay everything that
// happened while it was disconnected (the session's replay ring moved on,
// its replay epoch changed, or the Bot Chat itself changed). Events may be
// missing; consumers should reconcile with History. A Resync has no Cursor.
type Resync struct{}

// ChatClosed is a synthetic event: the Agent closed an open chat that its
// caller did not close (CloseChat and ArchiveSession report nothing).
// Reason is "unreachable" (its resume failed on a reconnect) or "archived"
// (it was archived elsewhere).
type ChatClosed struct{ Reason string }

// SessionsChanged: the agent's list of sessions changed (the global
// sessions.changed, which names no session; it fires several times a turn).
type SessionsChanged struct{}

// Unknown is an event Hermelien does not use (agent.step, session.usage, …),
// or a malformed one of a kind it does use.
type Unknown struct{ Kind string }

func (MessageStart) isEvent()      {}
func (WakeUp) isEvent()            {}
func (MessageDelta) isEvent()      {}
func (MessageComplete) isEvent()   {}
func (ThinkingDelta) isEvent()     {}
func (ToolCall) isEvent()          {}
func (BackgroundStarted) isEvent() {}
func (SessionInfo) isEvent()       {}
func (SubagentEvent) isEvent()     {}
func (TodoList) isEvent()          {}
func (PromptOpened) isEvent()      {}
func (PromptClosed) isEvent()      {}
func (ResumeSnapshot) isEvent()    {}
func (Resync) isEvent()            {}
func (ChatClosed) isEvent()        {}
func (SessionsChanged) isEvent()   {}
func (Unknown) isEvent()           {}

// DecodeEvent decodes one session event: the params of an "event"
// notification, or an entry of session.events.since's events. AgentID and
// Cursor are left empty (an Agent sets them); params that are not a session
// event decode to Unknown.
func DecodeEvent(params json.RawMessage) Event {
	var ev sessionEvent
	if json.Unmarshal(params, &ev) != nil {
		return Event{Body: Unknown{}}
	}
	return decodeEvent(ev)
}

// decodeEvent decodes a session event's payload into its typed body.
func decodeEvent(ev sessionEvent) Event {
	e := Event{AdmissionID: ev.AdmissionID, Generation: ev.generation()}
	e.Body = decodeBody(ev.Type, ev.Payload, e.Generation)
	if e.Body == nil {
		e.Body = Unknown{Kind: ev.Type}
	}
	return e
}

// decodeBody is the typed body of a payload of kind, or nil when the kind is
// not one Hermelien uses or the payload is malformed.
func decodeBody(kind string, raw json.RawMessage, gen int64) EventBody {
	switch kind {
	case "message.start":
		return decodeStart(raw)
	case "message.delta":
		var p struct {
			Text    *string `json:"text"` // null marks a segment boundary
			Segment int     `json:"segment"`
			Offset  *int    `json:"offset"`
		}
		if json.Unmarshal(raw, &p) != nil {
			return nil
		}
		d := MessageDelta{Boundary: p.Text == nil, Segment: p.Segment, Offset: p.Offset}
		if p.Text != nil {
			d.Text = *p.Text
		}
		return d
	case "message.complete":
		return decodeComplete(raw)
	case "thinking.delta":
		var p struct {
			Text string `json:"text"`
		}
		if json.Unmarshal(raw, &p) != nil {
			return nil
		}
		return ThinkingDelta{Text: p.Text}
	case "tool.start", "tool.complete":
		return decodeTool(kind == "tool.complete", raw)
	case "session.info":
		var p struct {
			Running *bool               `json:"running"`
			Pending *[]PendingAdmission `json:"pending"`
		}
		if json.Unmarshal(raw, &p) != nil {
			return nil
		}
		return SessionInfo{Running: p.Running, Pending: p.Pending}
	case "subagent.spawn_requested", "subagent.start", "subagent.tool", "subagent.complete":
		return decodeSubagent(kind, raw)
	case "todo.updated":
		var p struct {
			Todos []struct {
				ID      string `json:"id"`
				Content string `json:"content"`
				Status  string `json:"status"`
			} `json:"todos"`
		}
		if json.Unmarshal(raw, &p) != nil {
			return nil
		}
		l := TodoList{}
		for _, t := range p.Todos {
			l.Todos = append(l.Todos, Todo{ID: t.ID, Content: t.Content, Status: todoStatus(t.Status)})
		}
		return l
	case "approval.request", "clarify.request":
		var pl controlPayload
		if json.Unmarshal(raw, &pl) != nil || pl.PromptID == "" {
			return nil
		}
		pl.Kind = strings.TrimSuffix(kind, ".request")
		p, _ := pl.prompt(gen)
		return PromptOpened{Prompt: p}
	case "connection.request":
		var pl struct {
			OpID           string      `json:"op_id"`
			TimeoutSeconds json.Number `json:"timeout_seconds"`
		}
		if json.Unmarshal(raw, &pl) != nil || pl.OpID == "" {
			return nil
		}
		timeout, _ := pl.TimeoutSeconds.Float64()
		return PromptOpened{Prompt: OpenPrompt{ID: pl.OpID, Kind: PromptOnComputer, Method: "connection.request", TimeoutS: int(timeout)}}
	case "approval.settled", "clarify.settled":
		var pl struct {
			PromptID string `json:"prompt_id"`
		}
		if json.Unmarshal(raw, &pl) != nil || pl.PromptID == "" {
			return nil
		}
		return PromptClosed{ID: pl.PromptID, Reason: CloseSettled}
	case "request.cancel":
		var pl struct {
			ID     string `json:"id"`
			Reason string `json:"reason"`
		}
		if json.Unmarshal(raw, &pl) != nil || pl.ID == "" {
			return nil
		}
		return PromptClosed{ID: pl.ID, Reason: cancelReason(pl.Reason)}
	case "connection.update":
		var pl struct {
			OpID      string `json:"op_id"`
			Settled   bool   `json:"settled"`
			SettledBy string `json:"settled_by"`
		}
		if json.Unmarshal(raw, &pl) != nil || pl.OpID == "" || !pl.Settled {
			return nil
		}
		reason := CloseResolved
		switch pl.SettledBy {
		case "deadline":
			reason = CloseTimeout
		case "interrupt":
			reason = CloseInterrupted
		}
		return PromptClosed{ID: pl.OpID, Reason: reason}
	}
	return nil
}

var (
	procIDPattern     = regexp.MustCompile(`\bproc_[0-9a-f]+\b`)
	delegationPattern = regexp.MustCompile(`\bdeleg_[0-9a-f]+\b`)
	exitCodePattern   = regexp.MustCompile(`exit code (-?\d+)`)
	// "Subagent Task Completed: <goal>" / "Subagent Task Interrupted: <goal>".
	delegationTextPattern = regexp.MustCompile(`(?s)^\s*Subagent Task (\w+):\s*(.*)$`)
)

// decodeStart decodes a message.start: a WakeUp when it reports finished
// background work (its display text names the work), else a MessageStart.
func decodeStart(raw json.RawMessage) EventBody {
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return nil
	}
	var p struct {
		DisplayKind string `json:"display_kind"`
		DisplayText string `json:"display_text"`
		Text        string `json:"text"`
	}
	if json.Unmarshal(raw, &p) != nil {
		return MessageStart{}
	}
	if w, ok := workEnd(p.DisplayKind, p.DisplayText, p.Text); ok {
		return w
	}
	return MessageStart{}
}

// workEnd is the finished background work a wake-up reports, read from its
// display kind (process_complete or async_delegation_complete), display text
// and text: the live message.start and its transcript row alike. ok is false
// for any other display kind.
func workEnd(displayKind, displayText, text string) (WakeUp, bool) {
	switch displayKind {
	case "process_complete":
		end := &ProcEnd{
			ProcID:  procIDPattern.FindString(text),
			Command: strings.TrimSpace(strings.TrimPrefix(displayText, "Background Process Finished:")),
		}
		if m := exitCodePattern.FindStringSubmatch(text); m != nil {
			if code, err := strconv.Atoi(m[1]); err == nil {
				end.ExitCode = &code
			}
		}
		return WakeUp{Process: end}, true
	case "async_delegation_complete":
		end := &DelegEnd{ID: delegationPattern.FindString(text), Text: displayText}
		if m := delegationTextPattern.FindStringSubmatch(displayText); m != nil {
			end.Interrupted, end.Text = m[1] == "Interrupted", m[2]
		}
		return WakeUp{Delegation: end}, true
	}
	return WakeUp{}, false
}

// decodeComplete decodes a message.complete. A completion is a failure when
// it carries an error, or a status or outcome other than complete(d); one
// with neither status nor outcome completed.
func decodeComplete(raw json.RawMessage) EventBody {
	var p struct {
		Text    *string         `json:"text"`
		Content json.RawMessage `json:"content"`
		Partial json.RawMessage `json:"partial"`
		Status  string          `json:"status"`
		Outcome string          `json:"outcome"`
		Error   json.RawMessage `json:"error"`
	}
	if json.Unmarshal(raw, &p) != nil {
		return nil
	}
	str := func(raw json.RawMessage) string {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return s
		}
		return ""
	}
	failed := true
	switch {
	case len(p.Error) > 0 && string(p.Error) != "null" && string(p.Error) != `""`:
	case p.Status == "" && p.Outcome == "", p.Status == "complete", p.Outcome == "completed":
		failed = false
	}
	c := MessageComplete{Outcome: OutcomeCompleted}
	switch {
	case p.Outcome == "steered":
		c.Outcome = OutcomeSteered
	case p.Outcome == "cancelled":
		c.Outcome = OutcomeCancelled
	case failed:
		c.Outcome = OutcomeFailed
	}
	switch {
	case failed:
		// Raw errors are never shown: only what the turn wrote.
		c.Text, c.Failed = str(p.Partial), true
	case p.Text != nil && *p.Text != "":
		c.Text = *p.Text
	default:
		c.Text = str(p.Content)
	}
	return c
}

// decodeTool decodes tool.start / tool.complete: a BackgroundStarted for a
// finished terminal call that started a command in the background (its
// result names the process), else a ToolCall.
func decodeTool(done bool, raw json.RawMessage) EventBody {
	var p struct {
		ToolID    string   `json:"tool_id"`
		Name      string   `json:"name"`
		Context   string   `json:"context"`
		DurationS *float64 `json:"duration_s"`
		IsError   bool     `json:"is_error"`
	}
	if json.Unmarshal(raw, &p) != nil || p.ToolID == "" {
		return nil
	}
	tc := ToolCall{ID: p.ToolID, Name: p.Name, Context: p.Context, Done: done, Failed: done && p.IsError}
	if done {
		tc.DurationS = p.DurationS
	}
	if !done || p.Name != "terminal" {
		return tc
	}
	var t struct {
		Args struct {
			Background bool   `json:"background"`
			Command    string `json:"command"`
		} `json:"args"`
		Result json.RawMessage `json:"result"`
	}
	if json.Unmarshal(raw, &t) != nil || !t.Args.Background {
		return tc
	}
	// The result is a JSON object, usually sent as a string.
	res := t.Result
	var s string
	if json.Unmarshal(res, &s) == nil {
		res = json.RawMessage(s)
	}
	var r struct {
		SessionID string `json:"session_id"`
	}
	if json.Unmarshal(res, &r) != nil || !strings.HasPrefix(r.SessionID, "proc_") {
		return tc
	}
	return BackgroundStarted{Tool: tc, ProcID: r.SessionID, Command: t.Args.Command}
}

// decodeSubagent decodes subagent.spawn_requested / start / tool / complete.
func decodeSubagent(kind string, raw json.RawMessage) EventBody {
	var p struct {
		SubagentID   string `json:"subagent_id"`
		Goal         string `json:"goal"`
		DelegationID string `json:"delegation_id"`
		ToolName     string `json:"tool_name"`
		ToolPreview  string `json:"tool_preview"`
		Text         string `json:"text"`
		Status       string `json:"status"`
		Summary      string `json:"summary"`
	}
	if json.Unmarshal(raw, &p) != nil || p.SubagentID == "" {
		return nil
	}
	phase := SubagentStarted
	switch kind {
	case "subagent.tool":
		phase = SubagentTool
	case "subagent.complete":
		phase = SubagentComplete
	}
	return SubagentEvent{
		Phase: phase, ID: p.SubagentID, Goal: p.Goal, DelegationID: p.DelegationID,
		ToolName: p.ToolName, ToolPreview: p.ToolPreview, Text: p.Text, Status: subagentStatus(p.Status), Summary: p.Summary,
	}
}
