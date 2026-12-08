package hermes_test

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hermelien/internal/hermes"
	"hermelien/internal/hermes/fakegw"
	"hermelien/internal/rectest"
)

// The ids below are the recordings' own (queue.jsonl, queue-steer.jsonl).
const (
	queuedAdmission   = "eb37a46bb7f24ef2a9c71f8c08c11252" // queue.jsonl: first submit
	cancelledAdmision = "78eae6a3cdf84e2d97e8fd7c9e3b5098" // queue.jsonl: second queued submit, then cancelled
	steeredAdmission  = "acde88639c7a4f429bc847f14e9ca278" // queue-steer.jsonl: the steered one
)

// queueParams unmarshals a recorded request's params.
func queueParams(t *testing.T, f hermes.Frame) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(f.Params, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestSubmitQueuedReturnsAdmission(t *testing.T) {
	s := fakegw.New(rectest.Path(t, recDir+"queue.jsonl"))
	defer s.Close()
	a, ctx := startAgent(t, s)
	want := []string{queuedAdmission, "91807af24cb940cc9ba1b7aa05610685", cancelledAdmision}
	for i, key := range []string{"k1", "k2", "k3"} {
		res, err := a.Submit(ctx, "text "+key, key)
		if err != nil {
			t.Fatal(err)
		}
		if !res.Queued || res.AdmissionID != want[i] {
			t.Errorf("submit %d = %+v, want queued admission %s", i, res, want[i])
		}
	}
	subs := requests(s, "prompt.submit")
	if len(subs) != 3 {
		t.Fatalf("prompt.submit sent %d times", len(subs))
	}
	for i, f := range subs {
		p := queueParams(t, f)
		if p["queued"] != true {
			t.Errorf("submit %d params %v: queued not true", i, p)
		}
		if p["submission_id"] != "k"+string(rune('1'+i)) {
			t.Errorf("submit %d submission_id = %v", i, p["submission_id"])
		}
	}
}

func TestCancelQueued(t *testing.T) {
	s := fakegw.New(rectest.Path(t, recDir+"queue.jsonl"))
	defer s.Close()
	a, ctx := startAgent(t, s)
	for _, key := range []string{"k1", "k2", "k3"} {
		if _, err := a.Submit(ctx, "x", key); err != nil {
			t.Fatal(err)
		}
	}
	res, err := a.CancelQueued(ctx, cancelledAdmision)
	if err != nil || res != hermes.QueueDone {
		t.Fatalf("CancelQueued = %q, %v", res, err)
	}
	cancels := requests(s, "prompt.cancel")
	if len(cancels) != 1 {
		t.Fatalf("prompt.cancel sent %d times", len(cancels))
	}
	p := queueParams(t, cancels[0])
	if len(p) != 2 || p["admission_id"] != cancelledAdmision || p["session_id"] == "" || p["session_id"] == nil {
		t.Errorf("prompt.cancel params = %v, want exactly session_id and admission_id", p)
	}
}

func TestSteerQueued(t *testing.T) {
	s := fakegw.New(rectest.Path(t, recDir+"queue-steer.jsonl"))
	defer s.Close()
	a, ctx := startAgent(t, s)
	for _, key := range []string{"k1", "k2"} {
		if _, err := a.Submit(ctx, "x", key); err != nil {
			t.Fatal(err)
		}
	}
	res, err := a.SteerQueued(ctx, steeredAdmission)
	if err != nil || res != hermes.QueueDone {
		t.Fatalf("SteerQueued = %q, %v", res, err)
	}
	steers := requests(s, "prompt.steer_queued")
	if len(steers) != 1 {
		t.Fatalf("prompt.steer_queued sent %d times", len(steers))
	}
	p := queueParams(t, steers[0])
	if len(p) != 2 || p["admission_id"] != steeredAdmission || p["session_id"] == nil {
		t.Errorf("prompt.steer_queued params = %v, want exactly session_id and admission_id", p)
	}
}

// refusedRecording copies a recording, answering the first request of method
// with a refusal as Hermes sends one (code 4090, data.reason).
func refusedRecording(t *testing.T, src, method, reason string) string {
	t.Helper()
	f, err := os.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	type frame struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	type line struct {
		Dir   string          `json:"dir"`
		TMs   int64           `json:"t_ms"`
		Conn  int             `json:"conn"`
		Frame json.RawMessage `json:"frame"`
	}
	var out strings.Builder
	var wantID string
	done := false
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 64<<20)
	for sc.Scan() {
		var l line
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			t.Fatal(err)
		}
		var fr frame
		_ = json.Unmarshal(l.Frame, &fr)
		switch {
		case l.Dir == "out" && fr.Method == method && !done && wantID == "":
			wantID = string(fr.ID)
		case l.Dir == "in" && wantID != "" && !done && fr.Method == "" && string(fr.ID) == wantID:
			l.Frame, _ = json.Marshal(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(wantID), "error": map[string]any{
				"code": 4090, "message": reason, "data": map[string]string{"reason": reason},
			}})
			done = true
		}
		b, _ := json.Marshal(l)
		out.Write(b)
		out.WriteByte('\n')
	}
	if !done {
		t.Fatalf("no %s response in %s", method, src)
	}
	dst := filepath.Join(t.TempDir(), "refused.jsonl")
	if err := os.WriteFile(dst, []byte(out.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return dst
}

func TestQueueRefusals(t *testing.T) {
	rec := func(name string) string { return rectest.Path(t, recDir+name) }
	cases := []struct {
		reason string
		want   hermes.QueueResult // "" = an error
	}{
		{"admission_started", hermes.QueueStarted},
		{"not_found", hermes.QueueGone},
		{"steer_unavailable", hermes.QueueUnavailable},
		{"session_idle", hermes.QueueUnavailable},
		{"unsupported_control", hermes.QueueUnavailable},
		{"permission_denied", ""},
	}
	for _, steer := range []bool{false, true} {
		for _, tc := range cases {
			name, method, src, keys := "cancel/"+tc.reason, "prompt.cancel", "queue.jsonl", 3
			if steer {
				name, method, src, keys = "steer/"+tc.reason, "prompt.steer_queued", "queue-steer.jsonl", 2
			}
			t.Run(name, func(t *testing.T) {
				s := fakegw.New(refusedRecording(t, rec(src), method, tc.reason))
				defer s.Close()
				a, ctx := startAgent(t, s)
				for _, key := range []string{"k1", "k2", "k3"}[:keys] {
					if _, err := a.Submit(ctx, "x", key); err != nil {
						t.Fatal(err)
					}
				}
				var res hermes.QueueResult
				var err error
				if steer {
					res, err = a.SteerQueued(ctx, steeredAdmission)
				} else {
					res, err = a.CancelQueued(ctx, cancelledAdmision)
				}
				if tc.want == "" {
					if err == nil {
						t.Fatalf("got %q, want an error", res)
					}
					return
				}
				if err != nil || res != tc.want {
					t.Fatalf("got %q, %v; want %q", res, err, tc.want)
				}
			})
		}
	}
}
