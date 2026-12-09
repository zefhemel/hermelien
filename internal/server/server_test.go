package server

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/coder/websocket"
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

	"hermelien/internal/hermes"
	"hermelien/internal/hermes/fakegw"
	"hermelien/internal/journal"
	"hermelien/internal/protocol"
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
	return dialClientWith(t, ctx, hsURL, nil)
}

// dialClientWith is dialClient with dial options (headers, cookies).
func dialClientWith(t *testing.T, ctx context.Context, hsURL string, opts *websocket.DialOptions) *client {
	t.Helper()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(hsURL, "http")+"/ws", opts)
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
	case "sessionsChanged":
		var f protocol.SessionsChangedFrame
		return f, json.Unmarshal(b, &f)
	case "chatClosed":
		var f protocol.ChatClosedFrame
		return f, json.Unmarshal(b, &f)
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

	titles     map[string]string // SessionTitle's answers by session id
	titleErr   error             // SessionTitle's error
	titleCalls atomic.Int32

	chats chatStub // open chats and the catalog (chats_test.go)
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

func (p *stubPort) Submit(ctx context.Context, chat, _, key string) (hermes.SubmitResult, error) {
	p.submits.Add(1)
	p.chats.record("submit " + chat)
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
func (p *stubPort) Answer(context.Context, string, hermes.Answer) (hermes.AnswerResult, error) {
	return "", hermes.ErrNotConnected
}
func (p *stubPort) Subagents(context.Context, string) ([]hermes.Subagent, error) {
	return nil, hermes.ErrNotConnected
}
func (p *stubPort) StopSubagent(context.Context, string, string) error { return hermes.ErrNotConnected }
func (p *stubPort) SteerSubagent(context.Context, string, string, string) (bool, error) {
	return false, hermes.ErrNotConnected
}
func (p *stubPort) Processes(context.Context, string) ([]hermes.Process, error) {
	return nil, hermes.ErrNotConnected
}
func (p *stubPort) StopProcess(context.Context, string, string) error { return hermes.ErrNotConnected }
func (p *stubPort) StopTurn(context.Context, string, int64) error     { return hermes.ErrNotConnected }
func (p *stubPort) CancelQueued(context.Context, string, string) (hermes.QueueResult, error) {
	return "", hermes.ErrNotConnected
}
func (p *stubPort) SteerQueued(context.Context, string, string) (hermes.QueueResult, error) {
	return "", hermes.ErrNotConnected
}
func (p *stubPort) BotChatID() string { return "stub" }
func (p *stubPort) SessionTitle(_ context.Context, id string) (string, error) {
	p.titleCalls.Add(1)
	if p.titleErr != nil {
		return "", p.titleErr
	}
	return p.titles[id], nil
}
func (p *stubPort) History(_ context.Context, _, before string, limit int) ([]hermes.RawMessage, error) {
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

func TestPingGetsPong(t *testing.T) {
	e := newStubEnv(t, newStubPort(0, time.Now()), nil)
	c := e.dial()
	c.send(protocol.PingFrame{})
	c.until(func(f any) bool { _, ok := f.(protocol.PongFrame); return ok })
}

// A send still waiting for Hermes when the server stops never reached it: it
// must not stay "sent". It is journaled failed, so the user can retry it after
// the restart (and a retry of its clientId is submitted again).
