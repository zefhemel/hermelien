package hermes

import "context"

// PendingServerRequests reports how many server→client requests wait in the
// current connection's queue (-1 while disconnected).
func (a *Agent) PendingServerRequests() int {
	a.link.mu.Lock()
	c := a.link.cur
	a.link.mu.Unlock()
	if c == nil {
		return -1
	}
	c.sreqs.mu.Lock()
	defer c.sreqs.mu.Unlock()
	return len(c.sreqs.items)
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
