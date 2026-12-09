package protocol_test

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"hermelien/internal/protocol"
)

type fixtures struct {
	Client []json.RawMessage `json:"client"`
	Server []json.RawMessage `json:"server"`
}

func loadFixtures(t *testing.T) fixtures {
	t.Helper()
	b, err := os.ReadFile("testdata/fixtures.json")
	if err != nil {
		t.Fatal(err)
	}
	var f fixtures
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

func jsonEqual(t *testing.T, want, got []byte) {
	t.Helper()
	var w, g any
	if err := json.Unmarshal(want, &w); err != nil {
		t.Fatalf("want: %v", err)
	}
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatalf("got: %v (%s)", err, got)
	}
	if !reflect.DeepEqual(w, g) {
		t.Errorf("round trip differs\nwant %s\n got %s", want, got)
	}
}

func TestProtocolFixturesRoundTrip(t *testing.T) {
	f := loadFixtures(t)
	seen := map[string]bool{}

	for _, raw := range f.Client {
		fr, err := protocol.DecodeClientFrame(raw)
		if err != nil {
			t.Fatalf("decode client frame %s: %v", raw, err)
		}
		out, err := json.Marshal(fr)
		if err != nil {
			t.Fatal(err)
		}
		jsonEqual(t, raw, out)
		seen[protocol.FrameType(fr)] = true
	}

	eventTypes := map[protocol.EventType]bool{}
	for _, raw := range f.Server {
		fr, err := protocol.DecodeServerFrame(raw)
		if err != nil {
			t.Fatalf("decode server frame %s: %v", raw, err)
		}
		out, err := json.Marshal(fr)
		if err != nil {
			t.Fatal(err)
		}
		jsonEqual(t, raw, out)
		seen[protocol.FrameType(fr)] = true
		if ev, ok := fr.(protocol.EventsFrame); ok {
			for _, e := range ev.Events {
				eventTypes[e.Type] = true
				if _, err := e.Decode(); err != nil {
					t.Errorf("event %d (%s): %v", e.Seq, e.Type, err)
				}
			}
		}
	}

	for _, ty := range []string{"hello", "send", "answer", "task", "queueAction", "ping", "visibility", "events", "snapshot", "live", "ack", "error", "pong"} {
		if !seen[ty] {
			t.Errorf("fixtures.json has no %q frame", ty)
		}
	}
	for _, ty := range []protocol.EventType{protocol.TypeAgentUpserted, protocol.TypeMessageUpserted, protocol.TypeAgentStatus, protocol.TypePromptUpserted, protocol.TypeTaskUpserted} {
		if !eventTypes[ty] {
			t.Errorf("fixtures.json has no %q event", ty)
		}
	}
}

func TestDecodeRejectsUnknownAndWrongDirection(t *testing.T) {
	for _, raw := range []string{`{"t":"nope"}`, `{"cursor":1}`, `{"t":"ack","clientId":"c","messageId":"m"}`, `[]`} {
		if _, err := protocol.DecodeClientFrame([]byte(raw)); err == nil {
			t.Errorf("DecodeClientFrame(%s): want error", raw)
		}
	}
	for _, raw := range []string{`{"t":"nope"}`, `{"t":"hello","cursor":1}`} {
		if _, err := protocol.DecodeServerFrame([]byte(raw)); err == nil {
			t.Errorf("DecodeServerFrame(%s): want error", raw)
		}
	}
}

// Empty slices must go out as [] (the TS parser requires arrays), and the
// frame tag is always written even though the Go structs carry no T field.
func TestEmptyFramesMarshalArrays(t *testing.T) {
	b, err := json.Marshal(protocol.EventsFrame{})
	if err != nil {
		t.Fatal(err)
	}
	jsonEqual(t, []byte(`{"t":"events","events":[],"cursor":0}`), b)

	b, err = json.Marshal(protocol.SnapshotFrame{})
	if err != nil {
		t.Fatal(err)
	}
	jsonEqual(t, []byte(`{"t":"snapshot","cursor":0,"agents":[],"messages":[],"prompts":[],"tasks":[]}`), b)
}

func TestEventConstructorsDecode(t *testing.T) {
	m := protocol.Message{
		ID: "a:x", AgentID: "default", Role: protocol.RoleAgent, Text: "hi",
		State: protocol.StateStreaming, CreatedAt: time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC),
	}
	e := protocol.MessageUpserted(m)
	if e.Type != protocol.TypeMessageUpserted || e.AgentID != "default" || e.Seq != 0 {
		t.Fatalf("bad envelope %+v", e)
	}
	if e.EntityID() != "a:x" {
		t.Errorf("EntityID = %q", e.EntityID())
	}
	v, err := e.Decode()
	if err != nil {
		t.Fatal(err)
	}
	if got := v.(protocol.Message); !reflect.DeepEqual(got, m) {
		t.Errorf("decoded %+v, want %+v", got, m)
	}

	s := protocol.AgentStatus("default", "Thinking…")
	v, err = s.Decode()
	if err != nil {
		t.Fatal(err)
	}
	if got := v.(protocol.Status); got.Status != "Thinking…" {
		t.Errorf("status %+v", got)
	}
	if s.EntityID() != "default" {
		t.Errorf("status EntityID = %q", s.EntityID())
	}

	a := protocol.AgentUpserted(protocol.Agent{ID: "default", Name: "default"})
	if a.EntityID() != "default" || a.AgentID != "default" {
		t.Errorf("agent event %+v", a)
	}
}

func TestPromptAndTaskEvents(t *testing.T) {
	exp := time.Date(2026, 12, 8, 9, 5, 0, 0, time.UTC)
	p := protocol.Prompt{
		ID: "p:1", AgentID: "default", Kind: protocol.PromptApproval, State: protocol.PromptOpen,
		CreatedAt: time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC), ExpiresAt: &exp,
		Title: "Hermes wants to delete a folder", Detail: "rm -rf /tmp/x", Cautious: true,
		Choices: []protocol.ApprovalChoice{protocol.ChoiceOnce, protocol.ChoiceDeny},
	}
	e := protocol.PromptUpserted(p)
	if e.Type != protocol.TypePromptUpserted || e.AgentID != "default" || e.EntityID() != "p:1" {
		t.Fatalf("bad prompt event %+v (entity %q)", e, e.EntityID())
	}
	v, err := e.Decode()
	if err != nil {
		t.Fatal(err)
	}
	if got := v.(protocol.Prompt); !reflect.DeepEqual(got, p) {
		t.Errorf("decoded %+v, want %+v", got, p)
	}

	tk := protocol.Task{
		ID: "t:1", AgentID: "default", Kind: protocol.TaskSubagent, State: protocol.TaskRunning,
		Title: "Research flights", StartedAt: time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC),
		Steps:    []protocol.Step{{ID: "s1", Tool: "web_search", State: protocol.StepRunning}},
		CanSteer: true, CanStop: true,
	}
	e = protocol.TaskUpserted(tk)
	if e.Type != protocol.TypeTaskUpserted || e.EntityID() != "t:1" {
		t.Fatalf("bad task event %+v (entity %q)", e, e.EntityID())
	}
	v, err = e.Decode()
	if err != nil {
		t.Fatal(err)
	}
	if got := v.(protocol.Task); !reflect.DeepEqual(got, tk) {
		t.Errorf("decoded %+v, want %+v", got, tk)
	}
}

func TestWaitingMessageStatesRoundTrip(t *testing.T) {
	for _, st := range []protocol.MessageState{protocol.StateQueued, protocol.StateSteering, protocol.StateCancelled} {
		m := protocol.Message{
			ID: "u:c", AgentID: "default", ClientID: "c", Role: protocol.RoleUser, Text: "later",
			State: st, CreatedAt: time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC), CanSteer: st == protocol.StateQueued,
		}
		v, err := protocol.MessageUpserted(m).Decode()
		if err != nil {
			t.Fatal(err)
		}
		if got := v.(protocol.Message); !reflect.DeepEqual(got, m) {
			t.Errorf("decoded %+v, want %+v", got, m)
		}
	}
	f := protocol.QueueActionFrame{ClientID: "c1", AgentID: "default", MessageID: "u:c", Action: protocol.QueueActionCancel}
	b, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	jsonEqual(t, []byte(`{"t":"queueAction","clientId":"c1","agentId":"default","messageId":"u:c","action":"cancel"}`), b)
	v, err := protocol.DecodeClientFrame(b)
	if err != nil || !reflect.DeepEqual(v, f) || protocol.FrameType(v) != "queueAction" {
		t.Errorf("decoded %+v (%v)", v, err)
	}
	for _, r := range []protocol.QueueResult{protocol.ResultDone, protocol.ResultStarted, protocol.ResultGone, protocol.ResultUnavailable} {
		b, _ := json.Marshal(protocol.AckFrame{ClientID: "c1", Result: string(r)})
		v, err := protocol.DecodeServerFrame(b)
		if err != nil || v.(protocol.AckFrame).Result != string(r) {
			t.Errorf("ack %s: %+v %v", r, v, err)
		}
	}
}

func TestInProcessEventsCarryTheirValue(t *testing.T) {
	m := protocol.Message{ID: "m:1", AgentID: "a", Role: protocol.RoleAgent, Text: "hi", State: protocol.StateComplete}
	e := protocol.MessageUpserted(m)
	wire, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	e.Data = json.RawMessage(`{corrupt`) // Decode and EntityID must not read it
	v, err := e.Decode()
	if err != nil || !reflect.DeepEqual(v, m) {
		t.Fatalf("Decode = %+v, %v; want %+v", v, err, m)
	}
	if e.EntityID() != "m:1" {
		t.Errorf("EntityID = %q", e.EntityID())
	}
	// The cached fields are not serialised.
	if strings.Contains(string(wire), "value") || strings.Contains(string(wire), "entityID") {
		t.Errorf("wire form leaks cache: %s", wire)
	}
	// An event read from JSON still decodes lazily.
	var back protocol.Event
	if err := json.Unmarshal(wire, &back); err != nil {
		t.Fatal(err)
	}
	v, err = back.Decode()
	if err != nil || !reflect.DeepEqual(v, m) || back.EntityID() != "m:1" {
		t.Errorf("lazy decode = %+v, %v, %q", v, err, back.EntityID())
	}
}

// The fixtures carry a scheduled report (kind and title) and a silent reply,
// and both decode as such.
func TestFixturesHaveReportAndSilentMessages(t *testing.T) {
	var report, silent bool
	for _, raw := range loadFixtures(t).Server {
		fr, err := protocol.DecodeServerFrame(raw)
		if err != nil {
			t.Fatal(err)
		}
		ev, ok := fr.(protocol.EventsFrame)
		if !ok {
			continue
		}
		for _, e := range ev.Events {
			v, err := e.Decode()
			if err != nil {
				t.Fatal(err)
			}
			m, ok := v.(protocol.Message)
			if !ok {
				continue
			}
			report = report || (m.Kind == protocol.KindReport && m.Title == "Morning digest")
			silent = silent || (m.State == protocol.StateSilent && m.Kind == "")
		}
	}
	if !report || !silent {
		t.Errorf("report %v, silent %v: fixtures.json lacks a scheduled report or a silent message", report, silent)
	}
}

func TestDecodeVisibilityFrame(t *testing.T) {
	f, err := protocol.DecodeClientFrame([]byte(`{"t":"visibility","visible":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if f != (protocol.VisibilityFrame{Visible: true}) {
		t.Fatalf("decoded %#v", f)
	}
	b, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	jsonEqual(t, []byte(`{"t":"visibility","visible":true}`), b)

	f, err = protocol.DecodeClientFrame([]byte(`{"t":"visibility"}`))
	if err != nil {
		t.Fatal(err)
	}
	if f != (protocol.VisibilityFrame{}) {
		t.Fatalf("decoded %#v, want Visible false", f)
	}
}

func TestChatKey(t *testing.T) {
	if got := protocol.ChatKey("a", ""); got != "a" {
		t.Errorf("ChatKey(a, \"\") = %q", got)
	}
	if got := protocol.ChatKey("a", "s"); got != "a/s" {
		t.Errorf("ChatKey(a, s) = %q", got)
	}
}

func TestChatFramesRoundTrip(t *testing.T) {
	client := []string{
		`{"t":"hello","cursor":3,"features":["chats"]}`,
		`{"t":"view","agentId":"default","sessionId":"s-1"}`,
		`{"t":"view","agentId":"default"}`,
		`{"t":"send","clientId":"c1","agentId":"default","sessionId":"s-1","text":"hi"}`,
		`{"t":"answer","clientId":"c2","promptId":"p","agentId":"default","sessionId":"s-1","choice":"once"}`,
		`{"t":"task","clientId":"c3","taskId":"t","agentId":"default","sessionId":"s-1","action":"stop"}`,
		`{"t":"queueAction","clientId":"c4","agentId":"default","sessionId":"s-1","messageId":"u:c","action":"cancel"}`,
	}
	for _, raw := range client {
		f, err := protocol.DecodeClientFrame([]byte(raw))
		if err != nil {
			t.Fatalf("decode %s: %v", raw, err)
		}
		b, err := json.Marshal(f)
		if err != nil {
			t.Fatal(err)
		}
		jsonEqual(t, []byte(raw), b)
	}
	server := []string{
		`{"t":"sessionsChanged","agentId":"default"}`,
		`{"t":"chatClosed","agentId":"default","sessionId":"s-1","reason":"limit"}`,
		`{"t":"chatClosed","agentId":"default","sessionId":"s-1","reason":"archived"}`,
		`{"t":"chatClosed","agentId":"default","sessionId":"s-1","reason":"unreachable"}`,
		`{"t":"live","agentId":"default","sessionId":"s-1","messageId":"a:1","offset":0,"delta":"x"}`,
	}
	for _, raw := range server {
		f, err := protocol.DecodeServerFrame([]byte(raw))
		if err != nil {
			t.Fatalf("decode %s: %v", raw, err)
		}
		b, err := json.Marshal(f)
		if err != nil {
			t.Fatal(err)
		}
		jsonEqual(t, []byte(raw), b)
	}
}

func TestSessionIDIsOmittedWhenEmpty(t *testing.T) {
	for _, v := range []any{
		protocol.Message{}, protocol.Prompt{}, protocol.Task{}, protocol.Status{},
		protocol.SendFrame{}, protocol.AnswerFrame{}, protocol.TaskActionFrame{}, protocol.QueueActionFrame{},
		protocol.ViewFrame{}, protocol.LiveFrame{},
	} {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "sessionId") {
			t.Errorf("%T marshals a sessionId: %s", v, b)
		}
	}
	b, _ := json.Marshal(protocol.Message{SessionID: "s"})
	if !strings.Contains(string(b), `"sessionId":"s"`) {
		t.Errorf("Message with SessionID: %s", b)
	}
	ev := protocol.AgentStatus("a", "x")
	v, _ := ev.Decode()
	if v != (protocol.Status{Status: "x"}) {
		t.Errorf("AgentStatus decodes to %#v", v)
	}
}

func TestSessionPageRoundTrip(t *testing.T) {
	next := "cur"
	in := protocol.SessionPage{
		Sessions: []protocol.SessionSummary{{
			ID: "s-1", Title: "Trip", Preview: "hello", Source: "desktop",
			LastActiveAt: time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC), Messages: 4,
			Running: true, Open: true,
		}},
		Next: &next,
	}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out protocol.SessionPage
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(in, out) {
		t.Errorf("round trip: %#v != %#v", in, out)
	}
	if !strings.Contains(string(b), `"lastActiveAt":"2026-12-09T10:00:00Z"`) {
		t.Errorf("lastActiveAt not RFC 3339: %s", b)
	}
}

func TestSessionAwareFixtures(t *testing.T) {
	var view, closed, changed, sess bool
	f := loadFixtures(t)
	for _, raw := range f.Client {
		fr, _ := protocol.DecodeClientFrame(raw)
		if v, ok := fr.(protocol.ViewFrame); ok {
			view = true
			sess = sess || v.SessionID != ""
		}
	}
	for _, raw := range f.Server {
		fr, _ := protocol.DecodeServerFrame(raw)
		switch fr.(type) {
		case protocol.ChatClosedFrame:
			closed = true
		case protocol.SessionsChangedFrame:
			changed = true
		}
	}
	if !view || !closed || !changed || !sess {
		t.Errorf("fixtures lack view %v, chatClosed %v, sessionsChanged %v, a sessionId %v", view, closed, changed, sess)
	}
}

// A non-home chat's entities are keyed by sessionId + "\x00" + id (so the
// same id in two chats never supersedes), its status by its chat key; the
// Bot Chat's keys are unchanged. Events read back from JSON key the same.
func TestEntityKeyPerChat(t *testing.T) {
	at := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		ev       protocol.Event
		key, sid string
	}{
		{protocol.MessageUpserted(protocol.Message{ID: "m", AgentID: "a", CreatedAt: at}), "m", ""},
		{protocol.MessageUpserted(protocol.Message{ID: "m", AgentID: "a", SessionID: "s2", CreatedAt: at}), "s2\x00m", "s2"},
		{protocol.PromptUpserted(protocol.Prompt{ID: "p", AgentID: "a", SessionID: "s2"}), "s2\x00p", "s2"},
		{protocol.TaskUpserted(protocol.Task{ID: "t", AgentID: "a", SessionID: "s3"}), "s3\x00t", "s3"},
		{protocol.AgentStatus("a", "x"), "a", ""},
		{protocol.ChatStatus("a", "s2", "x"), "a/s2", "s2"},
		{protocol.AgentUpserted(protocol.Agent{ID: "a"}), "a", ""},
	}
	for _, c := range cases {
		if got := c.ev.EntityID(); got != c.key {
			t.Errorf("%s EntityID = %q, want %q", c.ev.Type, got, c.key)
		}
		if got := c.ev.SessionID(); got != c.sid {
			t.Errorf("%s SessionID = %q, want %q", c.ev.Type, got, c.sid)
		}
		b, _ := json.Marshal(c.ev)
		var back protocol.Event
		if err := json.Unmarshal(b, &back); err != nil {
			t.Fatal(err)
		}
		if got := back.EntityID(); got != c.key {
			t.Errorf("%s from JSON EntityID = %q, want %q", c.ev.Type, got, c.key)
		}
		if got := back.SessionID(); got != c.sid {
			t.Errorf("%s from JSON SessionID = %q, want %q", c.ev.Type, got, c.sid)
		}
	}
}

// The sessions endpoint's answer (fixtures.json "rest.sessionPage") round
// trips.
func TestSessionPageFixture(t *testing.T) {
	b, err := os.ReadFile("testdata/fixtures.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Rest struct {
			SessionPage json.RawMessage `json:"sessionPage"`
		} `json:"rest"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	if len(f.Rest.SessionPage) == 0 {
		t.Fatal("fixtures.json has no rest.sessionPage")
	}
	var page protocol.SessionPage
	if err := json.Unmarshal(f.Rest.SessionPage, &page); err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(page)
	jsonEqual(t, f.Rest.SessionPage, out)
}
