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
	events, _, err := j.Since(0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 30 { // upserts of one id collapse in a snapshot, so count events
		t.Fatalf("%d events, want 30", len(events))
	}
}
