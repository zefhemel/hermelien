package hermes

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

const cronHeader = "[Cronjob \"Plant watering\" output — scheduled job, not the user. Review it, act on anything that needs action, and summarize for the chat.]\n\n"

func TestParseScheduledReport(t *testing.T) {
	title, body, ok := ParseScheduledReport(cronHeader + "## Garden\n- tomatoes: watered")
	if !ok || title != "Plant watering" || body != "## Garden\n- tomatoes: watered" {
		t.Errorf("ParseScheduledReport = %q, %q, %v", title, body, ok)
	}
	title, body, ok = ParseScheduledReport("[Cronjob \"Say \"hi\"\" output — scheduled job, not the user. Summarize it.]\n\nhello")
	if !ok || title != `Say "hi"` || body != "hello" {
		t.Errorf("quoted name = %q, %q, %v", title, body, ok)
	}
	for _, s := range []string{
		"## Garden\n- tomatoes: watered",
		"[Cronjob \"Plant watering\" output — a different note.]\n\nbody",
		"Plant watering report: " + cronHeader + "body",
	} {
		if title, body, ok := ParseScheduledReport(s); ok {
			t.Errorf("ParseScheduledReport(%q) = %q, %q, true", s, title, body)
		}
	}
}

func TestLegacyWorkNotice(t *testing.T) {
	for s, want := range map[string]bool{
		"[ASYNC DELEGATION COMPLETE — x]\nbody":           true,
		"[IMPORTANT: Background process proc_1 finished]": true,
		"[IMPORTANT] read this":                           false,
		"Please do the async delegation":                  false,
	} {
		if got := LegacyWorkNotice(s); got != want {
			t.Errorf("LegacyWorkNotice(%q) = %v, want %v", s, got, want)
		}
	}
}

func row(t *testing.T, js string) transcriptRow {
	t.Helper()
	var r transcriptRow
	if err := json.Unmarshal([]byte(js), &r); err != nil {
		t.Fatal(err)
	}
	return r
}

// A scheduled job's report is a bubble of its own kind, typed or not; a
// legacy untyped wake-up row is a finished-work notice; other machine rows
// stay dropped.
func TestBubbleKinds(t *testing.T) {
	cron, _ := json.Marshal(cronHeader + "## Garden\n- tomatoes: watered")
	for _, dk := range []string{"null", `"internal_notification"`} {
		m, ok := row(t, `{"role":"user","row_id":7,"row_kind":"message","display_kind":`+dk+`,"text":`+string(cron)+`,"timestamp":1796737115.5}`).bubble()
		if !ok || m.Kind != RowReport || m.Title != "Plant watering" || m.Text != "## Garden\n- tomatoes: watered" || m.ID != "7" || m.Role != "user" {
			t.Errorf("display_kind %s: %+v %v", dk, m, ok)
		}
	}
	if m, ok := row(t, `{"role":"user","row_id":8,"row_kind":"message","display_kind":"internal_notification","text":"Something internal","timestamp":1796737115.5}`).bubble(); ok {
		t.Errorf("internal notification without a report became a bubble: %+v", m)
	}
	m, ok := row(t, `{"role":"user","row_id":9,"row_kind":"message","text":"[ASYNC DELEGATION COMPLETE — deleg_1]\nThe sheep were counted.","timestamp":1796737115.5}`).bubble()
	if !ok || m.Kind != RowWorkDone || m.Role != "user" {
		t.Errorf("legacy async row: %+v %v", m, ok)
	}
	if m, ok := row(t, `{"role":"user","row_id":10,"row_kind":"message","display_kind":"model_switch","text":`+string(cron)+`,"timestamp":1796737115.5}`).bubble(); ok {
		t.Errorf("model_switch row became a bubble: %+v", m)
	}
	if m, ok := row(t, `{"role":"user","row_id":11,"row_kind":"message","text":"Water the plants","timestamp":1796737115.5}`).bubble(); !ok || m.Kind != RowChat {
		t.Errorf("chat row: %+v %v", m, ok)
	}
}

// A typed wake-up row (process_complete / async_delegation_complete) is a
// finished-work bubble whose Work is parsed from its display text, as the
// live wake-up is.
func TestBubbleTypedWakeUp(t *testing.T) {
	m, ok := row(t, `{"role":"user","row_id":12,"row_kind":"message","display_kind":"async_delegation_complete","display_metadata":{"display_text":"Subagent Task Completed: Sort the photo folders"},"text":"[ASYNC DELEGATION BATCH COMPLETE — deleg_1a]\nThe folders are sorted.","timestamp":1796737115.5}`).bubble()
	if !ok || m.Kind != RowWorkDone || m.Role != "user" || m.ID != "12" || m.Work == nil || m.Work.Delegation == nil ||
		m.Work.Delegation.Text != "Sort the photo folders" || m.Work.Delegation.ID != "deleg_1a" || m.Work.Delegation.Interrupted {
		t.Fatalf("delegation row: %+v %v", m, ok)
	}
	m, ok = row(t, `{"role":"user","row_id":13,"row_kind":"message","display_kind":"async_delegation_complete","display_metadata":{"display_text":"Subagent Task Interrupted: Count the sheep"},"text":"[ASYNC DELEGATION BATCH COMPLETE — deleg_2b]","timestamp":1796737115.5}`).bubble()
	if !ok || m.Work == nil || m.Work.Delegation == nil || !m.Work.Delegation.Interrupted || m.Work.Delegation.Text != "Count the sheep" {
		t.Fatalf("interrupted row: %+v %v", m, ok)
	}
	m, ok = row(t, `{"role":"user","row_id":14,"row_kind":"message","display_kind":"process_complete","display_metadata":{"display_text":"Background Process Finished: sleep 20"},"text":"[IMPORTANT: Background process proc_c0ffee completed normally (exit code 0).\nCommand: sleep 20","timestamp":1796737115.5}`).bubble()
	if !ok || m.Kind != RowWorkDone || m.Work == nil || m.Work.Process == nil || m.Work.Process.ProcID != "proc_c0ffee" ||
		m.Work.Process.Command != "sleep 20" || m.Work.Process.ExitCode == nil || *m.Work.Process.ExitCode != 0 {
		t.Fatalf("process row: %+v %v", m, ok)
	}
	// A legacy untyped wake-up has no Work.
	if m, ok := row(t, `{"role":"user","row_id":15,"row_kind":"message","text":"[ASYNC DELEGATION COMPLETE — deleg_1]\nDone.","timestamp":1796737115.5}`).bubble(); !ok || m.Work != nil {
		t.Errorf("legacy row: %+v %v", m, ok)
	}
}

// The owner's own words sent mid-turn (a steer) or as a slash skill command
// are chat, whichever app sent them; other typed user rows stay dropped.
func TestBubbleKeepsSteerAndSkillRows(t *testing.T) {
	m, ok := row(t, `{"role":"user","row_id":20,"row_kind":"message","display_kind":"steer","display_metadata":{"submission_id":"c7"},"text":"also check the attic","timestamp":1796737115.5}`).bubble()
	if !ok || m.Kind != RowChat || m.Role != "user" || m.Text != "also check the attic" || m.ID != "20" || m.SubmissionID != "c7" {
		t.Errorf("steer row: %+v %v", m, ok)
	}
	m, ok = row(t, `{"role":"user","row_id":21,"row_kind":"message","display_kind":"skill_invocation","text":"/plan trip","timestamp":1796737115.5}`).bubble()
	if !ok || m.Kind != RowChat || m.Text != "/plan trip" || m.SubmissionID != "" {
		t.Errorf("skill row: %+v %v", m, ok)
	}
	if m, ok := row(t, `{"role":"user","row_id":22,"row_kind":"message","display_kind":"auto_continue","text":"Continue.","timestamp":1796737115.5}`).bubble(); ok {
		t.Errorf("auto_continue row became a bubble: %+v", m)
	}
}

// page decodes a synthetic session.transcript page's rows.
func page(t *testing.T, rows ...string) []transcriptRow {
	t.Helper()
	var res transcriptResult
	if err := json.Unmarshal([]byte(`{"rows":[`+strings.Join(rows, ",")+`]}`), &res); err != nil {
		t.Fatal(err)
	}
	return res.Rows
}

// Tool rows fold into the Steps of the next assistant bubble: only their
// name and context (never their output) are read.
func TestTranscriptFoldsToolRowsIntoSteps(t *testing.T) {
	got := pageBubbles(page(t,
		`{"role":"user","row_id":1,"row_kind":"message","text":"U","timestamp":1796737115.5}`,
		`{"role":"assistant","row_id":2,"row_kind":"message","text":"","tool_calls":[{"id":"c1"},{"id":"c2"}],"timestamp":1796737116}`,
		`{"role":"tool","row_kind":"message","name":"terminal","context":"ls","args":"{\"command\":\"ls\"}","content":"a.txt","tool_call_id":"c1","timestamp":1796737117}`,
		`{"role":"tool","row_kind":"message","name":"clarify","context":"Which day?","content":"Tuesday","tool_call_id":"c2","timestamp":1796737118}`,
		`{"role":"assistant","row_id":5,"row_kind":"message","text":"Done.","timestamp":1796737119}`,
	))
	if len(got) != 2 || got[0].Text != "U" || len(got[0].Steps) != 0 || got[1].Text != "Done." {
		t.Fatalf("bubbles = %+v", got)
	}
	want := []ToolStep{{ID: "c1", Name: "terminal", Context: "ls"}, {ID: "c2", Name: "clarify", Context: "Which day?"}}
	if !reflect.DeepEqual(got[1].Steps, want) {
		t.Errorf("steps = %+v, want %+v", got[1].Steps, want)
	}
}

// Steps never cross a user row: tools before it belong to a turn whose
// reply never came.
func TestTranscriptStepsResetAtUserRows(t *testing.T) {
	got := pageBubbles(page(t,
		`{"role":"tool","row_kind":"message","name":"terminal","context":"ls","tool_call_id":"c1","timestamp":1796737115}`,
		`{"role":"user","row_id":2,"row_kind":"message","text":"U","timestamp":1796737116}`,
		`{"role":"assistant","row_id":3,"row_kind":"message","text":"Hi.","timestamp":1796737117}`,
	))
	if len(got) != 2 || got[1].Text != "Hi." || got[1].Steps != nil {
		t.Errorf("bubbles = %+v", got)
	}
}

// Steps whose assistant row is on a newer page are dropped, not handed to
// another bubble.
func TestTranscriptDropsStepsWithoutTheirReply(t *testing.T) {
	got := pageBubbles(page(t,
		`{"role":"assistant","row_id":1,"row_kind":"message","text":"Earlier.","timestamp":1796737114}`,
		`{"role":"user","row_id":2,"row_kind":"message","text":"U","timestamp":1796737115}`,
		`{"role":"assistant","row_id":3,"row_kind":"message","text":"","timestamp":1796737116}`,
		`{"role":"tool","row_kind":"message","name":"terminal","context":"ls","tool_call_id":"c1","timestamp":1796737117}`,
	))
	if len(got) != 2 || got[0].Steps != nil || got[1].Steps != nil {
		t.Errorf("bubbles = %+v", got)
	}
}

// A tool row Hermes names "tool_call" is named by its label, as the live
// tool.start names it.
func TestTranscriptToolNameFromLabel(t *testing.T) {
	got := pageBubbles(page(t,
		`{"role":"tool","row_kind":"message","name":"tool_call","labels":[{"kind":"tool","name":"process_manage","text":"Process Manage"}],"context":"poll proc_1","tool_call_id":"c1","timestamp":1796737115}`,
		`{"role":"assistant","row_id":2,"row_kind":"message","text":"Still running.","timestamp":1796737116}`,
	))
	if len(got) != 1 || len(got[0].Steps) != 1 || got[0].Steps[0].Name != "process_manage" {
		t.Errorf("bubbles = %+v", got)
	}
}

// A compaction marker is a RowCompaction bubble under its row id (or
// "compaction:" + its unix time without one); the summary, written for the
// model, is not carried. A failed turn's assistant row keeps its
// display_kind and its text.
func TestBubbleCompactionAndFailedTurn(t *testing.T) {
	m, ok := row(t, `{"role":"system","row_kind":"compaction","row_id":7,"text":"The owner asked about tomatoes; the agent watered them.","compacted_messages":12,"timestamp":1796737115.5}`).bubble()
	if !ok || m.Kind != RowCompaction || m.ID != "7" || m.Text != "" || !m.CreatedAt.Equal(time.Unix(1796737115, 5e8)) {
		t.Errorf("compaction = %+v, %v", m, ok)
	}
	m, ok = row(t, `{"role":"system","row_kind":"compaction","row_id":null,"text":"A summary.","timestamp":1796737115.5}`).bubble()
	if !ok || m.Kind != RowCompaction || m.ID != "compaction:1796737115" {
		t.Errorf("compaction without a row id = %+v, %v", m, ok)
	}
	m, ok = row(t, `{"role":"assistant","row_id":8,"row_kind":"message","display_kind":"failed_turn","text":"Sorry, this reply ran into a problem.","timestamp":1796737116}`).bubble()
	if !ok || m.DisplayKind != "failed_turn" || m.Text != "Sorry, this reply ran into a problem." || m.Kind != RowChat {
		t.Errorf("failed turn = %+v, %v", m, ok)
	}
}

// A compaction marker between a turn's tool rows and its reply takes none
// of the reply's steps.
func TestTranscriptCompactionKeepsNoSteps(t *testing.T) {
	got := pageBubbles(page(t,
		`{"role":"user","row_id":1,"row_kind":"message","text":"U","timestamp":1796737115}`,
		`{"role":"tool","row_kind":"message","name":"terminal","context":"ls","tool_call_id":"c1","timestamp":1796737116}`,
		`{"role":"system","row_kind":"compaction","row_id":3,"text":"A summary.","timestamp":1796737117}`,
		`{"role":"assistant","row_id":4,"row_kind":"message","text":"Done.","timestamp":1796737118}`,
	))
	if len(got) != 3 || got[1].Kind != RowCompaction || got[1].Steps != nil || len(got[2].Steps) != 1 {
		t.Errorf("bubbles = %+v", got)
	}
}
