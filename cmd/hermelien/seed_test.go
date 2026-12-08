package main

import (
	"path/filepath"
	"testing"

	"hermelien/internal/journal"
)

func TestSeedMessagesJournalsOnce(t *testing.T) {
	j, err := journal.Open(filepath.Join(t.TempDir(), "j.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	for range 2 { // the second run finds the seed and adds nothing
		if err := seedMessages(j, "default", 30); err != nil {
			t.Fatal(err)
		}
	}
	snap, err := j.Snapshot(-1)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Messages) != 30 {
		t.Fatalf("%d messages, want 30", len(snap.Messages))
	}
}
