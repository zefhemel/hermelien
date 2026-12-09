package hermes

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hermelien/internal/rectest"
)

// recordedLine is one line of a hermes-probe recording.
type recordedLine struct {
	Dir   string          `json:"dir"`
	TMs   int64           `json:"t_ms"`
	Conn  int             `json:"conn"`
	Frame json.RawMessage `json:"frame"`
}

type recordedFrame struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params struct {
		Type      string          `json:"type"`
		SessionID string          `json:"session_id"`
		Seq       int64           `json:"seq"`
		Payload   json.RawMessage `json:"payload"`
	} `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

func loadRecording(t *testing.T, path string) []recordedLine {
	t.Helper()
	rectest.Need(t, path)
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()
	var out []recordedLine
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 64<<20)
	for n := 1; sc.Scan(); n++ {
		var l recordedLine
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			t.Fatalf("%s:%d: %v", path, n, err)
		}
		if l.Dir != "in" && l.Dir != "out" {
			t.Fatalf("%s:%d: bad dir %q", path, n, l.Dir)
		}
		out = append(out, l)
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("scan %s: %v", path, err)
	}
	return out
}

func decodeFrame(t *testing.T, l recordedLine) recordedFrame {
	t.Helper()
	var f recordedFrame
	if err := json.Unmarshal(l.Frame, &f); err != nil {
		t.Fatalf("decode frame: %v", err)
	}
	return f
}

func TestRecordingsCoverM1(t *testing.T) {
	files, err := filepath.Glob("testdata/recordings/*.jsonl")
	if err != nil || len(files) == 0 {
		t.Skipf("no recordings (record them with cmd/hermes-probe): %v", err)
	}
	recs := map[string][]recordedLine{}
	for _, f := range files {
		recs[strings.TrimSuffix(filepath.Base(f), ".jsonl")] = loadRecording(t, f)
	}
	for _, name := range []string{"describe", "chat", "markdown", "long", "history", "replay"} {
		if len(recs[name]) == 0 {
			t.Errorf("recording %s.jsonl missing or empty", name)
		}
	}

	// chat.jsonl: a streamed reply ending in message.complete containing "pong".
	var deltas, completes int
	var completeText string
	for _, l := range recs["chat"] {
		f := decodeFrame(t, l)
		if l.Dir != "in" || f.Method != "event" {
			continue
		}
		switch f.Params.Type {
		case "message.delta":
			deltas++
		case "message.complete":
			completes++
			var p struct {
				Text string `json:"text"`
			}
			_ = json.Unmarshal(f.Params.Payload, &p)
			completeText = p.Text
		}
	}
	if deltas == 0 {
		t.Error("chat.jsonl has no message.delta")
	}
	if completes == 0 || !strings.Contains(completeText, "pong") {
		t.Errorf("chat.jsonl message.complete count=%d text=%q, want one containing pong", completes, completeText)
	}

	// replay.jsonl: a session.events.since request answered with a result (not an error).
	sinceIDs := map[int]map[string]bool{} // conn → request ids
	answered := false
	for _, l := range recs["replay"] {
		f := decodeFrame(t, l)
		if l.Dir == "out" && f.Method == "session.events.since" {
			if sinceIDs[l.Conn] == nil {
				sinceIDs[l.Conn] = map[string]bool{}
			}
			sinceIDs[l.Conn][string(f.ID)] = true
			continue
		}
		if l.Dir == "in" && f.Method == "" && sinceIDs[l.Conn][string(f.ID)] && len(f.Result) > 0 {
			var r struct {
				Events []json.RawMessage `json:"events"`
			}
			if err := json.Unmarshal(f.Result, &r); err == nil && len(r.Events) > 0 {
				answered = true
			}
		}
	}
	if !answered {
		t.Error("replay.jsonl has no session.events.since response with events")
	}
}

// TestRecordingsCoverM2 checks the M2 recordings (approvals, questions,
// subagents, background processes) show what later tasks replay. It skips
// when any of them is missing.
func TestRecordingsCoverM2(t *testing.T) {
	names := []string{"approval", "clarify", "clarify-batch", "subagent", "process"}
	recs := map[string][]recordedLine{}
	for _, name := range names {
		recs[name] = loadRecording(t, "testdata/recordings/"+name+".jsonl")
	}

	// answers pairs each client request with the gateway's response to it.
	type answer struct {
		method string
		result json.RawMessage
	}
	answers := func(name string) []answer {
		sent := map[string]string{} // conn/id → method
		var out []answer
		for _, l := range recs[name] {
			f := decodeFrame(t, l)
			key := fmt.Sprintf("%d/%s", l.Conn, f.ID)
			switch {
			case l.Dir == "out" && f.Method != "":
				sent[key] = f.Method
			case l.Dir == "in" && f.Method == "" && sent[key] != "":
				out = append(out, answer{method: sent[key], result: f.Result})
			}
		}
		return out
	}
	events := func(name string) map[string][]json.RawMessage {
		out := map[string][]json.RawMessage{}
		for _, l := range recs[name] {
			if f := decodeFrame(t, l); l.Dir == "in" && f.Method == "event" {
				out[f.Params.Type] = append(out[f.Params.Type], f.Params.Payload)
			}
		}
		return out
	}
	sentParams := func(name, method string) []string {
		var out []string
		for _, l := range recs[name] {
			if f := decodeFrame(t, l); l.Dir == "out" && f.Method == method {
				var raw struct {
					Params json.RawMessage `json:"params"`
				}
				_ = json.Unmarshal(l.Frame, &raw)
				out = append(out, string(raw.Params))
			}
		}
		return out
	}
	statuses := func(name, method string) []string {
		var out []string
		for _, a := range answers(name) {
			if a.method == method {
				var r struct {
					Status string `json:"status"`
				}
				_ = json.Unmarshal(a.result, &r)
				out = append(out, r.Status)
			}
		}
		return out
	}

	// approval: one card, answered once ("resolved"), settled; never "always".
	ev := events("approval")
	if len(ev["approval.request"]) != 1 || len(ev["approval.settled"]) != 1 {
		t.Errorf("approval.jsonl: %d approval.request, %d approval.settled; want 1 each", len(ev["approval.request"]), len(ev["approval.settled"]))
	} else {
		var p struct {
			PromptID string   `json:"prompt_id"`
			Command  string   `json:"command"`
			Choices  []string `json:"choices"`
		}
		_ = json.Unmarshal(ev["approval.request"][0], &p)
		if p.PromptID == "" || !strings.Contains(p.Command, "hermelien-approval-probe") || len(p.Choices) < 2 {
			t.Errorf("approval.request payload = %+v", p)
		}
	}
	for _, params := range sentParams("approval", "approval.respond") {
		if strings.Contains(params, `"always"`) {
			t.Errorf("approval.jsonl answered always: %s", params)
		}
	}
	if got := statuses("approval", "approval.respond"); len(got) == 0 || got[0] != "resolved" {
		t.Errorf("approval.respond statuses = %q, want resolved first", got)
	}
	// Replayable by an adapter that resumes, submits and answers once: the
	// client's calls up to message.complete are exactly these (no mode switch,
	// no second answer in the middle of the turn).
	var calls []string
	for _, l := range recs["approval"] {
		f := decodeFrame(t, l)
		if l.Dir == "in" && f.Method == "event" && f.Params.Type == "message.complete" {
			break
		}
		if l.Dir == "out" && f.Method != "" {
			calls = append(calls, f.Method)
		}
	}
	if got := strings.Join(calls, ","); got != "client.capabilities,session.list,session.resume,prompt.submit,approval.respond" {
		t.Errorf("approval.jsonl calls before message.complete = %s", got)
	}

	// clarify: two per-question controls, answered with clarify.respond; the multi-select answer is a JSON array string.
	ev = events("clarify")
	if len(ev["clarify.request"]) != 2 || len(ev["clarify.settled"]) != 2 {
		t.Errorf("clarify.jsonl: %d clarify.request, %d clarify.settled; want 2 each", len(ev["clarify.request"]), len(ev["clarify.settled"]))
	}
	responds := sentParams("clarify", "clarify.respond")
	if len(responds) != 2 || !strings.Contains(responds[1], `"answer":"[\"apple\",\"plum\"]"`) {
		t.Errorf("clarify.respond params = %v", responds)
	}

	// clarify-batch: one "clarify" server request with two questions, locked one by one, then request.cancel.
	var srq int
	for _, l := range recs["clarify-batch"] {
		if f := decodeFrame(t, l); l.Dir == "in" && f.Method == "clarify" && strings.HasPrefix(idString(f.ID), "srq-") {
			srq++
		}
	}
	if srq != 1 {
		t.Errorf("clarify-batch.jsonl: %d clarify server requests, want 1", srq)
	}
	if got := strings.Join(statuses("clarify-batch", "clarify.lock"), ","); got != "ok,ok" {
		t.Errorf("clarify.lock statuses = %q, want ok,ok", got)
	}
	if len(events("clarify-batch")["request.cancel"]) != 1 {
		t.Error("clarify-batch.jsonl has no request.cancel")
	}

	// subagent: subagent.* events and a subagent.list naming a running subagent.
	ev = events("subagent")
	if len(ev["subagent.start"]) == 0 || len(ev["subagent.complete"]) == 0 {
		t.Errorf("subagent.jsonl: %d subagent.start, %d subagent.complete", len(ev["subagent.start"]), len(ev["subagent.complete"]))
	}
	running := false
	for _, a := range answers("subagent") {
		var r struct {
			Subagents []struct {
				SubagentID string `json:"subagent_id"`
				Status     string `json:"status"`
			} `json:"subagents"`
		}
		if a.method == "subagent.list" && json.Unmarshal(a.result, &r) == nil {
			for _, s := range r.Subagents {
				running = running || (s.SubagentID != "" && s.Status == "running")
			}
		}
	}
	if !running {
		t.Error("subagent.jsonl has no subagent.list with a running subagent")
	}

	// process: process.list while running and after it exited; the wake-up turn is process_complete.
	var procStatuses []string
	for _, a := range answers("process") {
		var r struct {
			Processes []struct {
				Status string `json:"status"`
			} `json:"processes"`
		}
		if a.method == "process.list" && json.Unmarshal(a.result, &r) == nil && len(r.Processes) > 0 {
			procStatuses = append(procStatuses, r.Processes[0].Status)
		}
	}
	if got := strings.Join(procStatuses, ","); got != "running,exited" {
		t.Errorf("process.list statuses = %q, want running,exited", got)
	}
	woke := false
	for _, p := range events("process")["message.start"] {
		woke = woke || strings.Contains(string(p), `"process_complete"`)
	}
	if !woke {
		t.Error("process.jsonl has no process_complete wake-up turn")
	}
}

func idString(id json.RawMessage) string {
	var s string
	_ = json.Unmarshal(id, &s)
	return s
}

// TestRecordingsCoverQueue checks the queue recordings (Hermes's own prompt
// queue, the "Up next" tray) show what later tasks replay: a queued
// prompt.submit, a live session.info listing it in pending, and the cancel or
// steer of a queued row. It skips when either recording is missing.
func TestRecordingsCoverQueue(t *testing.T) {
	for _, tc := range []struct {
		name, verb, outcome string
		calls               string
	}{
		{"queue", "prompt.cancel", "cancelled",
			"client.capabilities,session.list,session.resume,prompt.submit,prompt.submit,prompt.submit,prompt.cancel"},
		{"queue-steer", "prompt.steer_queued", "steered",
			"client.capabilities,session.list,session.resume,prompt.submit,prompt.submit,prompt.steer_queued"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lines := loadRecording(t, "testdata/recordings/"+tc.name+".jsonl")
			var calls []string
			var queuedIDs []string // submission_ids of the queued sends
			listed := false        // a session.info lists a queued row with controls
			settled := false       // a message.complete carries the verb's outcome
			for _, l := range lines {
				f := decodeFrame(t, l)
				if l.Dir == "out" && f.Method != "" {
					calls = append(calls, f.Method)
					if f.Method == "prompt.submit" {
						var raw struct {
							Params struct {
								Queued       bool   `json:"queued"`
								SubmissionID string `json:"submission_id"`
							} `json:"params"`
						}
						_ = json.Unmarshal(l.Frame, &raw)
						if raw.Params.Queued {
							queuedIDs = append(queuedIDs, raw.Params.SubmissionID)
						}
					}
					continue
				}
				if l.Dir != "in" || f.Method != "event" {
					continue
				}
				switch f.Params.Type {
				case "session.info":
					var p struct {
						Pending []struct {
							AdmissionID string   `json:"admission_id"`
							InputID     string   `json:"input_id"`
							Status      string   `json:"status"`
							Steering    *bool    `json:"steering"`
							Controls    []string `json:"controls"`
						} `json:"pending"`
					}
					_ = json.Unmarshal(f.Params.Payload, &p)
					for _, r := range p.Pending {
						if r.Status == "queued" && r.AdmissionID != "" && r.InputID != "" && r.Steering != nil && len(r.Controls) > 0 {
							listed = true
						}
					}
				case "message.complete":
					var p struct {
						Outcome string `json:"outcome"`
					}
					_ = json.Unmarshal(f.Params.Payload, &p)
					settled = settled || p.Outcome == tc.outcome
				}
			}
			if got := strings.Join(calls, ","); got != tc.calls {
				t.Errorf("calls = %s\nwant    %s", got, tc.calls)
			}
			if len(queuedIDs) == 0 {
				t.Error("no prompt.submit with queued: true")
			}
			if !listed {
				t.Error("no session.info with a queued pending row (admission_id, input_id, steering, controls)")
			}
			if !settled {
				t.Errorf("no message.complete with outcome %q", tc.outcome)
			}
		})
	}
}

// TestRecordingsCoverCatalog decodes the catalog probes' answers through
// the catalog's own types: picker session.list answers (both scopes) give
// summaries, and an archive's revision_conflict names the revision to
// retry with. It skips when either recording is missing.
func TestRecordingsCoverCatalog(t *testing.T) {
	type frame struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			Scope  string `json:"scope"`
			Picker bool   `json:"picker"`
		} `json:"params"`
		Result json.RawMessage `json:"result"`
		Error  *wireError      `json:"error"`
	}
	var summaries, conflicts int
	scopes := map[string]bool{}
	for _, name := range []string{"list-scopes", "archive-roundtrip"} {
		sent := map[string]frame{} // conn/id → request
		for _, l := range loadRecording(t, "testdata/recordings/"+name+".jsonl") {
			var f frame
			if err := json.Unmarshal(l.Frame, &f); err != nil {
				t.Fatal(err)
			}
			key := fmt.Sprintf("%d/%s", l.Conn, f.ID)
			if l.Dir == "out" {
				sent[key] = f
				continue
			}
			req, ok := sent[key]
			if !ok || f.Method != "" {
				continue
			}
			switch {
			case req.Method == "session.list" && req.Params.Picker && f.Error == nil:
				var res sessionPickerResult
				if err := json.Unmarshal(f.Result, &res); err != nil {
					t.Fatalf("%s: picker list: %v", name, err)
				}
				for _, r := range res.Sessions {
					s := r.summary()
					if s.ID == "" || s.RootID == "" || s.Title == "" || s.LastActiveAt.IsZero() || s.StartedAt.IsZero() {
						t.Errorf("%s: %s row summary lacks fields: %+v", name, req.Params.Scope, s)
					}
					summaries++
					scopes[req.Params.Scope] = true
				}
			case req.Method == "session.mutate" && f.Error != nil:
				rev, ok := conflictRevision(response{err: f.Error}.decode(nil))
				if !ok || rev <= 0 {
					t.Errorf("%s: mutate refusal %+v: revision %d, %v; want a revision to retry with", name, f.Error, rev, ok)
				}
				conflicts++
			}
		}
	}
	if summaries == 0 || !scopes["live"] || !scopes["stored"] {
		t.Errorf("%d summaries from scopes %v, want some from live and stored", summaries, scopes)
	}
	if conflicts == 0 {
		t.Error("no revision_conflict in archive-roundtrip")
	}
}
