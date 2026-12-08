package translate

import (
	"testing"
	"time"

	"hermelien/internal/hermes"
	"hermelien/internal/protocol"
)

// A synthetic scheduled job delivery, as Hermes lists it pending.
const (
	reportBody = "## Garden\n- tomatoes: watered\n- basil: dry, watered twice"
	reportText = "[Cronjob \"Plant watering\" output — scheduled job, not the user. Review it, act on anything that needs action, and summarize for the chat.]\n\n" + reportBody
)

func reportRow(adm, status string) hermes.PendingAdmission {
	return hermes.PendingAdmission{AdmissionID: adm, Status: status, Automation: true, Text: reportText}
}

func listing(running bool, rows ...hermes.PendingAdmission) hermes.Event {
	if rows == nil {
		rows = []hermes.PendingAdmission{}
	}
	return hermes.Event{AgentID: "default", Body: hermes.SessionInfo{Running: &running, Pending: &rows}}
}

func started(adm string) hermes.Event {
	return hermes.Event{AgentID: "default", AdmissionID: adm, Body: hermes.MessageStart{}}
}

func completed(adm, text string) hermes.Event {
	return hermes.Event{AgentID: "default", AdmissionID: adm, Body: hermes.MessageComplete{Text: text}}
}

// applyAll applies evs in order and returns every journaled event.
func applyAll(tr *Translator, evs ...hermes.Event) []protocol.Event {
	var out []protocol.Event
	for _, e := range evs {
		es, _ := tr.Apply(e)
		out = append(out, es...)
	}
	return out
}

// reports is the KindReport upserts among events.
func reports(t *testing.T, events []protocol.Event) []protocol.Message {
	t.Helper()
	var out []protocol.Message
	for _, m := range messages(t, events) {
		if m.Kind == protocol.KindReport {
			out = append(out, m)
		}
	}
	return out
}

// A scheduled job's report waits unseen while queued, shows once when its
// turn starts (before the reply), and stays when the reply ends silent.
func TestReportLiveFromPendingRow(t *testing.T) {
	tr := newTest()
	clock := fixedNow
	tr.now = func() time.Time { return clock }

	if evs := applyAll(tr, listing(true, reportRow("a1", "queued"))); len(reports(t, evs)) != 0 {
		t.Fatalf("a queued report showed: %+v", messages(t, evs))
	}

	clock = fixedNow.Add(time.Minute)
	evs := applyAll(tr, started("a1"))
	ms := messages(t, evs)
	rs := reports(t, evs)
	if len(rs) != 1 {
		t.Fatalf("want one report upsert, got %+v", ms)
	}
	r := rs[0]
	if r.ID != "rep:a1" || r.ID != ReportMessageID("a1") || r.Title != "Plant watering" || r.Text != reportBody ||
		r.Role != protocol.RoleUser || r.State != protocol.StateComplete || r.AgentID != "default" {
		t.Fatalf("report %+v", r)
	}
	ri, ai := -1, -1
	for i, m := range ms {
		if m.ID == r.ID && ri < 0 {
			ri = i
		}
		if m.ID == "a:a1" && ai < 0 {
			ai = i
		}
	}
	if ai < 0 || ri > ai {
		t.Fatalf("report must come before the reply's first upsert: %+v", ms)
	}
	if r.CreatedAt.After(ms[ai].CreatedAt) || !r.CreatedAt.Equal(clock) {
		t.Fatalf("report at %v, reply at %v", r.CreatedAt, ms[ai].CreatedAt)
	}

	// The reply ends silent: no second report upsert.
	evs = applyAll(tr, completed("a1", ""))
	if len(reports(t, evs)) != 0 {
		t.Fatalf("report upserted again: %+v", messages(t, evs))
	}
	var reply protocol.Message
	for _, m := range messages(t, evs) {
		if m.ID == "a:a1" {
			reply = m
		}
	}
	if reply.State != protocol.StateSilent {
		t.Fatalf("reply %+v", reply)
	}
}

// The same pending row listed again, or a repeated message.start, shows no
// second report; one listed as started shows at once.
func TestReportShownOnce(t *testing.T) {
	tr := newTest()
	evs := applyAll(tr,
		listing(true, reportRow("a1", "queued")),
		listing(true, reportRow("a1", "queued")),
		started("a1"),
		started("a1"),
		listing(true, reportRow("a1", "started")),
		listing(true, reportRow("a1", "queued")),
		listing(false),
	)
	if rs := reports(t, evs); len(rs) != 1 {
		t.Fatalf("want one report, got %+v", rs)
	}

	tr = newTest()
	evs = applyAll(tr, listing(true, reportRow("b1", "started")), started("b1"), listing(true))
	if rs := reports(t, evs); len(rs) != 1 || rs[0].ID != "rep:b1" || !rs[0].CreatedAt.Equal(fixedNow) {
		t.Fatalf("listed started: %+v", rs)
	}
}

// A report listed then unlisted while queued, without a gap, never ran:
// nothing shows. After a gap it may have run: it shows, at the time it was
// first seen.
func TestReportUnlisted(t *testing.T) {
	tr := newTest()
	if evs := applyAll(tr, listing(true, reportRow("a1", "queued")), listing(true)); len(messages(t, evs)) != 0 {
		t.Fatalf("a cancelled report showed: %+v", messages(t, evs))
	}

	tr = newTest()
	clock := fixedNow
	tr.now = func() time.Time { return clock }
	applyAll(tr, listing(true, reportRow("a1", "queued")))
	clock = fixedNow.Add(time.Hour)
	evs := applyAll(tr, hermes.Event{AgentID: "default", Body: hermes.ResumeSnapshot{Gap: true}})
	rs := reports(t, evs)
	if len(rs) != 1 || rs[0].ID != "rep:a1" || !rs[0].CreatedAt.Equal(fixedNow) || rs[0].Text != reportBody {
		t.Fatalf("after a gap: %+v", rs)
	}
}

// An automation row that is not a scheduled job's report (a wake-up after
// background work) is never a message.
func TestAutomationRowWithoutCronHeader(t *testing.T) {
	tr := newTest()
	row := hermes.PendingAdmission{AdmissionID: "w1", Status: "queued", Automation: true, Text: "[IMPORTANT: Background process proc_1 finished]"}
	evs := applyAll(tr, listing(true, row), started("w1"), listing(true))
	for _, m := range messages(t, evs) {
		if m.Role == protocol.RoleUser || m.Kind != "" {
			t.Fatalf("automation row became %+v", m)
		}
	}
}

// TakeUnannounced: a turn opened by a bare message.start that Hermes never
// listed as pending may be a report; once.
func TestTakeUnannounced(t *testing.T) {
	tr := newTest()
	applyAll(tr, started("a2"), completed("a2", "done"))
	if !tr.TakeUnannounced("a2") {
		t.Fatal("a bare turn is not unannounced")
	}
	if tr.TakeUnannounced("a2") {
		t.Fatal("TakeUnannounced is true twice")
	}

	applyAll(tr, listing(true, reportRow("a1", "queued")), started("a1"), completed("a1", ""))
	if tr.TakeUnannounced("a1") {
		t.Fatal("a listed report's turn is unannounced")
	}

	applyAll(tr,
		listing(true, row("u1", "in1", "queued", false, "hello")),
		started("u1"), completed("u1", "hi"))
	if tr.TakeUnannounced("u1") {
		t.Fatal("a listed prompt's turn is unannounced")
	}
	if tr.TakeUnannounced("never") {
		t.Fatal("an unknown admission is unannounced")
	}
}
