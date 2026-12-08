package hermes

import (
	"context"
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
	a.minBackoff, a.maxBackoff = time.Millisecond, 2*time.Millisecond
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
	if a.minBackoff != 250*time.Millisecond || a.maxBackoff != 30*time.Second {
		t.Fatalf("defaults = %v..%v, want 250ms..30s", a.minBackoff, a.maxBackoff)
	}
	var got []time.Duration
	b := a.minBackoff
	for i := 0; i < 10; i++ {
		got = append(got, b)
		b = a.nextBackoff(b)
	}
	if got[1] != 500*time.Millisecond || got[2] != time.Second || got[9] != 30*time.Second {
		t.Errorf("backoff sequence = %v", got)
	}
}
