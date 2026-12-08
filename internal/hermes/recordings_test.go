package hermes

import (
	"bufio"
	"encoding/json"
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
