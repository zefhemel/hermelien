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
	if evs := tr.ReconcileGap(rows, nil, resumed, tr.GapMark(), newFakeJournal(live, reply)); len(evs) != 0 {
		t.Fatalf("known report journaled %+v", messages(t, evs))
	}
	rows = FromHistory("default", []hermes.RawMessage{
		{ID: "11", Role: "user", Kind: hermes.RowReport, Title: "Plant watering", Text: "## Garden, again", CreatedAt: base.Add(time.Hour)},
		rawRow("12", "assistant", "Watered again.", base.Add(time.Hour+time.Second), ""),
	})
	if got := messages(t, tr.ReconcileGap(rows, nil, resumed, tr.GapMark(), newFakeJournal(live, reply))); ids(got) != "r:11 r:12" {
		t.Fatalf("new report: %+v", got)
	}
}

// A wake-up for finished background work shows a notice (n:<admission>)
// 1 ms before its reply opens, then the task ends as before. A process
// notice never shows its command; a repeated wake-up adds nothing.
func TestWakeUpNotice(t *testing.T) {
	tr := newTest()
	evs, _ := tr.Apply(ev("message.start", "a5", 4, `{"display_kind":"async_delegation_complete","display_text":"Subagent Task Completed: Sort the photo folders","text":"[ASYNC DELEGATION BATCH COMPLETE — deleg_1]\nThe folders are sorted."}`))
	var order []string
	for _, e := range evs {
		switch e.Type {
		case protocol.TypeMessageUpserted, protocol.TypeTaskUpserted:
			order = append(order, string(e.Type))
		}
	}
	if want := []string{string(protocol.TypeMessageUpserted), string(protocol.TypeMessageUpserted), string(protocol.TypeTaskUpserted)}; strings.Join(order, " ") != strings.Join(want, " ") {
		t.Fatalf("order %v", order)
	}
	ms := messages(t, evs)
	n, reply := ms[0], ms[1]
	if n.ID != "n:a5" || n.ID != NoticeMessageID("a5") || n.Kind != protocol.KindNotice || n.Role != protocol.RoleUser || n.AgentID != "default" ||
		n.Text != "Background task finished · Sort the photo folders" || n.State != protocol.StateComplete || n.Title != "" {
		t.Errorf("notice %+v", n)
	}
	if reply.ID != "a:a5" || reply.State != protocol.StateStreaming || !n.CreatedAt.Equal(reply.CreatedAt.Add(-time.Millisecond)) {
		t.Errorf("reply %+v (notice at %v)", reply, n.CreatedAt)
	}
	if ts := tasks(t, evs); len(ts) != 1 || ts[0].State != protocol.TaskDone || ts[0].Title != "Sort the photo folders" {
		t.Errorf("task %+v", ts)
	}
	again, _ := tr.Apply(ev("message.start", "a5", 4, `{"display_kind":"async_delegation_complete","display_text":"Subagent Task Completed: Sort the photo folders","text":"[ASYNC DELEGATION BATCH COMPLETE — deleg_1]"}`))
	if len(messages(t, again)) != 0 {
		t.Errorf("repeated wake-up: %+v", messages(t, again))
	}

	evs, _ = newTest().Apply(ev("message.start", "p1", 4, `{"display_kind":"process_complete","display_text":"Background Process Finished: rsync -a ~/secret-photos /backup","text":"[IMPORTANT: Background process proc_beef completed normally (exit code 0).\nCommand: rsync -a ~/secret-photos /backup"}`))
	ms = messages(t, evs)
	if len(ms) != 2 || ms[0].ID != "n:p1" || ms[0].Text != "Background task finished" {
		t.Fatalf("process wake-up %+v", ms)
	}
	for _, m := range ms {
		if strings.Contains(m.Text, "rsync") || strings.Contains(m.Title, "rsync") {
			t.Errorf("command shown: %+v", m)
		}
	}
}

func TestWorkNotice(t *testing.T) {
	for _, c := range []struct {
		w    hermes.WakeUp
		want string
	}{
		{hermes.WakeUp{Process: &hermes.ProcEnd{ProcID: "proc_1", Command: "make test"}}, "Background task finished"},
		{hermes.WakeUp{Delegation: &hermes.DelegEnd{ID: "deleg_1", Text: "Sort the photo folders"}}, "Background task finished · Sort the photo folders"},
		{hermes.WakeUp{Delegation: &hermes.DelegEnd{ID: "deleg_1"}}, "Background task finished"},
		{hermes.WakeUp{Delegation: &hermes.DelegEnd{ID: "deleg_1", Interrupted: true, Text: "Run `sleep 90` then **count**\nmore"}}, "Background task stopped · Run sleep 90 then count"},
		{hermes.WakeUp{Delegation: &hermes.DelegEnd{Text: strings.Repeat("sheep ", 30)}}, "Background task finished · " + plainTitle(strings.Repeat("sheep ", 30), maxTitle)},
		{hermes.WakeUp{}, "Background task finished"},
	} {
		if got := workNotice(c.w); got != c.want {
			t.Errorf("workNotice(%+v) = %q, want %q", c.w, got, c.want)
		}
	}
}

// A typed wake-up row read from the transcript gives the live notice's text.
func TestFromHistoryWakeUpNotice(t *testing.T) {
	w := hermes.WakeUp{Delegation: &hermes.DelegEnd{ID: "deleg_1", Text: "Sort the photo folders"}}
	live := messages(t, func() []protocol.Event {
		evs, _ := newTest().Apply(ev("message.start", "a5", 4, `{"display_kind":"async_delegation_complete","display_text":"Subagent Task Completed: Sort the photo folders","text":"[ASYNC DELEGATION BATCH COMPLETE — deleg_1]"}`))
		return evs
	}())[0]
	got := FromHistory("default", []hermes.RawMessage{
		{ID: "12", Role: "user", Kind: hermes.RowWorkDone, Work: &w, Text: "[ASYNC DELEGATION BATCH COMPLETE — deleg_1]\nThe folders are sorted.", CreatedAt: fixedNow},
		{ID: "13", Role: "user", Kind: hermes.RowWorkDone, Work: &hermes.WakeUp{Process: &hermes.ProcEnd{Command: "make test"}}, Text: "[IMPORTANT: Background process proc_1 completed]", CreatedAt: fixedNow},
	})
	if len(got) != 2 || got[0].Kind != protocol.KindNotice || got[0].Role != protocol.RoleUser || got[0].Text != live.Text || got[0].ID != "r:12" {
		t.Fatalf("history %+v, live %+v", got, live)
	}
	if got[1].Text != "Background task finished" {
		t.Errorf("process %+v", got[1])
	}
}

// A failed turn's assistant row is a failed reply keeping Hermes's text, as
// a reply that failed live reads.
func TestFromHistoryFailedTurn(t *testing.T) {
	got := FromHistory("default", []hermes.RawMessage{
		{ID: "20", Role: "assistant", DisplayKind: "failed_turn", Text: "Sorry, this reply ran into a problem.", CreatedAt: fixedNow},
	})
	if len(got) != 1 || got[0].State != protocol.StateFailed || got[0].Text != "Sorry, this reply ran into a problem." ||
		got[0].Role != protocol.RoleAgent || got[0].Kind != "" || got[0].ID != "r:20" {
		t.Fatalf("history %+v", got)
	}
}

// A compaction marker is an agent notice, "Earlier conversation
// summarized", under r:<row id> (r:compaction:<unix time> without one); the
// summary is never shown.
func TestFromHistoryCompaction(t *testing.T) {
	const summary = "The owner asked about tomatoes; the agent watered them."
	got := FromHistory("default", []hermes.RawMessage{
		rawRow("6", "user", "Water the tomatoes", fixedNow.Add(-time.Minute), ""),
		{ID: "7", Role: "system", Kind: hermes.RowCompaction, Text: summary, CreatedAt: fixedNow},
		{Role: "system", Kind: hermes.RowCompaction, Text: summary, CreatedAt: time.Unix(1796737115, 5e8)},
		rawRow("8", "assistant", "Watered.", fixedNow.Add(time.Second), ""),
	})
	if ids(got) != "r:6 r:7 r:compaction:1796737115 r:8" {
		t.Fatalf("messages %+v", got)
	}
	for _, n := range got[1:3] {
		if n.Role != protocol.RoleAgent || n.Kind != protocol.KindNotice || n.Text != "Earlier conversation summarized" || n.State != protocol.StateComplete || n.Activity != nil {
			t.Errorf("compaction %+v", n)
		}
	}
	for _, m := range got {
		if strings.Contains(m.Text, "tomatoes;") || strings.Contains(m.Title, "tomatoes;") {
			t.Errorf("summary shown: %+v", m)
		}
	}
}

// A compaction notice in the transcript is journaled once, even inside a
// turn the journal has; it is no answer (a later reply of an unanswered turn
// is still journaled), and it never settles a reply streaming at the gap.
func TestReconcileGapCompactionNotice(t *testing.T) {
	base := fixedNow.Add(-time.Hour)
	tr := newTest()
	tr.Apply(ev("message.start", "A", 0, `{}`))
	raw := []hermes.RawMessage{
		rawRow("1", "user", "hi", base, "old"),
		rawRow("2", "assistant", "hello", base.Add(time.Second), ""),
		rawRow("3", "user", "and now?", fixedNow.Add(-time.Minute), "c-now"),
		{ID: "4", Role: "system", Kind: hermes.RowCompaction, Text: "A summary.", CreatedAt: fixedNow.Add(time.Second)},
	}
	j := newFakeJournal(FromHistory("default", raw[:2])...)
	j.put(protocol.Message{ID: UserMessageID("c-now"), AgentID: "default", ClientID: "c-now", Role: protocol.RoleUser, Text: "and now?", State: protocol.StateComplete, CreatedAt: fixedNow.Add(-time.Minute)})
	j.put(protocol.Message{ID: "a:A", AgentID: "default", Role: protocol.RoleAgent, State: protocol.StateStreaming, CreatedAt: fixedNow})
	// A resync (no resume): A has streamed nothing yet, and only the
	// notice follows. A stays open; the notice is journaled.
	evs := tr.ReconcileGap(FromHistory("default", raw), nil, nil, tr.GapMark(), j)
	if got := messages(t, evs); ids(got) != "r:4" || got[0].Kind != protocol.KindNotice {
		t.Fatalf("first reconcile %+v", got)
	}
	j.journal(t, evs)
	// The reply lands after the notice: it settles A, not the notice.
	raw = append(raw, rawRow("5", "assistant", "Now this.", fixedNow.Add(2*time.Second), ""))
	evs = tr.ReconcileGap(FromHistory("default", raw), nil, resumed, tr.GapMark(), j)
	if got := messages(t, evs); len(got) != 1 || got[0].ID != "a:A" || got[0].Text != "Now this." || got[0].State != protocol.StateComplete {
		t.Fatalf("second reconcile %+v", got)
	}
	// A known turn's notice the journal lacks is journaled too; its reply
	// is not.
	j2 := newFakeJournal(FromHistory("default", raw[:3])...)
	j2.put(protocol.Message{ID: "a:x", AgentID: "default", Role: protocol.RoleAgent, Text: "Now this.", State: protocol.StateComplete, CreatedAt: fixedNow})
	if got := messages(t, newTest().ReconcileGap(FromHistory("default", raw), nil, resumed, GapMark{}, j2)); ids(got) != "r:4" {
		t.Fatalf("known turn %+v", got)
	}
}

func TestWorkNoticeTaskID(t *testing.T) {
	for _, c := range []struct {
		w    hermes.WakeUp
		want string
	}{
		{hermes.WakeUp{Delegation: &hermes.DelegEnd{ID: "d1"}}, "t:d1"},
		{hermes.WakeUp{Process: &hermes.ProcEnd{ProcID: "p9"}}, "t:p9"},
		{hermes.WakeUp{Delegation: &hermes.DelegEnd{}}, ""},
		{hermes.WakeUp{Process: &hermes.ProcEnd{Command: "make"}}, ""},
		{hermes.WakeUp{}, ""},
	} {
		if got := workTaskID(c.w); got != c.want {
			t.Errorf("workTaskID(%+v) = %q, want %q", c.w, got, c.want)
		}
	}
}

// The live notice names the task the wake-up ends.
func TestWakeUpNoticeTaskID(t *testing.T) {
	evs, _ := newTest().Apply(ev("message.start", "p1", 4, `{"display_kind":"process_complete","display_text":"Background Process Finished: make","text":"[IMPORTANT: Background process proc_beef completed normally (exit code 0).\nCommand: make"}`))
	ms := messages(t, evs)
	if len(ms) != 2 || ms[0].TaskID != "t:proc_beef" {
		t.Fatalf("live notice %+v", ms)
	}
	if ts := tasks(t, evs); len(ts) != 1 || ts[0].ID != ms[0].TaskID {
		t.Errorf("task %+v, notice %q", ts, ms[0].TaskID)
	}
	if ms[1].TaskID != "" {
		t.Errorf("reply carries a taskId: %+v", ms[1])
	}
}

// The notice read from the transcript names the task as the live one does.
func TestFromHistoryNoticeTaskID(t *testing.T) {
	d := hermes.WakeUp{Delegation: &hermes.DelegEnd{ID: "deleg_1"}}
	got := FromHistory("default", []hermes.RawMessage{
		{ID: "12", Role: "user", Kind: hermes.RowWorkDone, Work: &d, CreatedAt: fixedNow},
		{ID: "13", Role: "user", Kind: hermes.RowWorkDone, CreatedAt: fixedNow},
		{ID: "14", Role: "assistant", Kind: hermes.RowChat, Text: "hi", CreatedAt: fixedNow},
	})
	if len(got) != 3 || got[0].TaskID != "t:deleg_1" || got[1].TaskID != "" || got[2].TaskID != "" {
		t.Fatalf("history %+v", got)
	}
}

// A live wake-up's notice names the task the wake-up really ends.
func TestWakeUpNoticeNamesTheEndedTask(t *testing.T) {
	wake := func(tr *Translator, adm, text string) (protocol.Message, []protocol.Task) {
		evs, _ := tr.Apply(ev("message.start", adm, 4, `{"display_kind":"async_delegation_complete","display_text":"Subagent Task Completed: Sort","text":"`+text+`"}`))
		return messages(t, evs)[0], tasks(t, evs)
	}
	t.Run("subagent of the delegation", func(t *testing.T) {
		tr := newTest()
		tr.Apply(ev("subagent.start", "adm", 3, `{"subagent_id":"s1","goal":"Sort","delegation_id":"deleg_1"}`))
		n, ts := wake(tr, "w1", "[ASYNC DELEGATION BATCH COMPLETE — deleg_1]")
		if n.TaskID != "t:s1" || len(ts) != 1 || ts[0].ID != n.TaskID || ts[0].State != protocol.TaskDone {
			t.Errorf("notice %q, tasks %+v", n.TaskID, ts)
		}
	})
	t.Run("two subagents: the first", func(t *testing.T) {
		tr := newTest()
		tr.Apply(ev("subagent.start", "adm", 3, `{"subagent_id":"s1","goal":"A","delegation_id":"deleg_1"}`))
		tr.Apply(ev("subagent.start", "adm", 3, `{"subagent_id":"s2","goal":"B","delegation_id":"deleg_1"}`))
		n, ts := wake(tr, "w1", "[ASYNC DELEGATION BATCH COMPLETE — deleg_1]")
		if n.TaskID != "t:s1" || len(ts) != 2 {
			t.Errorf("notice %q, tasks %+v", n.TaskID, ts)
		}
	})
	t.Run("no delegation id", func(t *testing.T) {
		n, ts := wake(newTest(), "w1", "[ASYNC DELEGATION BATCH COMPLETE]")
		if n.TaskID != "t:wake:w1" || len(ts) != 1 || ts[0].ID != n.TaskID {
			t.Errorf("notice %q, tasks %+v", n.TaskID, ts)
		}
	})
}
