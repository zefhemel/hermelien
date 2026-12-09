package server

import (
	"strings"
	"testing"
	"time"

	"hermelien/internal/hermes"
	"hermelien/internal/journal"
	"hermelien/internal/protocol"
	"hermelien/internal/translate"
)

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
	port.events <- hermes.Event{AgentID: "default", Body: hermes.ResumeSnapshot{Gap: true}}
	ms := waitMessages(t, e.j, func(ms []protocol.Message) bool { return len(ms) >= 4 })
	got := byID(ms)
	if got["r:3"].Text != "from desktop" || got["r:4"].Text != "desktop reply" || len(ms) != 4 {
		t.Fatalf("journal %+v", ms)
	}
	// Another gap: nothing new, nothing twice.
	port.events <- hermes.Event{AgentID: "default", Body: hermes.Resync{}}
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
		port.events <- delivered(hev("message.start", adm, 0, `{}`), "e:s"+adm)
	}
	start("A")
	port.events <- delivered(hev("message.delta", "A", 0, `{"text":"Half a rep","segment":0,"offset":0}`), "e:dA")
	start("B")
	waitMessages(t, e.j, func(ms []protocol.Message) bool { return byID(ms)["a:B"].ID != "" })
	port.mu.Lock()
	port.rows = append(port.rows, hermes.RawMessage{ID: "3", Role: "assistant", Text: "Half a reply, finished.", CreatedAt: time.Now().Add(time.Second)})
	port.mu.Unlock()
	port.events <- hermes.Event{AgentID: "default", Body: hermes.Resync{}}
	port.events <- hermes.Event{AgentID: "default", Body: hermes.ResumeSnapshot{Gap: true, Running: false}}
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
	port.events <- hermes.Event{AgentID: "default", Body: hermes.ResumeSnapshot{Gap: true}}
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

// A reply streaming at the gap settles with the first part of a reply the
// transcript splits around its tool calls: the settled reply answers its
// prompt's turn, so the rest is not journaled as a copy.
func TestGapSettledReplyAnswersItsTurn(t *testing.T) {
	now := time.Now()
	rows := []hermes.RawMessage{
		{ID: "1", Role: "user", Text: "hi", CreatedAt: now.Add(-time.Hour), SubmissionID: "old"},
		{ID: "2", Role: "assistant", Text: "hello", CreatedAt: now.Add(-time.Hour + time.Second)},
	}
	port := newStubPort(0, now)
	port.rows = rows
	e := newStubEnv(t, port, func(j *journal.Journal) {
		for _, m := range translate.FromHistory("default", rows) {
			j.Append(protocol.MessageUpserted(m))
		}
		j.Append(protocol.MessageUpserted(protocol.Message{ID: "u:c-live", AgentID: "default", ClientID: "c-live",
			Role: protocol.RoleUser, Text: "what time is it?", State: protocol.StateComplete, CreatedAt: now.Add(-time.Minute)}))
	})
	port.events <- delivered(hev("message.start", "A", 0, `{}`), "e:sA")
	port.events <- delivered(hev("message.delta", "A", 0, `{"text":"Let me","segment":0,"offset":0}`), "e:dA")
	waitMessages(t, e.j, func(ms []protocol.Message) bool { return byID(ms)["a:A"].ID != "" })
	port.mu.Lock()
	port.rows = append(port.rows,
		hermes.RawMessage{ID: "3", Role: "user", Text: "what time is it?", CreatedAt: now.Add(-time.Minute), SubmissionID: "c-live"},
		hermes.RawMessage{ID: "4", Role: "assistant", Text: "Let me check.", CreatedAt: time.Now().Add(time.Second)},
		hermes.RawMessage{ID: "5", Role: "assistant", Text: "It is noon.", CreatedAt: time.Now().Add(3 * time.Second)})
	port.mu.Unlock()
	port.events <- hermes.Event{AgentID: "default", Body: hermes.ResumeSnapshot{Gap: true}}
	waitMessages(t, e.j, func(ms []protocol.Message) bool { return byID(ms)["a:A"].State == protocol.StateComplete })
	time.Sleep(100 * time.Millisecond)
	for _, m := range journalMessages(t, e.j) {
		if strings.HasPrefix(m.ID, "r:") && m.ID != "r:1" && m.ID != "r:2" {
			t.Errorf("transcript copy journaled: %+v", m)
		}
	}
}

// A reply settled at the gap keeps the activity it streamed: the
// transcript copy's steps never replace it (settling uses only the text).
func TestGapSettledReplyKeepsLiveActivity(t *testing.T) {
	now := time.Now()
	rows := []hermes.RawMessage{
		{ID: "1", Role: "user", Text: "hi", CreatedAt: now.Add(-time.Hour), SubmissionID: "old"},
		{ID: "2", Role: "assistant", Text: "hello", CreatedAt: now.Add(-time.Hour + time.Second)},
	}
	e, port := reconcileEnv(t, rows)
	port.events <- delivered(hev("message.start", "A", 0, `{}`), "e:sA")
	port.events <- delivered(hev("tool.start", "A", 0, `{"tool_id":"t1","name":"web_search","context":"sea otters"}`), "e:tA")
	waitMessages(t, e.j, func(ms []protocol.Message) bool { return len(byID(ms)["a:A"].Activity) == 1 })
	port.mu.Lock()
	port.rows = append(port.rows, hermes.RawMessage{ID: "3", Role: "assistant", Text: "Otters hold hands.", CreatedAt: time.Now().Add(time.Second),
		Steps: []hermes.ToolStep{{ID: "c9", Name: "terminal", Context: "cat otters.txt"}}})
	port.mu.Unlock()
	port.events <- hermes.Event{AgentID: "default", Body: hermes.ResumeSnapshot{Gap: true}}
	ms := waitMessages(t, e.j, func(ms []protocol.Message) bool { return byID(ms)["a:A"].State == protocol.StateComplete })
	a := byID(ms)["a:A"]
	if a.Text != "Otters hold hands." || len(a.Activity) != 1 || a.Activity[0].ID != "t1" || a.Activity[0].Tool != "web_search" ||
		a.Activity[0].State != protocol.StepDone {
		t.Errorf("settled reply %+v", a)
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
	port.events <- hermes.Event{AgentID: "default", Body: hermes.ResumeSnapshot{Gap: true, Running: true,
		Pending: []hermes.PendingAdmission{{AdmissionID: "W", InputID: "c-wait", Status: "queued", Text: "later"}}}}
	time.Sleep(300 * time.Millisecond)
	for _, m := range journalMessages(t, e.j) {
		if strings.HasPrefix(m.ID, "r:") {
			t.Errorf("transcript copy journaled again: %+v", m)
		}
	}
}

// A report journaled live (rep:) starts a known turn: its transcript copy
// (another id, 30 s later) and the reply the journal has are not journaled
// again. A report the journal lacks is journaled with its reply, report
// first.
func TestReconcileJournaledReportIsATurnStart(t *testing.T) {
	base := time.Now().Add(-time.Hour)
	for _, c := range []struct {
		name string
		rows []hermes.RawMessage
		want string
	}{
		{"known", []hermes.RawMessage{
			{ID: "9", Role: "user", Kind: hermes.RowReport, Title: "Plant watering", Text: "## Garden", CreatedAt: base.Add(30 * time.Second)},
			{ID: "10", Role: "assistant", Text: "Watered.", CreatedAt: base.Add(31 * time.Second)},
		}, "rep:a1 a:a1"},
		{"new", []hermes.RawMessage{
			{ID: "11", Role: "user", Kind: hermes.RowReport, Title: "Plant watering", Text: "## Garden, again", CreatedAt: base.Add(30 * time.Minute)},
			{ID: "12", Role: "assistant", Text: "Watered again.", CreatedAt: base.Add(30*time.Minute + time.Second)},
		}, "rep:a1 a:a1 r:11 r:12"},
	} {
		t.Run(c.name, func(t *testing.T) {
			port := newStubPort(0, time.Now())
			port.rows = c.rows
			e := newStubEnv(t, port, func(j *journal.Journal) {
				j.Append(
					protocol.MessageUpserted(protocol.Message{ID: "rep:a1", AgentID: "default", Role: protocol.RoleUser, Kind: protocol.KindReport,
						Title: "Plant watering", Text: "## Garden", State: protocol.StateComplete, CreatedAt: base}),
					protocol.MessageUpserted(protocol.Message{ID: "a:a1", AgentID: "default", Role: protocol.RoleAgent,
						Text: "Watered.", State: protocol.StateComplete, CreatedAt: base.Add(time.Second)}),
				)
			})
			port.events <- hermes.Event{AgentID: "default", Body: hermes.ResumeSnapshot{Gap: true}}
			time.Sleep(300 * time.Millisecond)
			var got []string
			for _, m := range journalMessages(t, e.j) {
				got = append(got, m.ID)
			}
			if strings.Join(got, " ") != c.want {
				t.Fatalf("journal %v, want %s", got, c.want)
			}
		})
	}
}

// A transcript copy (r:) journaled by an earlier reconcile is no live copy:
// a later identical run within the window is a new turn, journaled with its
// reply.
func TestReconcileJournaledTranscriptReportIsNoLiveCopy(t *testing.T) {
	base := time.Now().Add(-time.Hour)
	report := func(id string, at time.Time) hermes.RawMessage {
		return hermes.RawMessage{ID: id, Role: "user", Kind: hermes.RowReport, Title: "Sheep count", Text: "## Meadow\n- 12 sheep", CreatedAt: at}
	}
	port := newStubPort(0, time.Now())
	port.rows = []hermes.RawMessage{
		report("11", base),
		{ID: "12", Role: "assistant", Text: "All twelve are there.", CreatedAt: base.Add(time.Second)},
		report("15", base.Add(5*time.Minute)),
		{ID: "16", Role: "assistant", Text: "Still twelve.", CreatedAt: base.Add(5*time.Minute + time.Second)},
	}
	e := newStubEnv(t, port, func(j *journal.Journal) {
		j.Append(
			protocol.MessageUpserted(protocol.Message{ID: "r:11", AgentID: "default", Role: protocol.RoleUser, Kind: protocol.KindReport,
				Title: "Sheep count", Text: "## Meadow\n- 12 sheep", State: protocol.StateComplete, CreatedAt: base}),
			protocol.MessageUpserted(protocol.Message{ID: "r:12", AgentID: "default", Role: protocol.RoleAgent,
				Text: "All twelve are there.", State: protocol.StateComplete, CreatedAt: base.Add(time.Second)}),
		)
	})
	port.events <- hermes.Event{AgentID: "default", Body: hermes.ResumeSnapshot{Gap: true}}
	time.Sleep(300 * time.Millisecond)
	var got []string
	for _, m := range journalMessages(t, e.j) {
		got = append(got, m.ID)
	}
	if want := "r:11 r:12 r:15 r:16"; strings.Join(got, " ") != want {
		t.Fatalf("journal %v, want %s", got, want)
	}
}

// A notice journaled live (n:) starts a known turn: its transcript copy
// (a typed wake-up row, 10 s later) and the reply the journal has are not
// journaled again.
func TestReconcileJournaledNoticeIsATurnStart(t *testing.T) {
	base := time.Now().Add(-time.Hour)
	port := newStubPort(0, time.Now())
	port.rows = []hermes.RawMessage{
		{ID: "12", Role: "user", Kind: hermes.RowWorkDone, Text: "[ASYNC DELEGATION BATCH COMPLETE — deleg_1]",
			Work: &hermes.WakeUp{Delegation: &hermes.DelegEnd{ID: "deleg_1", Text: "Sort the photo folders"}}, CreatedAt: base.Add(10 * time.Second)},
		{ID: "13", Role: "assistant", Text: "Sorted.", CreatedAt: base.Add(11 * time.Second)},
	}
	e := newStubEnv(t, port, func(j *journal.Journal) {
		j.Append(
			protocol.MessageUpserted(protocol.Message{ID: "n:a5", AgentID: "default", Role: protocol.RoleUser, Kind: protocol.KindNotice,
				Text: "Background task finished · Sort the photo folders", State: protocol.StateComplete, CreatedAt: base}),
			protocol.MessageUpserted(protocol.Message{ID: "a:a5", AgentID: "default", Role: protocol.RoleAgent,
				Text: "Sorted.", State: protocol.StateComplete, CreatedAt: base.Add(time.Millisecond)}),
		)
	})
	port.events <- hermes.Event{AgentID: "default", Body: hermes.ResumeSnapshot{Gap: true}}
	time.Sleep(300 * time.Millisecond)
	var got []string
	for _, m := range journalMessages(t, e.j) {
		got = append(got, m.ID)
	}
	if want := "n:a5 a:a5"; strings.Join(got, " ") != want {
		t.Fatalf("journal %v, want %s", got, want)
	}
}

// A steer typed in another app during a gap is a user row (no clientId)
// inside a turn the journal has: it is journaled once, and the reply that
// went on after it, which the journal has as part of the turn's reply, is
// not journaled again.
func TestReconcileSteerFromAnotherApp(t *testing.T) {
	base := time.Now().Add(-time.Hour)
	at := func(d time.Duration) time.Time { return base.Add(d).Add(500 * time.Millisecond) }
	port := newStubPort(0, time.Now())
	port.rows = []hermes.RawMessage{
		{ID: "3", Role: "user", Text: "tidy the house", CreatedAt: base.Add(time.Minute), SubmissionID: "c-live"},
		{ID: "4", Role: "assistant", Text: "Starting with the kitchen.", CreatedAt: base.Add(time.Minute + time.Second)},
		{ID: "5", Role: "user", Text: "also check the attic", CreatedAt: base.Add(time.Minute + 2*time.Second), DisplayKind: "steer"},
		{ID: "6", Role: "assistant", Text: "The attic is tidy too.", CreatedAt: base.Add(time.Minute + 3*time.Second)},
	}
	e := newStubEnv(t, port, func(j *journal.Journal) {
		j.Append(
			protocol.MessageUpserted(protocol.Message{ID: "u:c-live", AgentID: "default", ClientID: "c-live", Role: protocol.RoleUser,
				Text: "tidy the house", State: protocol.StateComplete, CreatedAt: at(time.Minute - time.Second)}),
			protocol.MessageUpserted(protocol.Message{ID: "a:x", AgentID: "default", Role: protocol.RoleAgent,
				Text: "Starting with the kitchen.\n\nThe attic is tidy too.", State: protocol.StateComplete, CreatedAt: at(time.Minute)}),
		)
	})
	want := "u:c-live a:x r:5"
	port.events <- hermes.Event{AgentID: "default", Body: hermes.ResumeSnapshot{Gap: true}}
	waitMessages(t, e.j, func(ms []protocol.Message) bool { return byID(ms)["r:5"].ID != "" })
	time.Sleep(200 * time.Millisecond)
	if got := ids(journalMessages(t, e.j)); got != strings.ReplaceAll(want, " ", ",") {
		t.Fatalf("journal %s, want %s", got, want)
	}
	if m := byID(journalMessages(t, e.j))["r:5"]; m.Role != protocol.RoleUser || m.Text != "also check the attic" || m.Kind != "" {
		t.Errorf("steer %+v", m)
	}
	// Another gap: nothing twice.
	port.events <- hermes.Event{AgentID: "default", Body: hermes.ResumeSnapshot{Gap: true}}
	time.Sleep(300 * time.Millisecond)
	if got := ids(journalMessages(t, e.j)); got != strings.ReplaceAll(want, " ", ",") {
		t.Fatalf("journal after a second reconcile %s, want %s", got, want)
	}
}

// A steer sent from Hermelien is journaled as u:<clientId>; the transcript's
// steer row carries that clientId as its submission_id, so history, backfill
// and reconcile add no second copy of it.
func TestSteerFromHermelienNotDuplicated(t *testing.T) {
	base := time.Now().Add(-time.Hour)
	at := func(d time.Duration) time.Time { return base.Add(d).Add(500 * time.Millisecond) }
	port := newStubPort(0, time.Now())
	port.rows = []hermes.RawMessage{
		{ID: "3", Role: "user", Text: "tidy the house", CreatedAt: base.Add(time.Minute), SubmissionID: "c6"},
		{ID: "4", Role: "assistant", Text: "Starting with the kitchen.", CreatedAt: base.Add(time.Minute + time.Second)},
		{ID: "5", Role: "user", Text: "also check the attic", CreatedAt: base.Add(time.Minute + 2*time.Second), SubmissionID: "c7", DisplayKind: "steer"},
		{ID: "6", Role: "assistant", Text: "The attic is tidy too.", CreatedAt: base.Add(time.Minute + 3*time.Second)},
	}
	e := newStubEnv(t, port, func(j *journal.Journal) {
		j.Append(
			protocol.MessageUpserted(protocol.Message{ID: "u:c6", AgentID: "default", ClientID: "c6", Role: protocol.RoleUser,
				Text: "tidy the house", State: protocol.StateComplete, CreatedAt: at(time.Minute - time.Second)}),
			protocol.MessageUpserted(protocol.Message{ID: "a:x", AgentID: "default", Role: protocol.RoleAgent,
				Text: "Starting with the kitchen.\n\nThe attic is tidy too.", State: protocol.StateComplete, CreatedAt: at(time.Minute)}),
			protocol.MessageUpserted(protocol.Message{ID: "u:c7", AgentID: "default", ClientID: "c7", Role: protocol.RoleUser,
				Text: "also check the attic", State: protocol.StateComplete, CreatedAt: at(time.Minute + time.Second)}),
		)
	})
	// History leaves out the copies of sent messages (the transcript's
	// reply rows are what an older page shows of the reply).
	if got := ids(getHistory(t, e.hs.URL, "agentId=default&limit=10")); got != "r:4,r:6" {
		t.Fatalf("history: %s, want r:4,r:6", got)
	}
	// A reconcile journals nothing: the steer is u:c7, the reply a:x.
	port.events <- hermes.Event{AgentID: "default", Body: hermes.ResumeSnapshot{Gap: true}}
	time.Sleep(300 * time.Millisecond)
	if got := ids(journalMessages(t, e.j)); got != "u:c6,a:x,u:c7" {
		t.Fatalf("journal after a reconcile: %s, want u:c6,a:x,u:c7", got)
	}
	// Backfill (run here on a known chat, which it never is) journals no
	// copy of the sent messages either.
	e.srv.backfill(e.ctx, e.srv.agents["default"])
	for _, m := range journalMessages(t, e.j) {
		if m.ID == "r:3" || m.ID == "r:5" {
			t.Fatalf("backfill journaled a copy of a sent message: %+v", m)
		}
	}
}

// A compaction marker in the transcript is journaled once, as an agent
// notice without the summary; it is no answer to the turn before it, so
// the reply after it is journaled too.
func TestReconcileCompactionNotice(t *testing.T) {
	base := time.Now().Add(-time.Hour)
	at := func(d time.Duration) time.Time { return base.Add(d).Add(500 * time.Millisecond) }
	port := newStubPort(0, time.Now())
	port.rows = []hermes.RawMessage{
		{ID: "3", Role: "user", Text: "plan the garden", CreatedAt: base.Add(time.Minute), SubmissionID: "c-live"},
		{ID: "4", Role: "system", Kind: hermes.RowCompaction, CreatedAt: base.Add(time.Minute + time.Second)},
		{ID: "5", Role: "assistant", Text: "Tomatoes by the fence.", CreatedAt: base.Add(time.Minute + 2*time.Second)},
	}
	e := newStubEnv(t, port, func(j *journal.Journal) {
		j.Append(
			protocol.MessageUpserted(protocol.Message{ID: "u:c-live", AgentID: "default", ClientID: "c-live", Role: protocol.RoleUser,
				Text: "plan the garden", State: protocol.StateComplete, CreatedAt: at(time.Minute - time.Second)}),
			// An earlier reconcile journaled the notice alone.
			protocol.MessageUpserted(protocol.Message{ID: "r:4", AgentID: "default", Role: protocol.RoleAgent, Kind: protocol.KindNotice,
				Text: "Earlier conversation summarized", State: protocol.StateComplete, CreatedAt: base.Add(time.Minute + time.Second)}),
		)
	})
	if e.srv.idx.view("default").AnsweredBetween(at(time.Minute-time.Second), time.Time{}) {
		t.Fatal("the compaction notice counts as an answer")
	}
	want := "u:c-live,r:4,r:5"
	port.events <- hermes.Event{AgentID: "default", Body: hermes.ResumeSnapshot{Gap: true}}
	waitMessages(t, e.j, func(ms []protocol.Message) bool { return byID(ms)["r:5"].ID != "" })
	time.Sleep(200 * time.Millisecond)
	if got := ids(journalMessages(t, e.j)); got != want {
		t.Fatalf("journal %s, want %s", got, want)
	}
	port.events <- hermes.Event{AgentID: "default", Body: hermes.ResumeSnapshot{Gap: true}}
	time.Sleep(300 * time.Millisecond)
	if got := ids(journalMessages(t, e.j)); got != want {
		t.Fatalf("journal after a second reconcile %s, want %s", got, want)
	}
}

// A compaction marker the journal lacks is journaled once by a reconcile,
// even inside a turn the journal has.
func TestReconcileCompactionNoticeInAKnownTurn(t *testing.T) {
	base := time.Now().Add(-time.Hour)
	at := func(d time.Duration) time.Time { return base.Add(d).Add(500 * time.Millisecond) }
	port := newStubPort(0, time.Now())
	port.rows = []hermes.RawMessage{
		{ID: "3", Role: "user", Text: "plan the garden", CreatedAt: base.Add(time.Minute), SubmissionID: "c-live"},
		{ID: "4", Role: "system", Kind: hermes.RowCompaction, CreatedAt: base.Add(time.Minute + time.Second)},
		{ID: "5", Role: "assistant", Text: "Tomatoes by the fence.", CreatedAt: base.Add(time.Minute + 2*time.Second)},
	}
	e := newStubEnv(t, port, func(j *journal.Journal) {
		j.Append(
			protocol.MessageUpserted(protocol.Message{ID: "u:c-live", AgentID: "default", ClientID: "c-live", Role: protocol.RoleUser,
				Text: "plan the garden", State: protocol.StateComplete, CreatedAt: at(time.Minute - time.Second)}),
			protocol.MessageUpserted(protocol.Message{ID: "a:x", AgentID: "default", Role: protocol.RoleAgent,
				Text: "Tomatoes by the fence.", State: protocol.StateComplete, CreatedAt: at(time.Minute)}),
		)
	})
	want := "u:c-live,a:x,r:4"
	for range 2 {
		port.events <- hermes.Event{AgentID: "default", Body: hermes.ResumeSnapshot{Gap: true}}
		waitMessages(t, e.j, func(ms []protocol.Message) bool { return byID(ms)["r:4"].ID != "" })
		time.Sleep(200 * time.Millisecond)
		if got := ids(journalMessages(t, e.j)); got != want {
			t.Fatalf("journal %s, want %s", got, want)
		}
	}
	if m := byID(journalMessages(t, e.j))["r:4"]; m.Role != protocol.RoleAgent || m.Kind != protocol.KindNotice || m.Text != "Earlier conversation summarized" {
		t.Errorf("notice %+v", m)
	}
}
