// Package translate turns one chat's Hermes events (an agent's Bot Chat or
// another open session) into Hermelien protocol events (journaled) and live
// deltas (not journaled).
//
// It switches on the typed bodies of hermes.Event (internal/hermes decodes
// Hermes's payloads); protocol knowledge of connections, RPC and replay stays
// in internal/hermes.
package translate

import (
	"strconv"
	"strings"
	"sync"
	"time"

	"hermelien/internal/bounded"
	"hermelien/internal/hermes"
	"hermelien/internal/protocol"
)

// Status lines. These strings are exact (the client shows them verbatim).
const (
	StatusThinking = "Thinking…"
	StatusTyping   = "Typing…"
	StatusIdle     = ""
)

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

// Translator holds one chat's state of in-flight turns, prompts and
// background tasks. Feed Apply from the single goroutine that reads the
// agent's Events, the chat's in order. It is safe for concurrent use, so the answer
// methods (BeginAnswer, FinishAnswer, AbortAnswer) and TaskTarget may be
// called from other goroutines.
type Translator struct {
	mu      sync.Mutex
	agentID string
	// sessionID is the chat ("" the Bot Chat): every entity and live delta
	// it emits carries it.
	sessionID string
	now       func() time.Time

	turns  *registry[string, *turn] // by admission id
	status string
	latest string // admission id of the turn opened last

	prompts *registry[string, *promptEntry] // by prompt id ("p:…")
	inputs  *inputQueue                     // user messages from Hermes's queue
	reports *reportQueue                    // scheduled job reports from Hermes's queue
	tasks   *registry[string, *taskEntry]   // by task id ("t:…")

	// unannounced: admission ids of turns a bare message.start opened that
	// Hermes never listed as pending (see TakeUnannounced).
	unannounced *bounded.FIFO[string, struct{}]
}

// New returns a translator for the chat sessionID ("" the Bot Chat) of
// agentID.
func New(agentID, sessionID string) *Translator {
	t := &Translator{
		agentID:   agentID,
		sessionID: sessionID,
		now:       time.Now,
		turns:     newRegistry[string, *turn](finishedMemory),
		prompts:   newRegistry[string, *promptEntry](closedPromptMemory),
		tasks:     newRegistry[string, *taskEntry](endedTaskMemory),

		unannounced: bounded.New[string, struct{}](unannouncedMemory),
	}
	t.inputs = newInputQueue(agentID, sessionID, func() time.Time { return t.now() })
	t.reports = newReportQueue(agentID, sessionID, func() time.Time { return t.now() })
	return t
}

// maxDetail bounds a step's detail (runes): it is a one-line hint, not output.
const maxDetail = 120

// Apply translates one Hermes event. Returned events have Seq 0; the journal
// assigns it. Unknown, irrelevant or malformed events yield nothing.
func (t *Translator) Apply(e hermes.Event) (events []protocol.Event, live []protocol.Live) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if tr, ok := t.turns.live(e.AdmissionID); ok {
		tr.parked = false
	}
	switch b := e.Body.(type) {
	case hermes.MessageStart:
		adm := e.AdmissionID
		if adm != "" && !t.turnKnown(adm) && !t.inputs.known(adm) && !t.reports.known(adm) {
			t.unannounced.Put(adm, struct{}{})
		}
		return t.start(adm), nil

	case hermes.WakeUp:
		if e.AdmissionID == "" || t.turnKnown(e.AdmissionID) {
			return nil, nil
		}
		events = t.start(e.AdmissionID)
		// Its notice goes just before the reply that opened.
		if tr, ok := t.turns.live(e.AdmissionID); ok {
			events = append([]protocol.Event{protocol.MessageUpserted(protocol.Message{
				ID:        NoticeMessageID(e.AdmissionID),
				AgentID:   t.agentID,
				SessionID: t.sessionID,
				Role:      protocol.RoleUser,
				Kind:      protocol.KindNotice,
				Text:      workNotice(b),
				TaskID:    t.wakeTaskID(e.AdmissionID, b),
				State:     protocol.StateComplete,
				CreatedAt: tr.msg.CreatedAt.Add(-time.Millisecond),
			})}, events...)
		}
		// A wake-up turn for finished background work ends its task.
		switch {
		case b.Process != nil:
			events = append(events, t.endProcessByWake(e.AdmissionID, *b.Process)...)
		case b.Delegation != nil:
			events = append(events, t.endDelegationByWake(e.AdmissionID, *b.Delegation)...)
		}

	case hermes.MessageDelta:
		if e.AdmissionID == "" || t.turnEnded(e.AdmissionID) {
			return nil, nil
		}
		tr, opened := t.ensureTurn(e.AdmissionID)
		events = opened
		if l, ok := tr.applyDelta(b); ok {
			l.AgentID, l.SessionID = t.agentID, t.sessionID
			live = append(live, l)
			events = t.setStatus(events, StatusTyping)
		}

	case hermes.MessageComplete:
		if e.AdmissionID == "" || t.turnEnded(e.AdmissionID) {
			return nil, nil
		}
		if _, ok := t.turns.live(e.AdmissionID); !ok {
			// A waiting message cancelled or steered (handed to the running
			// turn): no turn of its own, and the running one goes on.
			// Otherwise (say a turn stopped after a restart before any of its
			// events arrived) the completion ends that turn below, so the
			// status goes idle.
			if handled, ev := t.inputs.settled(e.AdmissionID, b.Outcome, e.Generation); handled {
				return ev, nil
			}
			// Its opening upsert is superseded by the final one below.
			events = append(events, t.sendInput(e.AdmissionID)...)
			t.open(e.AdmissionID)
		}
		events = append(events, t.endTurn(e.AdmissionID, b.Text, b.Failed)...)

	case hermes.ToolCall:
		return t.applyTool(e.AdmissionID, b), nil

	case hermes.BackgroundStarted:
		if e.AdmissionID == "" || t.turnEnded(e.AdmissionID) {
			return nil, nil
		}
		events = t.applyTool(e.AdmissionID, b.Tool)
		// A command started in the background becomes a task.
		events = append(events, t.processStarted(e.AdmissionID, b)...)

	case hermes.ThinkingDelta:
		// Hermes's playful "(⌐■_■) cogitating..." line while the model thinks:
		// shown as the status. Empty chunks (thinking ended) change nothing.
		if _, ok := t.turns.live(e.AdmissionID); !ok {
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
	if admissionID == "" || t.turnKnown(admissionID) {
		return nil
	}
	_, events := t.ensureTurn(admissionID)
	return t.setStatus(events, StatusThinking)
}

// applyTool records a tool call of the turn admissionID starting or
// finishing.
func (t *Translator) applyTool(admissionID string, tc hermes.ToolCall) []protocol.Event {
	if admissionID == "" || t.turnEnded(admissionID) {
		return nil
	}
	tr, events := t.ensureTurn(admissionID)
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
	if p.Running == nil || *p.Running || p.Pending == nil {
		return events
	}
	pending := map[string]bool{}
	for _, a := range *p.Pending {
		pending[a.AdmissionID] = true
	}
	for adm, tr := range t.turns.each {
		if !tr.ended() && !pending[adm] {
			events = append(events, t.endTurn(adm, "", true)...)
		}
	}
	return events
}

// userPrompts follows Hermes's complete list of pending rows: typed inputs
// (see inputQueue) and scheduled job reports (see reportQueue). running: the
// session runs a turn (unknown counts as busy).
func (t *Translator) userPrompts(rows []hermes.PendingAdmission, running, gap bool) []protocol.Event {
	events := t.inputs.listed(rows, !running && !t.turnsOpen(), gap)
	events = append(events, t.inputs.unlisted(gap)...)
	events = append(events, t.reports.listed(rows, gap)...)
	return append(events, t.reports.unlisted(gap)...)
}

// sendInput: the turn of an admission starts, so its waiting message or
// report (if any) is sent, before the reply opens.
func (t *Translator) sendInput(admissionID string) []protocol.Event {
	now := t.now().UTC()
	return append(t.inputs.started(admissionID, now), t.reports.started(admissionID, now)...)
}

// AdmissionFor is the Hermes admission id of the user message messageID
// (one Hermes listed as pending), or "" if unknown: what a cancel or steer
// of a waiting message names.
func (t *Translator) AdmissionFor(messageID string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.inputs.admissionOf(messageID)
}

// Restore makes the translator aware of prompts and tasks journaled before a
// restart: open prompts are closed (expired) if the next resume does not list
// them, and become answerable once it does; running subagent and process
// tasks keep receiving updates. Running turn (checklist) tasks are ended as
// failed, like the restart fails their turns' messages: the translator no
// longer knows the turn, so nothing else would end them (a turn still running
// starts its task again with its next todo.updated). The returned events
// journal that. Closed prompts and ended tasks are ignored.
func (t *Translator) Restore(prompts []protocol.Prompt, tasks []protocol.Task) []protocol.Event {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.restorePrompts(prompts)
	return t.restoreTasks(tasks)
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
	return append(events, protocol.ChatStatus(t.agentID, t.sessionID, s))
}

// FromHistory converts transcript bubbles (oldest first) to complete
// messages. Ids are "r:" + row id (see HistoryRowID); a user message keeps its
// submission id as ClientID. An assistant row with nothing to say is silent,
// and a silence marker closing one is dropped, as live (see finalText). A
// scheduled job's report is a KindReport user message (its body, titled with
// the job name); a wake-up row is the finished-work notice (workNotice; a
// legacy untyped one, which names no work, the generic line). A failed
// turn's row is a failed reply keeping Hermes's text; a compaction marker is
// an agent notice (noticeCompacted), never its summary.
func FromHistory(agentID string, msgs []hermes.RawMessage) []protocol.Message {
	return FromChatHistory(agentID, "", msgs)
}

// FromChatHistory is FromHistory for the chat sessionID ("" the Bot Chat):
// every message carries it.
func FromChatHistory(agentID, sessionID string, msgs []hermes.RawMessage) []protocol.Message {
	out := make([]protocol.Message, 0, len(msgs))
	for _, m := range msgs {
		if m.Kind == hermes.RowCompaction {
			n := compactionNotice(agentID, m)
			n.SessionID = sessionID
			out = append(out, n)
			continue
		}
		var role protocol.Role
		var clientID string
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
		text, state := m.Text, protocol.StateComplete
		var kind protocol.MessageKind
		var taskID string
		switch m.Kind {
		case hermes.RowChat:
			switch {
			case role == protocol.RoleAgent && m.DisplayKind == "failed_turn":
				state = protocol.StateFailed
			case role == protocol.RoleAgent:
				text, state = finalText(text)
			}
		case hermes.RowReport:
			kind = protocol.KindReport
		case hermes.RowWorkDone:
			kind, text = protocol.KindNotice, noticeWorkDone
			if m.Work != nil {
				text, taskID = workNotice(*m.Work), workTaskID(*m.Work)
			}
		default:
			continue
		}
		out = append(out, protocol.Message{
			ID:        historyPrefix + m.ID,
			AgentID:   agentID,
			SessionID: sessionID,
			ClientID:  clientID,
			Role:      role,
			Text:      text,
			State:     state,
			CreatedAt: m.CreatedAt.UTC(),
			Kind:      kind,
			Title:     m.Title,
			TaskID:    taskID,
			Activity:  historySteps(m.Steps),
		})
	}
	return out
}

// compactionNotice is a compaction marker read from the transcript: "r:" +
// its row id (hermes.CompactionID without one).
func compactionNotice(agentID string, m hermes.RawMessage) protocol.Message {
	id := m.ID
	if id == "" {
		id = hermes.CompactionID(m.CreatedAt)
	}
	return protocol.Message{
		ID:        historyPrefix + id,
		AgentID:   agentID,
		Role:      protocol.RoleAgent,
		Kind:      protocol.KindNotice,
		Text:      noticeCompacted,
		State:     protocol.StateComplete,
		CreatedAt: m.CreatedAt.UTC(),
	}
}

// historySteps is the activity of a reply loaded from history: its tool
// calls, all done. A call without an id gets "h" + its index.
func historySteps(steps []hermes.ToolStep) []protocol.Step {
	if len(steps) == 0 {
		return nil
	}
	out := make([]protocol.Step, len(steps))
	for i, s := range steps {
		id := s.ID
		if id == "" {
			id = "h" + strconv.Itoa(i)
		}
		out[i] = protocol.Step{ID: id, Tool: s.Name, Detail: shortDetail(s.Context), State: protocol.StepDone}
	}
	return out
}
