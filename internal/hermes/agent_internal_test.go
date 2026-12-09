package hermes

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestAgentRecoverAtMostThreePerMinute(t *testing.T) {
	var mu sync.Mutex
	var modes []AttachMode
	a := NewAgent("default", func(ctx context.Context, mode AttachMode) (*Conn, error) {
		mu.Lock()
		modes = append(modes, mode)
		mu.Unlock()
		return nil, errors.New("gateway down")
	})
	a.link.minBackoff, a.link.maxBackoff = time.Millisecond, 2*time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_ = a.Run(ctx)

	mu.Lock()
	defer mu.Unlock()
	recovers := 0
	for _, m := range modes {
		if m == AttachRecover {
			recovers++
		}
	}
	if len(modes) < 10 {
		t.Fatalf("only %d attach attempts; backoff not applied as configured", len(modes))
	}
	if recovers != 3 {
		t.Errorf("AttachRecover used %d times in %d attempts, want 3", recovers, len(modes))
	}
}

func TestAgentBackoffDoublesToCap(t *testing.T) {
	a := NewAgent("x", nil)
	if a.link.minBackoff != 250*time.Millisecond || a.link.maxBackoff != 30*time.Second {
		t.Fatalf("defaults = %v..%v, want 250ms..30s", a.link.minBackoff, a.link.maxBackoff)
	}
	var got []time.Duration
	b := a.link.minBackoff
	for i := 0; i < 10; i++ {
		got = append(got, b)
		b = a.link.nextBackoff(b)
	}
	if got[1] != 500*time.Millisecond || got[2] != time.Second || got[9] != 30*time.Second {
		t.Errorf("backoff sequence = %v", got)
	}
}

// A user row of an automation turn (Hermes's wake-up after background work,
// marked by display_kind) is not something the owner wrote: it is not a
// chat bubble but a finished-work one, as live, where such a turn shows its
// notice and its reply.
func TestWakeUpRowIsNotChat(t *testing.T) {
	var wake, own transcriptRow
	if err := json.Unmarshal([]byte(`{"display_kind":"async_delegation_complete","display_metadata":{"display_text":"Subagent Task Interrupted: Run it"},"role":"user","row_id":479,"row_kind":"message","text":"[ASYNC DELEGATION BATCH COMPLETE — deleg_98d5d553] [INTERNAL NOTIFICATION]","timestamp":1796737115.75}`), &wake); err != nil {
		t.Fatal(err)
	}
	if m, ok := wake.bubble(); !ok || m.Kind != RowWorkDone || m.Work == nil {
		t.Errorf("wake-up row became chat: %+v %v", m, ok)
	}
	if err := json.Unmarshal([]byte(`{"display_metadata":{"submission_id":"s1"},"role":"user","row_id":481,"row_kind":"message","text":"Hi","timestamp":1796737690.95}`), &own); err != nil {
		t.Fatal(err)
	}
	if m, ok := own.bubble(); !ok || m.Text != "Hi" || m.SubmissionID != "s1" {
		t.Errorf("own row = %+v %v", m, ok)
	}
}
