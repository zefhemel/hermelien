package server

import (
	"fmt"
	"testing"
)

func testSession() *session {
	return &session{srv: &Server{}, wake: make(chan struct{}, 1), done: make(chan struct{})}
}

func queued(s *session) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, b := range s.queue {
		out = append(out, string(b))
	}
	return out
}

func TestClaimsFirstThenRepeatAckedWithResult(t *testing.T) {
	c := newClaims()
	a, b := testSession(), testSession()
	if !c.claim(a, "c1") {
		t.Fatal("first claim should be handled")
	}
	if c.claim(b, "c1") {
		t.Fatal("a repeat in flight must not be handled")
	}
	c.succeed("c1", "done", "It already started.")
	for _, s := range []*session{a, b} {
		if got := queued(s); len(got) != 2 {
			t.Fatalf("waiter got %v, want ack and note", got)
		}
	}
	d := testSession()
	if c.claim(d, "c1") {
		t.Fatal("a finished claim must not be handled again")
	}
	if got := queued(d); len(got) != 2 {
		t.Fatalf("late repeat got %v, want ack and note", got)
	}
}

func TestClaimsFailForgetsSoRetryIsFresh(t *testing.T) {
	c := newClaims()
	a := testSession()
	c.claim(a, "c1")
	c.fail("c1", "nope")
	if got := queued(a); len(got) != 1 {
		t.Fatalf("waiter got %v, want one error", got)
	}
	if !c.claim(testSession(), "c1") {
		t.Fatal("a failed claim must be handled afresh")
	}
}

func TestClaimsBoundedFIFO(t *testing.T) {
	c := newClaims()
	s := testSession()
	for i := 0; i <= claimMemory; i++ {
		c.claim(s, fmt.Sprint("c", i))
	}
	if c.m.Len() != claimMemory {
		t.Fatalf("remembers %d, want %d", c.m.Len(), claimMemory)
	}
	if !c.claim(s, "c0") {
		t.Fatal("the oldest claim should have been forgotten")
	}
}

// A clientId claimed again after fail() keeps its full place in the FIFO: the
// forgotten first claim must not evict the new one early.
func TestClaimsRetryAfterFailIsNotEvictedEarly(t *testing.T) {
	c := newClaims()
	s := testSession()
	c.claim(s, "c0")
	c.fail("c0", "nope")
	c.claim(s, "c0")
	c.succeed("c0", "done", "")
	for i := 1; i < claimMemory; i++ {
		c.claim(s, fmt.Sprint("c", i))
	}
	if c.claim(s, "c0") {
		t.Fatal("the retried claim was evicted before claimMemory newer ones")
	}
}
