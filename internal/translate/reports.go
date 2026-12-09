package translate

import (
	"time"

	"hermelien/internal/hermes"
	"hermelien/internal/protocol"
)

// reportPrefix: a scheduled job's report seen live, "rep:" + admission id.
const reportPrefix = "rep:"

// ReportMessageID is the id of the report a scheduled job delivered to the
// chat as the Hermes admission admissionID.
func ReportMessageID(admissionID string) string { return reportPrefix + admissionID }

// reportPhase is where a scheduled job's report stands.
type reportPhase int

const (
	// reportWaiting: listed as queued; not shown.
	reportWaiting reportPhase = iota
	// reportDropped: it left the list without running (or so it seemed: its
	// turn starting still shows it).
	reportDropped
	// reportShown: its turn started; emitted (terminal).
	reportShown
)

// report is a scheduled job's delivery Hermes listed as pending.
type report struct {
	msg   protocol.Message // its message; CreatedAt is when it was first seen
	phase reportPhase
}

// ended: not waiting (registry: remembered, bounded).
func (r *report) ended() bool { return r.phase != reportWaiting }

// reportQueue follows the scheduled job reports Hermes lists as pending
// (automation rows whose text parses as one), by admission id. A report is
// never shown while queued; its message (ReportMessageID, KindReport, the
// job's name as Title and its body as Text) is emitted once, when its turn
// starts: it is listed as started, its message.start opens the turn, or it
// left the list after a gap. Like a typed input, one witnessed being sent
// takes that moment as its time; one sent only after a gap keeps the time it
// was first seen. One that leaves the list while queued, without a gap, was
// cancelled: it shows nothing.
type reportQueue struct {
	agentID   string
	sessionID string
	now       func() time.Time

	reports *registry[string, *report] // by admission id
	listing map[string]bool            // admission ids in the latest listing
}

func newReportQueue(agentID, sessionID string, now func() time.Time) *reportQueue {
	return &reportQueue{agentID: agentID, sessionID: sessionID, now: now, reports: newRegistry[string, *report](inputMemory)}
}

// listed applies Hermes's complete list of pending rows (gap: events were
// missed before it). Follow it with unlisted.
func (q *reportQueue) listed(rows []hermes.PendingAdmission, gap bool) []protocol.Event {
	var events []protocol.Event
	q.listing = map[string]bool{}
	for _, row := range rows {
		if !row.Automation || row.AdmissionID == "" {
			continue
		}
		title, body, ok := hermes.ParseScheduledReport(row.Text)
		if !ok {
			continue
		}
		q.listing[row.AdmissionID] = true
		r, ok := q.reports.get(row.AdmissionID)
		if !ok {
			r = &report{msg: protocol.Message{
				ID:        ReportMessageID(row.AdmissionID),
				AgentID:   q.agentID,
				SessionID: q.sessionID,
				Role:      protocol.RoleUser,
				Kind:      protocol.KindReport,
				Title:     title,
				Text:      body,
				State:     protocol.StateComplete,
				CreatedAt: q.now().UTC(),
			}}
			q.reports.add(row.AdmissionID, r)
		}
		if row.Status != "queued" {
			// Listed as started: sent now (after a gap, when is unknown).
			at := q.now().UTC()
			if gap {
				at = r.msg.CreatedAt
			}
			events = append(events, q.show(row.AdmissionID, r, at)...)
		}
	}
	return events
}

// unlisted settles the waiting reports the latest listing left out: after a
// gap they may have run (shown, keeping their time); otherwise they were
// cancelled.
func (q *reportQueue) unlisted(gap bool) []protocol.Event {
	var events []protocol.Event
	for adm, r := range q.reports.each {
		if q.listing[adm] || r.phase != reportWaiting {
			continue
		}
		if gap {
			events = append(events, q.show(adm, r, r.msg.CreatedAt)...)
			continue
		}
		r.phase = reportDropped
		q.reports.end(adm)
	}
	q.listing = nil
	return events
}

// started: the turn of admission adm started at at, so its report (if any,
// and not shown yet) is shown.
func (q *reportQueue) started(adm string, at time.Time) []protocol.Event {
	r, ok := q.reports.get(adm)
	if !ok {
		return nil
	}
	return q.show(adm, r, at)
}

// known reports whether adm is (or was) a report Hermes listed as pending.
func (q *reportQueue) known(adm string) bool {
	_, ok := q.reports.get(adm)
	return ok
}

// show emits report r at at, once.
func (q *reportQueue) show(adm string, r *report, at time.Time) []protocol.Event {
	if r.phase == reportShown {
		return nil
	}
	r.phase = reportShown
	r.msg.CreatedAt = at
	q.reports.end(adm)
	return []protocol.Event{protocol.MessageUpserted(r.msg)}
}

// unannouncedMemory bounds how many turns opened by a bare message.start
// are remembered until their completion.
const unannouncedMemory = 256

// TakeUnannounced reports whether the turn of admissionID was opened by a
// plain message.start Hermes never listed as pending (neither a typed input
// nor a scheduled job's report), and forgets it: true at most once. Such a
// turn may have been a scheduled job's report Hermes delivered without
// listing it; the server reads it from the transcript.
func (t *Translator) TakeUnannounced(admissionID string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.unannounced.Get(admissionID); !ok {
		return false
	}
	t.unannounced.Delete(admissionID)
	return true
}
