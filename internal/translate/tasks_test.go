package translate

import (
	"reflect"
	"strings"
	"testing"

	"hermelien/internal/hermes"
	"hermelien/internal/protocol"
)

func tasks(t *testing.T, events []protocol.Event) []protocol.Task {
	t.Helper()
	var out []protocol.Task
	for _, e := range events {
		if e.Type != protocol.TypeTaskUpserted {
			continue
		}
		v, err := e.Decode()
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, v.(protocol.Task))
	}
	return out
}

// The recorded background delegation: a running subagent task titled from
// its goal, done with its summary when subagent.complete arrives; the
// wake-up turn does not add a second task.
func TestSubagentTask(t *testing.T) {
	tr := newTest()
	steps, events, _ := run(tr, recordedEvents(t, "subagent.jsonl"))
	ts := tasks(t, events)
	if len(ts) < 2 {
		t.Fatalf("want running and done, got %+v", ts)
	}
	first, last := ts[0], ts[len(ts)-1]
	if first.ID != last.ID {
		t.Errorf("more than one task: %+v", ts)
	}
	if first.Kind != protocol.TaskSubagent || first.State != protocol.TaskRunning || !first.CanStop || !first.CanSteer ||
		first.Title != "List three prime numbers and report them." || !strings.HasPrefix(first.MessageID, "a:") {
		t.Errorf("first %+v", first)
	}
	if last.State != protocol.TaskDone || last.EndedAt == nil || last.CanStop || last.CanSteer || !strings.Contains(last.Summary, "2,3,5") {
		t.Errorf("last %+v", last)
	}
	target, ok := tr.TaskTarget(first.ID)
	if !ok || (target.Kind != protocol.TaskSubagent || target.HermesID != "sa-0-ec6812c2") {
		t.Errorf("target %+v", target)
	}
	checkGolden(t, "subagent.json", steps)
}

func TestSubagentSteps(t *testing.T) {
	tr := newTest()
	start := `{"subagent_id":"sa-1","goal":"Find the cheapest flight\nto Lisbon in May and book nothing","delegation_id":"deleg_1"}`
	evs, _ := tr.Apply(ev("subagent.start", "adm", 3, start))
	ts := tasks(t, evs)
	if len(ts) != 1 || ts[0].Title != "Find the cheapest flight" || ts[0].ID != "t:sa-1" {
		t.Fatalf("%+v", ts)
	}
	if evs, _ := tr.Apply(ev("subagent.spawn_requested", "adm", 3, start)); len(evs) != 0 {
		t.Errorf("re-announced: %+v", evs)
	}
	tr.Apply(ev("subagent.tool", "adm", 3, `{"subagent_id":"sa-1","tool_name":"web_search","tool_preview":"flights lisbon may"}`))
	evs, _ = tr.Apply(ev("subagent.tool", "adm", 3, `{"subagent_id":"sa-1","tool_name":"browser_navigate","text":"kayak.com"}`))
	ts = tasks(t, evs)
	if len(ts) != 1 || len(ts[0].Steps) != 2 {
		t.Fatalf("%+v", ts)
	}
	s := ts[0].Steps
	if s[0].Tool != "web_search" || s[0].State != protocol.StepDone || s[0].Detail != "flights lisbon may" ||
		s[1].Tool != "browser_navigate" || s[1].State != protocol.StepRunning || s[0].ID == s[1].ID {
		t.Errorf("steps %+v", s)
	}
	for _, k := range []string{"subagent.thinking", "subagent.progress", "subagent.text"} {
		if evs, _ := tr.Apply(ev(k, "adm", 3, `{"subagent_id":"sa-1","text":"hmm"}`)); len(evs) != 0 {
			t.Errorf("%s: %+v", k, evs)
		}
	}
	evs, _ = tr.Apply(ev("subagent.complete", "adm", 3, `{"subagent_id":"sa-1","status":"failed","summary":"No flights found."}`))
	ts = tasks(t, evs)
	if len(ts) != 1 || ts[0].State != protocol.TaskFailed || ts[0].Summary != "No flights found." || ts[0].Steps[1].State != protocol.StepFailed {
		t.Fatalf("%+v", ts)
	}
	for status, want := range map[string]protocol.TaskState{"completed": protocol.TaskDone, "timeout": protocol.TaskFailed, "error": protocol.TaskFailed, "interrupted": protocol.TaskCancelled} {
		tr := newTest()
		tr.Apply(ev("subagent.start", "adm", 3, start))
		evs, _ := tr.Apply(ev("subagent.complete", "adm", 3, `{"subagent_id":"sa-1","status":"`+status+`"}`))
		if ts := tasks(t, evs); len(ts) != 1 || ts[0].State != want {
			t.Errorf("%s: %+v", status, ts)
		}
	}
}

// A background process starts as a task from the terminal call that
// launched it and ends with the wake-up turn Hermes starts for it.
func TestProcessCompletionEndsTask(t *testing.T) {
	tr := newTest()
	evs, _ := tr.Apply(ev("tool.complete", "adm", 3, `{"name":"terminal","tool_id":"c1","args":{"background":true,"command":"sleep 20; echo done"},"result":"{\"output\": \"Background process started\", \"session_id\": \"proc_b3c880963dac\"}"}`))
	ts := tasks(t, evs)
	if len(ts) != 1 {
		t.Fatalf("%+v", ts)
	}
	p := ts[0]
	if p.ID != "t:proc_b3c880963dac" || p.Kind != protocol.TaskProcess || p.State != protocol.TaskRunning || !p.CanStop || p.CanSteer ||
		p.MessageID != "a:adm" || len(p.Steps) != 1 || p.Steps[0].Detail != "sleep 20; echo done" || strings.Contains(p.Title, "sleep") {
		t.Fatalf("%+v", p)
	}
	if tg, ok := tr.TaskTarget(p.ID); !ok || tg.Kind != protocol.TaskProcess || tg.HermesID != "proc_b3c880963dac" {
		t.Errorf("target %+v %v", tg, ok)
	}
	// A foreground terminal call is not a task.
	if evs, _ := tr.Apply(ev("tool.complete", "adm", 3, `{"name":"terminal","tool_id":"c2","args":{"command":"date"},"result":"{\"output\":\"x\"}"}`)); len(tasks(t, evs)) != 0 {
		t.Errorf("foreground: %+v", evs)
	}
	evs, _ = tr.Apply(ev("message.start", "wake", 4, `{"display_kind":"process_complete","display_text":"Background Process Finished: sleep 20; echo done","text":"[IMPORTANT: Background process proc_b3c880963dac completed normally (exit code 0).\nCommand: sleep 20; echo done"}`))
	ts = tasks(t, evs)
	if len(ts) != 1 || ts[0].ID != p.ID || ts[0].State != protocol.TaskDone || ts[0].EndedAt == nil || ts[0].CanStop || ts[0].Steps[0].State != protocol.StepDone {
		t.Fatalf("%+v", ts)
	}
	if ms := messages(t, evs); len(ms) != 2 || ms[0].Kind != protocol.KindNotice || ms[1].ID != "a:wake" {
		t.Errorf("the wake-up turn is still a message, after its notice: %+v", evs)
	}

	// An unknown process that finished with an error: a finished, failed task.
	tr = newTest()
	evs, _ = tr.Apply(ev("message.start", "wake2", 4, `{"display_kind":"process_complete","display_text":"Background Process Finished: make test","text":"[IMPORTANT: Background process proc_aaaa exited with exit code 2.\nCommand: make test"}`))
	ts = tasks(t, evs)
	if len(ts) != 1 || ts[0].ID != "t:proc_aaaa" || ts[0].State != protocol.TaskFailed || ts[0].EndedAt == nil || ts[0].Steps[0].Detail != "make test" {
		t.Fatalf("%+v", ts)
	}

	// Recorded.
	steps, events, _ := run(newTest(), recordedEvents(t, "process.jsonl"))
	ts = tasks(t, events)
	if len(ts) != 2 || ts[0].State != protocol.TaskRunning || ts[1].State != protocol.TaskDone || ts[0].ID != ts[1].ID {
		t.Fatalf("recorded: %+v", ts)
	}
	checkGolden(t, "process.json", steps)
}

func TestAsyncDelegationEndsTask(t *testing.T) {
	tr := newTest()
	tr.Apply(ev("subagent.start", "adm", 3, `{"subagent_id":"sa-1","goal":"Count","delegation_id":"deleg_ab12"}`))
	evs, _ := tr.Apply(ev("message.start", "wake", 4, `{"display_kind":"async_delegation_complete","display_text":"Subagent Task Completed: Count","text":"[ASYNC DELEGATION BATCH COMPLETE — deleg_ab12]\n..."}`))
	ts := tasks(t, evs)
	if len(ts) != 1 || ts[0].ID != "t:sa-1" || ts[0].State != protocol.TaskDone {
		t.Fatalf("%+v", ts)
	}
	// Nothing known about it: a finished task.
	tr = newTest()
	evs, _ = tr.Apply(ev("message.start", "wake", 4, `{"display_kind":"async_delegation_complete","display_text":"Subagent Task Completed: Count sheep","text":"[ASYNC DELEGATION BATCH COMPLETE — deleg_cd34]"}`))
	ts = tasks(t, evs)
	if len(ts) != 1 || ts[0].Kind != protocol.TaskSubagent || ts[0].State != protocol.TaskDone || ts[0].Title != "Count sheep" || ts[0].EndedAt == nil {
		t.Fatalf("%+v", ts)
	}
}

func TestTodoTurnTask(t *testing.T) {
	tr := newTest()
	tr.Apply(ev("message.start", "adm", 5, `{}`))
	evs, _ := tr.Apply(ev("todo.updated", "adm", 5, `{"revision":1,"todos":[{"id":"1","content":"Read the file","status":"completed"},{"id":"2","content":"Fix the bug","status":"in_progress"},{"id":"3","content":"Run tests","status":"pending"},{"id":"4","content":"Dropped","status":"cancelled"}]}`))
	ts := tasks(t, evs)
	if len(ts) != 1 {
		t.Fatalf("%+v", ts)
	}
	tk := ts[0]
	if tk.Kind != protocol.TaskTurn || tk.State != protocol.TaskRunning || tk.MessageID != "a:adm" || !tk.CanStop || tk.CanSteer {
		t.Errorf("%+v", tk)
	}
	var got []string
	for _, s := range tk.Steps {
		got = append(got, s.Detail+"="+string(s.State))
	}
	if want := []string{"Read the file=done", "Fix the bug=running", "Run tests=pending"}; !reflect.DeepEqual(got, want) {
		t.Errorf("steps %v", got)
	}
	if tg, ok := tr.TaskTarget(tk.ID); !ok || tg.Kind != protocol.TaskTurn || tg.Generation != 5 {
		t.Errorf("target %+v", tg)
	}
	evs, _ = tr.Apply(ev("todo.updated", "adm", 5, `{"revision":2,"todos":[{"id":"1","content":"Read the file","status":"completed"},{"id":"2","content":"Fix the bug","status":"completed"}]}`))
	if ts := tasks(t, evs); len(ts) != 1 || ts[0].ID != tk.ID || len(ts[0].Steps) != 2 {
		t.Fatalf("%+v", ts)
	}
	evs, _ = tr.Apply(ev("message.complete", "adm", 5, `{"text":"ok","status":"complete"}`))
	if ts := tasks(t, evs); len(ts) != 1 || ts[0].State != protocol.TaskDone || ts[0].EndedAt == nil || ts[0].CanStop {
		t.Fatalf("%+v", ts)
	}
}

// A task is "needs you" while a prompt of its turn is open.
func TestTaskNeedsYou(t *testing.T) {
	tr := newTest()
	tr.Apply(ev("message.start", "adm", 7, `{}`))
	tr.Apply(ev("subagent.start", "adm", 7, `{"subagent_id":"sa-1","goal":"Clean up"}`))
	evs, _ := tr.Apply(ev("approval.request", "adm", 7, approvalReq))
	ts := tasks(t, evs)
	if len(ts) != 1 || ts[0].State != protocol.TaskNeedsYou {
		t.Fatalf("%+v", ts)
	}
	evs, _ = tr.Apply(ev("approval.settled", "adm", 7, `{"prompt_id":"ap1"}`))
	if ts := tasks(t, evs); len(ts) != 1 || ts[0].State != protocol.TaskRunning {
		t.Fatalf("%+v", ts)
	}
	// A task that starts while a prompt is open starts as needs_you.
	tr.Apply(batchRequest())
	evs, _ = tr.Apply(ev("subagent.start", "adm", 7, `{"subagent_id":"sa-2","goal":"More"}`))
	if ts := tasks(t, evs); len(ts) != 1 || ts[0].State != protocol.TaskNeedsYou {
		t.Fatalf("%+v", ts)
	}
}

// After a restart the translator has lost its turns (the server marks their
// messages failed), so a checklist task restored as running would never end:
// Restore ends it, and a turn that is in fact still running starts it again
// with its next todo.updated. Subagent and process tasks keep running.
func TestRestoreEndsTurnTasks(t *testing.T) {
	tr := newTest()
	turnTask := protocol.Task{ID: "t:turn:adm", AgentID: "default", Kind: protocol.TaskTurn, State: protocol.TaskRunning, Title: titleChecklist, CanStop: true, MessageID: "a:adm",
		Steps: []protocol.Step{{ID: "1", Tool: "todo", Detail: "Read", State: protocol.StepRunning}}}
	sub := protocol.Task{ID: "t:sa-1", AgentID: "default", Kind: protocol.TaskSubagent, State: protocol.TaskRunning, Title: "Clean up", CanStop: true, CanSteer: true}
	evs := tr.Restore(nil, []protocol.Task{turnTask, sub})
	ts := tasks(t, evs)
	if len(ts) != 1 || ts[0].ID != "t:turn:adm" || ts[0].State != protocol.TaskFailed || ts[0].EndedAt == nil || ts[0].CanStop {
		t.Fatalf("%+v", ts)
	}
	if _, ok := tr.TaskTarget("t:sa-1"); !ok {
		t.Error("subagent task not restored")
	}
	evs, _ = tr.Apply(ev("todo.updated", "adm", 9, `{"revision":3,"todos":[{"id":"1","content":"Read","status":"in_progress"}]}`))
	if ts := tasks(t, evs); len(ts) != 1 || ts[0].ID != "t:turn:adm" || ts[0].State != protocol.TaskRunning || ts[0].EndedAt != nil {
		t.Fatalf("%+v", ts)
	}
}

// The periodic refresh: subagent.list and process.list settle background
// work whose own events were missed. Only changes are returned.
func TestReconcileTasks(t *testing.T) {
	tr := newTest()
	if sub, proc := tr.RunningWork(); sub || proc {
		t.Fatalf("nothing runs yet: %v %v", sub, proc)
	}
	tr.Apply(ev("subagent.start", "adm", 3, `{"subagent_id":"sa-1","goal":"one"}`))
	tr.Apply(ev("subagent.start", "adm", 3, `{"subagent_id":"sa-2","goal":"two"}`))
	for _, p := range []string{"proc_aa", "proc_bb", "proc_cc"} {
		tr.Apply(ev("tool.complete", "adm", 3, `{"name":"terminal","tool_id":"`+p+`","args":{"background":true,"command":"sleep 9"},"result":"{\"session_id\":\"`+p+`\"}"}`))
	}
	if sub, proc := tr.RunningWork(); !sub || !proc {
		t.Fatalf("running: %v %v", sub, proc)
	}

	// Listed and unchanged: nothing. sa-2 stops accepting steering.
	evs := tr.ReconcileSubagents([]hermes.Subagent{{ID: "sa-1", Status: hermes.SubagentStatusRunning, AcceptingSteer: true}, {ID: "sa-2", Status: hermes.SubagentStatusRunning}})
	ts := tasks(t, evs)
	if len(ts) != 1 || ts[0].ID != "t:sa-2" || ts[0].CanSteer || ts[0].State != protocol.TaskRunning {
		t.Fatalf("steer change: %+v", ts)
	}
	// sa-1 missing once: not yet ended; twice: finished.
	if evs := tr.ReconcileSubagents([]hermes.Subagent{{ID: "sa-2", Status: hermes.SubagentStatusRunning}}); len(evs) != 0 {
		t.Fatalf("ended after one miss: %+v", evs)
	}
	ts = tasks(t, tr.ReconcileSubagents([]hermes.Subagent{{ID: "sa-2", Status: hermes.SubagentStatusRunning}}))
	if len(ts) != 1 || ts[0].ID != "t:sa-1" || ts[0].State != protocol.TaskDone || ts[0].EndedAt == nil || ts[0].Summary != "Finished" {
		t.Fatalf("missed twice: %+v", ts)
	}

	// Processes: exited 0 → done, exited 2 → failed, gone twice → finished.
	zero, two := 0, 2
	ts = tasks(t, tr.ReconcileProcesses([]hermes.Process{
		{ID: "proc_aa", Status: "exited", ExitCode: &zero},
		{ID: "proc_bb", Status: "exited", ExitCode: &two},
		{ID: "proc_cc", Status: "running"},
	}))
	if len(ts) != 2 || ts[0].ID != "t:proc_aa" || ts[0].State != protocol.TaskDone ||
		ts[1].ID != "t:proc_bb" || ts[1].State != protocol.TaskFailed || ts[1].Summary != "Finished with an error (exit code 2)" {
		t.Fatalf("exited: %+v", ts)
	}
	if evs := tr.ReconcileProcesses(nil); len(evs) != 0 {
		t.Fatalf("ended after one miss: %+v", evs)
	}
	ts = tasks(t, tr.ReconcileProcesses(nil))
	if len(ts) != 1 || ts[0].ID != "t:proc_cc" || ts[0].State != protocol.TaskDone {
		t.Fatalf("gone: %+v", ts)
	}
	// The wake-up turn of an already settled process adds nothing.
	evs, _ = tr.Apply(ev("message.start", "wake", 4, `{"display_kind":"process_complete","display_text":"Background Process Finished: sleep 9","text":"Background process proc_aa completed normally (exit code 0)."}`))
	if len(tasks(t, evs)) != 0 {
		t.Fatalf("wake-up: %+v", evs)
	}
	if sub, proc := tr.RunningWork(); !sub || proc {
		t.Fatalf("want only sa-2 running: %v %v", sub, proc)
	}
}

// Task titles are plain text: a goal's markdown (code spans, emphasis,
// heading marks) is not shown raw.
func TestTaskTitlesArePlain(t *testing.T) {
	cases := map[string]string{
		"Run `sleep 90` with the terminal tool, then report": "Run sleep 90 with the terminal tool, then report",
		"## **Find** the _cheapest_ flight":                  "Find the cheapest flight",
		"Rename snake_case_names in `a_b.go`":                "Rename snake_case_names in a_b.go",
		"Compute 2 * 3 * 4":                                  "Compute 2 * 3 * 4",
		"``":                                                 "",
	}
	for in, want := range cases {
		if got := plainTitle(in, maxTitle); got != want {
			t.Errorf("plainTitle(%q) = %q, want %q", in, got, want)
		}
	}
	tr := newTest()
	evs, _ := tr.Apply(ev("subagent.start", "adm", 3, `{"subagent_id":"sa-1","goal":"Run `+"`sleep 90`"+` with the terminal","delegation_id":"deleg_1"}`))
	if ts := tasks(t, evs); len(ts) != 1 || ts[0].Title != "Run sleep 90 with the terminal" {
		t.Fatalf("%+v", ts)
	}
	tr = newTest()
	evs, _ = tr.Apply(ev("message.start", "wake", 4, `{"display_kind":"async_delegation_complete","display_text":"Subagent Task Completed: Count **sheep**","text":"[ASYNC DELEGATION BATCH COMPLETE — deleg_cd34]"}`))
	if ts := tasks(t, evs); len(ts) != 1 || ts[0].Title != "Count sheep" {
		t.Fatalf("%+v", ts)
	}
	evs, _ = tr.Apply(ev("subagent.start", "adm", 3, `{"subagent_id":"sa-2","goal":"`+"``"+`","delegation_id":"deleg_2"}`))
	if ts := tasks(t, evs); len(ts) != 1 || ts[0].Title != titleSubagent {
		t.Fatalf("%+v", ts)
	}
}

// A background command that ended no longer says it is running.
func TestEndedProcessTitle(t *testing.T) {
	tr := newTest()
	tr.Apply(ev("tool.complete", "adm", 3, `{"name":"terminal","tool_id":"c1","args":{"background":true,"command":"sleep 20"},"result":"{\"session_id\": \"proc_b3c8\"}"}`))
	evs, _ := tr.Apply(ev("message.start", "wake", 4, `{"display_kind":"process_complete","display_text":"Background Process Finished: sleep 20","text":"Background process proc_b3c8 completed normally (exit code 0)."}`))
	if ts := tasks(t, evs); len(ts) != 1 || ts[0].State != protocol.TaskDone || ts[0].Title != "Ran a command in the background" {
		t.Fatalf("%+v", ts)
	}
	tr = newTest()
	tr.Apply(ev("tool.complete", "adm", 3, `{"name":"terminal","tool_id":"c1","args":{"background":true,"command":"sleep 20"},"result":"{\"session_id\": \"proc_b3c8\"}"}`))
	tr.ReconcileProcesses(nil)
	evs = tr.ReconcileProcesses(nil)
	if ts := tasks(t, evs); len(ts) != 1 || ts[0].State != protocol.TaskDone || ts[0].Title != "Ran a command in the background" {
		t.Fatalf("reconciled %+v", ts)
	}
}

// A wake-up for an interrupted delegation that was never seen running: a
// stopped task titled from the goal, without Hermes's "Subagent Task
// Interrupted:" prefix (seen live, Task 10 review).
func TestAsyncDelegationInterrupted(t *testing.T) {
	tr := newTest()
	evs, _ := tr.Apply(ev("message.start", "wake", 4, `{"display_kind":"async_delegation_complete","display_text":"Subagent Task Interrupted: Run `+"`sleep 90`"+` then count","text":"[ASYNC DELEGATION BATCH COMPLETE — deleg_98d5d553]"}`))
	ts := tasks(t, evs)
	if len(ts) != 1 || ts[0].Title != "Run sleep 90 then count" || ts[0].State != protocol.TaskCancelled || ts[0].EndedAt == nil {
		t.Fatalf("%+v", ts)
	}
	// A running delegation the wake-up reports as interrupted is stopped.
	tr = newTest()
	tr.Apply(ev("subagent.start", "adm", 3, `{"subagent_id":"sa-1","goal":"Count","delegation_id":"deleg_ab12"}`))
	evs, _ = tr.Apply(ev("message.start", "wake", 4, `{"display_kind":"async_delegation_complete","display_text":"Subagent Task Interrupted: Count","text":"[ASYNC DELEGATION BATCH COMPLETE — deleg_ab12]"}`))
	if ts := tasks(t, evs); len(ts) != 1 || ts[0].ID != "t:sa-1" || ts[0].State != protocol.TaskCancelled {
		t.Fatalf("known %+v", ts)
	}
}
