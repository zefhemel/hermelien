package hermes

import (
	"strconv"
	"time"
)

// cursor is one chat's stream position (the Bot Chat's, or an open chat's:
// replay epochs differ per session): the replay epoch and the last
// delivered sequence number. It decides which events are new, when the
// stream lost continuity (resync) and when a hole is worth filling from the
// replay ring. It does no I/O; the Agent acts on its answers.
type cursor struct {
	epoch    string
	lastSeq  int64
	lastFill time.Time // last gap fill, to fill at most once a second
	// gap: events may have been missed since the last resume (set at start
	// and by reset; reported and cleared by takeGap).
	gap bool
}

func newCursor() cursor { return cursor{gap: true} }

// observe takes ev's sequence number into account. deliver reports whether
// ev is new (unsequenced events always are); resync reports that ev's epoch
// replaced ours, so continuity is lost (the cursor has moved to ev).
func (c *cursor) observe(ev sessionEvent) (deliver, resync bool) {
	if ev.Seq <= 0 {
		return true, false
	}
	if ev.ReplayEpoch != "" && c.epoch != "" && ev.ReplayEpoch != c.epoch {
		// The session's replay ring was reset (e.g. gateway restart
		// without a persisted ring).
		c.reset(ev.ReplayEpoch, ev.Seq-1)
		resync = true
	}
	if ev.ReplayEpoch != "" && c.epoch == "" {
		c.epoch = ev.ReplayEpoch
	}
	if ev.Seq <= c.lastSeq {
		return false, resync
	}
	c.lastSeq = ev.Seq
	return true, resync
}

// since is the position to replay after: the epoch ("" before the first
// resume) and the last delivered sequence number.
func (c *cursor) since() (epoch string, seq int64) { return c.epoch, c.lastSeq }

// position is a delivered ev's replay position "<epoch>:<seq>" ("" for an
// unsequenced event).
func (c *cursor) position(ev sessionEvent) string {
	if ev.Seq <= 0 {
		return ""
	}
	return c.epoch + ":" + strconv.FormatInt(ev.Seq, 10)
}

// fillDue reports whether live ev skipped events of our epoch that the replay
// ring should fill, at most once a second; a true answer starts that second.
func (c *cursor) fillDue(ev sessionEvent, now time.Time) bool {
	if ev.Seq <= c.lastSeq+1 || c.lastSeq <= 0 || (ev.ReplayEpoch != "" && ev.ReplayEpoch != c.epoch) ||
		now.Sub(c.lastFill) <= time.Second {
		return false
	}
	c.lastFill = now
	return true
}

// reset moves the cursor to (epoch, seq) after a loss of continuity. An
// empty epoch means "take the position from the next resume".
func (c *cursor) reset(epoch string, seq int64) {
	c.epoch, c.lastSeq = epoch, seq
	c.gap = true
}

// resumed takes session.resume's position. A first position is adopted;
// otherwise resync reports another epoch, and replay events that landed
// after ours.
func (c *cursor) resumed(epoch string, last int64) (resync, replay bool) {
	switch {
	case c.epoch == "":
		c.epoch, c.lastSeq = epoch, last
	case epoch != "" && epoch != c.epoch:
		return true, false
	case last > c.lastSeq:
		return false, true
	}
	return false, false
}

// stale reports whether a session.events.since answer cannot continue our
// position: the ring wants a snapshot, or it is another epoch.
func (c *cursor) stale(snapshotRequired bool, epoch string) bool {
	return snapshotRequired || (epoch != "" && epoch != c.epoch)
}

// takeGap reports whether events may have been missed since the last call,
// and clears it.
func (c *cursor) takeGap() bool {
	g := c.gap
	c.gap = false
	return g
}
