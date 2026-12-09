package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"hermelien/internal/auth"
	"hermelien/internal/hermes"
	"hermelien/internal/protocol"
)

func postJSON(t *testing.T, url, body string) int {
	t.Helper()
	res, err := http.Post(url, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	return res.StatusCode
}

// The list is Hermes's catalog as protocol.SessionPage: the preview falls
// back to the last reply, and Open and Running follow the server's open
// chats.
func TestSessionsEndpoint(t *testing.T) {
	e := stubChatEnv(t)
	at := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	e.port.chats.page = hermes.SessionPage{Next: "c2", Sessions: []hermes.SessionSummary{
		{ID: "stub", Title: "Bot Chat", Home: true, Open: true},
		{ID: "s2", Title: "Trip", LastReply: "Direct flights", Source: "desktop", LastActiveAt: at, Messages: 4},
		{ID: "s3", Title: "Other", Preview: "hello", LastReply: "bye", Source: "desktop", Open: true},
		{ID: "tg", Title: "Groceries", Source: "telegram", ReadOnly: true},
	}}
	c := e.chatClient()
	c.view("s2")
	e.opened("s2")
	e.feed("s2", hev("message.start", "B1", 1, `{}`)) // s2 is working
	e.flush()

	res, err := http.Get(e.hs.URL + "/api/agents/default/sessions?q=tri&cursor=c1&limit=10")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
	var page protocol.SessionPage
	if err := json.NewDecoder(res.Body).Decode(&page); err != nil {
		t.Fatal(err)
	}
	if page.Next == nil || *page.Next != "c2" || len(page.Sessions) != 4 {
		t.Fatalf("page %+v", page)
	}
	home, s2, s3, tg := page.Sessions[0], page.Sessions[1], page.Sessions[2], page.Sessions[3]
	if !home.Home || !home.Open || home.ReadOnly {
		t.Errorf("home %+v", home)
	}
	if s2.Preview != "Direct flights" || !s2.Open || !s2.Running || s2.Home || !s2.LastActiveAt.Equal(at) || s2.Messages != 4 {
		t.Errorf("s2 %+v", s2)
	}
	if s3.Preview != "hello" || s3.Open || s3.Running {
		t.Errorf("s3 (Hermes says open, the server doesn't hold it) %+v", s3)
	}
	if !tg.ReadOnly || tg.Source != "telegram" {
		t.Errorf("tg %+v", tg)
	}
	e.port.chats.mu.Lock()
	sawQuery := false
	for _, l := range e.port.chats.log {
		sawQuery = sawQuery || l == "sessions tri"
	}
	e.port.chats.mu.Unlock()
	if !sawQuery {
		t.Error("query not passed on")
	}

	// Unknown agent, Hermes down.
	if res, _ := http.Get(e.hs.URL + "/api/agents/nope/sessions"); res.StatusCode != 404 {
		t.Errorf("unknown agent: %d", res.StatusCode)
	}
	e.port.chats.mu.Lock()
	e.port.chats.pageErr = hermes.ErrNotConnected
	e.port.chats.mu.Unlock()
	if res, _ := http.Get(e.hs.URL + "/api/agents/default/sessions"); res.StatusCode != 502 {
		t.Errorf("hermes down: %d", res.StatusCode)
	}
}

func TestArchiveEndpoint(t *testing.T) {
	e := stubChatEnv(t)
	url := func(agent, sid string) string {
		return fmt.Sprintf("%s/api/agents/%s/sessions/%s/archive", e.hs.URL, agent, sid)
	}
	body := `{"archived":true,"requestId":"r1"}`
	for _, tc := range []struct {
		name, agent, sid, body string
		err                    error
		want                   int
	}{
		{"unknown agent", "nope", "s2", body, nil, 404},
		{"bad body", "default", "s2", `{}`, nil, 400},
		{"Bot Chat by id", "default", "stub", body, nil, 409},
		{"Bot Chat refused by Hermes", "default", "s2", body, hermes.ErrHomeChat, 409},
		{"running", "default", "s2", body, hermes.ErrChatRunning, 409},
		{"unreachable", "default", "s2", body, fmt.Errorf("hermes archive: %w", hermes.ErrNotConnected), 502},
		{"done", "default", "s2", body, nil, 204},
	} {
		e.port.chats.mu.Lock()
		e.port.chats.archiveErr = tc.err
		e.port.chats.mu.Unlock()
		if got := postJSON(t, url(tc.agent, tc.sid), tc.body); got != tc.want {
			t.Errorf("%s: %d, want %d", tc.name, got, tc.want)
		}
	}

	// An open chat whose turn runs is refused here; once idle, archiving it
	// closes it: its prompts expire and other viewers are told.
	e.port.chats.mu.Lock()
	e.port.chats.archiveErr = nil
	e.port.chats.mu.Unlock()
	c := e.chatClient()
	c.view("s3")
	e.opened("s3")
	e.feed("s3", hev("message.start", "B1", 1, `{}`))
	e.feed("s3", hev("approval.request", "B1", 1, approvalPayload))
	e.waitPrompt("p:ap1", protocol.PromptOpen)
	if got := postJSON(t, url("default", "s3"), body); got != 409 {
		t.Errorf("running open chat: %d", got)
	}
	e.feed("s3", hev("message.complete", "B1", 1, `{"text":"ok","status":"complete"}`))
	e.flush()
	if got := postJSON(t, url("default", "s3"), body); got != 204 {
		t.Fatalf("idle open chat: %d", got)
	}
	c.until(isChatClosed("s3", protocol.ChatArchived))
	if p := e.waitPrompt("p:ap1", protocol.PromptExpired); p.SessionID != "s3" {
		t.Errorf("prompt %+v", p)
	}
	if e.srv.chats.isOpen("default", "s3") {
		t.Error("s3 still open")
	}
}

// The sessions endpoints need a login when auth is on.
func TestSessionsEndpointsNeedLogin(t *testing.T) {
	j := openJournal(t)
	a, err := auth.New("zef", "s3cret", j, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := newStubPort(0, time.Now())
	e := newChatEnv(t, p, p, Config{Auth: a}, nil)
	if res, _ := http.Get(e.hs.URL + "/api/agents/default/sessions"); res.StatusCode != 401 {
		t.Errorf("list: %d", res.StatusCode)
	}
	if got := postJSON(t, e.hs.URL+"/api/agents/default/sessions/s2/archive", `{"archived":true}`); got != 401 {
		t.Errorf("archive: %d", got)
	}
	if got := postJSON(t, e.hs.URL+"/api/agents/default/sessions", `{"requestId":"r1"}`); got != 401 {
		t.Errorf("create: %d", got)
	}
	if res, _ := http.Get(e.hs.URL + "/api/history?agentId=default&sessionId=s2"); res.StatusCode != 401 {
		t.Errorf("history: %d", res.StatusCode)
	}
	p.chats.mu.Lock()
	defer p.chats.mu.Unlock()
	if len(p.chats.log) != 0 {
		t.Errorf("Hermes was asked: %v", p.chats.log)
	}
}

// postCreate posts a create and returns its status and decoded body.
func postCreate(t *testing.T, url, body string) (int, map[string]string) {
	t.Helper()
	res, err := http.Post(url, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var out map[string]string
	_ = json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, out
}

// A new chat is created in Hermes (untitled; the request id passed on) and
// named by its id; a send into it goes straight through, though no list
// has shown it yet.
func TestCreateChatEndpoint(t *testing.T) {
	e := stubChatEnv(t)
	url := e.hs.URL + "/api/agents/default/sessions"
	if got, _ := postCreate(t, e.hs.URL+"/api/agents/nope/sessions", `{"requestId":"r0"}`); got != 404 {
		t.Errorf("unknown agent: %d", got)
	}
	if got, _ := postCreate(t, url, `{`); got != 400 {
		t.Errorf("bad body: %d", got)
	}
	if got, _ := postCreate(t, url, `{"requestId":"`+strings.Repeat("x", 257)+`"}`); got != 400 {
		t.Errorf("requestId over 256 chars: %d", got)
	}
	e.port.chats.mu.Lock()
	e.port.chats.createErr = hermes.ErrNotConnected
	e.port.chats.mu.Unlock()
	if got, body := postCreate(t, url, `{"requestId":"r1"}`); got != 502 || body["error"] != errCopyUnreachable {
		t.Errorf("hermes down: %d %v", got, body)
	}
	e.port.chats.mu.Lock()
	e.port.chats.createErr = nil
	e.port.chats.mu.Unlock()
	got, body := postCreate(t, url, `{"requestId":"r2"}`)
	if got != 201 || body["id"] != "n1" {
		t.Fatalf("create: %d %v", got, body)
	}
	if calls := e.port.chats.calls("create"); !slices.Equal(calls, []string{"create r1", "create r2"}) {
		t.Errorf("creates %v", calls)
	}

	c := e.chatClient()
	c.view("n1")
	c.send(protocol.SendFrame{ClientID: "c1", AgentID: "default", SessionID: "n1", Text: "hello"})
	c.ack("c1")
	e.waitCalls("submit", "submit n1")
	if calls := e.port.chats.calls("sessions"); len(calls) != 0 {
		t.Errorf("looked the new chat up: %v", calls)
	}
}

// With every open chat viewed, a new chat couldn't be opened: it is refused
// before anything is created.
func TestCreateChatAtLimit(t *testing.T) {
	e := stubChatEnv(t)
	for _, sid := range []string{"s1", "s2", "s3"} {
		c := e.chatClient()
		c.view(sid)
		e.opened(sid)
	}
	got, body := postCreate(t, e.hs.URL+"/api/agents/default/sessions", `{"requestId":"r1"}`)
	if got != 409 || body["error"] != errCopyChatLimit {
		t.Errorf("at the limit: %d %v", got, body)
	}
	if calls := e.port.chats.calls("create"); len(calls) != 0 {
		t.Errorf("created at the limit: %v", calls)
	}
}
