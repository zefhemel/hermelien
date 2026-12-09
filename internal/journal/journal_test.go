package journal

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hermelien/internal/protocol"
)

func openTemp(t *testing.T) (*Journal, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "journal.db")
	j, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { j.Close() })
	return j, path
}

func msg(id, text string, state protocol.MessageState, at time.Time) protocol.Event {
	return protocol.MessageUpserted(protocol.Message{
		ID: id, AgentID: "default", Role: protocol.RoleAgent,
		Text: text, State: state, CreatedAt: at,
	})
}

func seqs(evs []protocol.Event) []int64 {
	out := make([]int64, len(evs))
	for i, e := range evs {
		out[i] = e.Seq
	}
	return out
}

func eqSeqs(t *testing.T, got []int64, want ...int64) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("seqs = %v, want %v", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("seqs = %v, want %v", got, want)
		}
	}
}

func TestAppendAssignsSeq(t *testing.T) {
	j, path := openTemp(t)
	t0 := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	got, err := j.Append(msg("m1", "a", protocol.StateComplete, t0), msg("m2", "b", protocol.StateComplete, t0))
	if err != nil {
		t.Fatal(err)
	}
	eqSeqs(t, seqs(got), 1, 2)
	got, err = j.Append(protocol.AgentStatus("default", "Typing…"))
	if err != nil {
		t.Fatal(err)
	}
	eqSeqs(t, seqs(got), 3)
	j.Close()

	j2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer j2.Close()
	all, gap, err := j2.Since(0, 0)
	if err != nil || gap {
		t.Fatalf("Since after reopen: gap=%v err=%v", gap, err)
	}
	eqSeqs(t, seqs(all), 1, 2, 3)
	if all[2].Type != protocol.TypeAgentStatus || all[2].AgentID != "default" {
		t.Fatalf("event 3 = %+v", all[2])
	}
	got, err = j2.Append(msg("m3", "c", protocol.StateComplete, t0))
	if err != nil {
		t.Fatal(err)
	}
	eqSeqs(t, seqs(got), 4)
}

func TestSinceReturnsAfterCursor(t *testing.T) {
	j, _ := openTemp(t)
	t0 := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 5; i++ {
		if _, err := j.Append(msg("m", "x", protocol.StateStreaming, t0)); err != nil {
			t.Fatal(err)
		}
	}
	evs, gap, err := j.Since(2, 0)
	if err != nil || gap {
		t.Fatalf("gap=%v err=%v", gap, err)
	}
	eqSeqs(t, seqs(evs), 3, 4, 5)

	evs, _, _ = j.Since(2, 2)
	eqSeqs(t, seqs(evs), 3, 4)

	evs, gap, _ = j.Since(5, 0)
	if gap || len(evs) != 0 {
		t.Fatalf("Since(head): gap=%v evs=%v", gap, seqs(evs))
	}
	if evs == nil {
		t.Fatal("Since(head) returned nil slice, want empty")
	}

	// A cursor ahead of the journal (journal reset) cannot be served by a diff.
	if _, gap, _ = j.Since(99, 0); !gap {
		t.Fatal("Since(cursor ahead of head) gap=false, want true")
	}
}

func TestSinceBeforeCompactionReportsGap(t *testing.T) {
	j, path := openTemp(t)
	t0 := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 100; i++ {
		id := string(rune('a'+i%26)) + string(rune('a'+i/26))
		if _, err := j.Append(msg(id, "x", protocol.StateComplete, t0.Add(time.Duration(i)*time.Second))); err != nil {
			t.Fatal(err)
		}
	}
	if err := j.Compact(10); err != nil {
		t.Fatal(err)
	}
	if _, gap, err := j.Since(5, 0); err != nil || !gap {
		t.Fatalf("Since(5) after Compact(10): gap=%v err=%v, want gap", gap, err)
	}
	// Exactly at the boundary the client has everything before the tail.
	evs, gap, err := j.Since(90, 0)
	if err != nil || gap {
		t.Fatalf("Since(90): gap=%v err=%v", gap, err)
	}
	eqSeqs(t, seqs(evs), 91, 92, 93, 94, 95, 96, 97, 98, 99, 100)
	if _, gap, _ = j.Since(89, 0); !gap {
		t.Fatal("Since(89) gap=false, want true")
	}

	// Compaction state and seq survive a reopen; seq never goes backwards.
	j.Close()
	j2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer j2.Close()
	if _, gap, _ = j2.Since(5, 0); !gap {
		t.Fatal("gap lost after reopen")
	}
	got, err := j2.Append(msg("new", "x", protocol.StateComplete, t0))
	if err != nil {
		t.Fatal(err)
	}
	eqSeqs(t, seqs(got), 101)

	// Compacting everything away still never reuses seqs.
	if err := j2.Compact(0); err != nil {
		t.Fatal(err)
	}
	got, _ = j2.Append(msg("newer", "x", protocol.StateComplete, t0))
	eqSeqs(t, seqs(got), 102)
}

func TestCompactKeepsLatestStateOfEveryEntity(t *testing.T) {
	j, _ := openTemp(t)
	t0 := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	if _, err := j.Append(
		protocol.AgentUpserted(protocol.Agent{ID: "default", Name: "Hermes"}),
		msg("old", "first", protocol.StateComplete, t0),
	); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50; i++ {
		if _, err := j.Append(msg("busy", "x", protocol.StateStreaming, t0.Add(time.Minute))); err != nil {
			t.Fatal(err)
		}
	}
	if err := j.Compact(5); err != nil {
		t.Fatal(err)
	}
	snap, err := j.Snapshot(200)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Agents) != 1 || snap.Agents[0].Name != "Hermes" {
		t.Fatalf("agents after compaction = %+v", snap.Agents)
	}
	if len(snap.Messages) != 2 || snap.Messages[0].ID != "old" || snap.Messages[1].ID != "busy" {
		t.Fatalf("messages after compaction = %+v", snap.Messages)
	}
	if snap.Cursor != 52 {
		t.Fatalf("cursor = %d, want 52", snap.Cursor)
	}
}

func TestSnapshotFoldsUpserts(t *testing.T) {
	j, _ := openTemp(t)
	t0 := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	if _, err := j.Append(
		protocol.AgentUpserted(protocol.Agent{ID: "default", Name: "Hermes"}),
		msg("m1", "", protocol.StateStreaming, t0),
		protocol.AgentStatus("default", "Thinking…"),
		msg("m0", "earlier", protocol.StateComplete, t0.Add(-time.Minute)),
		msg("m1", "pong", protocol.StateComplete, t0),
		protocol.AgentStatus("default", ""),
	); err != nil {
		t.Fatal(err)
	}
	snap, err := j.Snapshot(200)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Cursor != 6 {
		t.Fatalf("cursor = %d, want 6", snap.Cursor)
	}
	if len(snap.Messages) != 2 {
		t.Fatalf("messages = %+v, want 2", snap.Messages)
	}
	if m := snap.Messages[0]; m.ID != "m0" {
		t.Fatalf("messages not ordered by createdAt: %+v", snap.Messages)
	}
	if m := snap.Messages[1]; m.ID != "m1" || m.State != protocol.StateComplete || m.Text != "pong" {
		t.Fatalf("m1 = %+v, want later complete version", m)
	}
	if len(snap.Agents) != 1 || snap.Agents[0].Status != "" {
		t.Fatalf("agents = %+v, want status folded to latest", snap.Agents)
	}

	// Status before the last one is visible when it is the latest.
	j.Append(protocol.AgentStatus("default", "Typing…"))
	snap, _ = j.Snapshot(200)
	if snap.Agents[0].Status != "Typing…" || snap.Agents[0].Name != "Hermes" {
		t.Fatalf("agent = %+v", snap.Agents[0])
	}
}

func TestSnapshotLimitsMessagesPerAgent(t *testing.T) {
	j, _ := openTemp(t)
	t0 := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 5; i++ {
		for _, agent := range []string{"a", "b"} {
			_, err := j.Append(protocol.MessageUpserted(protocol.Message{
				ID: agent + string(rune('0'+i)), AgentID: agent, Role: protocol.RoleUser,
				Text: "x", State: protocol.StateComplete, CreatedAt: t0.Add(time.Duration(i) * time.Second),
			}))
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	snap, err := j.Snapshot(2)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, m := range snap.Messages {
		ids = append(ids, m.ID)
	}
	want := map[string]bool{"a3": true, "a4": true, "b3": true, "b4": true}
	if len(ids) != 4 {
		t.Fatalf("ids = %v", ids)
	}
	for _, id := range ids {
		if !want[id] {
			t.Fatalf("ids = %v, want last 2 per agent", ids)
		}
	}
	if snap.Agents == nil || snap.Messages == nil {
		t.Fatal("snapshot slices must be non-nil")
	}
}

func TestEmptyJournal(t *testing.T) {
	j, _ := openTemp(t)
	evs, gap, err := j.Since(0, 0)
	if err != nil || gap || len(evs) != 0 {
		t.Fatalf("Since(0) on empty: evs=%v gap=%v err=%v", evs, gap, err)
	}
	snap, err := j.Snapshot(200)
	if err != nil || snap.Cursor != 0 || len(snap.Agents) != 0 || len(snap.Messages) != 0 {
		t.Fatalf("Snapshot on empty = %+v err=%v", snap, err)
	}
}

// A snapshot carries the open prompts and the tasks that run or ended within
// a day, each at its latest state, oldest first.
func TestSnapshotPromptsAndTasks(t *testing.T) {
	j, _ := openTemp(t)
	now := time.Now().UTC()
	old := now.Add(-25 * time.Hour)
	recent := now.Add(-time.Hour)
	prompt := func(id string, state protocol.PromptState, at time.Time) protocol.Event {
		return protocol.PromptUpserted(protocol.Prompt{ID: id, AgentID: "default", Kind: protocol.PromptApproval,
			State: state, CreatedAt: at, Title: id})
	}
	task := func(id string, state protocol.TaskState, at time.Time, ended *time.Time) protocol.Event {
		return protocol.TaskUpserted(protocol.Task{ID: id, AgentID: "default", Kind: protocol.TaskProcess,
			State: state, Title: id, StartedAt: at, EndedAt: ended})
	}
	if _, err := j.Append(
		prompt("p:b", protocol.PromptOpen, recent),
		prompt("p:a", protocol.PromptOpen, old),
		prompt("p:gone", protocol.PromptOpen, recent),
		prompt("p:gone", protocol.PromptAnswered, recent),
		task("t:run", protocol.TaskRunning, old, nil),
		task("t:needs", protocol.TaskNeedsYou, recent, nil),
		task("t:recent", protocol.TaskRunning, recent, nil),
		task("t:recent", protocol.TaskDone, recent, &recent),
		task("t:old", protocol.TaskRunning, old, nil),
		task("t:old", protocol.TaskFailed, old, &old),
	); err != nil {
		t.Fatal(err)
	}
	snap, err := j.Snapshot(-1)
	if err != nil {
		t.Fatal(err)
	}
	var ps, ts []string
	for _, p := range snap.Prompts {
		ps = append(ps, p.ID+"="+string(p.State))
	}
	for _, tk := range snap.Tasks {
		ts = append(ts, tk.ID+"="+string(tk.State))
	}
	if got, want := strings.Join(ps, ","), "p:a=open,p:b=open"; got != want {
		t.Errorf("prompts %s, want %s", got, want)
	}
	if got, want := strings.Join(ts, ","), "t:run=running,t:needs=needs_you,t:recent=done"; got != want {
		t.Errorf("tasks %s, want %s", got, want)
	}
}

func TestEventsReadBackDecodeLazily(t *testing.T) {
	j, _ := openTemp(t)
	if _, err := j.Append(msg("m:1", "hello", protocol.StateComplete, time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC))); err != nil {
		t.Fatal(err)
	}
	evs, _, err := j.Since(0, 0)
	if err != nil || len(evs) != 1 {
		t.Fatalf("Since: %v %v", evs, err)
	}
	v, err := evs[0].Decode()
	if err != nil {
		t.Fatal(err)
	}
	if m := v.(protocol.Message); m.Text != "hello" || evs[0].EntityID() != "m:1" {
		t.Errorf("decoded %+v, entity %q", m, evs[0].EntityID())
	}
}

// Snapshots keep the last perAgent messages per chat, not per agent, and
// leave out non-home chats with no message in the last ChatRetention; the
// same id in two chats is two messages; a chat's status never becomes the
// agent's.
func TestSnapshotPerChat(t *testing.T) {
	j, _ := openTemp(t)
	now := time.Now().UTC()
	chatMsg := func(sid, id string, at time.Time) protocol.Event {
		return protocol.MessageUpserted(protocol.Message{
			ID: id, AgentID: "default", SessionID: sid, Role: protocol.RoleAgent,
			Text: sid + id, State: protocol.StateComplete, CreatedAt: at,
		})
	}
	var evs []protocol.Event
	evs = append(evs, protocol.AgentUpserted(protocol.Agent{ID: "default", Name: "default"}))
	for i := range 3 {
		at := now.Add(time.Duration(i-10) * time.Minute)
		evs = append(evs, chatMsg("", "m"+string(rune('0'+i)), at), chatMsg("s2", "m"+string(rune('0'+i)), at))
	}
	old := now.Add(-ChatRetention - time.Hour)
	evs = append(evs, chatMsg("s3", "m0", old))
	evs = append(evs, protocol.ChatStatus("default", "s2", "Typing…"))
	if _, err := j.Append(evs...); err != nil {
		t.Fatal(err)
	}
	snap, err := j.Snapshot(2)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range snap.Messages {
		got = append(got, m.SessionID+"/"+m.ID)
	}
	if want := "/m1 /m2 s2/m1 s2/m2"; strings.Join(got, " ") != want {
		t.Errorf("messages %v, want %s", got, want)
	}
	if len(snap.Agents) != 1 || snap.Agents[0].Status != "" {
		t.Errorf("agents %+v: a chat's status must not become the agent's", snap.Agents)
	}
	// Unlimited (the server's own index): every chat, however old.
	all, err := j.Snapshot(-1)
	if err != nil {
		t.Fatal(err)
	}
	if len(all.Messages) != 7 {
		t.Errorf("Snapshot(-1) has %d messages, want 7", len(all.Messages))
	}
}
