package hermes_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"hermelien/internal/hermes"
	"hermelien/internal/hermes/fakegw"
)

// Synthetic open-chat fixtures: the Bot Chat is bc1 (replay epoch e1), the
// other chats s2 (e2) and s3 (e3).

const homeSID = "bc1"

// chatEvent is an event frame of session sid, at seq of epoch.
func chatEvent(sid, epoch string, seq int, typ, payload string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","method":"event","params":{"type":%q,"session_id":%q,"seq":%d,"replay_epoch":%q,"payload":%s}}`,
		typ, sid, seq, epoch, payload)
}

// resumeOf is a session.resume answer for sid with nothing open.
func resumeOf(sid, epoch string, last, revision int) string {
	return fmt.Sprintf(`{"session_id":%q,"last_sequence":%d,"replay_epoch":%q,"revision":%d,"prompts":[],"open_requests":[]}`,
		sid, last, epoch, revision)
}

// homeDone is a Bot Chat event that marks the end of a script's frames.
func homeDone(seq int) string {
	return chatEvent(homeSID, "e1", seq, "message.complete", `{"text":"done"}`)
}

const sessionsChanged = `{"jsonrpc":"2.0","method":"event","params":{"type":"sessions.changed","session_id":"","payload":{}}}`

// chatScript is a connection that opens the Bot Chat bc1 (epoch e1, last
// sequence 0), then steps (dir, frame pairs; requests numbered from 4).
func chatScript(t *testing.T, steps ...string) string {
	t.Helper()
	frames := []string{
		"in", `{"jsonrpc":"2.0","method":"event","params":{"type":"gateway.ready","payload":{}}}`,
		"out", call(1, "client.capabilities"), "in", reply(1, `{}`),
		"out", call(2, "session.list"), "in", reply(2, `{"sessions":[{"id":"bc1","title":"Bot Chat"}]}`),
		"out", call(3, "session.resume"), "in", reply(3, resumeOf(homeSID, "e1", 0, 1)),
	}
	return synthRecording(t, append(frames, steps...)...)
}

// openS2 is the script step that opens s2 (request 4, revision 3),
// followed by frames.
func openS2(frames ...string) []string {
	return append([]string{"out", call(4, "session.resume"), "in", reply(4, resumeOf("s2", "e2", 0, 3))}, frames...)
}

// chatAnswers is a recording the agent never connects to: the fallback
// answers of the catalog, detach and archive calls.
func chatAnswers(t *testing.T) string {
	t.Helper()
	return synthRecording(t,
		"out", `{"jsonrpc":"2.0","id":1,"method":"session.list","params":{"scope":"live","picker":true,"limit":200}}`,
		"in", reply(1, `{"scope":"live","sessions":[{"id":"s2","title":"Two","source":"desktop","last_active_at":500,"running":false},{"id":"s3","title":"Three","source":"desktop","last_active_at":400}]}`),
		"out", `{"jsonrpc":"2.0","id":2,"method":"session.list","params":{"scope":"stored","picker":true,"limit":50}}`,
		"in", reply(2, `{"scope":"stored","next_cursor":null,"sessions":[]}`),
		"out", call(3, "session.detach"), "in", reply(3, `{}`),
		"out", call(4, "session.mutate"), "in", reply(4, `{"archived":true,"revision":10}`),
	)
}

func startChats(t *testing.T, recordings ...string) (*fakegw.Server, *hermes.Agent, context.Context) {
	t.Helper()
	s := fakegw.New(append(recordings, chatAnswers(t))...)
	t.Cleanup(s.Close)
	a, ctx := startAgent(t, s)
	return s, a, ctx
}

func open(t *testing.T, ctx context.Context, a *hermes.Agent, sid string) {
	t.Helper()
	if err := a.OpenChat(ctx, sid); err != nil {
		t.Fatalf("OpenChat(%s): %v", sid, err)
	}
}

// homeDoneSeen stops collect at the Bot Chat's closing event.
func homeDoneSeen(e hermes.Event) bool {
	return e.SessionID == "" && is[hermes.MessageComplete](e)
}

func deltas(es []hermes.Event) []string {
	var out []string
	for _, e := range es {
		if d, ok := e.Body.(hermes.MessageDelta); ok {
			out = append(out, e.SessionID+":"+d.Text)
		}
	}
	return out
}

func TestTwoSubscriptionsRouted(t *testing.T) {
	_, a, ctx := startChats(t, chatScript(t, openS2(
		"in", chatEvent("s2", "e2", 1, "message.delta", `{"text":"two"}`),
		"in", chatEvent(homeSID, "e1", 1, "message.delta", `{"text":"home"}`),
		"in", chatEvent("s3", "e3", 1, "message.delta", `{"text":"three"}`),
		"in", homeDone(2),
	)...))
	open(t, ctx, a, "s2")
	got := collect(t, ctx, a, homeDoneSeen)
	if want := []string{"s2:two", ":home"}; !slices.Equal(deltas(got), want) {
		t.Errorf("deltas = %v, want %v", deltas(got), want)
	}
	var snaps []string
	for _, e := range got {
		if is[hermes.ResumeSnapshot](e) {
			snaps = append(snaps, e.SessionID)
		}
		if e.SessionID == "s2" && is[hermes.MessageDelta](e) && e.Cursor != "e2:1" {
			t.Errorf("s2 delta cursor = %q, want e2:1", e.Cursor)
		}
	}
	if want := []string{"", "s2"}; !slices.Equal(snaps, want) {
		t.Errorf("resume snapshots of %q, want %q", snaps, want)
	}
	if got := a.OpenChats(); !slices.Equal(got, []string{"s2"}) {
		t.Errorf("OpenChats = %v, want [s2]", got)
	}
}

func TestOpenChatBotChatIsNoOp(t *testing.T) {
	s, a, ctx := startChats(t, chatScript(t))
	open(t, ctx, a, "")
	open(t, ctx, a, homeSID)
	if got := a.OpenChats(); len(got) != 0 {
		t.Errorf("OpenChats = %v, want none", got)
	}
	if n := len(requests(s, "session.resume")); n != 1 {
		t.Errorf("session.resume sent %d times, want 1 (the Bot Chat's)", n)
	}
}

// reconnectScript is the second connection: the Bot Chat replays from
// (e1, 1) and resumes, then s2 replays from (e2, 2) and resumes with
// s2Resume (a result or error frame for request 6).
func reconnectScript(t *testing.T, s2Resume string) string {
	t.Helper()
	return synthRecording(t,
		"in", `{"jsonrpc":"2.0","method":"event","params":{"type":"gateway.ready","payload":{}}}`,
		"out", call(1, "client.capabilities"), "in", reply(1, `{}`),
		"out", call(2, "session.list"), "in", reply(2, `{"sessions":[{"id":"bc1","title":"Bot Chat"}]}`),
		"out", call(3, "session.events.since"), "in", reply(3, `{"events":[],"epoch":"e1","latest_seq":1}`),
		"out", call(4, "session.resume"), "in", reply(4, resumeOf(homeSID, "e1", 1, 1)),
		"out", call(5, "session.events.since"), "in", reply(5, `{"events":[],"epoch":"e2","latest_seq":2}`),
		"out", call(6, "session.resume"), "in", s2Resume,
	)
}

// firstConn opens s2 and streams a little of both chats.
func firstConn(t *testing.T) string {
	return chatScript(t, openS2(
		"in", chatEvent(homeSID, "e1", 1, "message.delta", `{"text":"home"}`),
		"in", chatEvent("s2", "e2", 1, "message.delta", `{"text":"two"}`),
		"in", chatEvent("s2", "e2", 2, "message.complete", `{"text":"two done"}`),
	)...)
}

func TestReconnectBotChatFirst(t *testing.T) {
	s, a, ctx := startChats(t, firstConn(t), reconnectScript(t, reply(6, resumeOf("s2", "e2", 2, 4))))
	open(t, ctx, a, "s2")
	collect(t, ctx, a, func(e hermes.Event) bool { return e.SessionID == "s2" && is[hermes.MessageComplete](e) })
	before := len(s.Requests())
	s.DropConnections()
	got := collect(t, ctx, a, func(e hermes.Event) bool { return e.SessionID == "s2" && is[hermes.ResumeSnapshot](e) })

	var order []string
	for _, f := range s.Requests()[before:] {
		if f.Method == "gateway.ping" {
			continue
		}
		p := paramsOf(t, f)
		step := f.Method
		if sid, ok := p["session_id"].(string); ok {
			step += " " + sid
		}
		if f.Method == "session.events.since" {
			step += fmt.Sprintf(" %v:%v", p["replay_epoch"], p["last_seen"])
		}
		order = append(order, step)
	}
	want := []string{
		"client.capabilities", "session.list",
		"session.events.since bc1 e1:1", "session.resume bc1",
		"session.events.since s2 e2:2", "session.resume s2",
	}
	if !slices.Equal(order, want) {
		t.Errorf("reconnect requests =\n %q\nwant\n %q", order, want)
	}
	if !slices.ContainsFunc(got, func(e hermes.Event) bool { return e.SessionID == "" && is[hermes.ResumeSnapshot](e) }) {
		t.Error("no Bot Chat resume snapshot before s2's")
	}
	if got := a.OpenChats(); !slices.Equal(got, []string{"s2"}) {
		t.Errorf("OpenChats = %v, want [s2]", got)
	}
}

func TestOpenChatResumeFailsIsolated(t *testing.T) {
	s, a, ctx := startChats(t, firstConn(t), reconnectScript(t, replyErr(6, 4001, "not_found")))
	open(t, ctx, a, "s2")
	collect(t, ctx, a, func(e hermes.Event) bool { return e.SessionID == "s2" && is[hermes.MessageComplete](e) })
	s.DropConnections()
	got := collect(t, ctx, a, func(e hermes.Event) bool { return is[hermes.ChatClosed](e) })
	closed := got[len(got)-1]
	if closed.SessionID != "s2" || closed.Body != (hermes.ChatClosed{Reason: "unreachable"}) {
		t.Errorf("closed = %+v, want s2 unreachable", closed)
	}
	if !slices.ContainsFunc(got, func(e hermes.Event) bool { return e.SessionID == "" && is[hermes.ResumeSnapshot](e) }) {
		t.Error("the Bot Chat was not resumed")
	}
	if got := a.OpenChats(); len(got) != 0 {
		t.Errorf("OpenChats = %v, want none", got)
	}
	if err := a.RoundTrip(ctx); err != nil {
		t.Errorf("the Bot Chat's connection isn't ready: %v", err)
	}
}

func TestWindowBridgeDroppedInOpenChat(t *testing.T) {
	s, a, ctx := startChats(t, chatScript(t, openS2(
		"in", srqFrame("srq-win000000001", "preview.read", `{"session_id":"s2"}`),
		"in", srqFrame("srq-win000000002", "preview.act", `{"session_id":"s2"}`),
		"in", homeDone(1),
	)...))
	open(t, ctx, a, "s2")
	got := collect(t, ctx, a, homeDoneSeen)
	for _, e := range got {
		if is[hermes.PromptOpened](e) {
			t.Errorf("window bridge request reported: %+v", e)
		}
	}
	if err := a.RoundTrip(ctx); err != nil {
		t.Fatal(err)
	}
	if r := s.Responses(); len(r) != 0 {
		t.Errorf("answered server requests: %v", r)
	}
}

func TestPromptOpenedCarriesSession(t *testing.T) {
	s, a, ctx := startChats(t, chatScript(t, append(openS2(
		"in", chatEvent("s2", "e2", 1, "approval.request", `{"prompt_id":"p9","command":"rm x","choices":["once","deny"],"execution_generation":4}`),
		"in", srqFrame("srq-clar00000001", "clarify", `{"session_id":"s2","questions":[{"qid":"q1","question":"Which?","choices":["a","b"]}]}`),
		"in", homeDone(1),
	), "out", call(5, "approval.respond"), "in", reply(5, `{"status":"resolved"}`))...))
	open(t, ctx, a, "s2")
	got := collect(t, ctx, a, homeDoneSeen)
	var opened []string
	for _, e := range got {
		if po, ok := e.Body.(hermes.PromptOpened); ok {
			opened = append(opened, e.SessionID+":"+po.Prompt.ID)
		}
	}
	if want := []string{"s2:p9", "s2:srq-clar00000001"}; !slices.Equal(opened, want) {
		t.Errorf("prompts opened = %v, want %v", opened, want)
	}
	res, err := a.Answer(ctx, "s2", hermes.Answer{PromptID: "p9", Kind: hermes.PromptApproval, Generation: 4, Choice: "once"})
	if err != nil || res != hermes.AnswerResolved {
		t.Fatalf("Answer = %v, %v", res, err)
	}
	r := requests(s, "approval.respond")
	if len(r) != 1 || paramsOf(t, r[0])["session_id"] != "s2" {
		t.Errorf("approval.respond = %v, want session_id s2", r)
	}
}

func TestSessionsChangedEvent(t *testing.T) {
	_, a, ctx := startChats(t, chatScript(t, "in", sessionsChanged, "in", homeDone(1)))
	got := collect(t, ctx, a, homeDoneSeen)
	n := 0
	for _, e := range got {
		if is[hermes.SessionsChanged](e) {
			n++
			if e.SessionID != "" || e.AgentID != "default" {
				t.Errorf("SessionsChanged event = %+v", e)
			}
		}
	}
	if n != 1 {
		t.Errorf("SessionsChanged %d times, want 1 (kinds %v)", n, kinds(got))
	}
}

func catalogRow(t *testing.T, a *hermes.Agent, ctx context.Context, sid string) hermes.SessionSummary {
	t.Helper()
	page, err := a.Sessions(ctx, hermes.SessionQuery{})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range page.Sessions {
		if s.ID == sid {
			return s
		}
	}
	t.Fatalf("%s not listed: %v", sid, ids(page))
	return hermes.SessionSummary{}
}

func TestSessionInfoRunning(t *testing.T) {
	s, a, ctx := startChats(t, chatScript(t, append(openS2(
		"in", chatEvent("s2", "e2", 1, "session.info", `{"pending":[{"admission_id":"a1","status":"started"}]}`),
		"in", homeDone(1),
	),
		"out", call(5, "gateway.ping"), "in", reply(5, `{"ok":true}`),
		"in", chatEvent("s2", "e2", 2, "session.info", `{"pending":[]}`),
		"in", homeDone(2),
	)...))
	open(t, ctx, a, "s2")
	collect(t, ctx, a, homeDoneSeen)
	if row := catalogRow(t, a, ctx, "s2"); !row.Open || !row.Running {
		t.Errorf("s2 while running = %+v, want Open and Running", row)
	}
	if row := catalogRow(t, a, ctx, "s3"); row.Open || row.Running {
		t.Errorf("s3 = %+v, want neither Open nor Running", row)
	}
	if err := a.ArchiveSession(ctx, "s2", true, "k1"); !errors.Is(err, hermes.ErrChatRunning) {
		t.Errorf("archive while running = %v, want ErrChatRunning", err)
	}
	if r := requests(s, "session.mutate"); len(r) != 0 {
		t.Errorf("session.mutate sent while running: %v", r)
	}
	if err := a.RoundTrip(ctx); err != nil {
		t.Fatal(err)
	}
	collect(t, ctx, a, homeDoneSeen)
	if row := catalogRow(t, a, ctx, "s2"); !row.Open || row.Running {
		t.Errorf("s2 after its turn = %+v, want Open, not Running", row)
	}
}

func TestRevisionFromResumeAndUpdated(t *testing.T) {
	s, a, ctx := startChats(t, chatScript(t, append(openS2(),
		"out", call(5, "session.resume"), "in", reply(5, resumeOf("s3", "e3", 0, 4)),
		"in", chatEvent("s3", "e3", 1, "session.updated", `{"revision":9,"archived":false}`),
		"in", homeDone(1),
	)...))
	open(t, ctx, a, "s2")
	open(t, ctx, a, "s3")
	collect(t, ctx, a, homeDoneSeen)
	if row := catalogRow(t, a, ctx, "s2"); row.Revision != 3 {
		t.Errorf("s2 revision = %d, want 3 (from its resume)", row.Revision)
	}
	for _, sid := range []string{"s2", "s3"} {
		if err := a.ArchiveSession(ctx, sid, true, "k-"+sid); err != nil {
			t.Fatalf("archive %s: %v", sid, err)
		}
	}
	var revs []any
	for _, f := range requests(s, "session.mutate") {
		revs = append(revs, paramsOf(t, f)["expected_revision"])
	}
	if want := []any{float64(3), float64(9)}; !slices.Equal(revs, want) {
		t.Errorf("first tries expect revisions %v, want %v", revs, want)
	}
	// Each chat was closed before its archive.
	var order []string
	for _, f := range s.Requests() {
		if f.Method == "session.detach" || f.Method == "session.mutate" {
			order = append(order, f.Method+" "+paramsOf(t, f)["session_id"].(string))
		}
	}
	if want := []string{"session.detach s2", "session.mutate s2", "session.detach s3", "session.mutate s3"}; !slices.Equal(order, want) {
		t.Errorf("order = %v, want %v", order, want)
	}
	if got := a.OpenChats(); len(got) != 0 {
		t.Errorf("OpenChats = %v, want none", got)
	}
}

func TestArchivedElsewhereClosesChat(t *testing.T) {
	s, a, ctx := startChats(t, chatScript(t, openS2(
		"in", chatEvent("s2", "e2", 1, "session.updated", `{"revision":5,"archived":true}`),
	)...))
	open(t, ctx, a, "s2")
	got := collect(t, ctx, a, func(e hermes.Event) bool { return is[hermes.ChatClosed](e) })
	if e := got[len(got)-1]; e.SessionID != "s2" || e.Body != (hermes.ChatClosed{Reason: "archived"}) {
		t.Errorf("closed = %+v, want s2 archived", e)
	}
	if got := a.OpenChats(); len(got) != 0 {
		t.Errorf("OpenChats = %v, want none", got)
	}
	if err := a.RoundTrip(ctx); err != nil {
		t.Fatal(err)
	}
	if r := requests(s, "session.detach"); len(r) != 1 || paramsOf(t, r[0])["session_id"] != "s2" {
		t.Errorf("session.detach = %v, want one for s2", r)
	}
}

func TestCloseChatDetaches(t *testing.T) {
	s, a, ctx := startChats(t, chatScript(t, append(openS2(),
		"out", call(5, "session.detach"), "in", reply(5, `{}`),
		"in", chatEvent("s2", "e2", 1, "message.delta", `{"text":"late"}`),
		"in", homeDone(1),
	)...))
	open(t, ctx, a, "s2")
	if err := a.CloseChat(ctx, "s2"); err != nil {
		t.Fatal(err)
	}
	r := requests(s, "session.detach")
	if len(r) != 1 {
		t.Fatalf("session.detach sent %d times, want 1", len(r))
	}
	if keys := paramKeys(t, r[0]); !slices.Equal(keys, []string{"session_id"}) || paramsOf(t, r[0])["session_id"] != "s2" {
		t.Errorf("session.detach params = %s, want only session_id s2", r[0].Params)
	}
	got := collect(t, ctx, a, homeDoneSeen)
	for _, e := range got {
		if e.SessionID == "s2" && !is[hermes.ResumeSnapshot](e) {
			t.Errorf("s2 event after close: %+v", e)
		}
	}
	if got := a.OpenChats(); len(got) != 0 {
		t.Errorf("OpenChats = %v, want none", got)
	}
	if _, err := a.Subagents(ctx, "s2"); !errors.Is(err, hermes.ErrChatNotOpen) {
		t.Errorf("Subagents of a closed chat = %v, want ErrChatNotOpen", err)
	}
	if _, err := a.Processes(ctx, "s2"); !errors.Is(err, hermes.ErrChatNotOpen) {
		t.Errorf("Processes of a closed chat = %v, want ErrChatNotOpen", err)
	}
	if r := append(requests(s, "subagent.list"), requests(s, "process.list")...); len(r) != 0 {
		t.Errorf("task polling of a closed chat sent %v", r)
	}
}

// The private second-session-turn recording: the probe resumed the Bot
// Chat, then a throwaway session on the same connection, and ran a turn
// there. Replayed with the throwaway open, its turn reaches Events tagged
// with its session id and the admission id prompt.submit returned.
func TestRecordedSecondSessionTurn(t *testing.T) {
	src := recDir + "second-session-turn.jsonl"
	// The catalog's calls are left out: the agent makes none of them here.
	keep := map[string]bool{"client.capabilities": true, "session.list": true, "session.resume": true, "prompt.submit": true}
	rec := subRecording(t, src, []int{1}, func(_ int, method string, _ json.RawMessage) bool { return keep[method] })

	// The throwaway is the session of the second resume.
	resumed := requestsIn(t, rec, "session.resume")
	if len(resumed) < 2 {
		t.Fatalf("recording resumes %v, want the Bot Chat and the throwaway", resumed)
	}
	throwaway := resumed[1]

	s := fakegw.New(rec)
	t.Cleanup(s.Close)
	a, ctx := startAgent(t, s)
	open(t, ctx, a, throwaway)
	res, err := a.Submit(ctx, throwaway, "ping", "client-2")
	if err != nil {
		t.Fatal(err)
	}
	got := collect(t, ctx, a, func(e hermes.Event) bool { return is[hermes.MessageComplete](e) })
	var delta, done bool
	for _, e := range got {
		switch e.Body.(type) {
		case hermes.MessageDelta:
			delta = true
		case hermes.MessageComplete:
			done = true
		default:
			continue
		}
		if e.SessionID != throwaway || e.AdmissionID != res.AdmissionID || e.Cursor == "" {
			t.Errorf("%s: session %q admission %q cursor %q, want %q, %q and a cursor",
				kind(e), e.SessionID, e.AdmissionID, e.Cursor, throwaway, res.AdmissionID)
		}
	}
	if !delta || !done {
		t.Errorf("turn events = %v, want a MessageDelta and a MessageComplete", kinds(got))
	}
}

// requestsIn lists the session_id params of the recorded requests of method
// in rec, in order.
func requestsIn(t *testing.T, rec, method string) []string {
	t.Helper()
	data, err := os.ReadFile(rec)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var l struct {
			Dir   string `json:"dir"`
			Frame struct {
				Method string `json:"method"`
				Params struct {
					SessionID string `json:"session_id"`
				} `json:"params"`
			} `json:"frame"`
		}
		if json.Unmarshal([]byte(line), &l) == nil && l.Dir == "out" && l.Frame.Method == method {
			out = append(out, l.Frame.Params.SessionID)
		}
	}
	return out
}

// pacedRecording writes a recording from (dir, t_ms, frame) triples, all on
// conn 1. With Server.Speed 1 the fake waits out the recorded gap between
// a request and the frames after it.
func pacedRecording(t *testing.T, triples ...any) string {
	t.Helper()
	var b strings.Builder
	for i := 0; i+2 < len(triples); i += 3 {
		fmt.Fprintf(&b, `{"dir":%q,"t_ms":%d,"conn":1,"frame":%s}`+"\n", triples[i], triples[i+1], triples[i+2])
	}
	p := t.TempDir() + "/paced.jsonl"
	if err := os.WriteFile(p, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// pacedHandshake opens the Bot Chat bc1 at once, then steps follow.
func pacedHandshake(t *testing.T, steps ...any) string {
	t.Helper()
	return pacedRecording(t, append([]any{
		"in", 0, `{"jsonrpc":"2.0","method":"event","params":{"type":"gateway.ready","payload":{}}}`,
		"out", 0, call(1, "client.capabilities"), "in", 0, reply(1, `{}`),
		"out", 0, call(2, "session.list"), "in", 0, reply(2, `{"sessions":[{"id":"bc1","title":"Bot Chat"}]}`),
		"out", 0, call(3, "session.resume"), "in", 0, reply(3, resumeOf(homeSID, "e1", 0, 1)),
	}, steps...)...)
}

func noChatEvents(t *testing.T, es []hermes.Event, sid string) {
	t.Helper()
	for _, e := range es {
		if e.SessionID == sid {
			t.Errorf("%s event after CloseChat: %s %+v", sid, kind(e), e.Body)
		}
	}
}

func detaches(t *testing.T, s *fakegw.Server, sid string) int {
	t.Helper()
	n := 0
	for _, f := range requests(s, "session.detach") {
		if paramsOf(t, f)["session_id"] == sid {
			n++
		}
	}
	return n
}

// An OpenChat whose caller gave up mid-resume still opens; a CloseChat
// then closes it: nothing of the chat is emitted, and it is detached once.
func TestCloseChatRacingCancelledOpen(t *testing.T) {
	s := fakegw.New(pacedHandshake(t,
		"out", 1000, call(4, "session.resume"),
		"in", 1400, reply(4, resumeOf("s2", "e2", 0, 3)),
		"in", 1400, chatEvent("s2", "e2", 1, "message.delta", `{"text":"late"}`),
		"in", 1400, homeDone(1),
	), chatAnswers(t))
	s.Speed = 1
	t.Cleanup(s.Close)
	a, ctx := startAgent(t, s)

	octx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	if err := a.OpenChat(octx, "s2"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("OpenChat = %v, want its deadline (the resume takes 400ms)", err)
	}
	if err := a.CloseChat(ctx, "s2"); err != nil {
		t.Fatal(err)
	}
	got := collect(t, ctx, a, homeDoneSeen)
	noChatEvents(t, got, "s2")
	if got := a.OpenChats(); len(got) != 0 {
		t.Errorf("OpenChats = %v, want none", got)
	}
	if n := detaches(t, s, "s2"); n != 1 {
		t.Errorf("s2 detached %d times, want 1", n)
	}
}

// A CloseChat while a gap fill pages events.since: the page's events and
// open requests are not delivered, nor is the live event that started it.
func TestCloseChatDuringGapFill(t *testing.T) {
	page := `{"epoch":"e2","latest_seq":5,"events":[` +
		`{"type":"message.delta","session_id":"s2","seq":2,"replay_epoch":"e2","payload":{"text":"two"}},` +
		`{"type":"message.delta","session_id":"s2","seq":3,"replay_epoch":"e2","payload":{"text":"three"}}],` +
		`"open_requests":[{"id":"srq-gap000000001","method":"clarify","params":{"session_id":"s2","questions":[{"qid":"q1","question":"Which?","choices":["a"]}]}}]}`
	s := fakegw.New(pacedHandshake(t,
		"out", 0, call(4, "session.resume"),
		"in", 0, reply(4, resumeOf("s2", "e2", 0, 3)),
		"in", 0, chatEvent("s2", "e2", 1, "message.delta", `{"text":"one"}`),
		"in", 0, chatEvent("s2", "e2", 5, "message.delta", `{"text":"five"}`),
		"out", 1000, call(5, "session.events.since"),
		"in", 1400, reply(5, page),
		"in", 1400, homeDone(1),
	), chatAnswers(t))
	s.Speed = 1
	t.Cleanup(s.Close)
	a, ctx := startAgent(t, s)
	open(t, ctx, a, "s2")
	collect(t, ctx, a, func(e hermes.Event) bool { return e.SessionID == "s2" && is[hermes.MessageDelta](e) })
	for len(requests(s, "session.events.since")) == 0 {
		if ctx.Err() != nil {
			t.Fatal("no gap fill")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := a.CloseChat(ctx, "s2"); err != nil {
		t.Fatal(err)
	}
	got := collect(t, ctx, a, homeDoneSeen)
	noChatEvents(t, got, "s2")
	if n := detaches(t, s, "s2"); n != 1 {
		t.Errorf("s2 detached %d times, want 1", n)
	}
}

// An open chat whose resume stalls on a reconnect neither fails nor holds
// up the Bot Chat: it is closed as unreachable after its own timeout.
func TestSlowOpenChatOnReconnect(t *testing.T) {
	second := pacedRecording(t,
		"in", 0, `{"jsonrpc":"2.0","method":"event","params":{"type":"gateway.ready","payload":{}}}`,
		"out", 0, call(1, "client.capabilities"), "in", 0, reply(1, `{}`),
		"out", 0, call(2, "session.list"), "in", 0, reply(2, `{"sessions":[{"id":"bc1","title":"Bot Chat"}]}`),
		"out", 0, call(3, "session.events.since"), "in", 0, reply(3, `{"events":[],"epoch":"e1","latest_seq":1}`),
		"out", 0, call(4, "session.resume"), "in", 0, reply(4, resumeOf(homeSID, "e1", 1, 1)),
		"out", 0, call(5, "session.events.since"), "in", 0, reply(5, `{"events":[],"epoch":"e2","latest_seq":2}`),
		"out", 0, call(6, "session.resume"), "in", 2000, reply(6, resumeOf("s2", "e2", 2, 4)),
	)
	s := fakegw.New(firstConn(t), second, chatAnswers(t))
	t.Cleanup(s.Close)
	a, ctx := startAgentWith(t, s, func(a *hermes.Agent) { a.SetOpenTimeout(200 * time.Millisecond) })
	open(t, ctx, a, "s2")
	collect(t, ctx, a, func(e hermes.Event) bool { return e.SessionID == "s2" && is[hermes.MessageComplete](e) })
	s.Speed = 1 // paces the second connection only
	s.DropConnections()
	got := collect(t, ctx, a, func(e hermes.Event) bool { return is[hermes.ChatClosed](e) })
	if e := got[len(got)-1]; e.SessionID != "s2" || e.Body != (hermes.ChatClosed{Reason: "unreachable"}) {
		t.Errorf("closed = %+v, want s2 unreachable", e)
	}
	if !slices.ContainsFunc(got, func(e hermes.Event) bool { return e.SessionID == "" && is[hermes.ResumeSnapshot](e) }) {
		t.Error("the Bot Chat was not resumed")
	}
	if n := len(requests(s, "client.capabilities")) - 1; n != 1 {
		t.Errorf("%d reconnects, want 1: the slow chat failed the Bot Chat's setup", n)
	}
	if got := a.OpenChats(); len(got) != 0 {
		t.Errorf("OpenChats = %v, want none", got)
	}
}

// A resume that times out is detached in the background: a detach Hermes
// never answers doesn't hold up the Bot Chat's events.
func TestStalledDetachDoesNotStopBotChat(t *testing.T) {
	s := fakegw.New(chatScript(t,
		"out", call(4, "session.resume"), // never answered
		"out", call(5, "session.detach"), // never answered either
		"in", homeDone(1),
	), chatAnswers(t))
	t.Cleanup(s.Close)
	a, ctx := startAgentWith(t, s, func(a *hermes.Agent) { a.SetOpenTimeout(200 * time.Millisecond) })
	if err := a.OpenChat(ctx, "s2"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("OpenChat = %v, want its timeout", err)
	}
	start := time.Now()
	collect(t, ctx, a, homeDoneSeen)
	if d := time.Since(start); d > time.Second {
		t.Errorf("the Bot Chat's event took %v behind a stalled detach", d)
	}
	if n := detaches(t, s, "s2"); n != 1 {
		t.Errorf("s2 detached %d times, want 1 (after its resume timed out)", n)
	}
}

// Two open chats whose resumes stall on a reconnect share one deadline:
// the Bot Chat's live events wait at most one open timeout, and both chats
// close as unreachable.
func TestStalledReopensDelayBotChatOnce(t *testing.T) {
	const timeout = 400 * time.Millisecond
	first := chatScript(t, append(openS2(),
		"out", call(5, "session.resume"), "in", reply(5, resumeOf("s3", "e3", 0, 4)),
		"in", homeDone(1),
	)...)
	second := synthRecording(t,
		"in", `{"jsonrpc":"2.0","method":"event","params":{"type":"gateway.ready","payload":{}}}`,
		"out", call(1, "client.capabilities"), "in", reply(1, `{}`),
		"out", call(2, "session.list"), "in", reply(2, `{"sessions":[{"id":"bc1","title":"Bot Chat"}]}`),
		"out", call(3, "session.events.since"), "in", reply(3, `{"events":[],"epoch":"e1","latest_seq":1}`),
		"out", call(4, "session.resume"), "in", reply(4, resumeOf(homeSID, "e1", 1, 1)),
		// s2 and s3 had no events: they resume without a replay.
		"out", call(5, "session.resume"), // s2: never answered
		"in", homeDone(2), // a Bot Chat event, live while s2 stalls
		"out", call(6, "session.resume"), // s3 (if it is tried): never answered
	)
	s := fakegw.New(first, second, chatAnswers(t))
	t.Cleanup(s.Close)
	a, ctx := startAgentWith(t, s, func(a *hermes.Agent) { a.SetOpenTimeout(timeout) })
	open(t, ctx, a, "s2")
	open(t, ctx, a, "s3")
	collect(t, ctx, a, homeDoneSeen)
	s.DropConnections()
	var resumedAt time.Time
	closed := map[string]bool{}
	collect(t, ctx, a, func(e hermes.Event) bool {
		switch {
		case e.SessionID == "" && is[hermes.ResumeSnapshot](e):
			resumedAt = time.Now()
		case e.SessionID == "" && is[hermes.MessageComplete](e):
			if d := time.Since(resumedAt); d > timeout*3/2 {
				t.Errorf("the Bot Chat's live event waited %v, want at most about %v", d, timeout)
			}
		case is[hermes.ChatClosed](e):
			if e.Body != (hermes.ChatClosed{Reason: "unreachable"}) {
				t.Errorf("closed %s: %+v", e.SessionID, e.Body)
			}
			closed[e.SessionID] = true
		}
		return closed["s2"] && closed["s3"] && !resumedAt.IsZero() && is[hermes.MessageComplete](e)
	})
	if got := a.OpenChats(); len(got) != 0 {
		t.Errorf("OpenChats = %v, want none", got)
	}
}

// A CloseChat whose ctx is already over while the stream is busy still
// gets its detach sent once the stream is free.
func TestCloseChatCancelledStillDetaches(t *testing.T) {
	s := fakegw.New(pacedHandshake(t,
		"out", 0, call(4, "session.resume"),
		"in", 0, reply(4, resumeOf("s2", "e2", 0, 3)),
		"out", 1000, call(5, "session.resume"),
		"in", 1400, reply(5, resumeOf("s3", "e3", 0, 4)),
	), chatAnswers(t))
	s.Speed = 1
	t.Cleanup(s.Close)
	a, ctx := startAgent(t, s)
	open(t, ctx, a, "s2")
	go a.OpenChat(ctx, "s3") // keeps the stream busy for 400ms
	for len(requests(s, "session.resume")) < 3 {
		if ctx.Err() != nil {
			t.Fatal("s3 never resumed")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := a.CloseChat(cctx, "s2"); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("CloseChat = %v", err)
	}
	for detaches(t, s, "s2") == 0 {
		if ctx.Err() != nil {
			t.Fatal("s2 was never detached")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := a.OpenChats(); slices.Contains(got, "s2") {
		t.Errorf("OpenChats = %v, want no s2", got)
	}
}
