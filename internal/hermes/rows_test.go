package hermes

import (
	"encoding/json"
	"testing"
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
