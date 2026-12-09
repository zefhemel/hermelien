package hermes_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"hermelien/internal/hermes"
	"hermelien/internal/hermes/fakegw"
)

// titlesRecording is a synthetic gateway whose session.list answers the Bot
// Chat and two other sessions (one continued under a new id).
func titlesRecording(t *testing.T) string {
	t.Helper()
	const list = `{"sessions":[` +
		`{"id":"bc1","title":"Bot Chat"},` +
		`{"id":"x1","title":"Trip planning"},` +
		`{"id":"x2","resolved_id":"x3","title":"Taxes"}]}`
	return synthRecording(t,
		"in", `{"jsonrpc":"2.0","method":"event","params":{"type":"gateway.ready","payload":{}}}`,
		"out", `{"jsonrpc":"2.0","id":1,"method":"client.capabilities","params":{}}`,
		"in", `{"jsonrpc":"2.0","id":1,"result":{}}`,
		"out", `{"jsonrpc":"2.0","id":2,"method":"session.list","params":{}}`,
		"in", `{"jsonrpc":"2.0","id":2,"result":`+list+`}`,
		"out", `{"jsonrpc":"2.0","id":3,"method":"session.resume","params":{}}`,
		"in", `{"jsonrpc":"2.0","id":3,"result":{"session_id":"bc1","last_sequence":0,"replay_epoch":"e1"}}`,
		"out", `{"jsonrpc":"2.0","id":4,"method":"session.list","params":{}}`,
		"in", `{"jsonrpc":"2.0","id":4,"result":`+list+`}`,
	)
}

func TestSessionTitleLooksUpTheSessionList(t *testing.T) {
	s := fakegw.New(titlesRecording(t))
	defer s.Close()
	a, ctx := startAgent(t, s)

	for id, want := range map[string]string{"x1": "Trip planning", "x2": "Taxes", "x3": "Taxes", "nope": ""} {
		got, err := a.SessionTitle(ctx, id)
		if err != nil {
			t.Fatalf("SessionTitle(%q): %v", id, err)
		}
		if got != want {
			t.Errorf("SessionTitle(%q) = %q, want %q", id, got, want)
		}
	}

	// The Bot Chat lookup's params are unchanged; the title lookup is one
	// list of up to 200 sessions, hidden ones included, for all four calls
	// (one cached answer; the miss came right after a refresh). The miss
	// then looks in the stored sessions, once.
	list := requests(s, "session.list")
	if len(list) != 3 {
		t.Fatalf("session.list called %d times, want 3 (Bot Chat, titles, stored lookup)", len(list))
	}
	if got := string(list[2].Params); got != `{"limit":5,"scope":"stored","picker":true,"query":"nope"}` {
		t.Errorf("stored lookup params = %s", got)
	}
	if got := string(list[0].Params); got != `{"title":"Bot Chat","include_hidden":true}` {
		t.Errorf("Bot Chat session.list params = %s", got)
	}
	if got := string(list[1].Params); got != `{"include_hidden":true,"limit":200}` {
		t.Errorf("titles session.list params = %s", got)
	}
}

// While disconnected a lookup waits for a connection, bounded by its ctx.
func TestSessionTitleWaitsForAConnection(t *testing.T) {
	a := hermes.NewAgent("default", nil) // never runs: no connection
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if got, err := a.SessionTitle(ctx, "x1"); got != "" || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("SessionTitle = %q, %v; want the ctx's deadline", got, err)
	}
}
