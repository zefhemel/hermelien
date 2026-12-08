package server

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"hermelien/internal/hermes"
	"hermelien/internal/journal"
	"hermelien/internal/protocol"
)

// queuedEnv has the bot busy and Hermelien's send q1 waiting in Hermes's
// queue as admission A1 (steerable).
func queuedEnv(t *testing.T) (*env, *fakeAgent, *client) {
	t.Helper()
	fa := newFakeAgent()
	fa.queued.Store(true)
	e := newActionEnv(t, fa, Config{}, nil)
	c := e.synced()
	e.busy(fa)
	c.send(protocol.SendFrame{ClientID: "q1", AgentID: "default", Text: "later"})
	c.ack("q1")
	started := `{"admission_id":"T1","input_id":"x","status":"started","automation":true,"text":"t"}`
	e.feed(fa, sessionInfo(true, started, pendingRow("A1", "q1", "queued", "later", "steer")))
	e.waitUpserts("u:q1", 2)
	return e, fa, c
}

func queueAction(clientID, messageID string, action protocol.QueueAction) protocol.QueueActionFrame {
	return protocol.QueueActionFrame{ClientID: clientID, AgentID: "default", MessageID: messageID, Action: action}
}

func TestQueueActionCancel(t *testing.T) {
	e, fa, c := queuedEnv(t)
	c.send(queueAction("x1", "u:q1", protocol.QueueActionCancel))
	if a := c.ack("x1"); a.Result != string(protocol.ResultDone) {
		t.Fatalf("ack %+v", a)
	}
	// Journaled before the ack, without waiting for Hermes's events.
	got := upsertsOf(t, e.j, "u:q1")
	if s := states(got); !reflect.DeepEqual(s, []string{"queued", "queued+steer", "cancelled"}) {
		t.Fatalf("states %q", s)
	}
	if last := got[len(got)-1]; last.Text != "later" || !last.CreatedAt.Equal(got[0].CreatedAt) {
		t.Fatalf("cancel changed the message: %+v", last)
	}
	if calls := fa.actionCalls(); !reflect.DeepEqual(calls, []string{"cancel A1"}) {
		t.Fatalf("calls %q", calls)
	}
	// A cancel Hermelien made is final, even against a later "complete".
	done := got[len(got)-1]
	done.State = protocol.StateComplete
	if evs, _ := e.srv.hub.upsertUser([]protocol.Event{protocol.MessageUpserted(done)}, sentNow); len(evs) != 0 {
		t.Fatalf("own cancel overridden: %+v", evs)
	}
	// Hermes's own news of it changes nothing.
	e.feed(fa, hev("message.complete", "A1", 0, `{"outcome":"cancelled"}`))
	e.feed(fa, sessionInfo(true, `{"admission_id":"T1","input_id":"x","status":"started","automation":true,"text":"t"}`))
	e.feed(fa, hev("message.complete", "T1", 1, `{"text":"done","status":"complete"}`))
	e.waitJournal("idle", func(journaled) bool { return e.srv.idx.status("default") == "" })
	if n := len(upsertsOf(t, e.j, "u:q1")); n != 3 {
		t.Errorf("%d upserts after Hermes's news", n)
	}
}

func TestQueueActionSteer(t *testing.T) {
	e, fa, c := queuedEnv(t)
	c.send(queueAction("x1", "u:q1", protocol.QueueActionSteer))
	if a := c.ack("x1"); a.Result != string(protocol.ResultDone) {
		t.Fatalf("ack %+v", a)
	}
	if s := states(upsertsOf(t, e.j, "u:q1")); !reflect.DeepEqual(s, []string{"queued", "queued+steer", "steering"}) {
		t.Fatalf("states %q", s)
	}
	if calls := fa.actionCalls(); !reflect.DeepEqual(calls, []string{"steer A1"}) {
		t.Fatalf("calls %q", calls)
	}
	// Hermes lists it steering, then the turn takes it.
	started := `{"admission_id":"T1","input_id":"x","status":"started","automation":true,"text":"t"}`
	e.feed(fa, sessionInfo(true, started, `{"admission_id":"A1","input_id":"q1","status":"queued","steering":true,"automation":false,"text":"later"}`))
	e.feed(fa, sessionInfo(true, started))
	got := e.waitUpserts("u:q1", 4)
	if s := states(got); !reflect.DeepEqual(s, []string{"queued", "queued+steer", "steering", "complete"}) {
		t.Fatalf("states %q", s)
	}
	// Sent when the turn took it: it is re-stamped then, so it sits after
	// what came before the steer took effect (live and after a reload).
	if !got[3].CreatedAt.After(got[2].CreatedAt) {
		t.Errorf("consumed steer kept its send time %v (sent %v)", got[3].CreatedAt, got[2].CreatedAt)
	}
}

func TestQueueActionRefusals(t *testing.T) {
	e, fa, c := queuedEnv(t)
	for i, tc := range []struct {
		res    hermes.QueueResult
		result protocol.QueueResult
		err    string
	}{
		{hermes.QueueStarted, protocol.ResultStarted, "It already started."},
		{hermes.QueueGone, protocol.ResultGone, ""},
		{hermes.QueueUnavailable, protocol.ResultUnavailable, "It can't take that right now."},
	} {
		fa.mu.Lock()
		fa.queueRes = tc.res
		fa.mu.Unlock()
		id := fmt.Sprintf("r%d", i)
		c.send(queueAction(id, "u:q1", protocol.QueueActionSteer))
		if a := c.ack(id); a.Result != string(tc.result) {
			t.Fatalf("%s: ack %+v", tc.res, a)
		}
		if tc.err != "" {
			if x := c.errorFrame(id); x.Message != tc.err {
				t.Fatalf("%s: error %+v", tc.res, x)
			}
		} else {
			c.quiet(100*time.Millisecond, errorOf(id))
		}
	}
	// Refusals leave the message as it was.
	if s := states(upsertsOf(t, e.j, "u:q1")); !reflect.DeepEqual(s, []string{"queued", "queued+steer"}) {
		t.Fatalf("states %q", s)
	}
	n := len(fa.actionCalls())

	// Unknown, or not waiting: Hermes is not asked.
	c.send(queueAction("u1", "u:nope", protocol.QueueActionCancel))
	if x := c.errorFrame("u1"); x.Message != errCopyBadTask {
		t.Errorf("unknown message: %+v", x)
	}
	c.send(queueAction("u2", "a:A1", protocol.QueueActionCancel))
	if x := c.errorFrame("u2"); x.Message != errCopyBadTask {
		t.Errorf("not a user message: %+v", x)
	}
	e.feed(fa, hev("message.complete", "T1", 1, `{"text":"done","status":"complete"}`))
	e.feed(fa, hev("message.start", "A1", 2, `{}`))
	e.waitUpserts("u:q1", 3)
	c.send(queueAction("u3", "u:q1", protocol.QueueActionCancel))
	if x := c.errorFrame("u3"); x.Message != "It already started." {
		t.Errorf("started message: %+v", x)
	}
	if got := fa.actionCalls(); len(got) != n {
		t.Fatalf("hermes asked: %q", got[n:])
	}
}

func TestQueueActionIdempotent(t *testing.T) {
	e, fa, c := queuedEnv(t)
	// Twice at once (a repeat while in flight is told the outcome once),
	// then again once it is done.
	c.send(queueAction("x1", "u:q1", protocol.QueueActionCancel))
	c.send(queueAction("x1", "u:q1", protocol.QueueActionCancel))
	if a := c.ack("x1"); a.Result != string(protocol.ResultDone) {
		t.Fatalf("ack %+v", a)
	}
	c.send(queueAction("x1", "u:q1", protocol.QueueActionCancel))
	if a := c.ack("x1"); a.Result != string(protocol.ResultDone) {
		t.Fatalf("ack %+v", a)
	}
	// A later repeat (another connection) too.
	c2 := e.synced()
	c2.send(queueAction("x1", "u:q1", protocol.QueueActionCancel))
	if a := c2.ack("x1"); a.Result != string(protocol.ResultDone) {
		t.Fatalf("repeat ack %+v", a)
	}
	if calls := fa.actionCalls(); !reflect.DeepEqual(calls, []string{"cancel A1"}) {
		t.Fatalf("calls %q", calls)
	}
	if n := len(upsertsOf(t, e.j, "u:q1")); n != 3 {
		t.Errorf("%d upserts", n)
	}
}

// journalUser is a user message as journaled by an earlier run.
func journalUser(t *testing.T, j *journal.Journal, clientID string, state protocol.MessageState, at time.Time) {
	t.Helper()
	m := protocol.Message{ID: "u:" + clientID, AgentID: "default", ClientID: clientID, Role: protocol.RoleUser,
		Text: "text of " + clientID, State: state, CreatedAt: at}
	if _, err := j.Append(protocol.MessageUpserted(m)); err != nil {
		t.Fatal(err)
	}
}

// resumeAfterGap is the first resume after a (re)start: Hermes's queue as it
// is now.
func resumeAfterGap(rows ...hermes.PendingAdmission) hermes.Event {
	rows = append([]hermes.PendingAdmission{{AdmissionID: "T1", InputID: "x", Status: "started", Automation: true, Text: "t"}}, rows...)
	return hermes.Event{Body: hermes.ResumeSnapshot{Gap: true, Running: true, Pending: rows}}
}

// Messages that waited when Hermelien stopped: the ones Hermes no longer
// lists ran (or were steered in) meanwhile and are complete; the ones still
// listed keep waiting and can be cancelled as before.
func TestRestartSettlesStaleQueued(t *testing.T) {
	fa := newFakeAgent()
	at := time.Now().Add(-time.Hour).UTC()
	e := newActionEnv(t, fa, Config{}, func(j *journal.Journal) {
		journalUser(t, j, "q-stale", protocol.StateQueued, at)
		journalUser(t, j, "q-steer", protocol.StateSteering, at.Add(time.Second))
		journalUser(t, j, "q-live", protocol.StateQueued, at.Add(2*time.Second))
	})
	c := e.synced()
	e.feed(fa, resumeAfterGap(hermes.PendingAdmission{AdmissionID: "A2", InputID: "q-live", Status: "queued", Text: "text of q-live", Controls: []string{"steer"}}))

	for _, id := range []string{"u:q-stale", "u:q-steer"} {
		got := e.waitUpserts(id, 2)
		if last := got[len(got)-1]; last.State != protocol.StateComplete || last.Text != "text of "+id[2:] || !last.CreatedAt.Equal(got[0].CreatedAt) {
			t.Fatalf("%s: %+v", id, last)
		}
	}
	if s := states(e.waitUpserts("u:q-live", 2)); !reflect.DeepEqual(s, []string{"queued", "queued+steer"}) {
		t.Fatalf("still waiting: %q", s)
	}

	c.send(queueAction("x1", "u:q-live", protocol.QueueActionCancel))
	if a := c.ack("x1"); a.Result != string(protocol.ResultDone) {
		t.Fatalf("ack %+v", a)
	}
	if calls := fa.actionCalls(); !reflect.DeepEqual(calls, []string{"cancel A2"}) {
		t.Fatalf("calls %q", calls)
	}
	if s := states(upsertsOf(t, e.j, "u:q-live")); !reflect.DeepEqual(s, []string{"queued", "queued+steer", "cancelled"}) {
		t.Fatalf("cancelled: %q", s)
	}
	for _, id := range []string{"u:q-stale", "u:q-steer"} {
		if n := len(upsertsOf(t, e.j, id)); n != 2 {
			t.Errorf("%s: %d upserts", id, n)
		}
	}
}

// A cancelled the translator reported (the row left Hermes's list without a
// start) is not final: Hermes listing it as started later makes it complete.
func TestReportedCancelYieldsToComplete(t *testing.T) {
	fa := newFakeAgent()
	e := newActionEnv(t, fa, Config{}, func(j *journal.Journal) {
		journalUser(t, j, "desk-c", protocol.StateCancelled, time.Now().Add(-time.Minute).UTC())
	})
	e.feed(fa, resumeAfterGap(hermes.PendingAdmission{AdmissionID: "A3", InputID: "desk-c", Status: "started", Text: "text of desk-c"}))
	got := e.waitUpserts("u:desk-c", 2)
	if s := states(got); !reflect.DeepEqual(s, []string{"cancelled", "complete"}) {
		t.Fatalf("states %q", s)
	}
}

// sentNow reports every message as just sent.
func sentNow(string) (time.Time, bool) { return time.Now().UTC(), true }

// upsertUser takes the moment a waiting message was sent only when it was seen
// being sent (queued or steering → complete); other changes, and a completion
// a gap left unseen, keep the journaled time.
func TestMergeUserRestampsSentWaiting(t *testing.T) {
	e, _, _ := queuedEnv(t)
	j, ok := e.srv.idx.userMessage("u:q1")
	if !ok || j.State != protocol.StateQueued {
		t.Fatalf("journaled %+v", j)
	}
	later := j.CreatedAt.Add(time.Hour)
	notSent := func(string) (time.Time, bool) { return time.Time{}, false }
	sent := func(string) (time.Time, bool) { return later, true }
	merge := func(m protocol.Message, at func(string) (time.Time, bool)) protocol.Message {
		t.Helper()
		evs, err := e.srv.hub.upsertUser([]protocol.Event{protocol.MessageUpserted(m)}, at)
		if err != nil {
			t.Fatal(err)
		}
		if len(evs) != 1 {
			t.Fatalf("merge of %+v dropped", m)
		}
		return decodeMessage(t, evs[0])
	}
	up := j
	up.CreatedAt, up.CanSteer = later.Add(time.Minute), false
	if m := merge(up, sent); !m.CreatedAt.Equal(j.CreatedAt) {
		t.Errorf("a still-queued change moved the time to %v", m.CreatedAt)
	}
	// Completed after a gap: it keeps its time, before the reply the
	// transcript brings.
	up.State = protocol.StateComplete
	gapped := merge(up, notSent)
	if gapped.State != protocol.StateComplete || !gapped.CreatedAt.Equal(j.CreatedAt) {
		t.Errorf("after a gap %+v, want its time %v kept", gapped, j.CreatedAt)
	}
}

func TestMergeUserTakesSendTime(t *testing.T) {
	e, _, _ := queuedEnv(t)
	j, _ := e.srv.idx.userMessage("u:q1")
	later := j.CreatedAt.Add(time.Hour)
	up := j
	up.State, up.CanSteer = protocol.StateComplete, false
	evs, err := e.srv.hub.upsertUser([]protocol.Event{protocol.MessageUpserted(up)}, func(id string) (time.Time, bool) {
		return later, id == "u:q1"
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 {
		t.Fatalf("send dropped: %v", evs)
	}
	if m := decodeMessage(t, evs[0]); m.State != protocol.StateComplete || !m.CreatedAt.Equal(later) || m.Text != "later" {
		t.Errorf("sent %+v, want complete at %v", m, later)
	}
}

func decodeMessage(t *testing.T, e protocol.Event) protocol.Message {
	t.Helper()
	v, err := e.Decode()
	if err != nil {
		t.Fatal(err)
	}
	m, ok := v.(protocol.Message)
	if !ok {
		t.Fatalf("not a message: %T", v)
	}
	return m
}

// A waiting message whose run a gap hid completes with its own time, so it
// stays before the reply the transcript brings (as settleStaleWaiting does
// for the ones the translator never followed).
func TestGapCompletedWaitingKeepsItsTime(t *testing.T) {
	e, fa, _ := queuedEnv(t)
	first := upsertsOf(t, e.j, "u:q1")[0]
	time.Sleep(5 * time.Millisecond)
	e.feed(fa, resumeAfterGap())
	got := e.waitUpserts("u:q1", 3)
	last := got[len(got)-1]
	if last.State != protocol.StateComplete || !last.CreatedAt.Equal(first.CreatedAt) {
		t.Fatalf("after the gap %+v, want complete at %v", last, first.CreatedAt)
	}
}
