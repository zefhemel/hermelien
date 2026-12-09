package translate

import (
	"strings"
	"testing"
	"time"

	"hermelien/internal/hermes"
	"hermelien/internal/protocol"
)

// fakeJournal is a JournalView over a list of journaled messages (the latest
// upsert of each wins), read as the server's index reads the journal.
type fakeJournal struct {
	msgs  map[string]protocol.Message
	order []string
}

func newFakeJournal(ms ...protocol.Message) *fakeJournal {
	j := &fakeJournal{msgs: map[string]protocol.Message{}}
	for _, m := range ms {
		j.put(m)
	}
	return j
}

func (j *fakeJournal) put(m protocol.Message) {
	if _, ok := j.msgs[m.ID]; !ok {
		j.order = append(j.order, m.ID)
	}
	j.msgs[m.ID] = m
}

// journal adds the messages of events, as the server journals them.
func (j *fakeJournal) journal(t *testing.T, events []protocol.Event) {
	t.Helper()
	for _, m := range messages(t, events) {
		j.put(m)
	}
}

func (j *fakeJournal) SentUserAt(id string) (time.Time, bool) {
	m, ok := j.msgs[id]
	return m.CreatedAt, ok
}

func (j *fakeJournal) ReplyKnown(text string) bool {
	for _, m := range j.msgs {
		if m.Role == protocol.RoleAgent && isReply(m) && m.Text != "" &&
			strings.TrimSpace(m.Text) == strings.TrimSpace(text) {
			return true
		}
	}
	return false
}

// isReply: what the server index counts as a reply (a chat agent message
// that is finished and not silent).
func isReply(m protocol.Message) bool {
	return m.Role != protocol.RoleUser && m.Kind == "" && m.State != protocol.StateStreaming && m.State != protocol.StateSilent
}

func (j *fakeJournal) AnsweredBetween(from, to time.Time) bool {
	for _, m := range j.msgs {
		if isReply(m) &&
			!m.CreatedAt.Before(from) && (to.IsZero() || m.CreatedAt.Before(to)) {
			return true
		}
	}
	return false
}

func (j *fakeJournal) NextSentUser(after time.Time) (time.Time, bool) {
	var next time.Time
	for _, m := range j.msgs {
		sent := m.State == protocol.StateComplete || m.State == protocol.StateFailed
		if m.Role == protocol.RoleUser && sent && m.CreatedAt.After(after) && (next.IsZero() || m.CreatedAt.Before(next)) {
			next = m.CreatedAt
		}
	}
	return next, !next.IsZero()
}

// MachineRowAt is the server's rule: a journaled copy of machine row m (same
// kind, title and text, another id) within 15 minutes of it.
func (j *fakeJournal) MachineRowAt(m protocol.Message) (time.Time, bool) {
	for _, o := range j.msgs {
		d := o.CreatedAt.Sub(m.CreatedAt)
		if m.Kind != "" && o.AgentID == m.AgentID && o.Kind == m.Kind && o.Title == m.Title && o.Text == m.Text &&
			o.ID != m.ID && d <= 15*time.Minute && d >= -15*time.Minute {
			return o.CreatedAt, true
		}
	}
	return time.Time{}, false
}

func (j *fakeJournal) HasMessage(id string) bool {
	_, ok := j.msgs[id]
	return ok
}

func rawRow(id, role, text string, at time.Time, submission string) hermes.RawMessage {
	return hermes.RawMessage{ID: id, Role: role, Text: text, CreatedAt: at, SubmissionID: submission}
}

func ids(ms []protocol.Message) string {
	var out []string
	for _, m := range ms {
		out = append(out, m.ID)
	}
	return strings.Join(out, " ")
}

var resumed = map[string]bool{} // a resume listing nothing pending

// Hermelien was down while the Bot Chat went on in Hermes Desktop (another
// client's prompt and its reply): what the transcript has that the journal
// lacks is journaled, once. Another gap: nothing new, nothing twice.
// (Was server TestGapIsReconciledFromTranscript.)
func TestReconcileGapDoubleGap(t *testing.T) {
	base := fixedNow.Add(-time.Hour)
	rows := FromHistory("default", []hermes.RawMessage{
		rawRow("1", "user", "hi", base, "old"),
		rawRow("2", "assistant", "hello", base.Add(time.Second), ""),
		rawRow("3", "user", "from desktop", base.Add(time.Minute), "desk-9"),
		rawRow("4", "assistant", "desktop reply", base.Add(time.Minute+time.Second), ""),
	})
	j := newFakeJournal(rows[:2]...)
	tr := newTest()
	evs := tr.ReconcileGap(rows, nil, resumed, tr.GapMark(), j)
	got := messages(t, evs)
	if ids(got) != "r:3 r:4" || got[0].Text != "from desktop" || got[1].Text != "desktop reply" {
		t.Fatalf("reconciled %+v", got)
	}
	j.journal(t, evs)
	if evs := tr.ReconcileGap(rows, nil, nil, tr.GapMark(), j); len(evs) != 0 {
		t.Fatalf("second gap journaled %v", evs)
	}
}

// Another client's prompt the translator already journaled (from the
// session's pending list, under its clientId) is not journaled again as a
// transcript copy, and its journaled reply keeps the transcript's out.
func TestReconcileGapKnowsAnotherClientsPrompt(t *testing.T) {
	base := fixedNow.Add(-time.Hour)
	rows := FromHistory("default", []hermes.RawMessage{
		rawRow("3", "user", "from desktop", base, "desk-1"),
		rawRow("4", "assistant", "desktop reply, then more", base.Add(time.Second), ""),
	})
	j := newFakeJournal(
		protocol.Message{ID: UserMessageID("desk-1"), AgentID: "default", ClientID: "desk-1", Role: protocol.RoleUser, Text: "from desktop", State: protocol.StateComplete, CreatedAt: base.Add(-time.Second)},
		protocol.Message{ID: "a:A2", AgentID: "default", Role: protocol.RoleAgent, Text: "desktop reply", State: protocol.StateComplete, CreatedAt: base},
	)
	tr := newTest()
	if evs := tr.ReconcileGap(rows, nil, resumed, tr.GapMark(), j); len(evs) != 0 {
		t.Fatalf("journaled %v", evs)
	}
}

// A reply was streaming when events were lost: the transcript has the
// finished reply (it starts with what streamed), so it completes with the
// full text, not journaled twice; a reply the session dropped fails, but
// only once a resume says it is not pending.
// (Was server TestGapSettlesRepliesStillStreaming and translate
// TestTranslateSettleAndAbandonOpenTurns.)
func TestReconcileGapSettlesByPrefix(t *testing.T) {
	base := fixedNow.Add(-time.Hour)
	tr := newTest()
	tr.Apply(ev("message.start", "A", 0, `{}`))
	tr.Apply(delta("A", "Half a rep", 0, 0))
	tr.Apply(ev("message.start", "B", 0, `{}`))
	tr.Apply(ev("message.start", "P", 0, `{}`))
	rows := FromHistory("default", []hermes.RawMessage{
		rawRow("1", "user", "hi", base, "old"),
		rawRow("2", "assistant", "hello", base.Add(time.Second), ""),
		// Too old to be A's (more than 2s before it started).
		rawRow("x", "assistant", "Half a reply, old.", fixedNow.Add(-3*time.Second), ""),
		rawRow("3", "assistant", "Half a reply, finished.", fixedNow.Add(time.Second), ""),
	})
	j := newFakeJournal(rows[:2]...)
	for _, adm := range []string{"A", "B", "P"} {
		j.put(protocol.Message{ID: MessageIDForAdmission(adm), AgentID: "default", Role: protocol.RoleAgent, State: protocol.StateStreaming, CreatedAt: fixedNow})
	}

	mark := tr.GapMark()
	// A resync without a resume: only A settles.
	evs := tr.ReconcileGap(rows, nil, nil, mark, j)
	got := messages(t, evs)
	if len(got) != 1 || got[0].ID != "a:A" || got[0].State != protocol.StateComplete || got[0].Text != "Half a reply, finished." {
		t.Fatalf("settled %+v", got)
	}
	j.journal(t, evs)
	// The resume (its mark still has A, which takes its row again): B is
	// dropped (fails), P still runs.
	evs = tr.ReconcileGap(rows, nil, map[string]bool{"P": true}, mark, j)
	got = messages(t, evs)
	if len(got) != 1 || got[0].ID != "a:B" || got[0].State != protocol.StateFailed {
		t.Fatalf("abandoned %+v", got)
	}
	if st := statuses(t, evs); len(st) != 0 {
		t.Errorf("statuses %q while P still runs", st)
	}
	// Then P is dropped too: the status goes idle.
	evs = tr.ReconcileGap(rows, nil, resumed, mark, j)
	if got := messages(t, evs); len(got) != 1 || got[0].ID != "a:P" || got[0].State != protocol.StateFailed {
		t.Fatalf("abandoned %+v", got)
	}
	if st := statuses(t, evs); len(st) != 1 || st[0] != StatusIdle {
		t.Errorf("statuses %q, want idle once no turn is open", st)
	}
	// A mark of turns that all ended does nothing; a late delta neither.
	if evs := tr.ReconcileGap(rows, nil, resumed, mark, j); len(evs) != 0 {
		t.Errorf("an old mark ended turns again: %v", evs)
	}
	if evs, live := tr.Apply(delta("A", "more", 0, 10)); len(evs) != 0 || len(live) != 0 {
		t.Errorf("late delta: %v %v", evs, live)
	}
}

// A turn that opened after the gap is not the reconcile's: the mark taken at
// the gap does not have it.
func TestReconcileGapLeavesTurnsOpenedSince(t *testing.T) {
	tr := newTest()
	mark := tr.GapMark()
	tr.Apply(ev("message.start", "N", 0, `{}`))
	rows := FromHistory("default", []hermes.RawMessage{rawRow("1", "user", "hi", fixedNow.Add(-time.Minute), "c")})
	j := newFakeJournal(protocol.Message{ID: "u:c", AgentID: "default", ClientID: "c", Role: protocol.RoleUser, State: protocol.StateComplete, CreatedAt: fixedNow.Add(-time.Minute)})
	if evs := tr.ReconcileGap(rows, nil, resumed, mark, j); len(evs) != 0 {
		t.Fatalf("journaled %v", evs)
	}
	if open := tr.GapMark().open; len(open) != 1 {
		t.Errorf("open %+v", open)
	}
}

// The transcript splits a reply around its tool calls; the journal has it as
// one message: an answered turn is not journaled again. A prompt the journal
// has without a reply gets the reply from the transcript.
// (Was server TestGapKeepsKnownTurnsAndFillsMissingReplies.)
func TestReconcileGapAnsweredTurn(t *testing.T) {
	base := fixedNow.Add(-time.Hour)
	rows := FromHistory("default", []hermes.RawMessage{
		rawRow("1", "user", "hi", base, "old"),
		rawRow("2", "assistant", "hello", base.Add(time.Second), ""),
		rawRow("3", "user", "what time is it?", base.Add(time.Minute), "c-live"),
		rawRow("4", "assistant", "Let me check.", base.Add(time.Minute+time.Second), ""),
		rawRow("5", "assistant", "It is noon.", base.Add(time.Minute+3*time.Second), ""),
		rawRow("6", "user", "thanks", base.Add(2*time.Minute), "c-gap"),
		rawRow("7", "assistant", "You're welcome.", base.Add(2*time.Minute+time.Second), ""),
	})
	at := func(d time.Duration) time.Time { return base.Add(d).Add(500 * time.Millisecond) }
	j := newFakeJournal(rows[:2]...)
	for _, m := range []protocol.Message{
		{ID: "u:c-live", AgentID: "default", ClientID: "c-live", Role: protocol.RoleUser, Text: "what time is it?", State: protocol.StateComplete, CreatedAt: at(time.Minute - time.Second)},
		{ID: "a:x", AgentID: "default", Role: protocol.RoleAgent, Text: "Let me check.\n\nIt is noon.", State: protocol.StateComplete, CreatedAt: at(time.Minute)},
		{ID: "u:c-gap", AgentID: "default", ClientID: "c-gap", Role: protocol.RoleUser, Text: "thanks", State: protocol.StateComplete, CreatedAt: at(2*time.Minute - time.Second)},
	} {
		j.put(m)
	}
	tr := newTest()
	if got := ids(messages(t, tr.ReconcileGap(rows, nil, resumed, tr.GapMark(), j))); got != "r:7" {
		t.Fatalf("journaled %q, want r:7", got)
	}
}

// A cancelled (or waiting) user message journaled inside a turn does not
// split it. (Was server TestGapIgnoresUnsentMessagesInTurns.)
func TestReconcileGapIgnoresUnsentMessagesInTurns(t *testing.T) {
	base := fixedNow.Add(-time.Hour)
	rows := FromHistory("default", []hermes.RawMessage{
		rawRow("3", "user", "what time is it?", base.Add(time.Minute), "c-live"),
		rawRow("4", "assistant", "Let me check.", base.Add(time.Minute+time.Second), ""),
		rawRow("5", "assistant", "It is noon.", base.Add(time.Minute+3*time.Second), ""),
	})
	at := func(d time.Duration) time.Time { return base.Add(d).Add(500 * time.Millisecond) }
	j := newFakeJournal(
		protocol.Message{ID: "u:c-live", AgentID: "default", ClientID: "c-live", Role: protocol.RoleUser, State: protocol.StateComplete, CreatedAt: at(time.Minute - time.Second)},
		protocol.Message{ID: "u:c-drop", AgentID: "default", ClientID: "c-drop", Role: protocol.RoleUser, State: protocol.StateCancelled, CreatedAt: at(time.Minute - 600*time.Millisecond)},
		protocol.Message{ID: "u:c-wait", AgentID: "default", ClientID: "c-wait", Role: protocol.RoleUser, State: protocol.StateQueued, CreatedAt: at(time.Minute - 550*time.Millisecond)},
		protocol.Message{ID: "a:x", AgentID: "default", Role: protocol.RoleAgent, Text: "Let me check.\n\nIt is noon.", State: protocol.StateComplete, CreatedAt: at(time.Minute)},
	)
	tr := newTest()
	if evs := tr.ReconcileGap(rows, nil, map[string]bool{"W": true}, tr.GapMark(), j); len(evs) != 0 {
		t.Fatalf("journaled %v", evs)
	}
}

// The replies a reconcile settles or abandons count as journaled for the
// transcript's turns, as if journaled first: a settled reply answers its
// prompt's turn (the rest of a split reply is not journaled), and so does
// an abandoned one.
func TestReconcileGapCountsItsOwnEndedReplies(t *testing.T) {
	prompt := fixedNow.Add(-time.Second)
	for _, tc := range []struct {
		name    string
		pending map[string]bool
		streams string
		want    protocol.MessageState // the ended reply's state
	}{
		{"settled", nil, "Let me", protocol.StateComplete},
		{"abandoned", resumed, "Something else", protocol.StateFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := newTest()
			tr.Apply(ev("message.start", "A", 0, `{}`))
			tr.Apply(delta("A", tc.streams, 0, 0))
			rows := FromHistory("default", []hermes.RawMessage{
				rawRow("3", "user", "what time is it?", prompt, "c-live"),
				rawRow("4", "assistant", "Let me check.", fixedNow.Add(time.Second), ""),
				rawRow("5", "assistant", "It is noon.", fixedNow.Add(3*time.Second), ""),
			})
			j := newFakeJournal(
				protocol.Message{ID: "u:c-live", AgentID: "default", ClientID: "c-live", Role: protocol.RoleUser, State: protocol.StateComplete, CreatedAt: prompt},
				protocol.Message{ID: "a:A", AgentID: "default", Role: protocol.RoleAgent, State: protocol.StateStreaming, CreatedAt: fixedNow},
			)
			got := messages(t, tr.ReconcileGap(rows, nil, tc.pending, tr.GapMark(), j))
			if len(got) != 1 || got[0].ID != "a:A" || got[0].State != tc.want {
				t.Fatalf("journaled %+v, want only a:A %s", got, tc.want)
			}
		})
	}
}

// A reply the reconcile ends is known by its text too: a transcript copy of
// it in a turn the journal lacks a prompt for is not journaled.
func TestReconcileGapKnowsItsOwnEndedReplyText(t *testing.T) {
	tr := newTest()
	tr.Apply(ev("message.start", "A", 0, `{}`))
	tr.Apply(delta("A", "Done", 0, 0))
	rows := FromHistory("default", []hermes.RawMessage{
		rawRow("8", "user", "elsewhere", fixedNow.Add(-time.Minute), "desk-2"),
		rawRow("3", "assistant", "Done.", fixedNow.Add(time.Second), ""),
		rawRow("9", "assistant", "Done.", fixedNow.Add(2*time.Second), ""),
	})
	j := newFakeJournal(protocol.Message{ID: "a:A", AgentID: "default", Role: protocol.RoleAgent, State: protocol.StateStreaming, CreatedAt: fixedNow})
	if got := ids(messages(t, tr.ReconcileGap(rows, nil, nil, tr.GapMark(), j))); got != "a:A r:8" {
		t.Fatalf("journaled %q, want the unknown prompt and the settled reply", got)
	}
}

// A silent reply journaled after a prompt does not answer it: the real reply
// the transcript has after it is journaled.
func TestReconcileSilentReplyIsNotAnAnswer(t *testing.T) {
	t0 := fixedNow.Add(-time.Hour)
	rows := FromHistory("default", []hermes.RawMessage{
		rawRow("3", "user", "anything new?", t0, "c-u"),
		rawRow("4", "assistant", "Yes, one thing.", t0.Add(2*time.Second), ""),
	})
	j := newFakeJournal(
		protocol.Message{ID: "u:c-u", AgentID: "default", ClientID: "c-u", Role: protocol.RoleUser, Text: "anything new?", State: protocol.StateComplete, CreatedAt: t0},
		protocol.Message{ID: "a:S", AgentID: "default", Role: protocol.RoleAgent, State: protocol.StateSilent, CreatedAt: t0.Add(time.Second)},
	)
	tr := newTest()
	if got := ids(messages(t, tr.ReconcileGap(rows, nil, resumed, tr.GapMark(), j))); got != "r:4" {
		t.Fatalf("journaled %q, want the real reply r:4", got)
	}
}

// A steer is handed to the running turn, so the transcript has it between
// that turn's replies. A steer row the journal lacks (typed in another app)
// is journaled, and one it has (Hermelien's own, u:<clientId>) is not; either
// way the turn's reply, which the journal has whole, is not journaled again.
// A steer row only continues the turn: an unknown turn's replies are still
// journaled.
func TestReconcileGapSteerContinuesTheTurn(t *testing.T) {
	t0 := fixedNow.Add(-time.Hour)
	steer := func(sub string) hermes.RawMessage {
		r := rawRow("5", "user", "also check the attic", t0.Add(2*time.Second), sub)
		r.DisplayKind = "steer"
		return r
	}
	turn := func(sub string) []hermes.RawMessage {
		return []hermes.RawMessage{
			rawRow("3", "user", "tidy the house", t0, "c6"),
			rawRow("4", "assistant", "Starting with the kitchen.", t0.Add(time.Second), ""),
			steer(sub),
			rawRow("6", "assistant", "The attic is tidy too.", t0.Add(3*time.Second), ""),
		}
	}
	known := []protocol.Message{
		{ID: "u:c6", AgentID: "default", ClientID: "c6", Role: protocol.RoleUser, Text: "tidy the house", State: protocol.StateComplete, CreatedAt: t0.Add(-time.Second)},
		{ID: "a:x", AgentID: "default", Role: protocol.RoleAgent, Text: "Starting with the kitchen.\n\nThe attic is tidy too.", State: protocol.StateComplete, CreatedAt: t0.Add(500 * time.Millisecond)},
	}
	tr := newTest()

	raw := turn("")
	j := newFakeJournal(known...)
	evs := tr.ReconcileGap(FromHistory("default", raw), Steers(raw), resumed, tr.GapMark(), j)
	if got := messages(t, evs); ids(got) != "r:5" || got[0].Text != "also check the attic" || got[0].Role != protocol.RoleUser {
		t.Fatalf("steer from another app: journaled %+v, want r:5", got)
	}
	j.journal(t, evs)
	if evs := tr.ReconcileGap(FromHistory("default", raw), Steers(raw), resumed, tr.GapMark(), j); len(evs) != 0 {
		t.Fatalf("second reconcile journaled %+v", messages(t, evs))
	}

	raw = turn("c7")
	own := protocol.Message{ID: "u:c7", AgentID: "default", ClientID: "c7", Role: protocol.RoleUser, Text: "also check the attic", State: protocol.StateComplete, CreatedAt: t0.Add(1500 * time.Millisecond)}
	if evs := tr.ReconcileGap(FromHistory("default", raw), Steers(raw), resumed, tr.GapMark(), newFakeJournal(append(known, own)...)); len(evs) != 0 {
		t.Fatalf("Hermelien's own steer: journaled %+v", messages(t, evs))
	}

	raw = turn("")
	if got := ids(messages(t, tr.ReconcileGap(FromHistory("default", raw), Steers(raw), resumed, tr.GapMark(), newFakeJournal()))); got != "r:3 r:4 r:5 r:6" {
		t.Fatalf("unknown turn: journaled %q, want r:3 r:4 r:5 r:6", got)
	}
}

// A reply that streamed no text before a gap, settled by Hermes's failed
// turn row, fails, as live and history show it.
func TestReconcileGapSettlesAFailedTurnAsFailed(t *testing.T) {
	tr := newTest()
	tr.Apply(ev("message.start", "A", 0, `{}`))
	failed := rawRow("3", "assistant", "Sorry, this reply ran into a problem.", fixedNow.Add(time.Second), "")
	failed.DisplayKind = "failed_turn"
	rows := FromHistory("default", []hermes.RawMessage{failed})
	j := newFakeJournal(protocol.Message{ID: "a:A", AgentID: "default", Role: protocol.RoleAgent, State: protocol.StateStreaming, CreatedAt: fixedNow})
	got := messages(t, tr.ReconcileGap(rows, nil, resumed, tr.GapMark(), j))
	if len(got) != 1 || got[0].ID != "a:A" || got[0].State != protocol.StateFailed {
		t.Fatalf("settled %+v, want a:A failed", got)
	}
}
