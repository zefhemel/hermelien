// Package translate turns one agent's Hermes Bot Chat events into Hermelien
// protocol events (journaled) and live deltas (not journaled).
//
// It reads the payloads of hermes.Event as observed on the session-authority
// path (docs/hermes-protocol-notes.md, "Turn events"). Only the few payload
// fields it needs are decoded, into types private to this file; protocol
// knowledge of connections, RPC and replay stays in internal/hermes.
package translate

import (
	"encoding/json"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"hermelien/internal/hermes"
	"hermelien/internal/protocol"
)

// Status lines. These strings are exact (the client shows them verbatim).
const (
	StatusThinking = "Thinking…"
	StatusTyping   = "Typing…"
	StatusIdle     = ""
)

// segmentSeparator joins the text segments of one turn (an assistant turn
// that writes, calls tools, then writes again).
const segmentSeparator = "\n\n"

// finishedMemory bounds how many finished admissions are remembered to drop
// re-delivered events of a turn that already completed.
const finishedMemory = 256

// Message id schemes. Ids are opaque to clients; the prefixes keep the
// sources from colliding.
const (
	userPrefix    = "u:" // user message sent from Hermelien: "u:" + clientId
	turnPrefix    = "a:" // agent reply streamed live: "a:" + Hermes admission id
	historyPrefix = "r:" // message read from the transcript: "r:" + row id
)

// UserMessageID is the id of the user message Hermelien journals for a send
// with clientID (the same key is Hermes's submission_id).
func UserMessageID(clientID string) string { return userPrefix + clientID }

// MessageIDForAdmission is the id of the agent reply to the Hermes admission
// (one prompt submission) admissionID.
func MessageIDForAdmission(admissionID string) string { return turnPrefix + admissionID }

// HistoryRowID returns the Hermes transcript row id of a message id made by
// FromHistory (the value hermes.Agent.History takes as before), and false for
// ids of live messages.
func HistoryRowID(messageID string) (string, bool) {
	id, ok := strings.CutPrefix(messageID, historyPrefix)
	return id, ok && id != ""
}

// Translator holds the per-agent state of in-flight turns, prompts and
// background tasks. Feed Apply from the single goroutine that reads the
// agent's Events, in order. It is safe for concurrent use, so the answer
// methods (BeginAnswer, FinishAnswer, AbortAnswer) and TaskTarget may be
// called from other goroutines.
type Translator struct {
	mu      sync.Mutex
	agentID string
	now     func() time.Time

	turns    map[string]*turn // by admission id
	finished map[string]bool  // admission ids of completed turns
	order    []string         // finished, oldest first (bounds the map)
	status   string
	latest   string // admission id of the turn opened last

	prompts     map[string]*promptEntry // by prompt id ("p:…")
	promptOrder []string                // closed prompts, oldest first (bounds the map)

	inputs     map[string]bool // input ids already turned into user messages
	inputOrder []string        // oldest first (bounds the map)

	tasks     map[string]*taskEntry // by task id ("t:…")
	taskOrder []string              // every task, oldest first (iteration order; bounds ended ones)
}

type turn struct {
	msg      protocol.Message
	units    int // UTF-16 length of msg.Text
	segment  int // current Hermes segment
	segUnits int // UTF-16 units of the current segment already applied
	boundary bool
}

// New returns a translator for agentID.
func New(agentID string) *Translator {
	return &Translator{
		agentID:  agentID,
		now:      time.Now,
		turns:    map[string]*turn{},
		finished: map[string]bool{},
		inputs:   map[string]bool{},
		prompts:  map[string]*promptEntry{},
		tasks:    map[string]*taskEntry{},
	}
}

// Hermes payloads (only the fields read here).

type deltaPayload struct {
	Text    *string `json:"text"` // null marks a segment boundary
	Segment int     `json:"segment"`
	Offset  *int    `json:"offset"` // UTF-16 units already sent in this segment
}

type completePayload struct {
	Text    *string         `json:"text"`
	Content json.RawMessage `json:"content"`
	Partial json.RawMessage `json:"partial"`
	Status  string          `json:"status"`
	Outcome string          `json:"outcome"`
	Error   json.RawMessage `json:"error"`
}

type toolPayload struct {
	ToolID    string   `json:"tool_id"`
	Name      string   `json:"name"`
	Context   string   `json:"context"`
	DurationS *float64 `json:"duration_s"`
	IsError   bool     `json:"is_error"`
}

// maxDetail bounds a step's detail (runes): it is a one-line hint, not output.
const maxDetail = 120

type sessionInfoPayload struct {
	Running *bool `json:"running"`
	Pending *[]struct {
		AdmissionID string  `json:"admission_id"`
		InputID     string  `json:"input_id"`
		Text        string  `json:"text"`
		Automation  bool    `json:"automation"`
		DisplayKind *string `json:"display_kind"`
	} `json:"pending"`
}

// prompts remembered so a user message is emitted once per input id.
const inputMemory = 1000

// Apply translates one Hermes event. Returned events have Seq 0; the journal
// assigns it. Unknown, irrelevant or malformed events yield nothing.
func (t *Translator) Apply(e hermes.Event) (events []protocol.Event, live []protocol.Live) {
	t.mu.Lock()
	defer t.mu.Unlock()
	switch e.Kind {
	case "message.start":
		if e.AdmissionID == "" || t.finished[e.AdmissionID] || t.turns[e.AdmissionID] != nil {
			return nil, nil
		}
		var obj map[string]json.RawMessage
		if json.Unmarshal(e.Payload, &obj) != nil {
			return nil, nil
		}
		events = append(events, t.open(e.AdmissionID))
		events = t.setStatus(events, StatusThinking)
		// A wake-up turn for finished background work ends its task.
		events = append(events, t.wakeUp(e.AdmissionID, e.Payload)...)

	case "message.delta":
		var p deltaPayload
		if e.AdmissionID == "" || t.finished[e.AdmissionID] || json.Unmarshal(e.Payload, &p) != nil {
			return nil, nil
		}
		tr := t.turns[e.AdmissionID]
		if tr == nil {
			// Joined mid-turn (restart, resync): start the message here.
			events = append(events, t.open(e.AdmissionID))
			tr = t.turns[e.AdmissionID]
		}
		if l, ok := tr.applyDelta(p); ok {
			l.AgentID = t.agentID
			live = append(live, l)
			events = t.setStatus(events, StatusTyping)
		}

	case "message.complete":
		var p completePayload
		if e.AdmissionID == "" || t.finished[e.AdmissionID] || json.Unmarshal(e.Payload, &p) != nil {
			return nil, nil
		}
		tr := t.turns[e.AdmissionID]
		if tr == nil {
			t.open(e.AdmissionID)
			tr = t.turns[e.AdmissionID]
		}
		failed := p.failed()
		if text := p.finalText(failed); text != "" {
			tr.msg.Text = text
		}
		tr.msg.State = protocol.StateComplete
		if failed {
			tr.msg.State = protocol.StateFailed
		}
		events = append(events, t.close(e.AdmissionID))
		events = append(events, t.endTurnTask(e.AdmissionID, failed)...)
		if len(t.turns) == 0 {
			events = t.setStatus(events, StatusIdle)
		}

	case "tool.start", "tool.complete":
		var p toolPayload
		if e.AdmissionID == "" || t.finished[e.AdmissionID] || json.Unmarshal(e.Payload, &p) != nil || p.ToolID == "" {
			return nil, nil
		}
		tr := t.turns[e.AdmissionID]
		if tr == nil {
			events = append(events, t.open(e.AdmissionID))
			tr = t.turns[e.AdmissionID]
		}
		if tr.applyTool(e.Kind, p) {
			events = append(events, protocol.MessageUpserted(tr.snapshot()))
		}
		if e.Kind == "tool.complete" {
			// A command started in the background becomes a task.
			events = append(events, t.processStarted(e.AdmissionID, e.Payload)...)
		}

	case "thinking.delta":
		// Hermes's playful "(⌐■_■) cogitating..." line while the model thinks:
		// shown as the status. Empty chunks (thinking ended) change nothing.
		var p struct {
			Text string `json:"text"`
		}
		if e.AdmissionID == "" || t.finished[e.AdmissionID] || t.turns[e.AdmissionID] == nil || json.Unmarshal(e.Payload, &p) != nil {
			return nil, nil
		}
		if line := thinkingLine(p.Text); line != "" {
			events = t.setStatus(events, line)
		}

	case "session.info":
		// A turn the session no longer runs nor queues, but that never
		// completed (interrupted, crashed), is closed as failed. Partial
		// session.info payloads (no running/pending) say nothing about it.
		var p sessionInfoPayload
		if json.Unmarshal(e.Payload, &p) != nil {
			return nil, nil
		}
		// A prompt from any client, Hermelien's own included (the server
		// drops those: they are journaled already, under the same id).
		events = append(events, t.userPrompts(p)...)
		if p.Running == nil || *p.Running || p.Pending == nil || len(t.turns) == 0 {
			return events, nil
		}
		pending := map[string]bool{}
		for _, a := range *p.Pending {
			pending[a.AdmissionID] = true
		}
		closed := false
		for adm, tr := range t.turns {
			if pending[adm] {
				continue
			}
			tr.msg.State = protocol.StateFailed
			events = append(events, t.close(adm))
			events = append(events, t.endTurnTask(adm, true)...)
			closed = true
		}
		if closed && len(t.turns) == 0 {
			events = t.setStatus(events, StatusIdle)
		}

	case "approval.request", "clarify.request", "approval.settled", "clarify.settled",
		"request.cancel", "connection.request", "connection.update",
		hermes.KindServerRequest, hermes.KindOpenPrompts:
		events = t.applyPrompt(e)

	case "subagent.spawn_requested", "subagent.start", "subagent.tool", "subagent.complete", "todo.updated":
		events = t.applyTask(e)
	}
	// agent.step, session.usage, subagent.thinking/progress/text,
	// global change events, hermes.KindResync and anything unknown: nothing.
	return events, live
}

// userPrompts turns the prompts session.info lists as pending into user
// messages, once per input id: a prompt typed into the Bot Chat from another
// client (Hermes Desktop, the CLI) shows up in Hermelien too. Its id is
// UserMessageID(input id), the id Hermelien gives its own sends (their input
// id is the clientId). Automation turns (wake-ups after background work) are
// not user messages, as in the transcript.
func (t *Translator) userPrompts(p sessionInfoPayload) []protocol.Event {
	if p.Pending == nil {
		return nil
	}
	var events []protocol.Event
	for _, q := range *p.Pending {
		if q.InputID == "" || strings.TrimSpace(q.Text) == "" || q.Automation || (q.DisplayKind != nil && *q.DisplayKind != "") || t.inputs[q.InputID] {
			continue
		}
		t.inputs[q.InputID] = true
		t.inputOrder = append(t.inputOrder, q.InputID)
		if len(t.inputOrder) > inputMemory {
			delete(t.inputs, t.inputOrder[0])
			t.inputOrder = t.inputOrder[1:]
		}
		events = append(events, protocol.MessageUpserted(protocol.Message{
			ID:        UserMessageID(q.InputID),
			AgentID:   t.agentID,
			ClientID:  q.InputID,
			Role:      protocol.RoleUser,
			Text:      q.Text,
			State:     protocol.StateComplete,
			CreatedAt: t.now().UTC(),
		}))
	}
	return events
}

// OpenTurn is a reply still streaming (see OpenTurns).
type OpenTurn struct {
	AdmissionID string
	Text        string // streamed so far
	CreatedAt   time.Time
}

// OpenTurns lists the replies still streaming, oldest first.
func (t *Translator) OpenTurns() []OpenTurn {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]OpenTurn, 0, len(t.turns))
	for adm, tr := range t.turns {
		out = append(out, OpenTurn{AdmissionID: adm, Text: tr.msg.Text, CreatedAt: tr.msg.CreatedAt})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].AdmissionID < out[j].AdmissionID
	})
	return out
}

// Settle completes a reply still streaming with its final text, found in the
// transcript after its message.complete was missed (a gap). Nothing if the
// turn is not open.
func (t *Translator) Settle(admissionID, text string) []protocol.Event {
	return t.finish(admissionID, text, false)
}

// Abandon fails a reply still streaming that the session no longer runs nor
// queues and that the transcript does not have (it was interrupted while
// events were missed). Nothing if the turn is not open.
func (t *Translator) Abandon(admissionID string) []protocol.Event {
	return t.finish(admissionID, "", true)
}

func (t *Translator) finish(admissionID, text string, failed bool) []protocol.Event {
	t.mu.Lock()
	defer t.mu.Unlock()
	tr := t.turns[admissionID]
	if tr == nil {
		return nil
	}
	if text != "" {
		tr.msg.Text = text
	}
	tr.msg.State = protocol.StateComplete
	if failed {
		tr.msg.State = protocol.StateFailed
	}
	events := []protocol.Event{t.close(admissionID)}
	events = append(events, t.endTurnTask(admissionID, failed)...)
	if len(t.turns) == 0 {
		events = t.setStatus(events, StatusIdle)
	}
	return events
}

// open starts tracking a turn and returns its first (streaming) upsert.
func (t *Translator) open(admissionID string) protocol.Event {
	tr := &turn{msg: protocol.Message{
		ID:        MessageIDForAdmission(admissionID),
		AgentID:   t.agentID,
		Role:      protocol.RoleAgent,
		State:     protocol.StateStreaming,
		CreatedAt: t.now().UTC(),
	}}
	t.turns[admissionID] = tr
	t.latest = admissionID
	return protocol.MessageUpserted(tr.snapshot())
}

// close stops tracking a turn and returns its final upsert.
func (t *Translator) close(admissionID string) protocol.Event {
	tr := t.turns[admissionID]
	// Steps still running when the reply ended are over too.
	for i := range tr.msg.Activity {
		if tr.msg.Activity[i].State == protocol.StepRunning {
			tr.msg.Activity[i].State = protocol.StepDone
			if tr.msg.State == protocol.StateFailed {
				tr.msg.Activity[i].State = protocol.StepFailed
			}
		}
	}
	delete(t.turns, admissionID)
	t.finished[admissionID] = true
	t.order = append(t.order, admissionID)
	if len(t.order) > finishedMemory {
		delete(t.finished, t.order[0])
		t.order = t.order[1:]
	}
	return protocol.MessageUpserted(tr.snapshot())
}

// snapshot is the turn's message with its own copy of the activity, so a
// returned event never changes when later steps update the turn.
func (tr *turn) snapshot() protocol.Message {
	m := tr.msg
	if m.Activity != nil {
		m.Activity = append([]protocol.Step(nil), m.Activity...)
	}
	return m
}

// applyTool records a tool call starting or finishing. It reports whether the
// activity changed (a re-sent start does not).
func (tr *turn) applyTool(kind string, p toolPayload) bool {
	i := -1
	for j, s := range tr.msg.Activity {
		if s.ID == p.ToolID {
			i = j
			break
		}
	}
	if kind == "tool.start" {
		if i >= 0 {
			return false
		}
		tr.msg.Activity = append(tr.msg.Activity, protocol.Step{
			ID: p.ToolID, Tool: p.Name, Detail: shortDetail(p.Context), State: protocol.StepRunning,
		})
		return true
	}
	if i < 0 {
		tr.msg.Activity = append(tr.msg.Activity, protocol.Step{ID: p.ToolID, Tool: p.Name, Detail: shortDetail(p.Context)})
		i = len(tr.msg.Activity) - 1
	}
	s := &tr.msg.Activity[i]
	s.State = protocol.StepDone
	if p.IsError {
		s.State = protocol.StepFailed
	}
	if p.DurationS != nil && *p.DurationS > 0 {
		s.DurationMs = max(1, int64(*p.DurationS*1000+0.5))
	}
	return true
}

// maxThinking bounds a thinking line (runes).
const maxThinking = 60

// thinkingLine is a thinking chunk as a one-line status ("" to ignore it).
func thinkingLine(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || strings.ContainsAny(s, "\n\r") || len([]rune(s)) > maxThinking {
		return ""
	}
	return strings.Replace(s, "...", "…", 1)
}

// shortDetail is the first line of a tool call's context, cut to maxDetail runes.
func shortDetail(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = strings.TrimSpace(s[:i]) + " …"
	}
	if r := []rune(s); len(r) > maxDetail {
		s = string(r[:maxDetail]) + "…"
	}
	return s
}

func (t *Translator) setStatus(events []protocol.Event, s string) []protocol.Event {
	if s == t.status {
		return events
	}
	t.status = s
	return append(events, protocol.AgentStatus(t.agentID, s))
}

// applyDelta appends the new part of a Hermes delta to the message text and
// returns it as a live delta. Hermes may re-send a chunk; offsets within a
// segment say what was already sent, so overlaps are trimmed.
func (tr *turn) applyDelta(p deltaPayload) (protocol.Live, bool) {
	if p.Text == nil {
		tr.boundary = true
		return protocol.Live{}, false
	}
	switch {
	case p.Segment < tr.segment:
		return protocol.Live{}, false // a stale chunk of an earlier segment
	case p.Segment > tr.segment || tr.boundary:
		tr.segment, tr.segUnits, tr.boundary = p.Segment, 0, false
	}
	chunk := utf16.Encode([]rune(*p.Text))
	if p.Offset != nil {
		skip := tr.segUnits - *p.Offset
		if skip >= len(chunk) {
			return protocol.Live{}, false
		}
		if skip > 0 {
			chunk = chunk[skip:]
		}
		// A gap (offset beyond what we have) is appended anyway; the
		// complete message carries the authoritative text.
	}
	if len(chunk) == 0 {
		return protocol.Live{}, false
	}
	delta := string(utf16.Decode(chunk))
	tr.segUnits += len(chunk)
	if tr.units == 0 {
		// Hermes may open the text after a tool call with blank lines that the
		// final text does not have.
		if delta = strings.TrimLeft(delta, "\r\n"); delta == "" {
			return protocol.Live{}, false
		}
	} else if tr.segUnits == len(chunk) {
		delta = segmentSeparator + delta
	}
	l := protocol.Live{MessageID: tr.msg.ID, Offset: tr.units, Delta: delta}
	tr.msg.Text += delta
	tr.units += len(utf16.Encode([]rune(delta)))
	return l, true
}

func (p completePayload) failed() bool {
	if len(p.Error) > 0 && string(p.Error) != "null" && string(p.Error) != `""` {
		return true
	}
	switch {
	case p.Status == "" && p.Outcome == "":
		return false
	case p.Status == "complete" || p.Outcome == "completed":
		return false
	}
	return true
}

// finalText is the reply's authoritative text ("" means keep what streamed).
// A failed turn keeps what streamed (or the partial text); raw errors are
// never shown.
func (p completePayload) finalText(failed bool) string {
	str := func(raw json.RawMessage) string {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return s
		}
		return ""
	}
	if failed {
		return str(p.Partial)
	}
	if p.Text != nil && *p.Text != "" {
		return *p.Text
	}
	return str(p.Content)
}

// FromHistory converts transcript bubbles (oldest first) to complete
// messages. Ids are "r:" + row id (see HistoryRowID); a user message keeps its
// submission id as ClientID.
func FromHistory(agentID string, msgs []hermes.RawMessage) []protocol.Message {
	out := make([]protocol.Message, 0, len(msgs))
	for _, m := range msgs {
		var role, clientID string
		switch m.Role {
		case "user":
			role, clientID = protocol.RoleUser, m.SubmissionID
		case "assistant":
			role = protocol.RoleAgent
		default:
			continue
		}
		if m.ID == "" {
			continue
		}
		out = append(out, protocol.Message{
			ID:        historyPrefix + m.ID,
			AgentID:   agentID,
			ClientID:  clientID,
			Role:      role,
			Text:      m.Text,
			State:     protocol.StateComplete,
			CreatedAt: m.CreatedAt.UTC(),
		})
	}
	return out
}
