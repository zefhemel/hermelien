package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"hermelien/internal/hermes"
	"hermelien/internal/hermes/fakegw"
	"hermelien/internal/journal"
	"hermelien/internal/protocol"
	"hermelien/internal/translate"

	"hermelien/internal/rectest"
)

const recDir = "../hermes/testdata/recordings/"

type env struct {
	t     *testing.T
	gw    *fakegw.Server
	agent *hermes.Agent
	j     *journal.Journal
	srv   *Server
	hs    *httptest.Server
	ctx   context.Context
}

func openJournal(t *testing.T) *journal.Journal {
	t.Helper()
	j, err := journal.Open(filepath.Join(t.TempDir(), "journal.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { j.Close() })
	return j
}

// newEnv runs a real hermes.Agent against a fake gateway replaying
// recordings, and a Server over a temp journal (prepared by prep, if any).
func newEnv(t *testing.T, prep func(j *journal.Journal), recordings ...string) *env {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	rectest.Need(t, recordings...)
	gw := fakegw.New(recordings...)
	a := hermes.NewAgent("default", func(ctx context.Context, _ hermes.AttachMode) (*hermes.Conn, error) {
		return hermes.Dial(ctx, gw.AttachResult())
	})
	agentDone := make(chan struct{})
	go func() { a.Run(ctx); close(agentDone) }()

	j := openJournal(t)
	if prep != nil {
		prep(j)
	}
	srv := New(Config{Static: os.DirFS(t.TempDir())}, map[string]AgentPort{"default": a}, j)
	srvDone := make(chan struct{})
	go func() { srv.Run(ctx); close(srvDone) }()
	hs := httptest.NewServer(srv)
	t.Cleanup(func() {
		hs.CloseClientConnections()
		hs.Close()
		cancel()
		<-srvDone
		<-agentDone
		gw.Close()
	})
	select {
	case <-a.Ready():
	case <-ctx.Done():
		t.Fatal("agent never became ready")
	}
	// Wait for Run's startup writes (the agent upsert) so they do not race
	// with the test's own frames.
	for {
		snap, err := j.Snapshot(0)
		if err != nil {
			t.Fatal(err)
		}
		if len(snap.Agents) > 0 {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("agent was never journaled")
		}
		time.Sleep(10 * time.Millisecond)
	}
	return &env{t: t, gw: gw, agent: a, j: j, srv: srv, hs: hs, ctx: ctx}
}

type client struct {
	t      *testing.T
	ws     *websocket.Conn
	frames chan any
	ctx    context.Context
}

func dialClient(t *testing.T, ctx context.Context, hsURL string) *client {
	t.Helper()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(hsURL, "http")+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	ws.SetReadLimit(64 << 20)
	c := &client{t: t, ws: ws, frames: make(chan any, 100000), ctx: ctx}
	go func() {
		defer close(c.frames)
		for {
			_, b, err := ws.Read(ctx)
			if err != nil {
				return
			}
			f, err := decodeServerFrame(b)
			if err != nil {
				t.Errorf("bad server frame %s: %v", b, err)
				return
			}
			c.frames <- f
		}
	}()
	t.Cleanup(func() { ws.CloseNow() })
	return c
}

func (e *env) dial() *client { return dialClient(e.t, e.ctx, e.hs.URL) }

func (c *client) send(v any) {
	c.t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		c.t.Fatal(err)
	}
	if err := c.ws.Write(c.ctx, websocket.MessageText, b); err != nil {
		c.t.Fatal(err)
	}
}

// until reads frames until stop returns true and returns them all.
func (c *client) until(stop func(f any) bool) []any {
	c.t.Helper()
	var got []any
	for {
		select {
		case f, ok := <-c.frames:
			if !ok {
				c.t.Fatalf("connection closed after %d frames: %s", len(got), describe(got))
			}
			got = append(got, f)
			if stop(f) {
				return got
			}
		case <-c.ctx.Done():
			c.t.Fatalf("timed out after %d frames: %s", len(got), describe(got))
		}
	}
}

// quiet asserts that no frame matching pred arrives within d.
func (c *client) quiet(d time.Duration, pred func(f any) bool) {
	c.t.Helper()
	timer := time.NewTimer(d)
	defer timer.Stop()
	for {
		select {
		case f, ok := <-c.frames:
			if !ok {
				return
			}
			if pred(f) {
				c.t.Fatalf("unexpected frame %#v", f)
			}
		case <-timer.C:
			return
		}
	}
}

// decodeServerFrame decodes a server → client frame by its "t" tag.
func decodeServerFrame(b []byte) (any, error) {
	var head struct {
		T string `json:"t"`
	}
	if err := json.Unmarshal(b, &head); err != nil {
		return nil, err
	}
	switch head.T {
	case "events":
		var f protocol.EventsFrame
		return f, json.Unmarshal(b, &f)
	case "snapshot":
		var s protocol.Snapshot
		err := json.Unmarshal(b, &s)
		return protocol.SnapshotFrame{Snapshot: s}, err
	case "live":
		var l protocol.Live
		err := json.Unmarshal(b, &l)
		return protocol.LiveFrame{Live: l}, err
	case "ack":
		var f protocol.AckFrame
		return f, json.Unmarshal(b, &f)
	case "error":
		var f protocol.ErrorFrame
		return f, json.Unmarshal(b, &f)
	case "pong":
		return protocol.PongFrame{}, nil
	}
	return nil, fmt.Errorf("unknown server frame %q", head.T)
}

func describe(fs []any) string {
	var parts []string
	for _, f := range fs {
		parts = append(parts, fmt.Sprintf("%T", f))
	}
	return strings.Join(parts, ",")
}

func messagesIn(f any) []protocol.Message {
	ef, ok := f.(protocol.EventsFrame)
	if !ok {
		return nil
	}
	var out []protocol.Message
	for _, e := range ef.Events {
		if v, err := e.Decode(); err == nil {
			if m, ok := v.(protocol.Message); ok {
				out = append(out, m)
			}
		}
	}
	return out
}

func agentComplete(f any) bool {
	for _, m := range messagesIn(f) {
		if m.Role == protocol.RoleAgent && m.State == protocol.StateComplete {
			return true
		}
	}
	return false
}

func isEvents(f any) bool { _, ok := f.(protocol.EventsFrame); return ok }

func TestHelloFromZeroGetsEvents(t *testing.T) {
	e := newEnv(t, func(j *journal.Journal) {
		if _, err := j.Append(protocol.MessageUpserted(protocol.Message{
			ID: "m1", AgentID: "default", Role: protocol.RoleUser, Text: "hi",
			State: protocol.StateComplete, CreatedAt: time.Now(),
		})); err != nil {
			t.Fatal(err)
		}
	}, recDir+"chat.jsonl")
	c := e.dial()
	c.send(protocol.HelloFrame{Cursor: 0})
	got := c.until(isEvents)
	ef := got[len(got)-1].(protocol.EventsFrame)
	if len(ef.Events) == 0 || ef.Events[0].Seq != 1 {
		t.Fatalf("want events from seq 1, got %+v", ef.Events)
	}
	if ef.Cursor != ef.Events[len(ef.Events)-1].Seq {
		t.Fatalf("cursor %d != last seq %d", ef.Cursor, ef.Events[len(ef.Events)-1].Seq)
	}
	var sawMsg, sawAgent bool
	for _, ev := range ef.Events {
		sawMsg = sawMsg || ev.Type == protocol.TypeMessageUpserted
		sawAgent = sawAgent || ev.Type == protocol.TypeAgentUpserted
	}
	if !sawMsg || !sawAgent {
		t.Fatalf("want the seeded message and the agent, got %+v", ef.Events)
	}
}

func TestHelloWithGapGetsSnapshot(t *testing.T) {
	e := newEnv(t, func(j *journal.Journal) {
		for i := 0; i < 100; i++ {
			if _, err := j.Append(protocol.MessageUpserted(protocol.Message{
				ID: "m" + string(rune('a'+i%26)) + string(rune('a'+i/26)), AgentID: "default",
				Role: protocol.RoleAgent, Text: "x", State: protocol.StateComplete,
				CreatedAt: time.Unix(int64(1000+i), 0),
			})); err != nil {
				t.Fatal(err)
			}
		}
		if err := j.Compact(10); err != nil {
			t.Fatal(err)
		}
	}, recDir+"chat.jsonl")
	c := e.dial()
	c.send(protocol.HelloFrame{Cursor: 5})
	got := c.until(func(f any) bool { _, ok := f.(protocol.SnapshotFrame); return ok || isEvents(f) })
	snap, ok := got[len(got)-1].(protocol.SnapshotFrame)
	if !ok {
		t.Fatalf("want snapshot, got %s", describe(got))
	}
	if snap.Cursor < 100 || len(snap.Messages) != 100 {
		t.Fatalf("snapshot cursor %d, %d messages", snap.Cursor, len(snap.Messages))
	}
	if len(snap.Agents) != 1 || snap.Agents[0].ID != "default" {
		t.Fatalf("snapshot agents %+v", snap.Agents)
	}
}

func TestSendStreamsLiveThenComplete(t *testing.T) {
	e := newEnv(t, nil, recDir+"chat.jsonl")
	c := e.dial()
	c.send(protocol.HelloFrame{Cursor: 0})
	c.until(isEvents)
	c.send(protocol.SendFrame{ClientID: "c1", AgentID: "default", Text: "ping"})
	got := c.until(agentComplete)

	var ack, userMsg bool
	var live strings.Builder
	var final protocol.Message
	for _, f := range got {
		switch f := f.(type) {
		case protocol.AckFrame:
			ack = ack || (f.ClientID == "c1" && f.MessageID != "")
		case protocol.LiveFrame:
			if f.Offset != len(live.String()) { // ASCII reply: UTF-16 units == bytes
				t.Fatalf("live offset %d, have %d", f.Offset, live.Len())
			}
			live.WriteString(f.Delta)
		}
		for _, m := range messagesIn(f) {
			if m.Role == protocol.RoleUser && m.ClientID == "c1" && m.Text == "ping" {
				userMsg = true
			}
			if m.Role == protocol.RoleAgent && m.State == protocol.StateComplete {
				final = m
			}
		}
	}
	if !ack || !userMsg {
		t.Fatalf("ack=%v userMsg=%v in %s", ack, userMsg, describe(got))
	}
	if live.Len() == 0 {
		t.Fatalf("no live frames in %s", describe(got))
	}
	if !strings.Contains(final.Text, "pong") || final.Text != live.String() {
		t.Fatalf("final %q, live %q", final.Text, live.String())
	}
}

func TestSendIsIdempotentByClientID(t *testing.T) {
	e := newEnv(t, nil, recDir+"chat.jsonl")
	c := e.dial()
	c.send(protocol.HelloFrame{Cursor: 0})
	c.until(isEvents)
	send := protocol.SendFrame{ClientID: "same", AgentID: "default", Text: "ping"}
	c.send(send)
	c.send(send) // a flaky retry racing the first
	c.until(agentComplete)
	// A late retry from a second connection (an outbox flush after reconnect).
	c2 := e.dial()
	c2.send(protocol.HelloFrame{Cursor: 0})
	c2.until(isEvents)
	c2.send(send)
	c2.until(func(f any) bool { a, ok := f.(protocol.AckFrame); return ok && a.ClientID == "same" })
	c.quiet(300*time.Millisecond, func(any) bool { return false })

	submits := 0
	for _, r := range e.gw.Requests() {
		if r.Method == "prompt.submit" {
			submits++
		}
	}
	if submits != 1 {
		t.Fatalf("prompt.submit sent %d times, want 1", submits)
	}
	evs, _, err := e.j.Since(0, 0)
	if err != nil {
		t.Fatal(err)
	}
	users := 0
	for _, ev := range evs {
		if v, err := ev.Decode(); err == nil {
			if m, ok := v.(protocol.Message); ok && m.Role == protocol.RoleUser {
				users++
			}
		}
	}
	if users != 1 {
		t.Fatalf("journal has %d user message events, want 1", users)
	}
}

func TestSecondClientSeesSameEvents(t *testing.T) {
	e := newEnv(t, nil, recDir+"chat.jsonl")
	c1, c2 := e.dial(), e.dial()
	c1.send(protocol.HelloFrame{Cursor: 0})
	c2.send(protocol.HelloFrame{Cursor: 0})
	c1.until(isEvents)
	c2.until(isEvents)
	c1.send(protocol.SendFrame{ClientID: "c1", AgentID: "default", Text: "ping"})
	seqs := func(fs []any) []int64 {
		var out []int64
		for _, f := range fs {
			if ef, ok := f.(protocol.EventsFrame); ok {
				for _, ev := range ef.Events {
					out = append(out, ev.Seq)
				}
			}
		}
		return out
	}
	s1 := seqs(c1.until(agentComplete))
	got2 := c2.until(agentComplete)
	s2 := seqs(got2)
	if len(s1) == 0 || !reflect.DeepEqual(s1, s2) {
		t.Fatalf("client 1 saw %v, client 2 saw %v", s1, s2)
	}
	for _, f := range got2 {
		if _, ok := f.(protocol.AckFrame); ok {
			t.Fatal("the other client got the sender's ack")
		}
	}
}

func TestLateJoinerGetsStreamingTextSoFar(t *testing.T) {
	e := newEnv(t, nil, recDir+"chat.jsonl")
	// Feed the hub directly: a turn that is mid-stream when a client joins.
	e.srv.hub.mu.Lock()
	e.srv.hub.streaming["a:x"] = &streamState{agentID: "default", text: "hello wor"}
	e.srv.hub.mu.Unlock()
	c := e.dial()
	c.send(protocol.HelloFrame{Cursor: 0})
	got := c.until(func(f any) bool { _, ok := f.(protocol.LiveFrame); return ok })
	l := got[len(got)-1].(protocol.LiveFrame)
	if l.MessageID != "a:x" || l.Offset != 0 || l.Delta != "hello wor" {
		t.Fatalf("live %+v", l)
	}
}

// stubPort is an AgentPort with a fixed transcript (oldest first) and no
// events. (The fake gateway cannot page transcripts: its fallback answer for
// a cursored session.transcript is the recorded first page, with reset.)
type stubPort struct {
	mu      sync.Mutex // guards rows once the server runs
	rows    []hermes.RawMessage
	events  chan hermes.Event
	submit  func(key string) error // nil: succeed
	hang    bool                   // Submit waits for its context to end
	submits atomic.Int32
	queued  atomic.Bool // Submit's receipt says queued
}

func newStubPort(n int, base time.Time) *stubPort {
	p := &stubPort{events: make(chan hermes.Event)}
	for i := 0; i < n; i++ {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		p.rows = append(p.rows, hermes.RawMessage{
			ID: strconv.Itoa(100 + i), Role: role, Text: "row " + strconv.Itoa(i),
			CreatedAt: base.Add(time.Duration(i) * time.Minute),
		})
	}
	return p
}

func (p *stubPort) Submit(ctx context.Context, _ string, key string) (hermes.SubmitResult, error) {
	p.submits.Add(1)
	if p.hang {
		<-ctx.Done()
		return hermes.SubmitResult{}, ctx.Err()
	}
	res := hermes.SubmitResult{AdmissionID: "adm-" + key, Queued: p.queued.Load()}
	if p.submit != nil {
		return res, p.submit(key)
	}
	return res, nil
}
func (p *stubPort) Events() <-chan hermes.Event { return p.events }
func (p *stubPort) Answer(context.Context, hermes.Answer) (hermes.AnswerResult, error) {
	return "", hermes.ErrNotConnected
}
func (p *stubPort) Subagents(context.Context) ([]hermes.Subagent, error) {
	return nil, hermes.ErrNotConnected
}
func (p *stubPort) StopSubagent(context.Context, string) error { return hermes.ErrNotConnected }
func (p *stubPort) SteerSubagent(context.Context, string, string) (bool, error) {
	return false, hermes.ErrNotConnected
}
func (p *stubPort) Processes(context.Context) ([]hermes.Process, error) {
	return nil, hermes.ErrNotConnected
}
func (p *stubPort) StopProcess(context.Context, string) error { return hermes.ErrNotConnected }
func (p *stubPort) StopTurn(context.Context, int64) error     { return hermes.ErrNotConnected }
func (p *stubPort) CancelQueued(context.Context, string) (hermes.QueueResult, error) {
	return "", hermes.ErrNotConnected
}
func (p *stubPort) SteerQueued(context.Context, string) (hermes.QueueResult, error) {
	return "", hermes.ErrNotConnected
}
func (p *stubPort) BotChatID() string { return "stub" }
func (p *stubPort) History(_ context.Context, before string, limit int) ([]hermes.RawMessage, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	end := len(p.rows)
	if before != "" {
		end = -1
		for i, r := range p.rows {
			if r.ID == before {
				end = i
			}
		}
		if end < 0 {
			return nil, nil
		}
	}
	start := max(0, end-limit)
	return append([]hermes.RawMessage(nil), p.rows[start:end]...), nil
}

func newStubEnv(t *testing.T, port AgentPort, prep func(j *journal.Journal)) *env {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	j := openJournal(t)
	if prep != nil {
		prep(j)
	}
	srv := New(Config{Static: os.DirFS(t.TempDir())}, map[string]AgentPort{"default": port}, j)
	done := make(chan struct{})
	go func() { srv.Run(ctx); close(done) }()
	hs := httptest.NewServer(srv)
	t.Cleanup(func() {
		hs.CloseClientConnections()
		hs.Close()
		cancel()
		<-done
	})
	return &env{t: t, j: j, srv: srv, hs: hs, ctx: ctx}
}

func TestBackfillWhenJournalEmpty(t *testing.T) {
	port := newStubPort(300, time.Unix(1_800_000_000, 0))
	e := newStubEnv(t, port, nil)
	deadline := time.Now().Add(10 * time.Second)
	for {
		snap, err := e.j.Snapshot(-1)
		if err != nil {
			t.Fatal(err)
		}
		if n := len(snap.Messages); n > 0 {
			if n != backfillMessages {
				t.Fatalf("backfilled %d messages, want %d", n, backfillMessages)
			}
			last := snap.Messages[n-1]
			if last.ID != "r:399" || last.State != protocol.StateComplete || last.Role != protocol.RoleAgent {
				t.Fatalf("latest backfilled message %+v", last)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no backfilled history messages")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestNoBackfillWhenJournalHasMessages(t *testing.T) {
	port := newStubPort(10, time.Unix(1_800_000_000, 0))
	e := newStubEnv(t, port, func(j *journal.Journal) {
		j.Append(protocol.MessageUpserted(protocol.Message{
			ID: "u:x", AgentID: "default", ClientID: "x", Role: protocol.RoleUser,
			Text: "hi", State: protocol.StateComplete, CreatedAt: time.Now(),
		}))
	})
	time.Sleep(200 * time.Millisecond)
	snap, err := e.j.Snapshot(-1)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Messages) != 1 {
		t.Fatalf("journal has %d messages, want 1 (no backfill)", len(snap.Messages))
	}
}

func getHistory(t *testing.T, base, query string) []protocol.Message {
	t.Helper()
	res, err := http.Get(base + "/api/history?" + query)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 || !strings.HasPrefix(res.Header.Get("Content-Type"), "application/json") {
		t.Fatalf("%s: status %d, type %q", query, res.StatusCode, res.Header.Get("Content-Type"))
	}
	var msgs []protocol.Message
	if err := json.NewDecoder(res.Body).Decode(&msgs); err != nil {
		t.Fatal(err)
	}
	if msgs == nil {
		t.Fatalf("%s: null instead of []", query)
	}
	for i, m := range msgs {
		if m.AgentID != "default" || !strings.HasPrefix(m.ID, "r:") || m.State != protocol.StateComplete {
			t.Fatalf("message %+v", m)
		}
		if i > 0 && m.CreatedAt.Before(msgs[i-1].CreatedAt) {
			t.Fatal("history not oldest first")
		}
	}
	return msgs
}

func ids(ms []protocol.Message) string {
	var out []string
	for _, m := range ms {
		out = append(out, m.ID)
	}
	return strings.Join(out, ",")
}

func TestHistoryEndpoint(t *testing.T) {
	base := time.Unix(1_800_000_000, 0)
	port := newStubPort(20, base)
	// A live message sent through Hermelien after row 109 (row 110 and later
	// were created after it).
	liveAt := base.Add(9*time.Minute + 30*time.Second)
	e := newStubEnv(t, port, func(j *journal.Journal) {
		j.Append(protocol.MessageUpserted(protocol.Message{
			ID: "u:live", AgentID: "default", ClientID: "live", Role: protocol.RoleUser,
			Text: "hi", State: protocol.StateComplete, CreatedAt: liveAt,
		}))
	})

	if got := ids(getHistory(t, e.hs.URL, "agentId=default&before=&limit=3")); got != "r:117,r:118,r:119" {
		t.Fatalf("latest: %s", got)
	}
	if got := ids(getHistory(t, e.hs.URL, "agentId=default&before=r:117&limit=2")); got != "r:115,r:116" {
		t.Fatalf("before r:117: %s", got)
	}
	if got := ids(getHistory(t, e.hs.URL, "agentId=default&before=u:live&limit=3")); got != "r:107,r:108,r:109" {
		t.Fatalf("before u:live: %s", got)
	}
	if got := ids(getHistory(t, e.hs.URL, "agentId=default&before=r:100&limit=3")); got != "" {
		t.Fatalf("before the first row: %s", got)
	}
	if got := ids(getHistory(t, e.hs.URL, "agentId=default&before=unknown-id&limit=3")); got != "" {
		t.Fatalf("before an unknown id: %s", got)
	}

	res, err := http.Get(e.hs.URL + "/api/history?agentId=nobody")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown agent: status %d", res.StatusCode)
	}
}

// ---- static ----------------------------------------------------------------

func staticServer(t *testing.T) (string, *httptest.Server) {
	t.Helper()
	dir := t.TempDir()
	write := func(name, body string) {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("index.html", "<!doctype html><title>v1</title>")
	write("sw.js", "self.x=1")
	write("manifest.webmanifest", `{"name":"Hermelien"}`)
	write("version.json", `{"buildId":"b1"}`)
	write("assets/index-Drlz2TxO.js", "console.log(1)")
	write("icons/icon-192.png", "png")
	srv := New(Config{Static: os.DirFS(dir)}, nil, openJournal(t))
	hs := httptest.NewServer(srv)
	t.Cleanup(hs.Close)
	return dir, hs
}

func get(t *testing.T, url, accept string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest("GET", url, nil)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res, string(b)
}

func TestStaticCacheHeaders(t *testing.T) {
	_, hs := staticServer(t)
	const html = "text/html,application/xhtml+xml"
	for _, tc := range []struct {
		path, cache, ctype string
	}{
		{"/index.html", "no-cache", "text/html"},
		{"/", "no-cache", "text/html"},
		{"/sw.js", "no-cache", "text/javascript"},
		{"/manifest.webmanifest", "no-cache", "application/manifest+json"},
		{"/version.json", "no-cache", "application/json"},
		{"/assets/index-Drlz2TxO.js", "public, max-age=31536000, immutable", "text/javascript"},
		{"/icons/icon-192.png", "public, max-age=86400", "image/png"},
	} {
		res, _ := get(t, hs.URL+tc.path, html)
		if res.StatusCode != 200 {
			t.Errorf("%s: status %d", tc.path, res.StatusCode)
			continue
		}
		if got := res.Header.Get("Cache-Control"); got != tc.cache {
			t.Errorf("%s: Cache-Control %q, want %q", tc.path, got, tc.cache)
		}
		if got := res.Header.Get("Content-Type"); !strings.HasPrefix(got, tc.ctype) {
			t.Errorf("%s: Content-Type %q, want %q", tc.path, got, tc.ctype)
		}
	}
}

func TestMissingAssetIs404NotIndex(t *testing.T) {
	_, hs := staticServer(t)
	for _, p := range []string{"/assets/gone-abc123.js", "/icons/gone.png", "/nope.css"} {
		res, body := get(t, hs.URL+p, "text/html,*/*")
		if res.StatusCode != http.StatusNotFound {
			t.Errorf("%s: status %d", p, res.StatusCode)
		}
		if strings.Contains(strings.ToLower(body), "<!doctype") || strings.HasPrefix(res.Header.Get("Content-Type"), "text/html") {
			t.Errorf("%s: HTML body for a missing file: %q", p, body)
		}
	}
	res, body := get(t, hs.URL+"/some/route", "text/html,application/xhtml+xml")
	if res.StatusCode != 200 || !strings.Contains(body, "<title>v1</title>") {
		t.Fatalf("SPA route: status %d body %q", res.StatusCode, body)
	}
	if got := res.Header.Get("Cache-Control"); got != "no-cache" {
		t.Fatalf("SPA route: Cache-Control %q", got)
	}
	// An extensionless path that does not accept HTML is not a page.
	res, _ = get(t, hs.URL+"/some/route", "application/json")
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("non-HTML extensionless path: status %d", res.StatusCode)
	}
	// Traversal stays inside the static dir.
	res, _ = get(t, hs.URL+"/../../etc/passwd", "*/*")
	if res.StatusCode == 200 {
		t.Fatal("path traversal served a file")
	}
}

func TestStaticPicksUpRebuiltFiles(t *testing.T) {
	dir, hs := staticServer(t)
	_, body := get(t, hs.URL+"/index.html", "")
	if !strings.Contains(body, "v1") {
		t.Fatalf("first body %q", body)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<!doctype html><title>v2</title>"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, body = get(t, hs.URL+"/index.html", "")
	if !strings.Contains(body, "v2") {
		t.Fatalf("after rebuild body %q", body)
	}
	_, body = get(t, hs.URL+"/", "text/html")
	if !strings.Contains(body, "v2") {
		t.Fatalf("after rebuild / body %q", body)
	}
}

func TestDebugMetricsOnlyInQA(t *testing.T) {
	_, hs := staticServer(t)
	res, _ := get(t, hs.URL+"/debug/metrics", "")
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("non-QA /debug/metrics: status %d", res.StatusCode)
	}
	qa := httptest.NewServer(New(Config{Static: os.DirFS(t.TempDir()), QA: true}, nil, openJournal(t)))
	defer qa.Close()
	post, err := http.Post(qa.URL+"/debug/metrics", "application/json",
		strings.NewReader(`{"scenario":"s1","ua":"x","standalone":false,"samples":[{"k":"gap","v":0}]}`))
	if err != nil {
		t.Fatal(err)
	}
	post.Body.Close()
	if post.StatusCode/100 != 2 {
		t.Fatalf("POST status %d", post.StatusCode)
	}
	res, body := get(t, qa.URL+"/debug/metrics?scenario=s1", "")
	if res.StatusCode != 200 || !strings.Contains(body, `"s1"`) {
		t.Fatalf("GET status %d body %q", res.StatusCode, body)
	}
	_, body = get(t, qa.URL+"/debug/metrics?scenario=other", "")
	if strings.Contains(body, `"s1"`) {
		t.Fatalf("scenario filter ignored: %q", body)
	}
}

func TestSendFailureMarksFailedAndRetryResubmits(t *testing.T) {
	port := newStubPort(0, time.Now())
	var fail atomic.Bool
	fail.Store(true)
	port.submit = func(string) error {
		if fail.Load() {
			return errors.New("prompt.submit: hermes rpc error 4001: invalid_params session_id")
		}
		return nil
	}
	e := newStubEnv(t, port, nil)
	c := e.dial()
	c.send(protocol.HelloFrame{Cursor: 0})
	c.until(isEvents)
	send := protocol.SendFrame{ClientID: "f1", AgentID: "default", Text: "ping"}
	c.send(send)
	got := c.until(func(f any) bool { _, ok := f.(protocol.ErrorFrame); return ok })
	ef := got[len(got)-1].(protocol.ErrorFrame)
	if ef.ClientID != "f1" || ef.Message != "Couldn't reach Hermes. We'll keep trying." {
		t.Fatalf("error frame %+v", ef)
	}
	failed := false
	for _, f := range got {
		for _, m := range messagesIn(f) {
			failed = failed || (m.ID == "u:f1" && m.State == protocol.StateFailed)
		}
	}
	if !failed {
		t.Fatalf("no failed upsert in %s", describe(got))
	}

	// The client retries the same clientId: it is submitted again (Hermes
	// dedupes by submission_id) and the message recovers.
	fail.Store(false)
	c.send(send)
	c.until(func(f any) bool {
		for _, m := range messagesIn(f) {
			if m.ID == "u:f1" && m.State == protocol.StateComplete {
				return true
			}
		}
		return false
	})
	deadline := time.Now().Add(5 * time.Second)
	for port.submits.Load() != 2 {
		if time.Now().After(deadline) {
			t.Fatalf("submits %d, want 2", port.submits.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Once it went through, a repeat is only acked.
	c.send(send)
	c.until(func(f any) bool { _, ok := f.(protocol.AckFrame); return ok })
	time.Sleep(100 * time.Millisecond)
	if n := port.submits.Load(); n != 2 {
		t.Fatalf("submits %d after a duplicate, want 2", n)
	}
}

func TestSendToUnknownAgentFails(t *testing.T) {
	e := newStubEnv(t, newStubPort(0, time.Now()), nil)
	c := e.dial()
	c.send(protocol.HelloFrame{Cursor: 0})
	c.until(isEvents)
	c.send(protocol.SendFrame{ClientID: "x1", AgentID: "nobody", Text: "hi"})
	got := c.until(func(f any) bool { _, ok := f.(protocol.ErrorFrame); return ok })
	var ack bool
	for _, f := range got {
		if a, ok := f.(protocol.AckFrame); ok && a.ClientID == "x1" {
			ack = true
		}
	}
	if !ack {
		t.Fatalf("no ack (the outbox would retry forever): %s", describe(got))
	}
	if ef := got[len(got)-1].(protocol.ErrorFrame); strings.Contains(ef.Message, "nobody") {
		t.Fatalf("error leaks machinery: %q", ef.Message)
	}
}

func TestHistoryDropsOnlyCopiesOfLiveSends(t *testing.T) {
	base := time.Unix(1_800_000_000, 0)
	port := newStubPort(6, base)             // rows 100..105; even rows are user rows
	port.rows[2].SubmissionID = "sent-live"  // r:102 is Hermes's copy of u:sent-live
	port.rows[4].SubmissionID = "backfilled" // r:104 was journaled as itself
	e := newStubEnv(t, port, func(j *journal.Journal) {
		j.Append(
			protocol.MessageUpserted(protocol.Message{
				ID: "u:sent-live", AgentID: "default", ClientID: "sent-live", Role: protocol.RoleUser,
				Text: "row 2", State: protocol.StateComplete, CreatedAt: base.Add(2 * time.Minute),
			}),
			protocol.MessageUpserted(protocol.Message{
				ID: "r:104", AgentID: "default", ClientID: "backfilled", Role: protocol.RoleUser,
				Text: "row 4", State: protocol.StateComplete, CreatedAt: base.Add(4 * time.Minute),
			}),
		)
	})
	if got := ids(getHistory(t, e.hs.URL, "agentId=default&limit=10")); got != "r:100,r:101,r:103,r:104,r:105" {
		t.Fatalf("history: %s", got)
	}
}

func TestPingGetsPong(t *testing.T) {
	e := newStubEnv(t, newStubPort(0, time.Now()), nil)
	c := e.dial()
	c.send(protocol.PingFrame{})
	c.until(func(f any) bool { _, ok := f.(protocol.PongFrame); return ok })
}

// A send still waiting for Hermes when the server stops never reached it: it
// must not stay "sent". It is journaled failed, so the user can retry it after
// the restart (and a retry of its clientId is submitted again).
func TestSendInFlightAtShutdownIsMarkedFailed(t *testing.T) {
	port := newStubPort(0, time.Now())
	port.hang = true
	j := openJournal(t)
	srv := New(Config{Static: os.DirFS(t.TempDir())}, map[string]AgentPort{"default": port}, j)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { srv.Run(ctx); close(done) }()
	hs := httptest.NewServer(srv)
	defer hs.Close()
	tctx, tcancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer tcancel()
	c := dialClient(t, tctx, hs.URL)
	c.send(protocol.HelloFrame{Cursor: 0})
	c.until(isEvents)
	c.send(protocol.SendFrame{ClientID: "s1", AgentID: "default", Text: "ping"})
	c.until(func(f any) bool { _, ok := f.(protocol.AckFrame); return ok })
	for port.submits.Load() == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	hs.CloseClientConnections()
	cancel()
	<-done
	snap, err := j.Snapshot(-1)
	if err != nil {
		t.Fatal(err)
	}
	var got protocol.Message
	for _, m := range snap.Messages {
		if m.ID == "u:s1" {
			got = m
		}
	}
	if got.State != protocol.StateFailed {
		t.Fatalf("message after shutdown: %+v, want failed", got)
	}

	// After a restart the client's retry is submitted again.
	port2 := newStubPort(0, time.Now())
	e := newStubEnv(t, port2, func(j2 *journal.Journal) {
		if _, err := j2.Append(protocol.MessageUpserted(got)); err != nil {
			t.Fatal(err)
		}
	})
	c2 := e.dial()
	c2.send(protocol.HelloFrame{Cursor: 0})
	c2.until(isEvents)
	c2.send(protocol.SendFrame{ClientID: "s1", AgentID: "default", Text: "ping"})
	c2.until(func(f any) bool { _, ok := f.(protocol.AckFrame); return ok })
	deadline := time.Now().Add(5 * time.Second)
	for port2.submits.Load() != 1 {
		if time.Now().After(deadline) {
			t.Fatalf("retry after restart submitted %d times, want 1", port2.submits.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A prompt typed into the Bot Chat from Hermes Desktop or the CLI is
// journaled as a user message (from session.info's pending list). Hermelien's
// own sends, journaled before they are submitted, are not journaled twice.
func TestOtherClientsPromptIsJournaledOnce(t *testing.T) {
	port := newStubPort(0, time.Now())
	e := newStubEnv(t, port, nil)
	c := e.dial()
	c.send(protocol.HelloFrame{Cursor: 0})
	c.until(isEvents)
	c.send(protocol.SendFrame{ClientID: "own-1", AgentID: "default", Text: "mine"})
	c.until(func(f any) bool { _, ok := f.(protocol.AckFrame); return ok })
	info := func(pending string) hermes.Event {
		return hermes.Event{AgentID: "default", Kind: "session.info", Cursor: "e:" + pending[:9],
			Payload: json.RawMessage(`{"running":false,"pending":[` + pending + `]}`)}
	}
	port.events <- info(`{"admission_id":"A1","input_id":"own-1","status":"queued","automation":false,"text":"mine"}`)
	port.events <- info(`{"admission_id":"A1","input_id":"own-1","status":"started","automation":false,"text":"mine"},` +
		`{"admission_id":"A2","input_id":"desk-1","status":"queued","automation":false,"text":"from desktop"}`)
	// Listed as queued while idle, it shows once Hermes starts it.
	port.events <- hermes.Event{AgentID: "default", Kind: "message.start", Cursor: "e:start-A2", AdmissionID: "A2", Payload: json.RawMessage(`{}`)}
	c.until(func(f any) bool {
		for _, m := range messagesIn(f) {
			if m.ID == "u:desk-1" && m.Role == protocol.RoleUser && m.Text == "from desktop" {
				return true
			}
		}
		return false
	})
	evs, _, err := e.j.Since(0, 10000)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, ev := range evs {
		if v, err := ev.Decode(); err == nil {
			if m, ok := v.(protocol.Message); ok && m.ID == "u:own-1" {
				n++
			}
		}
	}
	if n != 1 {
		t.Fatalf("own send journaled %d times, want 1", n)
	}
}

// reconcileEnv journals a known chat (a backfilled exchange), then lets the
// stub agent report a resume after a gap with the given transcript.
func reconcileEnv(t *testing.T, rows []hermes.RawMessage) (*env, *stubPort) {
	t.Helper()
	port := newStubPort(0, time.Now())
	port.rows = rows
	e := newStubEnv(t, port, func(j *journal.Journal) {
		for _, m := range translate.FromHistory("default", rows[:2]) {
			if _, err := j.Append(protocol.MessageUpserted(m)); err != nil {
				t.Fatal(err)
			}
		}
	})
	return e, port
}

func journalMessages(t *testing.T, j *journal.Journal) []protocol.Message {
	t.Helper()
	snap, err := j.Snapshot(-1)
	if err != nil {
		t.Fatal(err)
	}
	return snap.Messages
}

func waitMessages(t *testing.T, j *journal.Journal, ok func([]protocol.Message) bool) []protocol.Message {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		ms := journalMessages(t, j)
		if ok(ms) {
			return ms
		}
		if time.Now().After(deadline) {
			t.Fatalf("journal never got there: %+v", ms)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func byID(ms []protocol.Message) map[string]protocol.Message {
	out := map[string]protocol.Message{}
	for _, m := range ms {
		out[m.ID] = m
	}
	return out
}

// Hermelien was down (or the replay ring moved on) while the Bot Chat went
// on in Hermes Desktop: the next resume reports a gap, and what the
// transcript has that the journal lacks is journaled, once.
func TestGapIsReconciledFromTranscript(t *testing.T) {
	base := time.Now().Add(-time.Hour)
	rows := []hermes.RawMessage{
		{ID: "1", Role: "user", Text: "hi", CreatedAt: base, SubmissionID: "old"},
		{ID: "2", Role: "assistant", Text: "hello", CreatedAt: base.Add(time.Second)},
		{ID: "3", Role: "user", Text: "from desktop", CreatedAt: base.Add(time.Minute), SubmissionID: "desk-9"},
		{ID: "4", Role: "assistant", Text: "desktop reply", CreatedAt: base.Add(time.Minute + time.Second)},
	}
	e, port := reconcileEnv(t, rows)
	port.events <- hermes.Event{AgentID: "default", Kind: hermes.KindOpenPrompts, Gap: true}
	ms := waitMessages(t, e.j, func(ms []protocol.Message) bool { return len(ms) >= 4 })
	got := byID(ms)
	if got["r:3"].Text != "from desktop" || got["r:4"].Text != "desktop reply" || len(ms) != 4 {
		t.Fatalf("journal %+v", ms)
	}
	// Another gap: nothing new, nothing twice.
	port.events <- hermes.Event{AgentID: "default", Kind: hermes.KindResync}
	time.Sleep(200 * time.Millisecond)
	if n := len(journalMessages(t, e.j)); n != 4 {
		t.Fatalf("journal has %d messages after a second reconcile, want 4", n)
	}
}

// A reply was streaming when events were lost (the gateway restarted, the
// replay ring moved on): its message.complete never arrives. The transcript
// has the finished reply, so it completes with the full text (not failed,
// not shown twice); a reply the session dropped fails.
func TestGapSettlesRepliesStillStreaming(t *testing.T) {
	base := time.Now().Add(-time.Hour)
	rows := []hermes.RawMessage{
		{ID: "1", Role: "user", Text: "hi", CreatedAt: base, SubmissionID: "old"},
		{ID: "2", Role: "assistant", Text: "hello", CreatedAt: base.Add(time.Second)},
	}
	e, port := reconcileEnv(t, rows)
	start := func(adm string) {
		port.events <- hermes.Event{AgentID: "default", Kind: "message.start", AdmissionID: adm, Cursor: "e:s" + adm, Payload: json.RawMessage(`{}`)}
	}
	start("A")
	port.events <- hermes.Event{AgentID: "default", Kind: "message.delta", AdmissionID: "A", Cursor: "e:dA",
		Payload: json.RawMessage(`{"text":"Half a rep","segment":0,"offset":0}`)}
	start("B")
	waitMessages(t, e.j, func(ms []protocol.Message) bool { return byID(ms)["a:B"].ID != "" })
	port.mu.Lock()
	port.rows = append(port.rows, hermes.RawMessage{ID: "3", Role: "assistant", Text: "Half a reply, finished.", CreatedAt: time.Now().Add(time.Second)})
	port.mu.Unlock()
	port.events <- hermes.Event{AgentID: "default", Kind: hermes.KindResync}
	port.events <- hermes.Event{AgentID: "default", Kind: hermes.KindOpenPrompts, Gap: true, Running: false}
	ms := waitMessages(t, e.j, func(ms []protocol.Message) bool {
		g := byID(ms)
		return g["a:A"].State == protocol.StateComplete && g["a:B"].State == protocol.StateFailed
	})
	g := byID(ms)
	if g["a:A"].Text != "Half a reply, finished." {
		t.Errorf("settled reply %+v", g["a:A"])
	}
	if _, dup := g["r:3"]; dup {
		t.Errorf("the settled reply was journaled twice: %+v", ms)
	}
	if st := e.srv.idx.status("default"); st != "" {
		t.Errorf("status %q after every reply ended, want idle", st)
	}
}

// The transcript splits a reply around its tool calls ("Let me check.", then
// the answer); the journal has it as one message: not journaled again. A
// prompt the journal has without a reply (sent just before the gap) gets
// the reply from the transcript.
func TestGapKeepsKnownTurnsAndFillsMissingReplies(t *testing.T) {
	base := time.Now().Add(-time.Hour)
	rows := []hermes.RawMessage{
		{ID: "1", Role: "user", Text: "hi", CreatedAt: base, SubmissionID: "old"},
		{ID: "2", Role: "assistant", Text: "hello", CreatedAt: base.Add(time.Second)},
		{ID: "3", Role: "user", Text: "what time is it?", CreatedAt: base.Add(time.Minute), SubmissionID: "c-live"},
		{ID: "4", Role: "assistant", Text: "Let me check.", CreatedAt: base.Add(time.Minute + time.Second)},
		{ID: "5", Role: "assistant", Text: "It is noon.", CreatedAt: base.Add(time.Minute + 3*time.Second)},
		{ID: "6", Role: "user", Text: "thanks", CreatedAt: base.Add(2 * time.Minute), SubmissionID: "c-gap"},
		{ID: "7", Role: "assistant", Text: "You're welcome.", CreatedAt: base.Add(2*time.Minute + time.Second)},
	}
	port := newStubPort(0, time.Now())
	port.rows = rows
	at := func(d time.Duration) time.Time { return base.Add(d).Add(500 * time.Millisecond) }
	e := newStubEnv(t, port, func(j *journal.Journal) {
		for _, m := range translate.FromHistory("default", rows[:2]) {
			j.Append(protocol.MessageUpserted(m))
		}
		for _, m := range []protocol.Message{
			{ID: "u:c-live", AgentID: "default", ClientID: "c-live", Role: protocol.RoleUser, Text: "what time is it?", State: protocol.StateComplete, CreatedAt: at(time.Minute - time.Second)},
			{ID: "a:x", AgentID: "default", Role: protocol.RoleAgent, Text: "Let me check.\n\nIt is noon.", State: protocol.StateComplete, CreatedAt: at(time.Minute)},
			{ID: "u:c-gap", AgentID: "default", ClientID: "c-gap", Role: protocol.RoleUser, Text: "thanks", State: protocol.StateComplete, CreatedAt: at(2*time.Minute - time.Second)},
		} {
			j.Append(protocol.MessageUpserted(m))
		}
	})
	port.events <- hermes.Event{AgentID: "default", Kind: hermes.KindOpenPrompts, Gap: true}
	ms := waitMessages(t, e.j, func(ms []protocol.Message) bool { return byID(ms)["r:7"].ID != "" })
	time.Sleep(100 * time.Millisecond)
	ms = journalMessages(t, e.j)
	var ids []string
	for _, m := range ms {
		ids = append(ids, m.ID)
	}
	if got := strings.Join(ids, " "); got != "r:1 r:2 u:c-live a:x u:c-gap r:7" {
		t.Fatalf("journal %s", got)
	}
}

// upsertsOf lists every journaled upsert of message id, oldest first.
func upsertsOf(t *testing.T, j *journal.Journal, id string) []protocol.Message {
	t.Helper()
	evs, _, err := j.Since(0, 1_000_000)
	if err != nil {
		t.Fatal(err)
	}
	var out []protocol.Message
	for _, ev := range evs {
		if v, err := ev.Decode(); err == nil {
			if m, ok := v.(protocol.Message); ok && m.ID == id {
				out = append(out, m)
			}
		}
	}
	return out
}

// waitUpserts polls until message id has n journaled upserts and returns them.
func (e *env) waitUpserts(id string, n int) []protocol.Message {
	e.t.Helper()
	for {
		got := upsertsOf(e.t, e.j, id)
		if len(got) >= n {
			return got
		}
		if e.ctx.Err() != nil {
			e.t.Fatalf("timed out waiting for %d upserts of %s: %+v", n, id, got)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func states(ms []protocol.Message) []string {
	out := make([]string, len(ms))
	for i, m := range ms {
		out[i] = m.State
		if m.CanSteer {
			out[i] += "+steer"
		}
	}
	return out
}

// waitSubmits waits until Hermes got n submits.
func (e *env) waitSubmits(fa *fakeAgent, n int32) {
	e.t.Helper()
	for fa.submits.Load() < n {
		if e.ctx.Err() != nil {
			e.t.Fatalf("timed out waiting for %d submits (have %d)", n, fa.submits.Load())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// busy starts a turn (admission T1), so the agent's status is no longer idle.
func (e *env) busy(fa *fakeAgent) {
	e.t.Helper()
	e.feed(fa, hev("message.start", "T1", 1, `{}`))
	for e.srv.idx.status("default") == "" {
		if e.ctx.Err() != nil {
			e.t.Fatal("the agent never became busy")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// sessionInfo is a session.info event listing pending rows.
func sessionInfo(running bool, rows ...string) hermes.Event {
	return hermes.Event{Kind: "session.info",
		Payload: json.RawMessage(`{"running":` + strconv.FormatBool(running) + `,"pending":[` + strings.Join(rows, ",") + `]}`)}
}

func pendingRow(adm, input, status, text string, controls ...string) string {
	c, _ := json.Marshal(controls)
	if controls == nil {
		c = []byte("[]")
	}
	return `{"admission_id":"` + adm + `","input_id":"` + input + `","status":"` + status +
		`","automation":false,"text":"` + text + `","controls":` + string(c) + `}`
}

// A send while the bot is busy waits in Hermes's queue: it is journaled
// queued. If Hermes's receipt says it started after all, it is complete. A
// send while idle is complete at once, even though Hermes's receipt says
// "queued" for it too.
func TestSendWhileBusyIsQueued(t *testing.T) {
	fa := newFakeAgent()
	fa.queued.Store(true)
	e := newActionEnv(t, fa, Config{}, nil)
	c := e.synced()

	c.send(protocol.SendFrame{ClientID: "idle1", AgentID: "default", Text: "now"})
	c.ack("idle1")
	e.waitSubmits(fa, 1)
	if got := states(upsertsOf(t, e.j, "u:idle1")); !reflect.DeepEqual(got, []string{"complete"}) {
		t.Fatalf("idle send: %q", got)
	}

	e.busy(fa)
	c.send(protocol.SendFrame{ClientID: "q1", AgentID: "default", Text: "later"})
	c.ack("q1")
	e.waitSubmits(fa, 2)
	time.Sleep(50 * time.Millisecond)
	if got := states(upsertsOf(t, e.j, "u:q1")); !reflect.DeepEqual(got, []string{"queued"}) {
		t.Fatalf("busy send: %q", got)
	}

	// Hermes says it started: complete.
	fa.queued.Store(false)
	c.send(protocol.SendFrame{ClientID: "q2", AgentID: "default", Text: "racing"})
	c.ack("q2")
	got := e.waitUpserts("u:q2", 2)
	if s := states(got); !reflect.DeepEqual(s, []string{"queued", "complete"}) {
		t.Fatalf("busy send that started: %q", s)
	}
	if got[1].Text != "racing" || !got[1].CreatedAt.Equal(got[0].CreatedAt) {
		t.Fatalf("complete upsert changed the message: %+v vs %+v", got[1], got[0])
	}
}

// The translator's state changes for Hermelien's own sends and for other
// clients' prompts are journaled; only upserts identical to the journaled
// message are dropped. The journaled text and time stay.
func TestOwnQueuedStateChangesReachClients(t *testing.T) {
	fa := newFakeAgent()
	fa.queued.Store(true)
	e := newActionEnv(t, fa, Config{}, nil)
	c := e.synced()
	e.busy(fa)
	c.send(protocol.SendFrame{ClientID: "q1", AgentID: "default", Text: "later"})
	c.ack("q1")
	first := e.waitUpserts("u:q1", 1)[0]

	started := `{"admission_id":"T1","input_id":"x","status":"started","automation":true,"text":"t"}`
	// Listed as queued without steer: the same as journaled, dropped.
	e.feed(fa, sessionInfo(true, started, pendingRow("A1", "q1", "queued", "later")))
	// Now it can be steered: journaled.
	e.feed(fa, sessionInfo(true, started, pendingRow("A1", "q1", "queued", "later", "steer")))
	// A prompt typed in Hermes Desktop waits too.
	e.feed(fa, sessionInfo(true, started, pendingRow("A1", "q1", "queued", "later", "steer"),
		pendingRow("A2", "desk-1", "queued", "from desktop", "steer")))
	e.waitUpserts("u:desk-1", 1)
	got := upsertsOf(t, e.j, "u:q1")
	if s := states(got); !reflect.DeepEqual(s, []string{"queued", "queued+steer"}) {
		t.Fatalf("own send: %q", s)
	}
	if got[1].Text != "later" || !got[1].CreatedAt.Equal(first.CreatedAt) || got[1].ClientID != "q1" {
		t.Fatalf("upsert changed the message: %+v vs %+v", got[1], first)
	}

	// The running turn completes, both start in turn.
	e.feed(fa, hev("message.complete", "T1", 1, `{"text":"done","status":"complete"}`))
	e.feed(fa, hev("message.start", "A1", 2, `{}`))
	got = e.waitUpserts("u:q1", 3)
	if s := states(got); !reflect.DeepEqual(s, []string{"queued", "queued+steer", "complete"}) {
		t.Fatalf("own send started: %q", s)
	}
	e.feed(fa, hev("message.complete", "A1", 2, `{"text":"ok","status":"complete"}`))
	e.feed(fa, hev("message.start", "A2", 3, `{}`))
	if s := states(e.waitUpserts("u:desk-1", 2)); !reflect.DeepEqual(s, []string{"queued+steer", "complete"}) {
		t.Fatalf("desktop prompt: %q", s)
	}
	// Seen again as started: nothing new.
	e.feed(fa, sessionInfo(true, pendingRow("A2", "desk-1", "started", "from desktop")))
	e.feed(fa, hev("message.complete", "A2", 3, `{"text":"ok","status":"complete"}`))
	e.waitJournal("idle", func(journaled) bool { return e.srv.idx.status("default") == "" })
	if n := len(upsertsOf(t, e.j, "u:q1")); n != 3 {
		t.Errorf("own send: %d upserts", n)
	}
	if n := len(upsertsOf(t, e.j, "u:desk-1")); n != 2 {
		t.Errorf("desktop prompt: %d upserts", n)
	}
}

// A cancelled (or waiting) user message journaled inside a turn does not
// split it: the turn's reply still counts as journaled, so the transcript's
// copy of it is not journaled again.
func TestGapIgnoresUnsentMessagesInTurns(t *testing.T) {
	base := time.Now().Add(-time.Hour)
	rows := []hermes.RawMessage{
		{ID: "3", Role: "user", Text: "what time is it?", CreatedAt: base.Add(time.Minute), SubmissionID: "c-live"},
		{ID: "4", Role: "assistant", Text: "Let me check.", CreatedAt: base.Add(time.Minute + time.Second)},
		{ID: "5", Role: "assistant", Text: "It is noon.", CreatedAt: base.Add(time.Minute + 3*time.Second)},
	}
	port := newStubPort(0, time.Now())
	port.rows = rows
	at := func(d time.Duration) time.Time { return base.Add(d).Add(500 * time.Millisecond) }
	e := newStubEnv(t, port, func(j *journal.Journal) {
		for _, m := range []protocol.Message{
			{ID: "u:c-live", AgentID: "default", ClientID: "c-live", Role: protocol.RoleUser, Text: "what time is it?", State: protocol.StateComplete, CreatedAt: at(time.Minute - time.Second)},
			{ID: "u:c-drop", AgentID: "default", ClientID: "c-drop", Role: protocol.RoleUser, Text: "never mind", State: protocol.StateCancelled, CreatedAt: at(time.Minute - 600*time.Millisecond)},
			{ID: "u:c-wait", AgentID: "default", ClientID: "c-wait", Role: protocol.RoleUser, Text: "later", State: protocol.StateQueued, CreatedAt: at(time.Minute - 550*time.Millisecond)},
			{ID: "a:x", AgentID: "default", Role: protocol.RoleAgent, Text: "Let me check.\n\nIt is noon.", State: protocol.StateComplete, CreatedAt: at(time.Minute)},
		} {
			j.Append(protocol.MessageUpserted(m))
		}
	})
	port.events <- hermes.Event{AgentID: "default", Kind: hermes.KindOpenPrompts, Gap: true, Running: true,
		Pending: []hermes.PendingAdmission{{AdmissionID: "W", InputID: "c-wait", Status: "queued", Text: "later"}}}
	time.Sleep(300 * time.Millisecond)
	for _, m := range journalMessages(t, e.j) {
		if strings.HasPrefix(m.ID, "r:") {
			t.Errorf("transcript copy journaled again: %+v", m)
		}
	}
}
