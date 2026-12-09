package fakegw

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"hermelien/internal/hermes"
	"hermelien/internal/jsonrpc"

	"hermelien/internal/rectest"
)

const (
	chatRec   = "../testdata/recordings/chat.jsonl"
	replayRec = "../testdata/recordings/replay.jsonl"
)

// recordedCalls returns the (method, params) of every client request in one
// connection of a recording, in order: what the probe sent.
func recordedCalls(t *testing.T, path string, conn int) []struct {
	Method string
	Params json.RawMessage
} {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []struct {
		Method string
		Params json.RawMessage
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 64<<20)
	for sc.Scan() {
		var l struct {
			Dir   string `json:"dir"`
			Conn  int    `json:"conn"`
			Frame struct {
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			} `json:"frame"`
		}
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			t.Fatal(err)
		}
		if l.Dir == "out" && l.Conn == conn {
			out = append(out, struct {
				Method string
				Params json.RawMessage
			}{l.Frame.Method, l.Frame.Params})
		}
	}
	return out
}

func dial(t *testing.T, ctx context.Context, s *Server) *hermes.Conn {
	t.Helper()
	c, err := hermes.Dial(ctx, s.AttachResult())
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// collectUntil reads inbound frames until one has the given event type.
func collectUntil(t *testing.T, ctx context.Context, c *hermes.Conn, typ string) []hermes.Frame {
	t.Helper()
	var got []hermes.Frame
	for {
		select {
		case f, ok := <-c.Inbound():
			if !ok {
				t.Fatalf("inbound closed before %s; got %d frames", typ, len(got))
			}
			got = append(got, f)
			if ev(f).Type == typ {
				return got
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %s; got %d frames", typ, len(got))
		}
	}
}

func TestFakeReplaysChat(t *testing.T) {
	s := New(rectest.Path(t, chatRec))
	defer s.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c := dial(t, ctx, s)

	ready := <-c.Inbound()
	if ev(ready).Type != "gateway.ready" {
		t.Fatalf("first notification = %q, want gateway.ready", ev(ready).Type)
	}

	calls := recordedCalls(t, rectest.Path(t, chatRec), 1)
	if len(calls) != 4 {
		t.Fatalf("chat.jsonl has %d requests, want 4", len(calls))
	}
	var submit struct {
		AdmissionID string `json:"admission_id"`
		Status      string `json:"status"`
	}
	for _, call := range calls {
		var out any
		if call.Method == "prompt.submit" {
			out = &submit
		}
		if err := c.Call(ctx, call.Method, call.Params, out); err != nil {
			t.Fatalf("%s: %v", call.Method, err)
		}
	}
	if submit.AdmissionID == "" || submit.Status != "queued" {
		t.Fatalf("prompt.submit result = %+v", submit)
	}

	frames := collectUntil(t, ctx, c, "message.complete")
	var deltas int
	for _, f := range frames {
		if ev(f).Type == "message.delta" {
			deltas++
		}
	}
	if deltas == 0 {
		t.Error("no message.delta before message.complete")
	}
	var done struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(ev(frames[len(frames)-1]).Payload, &done); err != nil || !strings.Contains(done.Text, "pong") {
		t.Fatalf("message.complete text = %q (%v), want pong", done.Text, err)
	}

	reqs := s.Requests()
	if len(reqs) != 4 || reqs[3].Method != "prompt.submit" || !strings.Contains(string(reqs[3].Params), "pong") {
		t.Fatalf("Requests() = %+v", reqs)
	}
}

func TestFakeRewritesIDsAndAnswersPing(t *testing.T) {
	s := New(rectest.Path(t, chatRec))
	defer s.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c := dial(t, ctx, s)

	// An unrecorded ping shifts our ids off the recording's (1, 2, …).
	var pong struct {
		OK bool `json:"ok"`
	}
	if err := c.Call(ctx, "gateway.ping", nil, &pong); err != nil || !pong.OK {
		t.Fatalf("gateway.ping = %+v, %v", pong, err)
	}
	var list struct {
		Sessions []struct {
			Title string `json:"title"`
		} `json:"sessions"`
	}
	calls := recordedCalls(t, rectest.Path(t, chatRec), 1)
	if err := c.Call(ctx, calls[0].Method, calls[0].Params, nil); err != nil {
		t.Fatal(err)
	}
	if err := c.Call(ctx, calls[1].Method, calls[1].Params, &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Sessions) == 0 || list.Sessions[0].Title != "Bot Chat" {
		t.Fatalf("session.list = %+v", list)
	}
}

func TestFakeUnknownMethodIsAnError(t *testing.T) {
	s := New(rectest.Path(t, chatRec))
	defer s.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c := dial(t, ctx, s)
	err := c.Call(ctx, "no.such.method", nil, nil)
	var rerr *hermes.RPCError
	if !errors.As(err, &rerr) {
		t.Fatalf("err = %v, want RPCError", err)
	}
}

func TestFakeDropConnectionsAndReconnect(t *testing.T) {
	s := New(rectest.Path(t, replayRec))
	defer s.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	ar := s.AttachResult()
	c1, err := hermes.Dial(ctx, ar)
	if err != nil {
		t.Fatal(err)
	}
	defer c1.Close()
	firstInstance := ar.InstanceID

	// A ticket is single-use, like the real gateway's.
	if c, err := hermes.Dial(ctx, ar); err == nil {
		c.Close()
		t.Fatal("reusing an attach ticket should fail")
	}

	s.DropConnections()
	select {
	case <-c1.Done():
	case <-ctx.Done():
		t.Fatal("connection not dropped")
	}
	if got := s.AttachResult().InstanceID; got == firstInstance {
		t.Fatalf("instance id unchanged after restart: %q", got)
	}

	// The next connection follows the recording's second connection.
	c2 := dial(t, ctx, s)
	for _, call := range recordedCalls(t, rectest.Path(t, replayRec), 2) {
		if err := c2.Call(ctx, call.Method, call.Params, nil); err != nil {
			t.Fatalf("%s: %v", call.Method, err)
		}
	}
	frames := collectUntil(t, ctx, c2, "message.complete")
	var done struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(ev(frames[len(frames)-1]).Payload, &done)
	if !strings.Contains(done.Text, "replay") {
		t.Fatalf("conn 2 message.complete = %q", done.Text)
	}
	s.DropConnections()

	// The third connection replays session.events.since.
	c3 := dial(t, ctx, s)
	var since struct {
		Events []struct {
			Seq int64 `json:"seq"`
		} `json:"events"`
	}
	for _, call := range recordedCalls(t, rectest.Path(t, replayRec), 3) {
		var out any
		if call.Method == "session.events.since" {
			out = &since
		}
		if err := c3.Call(ctx, call.Method, call.Params, out); err != nil {
			t.Fatalf("%s: %v", call.Method, err)
		}
	}
	if len(since.Events) == 0 || since.Events[0].Seq != 40 {
		t.Fatalf("events.since = %+v", since)
	}
}

func TestFakeSpeedSpacesFrames(t *testing.T) {
	s := New(rectest.Path(t, chatRec))
	s.Speed = 0.05 // chat.jsonl spans ~5 s after the submit → ~250 ms
	defer s.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c := dial(t, ctx, s)
	for _, call := range recordedCalls(t, rectest.Path(t, chatRec), 1) {
		if err := c.Call(ctx, call.Method, call.Params, nil); err != nil {
			t.Fatal(err)
		}
	}
	start := time.Now()
	collectUntil(t, ctx, c, "message.complete")
	if el := time.Since(start); el < 150*time.Millisecond {
		t.Fatalf("stream took %v, want it spaced by Speed", el)
	}
}

// A synthetic recording with a server→client request (a batch clarify): the
// frames recorded after the client's answer wait for that answer.
const srqRecording = `{"dir":"in","t_ms":0,"conn":1,"frame":{"jsonrpc":"2.0","method":"event","params":{"type":"gateway.ready","payload":{}}}}
{"dir":"out","t_ms":1,"conn":1,"frame":{"jsonrpc":"2.0","id":1,"method":"prompt.submit","params":{"session_id":"s1","text":"ask me","submission_id":"x"}}}
{"dir":"in","t_ms":2,"conn":1,"frame":{"jsonrpc":"2.0","id":1,"result":{"admission_id":"a1","status":"queued"}}}
{"dir":"in","t_ms":3,"conn":1,"frame":{"jsonrpc":"2.0","method":"event","params":{"type":"message.start","session_id":"s1","seq":1,"payload":{}}}}
{"dir":"in","t_ms":4,"conn":1,"frame":{"jsonrpc":"2.0","id":"srq-0123456789ab","method":"clarify","params":{"session_id":"s1","questions":[{"qid":"q0","question":"Pick a colour","choices":["red","green"],"multi_select":false}]}}}
{"dir":"out","t_ms":5,"conn":1,"frame":{"jsonrpc":"2.0","id":"srq-0123456789ab","result":{"answers":{"q0":"red"}}}}
{"dir":"in","t_ms":6,"conn":1,"frame":{"jsonrpc":"2.0","method":"event","params":{"type":"request.cancel","session_id":"s1","seq":2,"payload":{"id":"srq-0123456789ab","method":"clarify","reason":"resolved"}}}}
{"dir":"in","t_ms":7,"conn":1,"frame":{"jsonrpc":"2.0","method":"event","params":{"type":"message.complete","session_id":"s1","seq":3,"payload":{"text":"You picked red."}}}}
`

func TestReplaysServerRequestAndAcceptsResponse(t *testing.T) {
	path := t.TempDir() + "/srq.jsonl"
	if err := os.WriteFile(path, []byte(srqRecording), 0o644); err != nil {
		t.Fatal(err)
	}
	s := New(path)
	defer s.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c := dial(t, ctx, s)
	if ready := <-c.Inbound(); ev(ready).Type != "gateway.ready" {
		t.Fatalf("first notification = %q", ev(ready).Type)
	}
	if err := c.Call(ctx, "prompt.submit", map[string]any{"session_id": "s1", "text": "ask me", "submission_id": "y"}, nil); err != nil {
		t.Fatal(err)
	}
	if start := <-c.Inbound(); ev(start).Type != "message.start" {
		t.Fatalf("got %q, want message.start", ev(start).Type)
	}

	var req hermes.Frame
	select {
	case req = <-c.Inbound():
	case <-ctx.Done():
		t.Fatal("no server request replayed")
	}
	if req.Method != "clarify" || jsonrpc.IDKey(req.ID) != "srq-0123456789ab" || sessionID(req) != "s1" {
		t.Fatalf("server request = %s %s %s", req.Method, req.ID, sessionID(req))
	}

	// Nothing after the answer is sent before the client answers.
	select {
	case f := <-c.Inbound():
		t.Fatalf("got %q before answering the server request", ev(f).Type)
	case <-time.After(150 * time.Millisecond):
	}

	// A response to an unknown id is accepted silently and does not advance the script.
	if err := c.Reply(json.RawMessage(`"srq-ffffffffffff"`), map[string]any{"answers": map[string]any{}}); err != nil {
		t.Fatal(err)
	}
	select {
	case f := <-c.Inbound():
		t.Fatalf("got %q after answering an unknown request", ev(f).Type)
	case <-time.After(150 * time.Millisecond):
	}

	if err := c.Reply(req.ID, map[string]any{"answers": map[string]any{"q0": "red"}}); err != nil {
		t.Fatal(err)
	}
	frames := collectUntil(t, ctx, c, "message.complete")
	if ev(frames[0]).Type != "request.cancel" {
		t.Fatalf("after the answer got %q, want request.cancel first", ev(frames[0]).Type)
	}

	resps := s.Responses()
	if len(resps) != 2 || jsonrpc.IDKey(resps[1].ID) != "srq-0123456789ab" || !strings.Contains(string(resps[1].Raw), `"red"`) {
		t.Fatalf("Responses() = %+v", resps)
	}
	for _, r := range s.Requests() {
		if r.Method == "" {
			t.Fatalf("a response was listed as a request: %s", r.Raw)
		}
	}
}

// replayAsHermelien drives a recording the way Hermelien's adapter does:
// announce, list, resume, submit, then answer every approval/clarify control
// exactly once, until message.complete. A recording with probe-only calls
// (a mode switch before the submit, a second answer in the middle of the
// turn) stalls here, and later tasks could not replay it.
func replayAsHermelien(t *testing.T, path string, answer func(f hermes.Frame) (string, map[string]any)) []hermes.Frame {
	t.Helper()
	s := New(rectest.Path(t, path))
	defer s.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c := dial(t, ctx, s)
	for _, m := range []string{"client.capabilities", "session.list", "session.resume", "prompt.submit"} {
		if err := c.Call(ctx, m, map[string]any{}, nil); err != nil {
			t.Fatalf("%s: %v", m, err)
		}
	}
	var got []hermes.Frame
	for {
		select {
		case f := <-c.Inbound():
			got = append(got, f)
			if method, params := answer(f); method != "" {
				if err := c.Call(ctx, method, params, nil); err != nil {
					t.Fatalf("%s: %v", method, err)
				}
			}
			if ev(f).Type == "message.complete" {
				return got
			}
		case <-ctx.Done():
			var types []string
			for _, f := range got {
				types = append(types, ev(f).Type)
			}
			t.Fatalf("%s stalled before message.complete; got %v", path, types)
		}
	}
}

func TestApprovalRecordingReplaysForOneAnswer(t *testing.T) {
	var cards int
	got := replayAsHermelien(t, "../testdata/recordings/approval.jsonl", func(f hermes.Frame) (string, map[string]any) {
		if ev(f).Type != "approval.request" {
			return "", nil
		}
		cards++
		return "approval.respond", map[string]any{"choice": "once"}
	})
	if cards != 1 {
		t.Fatalf("approval cards = %d, want 1", cards)
	}
	var settled bool
	for _, f := range got {
		settled = settled || ev(f).Type == "approval.settled"
	}
	if !settled {
		t.Fatal("no approval.settled before message.complete")
	}
}

func TestClarifyRecordingReplaysForOneAnswerEach(t *testing.T) {
	var questions int
	replayAsHermelien(t, "../testdata/recordings/clarify.jsonl", func(f hermes.Frame) (string, map[string]any) {
		if ev(f).Type != "clarify.request" {
			return "", nil
		}
		questions++
		return "clarify.respond", map[string]any{"answer": "red"}
	})
	if questions != 2 {
		t.Fatalf("questions = %d, want 2", questions)
	}
}

// A prompt.submit with another submission_id than the recording's gets its
// own id back in what follows (session.info lists it as the pending input),
// as the real gateway would: a replayed turn belongs to the caller's prompt.
func TestFakeRewritesSubmissionID(t *testing.T) {
	s := New(rectest.Path(t, chatRec))
	defer s.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c := dial(t, ctx, s)
	<-c.Inbound()
	for _, call := range recordedCalls(t, rectest.Path(t, chatRec), 1) {
		params := call.Params
		if call.Method == "prompt.submit" {
			var p map[string]any
			if err := json.Unmarshal(params, &p); err != nil {
				t.Fatal(err)
			}
			p["submission_id"] = "mine-123"
			params, _ = json.Marshal(p)
		}
		if err := c.Call(ctx, call.Method, params, nil); err != nil {
			t.Fatalf("%s: %v", call.Method, err)
		}
	}
	frames := collectUntil(t, ctx, c, "message.complete")
	saw := false
	for _, f := range frames {
		if ev(f).Type != "session.info" {
			continue
		}
		if strings.Contains(string(ev(f).Payload), `"input_id":"94cb32b547196040ae1aa3011c6959cc"`) {
			t.Fatalf("recorded submission id leaked: %s", ev(f).Payload)
		}
		saw = saw || strings.Contains(string(ev(f).Payload), `"input_id":"mine-123"`)
	}
	if !saw {
		t.Fatal("no session.info with the caller's input id")
	}
}

// ev is the session event a notification carries (zero for other frames).
func ev(f hermes.Frame) (p struct {
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload"`
}) {
	_ = json.Unmarshal(f.Params, &p)
	return p
}

// sessionID is the session a server request names.
func sessionID(f hermes.Frame) string {
	var p struct {
		SessionID string `json:"session_id"`
	}
	_ = json.Unmarshal(f.Params, &p)
	return p.SessionID
}

// The fallback answers a method by its params too: a recorded response to
// a request with the same scope, query, session_id and cursor wins over the
// method's first recorded response.
const paramsRecording = `{"dir":"in","t_ms":0,"conn":1,"frame":{"jsonrpc":"2.0","method":"event","params":{"type":"gateway.ready","payload":{}}}}
{"dir":"out","t_ms":1,"conn":2,"frame":{"jsonrpc":"2.0","id":1,"method":"session.list","params":{"scope":"live","picker":true,"limit":200}}}
{"dir":"in","t_ms":2,"conn":2,"frame":{"jsonrpc":"2.0","id":1,"result":{"answer":"live"}}}
{"dir":"out","t_ms":3,"conn":2,"frame":{"jsonrpc":"2.0","id":2,"method":"session.list","params":{"scope":"stored","picker":true,"limit":50}}}
{"dir":"in","t_ms":4,"conn":2,"frame":{"jsonrpc":"2.0","id":2,"result":{"answer":"stored"}}}
{"dir":"out","t_ms":5,"conn":2,"frame":{"jsonrpc":"2.0","id":3,"method":"session.list","params":{"scope":"stored","picker":true,"limit":50,"cursor":"c1"}}}
{"dir":"in","t_ms":6,"conn":2,"frame":{"jsonrpc":"2.0","id":3,"result":{"answer":"stored c1"}}}
{"dir":"out","t_ms":7,"conn":2,"frame":{"jsonrpc":"2.0","id":4,"method":"session.list","params":{"scope":"stored","picker":true,"limit":5,"query":"tax"}}}
{"dir":"in","t_ms":8,"conn":2,"frame":{"jsonrpc":"2.0","id":4,"result":{"answer":"stored tax"}}}
{"dir":"out","t_ms":9,"conn":2,"frame":{"jsonrpc":"2.0","id":5,"method":"session.transcript","params":{"session_id":"s1"}}}
{"dir":"in","t_ms":10,"conn":2,"frame":{"jsonrpc":"2.0","id":5,"result":{"answer":"s1"}}}
{"dir":"out","t_ms":11,"conn":2,"frame":{"jsonrpc":"2.0","id":6,"method":"session.transcript","params":{"session_id":"s2"}}}
{"dir":"in","t_ms":12,"conn":2,"frame":{"jsonrpc":"2.0","id":6,"result":{"answer":"s2"}}}
`

func TestFakeFallbackMatchesParams(t *testing.T) {
	path := t.TempDir() + "/params.jsonl"
	if err := os.WriteFile(path, []byte(paramsRecording), 0o644); err != nil {
		t.Fatal(err)
	}
	s := New(path)
	defer s.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c := dial(t, ctx, s) // conn 1: the greeting only, so every call falls back

	for _, tc := range []struct {
		method string
		params map[string]any
		want   string
	}{
		{"session.list", map[string]any{"scope": "stored", "picker": true, "limit": 50}, "stored"},
		{"session.list", map[string]any{"scope": "live", "picker": true, "limit": 200}, "live"},
		{"session.list", map[string]any{"scope": "stored", "limit": 10, "cursor": "c1"}, "stored c1"},
		{"session.list", map[string]any{"scope": "stored", "query": "tax"}, "stored tax"},
		{"session.list", map[string]any{"title": "Bot Chat"}, "live"}, // no match: the method's first
		{"session.transcript", map[string]any{"session_id": "s2", "order": "latest"}, "s2"},
		{"session.transcript", map[string]any{"session_id": "s1"}, "s1"},
	} {
		var res struct {
			Answer string `json:"answer"`
		}
		if err := c.Call(ctx, tc.method, tc.params, &res); err != nil {
			t.Fatalf("%s %v: %v", tc.method, tc.params, err)
		}
		if res.Answer != tc.want {
			t.Errorf("%s %v answered %q, want %q", tc.method, tc.params, res.Answer, tc.want)
		}
	}
}
