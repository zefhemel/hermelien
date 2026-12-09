package server

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"hermelien/internal/hermes"
	"hermelien/internal/journal"
	"hermelien/internal/protocol"
	"hermelien/internal/translate"
)

const (
	subagentStart = `{"subagent_id":"sa-1","goal":"Find a flight"}`
	processDone   = `{"name":"terminal","tool_id":"c1","args":{"background":true,"command":"sleep 20"},"result":"{\"session_id\":\"proc_ab\"}"}`
	todos         = `{"todos":[{"id":"1","content":"Read the logs","status":"in_progress"}]}`
)

func TestStopTaskRoutesByKind(t *testing.T) {
	fa := newFakeAgent()
	e := newActionEnv(t, fa, Config{}, nil)
	e.feed(fa, hev("subagent.start", "adm", 5, subagentStart))
	e.feed(fa, hev("tool.complete", "adm", 5, processDone))
	e.feed(fa, hev("todo.updated", "adm", 5, todos))
	e.waitTask("t:turn:adm", protocol.TaskRunning)
	c := e.synced()

	for i, id := range []string{"t:sa-1", "t:proc_ab", "t:turn:adm"} {
		cid := fmt.Sprintf("s%d", i)
		c.send(protocol.TaskActionFrame{ClientID: cid, TaskID: id, AgentID: "default", Action: protocol.TaskActionStop})
		if a := c.ack(cid); a.Result != "" || a.MessageID != "" {
			t.Errorf("%s: ack %+v", id, a)
		}
	}
	c.send(protocol.TaskActionFrame{ClientID: "st1", TaskID: "t:sa-1", AgentID: "default", Action: protocol.TaskActionSteer, Text: " Only direct flights "})
	c.ack("st1")
	want := []string{"stop subagent sa-1", "stop process proc_ab", "stop turn 5", "steer subagent sa-1: Only direct flights"}
	if got := fa.actionCalls(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("calls %q, want %q", got, want)
	}

	// Rejected steering, steering what cannot be steered, unknown tasks.
	fa.mu.Lock()
	fa.steerOK = false
	fa.mu.Unlock()
	c.send(protocol.TaskActionFrame{ClientID: "st2", TaskID: "t:sa-1", AgentID: "default", Action: protocol.TaskActionSteer, Text: "hurry"})
	if x := c.errorFrame("st2"); x.Message != errCopyNoSteer {
		t.Errorf("rejected steer: %+v", x)
	}
	c.send(protocol.TaskActionFrame{ClientID: "st3", TaskID: "t:proc_ab", AgentID: "default", Action: protocol.TaskActionSteer, Text: "hurry"})
	if x := c.errorFrame("st3"); x.Message != errCopyNoSteer {
		t.Errorf("process steer: %+v", x)
	}
	c.send(protocol.TaskActionFrame{ClientID: "st4", TaskID: "t:nope", AgentID: "default", Action: protocol.TaskActionStop})
	if x := c.errorFrame("st4"); x.Message != errCopyTaskGone {
		t.Errorf("unknown task: %+v", x)
	}
	c.send(protocol.TaskActionFrame{ClientID: "st5", TaskID: "t:sa-1", AgentID: "default", Action: protocol.TaskActionSteer, Text: "  "})
	if x := c.errorFrame("st5"); x.Message != errCopyBadTask {
		t.Errorf("empty steer: %+v", x)
	}
	if got := fa.actionCalls(); len(got) != 5 {
		t.Fatalf("calls %q", got)
	}
}

// Stopping fails in Hermes: the owner is told in plain words.
func TestStopTaskFailure(t *testing.T) {
	fa := newFakeAgent()
	fa.stopErr = errors.New("subagent.interrupt: rpc error 5000: boom")
	e := newActionEnv(t, fa, Config{}, nil)
	e.feed(fa, hev("subagent.start", "adm", 5, subagentStart))
	e.waitTask("t:sa-1", protocol.TaskRunning)
	c := e.synced()
	c.send(protocol.TaskActionFrame{ClientID: "s1", TaskID: "t:sa-1", AgentID: "default", Action: protocol.TaskActionStop})
	if x := c.errorFrame("s1"); x.Message != errCopyTaskAction {
		t.Fatalf("error %+v", x)
	}
}

func TestSnapshotIncludesOpenPromptsAndRecentTasks(t *testing.T) {
	now := time.Now().UTC()
	old := now.Add(-48 * time.Hour)
	fa := newFakeAgent()
	e := newActionEnv(t, fa, Config{}, func(j *journal.Journal) {
		var evs []protocol.Event
		for i := 0; i < 50; i++ {
			evs = append(evs, protocol.MessageUpserted(protocol.Message{
				ID: fmt.Sprintf("m%d", i), AgentID: "default", Role: protocol.RoleAgent, Text: "x",
				State: protocol.StateComplete, CreatedAt: time.Unix(int64(1000+i), 0),
			}))
		}
		evs = append(evs,
			protocol.PromptUpserted(protocol.Prompt{ID: "p:open", AgentID: "default", Kind: protocol.PromptQuestion, State: protocol.PromptOpen, CreatedAt: now, Title: "Hermes has a question",
				Questions: []protocol.Question{{ID: "q", Text: "Which?", Recommended: -1}}}),
			protocol.PromptUpserted(protocol.Prompt{ID: "p:done", AgentID: "default", Kind: protocol.PromptApproval, State: protocol.PromptAnswered, CreatedAt: now, Title: "x", Answer: "Allowed once"}),
			protocol.TaskUpserted(protocol.Task{ID: "t:proc_run", AgentID: "default", Kind: protocol.TaskProcess, State: protocol.TaskRunning, Title: "Running a command in the background", StartedAt: now, CanStop: true}),
			protocol.TaskUpserted(protocol.Task{ID: "t:sa-done", AgentID: "default", Kind: protocol.TaskSubagent, State: protocol.TaskDone, Title: "Recent", StartedAt: now, EndedAt: &now}),
			protocol.TaskUpserted(protocol.Task{ID: "t:sa-old", AgentID: "default", Kind: protocol.TaskSubagent, State: protocol.TaskDone, Title: "Old", StartedAt: old, EndedAt: &old}),
		)
		if _, err := j.Append(evs...); err != nil {
			t.Fatal(err)
		}
		if err := j.Compact(5); err != nil {
			t.Fatal(err)
		}
	})
	c := e.dial()
	c.send(protocol.HelloFrame{Cursor: 2})
	got := c.until(func(f any) bool { _, ok := f.(protocol.SnapshotFrame); return ok || isEvents(f) })
	snap, ok := got[len(got)-1].(protocol.SnapshotFrame)
	if !ok {
		t.Fatalf("want snapshot, got %s", describe(got))
	}
	var ps, ts []string
	for _, p := range snap.Prompts {
		ps = append(ps, p.ID)
	}
	for _, tk := range snap.Tasks {
		ts = append(ts, tk.ID)
	}
	if strings.Join(ps, ",") != "p:open" || strings.Join(ts, ",") != "t:proc_run,t:sa-done" {
		t.Fatalf("snapshot prompts %v tasks %v", ps, ts)
	}
}

// The periodic refresh settles background work whose events were missed,
// and journals only changes.
func TestRefreshTasksJournalsChangesOnly(t *testing.T) {
	fa := newFakeAgent()
	var mu sync.Mutex
	status := "running"
	fa.processes = func() ([]hermes.Process, error) {
		mu.Lock()
		defer mu.Unlock()
		code := 3
		return []hermes.Process{{ID: "proc_ab", Status: status, ExitCode: &code}}, nil
	}
	fa.subagents = func() ([]hermes.Subagent, error) { return nil, hermes.ErrNotConnected }
	e := newActionEnv(t, fa, Config{TaskRefresh: 10 * time.Millisecond}, nil)
	e.feed(fa, hev("tool.complete", "adm", 5, processDone))
	e.feed(fa, hev("subagent.start", "adm", 5, subagentStart))
	e.waitTask("t:sa-1", protocol.TaskRunning)
	// Several refreshes while nothing changes.
	for n := 0; n < 3; {
		fa.mu.Lock()
		n = strings.Count(strings.Join(fa.calls, "|"), "list processes")
		fa.mu.Unlock()
		if e.ctx.Err() != nil {
			t.Fatal("no refreshes")
		}
		time.Sleep(5 * time.Millisecond)
	}
	got := readJournal(t, e.j)
	if got.upserts["t:proc_ab"] != 1 || got.upserts["t:sa-1"] != 1 {
		t.Fatalf("refresh journaled no-ops: %v", got.upserts)
	}
	mu.Lock()
	status = "exited"
	mu.Unlock()
	tk := e.waitTask("t:proc_ab", protocol.TaskFailed)
	if tk.Summary != "Finished with an error (exit code 3)" || tk.EndedAt == nil {
		t.Fatalf("task %+v", tk)
	}
	// Not connected for subagents: the subagent is left alone.
	if got := readJournal(t, e.j); got.tasks["t:sa-1"].State != protocol.TaskRunning {
		t.Fatalf("subagent %+v", got.tasks["t:sa-1"])
	}
}

// Ended tasks are not stopped or steered again, and a subagent that no
// longer accepts steering is not steered.
func TestTaskActionOnEndedOrUnsteerableTask(t *testing.T) {
	fa := newFakeAgent()
	e := newActionEnv(t, fa, Config{}, nil)
	e.feed(fa, hev("subagent.start", "adm", 5, subagentStart))
	e.waitTask("t:sa-1", protocol.TaskRunning)
	// A refresh learns it stopped accepting steering.
	e.srv.agents["default"].commit(e.srv, "", func(tr *translate.Translator) []protocol.Event {
		return tr.ReconcileSubagents([]hermes.Subagent{{ID: "sa-1", Status: hermes.SubagentStatusRunning, AcceptingSteer: false}})
	})
	c := e.synced()
	c.send(protocol.TaskActionFrame{ClientID: "st1", TaskID: "t:sa-1", AgentID: "default", Action: protocol.TaskActionSteer, Text: "hurry"})
	if x := c.errorFrame("st1"); x.Message != errCopyNoSteer {
		t.Errorf("unsteerable: %+v", x)
	}
	e.feed(fa, hev("subagent.complete", "adm", 5, `{"subagent_id":"sa-1","status":"completed","summary":"done"}`))
	e.waitTask("t:sa-1", protocol.TaskDone)
	c.send(protocol.TaskActionFrame{ClientID: "st2", TaskID: "t:sa-1", AgentID: "default", Action: protocol.TaskActionStop})
	if x := c.errorFrame("st2"); x.Message != errCopyTaskGone {
		t.Errorf("ended stop: %+v", x)
	}
	if got := fa.actionCalls(); len(got) != 0 {
		t.Fatalf("calls %q", got)
	}
}
