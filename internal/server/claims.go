package server

import (
	"slices"
	"sync"

	"hermelien/internal/protocol"
)

// claimMemory is how many answer and queue-action clientIds are remembered
// for repeats.
const claimMemory = 1024

// claim is one clientId: its ack result once known, and the sessions waiting
// for it while it is in flight.
type claim struct {
	result  string     // "" while in flight
	note    string     // error copy sent after the ack ("" for none)
	waiters []*session // sessions to tell the outcome
}

// claims makes client frames that act on Hermes (answer, queueAction) run
// once per clientId. A bounded FIFO remembers the outcomes, so a repeat is
// acked again without being handled. (Sends are deduplicated by msgIndex.)
type claims struct {
	mu  sync.Mutex
	m   map[string]*claim
	ids []string // clientIds, oldest first (bounds m)
}

func newClaims() *claims { return &claims{m: map[string]*claim{}} }

// claim decides what a frame with clientID does: handle it (first), or not
// (a repeat). A repeat of a finished frame is acked again with its result
// here; a repeat of one still in flight (say, resent on a new connection
// after the old one dropped) is told the outcome when it lands.
func (c *claims) claim(sess *session, clientID string) (first bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if cl, seen := c.m[clientID]; seen {
		if cl.result != "" {
			sess.enqueue(protocol.AckFrame{ClientID: clientID, Result: cl.result})
			if cl.note != "" {
				sess.enqueue(protocol.ErrorFrame{ClientID: clientID, Message: cl.note})
			}
		} else if !slices.Contains(cl.waiters, sess) {
			cl.waiters = append(cl.waiters, sess)
		}
		return false
	}
	c.m[clientID] = &claim{waiters: []*session{sess}}
	c.ids = append(c.ids, clientID)
	for len(c.ids) > claimMemory {
		delete(c.m, c.ids[0])
		c.ids = c.ids[1:]
	}
	return true
}

// succeed records the ack result and acks every waiting session. A non-empty
// note is error copy every waiter (and later repeat) gets after the ack, for
// a result that is a refusal.
func (c *claims) succeed(clientID, result, note string) {
	c.mu.Lock()
	cl := c.m[clientID]
	var waiters []*session
	if cl != nil {
		waiters, cl.waiters = cl.waiters, nil
		cl.result, cl.note = result, note
	}
	c.mu.Unlock()
	for _, w := range waiters {
		w.enqueue(protocol.AckFrame{ClientID: clientID, Result: result})
		if note != "" {
			w.enqueue(protocol.ErrorFrame{ClientID: clientID, Message: note})
		}
	}
}

// fail tells every waiting session msg and forgets the clientId, so a retry
// is handled afresh.
func (c *claims) fail(clientID, msg string) {
	c.mu.Lock()
	cl := c.m[clientID]
	var waiters []*session
	if cl != nil {
		waiters, cl.waiters = cl.waiters, nil
		delete(c.m, clientID)
	}
	c.mu.Unlock()
	for _, w := range waiters {
		w.enqueue(protocol.ErrorFrame{ClientID: clientID, Message: msg})
	}
}
