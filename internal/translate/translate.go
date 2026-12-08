// Package translate turns one agent's Hermes Bot Chat events into Hermelien
// protocol events (journaled) and live deltas (not journaled).
//
// It switches on the typed bodies of hermes.Event (internal/hermes decodes
// Hermes's payloads); protocol knowledge of connections, RPC and replay stays
// in internal/hermes.
package translate

import (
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

	inputs *inputQueue // user messages from Hermes's queue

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
	t := &Translator{
		agentID:  agentID,
		now:      time.Now,
		turns:    map[string]*turn{},
		finished: map[string]bool{},
		prompts:  map[string]*promptEntry{},
		tasks:    map[string]*taskEntry{},
	}
	t.inputs = newInputQueue(agentID, func() time.Time { return t.now() })
	return t
}

// maxDetail bounds a step's detail (runes): it is a one-line hint, not output.
const maxDetail = 120

// Apply translates one Hermes event. Returned events have Seq 0; the journal
// assigns it. Unknown, irrelevant or malformed events yield nothing.
func (t *Translator) Apply(e hermes.Event) (events []protocol.Event, live []protocol.Live) {
	t.mu.Lock()
	defer t.mu.Unlock()
	switch b := e.Body.(type) {
	case hermes.MessageStart:
		return t.start(e.AdmissionID), nil

	case hermes.WakeUp:
		if e.AdmissionID == "" || t.finished[e.AdmissionID] || t.turns[e.AdmissionID] != nil {
			return nil, nil
		}
		events = t.start(e.AdmissionID)
		// A wake-up turn for finished background work ends its task.
		events = append(events, t.wakeUp(e.AdmissionID, b)...)

	case hermes.MessageDelta:
		if e.AdmissionID == "" || t.finished[e.AdmissionID] {
			return nil, nil
		}
		tr := t.turns[e.AdmissionID]
		if tr == nil {
			// Joined mid-turn (restart, resync): start the message here.
			events = append(events, t.sendInput(e.AdmissionID)...)
			events = append(events, t.open(e.AdmissionID))
			tr = t.turns[e.AdmissionID]
		}
		if l, ok := tr.applyDelta(b); ok {
			l.AgentID = t.agentID
			live = append(live, l)
			events = t.setStatus(events, StatusTyping)
		}

	case hermes.MessageComplete:
		if e.AdmissionID == "" || t.finished[e.AdmissionID] {
			return nil, nil
		}
		tr := t.turns[e.AdmissionID]
		if tr == nil {
			// A waiting message cancelled or steered (handed to the running
			// turn): no turn of its own, and the running one goes on.
			// Otherwise (say a turn stopped after a restart before any of its
			// events arrived) the completion ends that turn below, so the
			// status goes idle.
			if handled, ev := t.inputs.settled(e.AdmissionID, b.Outcome, e.Generation); handled {
				return ev, nil
			}
			events = append(events, t.sendInput(e.AdmissionID)...)
			t.open(e.AdmissionID)
			tr = t.turns[e.AdmissionID]
		}
		failed := b.Failed
		if b.Text != "" {
			tr.msg.Text = b.Text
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

	case hermes.ToolCall:
		return t.applyTool(e.AdmissionID, b), nil

	case hermes.BackgroundStarted:
		if e.AdmissionID == "" || t.finished[e.AdmissionID] {
			return nil, nil
		}
		events = t.applyTool(e.AdmissionID, b.Tool)
		// A command started in the background becomes a task.
		events = append(events, t.processStarted(e.AdmissionID, b)...)

	case hermes.ThinkingDelta:
		// Hermes's playful "(⌐■_■) cogitating..." line while the model thinks:
		// shown as the status. Empty chunks (thinking ended) change nothing.
		if e.AdmissionID == "" || t.finished[e.AdmissionID] || t.turns[e.AdmissionID] == nil {
			return nil, nil
		}
		if line := thinkingLine(b.Text); line != "" {
			events = t.setStatus(events, line)
		}

	case hermes.SessionInfo:
		events = t.sessionInfo(b)

	case hermes.PromptOpened:
		events = t.openPrompt(e, b.Prompt)

	case hermes.PromptClosed:
		events = t.promptClosed(b)

	case hermes.ResumeSnapshot:
		events = t.resumePrompts(b.Prompts)
		// The resume's queue is complete too.
		events = append(events, t.userPrompts(b.Pending, b.Running, b.Gap)...)

	case hermes.SubagentEvent:
		events = t.applySubagent(e.AdmissionID, b)

	case hermes.TodoList:
		events = t.applyTodos(e, b)
	}
	// agent.step, session.usage, subagent.thinking/progress/text,
	// global change events, hermes.Resync and anything unknown: nothing.
	return events, live
}

// start opens the turn of a message.start.
func (t *Translator) start(admissionID string) []protocol.Event {
	if admissionID == "" || t.finished[admissionID] || t.turns[admissionID] != nil {
		return nil
	}
	events := t.sendInput(admissionID)
	events = append(events, t.open(admissionID))
	return t.setStatus(events, StatusThinking)
}

// applyTool records a tool call of the turn admissionID starting or
// finishing.
func (t *Translator) applyTool(admissionID string, tc hermes.ToolCall) []protocol.Event {
	if admissionID == "" || t.finished[admissionID] {
		return nil
	}
	var events []protocol.Event
	tr := t.turns[admissionID]
	if tr == nil {
		events = append(events, t.sendInput(admissionID)...)
		events = append(events, t.open(admissionID))
		tr = t.turns[admissionID]
	}
	if tr.applyTool(tc) {
		events = append(events, protocol.MessageUpserted(tr.snapshot()))
	}
	return events
}

// sessionInfo follows the session's queue, and closes as failed a turn the
// session no longer runs nor queues but that never completed (interrupted,
// crashed). Partial session.info payloads (no running/pending) say nothing
// about it.
func (t *Translator) sessionInfo(p hermes.SessionInfo) []protocol.Event {
	var events []protocol.Event
	// Prompts from any client, Hermelien's own included.
	if p.Pending != nil {
		// Unknown running state: assume busy (show it as waiting).
		running := p.Running == nil || *p.Running
		events = append(events, t.userPrompts(*p.Pending, running, false)...)
	}
	if p.Running == nil || *p.Running || p.Pending == nil || len(t.turns) == 0 {
		return events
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
	return events
}

// userPrompts follows Hermes's complete list of pending rows (see
// inputQueue). running: the session runs a turn (unknown counts as busy).
func (t *Translator) userPrompts(rows []hermes.PendingAdmission, running, gap bool) []protocol.Event {
	events := t.inputs.listed(rows, !running && len(t.turns) == 0, gap)
	return append(events, t.inputs.unlisted(gap)...)
}

// sendInput: the turn of an admission starts, so its waiting message (if
// any) is sent.
func (t *Translator) sendInput(admissionID string) []protocol.Event {
	return t.inputs.started(admissionID, t.now().UTC())
}

// AdmissionFor is the Hermes admission id of the user message messageID
// (one Hermes listed as pending), or "" if unknown: what a cancel or steer
// of a waiting message names.
func (t *Translator) AdmissionFor(messageID string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.inputs.admissionOf(messageID)
}

// SentAt is when the user message messageID was seen leaving Hermes's queue
// to run (its turn started, or a steer was taken), and false if it was not
// (still waiting, cancelled, or completed only because a gap hid its run). A
// journal keeping its own time for the message adopts this one.
func (t *Translator) SentAt(messageID string) (time.Time, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.inputs.sentAt(messageID)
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
func (tr *turn) applyTool(p hermes.ToolCall) bool {
	i := -1
	for j, s := range tr.msg.Activity {
		if s.ID == p.ID {
			i = j
			break
		}
	}
	if !p.Done {
		if i >= 0 {
			return false
		}
		tr.msg.Activity = append(tr.msg.Activity, protocol.Step{
			ID: p.ID, Tool: p.Name, Detail: shortDetail(p.Context), State: protocol.StepRunning,
		})
		return true
	}
	if i < 0 {
		tr.msg.Activity = append(tr.msg.Activity, protocol.Step{ID: p.ID, Tool: p.Name, Detail: shortDetail(p.Context)})
		i = len(tr.msg.Activity) - 1
	}
	s := &tr.msg.Activity[i]
	s.State = protocol.StepDone
	if p.Failed {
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
func (tr *turn) applyDelta(p hermes.MessageDelta) (protocol.Live, bool) {
	if p.Boundary {
		tr.boundary = true
		return protocol.Live{}, false
	}
	switch {
	case p.Segment < tr.segment:
		return protocol.Live{}, false // a stale chunk of an earlier segment
	case p.Segment > tr.segment || tr.boundary:
		tr.segment, tr.segUnits, tr.boundary = p.Segment, 0, false
	}
	chunk := utf16.Encode([]rune(p.Text))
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
