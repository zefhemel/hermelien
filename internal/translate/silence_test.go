package translate

import (
	"testing"
	"time"

	"hermelien/internal/hermes"
	"hermelien/internal/protocol"
)

// lastAgentMessage is the final upsert of the agent message in events.
func lastAgentMessage(t *testing.T, events []protocol.Event) protocol.Message {
	t.Helper()
	msgs := agentMessages(t, events)
	if len(msgs) == 0 {
		t.Fatalf("no agent message in %v", events)
	}
	return msgs[len(msgs)-1]
}

// A reply that ends with nothing to say (no text, or only a silence marker)
// is silent, with or without activity; a failed one stays failed; a marker
// closing a real reply is dropped from its text.
func TestCompleteSilentReplyIsSilent(t *testing.T) {
	start := ev("message.start", "A", 0, `{}`)
	for name, c := range map[string]struct {
		events []hermes.Event
		state  protocol.MessageState
		text   string
		steps  int
	}{
		"empty": {
			events: []hermes.Event{start, ev("message.complete", "A", 0, `{"text":""}`)},
			state:  protocol.StateSilent,
		},
		"marker": {
			events: []hermes.Event{start, ev("message.complete", "A", 0, `{"text":"[SILENT]"}`)},
			state:  protocol.StateSilent,
		},
		"streamed marker": {
			events: []hermes.Event{start, delta("A", "NO_REPLY", 0, 0), ev("message.complete", "A", 0, `{}`)},
			state:  protocol.StateSilent,
		},
		"after a tool": {
			events: []hermes.Event{
				start,
				toolEvent("tool.start", "A", `{"tool_id":"t1","name":"terminal","context":"date"}`),
				toolEvent("tool.complete", "A", `{"tool_id":"t1","name":"terminal","duration_s":0.1}`),
				ev("message.complete", "A", 0, `{"text":"NO_REPLY"}`),
			},
			state: protocol.StateSilent,
			steps: 1,
		},
		"failed": {
			events: []hermes.Event{start, ev("message.complete", "A", 0, `{"status":"failed","text":""}`)},
			state:  protocol.StateFailed,
		},
		"trailing marker": {
			events: []hermes.Event{start, ev("message.complete", "A", 0, `{"text":"Done.\n\nNO_REPLY"}`)},
			state:  protocol.StateComplete,
			text:   "Done.",
		},
	} {
		t.Run(name, func(t *testing.T) {
			tr := newTest()
			var events []protocol.Event
			for _, e := range c.events {
				es, _ := tr.Apply(e)
				events = append(events, es...)
			}
			m := lastAgentMessage(t, events)
			if m.State != c.state || m.Text != c.text || len(m.Activity) != c.steps {
				t.Errorf("final %+v, want state %q, text %q, %d steps", m, c.state, c.text, c.steps)
			}
		})
	}
}

// History rows: a marker-only reply is silent, a closing marker is dropped.
func TestFromHistorySilentRows(t *testing.T) {
	ts := time.Date(2026, 12, 8, 8, 0, 0, 0, time.UTC)
	got := FromHistory("default", []hermes.RawMessage{
		{ID: "1", Role: "assistant", Text: "NO_REPLY", CreatedAt: ts},
		{ID: "2", Role: "assistant", Text: "OK\n\n[SILENT]", CreatedAt: ts},
	})
	if len(got) != 2 {
		t.Fatalf("got %+v", got)
	}
	if got[0].State != protocol.StateSilent || got[0].Text != "" {
		t.Errorf("marker row %+v", got[0])
	}
	if got[1].State != protocol.StateComplete || got[1].Text != "OK" {
		t.Errorf("closing marker row %+v", got[1])
	}
}
