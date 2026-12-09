package hermes

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeLister struct {
	calls  atomic.Int32
	titles map[string]string
	err    error
	gate   chan struct{} // non-nil: list waits for it
}

func (f *fakeLister) list(ctx context.Context) (map[string]string, error) {
	f.calls.Add(1)
	if f.gate != nil {
		select {
		case <-f.gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if f.err != nil {
		return nil, f.err
	}
	return f.titles, nil
}

func newTestTitles() (*titleCache, *time.Time) {
	now := time.Unix(1_800_000_000, 0)
	c := newTitleCache()
	c.now = func() time.Time { return now }
	return c, &now
}

func lookup(t *testing.T, c *titleCache, f *fakeLister, id string) string {
	t.Helper()
	got, _, _ := c.lookup(context.Background(), id, f.list)
	return got
}

func TestTitleCacheKeepsTheListForItsTTL(t *testing.T) {
	c, now := newTestTitles()
	f := &fakeLister{titles: map[string]string{"x1": "Trip planning"}}
	if got := lookup(t, c, f, "x1"); got != "Trip planning" {
		t.Fatalf("x1 = %q", got)
	}
	*now = now.Add(titleTTL - time.Second)
	f.titles = map[string]string{"x1": "Trip planning (renamed)"}
	if got := lookup(t, c, f, "x1"); got != "Trip planning" || f.calls.Load() != 1 {
		t.Fatalf("within the TTL: %q after %d lists, want the cached title after 1", got, f.calls.Load())
	}
	*now = now.Add(2 * time.Second)
	if got := lookup(t, c, f, "x1"); got != "Trip planning (renamed)" || f.calls.Load() != 2 {
		t.Fatalf("past the TTL: %q after %d lists, want a fresh list", got, f.calls.Load())
	}
}

func TestTitleCacheRefreshesForAMissAtMostOnceAMinute(t *testing.T) {
	c, now := newTestTitles()
	f := &fakeLister{titles: map[string]string{"x1": "Trip planning"}}
	lookup(t, c, f, "x1")
	if got := lookup(t, c, f, "new"); got != "" || f.calls.Load() != 1 {
		t.Fatalf("miss right after a list: %q after %d lists", got, f.calls.Load())
	}
	*now = now.Add(titleMissRefresh)
	f.titles = map[string]string{"x1": "Trip planning", "new": "Fresh"}
	if got := lookup(t, c, f, "new"); got != "Fresh" || f.calls.Load() != 2 {
		t.Fatalf("miss a minute later: %q after %d lists, want a refresh", got, f.calls.Load())
	}
	*now = now.Add(time.Second)
	if got := lookup(t, c, f, "gone"); got != "" || f.calls.Load() != 2 {
		t.Fatalf("second miss within the minute: %q after %d lists", got, f.calls.Load())
	}
}

func TestTitleCacheFailedListKeepsWhatItHad(t *testing.T) {
	c, now := newTestTitles()
	f := &fakeLister{titles: map[string]string{"x1": "Trip planning"}}
	lookup(t, c, f, "x1")
	*now = now.Add(titleTTL + time.Second)
	f.err = errors.New("not connected")
	got, _, err := c.lookup(context.Background(), "x1", f.list)
	if got != "Trip planning" || err == nil {
		t.Fatalf("stale list, failed refresh: %q, %v; want the stale title and the error", got, err)
	}
	// A failure is not retried on every lookup either.
	if got, _, err := c.lookup(context.Background(), "x1", f.list); got != "Trip planning" || err != nil || f.calls.Load() != 2 {
		t.Fatalf("right after the failure: %q, %v after %d lists", got, err, f.calls.Load())
	}
}

func TestTitleCacheListsOnceForConcurrentLookups(t *testing.T) {
	c, _ := newTestTitles()
	f := &fakeLister{titles: map[string]string{"x1": "Trip planning"}, gate: make(chan struct{})}
	var wg sync.WaitGroup
	got := make([]string, 8)
	for i := range got {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got[i], _, _ = c.lookup(context.Background(), "x1", f.list)
		}()
	}
	for f.calls.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond) // the others are waiting on the flight
	close(f.gate)
	wg.Wait()
	if n := f.calls.Load(); n != 1 {
		t.Fatalf("%d lists for concurrent lookups, want 1", n)
	}
	for i, g := range got {
		if g != "Trip planning" {
			t.Errorf("lookup %d = %q", i, g)
		}
	}
}

func TestTitleCacheWaiterGivesUpWithItsContext(t *testing.T) {
	c, _ := newTestTitles()
	f := &fakeLister{titles: map[string]string{"x1": "Trip planning"}, gate: make(chan struct{})}
	defer close(f.gate)
	go c.lookup(context.Background(), "x1", f.list)
	for f.calls.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, _, err := c.lookup(ctx, "x1", f.list); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the waiter's deadline", err)
	}
}

func TestTitlesByEveryID(t *testing.T) {
	var res sessionListResult
	res.Sessions = append(res.Sessions,
		listedSession{ID: "x2", SessionID: "s2", ResolvedID: "x3", Title: "Taxes"},
		listedSession{ID: "x4"},
	)
	got := res.titles()
	if title, listed := got["x4"]; len(got) != 4 || got["x2"] != "Taxes" || got["s2"] != "Taxes" || got["x3"] != "Taxes" || title != "" || !listed {
		t.Fatalf("titles = %v; want untitled x4 listed with \"\"", got)
	}
}

// An id the live list has, titled or not, is found: no stored lookup.
func TestTitleCacheLookupReportsFound(t *testing.T) {
	c, _ := newTestTitles()
	f := &fakeLister{titles: map[string]string{"x1": "Trip planning", "x4": ""}}
	for id, want := range map[string]bool{"x1": true, "x4": true, "nope": false} {
		if _, found, err := c.lookup(context.Background(), id, f.list); found != want || err != nil {
			t.Errorf("lookup(%q) found = %v, %v; want %v", id, found, err, want)
		}
	}
}

func TestTitleCacheFindsOnceForConcurrentCallers(t *testing.T) {
	c, _ := newTestTitles()
	var calls atomic.Int32
	gate := make(chan struct{})
	find := func(ctx context.Context, id string) (string, error) {
		calls.Add(1)
		<-gate
		return "Closed chat", nil
	}
	var wg sync.WaitGroup
	got := make([]string, 8)
	for i := range got {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got[i], _ = c.find(context.Background(), "zz9", find)
		}()
	}
	for calls.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond) // the others are waiting on the flight
	close(gate)
	wg.Wait()
	if n := calls.Load(); n != 1 {
		t.Fatalf("%d stored lookups for concurrent callers, want 1", n)
	}
	for i, g := range got {
		if g != "Closed chat" {
			t.Errorf("caller %d = %q", i, g)
		}
	}
}

func TestTitleCacheFindKeepsTitlesLongerThanMisses(t *testing.T) {
	c, now := newTestTitles()
	var calls int
	answers := map[string]string{"zz9": "Closed chat"}
	var fail error
	find := func(_ context.Context, id string) (string, error) {
		calls++
		return answers[id], fail
	}
	get := func(id string) string {
		t.Helper()
		got, _ := c.find(context.Background(), id, find)
		return got
	}
	if get("zz9") != "Closed chat" || get("gone") != "" || calls != 2 {
		t.Fatalf("first lookups: %d calls", calls)
	}
	*now = now.Add(titleMissRefresh)
	answers["gone"] = "Back again"
	if get("zz9") != "Closed chat" || get("gone") != "Back again" || calls != 3 {
		t.Fatalf("a minute later: %d calls, want a miss looked up again and the title cached", calls)
	}
	*now = now.Add(titleTTL)
	fail = errors.New("not connected")
	if got, err := c.find(context.Background(), "zz9", find); got != "Closed chat" || err == nil || calls != 4 {
		t.Fatalf("stale title, failed lookup: %q, %v after %d calls; want the old title and the error", got, err, calls)
	}
}
