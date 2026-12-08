package main

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"hermelien/internal/journal"
	"hermelien/internal/protocol"
)

// seedMessages journals n synthetic messages for agentID (perf tests with a
// fake gateway). It does nothing if the journal already holds them.
func seedMessages(j *journal.Journal, agentID string, n int) error {
	if n <= 0 {
		return nil
	}
	snap, err := j.Snapshot(-1)
	if err != nil {
		return fmt.Errorf("seed: %w", err)
	}
	for _, m := range snap.Messages {
		if m.ID == "seed:0" {
			return nil
		}
	}
	start := time.Now().Add(-time.Duration(n) * time.Minute).UTC()
	const batch = 1000
	events := make([]protocol.Event, 0, batch)
	for i := 0; i < n; i++ {
		role := protocol.RoleUser
		if i%2 == 1 {
			role = protocol.RoleAgent
		}
		events = append(events, protocol.MessageUpserted(protocol.Message{
			ID:        "seed:" + strconv.Itoa(i),
			AgentID:   agentID,
			Role:      role,
			Text:      seedText(i),
			State:     protocol.StateComplete,
			CreatedAt: start.Add(time.Duration(i) * time.Minute),
		}))
		if len(events) == batch || i == n-1 {
			if _, err := j.Append(events...); err != nil {
				return fmt.Errorf("seed: %w", err)
			}
			events = events[:0]
		}
	}
	return nil
}

// seedText varies message length and shape the way a real chat does.
func seedText(i int) string {
	switch i % 7 {
	case 0:
		return fmt.Sprintf("Message %d: short one.", i)
	case 1:
		return fmt.Sprintf("Reply %d. %s", i, strings.Repeat("A sentence of an ordinary answer that wraps over a few lines. ", 1+i%5))
	case 2:
		return fmt.Sprintf("Question %d?", i)
	case 3:
		return fmt.Sprintf("Here is code for %d:\n\n```go\nfunc f%d() int {\n\treturn %d\n}\n```\n\nThat should do it.", i, i, i)
	case 4:
		return fmt.Sprintf("Ok %d", i)
	case 5:
		return fmt.Sprintf("Summary %d:\n\n- first point\n- second point with **bold**\n- third point\n\n| a | b |\n|---|---|\n| %d | %d |", i, i, i*2)
	default:
		return fmt.Sprintf("Thanks! (%d)", i)
	}
}
