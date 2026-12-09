package server

import (
	"testing"
	"time"

	"hermelien/internal/journal"
	"hermelien/internal/protocol"
)

func TestBackfillWhenJournalEmpty(t *testing.T) {
	port := newStubPort(300, time.Unix(1_800_000_000, 0))
	e := newStubEnv(t, port, nil)
	deadline := time.Now().Add(10 * time.Second)
	for {
		snap, err := e.j.Snapshot(-1)
		if err != nil {
			t.Fatal(err)
		}
		if n := len(snap.Messages); n > 0 {
			if n != backfillMessages {
				t.Fatalf("backfilled %d messages, want %d", n, backfillMessages)
			}
			last := snap.Messages[n-1]
			if last.ID != "r:399" || last.State != protocol.StateComplete || last.Role != protocol.RoleAgent {
				t.Fatalf("latest backfilled message %+v", last)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no backfilled history messages")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestNoBackfillWhenJournalHasMessages(t *testing.T) {
	port := newStubPort(10, time.Unix(1_800_000_000, 0))
	e := newStubEnv(t, port, func(j *journal.Journal) {
		j.Append(protocol.MessageUpserted(protocol.Message{
			ID: "u:x", AgentID: "default", ClientID: "x", Role: protocol.RoleUser,
			Text: "hi", State: protocol.StateComplete, CreatedAt: time.Now(),
		}))
	})
	time.Sleep(200 * time.Millisecond)
	snap, err := e.j.Snapshot(-1)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Messages) != 1 {
		t.Fatalf("journal has %d messages, want 1 (no backfill)", len(snap.Messages))
	}
}

// Messages journaled before rich message types are read again at startup:
// a cron report and a legacy wake-up row read from history become a report
// and a notice, and a finished reply with nothing to say becomes silent
// (one closed by a silence marker loses it). Others are left alone.
func TestStartupUpgradesOldRows(t *testing.T) {
	base := time.Unix(1_800_000_000, 0).UTC()
	msg := func(id string, role protocol.Role, text string, i int) protocol.Message {
		return protocol.Message{ID: id, AgentID: "default", Role: role, Text: text,
			State: protocol.StateComplete, CreatedAt: base.Add(time.Duration(i) * time.Minute)}
	}
	old := []protocol.Message{
		msg("r:1", protocol.RoleUser, "[Cronjob \"Plant check\" output — scheduled job, not the user. Reply only if needed.]\n\nThe ferns need water.", 0),
		msg("r:2", protocol.RoleUser, "[ASYNC DELEGATION finished] invented goal", 1),
		msg("r:3", protocol.RoleUser, "[IMPORTANT: Background process done] invented", 2),
		msg("a:x", protocol.RoleAgent, "", 3),
		msg("r:4", protocol.RoleAgent, "NO_REPLY", 4),
		msg("a:y", protocol.RoleAgent, "[SILENT]", 5),
		msg("a:z", protocol.RoleAgent, "Watered them.\nNO_REPLY", 6),
		msg("u:c1", protocol.RoleUser, "[ASYNC DELEGATION typed by hand]", 7),
		msg("a:w", protocol.RoleAgent, "A real answer.", 8),
	}
	e := newStubEnv(t, newStubPort(0, base), func(j *journal.Journal) {
		for _, m := range old {
			if _, err := j.Append(protocol.MessageUpserted(m)); err != nil {
				t.Fatal(err)
			}
		}
	})
	want := map[string]func(m protocol.Message) bool{
		"r:1": func(m protocol.Message) bool {
			return m.Kind == protocol.KindReport && m.Title == "Plant check" && m.Text == "The ferns need water."
		},
		"r:2": func(m protocol.Message) bool {
			return m.Kind == protocol.KindNotice && m.Text == "Background task finished"
		},
		"r:3": func(m protocol.Message) bool {
			return m.Kind == protocol.KindNotice && m.Text == "Background task finished"
		},
		"a:x":  func(m protocol.Message) bool { return m.State == protocol.StateSilent && m.Text == "" },
		"r:4":  func(m protocol.Message) bool { return m.State == protocol.StateSilent && m.Text == "" },
		"a:y":  func(m protocol.Message) bool { return m.State == protocol.StateSilent && m.Text == "" },
		"a:z":  func(m protocol.Message) bool { return m.State == protocol.StateComplete && m.Text == "Watered them." },
		"u:c1": func(m protocol.Message) bool { return m.Kind == "" && m.Text == "[ASYNC DELEGATION typed by hand]" },
		"a:w":  func(m protocol.Message) bool { return m.State == protocol.StateComplete && m.Text == "A real answer." },
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		snap, err := e.j.Snapshot(-1)
		if err != nil {
			t.Fatal(err)
		}
		bad := ""
		for _, m := range snap.Messages {
			if ok := want[m.ID]; ok != nil && !ok(m) {
				bad += m.ID + " "
			}
		}
		if bad == "" && len(snap.Messages) == len(old) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("not upgraded: %s(%d messages) %+v", bad, len(snap.Messages), snap.Messages)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !e.srv.idx.knownReply("default", "Watered them.") {
		t.Error("the index does not know the stripped reply")
	}
}
