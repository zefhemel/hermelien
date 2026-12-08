package translate

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"hermelien/internal/hermes"
	"hermelien/internal/protocol"

	"hermelien/internal/rectest"
)

var update = flag.Bool("update", false, "rewrite golden files")

const recDir = "../hermes/testdata/recordings/"

var fixedNow = time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)

func newTest() *Translator {
	t := New("default")
	t.now = func() time.Time { return fixedNow }
	return t
}

// recordedEvents turns a recording into the hermes.Events an Agent would
// deliver: session event notifications and session.events.since results,
// deduplicated by (replay_epoch, seq), in order. gateway.ready and global
// events without a session are left out, as the Agent leaves them out of a
// Bot Chat stream (global ones pass through but carry no cursor; the
// translator ignores them anyway, see TestTranslateUnknownEventIgnored).
// A batch "clarify" server request becomes a hermes.KindServerRequest event,
// as the Agent reports it.
func recordedEvents(t *testing.T, name string) []hermes.Event {
	t.Helper()
	rectest.Need(t, filepath.Join(recDir, name))
	f, err := os.Open(filepath.Join(recDir, name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	type params struct {
		Type        string          `json:"type"`
		SessionID   string          `json:"session_id"`
		Seq         int64           `json:"seq"`
		ReplayEpoch string          `json:"replay_epoch"`
		AdmissionID string          `json:"admission_id"`
		Generation  int64           `json:"execution_generation"`
		Payload     json.RawMessage `json:"payload"`
	}
	var out []hermes.Event
	seen := map[string]bool{}
	add := func(p params) {
		if p.SessionID == "" || p.Seq == 0 {
			return
		}
		cursor := fmt.Sprintf("%s:%d", p.ReplayEpoch, p.Seq)
		if seen[cursor] {
			return
		}
		seen[cursor] = true
		out = append(out, hermes.Event{AgentID: "default", Kind: p.Type, Cursor: cursor, AdmissionID: p.AdmissionID, Generation: p.Generation, Payload: p.Payload})
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		var rec struct {
			Dir   string `json:"dir"`
			Frame struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
				Result json.RawMessage `json:"result"`
			} `json:"frame"`
		}
		if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
			t.Fatal(err)
		}
		if rec.Dir != "in" {
			continue
		}
		if rec.Frame.Method == "event" {
			var p params
			if err := json.Unmarshal(rec.Frame.Params, &p); err != nil {
				t.Fatal(err)
			}
			add(p)
			continue
		}
		if rec.Frame.Method == "clarify" {
			out = append(out, recordedBatch(t, rec.Frame.ID, rec.Frame.Params))
			continue
		}
		var since struct {
			Events []params `json:"events"`
		}
		if json.Unmarshal(rec.Frame.Result, &since) == nil {
			for _, p := range since.Events {
				add(p)
			}
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if len(out) == 0 {
		t.Fatalf("%s: no events", name)
	}
	return out
}

// recordedBatch is a recorded batch clarify server request as the Agent
// reports it.
func recordedBatch(t *testing.T, rawID, params json.RawMessage) hermes.Event {
	t.Helper()
	var id string
	var pl struct {
		Questions []struct {
			QID         string   `json:"qid"`
			Question    string   `json:"question"`
			Choices     []string `json:"choices"`
			MultiSelect bool     `json:"multi_select"`
		} `json:"questions"`
	}
	if err := json.Unmarshal(rawID, &id); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(params, &pl); err != nil {
		t.Fatal(err)
	}
	req := hermes.OpenPrompt{ID: id, Kind: hermes.PromptClarifyBatch, Method: "clarify"}
	for _, q := range pl.Questions {
		req.Questions = append(req.Questions, hermes.BatchQuestion{QID: q.QID, Question: q.Question, Choices: q.Choices, MultiSelect: q.MultiSelect})
	}
	return hermes.Event{AgentID: "default", Kind: hermes.KindServerRequest, Request: req}
}

type goldenStep struct {
	Kind   string           `json:"kind"`
	Cursor string           `json:"cursor"`
	Events []protocol.Event `json:"events,omitempty"`
	Live   []protocol.Live  `json:"live,omitempty"`
}

func run(tr *Translator, evs []hermes.Event) (steps []goldenStep, events []protocol.Event, live []protocol.Live) {
	for _, e := range evs {
		es, ls := tr.Apply(e)
		events = append(events, es...)
		live = append(live, ls...)
		if len(es) > 0 || len(ls) > 0 {
			steps = append(steps, goldenStep{Kind: e.Kind, Cursor: e.Cursor, Events: es, Live: ls})
		}
	}
	return
}

func checkGolden(t *testing.T, name string, steps []goldenStep) {
	t.Helper()
	got, err := json.MarshalIndent(steps, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	path := filepath.Join("testdata", "golden", name)
	if *update {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run with -update to create)", err)
	}
	if !bytes.Equal(want, got) {
		t.Errorf("%s differs from golden; run go test ./internal/translate -update and review the diff\n got: %s", name, got)
	}
}

func messages(t *testing.T, events []protocol.Event) []protocol.Message {
	t.Helper()
	var out []protocol.Message
	for _, e := range events {
		if e.Type != protocol.TypeMessageUpserted {
			continue
		}
		v, err := e.Decode()
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, v.(protocol.Message))
	}
	return out
}

func statuses(t *testing.T, events []protocol.Event) []string {
	t.Helper()
	var out []string
	for _, e := range events {
		if e.Type != protocol.TypeAgentStatus {
			continue
		}
		v, err := e.Decode()
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, v.(protocol.Status).Status)
	}
	return out
}

// liveText applies live deltas the way the client does (by UTF-16 offset).
func liveText(t *testing.T, live []protocol.Live, id string) string {
	t.Helper()
	var cur []uint16
	for _, l := range live {
		if l.MessageID != id {
			t.Errorf("live delta for %q, want %q", l.MessageID, id)
			continue
		}
		if l.AgentID != "default" {
			t.Errorf("live delta agent %q", l.AgentID)
		}
		if l.Offset != len(cur) {
			t.Fatalf("live offset %d, want %d (contiguous)", l.Offset, len(cur))
		}
		cur = append(cur, utf16.Encode([]rune(l.Delta))...)
	}
	return string(utf16.Decode(cur))
}

// agentMessages is messages without the user's.
func agentMessages(t *testing.T, events []protocol.Event) []protocol.Message {
	t.Helper()
	var out []protocol.Message
	for _, m := range messages(t, events) {
		if m.Role == protocol.RoleAgent {
			out = append(out, m)
		}
	}
	return out
}

func checkTurn(t *testing.T, events []protocol.Event, live []protocol.Live, wantText string) {
	t.Helper()
	for _, e := range events {
		if e.Seq != 0 {
			t.Errorf("Seq = %d, want 0 (journal assigns it)", e.Seq)
		}
		if e.AgentID != "default" {
			t.Errorf("AgentID = %q", e.AgentID)
		}
	}
	// The prompt (pending in session.info) is the user's message, sent
	// once its turn starts; never shown as waiting (the session was idle).
	var users []string
	for _, m := range messages(t, events) {
		if m.Role == protocol.RoleUser {
			users = append(users, m.ID+" "+m.State)
		}
	}
	if len(users) != 1 || !strings.HasSuffix(users[0], " complete") {
		t.Errorf("user messages %q, want the prompt once, complete", users)
	}
	msgs := agentMessages(t, events)
	if len(msgs) != 2 {
		t.Fatalf("want 2 agent message.upserted (streaming, complete), got %d: %+v", len(msgs), msgs)
	}
	start, done := msgs[0], msgs[1]
	if start.State != protocol.StateStreaming || done.State != protocol.StateComplete {
		t.Errorf("states %q then %q", start.State, done.State)
	}
	if start.ID == "" || start.ID != done.ID {
		t.Errorf("ids %q then %q, want same", start.ID, done.ID)
	}
	if start.Role != protocol.RoleAgent || done.Role != protocol.RoleAgent {
		t.Errorf("roles %q, %q", start.Role, done.Role)
	}
	if !done.CreatedAt.Equal(start.CreatedAt) {
		t.Errorf("createdAt changed %v -> %v", start.CreatedAt, done.CreatedAt)
	}
	if !strings.Contains(done.Text, wantText) {
		t.Errorf("final text %q does not contain %q", done.Text, wantText)
	}
	if got := liveText(t, live, done.ID); got != done.Text {
		t.Errorf("live deltas concatenate to %q, final text %q", got, done.Text)
	}
	// Thinking…, then Hermes's thinking line(s), then Typing…, then idle.
	got := statuses(t, events)
	if n := len(got); n < 3 || got[0] != "Thinking…" || got[n-2] != "Typing…" || got[n-1] != "" {
		t.Errorf("status lines %q, want Thinking…, [thinking lines], Typing…, \"\"", got)
	}
	for _, s := range got[1:max(1, len(got)-2)] {
		if !strings.HasSuffix(s, "…") || strings.Contains(s, "...") {
			t.Errorf("thinking line %q", s)
		}
	}
}

func TestTranslateChatGolden(t *testing.T) {
	steps, events, live := run(newTest(), recordedEvents(t, "chat.jsonl"))
	checkTurn(t, events, live, "pong")
	checkGolden(t, "chat.json", steps)
}

func TestTranslateMarkdownGolden(t *testing.T) {
	steps, events, live := run(newTest(), recordedEvents(t, "markdown.jsonl"))
	checkTurn(t, events, live, "|")
	checkGolden(t, "markdown.json", steps)
}

func TestTranslateLongStream(t *testing.T) {
	_, events, live := run(newTest(), recordedEvents(t, "long.jsonl"))
	checkTurn(t, events, live, "otter")
	if len(live) < 1000 {
		t.Errorf("only %d live deltas", len(live))
	}
}

// Feeding the same events twice (a replay overlapping live delivery that
// slipped past the agent's cursor dedupe) changes nothing.
func TestTranslateDuplicateEventsAreIdempotent(t *testing.T) {
	evs := recordedEvents(t, "chat.jsonl")
	tr := newTest()
	_, first, firstLive := run(tr, evs)
	_, again, againLive := run(tr, evs)
	if len(again) != 0 || len(againLive) != 0 {
		t.Errorf("replayed turn produced %d events, %d live", len(again), len(againLive))
	}
	if len(first) == 0 || len(firstLive) == 0 {
		t.Fatal("first pass produced nothing")
	}
}

func TestTranslateUnknownEventIgnored(t *testing.T) {
	tr := newTest()
	for _, e := range []hermes.Event{
		{AgentID: "default", Kind: "something.new", Cursor: "e:1", Payload: json.RawMessage(`{"x":1}`)},
		{AgentID: "default", Kind: "sessions.changed", Payload: json.RawMessage(`{}`)},
		{AgentID: "default", Kind: "thinking.delta", Cursor: "e:2", Payload: json.RawMessage(`{"text":"(¬_¬) reasoning..."}`)},
		{AgentID: "default", Kind: hermes.KindResync},
		{AgentID: "default", Kind: "message.delta", Cursor: "e:3", Payload: json.RawMessage(`not json`)},
		{AgentID: "default", Kind: "message.complete", Cursor: "e:4", Payload: nil},
		{AgentID: "default", Kind: "session.info", Cursor: "e:5", Payload: json.RawMessage(`[]`)},
	} {
		evs, live := tr.Apply(e)
		if len(evs) != 0 || len(live) != 0 {
			t.Errorf("%s: got %v %v, want nothing", e.Kind, evs, live)
		}
	}
}

func delta(adm, text string, segment, offset int) hermes.Event {
	p, _ := json.Marshal(map[string]any{"text": text, "segment": segment, "offset": offset, "turn_id": "t"})
	return hermes.Event{AgentID: "default", Kind: "message.delta", AdmissionID: adm, Payload: p}
}

// A re-sent chunk (offset already applied within its segment) is dropped or
// trimmed; offsets count UTF-16 units, as Hermes and the client do.
func TestTranslateResentChunkIsTrimmed(t *testing.T) {
	tr := newTest()
	var live []protocol.Live
	for _, e := range []hermes.Event{
		{AgentID: "default", Kind: "message.start", AdmissionID: "A", Payload: json.RawMessage(`{}`)},
		delta("A", "héllo 🦦", 0, 0),
		delta("A", "🦦 there", 0, 6), // overlaps the otter (2 UTF-16 units)
		delta("A", " there", 0, 8),  // fully re-sent
		delta("A", "!", 0, 14),
	} {
		_, ls := tr.Apply(e)
		live = append(live, ls...)
	}
	if got := liveText(t, live, MessageIDForAdmission("A")); got != "héllo 🦦 there!" {
		t.Errorf("live text %q", got)
	}
}

// A new segment (text:null boundary, then segment 1) is separated by a blank
// line, and the complete payload's text is authoritative.
func TestTranslateSegmentsAndFailure(t *testing.T) {
	tr := newTest()
	var events []protocol.Event
	var live []protocol.Live
	for _, e := range []hermes.Event{
		delta("B", "Let me check.", 0, 0), // no message.start: joined mid-turn
		{AgentID: "default", Kind: "message.delta", AdmissionID: "B", Payload: json.RawMessage(`{"text":null,"segment":0}`)},
		delta("B", "Done", 1, 0),
		{AgentID: "default", Kind: "message.complete", AdmissionID: "B", Payload: json.RawMessage(
			`{"text":null,"error":"provider exploded: HTTP 500 /v1/responses","status":"error","outcome":"failed"}`)},
	} {
		es, ls := tr.Apply(e)
		events = append(events, es...)
		live = append(live, ls...)
	}
	if got := liveText(t, live, MessageIDForAdmission("B")); got != "Let me check.\n\nDone" {
		t.Errorf("live text %q", got)
	}
	msgs := messages(t, events)
	if len(msgs) != 2 {
		t.Fatalf("messages %+v", msgs)
	}
	last := msgs[len(msgs)-1]
	if last.State != protocol.StateFailed {
		t.Errorf("state %q, want failed", last.State)
	}
	if last.Text != "Let me check.\n\nDone" {
		t.Errorf("failed message text %q (must keep what streamed, never the raw error)", last.Text)
	}
	if got := statuses(t, events); strings.Join(got, "|") != "Typing…|" {
		t.Errorf("statuses %q", got)
	}
}

// A turn the session reports as no longer running and no longer pending, but
// that never completed (interrupted, crashed), is closed as failed.
func TestTranslateAbandonedTurnFails(t *testing.T) {
	tr := newTest()
	tr.Apply(hermes.Event{AgentID: "default", Kind: "message.start", AdmissionID: "C", Payload: json.RawMessage(`{}`)})
	// A partial session.info (no running/pending) says nothing.
	if evs, _ := tr.Apply(hermes.Event{AgentID: "default", Kind: "session.info", Payload: json.RawMessage(`{"title":"Bot Chat"}`)}); len(evs) != 0 {
		t.Errorf("partial session.info produced %v", evs)
	}
	// Still pending: not abandoned.
	if evs, _ := tr.Apply(hermes.Event{AgentID: "default", Kind: "session.info", Payload: json.RawMessage(
		`{"running":false,"pending":[{"admission_id":"C","status":"queued"}]}`)}); len(evs) != 0 {
		t.Errorf("pending turn closed: %v", evs)
	}
	evs, _ := tr.Apply(hermes.Event{AgentID: "default", Kind: "session.info", Payload: json.RawMessage(`{"running":false,"pending":[]}`)})
	msgs := messages(t, evs)
	if len(msgs) != 1 || msgs[0].State != protocol.StateFailed || msgs[0].ID != MessageIDForAdmission("C") {
		t.Fatalf("got %+v", msgs)
	}
	if got := statuses(t, evs); len(got) != 1 || got[0] != "" {
		t.Errorf("statuses %q", got)
	}
}

func TestFromHistory(t *testing.T) {
	ts := time.Date(2026, 12, 8, 8, 0, 0, 0, time.UTC)
	got := FromHistory("default", []hermes.RawMessage{
		{ID: "229", Role: "user", Text: "Reply with exactly: pong", CreatedAt: ts, SubmissionID: "c-1"},
		{ID: "230", Role: "assistant", Text: "pong", CreatedAt: ts.Add(time.Second)},
		{ID: "231", Role: "user", Text: "from the terminal", CreatedAt: ts.Add(2 * time.Second)},
		{ID: "232", Role: "tool", Text: "ignored", CreatedAt: ts},
	})
	want := []protocol.Message{
		{ID: "r:229", AgentID: "default", ClientID: "c-1", Role: protocol.RoleUser, Text: "Reply with exactly: pong", State: protocol.StateComplete, CreatedAt: ts},
		{ID: "r:230", AgentID: "default", Role: protocol.RoleAgent, Text: "pong", State: protocol.StateComplete, CreatedAt: ts.Add(time.Second)},
		{ID: "r:231", AgentID: "default", Role: protocol.RoleUser, Text: "from the terminal", State: protocol.StateComplete, CreatedAt: ts.Add(2 * time.Second)},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d messages: %+v", len(got), got)
	}
	for i := range want {
		if !reflect.DeepEqual(got[i], want[i]) {
			t.Errorf("[%d] got %+v\nwant %+v", i, got[i], want[i])
		}
	}
	if id, ok := HistoryRowID("r:229"); !ok || id != "229" {
		t.Errorf("HistoryRowID(r:229) = %q, %v", id, ok)
	}
	for _, id := range []string{UserMessageID("c-1"), MessageIDForAdmission("A"), "", "r:"} {
		if _, ok := HistoryRowID(id); ok {
			t.Errorf("HistoryRowID(%q) ok, want not a history row", id)
		}
	}
	if UserMessageID("c-1") == MessageIDForAdmission("c-1") {
		t.Error("user and agent message ids collide")
	}
}

// A prompt typed into the Bot Chat from another client (Hermes Desktop, the
// CLI) shows up as a user message: session.info lists it as pending, with its
// text and input id, before its reply starts: waiting while queued, sent once
// started, then never again. Automation turns (wake-ups) are not user
// messages.
func TestTranslateOtherClientsPromptBecomesUserMessage(t *testing.T) {
	tr := newTest()
	info := func(running bool, pending string) hermes.Event {
		return hermes.Event{AgentID: "default", Kind: "session.info", Payload: json.RawMessage(
			fmt.Sprintf(`{"running":%v,"pending":[%s]}`, running, pending))}
	}
	queued := `{"admission_id":"D","input_id":"desk-1","status":"queued","automation":false,"display_kind":null,"text":"What's the weather?"}`
	wake := `{"admission_id":"W","input_id":"wake-1","status":"queued","automation":true,"display_kind":"process_complete","text":"[process finished]"}`
	tr.Apply(info(true, runningRow))
	evs, _ := tr.Apply(info(true, runningRow+","+queued+","+wake))
	msgs := messages(t, evs)
	if len(msgs) != 1 {
		t.Fatalf("messages %+v", msgs)
	}
	m := msgs[0]
	if m.ID != UserMessageID("desk-1") || m.ClientID != "desk-1" || m.Role != protocol.RoleUser ||
		m.Text != "What's the weather?" || m.State != protocol.StateQueued || !m.CreatedAt.Equal(fixedNow) {
		t.Fatalf("user message %+v", m)
	}
	// Listed as started: it is sent.
	started := strings.Replace(queued, `"queued"`, `"started"`, 1)
	evs, _ = tr.Apply(info(true, started))
	if msgs := messages(t, evs); len(msgs) != 1 || msgs[0].State != protocol.StateComplete {
		t.Errorf("started produced %+v", msgs)
	}
	// Listed again: nothing new.
	if evs, _ := tr.Apply(info(true, started)); len(messages(t, evs)) != 0 {
		t.Errorf("repeat produced %v", evs)
	}
}

// After a gap (events missed), the server settles turns that are still open
// from the transcript: a completed one gets its final text, one the session
// no longer runs fails.
func TestTranslateSettleAndAbandonOpenTurns(t *testing.T) {
	tr := newTest()
	tr.Apply(hermes.Event{AgentID: "default", Kind: "message.start", AdmissionID: "E", Payload: json.RawMessage(`{}`)})
	tr.Apply(delta("E", "Half a rep", 0, 0))
	tr.Apply(hermes.Event{AgentID: "default", Kind: "message.start", AdmissionID: "F", Payload: json.RawMessage(`{}`)})
	open := tr.OpenTurns()
	if len(open) != 2 || open[0].AdmissionID != "E" || open[0].Text != "Half a rep" || !open[0].CreatedAt.Equal(fixedNow) {
		t.Fatalf("open turns %+v", open)
	}
	evs := tr.Settle("E", "Half a reply, then the rest.")
	msgs := messages(t, evs)
	if len(msgs) != 1 || msgs[0].ID != MessageIDForAdmission("E") || msgs[0].State != protocol.StateComplete || msgs[0].Text != "Half a reply, then the rest." {
		t.Fatalf("settled %+v", msgs)
	}
	evs = tr.Abandon("F")
	msgs = messages(t, evs)
	if len(msgs) != 1 || msgs[0].State != protocol.StateFailed {
		t.Fatalf("abandoned %+v", msgs)
	}
	if got := statuses(t, evs); len(got) != 1 || got[0] != "" {
		t.Errorf("statuses %q, want idle once no turn is open", got)
	}
	if len(tr.OpenTurns()) != 0 || len(tr.Settle("E", "x")) != 0 || len(tr.Abandon("nope")) != 0 {
		t.Error("settling a closed or unknown turn did something")
	}
	// A late event of a settled turn changes nothing.
	if evs, live := tr.Apply(delta("E", "more", 0, 10)); len(evs) != 0 || len(live) != 0 {
		t.Errorf("late delta: %v %v", evs, live)
	}
}

// Waiting messages (Hermes's prompt queue). Rows as session.info lists them.

func pendingInfo(running bool, rows ...string) hermes.Event {
	return hermes.Event{AgentID: "default", Kind: "session.info", Payload: json.RawMessage(
		fmt.Sprintf(`{"running":%v,"pending":[%s]}`, running, strings.Join(rows, ",")))}
}

func pendingRow(adm, input, status string, steering bool, controls, text string) string {
	return fmt.Sprintf(`{"admission_id":%q,"input_id":%q,"status":%q,"steering":%v,"controls":[%s],"automation":false,"display_kind":null,"text":%q}`,
		adm, input, status, steering, controls, text)
}

const runningRow = `{"admission_id":"R","input_id":"run-1","status":"started","steering":false,"controls":[],"automation":false,"display_kind":null,"text":"Run sleep 20"}`

// userState returns the single user message among events, failing otherwise.
func oneUserMessage(t *testing.T, events []protocol.Event) protocol.Message {
	t.Helper()
	var out []protocol.Message
	for _, m := range messages(t, events) {
		if m.Role == protocol.RoleUser {
			out = append(out, m)
		}
	}
	if len(out) != 1 {
		t.Fatalf("want one user message, got %+v", out)
	}
	return out[0]
}

func TestPendingQueuedIsWaitingMessage(t *testing.T) {
	tr := newTest()
	tr.Apply(pendingInfo(true, runningRow))
	info := pendingInfo(true, runningRow, pendingRow("X1", "x", "queued", false, `"steer","replace"`, "Actually, April"))
	evs, _ := tr.Apply(info)
	m := oneUserMessage(t, evs)
	if m.ID != UserMessageID("x") || m.ClientID != "x" || m.State != protocol.StateQueued || !m.CanSteer ||
		m.Text != "Actually, April" || !m.CreatedAt.Equal(fixedNow) {
		t.Fatalf("waiting message %+v", m)
	}
	if got := tr.AdmissionFor(UserMessageID("x")); got != "X1" {
		t.Errorf("AdmissionFor = %q, want X1", got)
	}
	if got := tr.AdmissionFor(UserMessageID("nope")); got != "" {
		t.Errorf("AdmissionFor unknown = %q", got)
	}
	if evs, _ := tr.Apply(info); len(evs) != 0 {
		t.Errorf("same list again produced %v", evs)
	}
	// Without steer in its controls (e.g. an attachment), it cannot be steered.
	evs, _ = tr.Apply(pendingInfo(true, runningRow, pendingRow("X1", "x", "queued", false, `"replace"`, "Actually, April")))
	if m := oneUserMessage(t, evs); m.State != protocol.StateQueued || m.CanSteer {
		t.Errorf("without steer control %+v", m)
	}
}

// Hermes lists an idle send as queued for an instant before starting it: it
// is not shown as waiting, and its start makes it a bubble.
func TestIdleQueuedIsNotWaiting(t *testing.T) {
	tr := newTest()
	if evs, _ := tr.Apply(pendingInfo(false, pendingRow("X1", "x", "queued", false, `"steer"`, "hi"))); len(evs) != 0 {
		t.Fatalf("idle queued row produced %v", evs)
	}
	evs, _ := tr.Apply(hermes.Event{AgentID: "default", Kind: "message.start", AdmissionID: "X1", Payload: json.RawMessage(`{}`)})
	if m := oneUserMessage(t, evs); m.ID != UserMessageID("x") || m.State != protocol.StateComplete || m.Text != "hi" || m.CanSteer {
		t.Fatalf("started %+v", m)
	}
	if evs, _ := tr.Apply(pendingInfo(true, pendingRow("X1", "x", "started", false, ``, "hi"))); len(evs) != 0 {
		t.Errorf("started row produced %v", evs)
	}

	// Dropped from the list before its start was seen: Hermes took it. It
	// is sent (complete), never cancelled, which would undo a send a client
	// journaled as complete.
	tr = newTest()
	tr.Apply(pendingInfo(false, pendingRow("Y1", "y", "queued", false, `"steer"`, "bye")))
	evs, _ = tr.Apply(pendingInfo(false))
	if m := oneUserMessage(t, evs); m.State != protocol.StateComplete || m.Text != "bye" || !m.CreatedAt.Equal(fixedNow) {
		t.Errorf("idle row gone %+v", m)
	}

	// Another turn starts first: then it really waits.
	tr = newTest()
	tr.Apply(pendingInfo(false, pendingRow("Z1", "z", "queued", false, `"steer"`, "later")))
	tr.Apply(hermes.Event{AgentID: "default", Kind: "message.start", AdmissionID: "R", Payload: json.RawMessage(`{}`)})
	evs, _ = tr.Apply(pendingInfo(true, runningRow, pendingRow("Z1", "z", "queued", false, `"steer"`, "later")))
	var z []protocol.Message
	for _, m := range messages(t, evs) {
		if m.ID == UserMessageID("z") {
			z = append(z, m)
		}
	}
	if len(z) != 1 || z[0].State != protocol.StateQueued || !z[0].CanSteer {
		t.Errorf("waiting behind another turn %+v", z)
	}
	// Even listed as queued while idle, with a reply open it waits.
	tr = newTest()
	tr.Apply(hermes.Event{AgentID: "default", Kind: "message.start", AdmissionID: "R", Payload: json.RawMessage(`{}`)})
	evs, _ = tr.Apply(pendingInfo(false, pendingRow("Z1", "z", "queued", false, `"steer"`, "later")))
	if m := oneUserMessage(t, evs); m.State != protocol.StateQueued {
		t.Errorf("queued with a reply open %+v", m)
	}
}

func TestQueuedStartsAsBubble(t *testing.T) {
	tr := newTest()
	tr.Apply(pendingInfo(true, runningRow))
	tr.Apply(pendingInfo(true, runningRow, pendingRow("X1", "x", "queued", false, `"steer"`, "Actually, April")))
	// The running turn ends, then the queued admission starts (the order of
	// queue.jsonl).
	tr.Apply(hermes.Event{AgentID: "default", Kind: "message.complete", AdmissionID: "R", Payload: json.RawMessage(`{"text":"done","outcome":"completed"}`)})
	if evs, _ := tr.Apply(pendingInfo(false, pendingRow("X1", "x", "queued", false, `"steer"`, "Actually, April"))); len(evs) != 0 {
		t.Errorf("still queued produced %v", evs)
	}
	evs, _ := tr.Apply(hermes.Event{AgentID: "default", Kind: "message.start", AdmissionID: "X1", Payload: json.RawMessage(`{}`)})
	m := oneUserMessage(t, evs)
	if m.ID != UserMessageID("x") || m.State != protocol.StateComplete || m.CanSteer || !m.CreatedAt.Equal(fixedNow) {
		t.Fatalf("started message %+v", m)
	}
	if len(agentMessages(t, evs)) != 1 {
		t.Errorf("the reply did not open: %v", evs)
	}
	if evs, _ := tr.Apply(pendingInfo(true, pendingRow("X1", "x", "started", false, ``, "Actually, April"))); len(evs) != 0 {
		t.Errorf("started row again produced %v", evs)
	}
}

func TestSteeringAndBack(t *testing.T) {
	tr := newTest()
	queued := pendingRow("X1", "x", "queued", false, `"steer"`, "Actually, April")
	steering := pendingRow("X1", "x", "started", true, ``, "Actually, April")
	tr.Apply(pendingInfo(true, runningRow, queued))
	evs, _ := tr.Apply(pendingInfo(true, runningRow, steering))
	if m := oneUserMessage(t, evs); m.State != protocol.StateSteering || m.CanSteer {
		t.Fatalf("steering %+v", m)
	}
	// The turn never took it: back to the queue.
	evs, _ = tr.Apply(pendingInfo(true, runningRow, queued))
	if m := oneUserMessage(t, evs); m.State != protocol.StateQueued || !m.CanSteer {
		t.Fatalf("back %+v", m)
	}
}

func TestQueuedGoneWithoutStart(t *testing.T) {
	tr := newTest()
	tr.Apply(pendingInfo(true, runningRow,
		pendingRow("X1", "x", "queued", false, `"steer"`, "one"),
		pendingRow("Y1", "y", "queued", false, `"steer"`, "two")))
	// y is cancelled: it leaves the list; Hermes then completes its admission
	// as cancelled while the running turn goes on.
	evs, _ := tr.Apply(pendingInfo(true, runningRow, pendingRow("X1", "x", "queued", false, `"steer"`, "one")))
	if m := oneUserMessage(t, evs); m.ID != UserMessageID("y") || m.State != protocol.StateCancelled {
		t.Fatalf("cancelled %+v", m)
	}
	evs, _ = tr.Apply(hermes.Event{AgentID: "default", Kind: "message.complete", AdmissionID: "Y1",
		Payload: json.RawMessage(`{"admission_id":"Y1","text":"","content":"","outcome":"cancelled"}`)})
	if len(evs) != 0 {
		t.Errorf("cancelled admission's completion produced %v", evs)
	}
	// x is steered, then consumed: it leaves the list and becomes a bubble.
	tr.Apply(pendingInfo(true, runningRow, pendingRow("X1", "x", "started", true, ``, "one")))
	evs, _ = tr.Apply(pendingInfo(true, runningRow))
	if m := oneUserMessage(t, evs); m.ID != UserMessageID("x") || m.State != protocol.StateComplete {
		t.Fatalf("consumed steer %+v", m)
	}
	evs, _ = tr.Apply(hermes.Event{AgentID: "default", Kind: "message.complete", AdmissionID: "X1",
		Payload: json.RawMessage(`{"admission_id":"X1","text":"","content":"","outcome":"steered"}`)})
	if len(evs) != 0 {
		t.Errorf("steered admission's completion produced %v", evs)
	}
}

// A queue completion that arrives before the list drops the row settles it
// too; neither opens a reply nor ends the running one.
func TestQueueCompletionSettlesWaitingMessage(t *testing.T) {
	tr := newTest()
	tr.Apply(hermes.Event{AgentID: "default", Kind: "message.start", AdmissionID: "R", Payload: json.RawMessage(`{}`)})
	tr.Apply(pendingInfo(true, runningRow,
		pendingRow("X1", "x", "queued", false, `"steer"`, "one"),
		pendingRow("Y1", "y", "started", true, ``, "two")))
	evs, _ := tr.Apply(hermes.Event{AgentID: "default", Kind: "message.complete", AdmissionID: "X1",
		Payload: json.RawMessage(`{"admission_id":"X1","text":"","content":"","outcome":"cancelled"}`)})
	if m := oneUserMessage(t, evs); m.ID != UserMessageID("x") || m.State != protocol.StateCancelled {
		t.Fatalf("cancelled %+v", m)
	}
	if len(agentMessages(t, evs)) != 0 || len(statuses(t, evs)) != 0 {
		t.Errorf("cancel completion touched the reply: %v", evs)
	}
	evs, _ = tr.Apply(hermes.Event{AgentID: "default", Kind: "message.complete", AdmissionID: "Y1",
		Payload: json.RawMessage(`{"admission_id":"Y1","text":"","content":"","outcome":"steered"}`)})
	if m := oneUserMessage(t, evs); m.ID != UserMessageID("y") || m.State != protocol.StateComplete {
		t.Fatalf("steered %+v", m)
	}
	if len(agentMessages(t, evs)) != 0 || len(statuses(t, evs)) != 0 {
		t.Errorf("steer completion touched the reply: %v", evs)
	}
	if open := tr.OpenTurns(); len(open) != 1 || open[0].AdmissionID != "R" {
		t.Errorf("open turns %+v, want the running one", open)
	}
	// An unknown admission's queue completion: nothing at all.
	if evs, _ := tr.Apply(hermes.Event{AgentID: "default", Kind: "message.complete", AdmissionID: "Z1",
		Payload: json.RawMessage(`{"admission_id":"Z1","text":"","content":"","outcome":"cancelled"}`)}); len(evs) != 0 {
		t.Errorf("unknown queue completion produced %v", evs)
	}
}

func TestResumePendingRebuildsWaiting(t *testing.T) {
	// session.resume's pending rows, as Hermes sends them (same shape as
	// session.info's).
	raw := `[` + runningRow + `,
		{"admission_id":"X1","input_id":"x","text":"one","status":"queued","steering":false,"controls":["steer","replace"],"sequence":7,"outcome":null,"execution_generation":null,"authority_epoch":2,"ref":{},"client":{"kind":"desktop","name":"Hermes","version":"1"},"automation":false,"display_kind":null},
		{"admission_id":"Y1","input_id":"y","text":"two","status":"queued","steering":false,"controls":["replace"],"sequence":8,"outcome":null,"execution_generation":null,"authority_epoch":2,"ref":{},"client":{"kind":"webapp","name":"hermelien","version":"0.0.1"},"automation":false,"display_kind":null},
		{"admission_id":"W1","input_id":"w","text":"[process finished]","status":"queued","steering":false,"controls":[],"automation":true,"display_kind":"process_complete"}]`
	var pending []hermes.PendingAdmission
	if err := json.Unmarshal([]byte(raw), &pending); err != nil {
		t.Fatal(err)
	}
	want := hermes.PendingAdmission{AdmissionID: "X1", InputID: "x", Text: "one", Status: "queued", Controls: []string{"steer", "replace"}}
	if !reflect.DeepEqual(pending[1], want) || !pending[3].Automation || pending[3].DisplayKind != "process_complete" {
		t.Fatalf("decoded pending %+v", pending)
	}
	resume := hermes.Event{AgentID: "default", Kind: hermes.KindOpenPrompts, Running: true, Pending: pending}
	tr := newTest()
	evs, _ := tr.Apply(resume)
	var got []string
	for _, m := range messages(t, evs) {
		got = append(got, fmt.Sprintf("%s %s %v", m.ID, m.State, m.CanSteer))
	}
	if want := []string{"u:run-1 complete false", "u:x queued true", "u:y queued false"}; !reflect.DeepEqual(got, want) {
		t.Errorf("rebuilt %q, want %q", got, want)
	}
	if got := tr.AdmissionFor(UserMessageID("y")); got != "Y1" {
		t.Errorf("AdmissionFor = %q", got)
	}
	if evs, _ := tr.Apply(resume); len(evs) != 0 {
		t.Errorf("replayed resume produced %v", evs)
	}
	// A later resume without them: gone while we looked away. After a gap
	// we cannot tell whether they ran, so they show as sent.
	evs, _ = tr.Apply(hermes.Event{AgentID: "default", Kind: hermes.KindOpenPrompts, Gap: true})
	got = nil
	for _, m := range messages(t, evs) {
		got = append(got, fmt.Sprintf("%s %s", m.ID, m.State))
	}
	if want := []string{"u:x complete", "u:y complete"}; !reflect.DeepEqual(got, want) {
		t.Errorf("after the gap %q, want %q", got, want)
	}
}

// finalMessages is each message's last upsert, as "role text: state".
func finalMessages(t *testing.T, events []protocol.Event) []string {
	t.Helper()
	last := map[string]protocol.Message{}
	var order []string
	for _, m := range messages(t, events) {
		if _, ok := last[m.ID]; !ok {
			order = append(order, m.ID)
		}
		last[m.ID] = m
	}
	var out []string
	for _, id := range order {
		m := last[id]
		out = append(out, fmt.Sprintf("%s %q: %s", m.Role, m.Text, m.State))
	}
	return out
}

// queue.jsonl: a turn runs; "one" and "two" wait; "two" is cancelled; "one"
// runs after the turn.
func TestTranslateQueueGolden(t *testing.T) {
	steps, events, _ := run(newTest(), recordedEvents(t, "queue.jsonl"))
	want := []string{
		`user "Use the terminal tool to run exactly ` + "`sleep 20`" + `, then reply with exactly: done": complete`,
		`agent "done": complete`,
		`user "Reply with exactly: one": complete`,
		`user "Reply with exactly: two": cancelled`,
		`agent "one": complete`,
	}
	if got := finalMessages(t, events); !reflect.DeepEqual(got, want) {
		t.Errorf("messages\n got %q\nwant %q", got, want)
	}
	if got := statuses(t, events); got[len(got)-1] != StatusIdle {
		t.Errorf("statuses %q", got)
	}
	checkGolden(t, "queue.json", steps)
}

// queue-steer.jsonl: a turn runs; a waiting message is steered into it.
func TestTranslateQueueSteerGolden(t *testing.T) {
	steps, events, _ := run(newTest(), recordedEvents(t, "queue-steer.jsonl"))
	got := finalMessages(t, events)
	if len(got) != 3 || !strings.HasPrefix(got[0], "user ") || got[1] != `agent "done\nsteered": complete` ||
		!strings.HasPrefix(got[2], `user "When you reply`) || !strings.HasSuffix(got[2], ": complete") {
		t.Errorf("messages %q", got)
	}
	checkGolden(t, "queue-steer.json", steps)
}

// A waiting message that is sent takes that moment as its time: before the
// reply of the turn it starts, after the reply it steered.
func TestSentWaitingMessageTakesItsSendTime(t *testing.T) {
	tr := newTest()
	clock := fixedNow
	tr.now = func() time.Time { return clock }
	tr.Apply(hermes.Event{AgentID: "default", Kind: "message.start", AdmissionID: "R", Payload: json.RawMessage(`{}`)})
	tr.Apply(pendingInfo(true, runningRow,
		pendingRow("X1", "x", "queued", false, `"steer"`, "one"),
		pendingRow("Y1", "y", "queued", false, `"steer"`, "two")))

	// y is steered and consumed while R runs.
	clock = fixedNow.Add(10 * time.Second)
	tr.Apply(pendingInfo(true, runningRow, pendingRow("X1", "x", "queued", false, `"steer"`, "one"), pendingRow("Y1", "y", "started", true, ``, "two")))
	clock = fixedNow.Add(20 * time.Second)
	evs, _ := tr.Apply(pendingInfo(true, runningRow, pendingRow("X1", "x", "queued", false, `"steer"`, "one")))
	if m := oneUserMessage(t, evs); m.ID != UserMessageID("y") || m.State != protocol.StateComplete || !m.CreatedAt.Equal(clock) {
		t.Fatalf("consumed steer %+v, want complete at %v", m, clock)
	}

	// R ends; x starts later: it takes its start time, and its reply opens after it.
	tr.Apply(hermes.Event{AgentID: "default", Kind: "message.complete", AdmissionID: "R", Payload: json.RawMessage(`{"text":"done","outcome":"completed"}`)})
	clock = fixedNow.Add(30 * time.Second)
	evs, _ = tr.Apply(hermes.Event{AgentID: "default", Kind: "message.start", AdmissionID: "X1", Payload: json.RawMessage(`{}`)})
	m := oneUserMessage(t, evs)
	reply := agentMessages(t, evs)
	if m.State != protocol.StateComplete || !m.CreatedAt.Equal(clock) || len(reply) != 1 || reply[0].CreatedAt.Before(m.CreatedAt) {
		t.Fatalf("started %+v, reply %+v", m, reply)
	}
	// A cancel keeps the original time.
	tr2 := newTest()
	tr2.now = func() time.Time { return clock }
	clock = fixedNow
	tr2.Apply(pendingInfo(true, runningRow, pendingRow("Z1", "z", "queued", false, `"steer"`, "three")))
	clock = fixedNow.Add(time.Minute)
	evs, _ = tr2.Apply(pendingInfo(true, runningRow))
	if m := oneUserMessage(t, evs); m.State != protocol.StateCancelled || !m.CreatedAt.Equal(fixedNow) {
		t.Fatalf("cancelled %+v", m)
	}
}

// After a gap a waiting message that left the list is complete but keeps its
// time: when it ran is unknown, and the transcript's reply is earlier than
// the resume. It is not reported as sent.
func TestGapCompletedWaitingKeepsItsTime(t *testing.T) {
	tr := newTest()
	clock := fixedNow
	tr.now = func() time.Time { return clock }
	tr.Apply(pendingInfo(true, runningRow, pendingRow("X1", "x", "queued", false, `"steer"`, "one")))
	clock = fixedNow.Add(time.Hour)
	evs, _ := tr.Apply(hermes.Event{AgentID: "default", Kind: hermes.KindOpenPrompts, Gap: true})
	if m := oneUserMessage(t, evs); m.State != protocol.StateComplete || !m.CreatedAt.Equal(fixedNow) {
		t.Fatalf("after the gap %+v, want complete at %v", m, fixedNow)
	}
	if at, ok := tr.SentAt(UserMessageID("x")); ok {
		t.Errorf("gap completion reported as sent at %v", at)
	}
	// Listed as started after a gap: also not stamped.
	tr = newTest()
	clock = fixedNow
	tr.now = func() time.Time { return clock }
	tr.Apply(pendingInfo(true, runningRow, pendingRow("Y1", "y", "queued", false, `"steer"`, "two")))
	clock = fixedNow.Add(time.Hour)
	evs, _ = tr.Apply(hermes.Event{AgentID: "default", Kind: hermes.KindOpenPrompts, Gap: true, Running: true,
		Pending: []hermes.PendingAdmission{{AdmissionID: "Y1", InputID: "y", Status: "started", Text: "two"}}})
	if m := oneUserMessage(t, evs); m.State != protocol.StateComplete || !m.CreatedAt.Equal(fixedNow) {
		t.Fatalf("started after a gap %+v", m)
	}
}

// A waiting message Hermes next lists as started (no queue completion or
// message.start seen first) is sent then, as started would stamp it.
func TestListedStartedIsSentNow(t *testing.T) {
	tr := newTest()
	clock := fixedNow
	tr.now = func() time.Time { return clock }
	tr.Apply(pendingInfo(true, runningRow, pendingRow("X1", "x", "queued", false, `"steer"`, "one")))
	clock = fixedNow.Add(time.Minute)
	evs, _ := tr.Apply(pendingInfo(true, pendingRow("X1", "x", "started", false, ``, "one")))
	if m := oneUserMessage(t, evs); m.State != protocol.StateComplete || !m.CreatedAt.Equal(clock) {
		t.Fatalf("listed started %+v, want complete at %v", m, clock)
	}
	if at, ok := tr.SentAt(UserMessageID("x")); !ok || !at.Equal(clock) {
		t.Errorf("SentAt = %v, %v", at, ok)
	}
	// Its message.start then changes nothing, and the reply opens after it.
	clock = fixedNow.Add(2 * time.Minute)
	evs, _ = tr.Apply(hermes.Event{AgentID: "default", Kind: "message.start", AdmissionID: "X1", Payload: json.RawMessage(`{}`)})
	for _, m := range messages(t, evs) {
		if m.Role == protocol.RoleUser {
			t.Errorf("start upserted the user message again: %+v", m)
		}
	}
	// A consumed steer and a start are reported as sent too.
	tr.Apply(pendingInfo(true, runningRow, pendingRow("Z1", "z", "started", true, ``, "steer me")))
	clock = fixedNow.Add(3 * time.Minute)
	tr.Apply(pendingInfo(true, runningRow))
	if at, ok := tr.SentAt(UserMessageID("z")); !ok || !at.Equal(clock) {
		t.Errorf("steer SentAt = %v, %v", at, ok)
	}
}

// A running turn stopped before any of its events reached a fresh translator
// (restart mid-turn, then a stop): its cancelled completion ends the turn
// and the status goes idle. A waiting row's cancel still settles only it.
func TestCancelledCompletionOfUnseenTurnEndsIt(t *testing.T) {
	tr := newTest()
	tr.Apply(pendingInfo(true, runningRow))
	// Shown busy (as when a status was set before this translator's turn
	// tracking lost the turn).
	tr.status = StatusThinking
	evs, _ := tr.Apply(hermes.Event{AgentID: "default", Kind: "message.complete", AdmissionID: "R", Generation: 7,
		Payload: json.RawMessage(`{"text":"","outcome":"cancelled","status":"interrupted"}`)})
	if got := statuses(t, evs); len(got) == 0 || got[len(got)-1] != StatusIdle {
		t.Fatalf("statuses %q, want idle at the end (events %v)", got, evs)
	}
	if len(agentMessages(t, evs)) == 0 {
		t.Errorf("the stopped turn's reply was not closed: %v", evs)
	}
	if open := tr.OpenTurns(); len(open) != 0 {
		t.Errorf("open turns %+v", open)
	}

	// A queued row's cancel (no execution generation) while a turn runs:
	// only the row is settled, the turn goes on.
	tr = newTest()
	tr.Apply(hermes.Event{AgentID: "default", Kind: "message.start", AdmissionID: "R", Payload: json.RawMessage(`{}`)})
	tr.Apply(pendingInfo(true, runningRow, pendingRow("X1", "x", "queued", false, `"steer"`, "one")))
	evs, _ = tr.Apply(hermes.Event{AgentID: "default", Kind: "message.complete", AdmissionID: "X1",
		Payload: json.RawMessage(`{"admission_id":"X1","text":"","content":"","outcome":"cancelled"}`)})
	if m := oneUserMessage(t, evs); m.State != protocol.StateCancelled {
		t.Fatalf("cancelled row %+v", m)
	}
	if len(statuses(t, evs)) != 0 || len(agentMessages(t, evs)) != 0 {
		t.Errorf("a queued cancel touched the running turn: %v", evs)
	}
}
