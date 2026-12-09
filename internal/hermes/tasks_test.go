package hermes_test

import (
	"reflect"
	"testing"
	"time"

	"hermelien/internal/hermes"
	"hermelien/internal/hermes/fakegw"
	"hermelien/internal/rectest"
)

func epoch(f float64) time.Time {
	sec := int64(f)
	return time.Unix(sec, int64((f-float64(sec))*1e9)).UTC()
}

func TestSubagentsFromRecording(t *testing.T) {
	s := fakegw.New(rectest.Path(t, recDir+"subagent.jsonl"))
	defer s.Close()
	a, ctx := startAgent(t, s)
	if _, err := a.Submit(ctx, "", "probe", "778c98abc031ecf111150a5c61ea9cc6"); err != nil {
		t.Fatal(err)
	}
	subs, err := a.Subagents(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(subs) != 1 {
		t.Fatalf("Subagents = %+v, want one running", subs)
	}
	got := subs[0]
	if got.ID != "sa-0-ec6812c2" || got.Goal != "List three prime numbers and report them." || got.Status != hermes.SubagentStatusRunning ||
		!got.AcceptingSteer || got.ParentID != "" || got.Depth != 0 || got.LastTool != "" || got.ToolCount != 0 {
		t.Errorf("Subagent = %+v", got)
	}
	if want := epoch(1796730840.092273); got.StartedAt.Sub(want).Abs() > time.Millisecond {
		t.Errorf("StartedAt = %v, want %v", got.StartedAt, want)
	}
	if keys := paramKeys(t, requests(s, "subagent.list")[0]); !reflect.DeepEqual(keys, []string{"session_id"}) {
		t.Errorf("subagent.list keys = %v", keys)
	}

	// Finished subagents leave the list.
	collect(t, ctx, a, func(e hermes.Event) bool {
		return is[hermes.MessageComplete](e) && e.AdmissionID == "25abdc2132254d88b1c4a62102c83e42"
	})
	subs, err = a.Subagents(ctx, "")
	if err != nil || len(subs) != 0 {
		t.Errorf("Subagents after completion = %+v, %v; want none", subs, err)
	}
}

func TestProcessesFromRecording(t *testing.T) {
	s := fakegw.New(rectest.Path(t, recDir+"process.jsonl"))
	defer s.Close()
	a, ctx := startAgent(t, s)
	if _, err := a.Submit(ctx, "", "probe", "e454a5b57dd55e9ef225ee860ed2f4b0"); err != nil {
		t.Fatal(err)
	}
	collect(t, ctx, a, is[hermes.MessageComplete])
	procs, err := a.Processes(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	want := hermes.Process{ID: "proc_b3c880963dac", Command: "sleep 20; echo done", Status: "running",
		StartedAt: epoch(1796730869.6904378)}
	if len(procs) != 1 || procs[0].ID != want.ID || procs[0].Command != want.Command || procs[0].Status != want.Status ||
		procs[0].ExitCode != nil || !procs[0].ExitedAt.IsZero() || procs[0].StartedAt.Sub(want.StartedAt).Abs() > time.Millisecond {
		t.Fatalf("Processes = %+v, want [%+v]", procs, want)
	}

	collect(t, ctx, a, is[hermes.MessageComplete])
	procs, err = a.Processes(ctx, "")
	if err != nil || len(procs) != 1 {
		t.Fatalf("Processes after exit = %+v, %v", procs, err)
	}
	p := procs[0]
	if p.Status != "exited" || p.ExitCode == nil || *p.ExitCode != 0 || p.OutputTail != "done\n" ||
		p.ExitedAt.Sub(epoch(1796730891.9472)).Abs() > time.Millisecond {
		t.Errorf("exited process = %+v", p)
	}
	if keys := paramKeys(t, requests(s, "process.list")[0]); !reflect.DeepEqual(keys, []string{"session_id"}) {
		t.Errorf("process.list keys = %v", keys)
	}
}

func TestStopProcessParams(t *testing.T) {
	s := fakegw.New(sessionRecording(t, plainResume,
		"out", call(4, "process.kill"),
		"in", reply(4, `{"status":"killed","session_id":"proc_1"}`),
		"out", call(5, "process.kill"),
		"in", reply(5, `{"status":"already_exited"}`),
		"out", call(6, "process.kill"),
		"in", reply(6, `{"status":"error","error":"permission denied"}`),
	))
	defer s.Close()
	a, ctx := startAgent(t, s)
	if err := a.StopProcess(ctx, "", "proc_1"); err != nil {
		t.Errorf("StopProcess: %v", err)
	}
	if err := a.StopProcess(ctx, "", "proc_1"); err != nil {
		t.Errorf("StopProcess of an exited process: %v", err)
	}
	if err := a.StopProcess(ctx, "", "proc_1"); err == nil {
		t.Error("StopProcess with status error succeeded")
	}
	kill := requests(s, "process.kill")
	if keys := paramKeys(t, kill[0]); !reflect.DeepEqual(keys, []string{"process_id", "session_id"}) {
		t.Errorf("process.kill keys = %v", keys)
	}
	if p := paramsOf(t, kill[0]); p["process_id"] != "proc_1" || p["session_id"] != botChatID {
		t.Errorf("process.kill params = %s", kill[0].Params)
	}
}

func TestSteerRejected(t *testing.T) {
	s := fakegw.New(sessionRecording(t, plainResume,
		"out", call(4, "subagent.steer"),
		"in", reply(4, `{"status":"queued","subagent_id":"sa-1","text":"faster"}`),
		"out", call(5, "subagent.steer"),
		"in", reply(5, `{"status":"rejected","subagent_id":"sa-1","text":"faster"}`),
	))
	defer s.Close()
	a, ctx := startAgent(t, s)
	if queued, err := a.SteerSubagent(ctx, "", "sa-1", "faster"); err != nil || !queued {
		t.Errorf("first steer = %v, %v; want queued", queued, err)
	}
	if queued, err := a.SteerSubagent(ctx, "", "sa-1", "faster"); err != nil || queued {
		t.Errorf("second steer = %v, %v; want rejected", queued, err)
	}
	st := requests(s, "subagent.steer")
	if keys := paramKeys(t, st[0]); !reflect.DeepEqual(keys, []string{"session_id", "subagent_id", "text"}) {
		t.Errorf("subagent.steer keys = %v", keys)
	}
	if p := paramsOf(t, st[0]); p["subagent_id"] != "sa-1" || p["text"] != "faster" {
		t.Errorf("subagent.steer params = %s", st[0].Params)
	}
}

// subagent.list without a live turn (or a turn that just ended) is no
// subagents, not a failure.
func TestSubagentsNoLiveTurn(t *testing.T) {
	s := fakegw.New(sessionRecording(t, plainResume,
		"out", call(4, "subagent.list"),
		"in", replyErr(4, 4001, "not_found"),
		"out", call(5, "subagent.list"),
		"in", replyErr(5, 4001, "stale_generation"),
		"out", call(6, "subagent.list"),
		"in", `{"jsonrpc":"2.0","id":6,"error":{"code":4001,"message":"session not found or not owned by this transport"}}`,
		"out", call(7, "subagent.list"),
		"in", `{"jsonrpc":"2.0","id":7,"error":{"code":5000,"message":"boom"}}`,
	))
	defer s.Close()
	a, ctx := startAgent(t, s)
	for i := 0; i < 3; i++ {
		subs, err := a.Subagents(ctx, "")
		if err != nil || len(subs) != 0 {
			t.Errorf("call %d: Subagents = %+v, %v; want none, no error", i+1, subs, err)
		}
	}
	if _, err := a.Subagents(ctx, ""); err == nil {
		t.Error("an internal error was swallowed")
	}
}

func TestTaskControlParams(t *testing.T) {
	s := fakegw.New(sessionRecording(t, plainResume,
		"out", call(4, "subagent.tail"),
		"in", reply(4, `{"subagent_id":"sa-1","available":true,"text":"step 3 of 5","truncated":false}`),
		"out", call(5, "subagent.interrupt"),
		"in", reply(5, `{"found":true,"subagent_id":"sa-1"}`),
		"out", call(6, "subagent.interrupt"),
		"in", reply(6, `{"found":false,"subagent_id":"sa-1"}`),
		"out", call(7, "session.interrupt"),
		"in", reply(7, `{"status":"interrupted"}`),
		"out", call(8, "session.interrupt"),
		"in", replyErr(8, 4001, "stale_generation"),
	))
	defer s.Close()
	a, ctx := startAgent(t, s)

	if text, err := a.SubagentTail(ctx, "", "sa-1"); err != nil || text != "step 3 of 5" {
		t.Errorf("SubagentTail = %q, %v", text, err)
	}
	if err := a.StopSubagent(ctx, "", "sa-1"); err != nil {
		t.Errorf("StopSubagent: %v", err)
	}
	if err := a.StopSubagent(ctx, "", "sa-1"); err != nil {
		t.Errorf("StopSubagent of a finished subagent: %v", err)
	}
	if err := a.StopTurn(ctx, "", 42); err != nil {
		t.Errorf("StopTurn: %v", err)
	}
	if err := a.StopTurn(ctx, "", 42); err != nil {
		t.Errorf("StopTurn of an ended turn: %v", err)
	}

	for method, want := range map[string][]string{
		"subagent.tail":      {"session_id", "subagent_id"},
		"subagent.interrupt": {"session_id", "subagent_id"},
		"session.interrupt":  {"execution_generation", "session_id"},
	} {
		if keys := paramKeys(t, requests(s, method)[0]); !reflect.DeepEqual(keys, want) {
			t.Errorf("%s keys = %v, want %v", method, keys, want)
		}
	}
	if p := paramsOf(t, requests(s, "session.interrupt")[0]); p["execution_generation"] != float64(42) || p["session_id"] != botChatID {
		t.Errorf("session.interrupt params = %v", p)
	}
}

// On the authority path a process the session no longer owns (reaped
// after exiting, or never ours) is a refusal with reason
// process_not_found, never a not_found status: still not a failure to stop.
func TestStopProcessGone(t *testing.T) {
	s := fakegw.New(sessionRecording(t, plainResume,
		"out", call(4, "process.kill"),
		"in", replyErr(4, 4001, "process_not_found"),
		"out", call(5, "process.kill"),
		"in", `{"jsonrpc":"2.0","id":5,"error":{"code":4044,"message":"no such process: proc_1"}}`,
		"out", call(6, "process.kill"),
		"in", replyErr(6, 4001, "permission_denied"),
	))
	defer s.Close()
	a, ctx := startAgent(t, s)
	if err := a.StopProcess(ctx, "", "proc_1"); err != nil {
		t.Errorf("StopProcess of a process that is gone: %v", err)
	}
	if err := a.StopProcess(ctx, "", "proc_1"); err != nil {
		t.Errorf("StopProcess of an unknown process (legacy path): %v", err)
	}
	if err := a.StopProcess(ctx, "", "proc_1"); err == nil {
		t.Error("StopProcess swallowed permission_denied")
	}
}
