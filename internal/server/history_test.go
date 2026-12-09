package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"hermelien/internal/hermes"
	"hermelien/internal/journal"
	"hermelien/internal/protocol"
)

func getHistory(t *testing.T, base, query string) []protocol.Message {
	t.Helper()
	res, err := http.Get(base + "/api/history?" + query)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 || !strings.HasPrefix(res.Header.Get("Content-Type"), "application/json") {
		t.Fatalf("%s: status %d, type %q", query, res.StatusCode, res.Header.Get("Content-Type"))
	}
	var msgs []protocol.Message
	if err := json.NewDecoder(res.Body).Decode(&msgs); err != nil {
		t.Fatal(err)
	}
	if msgs == nil {
		t.Fatalf("%s: null instead of []", query)
	}
	for i, m := range msgs {
		if m.AgentID != "default" || !strings.HasPrefix(m.ID, "r:") || m.State != protocol.StateComplete {
			t.Fatalf("message %+v", m)
		}
		if i > 0 && m.CreatedAt.Before(msgs[i-1].CreatedAt) {
			t.Fatal("history not oldest first")
		}
	}
	return msgs
}

func ids(ms []protocol.Message) string {
	var out []string
	for _, m := range ms {
		out = append(out, m.ID)
	}
	return strings.Join(out, ",")
}

func TestHistoryEndpoint(t *testing.T) {
	base := time.Unix(1_800_000_000, 0)
	port := newStubPort(20, base)
	// A live message sent through Hermelien after row 109 (row 110 and later
	// were created after it).
	liveAt := base.Add(9*time.Minute + 30*time.Second)
	e := newStubEnv(t, port, func(j *journal.Journal) {
		j.Append(protocol.MessageUpserted(protocol.Message{
			ID: "u:live", AgentID: "default", ClientID: "live", Role: protocol.RoleUser,
			Text: "hi", State: protocol.StateComplete, CreatedAt: liveAt,
		}))
	})

	if got := ids(getHistory(t, e.hs.URL, "agentId=default&before=&limit=3")); got != "r:117,r:118,r:119" {
		t.Fatalf("latest: %s", got)
	}
	if got := ids(getHistory(t, e.hs.URL, "agentId=default&before=r:117&limit=2")); got != "r:115,r:116" {
		t.Fatalf("before r:117: %s", got)
	}
	if got := ids(getHistory(t, e.hs.URL, "agentId=default&before=u:live&limit=3")); got != "r:107,r:108,r:109" {
		t.Fatalf("before u:live: %s", got)
	}
	if got := ids(getHistory(t, e.hs.URL, "agentId=default&before=r:100&limit=3")); got != "" {
		t.Fatalf("before the first row: %s", got)
	}
	if got := ids(getHistory(t, e.hs.URL, "agentId=default&before=unknown-id&limit=3")); got != "" {
		t.Fatalf("before an unknown id: %s", got)
	}

	res, err := http.Get(e.hs.URL + "/api/history?agentId=nobody")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown agent: status %d", res.StatusCode)
	}
}

func TestHistoryDropsOnlyCopiesOfLiveSends(t *testing.T) {
	base := time.Unix(1_800_000_000, 0)
	port := newStubPort(6, base)             // rows 100..105; even rows are user rows
	port.rows[2].SubmissionID = "sent-live"  // r:102 is Hermes's copy of u:sent-live
	port.rows[4].SubmissionID = "backfilled" // r:104 was journaled as itself
	e := newStubEnv(t, port, func(j *journal.Journal) {
		j.Append(
			protocol.MessageUpserted(protocol.Message{
				ID: "u:sent-live", AgentID: "default", ClientID: "sent-live", Role: protocol.RoleUser,
				Text: "row 2", State: protocol.StateComplete, CreatedAt: base.Add(2 * time.Minute),
			}),
			protocol.MessageUpserted(protocol.Message{
				ID: "r:104", AgentID: "default", ClientID: "backfilled", Role: protocol.RoleUser,
				Text: "row 4", State: protocol.StateComplete, CreatedAt: base.Add(4 * time.Minute),
			}),
		)
	})
	if got := ids(getHistory(t, e.hs.URL, "agentId=default&limit=10")); got != "r:100,r:101,r:103,r:104,r:105" {
		t.Fatalf("history: %s", got)
	}
}

// A scheduled job's report journaled live (rep:) and its transcript copy
// (another id, same kind, title and text) are one row when they are within
// 15 minutes of each other: history leaves the copy out.
func TestHistoryDropsJournaledReportCopy(t *testing.T) {
	t0 := time.Unix(1_800_000_000, 0)
	for _, c := range []struct {
		name string
		at   time.Duration
		want string
	}{
		{"copy", 40 * time.Second, "r:10"},
		{"later run", 20 * time.Minute, "r:9,r:10"},
	} {
		t.Run(c.name, func(t *testing.T) {
			port := newStubPort(0, t0)
			port.rows = []hermes.RawMessage{
				{ID: "9", Role: "user", Kind: hermes.RowReport, Title: "Plant watering", Text: "## Garden\n- tomatoes: watered", CreatedAt: t0.Add(c.at)},
				{ID: "10", Role: "assistant", Text: "The tomatoes are fine.", CreatedAt: t0.Add(c.at + time.Second)},
			}
			e := newStubEnv(t, port, func(j *journal.Journal) {
				j.Append(protocol.MessageUpserted(protocol.Message{
					ID: "rep:a1", AgentID: "default", Role: protocol.RoleUser, Kind: protocol.KindReport,
					Title: "Plant watering", Text: "## Garden\n- tomatoes: watered", State: protocol.StateComplete, CreatedAt: t0,
				}))
			})
			if got := ids(getHistory(t, e.hs.URL, "agentId=default&limit=10")); got != c.want {
				t.Fatalf("history: %s, want %s", got, c.want)
			}
		})
	}
}

// Two journaled transcript copies (r:) of identical machine rows within the
// window are two runs, not a live copy and its transcript copy: history
// keeps both.
func TestHistoryKeepsIdenticalTranscriptRows(t *testing.T) {
	t0 := time.Unix(1_800_000_000, 0)
	notice := func(id string, at time.Time) protocol.Message {
		return protocol.Message{ID: id, AgentID: "default", Role: protocol.RoleUser, Kind: protocol.KindNotice,
			Text: "Background task finished", State: protocol.StateComplete, CreatedAt: at}
	}
	port := newStubPort(0, t0)
	port.rows = []hermes.RawMessage{
		{ID: "11", Role: "user", Kind: hermes.RowWorkDone, Text: "[ASYNC DELEGATION COMPLETE — deleg_1]\nfence painted", CreatedAt: t0},
		{ID: "12", Role: "assistant", Text: "The fence is painted.", CreatedAt: t0.Add(time.Second)},
		{ID: "15", Role: "user", Kind: hermes.RowWorkDone, Text: "[ASYNC DELEGATION COMPLETE — deleg_2]\ngate oiled", CreatedAt: t0.Add(5 * time.Minute)},
		{ID: "16", Role: "assistant", Text: "The gate is oiled.", CreatedAt: t0.Add(5*time.Minute + time.Second)},
	}
	e := newStubEnv(t, port, func(j *journal.Journal) {
		j.Append(protocol.MessageUpserted(notice("r:11", t0)), protocol.MessageUpserted(notice("r:15", t0.Add(5*time.Minute))))
	})
	if got := ids(getHistory(t, e.hs.URL, "agentId=default&limit=10")); got != "r:11,r:12,r:15,r:16" {
		t.Fatalf("history: %s, want r:11,r:12,r:15,r:16", got)
	}
}

// A finished-work notice journaled live (n:) and its transcript copy 10 s
// later (a typed wake-up row) are one row: history leaves the copy out.
func TestHistoryDropsJournaledNoticeCopy(t *testing.T) {
	t0 := time.Unix(1_800_000_000, 0)
	port := newStubPort(0, t0)
	port.rows = []hermes.RawMessage{
		{ID: "12", Role: "user", Kind: hermes.RowWorkDone, Text: "[ASYNC DELEGATION BATCH COMPLETE — deleg_1]\nThe folders are sorted.",
			Work: &hermes.WakeUp{Delegation: &hermes.DelegEnd{ID: "deleg_1", Text: "Sort the photo folders"}}, CreatedAt: t0.Add(10 * time.Second)},
		{ID: "13", Role: "assistant", Text: "The photo folders are sorted.", CreatedAt: t0.Add(11 * time.Second)},
	}
	e := newStubEnv(t, port, func(j *journal.Journal) {
		j.Append(protocol.MessageUpserted(protocol.Message{
			ID: "n:a5", AgentID: "default", Role: protocol.RoleUser, Kind: protocol.KindNotice,
			Text: "Background task finished · Sort the photo folders", State: protocol.StateComplete, CreatedAt: t0,
		}))
	})
	if got := ids(getHistory(t, e.hs.URL, "agentId=default&limit=10")); got != "r:13" {
		t.Fatalf("history: %s, want r:13", got)
	}
}
