package server

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"hermelien/internal/hermes"
	"hermelien/internal/journal"
	"hermelien/internal/protocol"
)

// A synthetic scheduled job delivery, as the transcript stores it.
const (
	fallbackBody = "## Garden\n- tomatoes: watered"
	fallbackText = "[Cronjob \"Plant watering\" output — scheduled job, not the user. Review it, act on anything that needs action, and summarize for the chat.]\n\n" + fallbackBody
)

// countingPort is a stubPort that counts History calls.
type countingPort struct {
	*stubPort
	histories atomic.Int32
}

func (p *countingPort) History(ctx context.Context, chat, before string, limit int) ([]hermes.RawMessage, error) {
	p.histories.Add(1)
	return p.stubPort.History(ctx, chat, before, limit)
}

// reportEnv runs a server over a known chat (so nothing is backfilled) whose
// transcript ends with a scheduled job's report (r:50) and its reply.
func reportEnv(t *testing.T, prep func(j *journal.Journal)) (*env, *countingPort) {
	t.Helper()
	at := time.Now().Add(-time.Minute).UTC().Truncate(time.Millisecond)
	port := &countingPort{stubPort: newStubPort(0, at)}
	port.rows = []hermes.RawMessage{
		{ID: "50", Role: "user", Kind: hermes.RowReport, Title: "Plant watering", Text: fallbackBody, CreatedAt: at},
		{ID: "51", Role: "assistant", Text: "All watered.", CreatedAt: at.Add(time.Second)},
	}
	e := newStubEnv(t, port, func(j *journal.Journal) {
		old := protocol.Message{ID: "r:1", AgentID: "default", Role: protocol.RoleUser, Text: "earlier", State: protocol.StateComplete, CreatedAt: at.Add(-time.Hour)}
		if _, err := j.Append(protocol.MessageUpserted(old)); err != nil {
			t.Fatal(err)
		}
		if prep != nil {
			prep(j)
		}
	})
	return e, port
}

// waitHistories waits until History was called n times.
func waitHistories(t *testing.T, p *countingPort, n int32) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for p.histories.Load() < n {
		if time.Now().After(deadline) {
			t.Fatalf("History called %d times, want %d", p.histories.Load(), n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A turn Hermes never listed as pending (message.start is {}) may be a
// scheduled job's report: after it completes, the report is read from the
// transcript and journaled.
func TestReportFallbackFromTranscript(t *testing.T) {
	e, port := reportEnv(t, nil)
	port.events <- delivered(hev("message.start", "a9", 0, `{}`), "e:1")
	port.events <- delivered(hev("message.complete", "a9", 0, `{"text":"All watered."}`), "e:2")
	ms := waitMessages(t, e.j, func(ms []protocol.Message) bool { return byID(ms)["r:50"].ID != "" })
	r := byID(ms)["r:50"]
	if r.Kind != protocol.KindReport || r.Title != "Plant watering" || r.Text != fallbackBody || r.Role != protocol.RoleUser {
		t.Fatalf("report %+v", r)
	}
	if _, ok := byID(ms)["r:51"]; ok {
		t.Fatalf("the fallback journaled a reply: %+v", ms)
	}
}

// A report journaled live is not journaled again from the transcript.
func TestReportFallbackSkipsLiveCopy(t *testing.T) {
	e, port := reportEnv(t, func(j *journal.Journal) {
		live := protocol.Message{ID: "rep:a9", AgentID: "default", Role: protocol.RoleUser, Kind: protocol.KindReport,
			Title: "Plant watering", Text: fallbackBody, State: protocol.StateComplete, CreatedAt: time.Now().Add(-time.Minute).UTC()}
		if _, err := j.Append(protocol.MessageUpserted(live)); err != nil {
			t.Fatal(err)
		}
	})
	port.events <- delivered(hev("message.start", "a9", 0, `{}`), "e:1")
	port.events <- delivered(hev("message.complete", "a9", 0, `{"text":"All watered."}`), "e:2")
	waitHistories(t, port, 1)
	time.Sleep(200 * time.Millisecond)
	if _, ok := byID(journalMessages(t, e.j))["r:50"]; ok {
		t.Fatal("the live report was journaled twice")
	}
}

// A turn whose pending row was seen is announced: the transcript is not read.
func TestReportFallbackNotForAnnouncedTurn(t *testing.T) {
	e, port := reportEnv(t, nil)
	running := true
	rows := []hermes.PendingAdmission{{AdmissionID: "a7", InputID: "in7", Status: "queued", Text: "hello"}}
	port.events <- hermes.Event{AgentID: "default", Body: hermes.SessionInfo{Running: &running, Pending: &rows}}
	port.events <- delivered(hev("message.start", "a7", 0, `{}`), "e:1")
	port.events <- delivered(hev("message.complete", "a7", 0, `{"text":"hi"}`), "e:2")
	waitMessages(t, e.j, func(ms []protocol.Message) bool { return byID(ms)["a:a7"].State == protocol.StateComplete })
	time.Sleep(200 * time.Millisecond)
	if n := port.histories.Load(); n != 0 {
		t.Fatalf("History called %d times for an announced turn", n)
	}
}
