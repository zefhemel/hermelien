package hermes

import (
	"context"
	"time"
)

// PendingServerRequests reports how many server→client requests wait in the
// current connection's inbound queue (-1 while disconnected).
func (a *Agent) PendingServerRequests() int {
	a.link.mu.Lock()
	c := a.link.cur
	a.link.mu.Unlock()
	if c == nil {
		return -1
	}
	c.in.mu.Lock()
	defer c.in.mu.Unlock()
	n := 0
	for _, f := range c.in.items {
		if f.IsRequest() {
			n++
		}
	}
	return n
}

// RoundTrip makes one call on the current connection, so every frame the
// agent wrote before it has reached the gateway once it returns.
func (a *Agent) RoundTrip(ctx context.Context) error {
	c, _, err := a.link.conn(ctx, waitConn, nil)
	if err != nil {
		return err
	}
	return c.Call(ctx, "gateway.ping", nil, nil)
}

// SetOpenTimeout sets how long an open chat's catch-up and resume may take
// (call before Run).
func (a *Agent) SetOpenTimeout(d time.Duration) { a.link.openTimeout = d }
