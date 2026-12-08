package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"hermelien/internal/protocol"
)

// Sends and the translator's updates of one agent are journaled one at a
// time: a client sees the journal's events in seq order, and a send's
// failure journals the message as it is then, not as it was when sent.
func TestSendAndTranslatorAppendsAreOrdered(t *testing.T) {
	t.Run("concurrent", func(t *testing.T) {
		const n = 40
		fa := newFakeAgent()
		fa.queued.Store(true)
		var subMu sync.Mutex
		var submitted []string // what Hermes took, in order
		fa.submit = func(key string) error {
			subMu.Lock()
			submitted = append(submitted, key)
			subMu.Unlock()
			if strings.HasSuffix(key, "-fail") {
				// Hermes took it, but its receipt was lost.
				return errors.New("hermes down")
			}
			return nil
		}
		e := newActionEnv(t, fa, Config{}, nil)
		c := e.synced()
		e.busy(fa)
		from := lastSeq(t, e)

		started := `{"admission_id":"T1","input_id":"x","status":"started","automation":true,"text":"t"}`
		key := func(i int) string {
			if i%3 == 0 {
				return fmt.Sprintf("s%d-fail", i)
			}
			return fmt.Sprintf("s%d", i)
		}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			for i := range n {
				b, _ := json.Marshal(protocol.SendFrame{ClientID: key(i), AgentID: "default", Text: "m"})
				if err := c.ws.Write(e.ctx, websocket.MessageText, b); err != nil {
					t.Error(err)
					return
				}
			}
		}()
		go func() {
			defer wg.Done()
			for i := range n {
				// Hermes lists the latest sends it took: waiting
				// (steerable), then started.
				status, controls := "queued", []string{"steer"}
				if i%2 == 1 {
					status, controls = "started", nil
				}
				subMu.Lock()
				took := submitted[max(0, len(submitted)-4):]
				rows := []string{started}
				for _, k := range took {
					rows = append(rows, pendingRow("A-"+k, k, status, "m", controls...))
				}
				subMu.Unlock()
				ev := sessionInfo(true, rows...)
				ev.AgentID = "default"
				select {
				case fa.events <- ev:
				case <-e.ctx.Done():
					t.Error("the server did not take the event")
					return
				}
			}
		}()
		wg.Wait()
		e.waitSubmits(fa, n)

		// Wait for the journal to settle (failure paths run after Submit).
		want := settledSince(t, e, from)
		var got []protocol.Event
		for len(got) == 0 || got[len(got)-1].Seq < want[len(want)-1].Seq {
			for _, f := range c.until(isEvents) {
				if ef, ok := f.(protocol.EventsFrame); ok {
					for _, ev := range ef.Events {
						if ev.Seq > from {
							got = append(got, ev)
						}
					}
				}
			}
		}
		if len(got) != len(want) {
			t.Fatalf("broadcast %d events, journaled %d", len(got), len(want))
		}
		for i := range want {
			if got[i].Seq != want[i].Seq || got[i].Type != want[i].Type || string(got[i].Data) != string(want[i].Data) {
				t.Fatalf("event %d: broadcast seq %d %s, journaled seq %d %s", i, got[i].Seq, got[i].Data, want[i].Seq, want[i].Data)
			}
		}
		for i := range n {
			if i%3 != 0 {
				continue
			}
			// The failure takes the message as journaled then.
			ups := upsertsOf(t, e.j, "u:"+key(i))
			failed := false
			for k := 1; k < len(ups); k++ {
				if ups[k].State != protocol.StateFailed {
					continue
				}
				failed = true
				if !ups[k].CreatedAt.Equal(ups[k-1].CreatedAt) || ups[k].Text != ups[k-1].Text {
					t.Errorf("%s: failed %+v after %+v", key(i), ups[k], ups[k-1])
				}
			}
			if !failed {
				t.Errorf("%s: %q, never failed", key(i), states(ups))
			}
		}
	})

	t.Run("failure journals the current message", func(t *testing.T) {
		fa := newFakeAgent()
		fa.queued.Store(true)
		release := make(chan struct{})
		fa.submit = func(string) error {
			<-release
			return errors.New("hermes down")
		}
		e := newActionEnv(t, fa, Config{}, nil)
		c := e.synced()
		e.busy(fa)
		c.send(protocol.SendFrame{ClientID: "q1", AgentID: "default", Text: "later"})
		c.ack("q1")
		e.waitSubmits(fa, 1)

		// While Hermes holds the submit, it lists the message waiting, then
		// started: the journal re-stamps it with its send time.
		started := `{"admission_id":"T1","input_id":"x","status":"started","automation":true,"text":"t"}`
		e.feed(fa, sessionInfo(true, started, pendingRow("A1", "q1", "queued", "later", "steer")))
		e.waitUpserts("u:q1", 2)
		time.Sleep(5 * time.Millisecond)
		e.feed(fa, sessionInfo(true, pendingRow("A1", "q1", "started", "later")))
		before := e.waitUpserts("u:q1", 3)
		if s := states(before); !reflect.DeepEqual(s, []string{"queued", "queued+steer", "complete"}) {
			t.Fatalf("states %q", s)
		}
		if before[2].CreatedAt.Equal(before[0].CreatedAt) {
			t.Fatalf("not re-stamped: %v", before[2].CreatedAt)
		}

		close(release)
		if x := c.errorFrame("q1"); x.Message != errCopyUnreachable {
			t.Fatalf("error %+v", x)
		}
		got := e.waitUpserts("u:q1", 4)
		want := before[2]
		want.State, want.CanSteer = protocol.StateFailed, false
		if last := got[len(got)-1]; !reflect.DeepEqual(last, want) {
			t.Fatalf("failure journaled %+v, want the current message failed %+v", last, want)
		}
	})
}

func lastSeq(t *testing.T, e *env) int64 {
	t.Helper()
	evs, _, err := e.j.Since(0, 1_000_000)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) == 0 {
		return 0
	}
	return evs[len(evs)-1].Seq
}

// settledSince waits until the journal stops growing and returns its events
// after seq from.
func settledSince(t *testing.T, e *env, from int64) []protocol.Event {
	t.Helper()
	var prev int64 = -1
	for {
		evs, _, err := e.j.Since(from, 1_000_000)
		if err != nil {
			t.Fatal(err)
		}
		var last int64
		if len(evs) > 0 {
			last = evs[len(evs)-1].Seq
		}
		if last == prev && len(evs) > 0 {
			return evs
		}
		prev = last
		if e.ctx.Err() != nil {
			t.Fatal("the journal never settled")
		}
		time.Sleep(100 * time.Millisecond)
	}
}
