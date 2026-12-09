package hermes_test

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"hermelien/internal/hermes"
	"hermelien/internal/hermes/fakegw"
)

// Synthetic catalog fixtures: invented sessions, shaped like Hermes's
// picker rows (unix-second floats, null previews).

// catalogHandshake opens the Bot Chat bc1; then come steps (out/in pairs,
// matched in order by method).
func catalogHandshake(t *testing.T, steps ...string) string {
	t.Helper()
	frames := []string{
		"in", `{"jsonrpc":"2.0","method":"event","params":{"type":"gateway.ready","payload":{}}}`,
		"out", `{"jsonrpc":"2.0","id":1,"method":"client.capabilities","params":{}}`,
		"in", `{"jsonrpc":"2.0","id":1,"result":{}}`,
		"out", `{"jsonrpc":"2.0","id":2,"method":"session.list","params":{"title":"Bot Chat","include_hidden":true}}`,
		"in", `{"jsonrpc":"2.0","id":2,"result":{"sessions":[{"id":"bc1","title":"Bot Chat"}]}}`,
		"out", `{"jsonrpc":"2.0","id":3,"method":"session.resume","params":{}}`,
		"in", `{"jsonrpc":"2.0","id":3,"result":{"session_id":"bc1","last_sequence":0,"replay_epoch":"e1"}}`,
	}
	return synthRecording(t, append(frames, steps...)...)
}

// catalogAnswers is a recording the agent never connects to: its answers
// are the gateway's fallback, picked by scope, query, session_id and cursor.
func catalogAnswers(t *testing.T) string {
	t.Helper()
	const (
		live = `{"scope":"live","sessions":[` +
			`{"id":"r1","session_id":"t1","title":"Trip planning","source":"desktop","started_at":100.5,"last_active_at":500.25,"message_count":4,"running":true,"preview":"Pack light","last_reply":null},` +
			`{"id":"h1","title":"Hidden helper","source":"gui","last_active_at":900,"hidden":true},` +
			`{"id":"bc1","title":"Bot Chat","source":"gui","last_active_at":950},` +
			`{"id":"x-trip-9","title":"Groceries","source":"tui","last_active_at":600,"running":false},` +
			`{"id":"g2","title":"Garden","source":"cli","last_active_at":650}]}`
		stored = `{"scope":"stored","next_cursor":"c1","sessions":[` +
			`{"id":"r2","session_id":"r2","resolved_id":"r2b","title":"Taxes","source":"telegram","last_active_at":700,"message_count":10,"running":true,"preview":null,"last_reply":"Filed."},` +
			`{"id":"r1","resolved_id":"t0","title":"Trip planning (old)","source":"desktop","last_active_at":400,"message_count":2},` +
			`{"id":"r3","title":"Old notes","source":"cli","started_at":150,"last_active_at":200}]}`
		page2 = `{"scope":"stored","next_cursor":null,"sessions":[{"id":"r4","title":"Ancient","source":"gui","last_active_at":50}]}`
		query = `{"scope":"stored","next_cursor":null,"sessions":[{"id":"r5","title":"Trip to Rome","source":"desktop","last_active_at":300}]}`
		find  = `{"scope":"stored","next_cursor":null,"sessions":[{"id":"zz8","title":"Near miss"},{"id":"zz","resolved_id":"zz9","title":"Closed chat"}]}`
		tr    = `{"reset":true,"next_cursor":null,"rows":[` +
			`{"row_id":1,"role":"user","text":"Where to?","timestamp":1000},` +
			`{"row_id":2,"role":"assistant","text":"Rome.","timestamp":1001}]}`
	)
	return synthRecording(t,
		"out", `{"jsonrpc":"2.0","id":1,"method":"session.list","params":{"scope":"live","picker":true,"limit":200}}`,
		"in", `{"jsonrpc":"2.0","id":1,"result":`+live+`}`,
		"out", `{"jsonrpc":"2.0","id":2,"method":"session.list","params":{"scope":"stored","picker":true,"limit":50}}`,
		"in", `{"jsonrpc":"2.0","id":2,"result":`+stored+`}`,
		"out", `{"jsonrpc":"2.0","id":3,"method":"session.list","params":{"scope":"stored","picker":true,"limit":50,"cursor":"c1"}}`,
		"in", `{"jsonrpc":"2.0","id":3,"result":`+page2+`}`,
		"out", `{"jsonrpc":"2.0","id":4,"method":"session.list","params":{"scope":"stored","picker":true,"limit":50,"query":"TRIP"}}`,
		"in", `{"jsonrpc":"2.0","id":4,"result":`+query+`}`,
		"out", `{"jsonrpc":"2.0","id":5,"method":"session.list","params":{"scope":"stored","picker":true,"limit":5,"query":"zz9"}}`,
		"in", `{"jsonrpc":"2.0","id":5,"result":`+find+`}`,
		"out", `{"jsonrpc":"2.0","id":6,"method":"session.transcript","params":{"session_id":"s9","order":"latest"}}`,
		"in", `{"jsonrpc":"2.0","id":6,"result":`+tr+`}`,
	)
}

func startCatalog(t *testing.T, steps ...string) (*fakegw.Server, *hermes.Agent) {
	t.Helper()
	s := fakegw.New(catalogHandshake(t, steps...), catalogAnswers(t))
	t.Cleanup(s.Close)
	a, _ := startAgent(t, s)
	return s, a
}

func unixAt(sec float64) time.Time {
	s := int64(sec)
	return time.Unix(s, int64((sec-float64(s))*1e9)).UTC()
}

func ids(page hermes.SessionPage) []string {
	var out []string
	for _, s := range page.Sessions {
		out = append(out, s.ID)
	}
	return out
}

func listParams(t *testing.T, s *fakegw.Server, scope string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, f := range requests(s, "session.list") {
		var p map[string]any
		if err := json.Unmarshal(f.Params, &p); err != nil {
			t.Fatal(err)
		}
		if p["scope"] == scope {
			out = append(out, p)
		}
	}
	return out
}

func TestSessionsMergeScopes(t *testing.T) {
	s, a := startCatalog(t)
	page, err := a.Sessions(t.Context(), hermes.SessionQuery{})
	if err != nil {
		t.Fatal(err)
	}
	// The Bot Chat on top, then newest first; the hidden row is left out,
	// and r1's two rows (live and stored, one lineage) are one.
	if got, want := ids(page), []string{"bc1", "r2b", "g2", "x-trip-9", "t1", "r3"}; !slices.Equal(got, want) {
		t.Fatalf("ids = %v, want %v", got, want)
	}
	if page.Next != "c1" {
		t.Errorf("Next = %q, want c1", page.Next)
	}
	home := page.Sessions[0]
	if !home.Home || !home.Open || home.Title != "Bot Chat" || home.Running || home.ReadOnly {
		t.Errorf("Bot Chat row = %+v", home)
	}
	taxes := page.Sessions[1]
	if taxes.Running {
		t.Error("a stored row's running counts: want running from live only")
	}
	if taxes.RootID != "r2" || taxes.Title != "Taxes" || taxes.LastReply != "Filed." || taxes.Messages != 10 || taxes.Home || taxes.Open {
		t.Errorf("stored row = %+v", taxes)
	}
	trip := page.Sessions[4]
	want := hermes.SessionSummary{
		ID: "t1", RootID: "r1", Title: "Trip planning", Preview: "Pack light", Source: "desktop",
		StartedAt: unixAt(100.5), LastActiveAt: unixAt(500.25), Messages: 4, Running: true,
	}
	if trip != want {
		t.Errorf("merged row = %+v\nwant %+v", trip, want)
	}

	live, stored := listParams(t, s, "live"), listParams(t, s, "stored")
	if len(live) != 1 || live[0]["picker"] != true || live[0]["limit"] != 200.0 {
		t.Errorf("live lists = %v", live)
	}
	if len(stored) != 1 || stored[0]["picker"] != true || stored[0]["limit"] != 50.0 {
		t.Errorf("stored lists = %v", stored)
	}
}

func TestSessionsPaging(t *testing.T) {
	s, a := startCatalog(t)
	page, err := a.Sessions(t.Context(), hermes.SessionQuery{Cursor: "c1"})
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(page); !slices.Equal(got, []string{"r4"}) {
		t.Fatalf("second page = %v, want [r4] (no Bot Chat, no live rows)", got)
	}
	if page.Next != "" {
		t.Errorf("Next = %q, want \"\" (next_cursor null)", page.Next)
	}
	if n := len(listParams(t, s, "live")); n != 0 {
		t.Errorf("a later page listed live %d times, want 0", n)
	}
	if st := listParams(t, s, "stored"); len(st) != 1 || st[0]["cursor"] != "c1" {
		t.Errorf("stored lists = %v", st)
	}
}

func TestSessionsQuery(t *testing.T) {
	s, a := startCatalog(t)
	page, err := a.Sessions(t.Context(), hermes.SessionQuery{Query: "TRIP"})
	if err != nil {
		t.Fatal(err)
	}
	// Live rows match by title or id, case-insensitive; stored rows are
	// Hermes's answer to the query. The Bot Chat doesn't match.
	if got, want := ids(page), []string{"x-trip-9", "t1", "r5"}; !slices.Equal(got, want) {
		t.Fatalf("ids = %v, want %v", got, want)
	}
	if st := listParams(t, s, "stored"); len(st) != 1 || st[0]["query"] != "TRIP" {
		t.Errorf("stored lists = %v", st)
	}
}

func TestSessionsReadOnly(t *testing.T) {
	_, a := startCatalog(t)
	page, err := a.Sessions(t.Context(), hermes.SessionQuery{})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range page.Sessions {
		if want := s.Source == "telegram"; s.ReadOnly != want {
			t.Errorf("%s (source %q) ReadOnly = %v, want %v", s.ID, s.Source, s.ReadOnly, want)
		}
	}
	for src, want := range map[string]bool{
		"desktop": true, "Desktop": true, "tui": true, "cli": true, "gui": true, "local": true,
		"telegram": false, "discord": false, "slack": false, "": false, // unknown: fail closed
	} {
		if got := hermes.IsLocalSource(src); got != want {
			t.Errorf("IsLocalSource(%q) = %v, want %v", src, got, want)
		}
	}
}

const (
	mutateOut       = `{"jsonrpc":"2.0","id":9,"method":"session.mutate","params":{}}`
	mutateConflict7 = `{"jsonrpc":"2.0","id":9,"error":{"code":4001,"message":"revision_conflict","data":{"reason":"revision_conflict","revision":7,"execution_generation":0}}}`
	mutateConflict8 = `{"jsonrpc":"2.0","id":9,"error":{"code":4001,"message":"revision_conflict","data":{"reason":"revision_conflict","revision":8,"execution_generation":0}}}`
	mutateOK        = `{"jsonrpc":"2.0","id":9,"result":{"archived":true,"operation":"archive","revision":8,"session_id":"r2"}}`
)

type mutateParams struct {
	SessionID        string `json:"session_id"`
	RequestID        string `json:"request_id"`
	ExpectedRevision *int64 `json:"expected_revision"`
	Operation        string `json:"operation"`
	Payload          struct {
		Archived *bool `json:"archived"`
	} `json:"payload"`
}

func mutates(t *testing.T, s *fakegw.Server) []mutateParams {
	t.Helper()
	var out []mutateParams
	for _, f := range requests(s, "session.mutate") {
		var p mutateParams
		if err := json.Unmarshal(f.Params, &p); err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
	}
	return out
}

func TestArchiveRevisionRetry(t *testing.T) {
	s, a := startCatalog(t, "out", mutateOut, "in", mutateConflict7, "out", mutateOut, "in", mutateOK)
	if err := a.ArchiveSession(t.Context(), "r2", true, "req-1"); err != nil {
		t.Fatalf("ArchiveSession: %v", err)
	}
	m := mutates(t, s)
	if len(m) != 2 {
		t.Fatalf("%d session.mutate calls, want 2", len(m))
	}
	for i, p := range m {
		if p.SessionID != "r2" || p.Operation != "archive" || p.Payload.Archived == nil || !*p.Payload.Archived || p.ExpectedRevision == nil || p.RequestID == "" {
			t.Errorf("mutate %d params = %+v", i, p)
		}
	}
	if *m[0].ExpectedRevision != 0 || m[0].RequestID != "req-1" {
		t.Errorf("first try: expected_revision %d, request_id %q; want 0, req-1", *m[0].ExpectedRevision, m[0].RequestID)
	}
	if *m[1].ExpectedRevision != 7 || m[1].RequestID == m[0].RequestID {
		t.Errorf("retry: expected_revision %d, request_id %q; want 7 and a new request id", *m[1].ExpectedRevision, m[1].RequestID)
	}
}

func TestArchiveSecondConflictIsAnError(t *testing.T) {
	s, a := startCatalog(t, "out", mutateOut, "in", mutateConflict7, "out", mutateOut, "in", mutateConflict8)
	err := a.ArchiveSession(t.Context(), "r2", false, "req-2")
	var rerr *hermes.RPCError
	if !errors.As(err, &rerr) || !rerr.HasReason("revision_conflict") {
		t.Fatalf("err = %v, want the second revision_conflict", err)
	}
	if m := mutates(t, s); len(m) != 2 {
		t.Fatalf("%d session.mutate calls, want 2 (no loop)", len(m))
	} else if *m[1].Payload.Archived {
		t.Errorf("unarchive sent archived = true")
	}
}

func TestArchiveRefusals(t *testing.T) {
	s, a := startCatalog(t)
	for _, sid := range []string{"", "bc1"} {
		if err := a.ArchiveSession(t.Context(), sid, true, "req"); !errors.Is(err, hermes.ErrHomeChat) {
			t.Errorf("ArchiveSession(%q) = %v, want ErrHomeChat", sid, err)
		}
	}
	if n := len(requests(s, "session.mutate")); n != 0 {
		t.Errorf("%d session.mutate calls for refused archives, want 0", n)
	}
}

func TestSessionTitleFindsStored(t *testing.T) {
	s, a := startCatalog(t,
		"out", `{"jsonrpc":"2.0","id":4,"method":"session.list","params":{}}`,
		"in", `{"jsonrpc":"2.0","id":4,"result":{"sessions":[{"id":"bc1","title":"Bot Chat"},{"id":"x1","title":"Trip planning"},{"id":"u1"}]}}`,
	)
	ctx := t.Context()
	if got, err := a.SessionTitle(ctx, "x1"); got != "Trip planning" || err != nil {
		t.Fatalf("SessionTitle(x1) = %q, %v", got, err)
	}
	if got, err := a.SessionTitle(ctx, "u1"); got != "" || err != nil {
		t.Fatalf("SessionTitle(u1) = %q, %v; want the live session's empty title", got, err)
	}
	if n := len(listParams(t, s, "stored")); n != 0 {
		t.Fatalf("an id the live list has (titled or not) looked in stored (%d lists)", n)
	}
	for range 2 {
		if got, err := a.SessionTitle(ctx, "zz9"); got != "Closed chat" || err != nil {
			t.Fatalf("SessionTitle(zz9) = %q, %v; want the stored row's title", got, err)
		}
	}
	st := listParams(t, s, "stored")
	if len(st) != 1 {
		t.Fatalf("%d stored lookups for two calls, want 1 (cached)", len(st))
	}
	if st[0]["query"] != "zz9" || st[0]["limit"] != 5.0 || st[0]["picker"] != true {
		t.Errorf("stored lookup params = %v", st[0])
	}
}

func TestSessionTranscriptFirstPageReset(t *testing.T) {
	s, a := startCatalog(t)
	msgs, err := a.SessionTranscript(t.Context(), "s9", "", 10)
	if err != nil {
		t.Fatalf("SessionTranscript: %v (a first page's reset is no reset)", err)
	}
	if len(msgs) != 2 || msgs[0].Text != "Where to?" || msgs[1].Text != "Rome." {
		t.Fatalf("messages = %+v", msgs)
	}
	tr := requests(s, "session.transcript")
	if len(tr) != 1 {
		t.Fatalf("%d transcript calls, want 1", len(tr))
	}
	var p map[string]any
	_ = json.Unmarshal(tr[0].Params, &p)
	if p["session_id"] != "s9" || p["cursor"] != nil {
		t.Errorf("transcript params = %v", p)
	}
}

func createParams(t *testing.T, s *fakegw.Server) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, f := range requests(s, "session.create") {
		var p map[string]any
		if err := json.Unmarshal(f.Params, &p); err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
	}
	return out
}

func TestCreateChat(t *testing.T) {
	s, a := startCatalog(t,
		"out", `{"jsonrpc":"2.0","id":9,"method":"session.create","params":{}}`,
		"in", `{"jsonrpc":"2.0","id":9,"result":{"session_id":"rt1","stored_session_id":"n1"}}`,
	)
	id, err := a.CreateChat(t.Context(), "req-1")
	if err != nil {
		t.Fatalf("CreateChat: %v", err)
	}
	if id != "n1" {
		t.Errorf("id = %q, want the stored id n1", id)
	}
	p := createParams(t, s)
	if len(p) != 1 {
		t.Fatalf("%d session.create calls, want 1", len(p))
	}
	want := map[string]any{"hidden": false, "follow_profile_config": true, "source": "gui", "request_id": "req-1"}
	for k, v := range want {
		if p[0][k] != v {
			t.Errorf("session.create %s = %v, want %v", k, p[0][k], v)
		}
	}
	if _, ok := p[0]["title"]; ok {
		t.Errorf("session.create sent a title (%v); Hermes titles it", p[0]["title"])
	}
}

func TestCreateChatMakesARequestID(t *testing.T) {
	s, a := startCatalog(t,
		"out", `{"jsonrpc":"2.0","id":9,"method":"session.create","params":{}}`,
		"in", `{"jsonrpc":"2.0","id":9,"result":{"session_id":"rt1"}}`,
	)
	id, err := a.CreateChat(t.Context(), "")
	if err != nil || id != "rt1" {
		t.Fatalf("CreateChat = %q, %v; want rt1 (the runtime id when no stored id)", id, err)
	}
	if p := createParams(t, s); len(p) != 1 || p[0]["request_id"] == "" || p[0]["request_id"] == nil {
		t.Errorf("session.create params = %v, want a request_id", p)
	}
}

func TestCreateChatFails(t *testing.T) {
	_, a := startCatalog(t,
		"out", `{"jsonrpc":"2.0","id":9,"method":"session.create","params":{}}`,
		"in", `{"jsonrpc":"2.0","id":9,"error":{"code":5000,"message":"boom"}}`,
	)
	if _, err := a.CreateChat(t.Context(), "req-2"); err == nil {
		t.Fatal("CreateChat succeeded on a gateway error")
	}
}
