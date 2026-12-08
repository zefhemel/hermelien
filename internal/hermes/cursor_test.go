package hermes

import (
	"testing"
	"time"
)

func seqEvent(epoch string, seq int64) sessionEvent {
	return sessionEvent{Type: "message.delta", ReplayEpoch: epoch, Seq: seq}
}

func TestCursorDedupes(t *testing.T) {
	c := newCursor()
	for _, step := range []struct {
		ev      sessionEvent
		deliver bool
		pos     string
	}{
		{seqEvent("e1", 1), true, "e1:1"}, // the first epoch seen is adopted
		{seqEvent("e1", 2), true, "e1:2"},
		{seqEvent("e1", 2), false, ""},    // duplicate
		{seqEvent("e1", 1), false, ""},    // older
		{seqEvent("", 3), true, "e1:3"},   // no epoch: the current one
		{seqEvent("", 0), true, ""},       // unsequenced: always, without a position
		{seqEvent("e1", 5), true, "e1:5"}, // a hole is delivered (fillDue handles holes)
		{seqEvent("e1", 4), false, ""},    // too late
	} {
		deliver, resync := c.observe(step.ev)
		if deliver != step.deliver || resync {
			t.Fatalf("observe(%+v) = %v, %v; want %v, false", step.ev, deliver, resync, step.deliver)
		}
		if deliver {
			if got := c.position(step.ev); got != step.pos {
				t.Errorf("position(%+v) = %q, want %q", step.ev, got, step.pos)
			}
		}
	}
}

func TestCursorEpochChangeResyncs(t *testing.T) {
	c := newCursor()
	c.observe(seqEvent("e1", 40))
	c.takeGap()
	deliver, resync := c.observe(seqEvent("e2", 3))
	if !deliver || !resync {
		t.Fatalf("observe on a new epoch = %v, %v; want true, true", deliver, resync)
	}
	if c.epoch != "e2" || c.lastSeq != 3 || !c.gap {
		t.Errorf("cursor after epoch change = %+v", c)
	}
	if got := c.position(seqEvent("e2", 3)); got != "e2:3" {
		t.Errorf("position = %q", got)
	}
	if deliver, resync := c.observe(seqEvent("e2", 3)); deliver || resync {
		t.Errorf("repeat on the new epoch = %v, %v; want false, false", deliver, resync)
	}
}

func TestCursorFillDue(t *testing.T) {
	c := newCursor()
	t0 := time.Unix(1000, 0)
	if c.fillDue(seqEvent("e1", 9), t0) {
		t.Error("fill due before any position")
	}
	c.observe(seqEvent("e1", 5))
	if c.fillDue(seqEvent("e1", 6), t0) {
		t.Error("fill due for the next event")
	}
	if c.fillDue(seqEvent("e2", 9), t0) {
		t.Error("fill due across epochs (that is a resync)")
	}
	if !c.fillDue(seqEvent("e1", 7), t0) {
		t.Fatal("no fill for a hole")
	}
	if c.fillDue(seqEvent("", 8), t0.Add(500*time.Millisecond)) {
		t.Error("second fill within a second")
	}
	if !c.fillDue(seqEvent("", 8), t0.Add(1500*time.Millisecond)) {
		t.Error("no fill a second later")
	}
}

func TestCursorResumeAndGap(t *testing.T) {
	c := newCursor()
	if !c.takeGap() || c.takeGap() {
		t.Fatal("a new cursor reports one gap")
	}
	if resync, replay := c.resumed("e1", 10); resync || replay || c.epoch != "e1" || c.lastSeq != 10 {
		t.Fatalf("first resume = %v, %v, %+v; want adopted position", resync, replay, c)
	}
	if resync, replay := c.resumed("e1", 10); resync || replay {
		t.Errorf("resume at our position = %v, %v", resync, replay)
	}
	if resync, replay := c.resumed("e1", 12); resync || !replay {
		t.Errorf("resume ahead = %v, %v; want a replay", resync, replay)
	}
	if resync, replay := c.resumed("", 12); resync || !replay {
		t.Errorf("resume ahead without an epoch = %v, %v; want a replay", resync, replay)
	}
	if resync, _ := c.resumed("e2", 1); !resync {
		t.Error("resume on another epoch did not resync")
	}
	c.reset("e2", 1)
	if !c.gap || c.epoch != "e2" || c.lastSeq != 1 {
		t.Errorf("reset = %+v", c)
	}
	if !c.takeGap() {
		t.Error("reset did not report a gap")
	}
}

func TestCursorStale(t *testing.T) {
	c := newCursor()
	c.reset("e1", 4)
	for _, tc := range []struct {
		snapshot bool
		epoch    string
		want     bool
	}{
		{false, "e1", false},
		{false, "", false},
		{false, "e2", true},
		{true, "e1", true},
	} {
		if got := c.stale(tc.snapshot, tc.epoch); got != tc.want {
			t.Errorf("stale(%v, %q) = %v, want %v", tc.snapshot, tc.epoch, got, tc.want)
		}
	}
}
