package translate

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hermelien/internal/hermes"
	"hermelien/internal/protocol"
)

func toolEvent(kind, adm, payload string) hermes.Event {
	return ev(kind, adm, 0, payload)
}

// A recorded turn that ran a shell command: the reply carries the call as a
// step, running while it runs and done (with its duration) at the end.
func TestTranslateToolsRecording(t *testing.T) {
	steps, events, live := run(newTest(), recordedEvents(t, "tools.jsonl"))
	msgs := agentMessages(t, events)
	if len(msgs) < 4 {
		t.Fatalf("want start, tool start, tool complete and complete upserts, got %d", len(msgs))
	}
	running := msgs[1]
	if len(running.Activity) != 1 || running.Activity[0].State != protocol.StepRunning ||
		running.Activity[0].Tool != "terminal" || running.Activity[0].Detail != "date" {
		t.Errorf("after tool.start: %+v", running.Activity)
	}
	done := msgs[len(msgs)-1]
	if done.State != protocol.StateComplete || len(done.Activity) != 1 {
		t.Fatalf("final: %+v", done)
	}
	if s := done.Activity[0]; s.State != protocol.StepDone || s.DurationMs <= 0 || s.ID == "" {
		t.Errorf("final step %+v", s)
	}
	if got := liveText(t, live, done.ID); got != done.Text {
		t.Errorf("live %q, final %q", got, done.Text)
	}
	checkGolden(t, "tools.json", steps)
}

func TestTranslateToolSteps(t *testing.T) {
	tr := newTest()
	var events []protocol.Event
	for _, e := range []hermes.Event{
		toolEvent("message.start", "A", `{}`),
		toolEvent("tool.start", "A", `{"tool_id":"t1","name":"web_search","context":"sea otters"}`),
		toolEvent("tool.start", "A", `{"tool_id":"t2","name":"terminal","context":"ls"}`),
		toolEvent("tool.complete", "A", `{"tool_id":"t2","name":"terminal","duration_s":0.25,"is_error":true}`),
		toolEvent("tool.start", "A", `{"tool_id":"t2","name":"terminal","context":"ls"}`), // re-sent: ignored
		toolEvent("message.complete", "A", `{"text":"ok","status":"complete"}`),
	} {
		es, _ := tr.Apply(e)
		events = append(events, es...)
	}
	msgs := messages(t, events)
	// Earlier upserts must not change when later steps are updated.
	if got := msgs[2].Activity; len(got) != 2 || got[1].State != protocol.StepRunning {
		t.Errorf("second upsert changed after the fact: %+v", got)
	}
	final := msgs[len(msgs)-1].Activity
	if len(final) != 2 {
		t.Fatalf("final activity %+v", final)
	}
	// Still running when the reply completed: done (the reply is there).
	if final[0].Tool != "web_search" || final[0].State != protocol.StepDone || final[0].Detail != "sea otters" {
		t.Errorf("step 0 %+v", final[0])
	}
	if final[1].State != protocol.StepFailed || final[1].DurationMs != 250 {
		t.Errorf("step 1 %+v", final[1])
	}
}

// Tool events of a turn that already completed, or without an admission, are dropped.
func TestTranslateToolAfterCompleteIgnored(t *testing.T) {
	tr := newTest()
	tr.Apply(toolEvent("message.complete", "A", `{"text":"ok","status":"complete"}`))
	for _, e := range []hermes.Event{
		toolEvent("tool.start", "A", `{"tool_id":"t1","name":"terminal"}`),
		toolEvent("tool.start", "", `{"tool_id":"t1","name":"terminal"}`),
		toolEvent("tool.start", "B", `{"name":"terminal"}`), // no id
	} {
		if es, _ := tr.Apply(e); len(es) != 0 {
			t.Errorf("%#v %q: got %v", e.Body, e.AdmissionID, es)
		}
	}
}

// Long details are cut to a short line.
func TestTranslateToolDetailTruncated(t *testing.T) {
	tr := newTest()
	long := make([]byte, 500)
	for i := range long {
		long[i] = 'x'
	}
	p, _ := json.Marshal(map[string]any{"tool_id": "t", "name": "terminal", "context": "line one\n" + string(long)})
	es, _ := tr.Apply(ev("tool.start", "A", 0, string(p)))
	msgs := messages(t, es)
	d := msgs[len(msgs)-1].Activity[0].Detail
	if len([]rune(d)) > maxDetail+1 || d[:8] != "line one" {
		t.Errorf("detail %q", d)
	}
}

// Hermes's thinking line becomes the status; empty or multi-line chunks
// (real reasoning text) and chunks for unknown turns are not shown.
func TestTranslateThinkingLine(t *testing.T) {
	tr := newTest()
	tr.Apply(toolEvent("message.start", "A", `{}`))
	var got []string
	for _, e := range []hermes.Event{
		toolEvent("thinking.delta", "A", `{"text":"(⌐■_■) cogitating..."}`),
		toolEvent("thinking.delta", "A", `{"text":""}`),
		toolEvent("thinking.delta", "A", `{"text":"step one\nstep two"}`),
		toolEvent("thinking.delta", "B", `{"text":"(◔_◔) formulating..."}`),
		toolEvent("thinking.delta", "A", `{"text":"(◔_◔) formulating..."}`),
	} {
		es, _ := tr.Apply(e)
		got = append(got, statuses(t, es)...)
	}
	if want := "(⌐■_■) cogitating…|(◔_◔) formulating…"; strings.Join(got, "|") != want {
		t.Errorf("statuses %q, want %q", got, want)
	}
}

// A reply loaded from history shows what the agent did: its folded tool
// steps become done activity, the detail shortened as live.
func TestFromHistoryActivity(t *testing.T) {
	at := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	got := FromHistory("default", []hermes.RawMessage{
		{ID: "1", Role: "user", Text: "U", CreatedAt: at},
		{ID: "5", Role: "assistant", Text: "Done.", CreatedAt: at.Add(time.Second), Steps: []hermes.ToolStep{
			{Name: "terminal", Context: "ls\n-la"},
			{ID: "c2", Name: "clarify", Context: "Which day?"},
		}},
	})
	if len(got) != 2 || got[0].Activity != nil || len(got[1].Activity) != 2 {
		t.Fatalf("messages = %+v", got)
	}
	if want := (protocol.Step{ID: "h0", Tool: "terminal", Detail: "ls …", State: protocol.StepDone}); got[1].Activity[0] != want {
		t.Errorf("Activity[0] = %+v, want %+v", got[1].Activity[0], want)
	}
	if want := (protocol.Step{ID: "c2", Tool: "clarify", Detail: "Which day?", State: "done"}); got[1].Activity[1] != want {
		t.Errorf("Activity[1] = %+v, want %+v", got[1].Activity[1], want)
	}
}
