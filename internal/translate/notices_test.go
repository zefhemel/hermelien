package translate

import (
	"strings"
	"testing"
	"time"

	"hermelien/internal/hermes"
	"hermelien/internal/protocol"
)

// A scheduled job's report row is a report message (its body, without the
// header); a legacy untyped wake-up row is the finished-work notice.
func TestFromHistoryKinds(t *testing.T) {
	base := fixedNow.Add(-time.Hour)
	got := FromHistory("default", []hermes.RawMessage{
		{ID: "9", Role: "user", Kind: hermes.RowReport, Title: "Plant watering", Text: "## Garden\n- tomatoes: watered", CreatedAt: base},
		rawRow("10", "assistant", "The tomatoes are fine.", base.Add(time.Second), ""),
		{ID: "11", Role: "user", Kind: hermes.RowWorkDone, Text: "[ASYNC DELEGATION COMPLETE — deleg_1]\nThe sheep were counted.", CreatedAt: base.Add(time.Minute)},
		rawRow("12", "assistant", "All sheep counted.", base.Add(time.Minute+time.Second), ""),
	})
	if ids(got) != "r:9 r:10 r:11 r:12" {
		t.Fatalf("messages %+v", got)
	}
	rep := got[0]
	if rep.Kind != protocol.KindReport || rep.Role != protocol.RoleUser || rep.Title != "Plant watering" ||
		rep.Text != "## Garden\n- tomatoes: watered" || rep.State != protocol.StateComplete {
		t.Errorf("report %+v", rep)
	}
	n := got[2]
	if n.Kind != protocol.KindNotice || n.Role != protocol.RoleUser || n.Text != noticeWorkDone || n.Title != "" {
		t.Errorf("notice %+v", n)
	}
	if got[1].Kind != "" || got[3].Kind != "" {
		t.Errorf("replies got a kind: %+v %+v", got[1], got[3])
	}
	for _, m := range got {
		if strings.HasPrefix(m.Text, "[Cronjob") || strings.HasPrefix(m.Text, "[ASYNC") {
			t.Errorf("raw machine text shown: %+v", m)
		}
	}
}

// A report the journal has as its live copy (another id, journaled 30 s
// earlier) is a known turn start: neither it nor its known reply is
// journaled again. A new report and its reply are, report first.
func TestReconcileGapJournaledReportIsATurnStart(t *testing.T) {
	base := fixedNow.Add(-time.Hour)
	live := protocol.Message{ID: "rep:a1", AgentID: "default", Role: protocol.RoleUser, Kind: protocol.KindReport, Title: "Plant watering", Text: "## Garden", State: protocol.StateComplete, CreatedAt: base}
	reply := protocol.Message{ID: "a:a1", AgentID: "default", Role: protocol.RoleAgent, Text: "Watered.", State: protocol.StateComplete, CreatedAt: base.Add(time.Second)}
	rows := FromHistory("default", []hermes.RawMessage{
		{ID: "9", Role: "user", Kind: hermes.RowReport, Title: "Plant watering", Text: "## Garden", CreatedAt: base.Add(30 * time.Second)},
		rawRow("10", "assistant", "Watered.", base.Add(31*time.Second), ""),
	})
	tr := newTest()
	if evs := tr.ReconcileGap(rows, resumed, tr.GapMark(), newFakeJournal(live, reply)); len(evs) != 0 {
		t.Fatalf("known report journaled %+v", messages(t, evs))
	}
	rows = FromHistory("default", []hermes.RawMessage{
		{ID: "11", Role: "user", Kind: hermes.RowReport, Title: "Plant watering", Text: "## Garden, again", CreatedAt: base.Add(time.Hour)},
		rawRow("12", "assistant", "Watered again.", base.Add(time.Hour+time.Second), ""),
	})
	if got := messages(t, tr.ReconcileGap(rows, resumed, tr.GapMark(), newFakeJournal(live, reply))); ids(got) != "r:11 r:12" {
		t.Fatalf("new report: %+v", got)
	}
}
