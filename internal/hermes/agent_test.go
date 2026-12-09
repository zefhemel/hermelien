package hermes_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hermelien/internal/hermes"
	"hermelien/internal/hermes/fakegw"

	"hermelien/internal/rectest"
)

const (
	recDir      = "testdata/recordings/"
	botChatID   = "20260915_112000_af5755"
	replayEpoch = "0c1f723a040445d4befb3011b5c354d9"
)

func fakeDialer(s *fakegw.Server) func(context.Context, hermes.AttachMode) (*hermes.Conn, error) {
	return func(ctx context.Context, _ hermes.AttachMode) (*hermes.Conn, error) {
		return hermes.Dial(ctx, s.AttachResult())
	}
}

// startAgent runs an agent against s until the test ends and waits until its
// Bot Chat is ready.
func startAgent(t *testing.T, s *fakegw.Server) (*hermes.Agent, context.Context) {
	t.Helper()
	return startAgentWith(t, s, nil)
}

// startAgentWith is startAgent with prep run on the agent before it starts.
func startAgentWith(t *testing.T, s *fakegw.Server, prep func(*hermes.Agent)) (*hermes.Agent, context.Context) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	a := hermes.NewAgent("default", fakeDialer(s))
	if prep != nil {
		prep(a)
	}
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("Run did not return after cancel")
		}
	})
	select {
	case <-a.Ready():
	case err := <-done:
		t.Fatalf("Run returned before ready: %v", err)
	case <-ctx.Done():
		t.Fatal("agent never became ready")
	}
	return a, ctx
}

// collect reads events until stop returns true.
func collect(t *testing.T, ctx context.Context, a *hermes.Agent, stop func(hermes.Event) bool) []hermes.Event {
	t.Helper()
	var got []hermes.Event
	for {
		select {
		case e, ok := <-a.Events():
			if !ok {
				t.Fatalf("events closed; got %d", len(got))
			}
			got = append(got, e)
			if stop(e) {
				return got
			}
		case <-ctx.Done():
			t.Fatalf("timed out; got %d events: %v", len(got), kinds(got))
		}
	}
}

// kinds names the events' body types (an Unknown with its Hermes kind).
func kinds(es []hermes.Event) []string {
	var out []string
	for _, e := range es {
		out = append(out, kind(e))
	}
	return out
}

func kind(e hermes.Event) string {
	if u, ok := e.Body.(hermes.Unknown); ok {
		return "Unknown(" + u.Kind + ")"
	}
	return strings.TrimPrefix(fmt.Sprintf("%T", e.Body), "hermes.")
}

// is reports whether e's body is a T.
func is[T hermes.EventBody](e hermes.Event) bool {
	_, ok := e.Body.(T)
	return ok
}

// serverRequest is the prompt of a reported server request (a PromptOpened
// without a cursor: not a session event).
func serverRequest(e hermes.Event) (hermes.OpenPrompt, bool) {
	po, ok := e.Body.(hermes.PromptOpened)
	return po.Prompt, ok && e.Cursor == ""
}

func requests(s *fakegw.Server, method string) []hermes.Frame {
	var out []hermes.Frame
	for _, f := range s.Requests() {
		if f.Method == method {
			out = append(out, f)
		}
	}
	return out
}

// subRecording writes a copy of a recording that keeps only the requests for
// which keep returns true (with their responses) and drops whole connections
// whose number is not in conns (nil keeps all).
func subRecording(t *testing.T, src string, conns []int, keep func(conn int, method string, params json.RawMessage) bool) string {
	t.Helper()
	rectest.Need(t, src)
	f, err := os.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	type line struct {
		Dir   string          `json:"dir"`
		Conn  int             `json:"conn"`
		Frame json.RawMessage `json:"frame"`
	}
	type frame struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	wantConn := func(c int) bool {
		if conns == nil {
			return true
		}
		for _, w := range conns {
			if w == c {
				return true
			}
		}
		return false
	}
	dropped := map[string]bool{} // conn/id of dropped requests
	var out strings.Builder
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 64<<20)
	for sc.Scan() {
		var l line
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			t.Fatal(err)
		}
		if !wantConn(l.Conn) {
			continue
		}
		var fr frame
		_ = json.Unmarshal(l.Frame, &fr)
		key := fmt.Sprintf("%d/%s", l.Conn, fr.ID)
		if l.Dir == "out" && fr.Method != "" && !keep(l.Conn, fr.Method, fr.Params) {
			dropped[key] = true
			continue
		}
		if l.Dir == "in" && fr.Method == "" && len(fr.ID) > 0 && dropped[key] {
			continue
		}
		out.Write(sc.Bytes())
		out.WriteByte('\n')
	}
	p := filepath.Join(t.TempDir(), "sub.jsonl")
	if err := os.WriteFile(p, []byte(out.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// synthRecording writes a recording from (dir, frame) pairs, all on conn 1.
func synthRecording(t *testing.T, frames ...string) string {
	t.Helper()
	var b strings.Builder
	for i := 0; i+1 < len(frames); i += 2 {
		fmt.Fprintf(&b, `{"dir":%q,"t_ms":%d,"conn":1,"frame":%s}`+"\n", frames[i], i, frames[i+1])
	}
	p := filepath.Join(t.TempDir(), "synth.jsonl")
	if err := os.WriteFile(p, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestAgentFindsExistingBotChat(t *testing.T) {
	s := fakegw.New(rectest.Path(t, recDir+"history.jsonl"))
	defer s.Close()
	a, _ := startAgent(t, s)
	if got := a.BotChatID(); got != botChatID {
		t.Fatalf("BotChatID = %q, want %q", got, botChatID)
	}
	list := requests(s, "session.list")
	if len(list) == 0 || !strings.Contains(string(list[0].Params), `"title":"Bot Chat"`) ||
		!strings.Contains(string(list[0].Params), `"include_hidden":true`) {
		t.Errorf("session.list params = %v", list)
	}
	if n := len(requests(s, "session.create")); n != 0 {
		t.Errorf("session.create called %d times; must adopt the existing Bot Chat", n)
	}
	if res := requests(s, "session.resume"); len(res) != 1 || !strings.Contains(string(res[0].Params), botChatID) {
		t.Errorf("session.resume = %v", res)
	}
}

func TestAgentCreatesBotChatWhenMissing(t *testing.T) {
	p := synthRecording(t,
		"in", `{"jsonrpc":"2.0","method":"event","params":{"type":"gateway.ready","payload":{}}}`,
		"out", `{"jsonrpc":"2.0","id":1,"method":"client.capabilities","params":{}}`,
		"in", `{"jsonrpc":"2.0","id":1,"result":{}}`,
		"out", `{"jsonrpc":"2.0","id":2,"method":"session.list","params":{}}`,
		"in", `{"jsonrpc":"2.0","id":2,"result":{"scope":"stored","sessions":[]}}`,
		"out", `{"jsonrpc":"2.0","id":3,"method":"session.create","params":{}}`,
		"in", `{"jsonrpc":"2.0","id":3,"result":{"session_id":"new_bot_chat","stored_session_id":"new_bot_chat"}}`,
		"out", `{"jsonrpc":"2.0","id":4,"method":"session.resume","params":{}}`,
		"in", `{"jsonrpc":"2.0","id":4,"result":{"session_id":"new_bot_chat","last_sequence":0,"replay_epoch":"e1"}}`,
	)
	s := fakegw.New(p)
	defer s.Close()
	a, _ := startAgent(t, s)
	if got := a.BotChatID(); got != "new_bot_chat" {
		t.Fatalf("BotChatID = %q", got)
	}
	cr := requests(s, "session.create")
	if len(cr) != 1 {
		t.Fatalf("session.create called %d times, want 1", len(cr))
	}
	var params map[string]any
	_ = json.Unmarshal(cr[0].Params, &params)
	if params["title"] != "Bot Chat" || params["hidden"] != true || params["source"] != "gui" || params["follow_profile_config"] != true {
		t.Errorf("session.create params = %s", cr[0].Params)
	}
}

func TestAgentNeverCreatesOnFailedLookup(t *testing.T) {
	p := synthRecording(t,
		"in", `{"jsonrpc":"2.0","method":"event","params":{"type":"gateway.ready","payload":{}}}`,
		"out", `{"jsonrpc":"2.0","id":1,"method":"client.capabilities","params":{}}`,
		"in", `{"jsonrpc":"2.0","id":1,"result":{}}`,
		"out", `{"jsonrpc":"2.0","id":2,"method":"session.list","params":{}}`,
		"in", `{"jsonrpc":"2.0","id":2,"error":{"code":5000,"message":"db locked"}}`,
	)
	s := fakegw.New(p)
	defer s.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
	defer cancel()
	a := hermes.NewAgent("default", fakeDialer(s))
	_ = a.Run(ctx)
	if n := len(requests(s, "session.create")); n != 0 {
		t.Errorf("session.create called %d times after a failed lookup", n)
	}
	if n := len(requests(s, "session.list")); n < 2 {
		t.Errorf("session.list called %d times; want retries", n)
	}
	select {
	case <-a.Ready():
		t.Error("agent became ready without a Bot Chat")
	default:
	}
}

func TestAgentSubmitStreamsEvents(t *testing.T) {
	s := fakegw.New(rectest.Path(t, recDir+"chat.jsonl"))
	defer s.Close()
	a, ctx := startAgent(t, s)
	if _, err := a.Submit(ctx, "", "Reply with exactly: pong", "client-1"); err != nil {
		t.Fatal(err)
	}
	got := collect(t, ctx, a, is[hermes.MessageComplete])

	sub := requests(s, "prompt.submit")
	if len(sub) != 1 {
		t.Fatalf("prompt.submit sent %d times", len(sub))
	}
	var params map[string]any
	_ = json.Unmarshal(sub[0].Params, &params)
	if params["submission_id"] != "client-1" || params["session_id"] != botChatID || params["text"] != "Reply with exactly: pong" {
		t.Errorf("prompt.submit params = %s", sub[0].Params)
	}

	idx := map[string]int{}
	for i, e := range got {
		if _, ok := idx[kind(e)]; !ok {
			idx[kind(e)] = i
		}
		if e.AgentID != "default" {
			t.Errorf("event %d AgentID = %q", i, e.AgentID)
		}
		// The global sessions.changed is synthetic: it names no session.
		if e.Cursor == "" && !is[hermes.ResumeSnapshot](e) && !is[hermes.SessionsChanged](e) {
			t.Errorf("event %d (%s) has no cursor", i, kind(e))
		}
	}
	for _, k := range []string{"MessageStart", "MessageDelta", "MessageComplete"} {
		if _, ok := idx[k]; !ok {
			t.Fatalf("no %s event in %v", k, kinds(got))
		}
	}
	if !(idx["MessageStart"] < idx["MessageDelta"] && idx["MessageDelta"] < idx["MessageComplete"]) {
		t.Errorf("event order wrong: %v", kinds(got))
	}
	last := got[len(got)-1]
	if c := last.Body.(hermes.MessageComplete); !strings.Contains(c.Text, "pong") {
		t.Errorf("message.complete = %+v", c)
	}
	if last.AdmissionID == "" {
		t.Error("message.complete has no AdmissionID")
	}
	for _, e := range got {
		if u, ok := e.Body.(hermes.Unknown); ok && (strings.HasPrefix(u.Kind, "sessions.") || u.Kind == "gateway.ready") {
			t.Errorf("non-session event leaked: %s", u.Kind)
		}
	}
}

func TestAgentSubmitRequiresIdempotencyKey(t *testing.T) {
	s := fakegw.New(rectest.Path(t, recDir+"chat.jsonl"))
	defer s.Close()
	a, ctx := startAgent(t, s)
	if _, err := a.Submit(ctx, "", "hi", ""); err == nil {
		t.Fatal("Submit without a key succeeded")
	}
	if n := len(requests(s, "prompt.submit")); n != 0 {
		t.Errorf("prompt.submit sent %d times", n)
	}
}

// Review Focus 1: the gateway restarts mid-turn. The agent re-attaches,
// replays via session.events.since, and delivers every event exactly once,
// in order.
func TestAgentReconnectReplaysWithoutDuplicates(t *testing.T) {
	// replay.jsonl conn 2 resumes and prompts (events seq 40..52 stream);
	// conn 3 is the reconnect: events.since then resume.
	p := subRecording(t, recDir+"replay.jsonl", []int{2, 3}, func(int, string, json.RawMessage) bool { return true })
	s := fakegw.New(p)
	s.Speed = 0.1 // seq 44 → 45 is a ~380 ms gap: time to drop mid-stream
	defer s.Close()
	a, ctx := startAgent(t, s)
	if _, err := a.Submit(ctx, "", "Reply with exactly: replay", "4633d30b5215493c4b67aeeb3731ead6"); err != nil {
		t.Fatal(err)
	}
	cursor := func(seq int) string { return fmt.Sprintf("%s:%d", replayEpoch, seq) }
	got := collect(t, ctx, a, func(e hermes.Event) bool { return e.Cursor == cursor(44) })
	s.DropConnections()
	got = append(got, collect(t, ctx, a, func(e hermes.Event) bool { return e.Cursor == cursor(52) })...)

	var want []string
	for seq := 40; seq <= 52; seq++ {
		want = append(want, cursor(seq))
	}
	var gotCursors []string
	var resumes []hermes.ResumeSnapshot
	for _, e := range got {
		if r, ok := e.Body.(hermes.ResumeSnapshot); ok {
			resumes = append(resumes, r)
			continue // synthetic, after each resume
		}
		gotCursors = append(gotCursors, e.Cursor)
	}
	if strings.Join(gotCursors, " ") != strings.Join(want, " ") {
		t.Errorf("cursors =\n%v\nwant\n%v", gotCursors, want)
	}

	// The first resume after start is a gap (whatever happened while
	// Hermelien was down was never replayed); the replayed reconnect is not.
	if len(resumes) < 1 || !resumes[0].Gap {
		t.Errorf("first resume: %+v, want Gap", resumes)
	}
	for _, r := range resumes[1:] {
		if r.Gap {
			t.Errorf("replayed reconnect reported a gap: %+v", r)
		}
	}

	since := requests(s, "session.events.since")
	if len(since) != 1 {
		t.Fatalf("session.events.since sent %d times, want 1", len(since))
	}
	var sp struct {
		SessionID   string `json:"session_id"`
		LastSeen    int64  `json:"last_seen"`
		ReplayEpoch string `json:"replay_epoch"`
	}
	_ = json.Unmarshal(since[0].Params, &sp)
	if sp.SessionID != botChatID || sp.ReplayEpoch != replayEpoch || sp.LastSeen < 44 || sp.LastSeen >= 52 {
		t.Errorf("session.events.since params = %s", since[0].Params)
	}
	// events.since must come before the reconnect's resume (which may still be
	// in flight: the replay alone already delivered seq 52).
	for deadline := time.Now().Add(5 * time.Second); len(requests(s, "session.resume")) < 2 && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	var order []string
	for _, f := range s.Requests() {
		order = append(order, f.Method)
	}
	joined := strings.Join(order, ",")
	if !strings.Contains(joined, "session.events.since,session.resume") {
		t.Errorf("request order = %s", joined)
	}
	// No further events (and nothing duplicated) after the replay settles.
	for quiet := time.After(300 * time.Millisecond); ; {
		select {
		case e := <-a.Events():
			if r, ok := e.Body.(hermes.ResumeSnapshot); !ok {
				t.Errorf("unexpected extra event %s %s", kind(e), e.Cursor)
			} else if r.Gap {
				t.Errorf("replayed reconnect reported a gap: %+v", e)
			}
			continue
		case <-quiet:
		}
		break
	}
}

func TestAgentHistoryPagesLatestFirst(t *testing.T) {
	// Keep only the paged "latest" transcript calls of history.jsonl.
	p := subRecording(t, recDir+"history.jsonl", nil, func(_ int, method string, params json.RawMessage) bool {
		switch method {
		case "session.history":
			return false
		case "session.transcript":
			return strings.Contains(string(params), `"latest"`)
		}
		return true
	})
	s := fakegw.New(p)
	defer s.Close()
	a, ctx := startAgent(t, s)

	page1, err := a.History(ctx, "", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(page1) != 10 {
		t.Fatalf("page 1 has %d messages, want 10: %+v", len(page1), page1)
	}
	if page1[0].ID != "227" || page1[9].ID != "236" {
		t.Errorf("page 1 ids = %s..%s, want 227..236 (oldest first)", page1[0].ID, page1[9].ID)
	}
	if page1[0].Role != "user" || page1[0].Text != "Reply with exactly: pong" || page1[1].Role != "assistant" || page1[1].Text != "pong" {
		t.Errorf("page 1 head = %+v %+v", page1[0], page1[1])
	}
	if page1[0].SubmissionID != "8a3cbd8838da546cb2480d0d97ec14b1" {
		t.Errorf("SubmissionID = %q", page1[0].SubmissionID)
	}
	if page1[0].CreatedAt.Year() < 2026 || page1[0].CreatedAt.After(page1[1].CreatedAt) {
		t.Errorf("CreatedAt = %v, %v", page1[0].CreatedAt, page1[1].CreatedAt)
	}

	page2, err := a.History(ctx, "", page1[0].ID, 3)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, m := range page2 {
		ids = append(ids, m.ID)
		if m.Text == "" || (m.Role != "user" && m.Role != "assistant") {
			t.Errorf("non-bubble row returned: %+v", m)
		}
	}
	if strings.Join(ids, ",") != "222,225,226" {
		t.Errorf("page 2 ids = %v, want 222,225,226", ids)
	}
	tr := requests(s, "session.transcript")
	if len(tr) < 2 || !strings.Contains(string(tr[1].Params), `"cursor":"WyJ0NCIsICIyMDI2MDkxNV8xMTIwMDBfYWY1NzU1IiwgbnVsbCwgImxhdGVzdCIsIFsyMjcsIDIyN10`) {
		t.Errorf("page 2 did not use page 1's next_cursor: %v", tr)
	}
}

func TestAgentEventsCloseWhenRunReturns(t *testing.T) {
	s := fakegw.New(rectest.Path(t, recDir+"chat.jsonl"))
	defer s.Close()
	ctx, cancel := context.WithCancel(context.Background())
	a := hermes.NewAgent("default", fakeDialer(s))
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	<-a.Ready()
	cancel()
	if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
		t.Errorf("Run = %v", err)
	}
	for range a.Events() {
	}
}
