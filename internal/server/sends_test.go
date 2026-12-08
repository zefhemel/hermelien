package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hermelien/internal/hermes"
	"hermelien/internal/journal"
	"hermelien/internal/protocol"
)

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
		return delivered(hev("session.info", "", 0, `{"running":false,"pending":[`+pending+`]}`), "e:"+pending[:9])
	}
	port.events <- info(`{"admission_id":"A1","input_id":"own-1","status":"queued","automation":false,"text":"mine"}`)
	port.events <- info(`{"admission_id":"A1","input_id":"own-1","status":"started","automation":false,"text":"mine"},` +
		`{"admission_id":"A2","input_id":"desk-1","status":"queued","automation":false,"text":"from desktop"}`)
	// Listed as queued while idle, it shows once Hermes starts it.
	port.events <- delivered(hev("message.start", "A2", 0, `{}`), "e:start-A2")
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
		out[i] = string(m.State)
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
	return hev("session.info", "", 0, `{"running":`+strconv.FormatBool(running)+`,"pending":[`+strings.Join(rows, ",")+`]}`)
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
