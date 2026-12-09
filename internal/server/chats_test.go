package server

import (
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"hermelien/internal/hermes"
	"hermelien/internal/journal"
	"hermelien/internal/protocol"
	"hermelien/internal/translate"
)

// chatStub is stubPort's open chats and catalog: it records every call
// ("open s2", "close s2", "submit s2", "archive s2 true").
type chatStub struct {
	mu          sync.Mutex
	open        map[string]bool
	log         []string
	openErr     map[string]error
	page        hermes.SessionPage
	pageErr     error
	archiveErr  error
	createErr   error
	created     int // how many chats CreateChat made (n1, n2, ...)
	transcripts map[string][]hermes.RawMessage
	// closeGate, if set, holds every CloseChat (after it is recorded)
	// until it is closed.
	closeGate chan struct{}
}

func (c *chatStub) record(call string) {
	c.mu.Lock()
	c.log = append(c.log, call)
	c.mu.Unlock()
}

// calls lists the recorded calls with prefix.
func (c *chatStub) calls(prefix string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, l := range c.log {
		if strings.HasPrefix(l, prefix) {
			out = append(out, l)
		}
	}
	return out
}

func (p *stubPort) OpenChat(_ context.Context, sid string) error {
	c := &p.chats
	c.record("open " + sid)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.openErr[sid]; err != nil {
		return err
	}
	if c.open == nil {
		c.open = map[string]bool{}
	}
	c.open[sid] = true
	return nil
}

func (p *stubPort) CloseChat(_ context.Context, sid string) error {
	c := &p.chats
	c.record("close " + sid)
	c.mu.Lock()
	gate := c.closeGate
	c.mu.Unlock()
	if gate != nil {
		<-gate
	}
	c.mu.Lock()
	delete(c.open, sid)
	c.mu.Unlock()
	return nil
}

func (p *stubPort) OpenChats() []string {
	c := &p.chats
	c.mu.Lock()
	defer c.mu.Unlock()
	return sortedKeys(c.open)
}

func (p *stubPort) Sessions(_ context.Context, q hermes.SessionQuery) (hermes.SessionPage, error) {
	c := &p.chats
	c.record("sessions " + q.Query)
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.page, c.pageErr
}

func (p *stubPort) SessionTranscript(_ context.Context, sid, before string, limit int) ([]hermes.RawMessage, error) {
	c := &p.chats
	c.mu.Lock()
	defer c.mu.Unlock()
	rows := c.transcripts[sid]
	end := len(rows)
	if before != "" {
		end = slices.IndexFunc(rows, func(r hermes.RawMessage) bool { return r.ID == before })
		if end < 0 {
			return nil, nil
		}
	}
	return append([]hermes.RawMessage(nil), rows[max(0, end-limit):end]...), nil
}

func (p *stubPort) ArchiveSession(_ context.Context, sid string, archived bool, _ string) error {
	c := &p.chats
	if archived {
		c.record("archive " + sid + " true")
	} else {
		c.record("archive " + sid + " false")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.archiveErr != nil {
		return c.archiveErr
	}
	delete(c.open, sid) // Hermes closes an open chat first
	return nil
}

func (p *stubPort) CreateChat(_ context.Context, requestID string) (string, error) {
	c := &p.chats
	c.record("create " + requestID)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.createErr != nil {
		return "", c.createErr
	}
	c.created++
	return "n" + strconv.Itoa(c.created), nil
}

// fakeClock is a clock the test moves (Advance fires the timers due).
type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*fakeTimer
}

type fakeTimer struct {
	c       *fakeClock
	at      time.Time
	f       func()
	stopped bool
}

func (t *fakeTimer) Stop() bool {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	was := !t.stopped
	t.stopped = true
	return was
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) AfterFunc(d time.Duration, f func()) stopper {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &fakeTimer{c: c, at: c.now.Add(d), f: f}
	c.timers = append(c.timers, t)
	return t
}

// Advance moves the clock by d and runs the timers due, in order.
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	var due []*fakeTimer
	live := c.timers[:0]
	for _, t := range c.timers {
		switch {
		case t.stopped:
		case !t.at.After(c.now):
			t.stopped = true
			due = append(due, t)
		default:
			live = append(live, t)
		}
	}
	c.timers = live
	c.mu.Unlock()
	sort.SliceStable(due, func(i, j int) bool { return due[i].at.Before(due[j].at) })
	for _, t := range due {
		t.f()
	}
}

// chatEnv is a server over port with a fake clock for the subscription set.
type chatEnv struct {
	*env
	clock  *fakeClock
	events chan hermes.Event
	port   *stubPort
}

func newChatEnv(t *testing.T, port AgentPort, stub *stubPort, cfg Config, prep func(j *journal.Journal)) *chatEnv {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	j := openJournal(t)
	if prep != nil {
		prep(j)
	}
	cfg.Static = os.DirFS(t.TempDir())
	srv := New(cfg, map[string]AgentPort{"default": port}, j)
	clock := &fakeClock{now: time.Unix(1_800_000_000, 0)}
	srv.chats.clock = clock
	done := make(chan struct{})
	go func() { srv.Run(ctx); close(done) }()
	hs := httptest.NewServer(srv)
	t.Cleanup(func() {
		hs.CloseClientConnections()
		hs.Close()
		cancel()
		<-done
	})
	return &chatEnv{env: &env{t: t, j: j, srv: srv, hs: hs, ctx: ctx}, clock: clock, events: stub.events, port: stub}
}

func stubChatEnv(t *testing.T) *chatEnv {
	t.Helper()
	p := newStubPort(0, time.Now())
	return newChatEnv(t, p, p, Config{}, nil)
}

// feed hands the server one Hermes event of chat sid.
func (e *chatEnv) feed(sid string, ev hermes.Event) {
	e.t.Helper()
	ev.AgentID, ev.SessionID = "default", sid
	select {
	case e.events <- ev:
	case <-e.ctx.Done():
		e.t.Fatal("the server did not take the event")
	}
}

// chatClient is a synced client that speaks about chats, visible.
func (e *chatEnv) chatClient() *client {
	e.t.Helper()
	c := e.dial()
	c.send(protocol.HelloFrame{Cursor: 0, Features: []string{protocol.FeatureChats}})
	c.until(isEvents)
	c.send(protocol.VisibilityFrame{Visible: true})
	c.sync()
	return c
}

// view sends a view frame and waits until the server took it.
func (c *client) view(sid string) {
	c.t.Helper()
	c.send(protocol.ViewFrame{AgentID: "default", SessionID: sid})
	c.sync()
}

// sync waits until the server handled every frame sent before.
func (c *client) sync() {
	c.t.Helper()
	c.send(protocol.PingFrame{})
	c.until(func(f any) bool { _, ok := f.(protocol.PongFrame); return ok })
}

// flush waits until the server's pump handled every event fed before.
func (e *chatEnv) flush() {
	e.t.Helper()
	e.feed("", hermes.Event{Body: hermes.Unknown{Kind: "flush"}})
}

// waitCalls waits until the port recorded want (calls with want's prefix,
// in order).
func (e *chatEnv) waitCalls(prefix string, want ...string) {
	e.t.Helper()
	for {
		got := e.port.chats.calls(prefix)
		if slices.Equal(got, want) {
			return
		}
		if e.ctx.Err() != nil {
			e.t.Fatalf("calls %q: got %v, want %v", prefix, got, want)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// still asserts the port's calls with prefix stay want for a moment.
func (e *chatEnv) still(prefix string, want ...string) {
	e.t.Helper()
	time.Sleep(30 * time.Millisecond)
	if got := e.port.chats.calls(prefix); !slices.Equal(got, want) {
		e.t.Fatalf("calls %q: got %v, want %v", prefix, got, want)
	}
}

// opened waits until chat sid is open on the server.
func (e *chatEnv) opened(sid string) {
	e.t.Helper()
	for !slices.Contains(e.srv.chats.openChats("default"), sid) {
		if e.ctx.Err() != nil {
			e.t.Fatalf("%s never opened", sid)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func isChatClosed(sid string, reason protocol.ChatClosedReason) func(any) bool {
	return func(f any) bool {
		c, ok := f.(protocol.ChatClosedFrame)
		return ok && c.SessionID == sid && c.Reason == reason
	}
}

// Interleaved Bot Chat and s2 events are journaled in one order for the
// agent, each in its own chat.
func TestPumpRoutesByChat(t *testing.T) {
	e := stubChatEnv(t)
	c := e.chatClient()
	c.view("s2")
	e.opened("s2")
	from := lastSeq(t, e.env)
	e.feed("", hev("message.start", "A1", 1, `{}`))
	e.feed("s2", hev("message.start", "B1", 1, `{}`))
	e.feed("", hev("message.complete", "A1", 1, `{"text":"home","status":"complete"}`))
	e.feed("s2", hev("message.complete", "B1", 1, `{"text":"other","status":"complete"}`))
	var got []string
	for {
		got = got[:0]
		for _, ev := range settledSince(t, e.env, from) {
			if ev.Type == protocol.TypeMessageUpserted {
				m := decodeMessage(t, ev)
				got = append(got, m.SessionID+"|"+m.ID+"|"+m.Text)
			}
		}
		if len(got) == 4 || e.ctx.Err() != nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	want := []string{"|a:A1|", "s2|a:B1|", "|a:A1|home", "s2|a:B1|other"}
	if !slices.Equal(got, want) {
		t.Fatalf("journaled %v, want %v", got, want)
	}
	// An event of a chat that isn't open is dropped.
	e.feed("s9", hev("message.start", "C1", 1, `{}`))
	e.feed("", hev("message.start", "A2", 1, `{}`))
	c.until(func(f any) bool {
		for _, m := range messagesIn(f) {
			if m.ID == "a:C1" {
				t.Fatal("s9 was journaled")
			}
			if m.ID == "a:A2" {
				return true
			}
		}
		return false
	})
}

// Same id in two chats: two entities, neither supersedes the other.
func TestEntityKeyPerChatJournaled(t *testing.T) {
	e := stubChatEnv(t)
	c := e.chatClient()
	c.view("s2")
	e.opened("s2")
	e.feed("", hev("message.start", "X", 1, `{}`))
	e.feed("s2", hev("message.start", "X", 1, `{}`))
	e.feed("s2", hev("message.complete", "X", 1, `{"text":"other","status":"complete"}`))
	e.feed("", hev("message.complete", "X", 1, `{"text":"home","status":"complete"}`))
	for {
		snap, err := e.j.Snapshot(-1)
		if err != nil {
			t.Fatal(err)
		}
		texts := map[string]string{}
		for _, m := range snap.Messages {
			if m.ID == "a:X" {
				texts[m.SessionID] = m.Text
			}
		}
		if texts[""] == "home" && texts["s2"] == "other" {
			return
		}
		if e.ctx.Err() != nil {
			t.Fatalf("snapshot texts %v", texts)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Three sessions.changed within 5 s make one frame; a fourth after makes a
// second. Only clients that speak about chats get it.
func TestSessionsChangedThrottled(t *testing.T) {
	e := stubChatEnv(t)
	c := e.chatClient()
	old := e.synced()
	isChanged := func(f any) bool { _, ok := f.(protocol.SessionsChangedFrame); return ok }
	for range 3 {
		e.feed("", hermes.Event{Body: hermes.SessionsChanged{}})
		e.flush()
		e.clock.Advance(time.Second)
	}
	c.quiet(30*time.Millisecond, isChanged)
	e.clock.Advance(2 * time.Second) // 5 s after the first
	c.until(isChanged)
	c.quiet(30*time.Millisecond, isChanged)
	e.clock.Advance(10 * time.Second)
	c.quiet(30*time.Millisecond, isChanged)
	e.feed("", hermes.Event{Body: hermes.SessionsChanged{}})
	e.flush()
	e.clock.Advance(5 * time.Second)
	c.until(isChanged)
	c.quiet(30*time.Millisecond, isChanged)
	old.quiet(30*time.Millisecond, isChanged)
}

// A client without the "chats" feature gets nothing of another chat: not in
// events, live deltas or snapshots, and no chat frames.
func TestOldClientSeesOnlyBotChat(t *testing.T) {
	e := stubChatEnv(t)
	c := e.chatClient()
	old := e.synced()
	c.view("s2")
	e.opened("s2")
	e.feed("s2", hev("message.start", "B1", 1, `{}`))
	e.feed("s2", hev("message.delta", "B1", 1, `{"text":"Hi","segment":0,"offset":0,"turn_id":"t"}`))
	e.feed("s2", hev("approval.request", "B1", 1, approvalPayload))
	e.feed("", hev("message.start", "A1", 1, `{}`))
	e.feed("", hev("message.complete", "A1", 1, `{"text":"home","status":"complete"}`))
	e.feed("", hermes.Event{Body: hermes.SessionsChanged{}})
	e.flush()
	e.clock.Advance(sessionsChangedEvery)
	c.until(func(f any) bool { _, ok := f.(protocol.SessionsChangedFrame); return ok })

	homeDone := func(f any) bool {
		for _, m := range messagesIn(f) {
			if m.ID == "a:A1" && m.State == protocol.StateComplete {
				return true
			}
		}
		return false
	}
	check := func(frames []any) {
		t.Helper()
		for _, f := range frames {
			switch f := f.(type) {
			case protocol.EventsFrame:
				for _, ev := range f.Events {
					if ev.SessionID() != "" {
						t.Errorf("old client got %s of %s", ev.Type, ev.SessionID())
					}
				}
			case protocol.SnapshotFrame:
				for _, m := range f.Messages {
					if m.SessionID != "" {
						t.Errorf("old client's snapshot has %s of %s", m.ID, m.SessionID)
					}
				}
				for _, p := range f.Prompts {
					if p.SessionID != "" {
						t.Errorf("old client's snapshot has prompt %s of %s", p.ID, p.SessionID)
					}
				}
			case protocol.LiveFrame:
				if f.SessionID != "" {
					t.Errorf("old client got a live delta of %s", f.SessionID)
				}
			case protocol.SessionsChangedFrame, protocol.ChatClosedFrame:
				t.Errorf("old client got %T", f)
			}
		}
	}
	check(old.until(homeDone))
	old.quiet(30*time.Millisecond, func(f any) bool { check([]any{f}); return false })

	// Syncing anew: from the start (events), and with a cursor the journal
	// can't diff from (snapshot); the streaming text so far too.
	again := e.dial()
	again.send(protocol.HelloFrame{Cursor: 0})
	check(again.until(homeDone))
	again.quiet(30*time.Millisecond, func(f any) bool { check([]any{f}); return false })
	snap := e.dial()
	snap.send(protocol.HelloFrame{Cursor: 1 << 40})
	check(snap.until(func(f any) bool { _, ok := f.(protocol.SnapshotFrame); return ok }))
	snap.quiet(30*time.Millisecond, func(f any) bool { check([]any{f}); return false })

	// A chats client syncing gets s2's prompt and streaming text.
	full := e.dial()
	full.send(protocol.HelloFrame{Cursor: 1 << 40, Features: []string{protocol.FeatureChats}})
	got := full.until(func(f any) bool { l, ok := f.(protocol.LiveFrame); return ok && l.SessionID == "s2" })
	sf, _ := got[0].(protocol.SnapshotFrame)
	if len(sf.Prompts) != 1 || sf.Prompts[0].SessionID != "s2" {
		t.Errorf("chats client's snapshot prompts %+v", sf.Prompts)
	}
}

// A viewed chat opens; one no longer viewed closes after the grace period.
func TestViewOpensAndGraceCloses(t *testing.T) {
	e := stubChatEnv(t)
	c := e.chatClient()
	c.view("s2")
	e.waitCalls("open", "open s2")
	e.opened("s2")
	// The Bot Chat named by its own id is the Bot Chat.
	c.view("stub")
	e.clock.Advance(chatGrace - time.Second)
	e.still("close")
	c.view("s2") // back in time: the grace period starts over
	c.view("")
	e.clock.Advance(chatGrace - time.Second)
	e.still("close")
	e.clock.Advance(time.Second)
	e.waitCalls("close", "close s2")
	if got := e.srv.chats.openChats("default"); len(got) != 0 {
		t.Errorf("open chats %v", got)
	}
	e.still("open", "open s2")
}

// A turn sent from Hermelien keeps its chat open past the grace period
// until it ends, at most chatGraceCap after the chat stopped being viewed.
func TestOwnTurnExtendsGraceToCap(t *testing.T) {
	e := stubChatEnv(t)
	e.port.chats.page = hermes.SessionPage{Sessions: []hermes.SessionSummary{{ID: "s2"}, {ID: "s3"}}}
	c := e.chatClient()

	c.view("s2")
	e.opened("s2")
	c.send(protocol.SendFrame{ClientID: "c1", AgentID: "default", SessionID: "s2", Text: "go"})
	c.ack("c1")
	e.waitCalls("submit s2", "submit s2")
	c.view("")
	for range 6 {
		e.clock.Advance(chatGrace) // 12 min
	}
	e.still("close")
	e.clock.Advance(chatGraceCap - 6*chatGrace - time.Second)
	e.still("close")
	e.clock.Advance(time.Second)
	e.waitCalls("close", "close s2")

	// A turn that ends after the grace period closes its chat then.
	c.view("s3")
	e.opened("s3")
	c.send(protocol.SendFrame{ClientID: "c2", AgentID: "default", SessionID: "s3", Text: "go"})
	c.ack("c2")
	e.waitCalls("submit s3", "submit s3")
	c.view("")
	e.clock.Advance(chatGrace + time.Minute)
	e.still("close", "close s2")
	e.feed("s3", hev("message.start", "B1", 1, `{}`))
	e.feed("s3", hev("message.complete", "B1", 1, `{"text":"done","status":"complete"}`))
	e.waitCalls("close", "close s2", "close s3")
}

// Opening a fourth chat closes the least recently viewed idle one; with
// none to close it is refused (chatClosed{limit}).
func TestFourthChatEvictsIdleOrRefuses(t *testing.T) {
	e := stubChatEnv(t)
	c := e.chatClient()
	for _, sid := range []string{"s1", "s2", "s3"} {
		c.view(sid)
		e.opened(sid)
		e.clock.Advance(time.Second)
	}
	c.view("s4")
	e.waitCalls("close", "close s1")
	e.waitCalls("open", "open s1", "open s2", "open s3", "open s4")
	e.opened("s4")

	// s2, s3, s4 each viewed by a visible socket: s5 is refused.
	c2, c3 := e.chatClient(), e.chatClient()
	c2.view("s2")
	c3.view("s3")
	c5 := e.chatClient()
	c5.send(protocol.ViewFrame{AgentID: "default", SessionID: "s5"})
	c5.until(isChatClosed("s5", protocol.ChatLimit))
	e.still("open", "open s1", "open s2", "open s3", "open s4")
	e.still("close", "close s1")
}

// A hidden socket views nothing: its chat's grace period starts.
func TestHiddenSocketDoesNotHoldChat(t *testing.T) {
	e := stubChatEnv(t)
	c := e.chatClient()
	c.view("s2")
	e.opened("s2")
	c.send(protocol.VisibilityFrame{Visible: false})
	c.sync()
	e.clock.Advance(chatGrace)
	e.waitCalls("close", "close s2")

	// A socket that goes away likewise.
	d := e.chatClient()
	d.view("s3")
	e.opened("s3")
	d.ws.CloseNow()
	for e.srv.chats.isOpen("default", "s3") {
		e.clock.Advance(chatGrace)
		if e.ctx.Err() != nil {
			t.Fatal("s3 never closed")
		}
		time.Sleep(2 * time.Millisecond)
	}
	e.waitCalls("close", "close s2", "close s3")
}

// A closed chat's open prompts are journaled expired with "Open this chat
// to answer"; the Bot Chat's stay open.
func TestClosedChatPromptsExpire(t *testing.T) {
	e := stubChatEnv(t)
	c := e.chatClient()
	c.view("s2")
	e.opened("s2")
	e.feed("", approvalEvent())
	e.feed("s2", hev("approval.request", "B1", 1, strings.Replace(approvalPayload, "ap1", "ap2", 1)))
	e.waitPrompt("p:ap2", protocol.PromptOpen)
	c.view("")
	e.clock.Advance(chatGrace)
	p := e.waitPrompt("p:ap2", protocol.PromptExpired)
	if p.Answer != translate.CopyOpenChatToAnswer || p.SessionID != "s2" {
		t.Errorf("expired prompt %+v", p)
	}
	if got := readJournal(t, e.j).prompts["p:ap1"]; got.State != protocol.PromptOpen {
		t.Errorf("Bot Chat prompt %+v", got)
	}
}

// A closed chat's streaming text is not sent again to a client that syncs
// later.
func TestClosedChatStreamingForgotten(t *testing.T) {
	e := stubChatEnv(t)
	c := e.chatClient()
	c.view("s2")
	e.opened("s2")
	e.feed("s2", hev("message.start", "B1", 1, `{}`))
	e.feed("s2", hev("message.delta", "B1", 1, `{"text":"Hi","segment":0,"offset":0,"turn_id":"t"}`))
	e.flush()
	isS2Live := func(f any) bool { l, ok := f.(protocol.LiveFrame); return ok && l.SessionID == "s2" }
	before := e.dial()
	before.send(protocol.HelloFrame{Cursor: 0, Features: []string{protocol.FeatureChats}})
	before.until(isS2Live)
	c.view("")
	e.clock.Advance(chatGrace)
	e.waitCalls("close", "close s2")
	waitMessages(t, e.j, func([]protocol.Message) bool { return !e.srv.chats.isOpen("default", "s2") })
	for {
		e.srv.hub.mu.Lock()
		n := len(e.srv.hub.streaming)
		e.srv.hub.mu.Unlock()
		if n == 0 {
			break
		}
		if e.ctx.Err() != nil {
			t.Fatal("streaming text kept")
		}
		time.Sleep(2 * time.Millisecond)
	}
	after := e.dial()
	after.send(protocol.HelloFrame{Cursor: 0, Features: []string{protocol.FeatureChats}})
	after.sync()
	after.quiet(30*time.Millisecond, isS2Live)
}

// A send into a chat that isn't open opens it, then submits there; the
// message is journaled in the chat.
func TestSendRoutesToChat(t *testing.T) {
	e := stubChatEnv(t)
	e.port.chats.page = hermes.SessionPage{Sessions: []hermes.SessionSummary{{ID: "s2", Source: "desktop"}}}
	c := e.chatClient()
	c.send(protocol.SendFrame{ClientID: "c1", AgentID: "default", SessionID: "s2", Text: "hello"})
	if a := c.ack("c1"); a.MessageID != "u:c1" {
		t.Fatalf("ack %+v", a)
	}
	e.waitCalls("submit", "submit s2")
	if got := e.port.chats.calls("open"); !slices.Equal(got, []string{"open s2"}) {
		t.Errorf("opens %v", got)
	}
	m := waitMessages(t, e.j, func(ms []protocol.Message) bool { return byID(ms)["u:c1"].ID != "" })
	if got := byID(m)["u:c1"]; got.SessionID != "s2" || got.State != protocol.StateComplete {
		t.Errorf("journaled %+v", got)
	}
	// The Bot Chat's sends stay the Bot Chat's.
	c.send(protocol.SendFrame{ClientID: "c2", AgentID: "default", Text: "home"})
	c.ack("c2")
	e.waitCalls("submit", "submit s2", "submit ")
}

// A messaging-lane chat refuses sends, before anything is journaled; so does
// a chat Hermes doesn't list (fail closed).
func TestSendReadOnlyRefused(t *testing.T) {
	e := stubChatEnv(t)
	e.port.chats.page = hermes.SessionPage{Sessions: []hermes.SessionSummary{{ID: "tg", Source: "telegram", ReadOnly: true}}}
	c := e.chatClient()
	for _, sid := range []string{"tg", "unknown"} {
		c.send(protocol.SendFrame{ClientID: "c-" + sid, AgentID: "default", SessionID: sid, Text: "hi"})
		got := c.until(func(f any) bool { return ackOf("c-"+sid)(f) || errorOf("c-"+sid)(f) })
		if x, ok := got[len(got)-1].(protocol.ErrorFrame); !ok || x.Message != "This chat is read-only" {
			t.Errorf("%s: %+v", sid, got[len(got)-1])
		}
	}
	e.still("submit")
	e.still("open")
	for _, m := range journalMessages(t, e.j) {
		if m.Role == protocol.RoleUser {
			t.Errorf("journaled %+v", m)
		}
	}
}

// An answer to a prompt of a chat that isn't open fails with "Open this chat
// to answer", without calling Hermes.
func TestAnswerClosedChat(t *testing.T) {
	fa := newFakeAgent()
	e := newChatEnv(t, fa, fa.stubPort, Config{}, nil)
	c := e.chatClient()
	c.view("s2")
	e.opened("s2")
	e.feed("s2", hev("approval.request", "B1", 1, approvalPayload))
	e.waitPrompt("p:ap1", protocol.PromptOpen)
	c.view("")
	e.clock.Advance(chatGrace)
	e.waitPrompt("p:ap1", protocol.PromptExpired)
	c.send(protocol.AnswerFrame{ClientID: "a1", PromptID: "p:ap1", AgentID: "default", SessionID: "s2", Choice: protocol.ChoiceOnce})
	got := c.until(func(f any) bool { return ackOf("a1")(f) || errorOf("a1")(f) })
	if x, ok := got[len(got)-1].(protocol.ErrorFrame); !ok || x.Message != translate.CopyOpenChatToAnswer {
		t.Errorf("answer: %+v", got[len(got)-1])
	}
	fa.mu.Lock()
	if len(fa.answers) != 0 {
		t.Errorf("Hermes was asked: %+v", fa.answers)
	}
	fa.mu.Unlock()

	// Viewed again: the reopen's resume lists the prompt still waiting, and
	// it is open (and answerable) again.
	c.view("s2")
	e.waitCalls("open", "open s2", "open s2")
	e.opened("s2")
	e.feed("s2", hermes.Event{Body: hermes.ResumeSnapshot{Prompts: []hermes.OpenPrompt{
		{ID: "ap1", Kind: hermes.PromptApproval, Command: "rm -rf /tmp/x", Choices: []string{"once", "deny"}},
	}}})
	if p := e.waitPrompt("p:ap1", protocol.PromptOpen); p.SessionID != "s2" || p.Answer != "" {
		t.Errorf("reopened prompt %+v", p)
	}
	c.send(protocol.AnswerFrame{ClientID: "a2", PromptID: "p:ap1", AgentID: "default", SessionID: "s2", Choice: protocol.ChoiceOnce})
	if a := c.ack("a2"); a.Result != string(protocol.ResultResolved) {
		t.Errorf("answer after reopen: %+v", a)
	}
}

// A chat's history pages through its own transcript, open or not, and leaves
// out the transcript copies of what is journaled for it.
func TestHistoryPerChat(t *testing.T) {
	at := time.Now().Add(-time.Hour).UTC().Truncate(time.Millisecond)
	e := stubChatEnv(t)
	e.port.chats.transcripts = map[string][]hermes.RawMessage{"s2": {
		{ID: "1", Role: "user", Text: "earlier", CreatedAt: at},
		{ID: "2", Role: "assistant", Text: "yes", CreatedAt: at.Add(time.Second)},
		{ID: "3", Role: "user", Text: "sent here", SubmissionID: "c1", CreatedAt: at.Add(2 * time.Second)},
	}}
	if _, err := e.srv.hub.append(protocol.MessageUpserted(protocol.Message{
		ID: "u:c1", AgentID: "default", SessionID: "s2", ClientID: "c1", Role: protocol.RoleUser,
		Text: "sent here", State: protocol.StateComplete, CreatedAt: at.Add(2 * time.Second),
	})); err != nil {
		t.Fatal(err)
	}
	msgs := getHistory(t, e.hs.URL, "agentId=default&sessionId=s2")
	if ids(msgs) != "r:1,r:2" {
		t.Fatalf("history %s", ids(msgs))
	}
	for _, m := range msgs {
		if m.SessionID != "s2" {
			t.Errorf("%s has sessionId %q", m.ID, m.SessionID)
		}
	}
	if got := getHistory(t, e.hs.URL, "agentId=default&sessionId=s2&before=r:2"); ids(got) != "r:1" {
		t.Errorf("before r:2: %s", ids(got))
	}
	// The Bot Chat's (stubPort's History: none) is unchanged.
	if got := getHistory(t, e.hs.URL, "agentId=default"); len(got) != 0 {
		t.Errorf("Bot Chat history %s", ids(got))
	}
}

// Opening a chat journals its newest transcript page.
func TestReconcileOnOpen(t *testing.T) {
	at := time.Now().Add(-time.Hour).UTC().Truncate(time.Millisecond)
	e := stubChatEnv(t)
	e.port.chats.transcripts = map[string][]hermes.RawMessage{"s2": {
		{ID: "1", Role: "user", Text: "earlier", CreatedAt: at},
		{ID: "2", Role: "assistant", Text: "yes", CreatedAt: at.Add(time.Second)},
	}}
	c := e.chatClient()
	c.view("s2")
	got := waitMessages(t, e.j, func(ms []protocol.Message) bool { return len(byID(ms)) >= 2 })
	for _, id := range []string{"r:1", "r:2"} {
		if m := byID(got)[id]; m.SessionID != "s2" {
			t.Errorf("%s: %+v", id, m)
		}
	}
	// A resync of the chat reads it again; nothing new, nothing doubled.
	e.port.chats.mu.Lock()
	e.port.chats.transcripts["s2"] = append(e.port.chats.transcripts["s2"],
		hermes.RawMessage{ID: "3", Role: "user", Text: "typed elsewhere", CreatedAt: at.Add(2 * time.Second)})
	e.port.chats.mu.Unlock()
	e.feed("s2", hermes.Event{Body: hermes.Resync{}})
	got = waitMessages(t, e.j, func(ms []protocol.Message) bool { return byID(ms)["r:3"].ID != "" })
	if n := len(upsertsOf(t, e.j, "r:1")); n != 1 {
		t.Errorf("r:1 journaled %d times", n)
	}
	if byID(got)["r:3"].SessionID != "s2" {
		t.Errorf("r:3 %+v", byID(got)["r:3"])
	}
}

// Snapshots carry the last messages per chat, not per agent, and only chats
// with messages in the last week.
func TestCompactionPerChat(t *testing.T) {
	now := time.Now().UTC()
	var evs []protocol.Event
	for i := range snapshotPerAgent + 5 {
		at := now.Add(time.Duration(i-1000) * time.Second)
		evs = append(evs,
			protocol.MessageUpserted(protocol.Message{ID: "h" + strconv.Itoa(i), AgentID: "default", Role: protocol.RoleAgent, State: protocol.StateComplete, CreatedAt: at}),
			protocol.MessageUpserted(protocol.Message{ID: "o" + strconv.Itoa(i), AgentID: "default", SessionID: "s2", Role: protocol.RoleAgent, State: protocol.StateComplete, CreatedAt: at}))
	}
	evs = append(evs, protocol.MessageUpserted(protocol.Message{ID: "old", AgentID: "default", SessionID: "s3", Role: protocol.RoleAgent, State: protocol.StateComplete, CreatedAt: now.Add(-8 * 24 * time.Hour)}))
	p := newStubPort(0, now)
	e := newChatEnv(t, p, p, Config{}, func(j *journal.Journal) {
		if _, err := j.Append(evs...); err != nil {
			t.Fatal(err)
		}
		if err := j.Compact(0); err != nil {
			t.Fatal(err)
		}
	})
	c := e.dial()
	c.send(protocol.HelloFrame{Cursor: 1, Features: []string{protocol.FeatureChats}})
	got := c.until(func(f any) bool { _, ok := f.(protocol.SnapshotFrame); return ok })
	snap := got[len(got)-1].(protocol.SnapshotFrame)
	per := map[string]int{}
	for _, m := range snap.Messages {
		per[m.SessionID]++
	}
	if per[""] != snapshotPerAgent || per["s2"] != snapshotPerAgent || per["s3"] != 0 {
		t.Errorf("messages per chat %v", per)
	}
}

// A chat viewed again while its close is still on its way to Hermes opens
// only after that close: Hermes ends up holding it, and what the reopen
// shows is not expired by the late close.
func TestReopenWaitsForPendingClose(t *testing.T) {
	e := stubChatEnv(t)
	gate := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(gate) }) }
	t.Cleanup(release) // before the server's own cleanup waits on the close
	e.port.chats.mu.Lock()
	e.port.chats.closeGate = gate
	e.port.chats.mu.Unlock()
	c := e.chatClient()
	c.view("s2")
	e.opened("s2")
	c.view("")
	e.clock.Advance(chatGrace)
	e.waitCalls("close", "close s2") // decided, held in Hermes
	c.view("s2")
	e.still("open", "open s2") // waits for the close
	release()
	e.waitCalls("open", "open s2", "open s2")
	e.opened("s2")
	e.feed("s2", hev("approval.request", "B1", 1, approvalPayload))
	e.waitPrompt("p:ap1", protocol.PromptOpen)
	if got := e.port.OpenChats(); !slices.Equal(got, []string{"s2"}) {
		t.Errorf("Hermes holds %v", got)
	}
	time.Sleep(30 * time.Millisecond)
	if p := readJournal(t, e.j).prompts["p:ap1"]; p.State != protocol.PromptOpen {
		t.Errorf("prompt after the reopen %+v", p)
	}
}

// Review Focus 5, the own-turn case: three open chats nobody views, each
// running a turn sent from Hermelien: a fourth is refused (chatClosed
// limit), none is closed. Once one is idle, the least recently viewed idle
// one is closed for it.
func TestFourthChatRefusedWhileOwnTurnsRun(t *testing.T) {
	e := stubChatEnv(t)
	e.port.chats.page = hermes.SessionPage{Sessions: []hermes.SessionSummary{{ID: "s1"}, {ID: "s2"}, {ID: "s3"}, {ID: "s4"}}}
	c := e.chatClient()
	for i, sid := range []string{"s1", "s2", "s3"} {
		c.view(sid)
		e.opened(sid)
		id := "c" + strconv.Itoa(i)
		c.send(protocol.SendFrame{ClientID: id, AgentID: "default", SessionID: sid, Text: "go"})
		c.ack(id)
		e.clock.Advance(time.Second)
	}
	e.waitCalls("submit", "submit s1", "submit s2", "submit s3")
	c.view("") // none viewed now; all three run own turns
	c.send(protocol.ViewFrame{AgentID: "default", SessionID: "s4"})
	c.until(isChatClosed("s4", protocol.ChatLimit))
	e.still("open", "open s1", "open s2", "open s3")
	e.still("close")

	// s2's and s3's turns end: s2, viewed before s3, is closed for s5.
	for _, sid := range []string{"s3", "s2"} {
		e.feed(sid, hev("message.start", "T"+sid, 1, `{}`))
		e.feed(sid, hev("message.complete", "T"+sid, 1, `{"text":"done","status":"complete"}`))
	}
	e.flush()
	c.view("s5")
	e.waitCalls("close", "close s2")
	e.waitCalls("open", "open s1", "open s2", "open s3", "open s5")
}

// Review Focus 3: a send from a client viewing s2 lands in s2 only; another
// chats client viewing the Bot Chat gets it tagged with s2, and its Bot
// Chat (messages, status, prompts) doesn't change.
func TestSendInChatLeavesBotChatAlone(t *testing.T) {
	e := stubChatEnv(t)
	e.port.chats.page = hermes.SessionPage{Sessions: []hermes.SessionSummary{{ID: "s2", Source: "desktop"}}}
	a, b := e.chatClient(), e.chatClient()
	a.view("s2")
	b.view("")
	e.opened("s2")
	a.send(protocol.SendFrame{ClientID: "c1", AgentID: "default", SessionID: "s2", Text: "hello"})
	a.ack("c1")
	e.waitCalls("submit", "submit s2")
	e.feed("s2", hev("message.start", "B1", 1, `{}`))
	e.feed("s2", hev("approval.request", "B1", 1, approvalPayload))
	e.feed("s2", hev("message.complete", "B1", 1, `{"text":"hi","status":"complete"}`))
	got := b.until(func(f any) bool {
		for _, m := range messagesIn(f) {
			if m.ID == "a:B1" && m.State == protocol.StateComplete {
				return true
			}
		}
		return false
	})
	sawUser, sawPrompt := false, false
	for _, f := range got {
		ev, ok := f.(protocol.EventsFrame)
		if !ok {
			continue
		}
		for _, x := range ev.Events {
			if x.SessionID() != "s2" {
				t.Errorf("B got %s outside s2: %s", x.Type, x.Data)
			}
			v, _ := x.Decode()
			switch d := v.(type) {
			case protocol.Message:
				sawUser = sawUser || d.ID == "u:c1"
			case protocol.Prompt:
				sawPrompt = true
			}
		}
	}
	if !sawUser || !sawPrompt {
		t.Errorf("B saw user message %v, prompt %v", sawUser, sawPrompt)
	}
	// The Bot Chat: no message, an idle status, no prompt.
	snap, err := e.j.Snapshot(-1)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range snap.Messages {
		if m.SessionID == "" {
			t.Errorf("Bot Chat message %+v", m)
		}
	}
	for _, p := range snap.Prompts {
		if p.SessionID == "" {
			t.Errorf("Bot Chat prompt %+v", p)
		}
	}
	if len(snap.Agents) != 1 || snap.Agents[0].Status != "" {
		t.Errorf("agents %+v", snap.Agents)
	}
	if st := e.srv.idx.status("default"); st != "" {
		t.Errorf("Bot Chat status %q", st)
	}
}

// Once Run stops, nothing starts background work it no longer waits for
// (no WaitGroup Add after its Wait): a grace timer's late close only says
// it finished, and Hermes is not called; a Hermes call a client asked for
// runs at once with a done context, so it settles (a send fails).
func TestNoBackgroundWorkAfterRunStops(t *testing.T) {
	port := newStubPort(0, time.Now())
	srv := New(Config{Static: os.DirFS(t.TempDir())}, map[string]AgentPort{"default": port}, openJournal(t))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { srv.Run(ctx); close(done) }()
	cancel()
	<-done
	finished := false
	srv.closeChatLater(srv.agents["default"], "s9", func() { finished = true })
	if !finished {
		t.Error("the close never said it finished")
	}
	srv.reconcileLater(srv.agents["default"], "s9", gap{})
	srv.fetchReportsLater(srv.agents["default"])
	ran := false
	srv.goHermes(time.Second, "test", func(ctx context.Context) error {
		ran = true
		if ctx.Err() == nil {
			t.Error("a Hermes call after Run stopped has a live context")
		}
		return ctx.Err()
	})
	if !ran {
		t.Error("a Hermes call after Run stopped never settled")
	}
	srv.wg.Wait()
	if got := port.chats.calls("close"); len(got) != 0 {
		t.Errorf("Hermes called after Run stopped: %v", got)
	}
}

// A send whose submit fails starts no turn: the chat holds no own turn, so
// its grace period ends as usual (it isn't kept open, unevictable, up to the
// cap).
func TestFailedSendHoldsNoOwnTurn(t *testing.T) {
	e := stubChatEnv(t)
	e.port.chats.page = hermes.SessionPage{Sessions: []hermes.SessionSummary{{ID: "s2", Source: "desktop"}}}
	e.port.submit = func(string) error { return errors.New("boom") }
	c := e.chatClient()
	c.view("s2")
	e.opened("s2")
	c.send(protocol.SendFrame{ClientID: "c1", AgentID: "default", SessionID: "s2", Text: "go"})
	c.until(func(f any) bool { x, ok := f.(protocol.ErrorFrame); return ok && x.ClientID == "c1" })
	c.view("")
	e.clock.Advance(chatGrace)
	e.waitCalls("close", "close s2")
}
