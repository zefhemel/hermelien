package translate

import (
	"fmt"
	"testing"
	"time"

	"hermelien/internal/hermes"
	"hermelien/internal/protocol"
)

// queueClock is an inputQueue whose clock the test moves.
func queueClock() (*inputQueue, *time.Time) {
	clock := fixedNow
	return newInputQueue("default", "", func() time.Time { return clock }), &clock
}

func row(adm, id, status string, steering bool, text string, controls ...string) hermes.PendingAdmission {
	return hermes.PendingAdmission{AdmissionID: adm, InputID: id, Status: status, Steering: steering, Text: text, Controls: controls}
}

// list runs one listing (listed then unlisted), as the translator does.
func list(q *inputQueue, idle, gap bool, rows ...hermes.PendingAdmission) []protocol.Event {
	ev := q.listed(rows, idle, gap)
	return append(ev, q.unlisted(gap)...)
}

func only(t *testing.T, evs []protocol.Event) protocol.Message {
	t.Helper()
	ms := messages(t, evs)
	if len(ms) != 1 {
		t.Fatalf("want one upsert, got %+v", ms)
	}
	return ms[0]
}

func wantPhase(t *testing.T, q *inputQueue, id string, p inputPhase) {
	t.Helper()
	if in, _ := q.inputs.get(id); in == nil || in.phase != p {
		t.Fatalf("input %q: %+v, want phase %d", id, in, p)
	}
}

// An idle send is listed as queued for an instant: hidden (no upsert); its
// start sends it without a witnessed time, keeping its own.
func TestInputIdleSendHiddenThenStarted(t *testing.T) {
	q, clock := queueClock()
	if evs := list(q, true, false, row("A", "a", "queued", false, "hi", "steer")); len(evs) != 0 {
		t.Fatalf("hidden send emitted %v", evs)
	}
	wantPhase(t, q, "a", phaseHidden)
	if q.live("A") == nil {
		t.Fatal("a hidden input is live")
	}
	*clock = fixedNow.Add(time.Minute)
	m := only(t, q.started("A", *clock))
	if m.State != protocol.StateComplete || m.Text != "hi" || !m.CreatedAt.Equal(fixedNow) || m.CanSteer {
		t.Fatalf("started hidden send %+v", m)
	}
	wantPhase(t, q, "a", phaseSent)
	if _, ok := q.sentAt(UserMessageID("a")); ok {
		t.Error("a hidden send was reported as witnessed")
	}
	if q.live("A") != nil {
		t.Error("a sent input is still live")
	}
	if evs := q.started("A", *clock); len(evs) != 0 {
		t.Errorf("second start emitted %v", evs)
	}
}

// A hidden send that leaves the list was taken by Hermes: sent, not cancelled.
func TestInputIdleSendHiddenThenUnlisted(t *testing.T) {
	q, _ := queueClock()
	list(q, true, false, row("A", "a", "queued", false, "hi"))
	m := only(t, list(q, true, false))
	if m.State != protocol.StateComplete {
		t.Fatalf("unlisted hidden send %+v", m)
	}
	wantPhase(t, q, "a", phaseSent)
}

// A hidden send listed again as queued while a turn runs is shown waiting.
func TestInputHiddenThenQueuedWhileBusy(t *testing.T) {
	q, _ := queueClock()
	list(q, true, false, row("A", "a", "queued", false, "hi", "steer"))
	m := only(t, list(q, false, false, row("A", "a", "queued", false, "hi", "steer")))
	if m.State != protocol.StateQueued || !m.CanSteer {
		t.Fatalf("queued %+v", m)
	}
}

// A queued message that starts takes its start time as witnessed.
func TestInputQueuedThenStarted(t *testing.T) {
	q, clock := queueClock()
	m := only(t, list(q, false, false, row("A", "a", "queued", false, "hi")))
	if m.State != protocol.StateQueued || m.CanSteer || m.ID != UserMessageID("a") || m.ClientID != "a" || m.Role != protocol.RoleUser {
		t.Fatalf("queued %+v", m)
	}
	if evs := list(q, false, false, row("A", "a", "queued", false, "hi")); len(evs) != 0 {
		t.Errorf("unchanged listing emitted %v", evs)
	}
	*clock = fixedNow.Add(time.Minute)
	m = only(t, q.started("A", *clock))
	if m.State != protocol.StateComplete || !m.CreatedAt.Equal(*clock) {
		t.Fatalf("started %+v", m)
	}
	if at, ok := q.sentAt(UserMessageID("a")); !ok || !at.Equal(*clock) {
		t.Errorf("sentAt = %v, %v", at, ok)
	}
	// A terminal input ignores later listings.
	if evs := list(q, false, false, row("A", "a", "queued", false, "hi")); len(evs) != 0 {
		t.Errorf("listing a sent input emitted %v", evs)
	}
}

// A steering message that leaves the list was taken by the running turn.
func TestInputSteeringThenUnlisted(t *testing.T) {
	q, clock := queueClock()
	list(q, false, false, row("A", "a", "queued", false, "hi", "steer"))
	m := only(t, list(q, false, false, row("A", "a", "queued", true, "hi")))
	if m.State != protocol.StateSteering || m.CanSteer {
		t.Fatalf("steering %+v", m)
	}
	*clock = fixedNow.Add(time.Minute)
	m = only(t, list(q, false, false))
	if m.State != protocol.StateComplete || !m.CreatedAt.Equal(*clock) {
		t.Fatalf("taken steer %+v", m)
	}
	if _, ok := q.sentAt(UserMessageID("a")); !ok {
		t.Error("a taken steer is not witnessed")
	}
}

// A queued message completed as steered is sent, witnessed.
func TestInputSettledSteered(t *testing.T) {
	q, clock := queueClock()
	list(q, false, false, row("A", "a", "queued", false, "hi"))
	*clock = fixedNow.Add(time.Minute)
	handled, evs := q.settled("A", hermes.OutcomeSteered, 0)
	if !handled {
		t.Fatal("steered completion not handled")
	}
	if m := only(t, evs); m.State != protocol.StateComplete || !m.CreatedAt.Equal(*clock) {
		t.Fatalf("steered %+v", m)
	}
	// A steered completion of an unknown admission is still no turn.
	if handled, evs := q.settled("Z", hermes.OutcomeSteered, 3); !handled || len(evs) != 0 {
		t.Errorf("unknown steered = %v, %v", handled, evs)
	}
}

// Cancelled while waiting: by the queue's completion (any generation) or by
// leaving the list. It keeps its time.
func TestInputCancelledWhileWaiting(t *testing.T) {
	q, clock := queueClock()
	list(q, false, false, row("A", "a", "queued", false, "one"), row("B", "b", "queued", false, "two"))
	*clock = fixedNow.Add(time.Minute)
	handled, evs := q.settled("A", hermes.OutcomeCancelled, 7)
	if !handled {
		t.Fatal("cancel of a waiting input not handled")
	}
	if m := only(t, evs); m.State != protocol.StateCancelled || !m.CreatedAt.Equal(fixedNow) {
		t.Fatalf("cancelled %+v", m)
	}
	wantPhase(t, q, "a", phaseCancelled)
	m := only(t, list(q, false, false))
	if m.ID != UserMessageID("b") || m.State != protocol.StateCancelled || !m.CreatedAt.Equal(fixedNow) {
		t.Fatalf("unlisted queued %+v", m)
	}
	if _, ok := q.sentAt(UserMessageID("b")); ok {
		t.Error("a cancelled input is reported as sent")
	}
}

// Cancelled after its turn started: a completion of a turn that ran
// (generation) is not the queue's; one without a generation is, and changes
// nothing.
func TestInputCancelledAfterStart(t *testing.T) {
	q, _ := queueClock()
	list(q, false, false, row("A", "a", "queued", false, "hi"))
	q.started("A", fixedNow)
	if handled, evs := q.settled("A", hermes.OutcomeCancelled, 7); handled || evs != nil {
		t.Errorf("cancel of a started turn = %v, %v", handled, evs)
	}
	if handled, evs := q.settled("A", hermes.OutcomeCancelled, 0); !handled || len(evs) != 0 {
		t.Errorf("generation-less cancel = %v, %v", handled, evs)
	}
	wantPhase(t, q, "a", phaseSent)
	// Completed or failed outcomes are never the queue's.
	if handled, _ := q.settled("A", hermes.OutcomeCompleted, 0); handled {
		t.Error("completed outcome handled by the queue")
	}
}

// After a gap, inputs that left the list are sent, keeping their time and
// not witnessed; one listed as started is not stamped either. Without a gap
// one listed as started is stamped now.
func TestInputGapAndListedStarted(t *testing.T) {
	q, clock := queueClock()
	list(q, false, false, row("A", "a", "queued", false, "one"), row("B", "b", "queued", false, "two"), row("C", "c", "queued", false, "three"))
	*clock = fixedNow.Add(time.Hour)
	ms := messages(t, list(q, false, true, row("B", "b", "started", false, "two"), row("C", "c", "queued", false, "three")))
	if len(ms) != 2 {
		t.Fatalf("after the gap %+v", ms)
	}
	for _, m := range ms {
		if m.State != protocol.StateComplete || !m.CreatedAt.Equal(fixedNow) {
			t.Errorf("after the gap %+v", m)
		}
		if _, ok := q.sentAt(m.ID); ok {
			t.Errorf("%s reported as witnessed", m.ID)
		}
	}
	*clock = fixedNow.Add(2 * time.Hour)
	m := only(t, list(q, false, false, row("C", "c", "started", false, "three")))
	if m.State != protocol.StateComplete || !m.CreatedAt.Equal(*clock) {
		t.Fatalf("listed started %+v", m)
	}
	if at, ok := q.sentAt(UserMessageID("c")); !ok || !at.Equal(*clock) {
		t.Errorf("sentAt = %v, %v", at, ok)
	}
}

// Rows that are not user messages are not followed.
func TestInputIgnoredRows(t *testing.T) {
	q, _ := queueClock()
	auto := row("A", "a", "queued", false, "wake")
	auto.Automation = true
	kind := row("B", "b", "queued", false, "x")
	kind.DisplayKind = "notice"
	if evs := list(q, false, false, auto, kind, row("C", "", "queued", false, "x"), row("D", "d", "queued", false, "  ")); len(evs) != 0 {
		t.Fatalf("ignored rows emitted %v", evs)
	}
	if q.inputs.len() != 0 {
		t.Errorf("followed %v", q.inputs.byKey)
	}
}

// The queue remembers at most inputMemory inputs that left the queue (the
// registry keeps the ones still waiting).
func TestInputMemoryBound(t *testing.T) {
	q, _ := queueClock()
	for i := range inputMemory + 1 {
		id := fmt.Sprint("i", i)
		q.set(q.add(id, "adm"+id), phaseSent)
	}
	if q.inputs.len() != inputMemory || len(q.byAdmission) != inputMemory || len(q.inputs.order) != inputMemory {
		t.Errorf("remembered %d/%d/%d", q.inputs.len(), len(q.byAdmission), len(q.inputs.order))
	}
}
