package translate

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"hermelien/internal/hermes"
	"hermelien/internal/protocol"
)

// Tasks: background work the owner can follow, steer and stop
// (docs/hermes-protocol-notes.md, "Background work"): delegated subagents
// (subagent.*), commands started in the background (a terminal call with
// background:true), and a turn's checklist (todo.updated). Hermes wakes the
// agent with a new turn when background work finishes; that turn's
// message.start (display_kind process_complete / async_delegation_complete)
// ends the task.

// Task id schemes: "t:" + subagent id, "t:" + process id ("proc_…"),
// "t:turn:" + admission id, "t:" + delegation id (a finished delegation seen
// only through its wake-up turn).
const (
	taskPrefix     = "t:"
	turnTaskPrefix = "t:turn:"
)

// reconcileMisses is how many refreshes in a row must miss a running task
// before it is taken as finished (a list taken just before the work shows
// up, or a transient empty answer, must not end it).
const reconcileMisses = 2

// endedTaskMemory bounds how many ended tasks are remembered.
const endedTaskMemory = 256

// maxTitle bounds a task title (runes).
const maxTitle = 80

// maxSummary bounds a task summary (runes).
const maxSummary = 280

// Exact task copy (the client shows it verbatim).
const (
	titleProcess      = "Running a command in the background"
	titleProcessEnded = "Ran a command in the background"
	titleChecklist    = "Working through a checklist"
	titleSubagent     = "A helper task"
	summaryFinished   = "Finished"
	summaryExitFormat = "Finished with an error (exit code %d)"
)

// TaskTarget says how to act on a task in Hermes.
type TaskTarget struct {
	Kind       string // protocol.TaskSubagent | TaskProcess | TaskTurn
	HermesID   string // subagent id, process id, or admission id (turn)
	Generation int64  // the turn's execution_generation (turn tasks; 0 if unknown)
	Running    bool   // the task is still running (or waiting on the owner)
	CanSteer   bool   // it takes new instructions now
}

type taskEntry struct {
	t          protocol.Task
	target     TaskTarget
	delegation string // delegation id (subagents)
	command    string // the command (processes)
	steps      int    // step ids issued (subagents)
	missed     int    // consecutive refreshes whose list did not show it
}

func (te *taskEntry) running() bool {
	return te.t.State == protocol.TaskRunning || te.t.State == protocol.TaskNeedsYou
}

// TaskTarget returns how to act on the task taskID in Hermes.
func (t *Translator) TaskTarget(taskID string) (TaskTarget, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	te := t.tasks[taskID]
	if te == nil {
		return TaskTarget{}, false
	}
	tg := te.target
	tg.Running, tg.CanSteer = te.running(), te.t.CanSteer
	return tg, true
}

type subagentPayload struct {
	SubagentID   string `json:"subagent_id"`
	Goal         string `json:"goal"`
	DelegationID string `json:"delegation_id"`
	ToolName     string `json:"tool_name"`
	ToolPreview  string `json:"tool_preview"`
	Text         string `json:"text"`
	Status       string `json:"status"`
	Summary      string `json:"summary"`
}

type todoPayload struct {
	Todos []struct {
		ID      string `json:"id"`
		Content string `json:"content"`
		Status  string `json:"status"`
	} `json:"todos"`
}

// applyTask handles subagent.* and todo.updated (t.mu held).
func (t *Translator) applyTask(e hermes.Event) []protocol.Event {
	if e.Kind == "todo.updated" {
		return t.applyTodos(e)
	}
	var p subagentPayload
	if json.Unmarshal(e.Payload, &p) != nil || p.SubagentID == "" {
		return nil
	}
	id := taskPrefix + p.SubagentID
	te := t.tasks[id]
	switch e.Kind {
	case "subagent.spawn_requested", "subagent.start":
		if te != nil {
			if te.delegation == "" {
				te.delegation = p.DelegationID
			}
			return nil
		}
		title := plainTitle(p.Goal, maxTitle)
		if title == "" {
			title = titleSubagent
		}
		return t.addTask(&taskEntry{
			t: protocol.Task{
				ID: id, Kind: protocol.TaskSubagent, Title: title,
				CanSteer: true, CanStop: true, MessageID: t.messageFor(e.AdmissionID),
			},
			target:     TaskTarget{Kind: protocol.TaskSubagent, HermesID: p.SubagentID},
			delegation: p.DelegationID,
		})

	case "subagent.tool":
		if te == nil || !te.running() {
			return nil
		}
		finishSteps(te.t.Steps, protocol.StepDone)
		te.steps++
		detail := p.ToolPreview
		if detail == "" {
			detail = p.Text
		}
		te.t.Steps = append(te.t.Steps, protocol.Step{
			ID:     p.SubagentID + ":" + strconv.Itoa(te.steps),
			Tool:   p.ToolName,
			Detail: shortDetail(detail),
			State:  protocol.StepRunning,
		})
		return []protocol.Event{protocol.TaskUpserted(te.snapshot())}

	case "subagent.complete":
		if te == nil || !te.running() {
			return nil
		}
		state := protocol.TaskFailed
		switch p.Status {
		case "completed":
			state = protocol.TaskDone
		case "interrupted":
			state = protocol.TaskCancelled
		}
		summary := p.Summary
		if summary == "" {
			summary = p.Text
		}
		return t.endTask(te, state, oneLine(summary, maxSummary))
	}
	return nil
}

// applyTodos makes a turn's checklist its task's steps.
func (t *Translator) applyTodos(e hermes.Event) []protocol.Event {
	var p todoPayload
	if e.AdmissionID == "" || t.finished[e.AdmissionID] || json.Unmarshal(e.Payload, &p) != nil {
		return nil
	}
	steps := []protocol.Step{}
	for _, td := range p.Todos {
		var state string
		switch td.Status {
		case "completed":
			state = protocol.StepDone
		case "in_progress":
			state = protocol.StepRunning
		case "pending":
			state = protocol.StepPending
		default:
			continue // cancelled: not going to happen
		}
		steps = append(steps, protocol.Step{ID: td.ID, Tool: "todo", Detail: shortDetail(td.Content), State: state})
	}
	id := turnTaskPrefix + e.AdmissionID
	te := t.tasks[id]
	if te == nil {
		return t.addTask(&taskEntry{
			t: protocol.Task{
				ID: id, Kind: protocol.TaskTurn, Title: titleChecklist, Steps: steps,
				CanStop: true, MessageID: MessageIDForAdmission(e.AdmissionID),
			},
			target: TaskTarget{Kind: protocol.TaskTurn, HermesID: e.AdmissionID, Generation: e.Generation},
		})
	}
	if !te.running() {
		return nil
	}
	if e.Generation != 0 {
		te.target.Generation = e.Generation
	}
	te.t.Steps = steps
	return []protocol.Event{protocol.TaskUpserted(te.snapshot())}
}

// endTurnTask ends a turn's checklist task when the turn ends.
func (t *Translator) endTurnTask(admissionID string, failed bool) []protocol.Event {
	te := t.tasks[turnTaskPrefix+admissionID]
	if te == nil || !te.running() {
		return nil
	}
	state := protocol.TaskDone
	if failed {
		state = protocol.TaskFailed
	}
	return t.endTask(te, state, "")
}

type terminalPayload struct {
	Name string `json:"name"`
	Args struct {
		Background bool   `json:"background"`
		Command    string `json:"command"`
	} `json:"args"`
	Result json.RawMessage `json:"result"`
}

// processStarted makes a task of a command the terminal tool started in the
// background (its result names the process).
func (t *Translator) processStarted(admissionID string, payload json.RawMessage) []protocol.Event {
	var p terminalPayload
	if json.Unmarshal(payload, &p) != nil || p.Name != "terminal" || !p.Args.Background {
		return nil
	}
	// The result is a JSON object, usually sent as a string.
	raw := p.Result
	var s string
	if json.Unmarshal(raw, &s) == nil {
		raw = json.RawMessage(s)
	}
	var res struct {
		SessionID string `json:"session_id"`
	}
	if json.Unmarshal(raw, &res) != nil || !strings.HasPrefix(res.SessionID, "proc_") {
		return nil
	}
	if t.tasks[taskPrefix+res.SessionID] != nil {
		return nil
	}
	return t.addTask(newProcessTask(res.SessionID, p.Args.Command, t.messageFor(admissionID)))
}

func newProcessTask(procID, command, messageID string) *taskEntry {
	return &taskEntry{
		t: protocol.Task{
			ID: taskPrefix + procID, Kind: protocol.TaskProcess, Title: titleProcess,
			Steps:   []protocol.Step{{ID: procID, Tool: "terminal", Detail: shortDetail(command), State: protocol.StepRunning}},
			CanStop: true, MessageID: messageID,
		},
		target:  TaskTarget{Kind: protocol.TaskProcess, HermesID: procID},
		command: command,
	}
}

var (
	procIDPattern     = regexp.MustCompile(`\bproc_[0-9a-f]+\b`)
	delegationPattern = regexp.MustCompile(`\bdeleg_[0-9a-f]+\b`)
	exitCodePattern   = regexp.MustCompile(`exit code (-?\d+)`)
	// "Subagent Task Completed: <goal>" / "Subagent Task Interrupted: <goal>".
	delegationTextPattern = regexp.MustCompile(`(?s)^\s*Subagent Task (\w+):\s*(.*)$`)
)

type wakePayload struct {
	DisplayKind string `json:"display_kind"`
	DisplayText string `json:"display_text"`
	Text        string `json:"text"`
}

// wakeUp ends the background work a wake-up turn reports (or records it as
// finished when it was never seen running).
func (t *Translator) wakeUp(admissionID string, payload json.RawMessage) []protocol.Event {
	var p wakePayload
	if json.Unmarshal(payload, &p) != nil {
		return nil
	}
	msg := MessageIDForAdmission(admissionID)
	switch p.DisplayKind {
	case "process_complete":
		command := strings.TrimSpace(strings.TrimPrefix(p.DisplayText, "Background Process Finished:"))
		state, summary := protocol.TaskDone, summaryFinished
		if m := exitCodePattern.FindStringSubmatch(p.Text); m != nil && m[1] != "0" {
			code, _ := strconv.Atoi(m[1])
			state, summary = protocol.TaskFailed, fmt.Sprintf(summaryExitFormat, code)
		}
		var te *taskEntry
		procID := procIDPattern.FindString(p.Text)
		if procID != "" {
			te = t.tasks[taskPrefix+procID]
		} else {
			for _, id := range t.taskOrder {
				if c := t.tasks[id]; c != nil && c.t.Kind == protocol.TaskProcess && c.running() && c.command == command {
					te = c
					break
				}
			}
		}
		if te == nil {
			if procID == "" {
				procID = "wake:" + admissionID
			}
			te = newProcessTask(procID, command, msg)
			t.track(te)
		}
		if !te.running() {
			return nil
		}
		return t.endTask(te, state, summary)

	case "async_delegation_complete":
		outcome, goal := "", p.DisplayText
		if m := delegationTextPattern.FindStringSubmatch(p.DisplayText); m != nil {
			outcome, goal = m[1], m[2]
		}
		end := func(te *taskEntry) []protocol.Event {
			if outcome == "Interrupted" {
				return t.endTask(te, protocol.TaskCancelled, "")
			}
			return t.endTask(te, protocol.TaskDone, finishedSummary(te))
		}
		deleg := delegationPattern.FindString(p.Text)
		var events []protocol.Event
		known := false
		for _, id := range t.taskOrder {
			te := t.tasks[id]
			if te == nil || te.t.Kind != protocol.TaskSubagent || deleg == "" || te.delegation != deleg {
				continue
			}
			known = true
			if te.running() {
				events = append(events, end(te)...)
			}
		}
		if known {
			return events
		}
		id := taskPrefix + deleg
		if deleg == "" {
			id = taskPrefix + "wake:" + admissionID
		}
		if t.tasks[id] != nil {
			return nil
		}
		title := plainTitle(goal, maxTitle)
		if title == "" {
			title = titleSubagent
		}
		te := &taskEntry{
			t:          protocol.Task{ID: id, Kind: protocol.TaskSubagent, Title: title, MessageID: msg},
			target:     TaskTarget{Kind: protocol.TaskSubagent},
			delegation: deleg,
		}
		t.track(te)
		return end(te)
	}
	return nil
}

// messageFor is the message of the turn admissionID ("" if unknown).
func (t *Translator) messageFor(admissionID string) string {
	if admissionID == "" {
		return t.activeMessage()
	}
	return MessageIDForAdmission(admissionID)
}

// addTask starts tracking a task and returns its first upsert. A task whose
// turn has an open prompt starts as needs_you.
func (t *Translator) addTask(te *taskEntry) []protocol.Event {
	t.track(te)
	if te.running() {
		te.t.State = protocol.TaskRunning
		if t.openPromptFor(te.t.MessageID) {
			te.t.State = protocol.TaskNeedsYou
		}
	}
	return []protocol.Event{protocol.TaskUpserted(te.snapshot())}
}

// track starts tracking a task (running unless it says otherwise).
func (t *Translator) track(te *taskEntry) {
	te.t.AgentID = t.agentID
	if te.t.StartedAt.IsZero() {
		te.t.StartedAt = t.now().UTC()
	}
	if te.t.State == "" {
		te.t.State = protocol.TaskRunning
	}
	t.tasks[te.t.ID] = te
	t.taskOrder = append(t.taskOrder, te.t.ID)
}

// endTask ends a running task. summary "" keeps the current one.
func (t *Translator) endTask(te *taskEntry, state, summary string) []protocol.Event {
	stepState := protocol.StepDone
	if state != protocol.TaskDone {
		stepState = protocol.StepFailed
	}
	if te.t.Kind != protocol.TaskTurn {
		finishSteps(te.t.Steps, stepState) // a checklist keeps its own states
	}
	te.t.State = state
	if te.t.Kind == protocol.TaskProcess && te.t.Title == titleProcess {
		te.t.Title = titleProcessEnded
	}
	if summary != "" {
		te.t.Summary = summary
	}
	now := t.now().UTC()
	te.t.EndedAt = &now
	te.t.CanStop, te.t.CanSteer = false, false
	t.forgetEnded()
	return []protocol.Event{protocol.TaskUpserted(te.snapshot())}
}

// forgetEnded bounds the memory of ended tasks.
func (t *Translator) forgetEnded() {
	ended := 0
	for _, id := range t.taskOrder {
		if te := t.tasks[id]; te != nil && !te.running() {
			ended++
		}
	}
	for i := 0; ended > endedTaskMemory && i < len(t.taskOrder); {
		id := t.taskOrder[i]
		if te := t.tasks[id]; te != nil && !te.running() {
			delete(t.tasks, id)
			t.taskOrder = append(t.taskOrder[:i], t.taskOrder[i+1:]...)
			ended--
			continue
		}
		i++
	}
}

// refreshNeedsYou updates the tasks of the agent message messageID: a running
// task is needs_you while one of its turn's prompts is open.
func (t *Translator) refreshNeedsYou(messageID string) []protocol.Event {
	if messageID == "" {
		return nil
	}
	want := protocol.TaskRunning
	if t.openPromptFor(messageID) {
		want = protocol.TaskNeedsYou
	}
	var events []protocol.Event
	for _, id := range t.taskOrder {
		te := t.tasks[id]
		if te == nil || !te.running() || te.t.MessageID != messageID || te.t.State == want {
			continue
		}
		te.t.State = want
		events = append(events, protocol.TaskUpserted(te.snapshot()))
	}
	return events
}

// restoredTask rebuilds the Hermes side of a journaled task from its id.
func restoredTask(tk protocol.Task) *taskEntry {
	te := &taskEntry{t: tk, steps: len(tk.Steps)}
	te.target.Kind = tk.Kind
	switch {
	case strings.HasPrefix(tk.ID, turnTaskPrefix):
		te.target.HermesID = strings.TrimPrefix(tk.ID, turnTaskPrefix)
	default:
		te.target.HermesID = strings.TrimPrefix(tk.ID, taskPrefix)
	}
	if tk.Kind == protocol.TaskProcess && len(tk.Steps) > 0 {
		te.command = tk.Steps[0].Detail
	}
	return te
}

// snapshot is the task with its own copy of the steps.
func (te *taskEntry) snapshot() protocol.Task {
	tk := te.t
	if tk.Steps != nil {
		tk.Steps = append([]protocol.Step(nil), tk.Steps...)
	}
	return tk
}

// finishSteps ends the running steps.
func finishSteps(steps []protocol.Step, state string) {
	for i := range steps {
		if steps[i].State == protocol.StepRunning {
			steps[i].State = state
		}
	}
}

var (
	headingMarks = regexp.MustCompile(`^#{1,6}\s+`)
	strongMarks  = regexp.MustCompile(`\*\*|__`)
	emphasis     = regexp.MustCompile(`(^|[\s(\[])[*_]([^*_\s](?:[^*_]*[^*_\s])?)[*_]($|[\s.,;:!?)\]])`)
)

// plainTitle is the first non-empty line of s without its markdown (code
// spans, emphasis, heading marks), cut to max runes. Agents write goals in
// markdown; a title shows it as text.
func plainTitle(s string, max int) string {
	for _, l := range strings.Split(s, "\n") {
		l = headingMarks.ReplaceAllString(strings.TrimSpace(l), "")
		l = strings.ReplaceAll(l, "`", "")
		l = strongMarks.ReplaceAllString(l, "")
		l = emphasis.ReplaceAllString(l, "$1$2$3")
		if l = strings.Join(strings.Fields(l), " "); l != "" {
			return cut(l, max)
		}
	}
	return ""
}

// oneLine is s with its whitespace collapsed, cut to max runes.
func oneLine(s string, max int) string {
	return cut(strings.Join(strings.Fields(s), " "), max)
}

func cut(s string, max int) string {
	if r := []rune(s); len(r) > max {
		return strings.TrimSpace(string(r[:max])) + "…"
	}
	return s
}

// RunningWork reports whether a running subagent or process task is being
// followed (the server refreshes them from subagent.list / process.list).
func (t *Translator) RunningWork() (subagents, processes bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, id := range t.taskOrder {
		te := t.tasks[id]
		if te == nil || !te.running() || te.target.HermesID == "" {
			continue
		}
		switch te.t.Kind {
		case protocol.TaskSubagent:
			subagents = true
		case protocol.TaskProcess:
			processes = true
		}
	}
	return subagents, processes
}

// ReconcileSubagents settles running subagent tasks against subagent.list:
// a subagent missing from reconcileMisses lists in a row has finished
// (finished subagents leave the list) and one that no longer accepts
// steering loses its steer action. Only changes are returned.
func (t *Translator) ReconcileSubagents(list []hermes.Subagent) []protocol.Event {
	t.mu.Lock()
	defer t.mu.Unlock()
	byID := map[string]hermes.Subagent{}
	for _, s := range list {
		byID[s.ID] = s
	}
	var events []protocol.Event
	for _, id := range slices.Clone(t.taskOrder) {
		te := t.tasks[id]
		if te == nil || !te.running() || te.t.Kind != protocol.TaskSubagent || te.target.HermesID == "" {
			continue
		}
		s, ok := byID[te.target.HermesID]
		if !ok {
			if te.missed++; te.missed >= reconcileMisses {
				events = append(events, t.endTask(te, protocol.TaskDone, finishedSummary(te))...)
			}
			continue
		}
		te.missed = 0
		switch s.Status {
		case "completed":
			events = append(events, t.endTask(te, protocol.TaskDone, finishedSummary(te))...)
			continue
		case "interrupted":
			events = append(events, t.endTask(te, protocol.TaskCancelled, "")...)
			continue
		case "failed", "error", "timeout":
			events = append(events, t.endTask(te, protocol.TaskFailed, "")...)
			continue
		}
		if te.t.CanSteer != s.AcceptingSteer {
			te.t.CanSteer = s.AcceptingSteer
			events = append(events, protocol.TaskUpserted(te.snapshot()))
		}
	}
	return events
}

// ReconcileProcesses settles running process tasks against process.list: an
// exited process ends its task (failed on a non-zero exit code), and one
// missing from reconcileMisses lists in a row has finished. Only changes are
// returned.
func (t *Translator) ReconcileProcesses(list []hermes.Process) []protocol.Event {
	t.mu.Lock()
	defer t.mu.Unlock()
	byID := map[string]hermes.Process{}
	for _, p := range list {
		byID[p.ID] = p
	}
	var events []protocol.Event
	for _, id := range slices.Clone(t.taskOrder) {
		te := t.tasks[id]
		if te == nil || !te.running() || te.t.Kind != protocol.TaskProcess || te.target.HermesID == "" {
			continue
		}
		p, ok := byID[te.target.HermesID]
		if !ok {
			if te.missed++; te.missed >= reconcileMisses {
				events = append(events, t.endTask(te, protocol.TaskDone, summaryFinished)...)
			}
			continue
		}
		te.missed = 0
		if p.Status != "exited" {
			continue
		}
		if p.ExitCode != nil && *p.ExitCode != 0 {
			events = append(events, t.endTask(te, protocol.TaskFailed, fmt.Sprintf(summaryExitFormat, *p.ExitCode))...)
		} else {
			events = append(events, t.endTask(te, protocol.TaskDone, summaryFinished)...)
		}
	}
	return events
}

// finishedSummary keeps a task's own summary, or says it finished.
func finishedSummary(te *taskEntry) string {
	if te.t.Summary != "" {
		return ""
	}
	return summaryFinished
}
