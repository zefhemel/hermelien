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
