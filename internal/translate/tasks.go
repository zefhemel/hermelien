package translate

import (
	"fmt"
	"regexp"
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
// message.start (a hermes.WakeUp) ends the task.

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
	Kind       protocol.TaskKind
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

func (te *taskEntry) ended() bool { return !te.running() }

// TaskTarget returns how to act on the task taskID in Hermes.
func (t *Translator) TaskTarget(taskID string) (TaskTarget, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	te, ok := t.tasks.get(taskID)
	if !ok {
		return TaskTarget{}, false
	}
	tg := te.target
	tg.Running, tg.CanSteer = te.running(), te.t.CanSteer
	return tg, true
}

// applySubagent follows a delegated subagent of the turn admissionID (t.mu
// held).
func (t *Translator) applySubagent(admissionID string, p hermes.SubagentEvent) []protocol.Event {
	id := taskPrefix + p.ID
	te, known := t.tasks.get(id)
	switch p.Phase {
	case hermes.SubagentStarted:
		if known {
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
				CanSteer: true, CanStop: true, MessageID: t.messageFor(admissionID),
			},
			target:     TaskTarget{Kind: protocol.TaskSubagent, HermesID: p.ID},
			delegation: p.DelegationID,
		})

	case hermes.SubagentTool:
		if !known || !te.running() {
			return nil
		}
		finishSteps(te.t.Steps, protocol.StepDone)
		te.steps++
		detail := p.ToolPreview
		if detail == "" {
			detail = p.Text
		}
		te.t.Steps = append(te.t.Steps, protocol.Step{
			ID:     p.ID + ":" + strconv.Itoa(te.steps),
			Tool:   p.ToolName,
			Detail: shortDetail(detail),
			State:  protocol.StepRunning,
		})
		return []protocol.Event{protocol.TaskUpserted(te.snapshot())}

	case hermes.SubagentComplete:
		if !known || !te.running() {
			return nil
		}
		state, ok := subagentEnd(p.Status)
		if !ok {
			state = protocol.TaskFailed // it completed, and not as a success
		}
		summary := p.Summary
		if summary == "" {
			summary = p.Text
		}
		return t.endTask(te, state, oneLine(summary, maxSummary))
	}
	return nil
}

// subagentEnd is the task state a subagent's status ends it in, and false
// while the status does not say it ended.
func subagentEnd(status hermes.SubagentStatus) (state protocol.TaskState, ended bool) {
	switch status {
	case hermes.SubagentStatusCompleted:
		return protocol.TaskDone, true
	case hermes.SubagentStatusInterrupted:
		return protocol.TaskCancelled, true
	case hermes.SubagentStatusFailed:
		return protocol.TaskFailed, true
	}
	return "", false
}

// processEnd is how a background command that exited with exit (nil: not
// said) ends its task.
func processEnd(exit *int) (state protocol.TaskState, summary string) {
	if exit != nil && *exit != 0 {
		return protocol.TaskFailed, fmt.Sprintf(summaryExitFormat, *exit)
	}
	return protocol.TaskDone, summaryFinished
}

// applyTodos makes a turn's checklist its task's steps.
func (t *Translator) applyTodos(e hermes.Event, p hermes.TodoList) []protocol.Event {
	if e.AdmissionID == "" || t.turnEnded(e.AdmissionID) {
		return nil
	}
	steps := []protocol.Step{}
	for _, td := range p.Todos {
		var state protocol.StepState
		switch td.Status {
		case hermes.TodoCompleted:
			state = protocol.StepDone
		case hermes.TodoInProgress:
			state = protocol.StepRunning
		case hermes.TodoPending:
			state = protocol.StepPending
		default:
			continue // cancelled: not going to happen
		}
		steps = append(steps, protocol.Step{ID: td.ID, Tool: "todo", Detail: shortDetail(td.Content), State: state})
	}
	id := turnTaskPrefix + e.AdmissionID
	te, ok := t.tasks.get(id)
	if !ok {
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
	te, ok := t.tasks.live(turnTaskPrefix + admissionID)
	if !ok {
		return nil
	}
	state := protocol.TaskDone
	if failed {
		state = protocol.TaskFailed
	}
	return t.endTask(te, state, "")
}

// processStarted makes a task of a command the terminal tool started in the
// background.
func (t *Translator) processStarted(admissionID string, p hermes.BackgroundStarted) []protocol.Event {
	if _, ok := t.tasks.get(taskPrefix + p.ProcID); ok {
		return nil
	}
	return t.addTask(newProcessTask(p.ProcID, p.Command, t.messageFor(admissionID)))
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

// endProcessByWake ends the background command a wake-up turn (admission
// adm) reports, or records it as finished when it was never seen running.
// A command the wake-up does not name is the running one with its command.
func (t *Translator) endProcessByWake(adm string, p hermes.ProcEnd) []protocol.Event {
	var te *taskEntry
	procID := p.ProcID
	if procID != "" {
		te, _ = t.tasks.get(taskPrefix + procID)
	} else {
		for _, c := range t.tasks.each {
			if c.t.Kind == protocol.TaskProcess && c.running() && c.command == p.Command {
				te = c
				break
			}
		}
	}
	if te == nil {
		if procID == "" {
			procID = "wake:" + adm
		}
		te = newProcessTask(procID, p.Command, MessageIDForAdmission(adm))
		t.track(te)
	}
	if !te.running() {
		return nil
	}
	state, summary := processEnd(p.ExitCode)
	return t.endTask(te, state, summary)
}

// endDelegationByWake ends the subagents of the background delegation a
// wake-up turn (admission adm) reports, or records it as finished when none
// was seen.
func (t *Translator) endDelegationByWake(adm string, d hermes.DelegEnd) []protocol.Event {
	end := func(te *taskEntry) []protocol.Event {
		if d.Interrupted {
			return t.endTask(te, protocol.TaskCancelled, "")
		}
		return t.endTask(te, protocol.TaskDone, finishedSummary(te))
	}
	var events []protocol.Event
	known := false
	for _, te := range t.tasks.each {
		if te.t.Kind != protocol.TaskSubagent || d.ID == "" || te.delegation != d.ID {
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
	id := taskPrefix + d.ID
	if d.ID == "" {
		id = taskPrefix + "wake:" + adm
	}
	if _, ok := t.tasks.get(id); ok {
		return nil
	}
	title := plainTitle(d.Text, maxTitle)
	if title == "" {
		title = titleSubagent
	}
	te := &taskEntry{
		t:          protocol.Task{ID: id, Kind: protocol.TaskSubagent, Title: title, MessageID: MessageIDForAdmission(adm)},
		target:     TaskTarget{Kind: protocol.TaskSubagent},
		delegation: d.ID,
	}
	t.track(te)
	return end(te)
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
	te.t.AgentID, te.t.SessionID = t.agentID, t.sessionID
	if te.t.StartedAt.IsZero() {
		te.t.StartedAt = t.now().UTC()
	}
	if te.t.State == "" {
		te.t.State = protocol.TaskRunning
	}
	t.tasks.add(te.t.ID, te)
}

// endTask ends a running task. summary "" keeps the current one.
func (t *Translator) endTask(te *taskEntry, state protocol.TaskState, summary string) []protocol.Event {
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
	t.tasks.end(te.t.ID)
	return []protocol.Event{protocol.TaskUpserted(te.snapshot())}
}

// syncNeedsYou updates the tasks of the agent message messageID: a running
// task is needs_you while one of its turn's prompts is open.
func (t *Translator) syncNeedsYou(messageID string) []protocol.Event {
	if messageID == "" {
		return nil
	}
	want := protocol.TaskRunning
	if t.openPromptFor(messageID) {
		want = protocol.TaskNeedsYou
	}
	var events []protocol.Event
	for _, te := range t.tasks.each {
		if !te.running() || te.t.MessageID != messageID || te.t.State == want {
			continue
		}
		te.t.State = want
		events = append(events, protocol.TaskUpserted(te.snapshot()))
	}
	return events
}

// restoreTasks follows the running tasks journaled before a restart (see
// Restore), and ends the turn (checklist) tasks among them as failed.
func (t *Translator) restoreTasks(tasks []protocol.Task) []protocol.Event {
	var events []protocol.Event
	for _, tk := range tasks {
		if _, ok := t.tasks.get(tk.ID); ok || tk.AgentID != t.agentID || tk.SessionID != t.sessionID {
			continue
		}
		if tk.State != protocol.TaskRunning && tk.State != protocol.TaskNeedsYou {
			continue
		}
		te := restoredTask(tk)
		if tk.Kind == protocol.TaskTurn {
			// Not tracked: a later todo.updated of the same turn starts it anew.
			te.t.State = protocol.TaskRunning
			events = append(events, t.endTask(te, protocol.TaskFailed, "")...)
			continue
		}
		t.addTask(te)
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
func finishSteps(steps []protocol.Step, state protocol.StepState) {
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
	for _, te := range t.tasks.each {
		if !te.running() || te.target.HermesID == "" {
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
	byID := map[string]hermes.Subagent{}
	for _, s := range list {
		byID[s.ID] = s
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.reconcileKind(protocol.TaskSubagent, func(id string) (taskVerdict, bool) {
		s, ok := byID[id]
		if !ok {
			return taskVerdict{state: protocol.TaskDone}, false
		}
		state, _ := subagentEnd(s.Status)
		return taskVerdict{state: state, canSteer: &s.AcceptingSteer}, true
	})
}

// ReconcileProcesses settles running process tasks against process.list: an
// exited process ends its task (failed on a non-zero exit code), and one
// missing from reconcileMisses lists in a row has finished. Only changes are
// returned.
func (t *Translator) ReconcileProcesses(list []hermes.Process) []protocol.Event {
	byID := map[string]hermes.Process{}
	for _, p := range list {
		byID[p.ID] = p
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.reconcileKind(protocol.TaskProcess, func(id string) (taskVerdict, bool) {
		p, ok := byID[id]
		if !ok {
			state, summary := processEnd(nil)
			return taskVerdict{state: state, summary: summary}, false
		}
		if p.Status != "exited" {
			return taskVerdict{}, true
		}
		state, summary := processEnd(p.ExitCode)
		return taskVerdict{state: state, summary: summary}, true
	})
}

// taskVerdict is what a Hermes list says of a running task.
type taskVerdict struct {
	// state is the state it ended in ("" still running). The verdict of a
	// task missing from the list is applied once it missed reconcileMisses
	// lists in a row.
	state protocol.TaskState
	// summary is its summary; "" keeps the task's own, and says it
	// finished when it is done and has none.
	summary string
	// canSteer: whether it takes steering now (nil: the list does not say).
	canSteer *bool
}

// reconcileKind settles the running tasks of kind against a Hermes list:
// lookup is the verdict on the task hermesID, and false if the list does not
// have it. Only changes are returned.
func (t *Translator) reconcileKind(kind protocol.TaskKind, lookup func(hermesID string) (taskVerdict, bool)) []protocol.Event {
	var events []protocol.Event
	for _, te := range t.tasks.each {
		if !te.running() || te.t.Kind != kind || te.target.HermesID == "" {
			continue
		}
		v, listed := lookup(te.target.HermesID)
		if listed {
			te.missed = 0
		} else if te.missed++; te.missed < reconcileMisses {
			continue
		}
		if v.state != "" {
			summary := v.summary
			if summary == "" && v.state == protocol.TaskDone {
				summary = finishedSummary(te)
			}
			events = append(events, t.endTask(te, v.state, summary)...)
			continue
		}
		if v.canSteer != nil && te.t.CanSteer != *v.canSteer {
			te.t.CanSteer = *v.canSteer
			events = append(events, protocol.TaskUpserted(te.snapshot()))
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
