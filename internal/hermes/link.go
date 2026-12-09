package hermes

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// link supervises the connection to the gateway: it dials, reconnects with
// backoff, keeps the connection alive with pings and hands the ready
// connection (and the Bot Chat's id) to callers. What runs on a connection
// is the Agent's; the set of open chats lives here, under mu, because
// callers read it with the connection (chats.go).
type link struct {
	dial DialFunc
	log  *slog.Logger

	minBackoff, maxBackoff time.Duration
	recoverPerMinute       int
	pingEvery, pingTimeout time.Duration
	setupTimeout           time.Duration
	openTimeout            time.Duration // all open chats' resumes on a reconnect, one open chat's, one detach

	ready     chan struct{}
	readyOnce sync.Once

	mu         sync.Mutex
	botChat    string
	open       map[string]*openChat           // open chats by session id
	closing    []chatClose                    // CloseChat's detaches, waiting for stream
	held       *boundedMap[string, *openChat] // closed chats, for a reopen's events.since (own lock)
	cur        *Conn                          // ready connection, nil while (re)connecting
	curChanged chan struct{}                  // closed and replaced whenever cur changes
	recovers   []time.Time
}

func newLink(dial DialFunc, log *slog.Logger) *link {
	return &link{
		dial:             dial,
		log:              log,
		minBackoff:       250 * time.Millisecond,
		maxBackoff:       30 * time.Second,
		recoverPerMinute: 3,
		pingEvery:        15 * time.Second,
		pingTimeout:      45 * time.Second,
		setupTimeout:     30 * time.Second,
		openTimeout:      30 * time.Second,
		ready:            make(chan struct{}),
		open:             map[string]*openChat{},
		held:             newBoundedMap[string, *openChat](heldChats),
		curChanged:       make(chan struct{}),
	}
}

// run dials, serves each connection (see serve) and reconnects with backoff
// (minBackoff doubling to maxBackoff) until ctx ends. Attach uses --recover
// at most recoverPerMinute times per minute and plain discovery otherwise.
func (l *link) run(ctx context.Context, setup func(context.Context, *Conn) error, stream func(context.Context, *Conn)) error {
	backoff := l.minBackoff
	for {
		c, err := l.dial(ctx, l.attachMode(time.Now()))
		if err == nil {
			if l.serve(ctx, c, setup, stream) {
				backoff = l.minBackoff
			}
		} else if ctx.Err() == nil {
			l.log.Warn("hermes attach failed", "err", err)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		t := time.NewTimer(backoff)
		select {
		case <-t.C:
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		}
		backoff = l.nextBackoff(backoff)
	}
}

func (l *link) nextBackoff(b time.Duration) time.Duration {
	b *= 2
	if b > l.maxBackoff {
		b = l.maxBackoff
	}
	return b
}

// attachMode picks AttachRecover while the per-minute budget allows (it may
// start or replace the gateway), and AttachDiscover otherwise.
func (l *link) attachMode(now time.Time) AttachMode {
	l.mu.Lock()
	defer l.mu.Unlock()
	kept := l.recovers[:0]
	for _, t := range l.recovers {
		if now.Sub(t) < time.Minute {
			kept = append(kept, t)
		}
	}
	l.recovers = kept
	if len(l.recovers) < l.recoverPerMinute {
		l.recovers = append(l.recovers, now)
		return AttachRecover
	}
	return AttachDiscover
}

// serve runs one connection until it ends: setup (bounded by setupTimeout),
// then, with c the ready connection and a heartbeat running, stream. It
// reports whether setup succeeded.
func (l *link) serve(ctx context.Context, c *Conn, setup func(context.Context, *Conn) error, stream func(context.Context, *Conn)) bool {
	connCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	closeConn := sync.OnceFunc(func() { c.Close() })
	defer closeConn()
	stop := context.AfterFunc(connCtx, closeConn)
	defer stop()

	setupCtx, cancelSetup := context.WithTimeout(connCtx, l.setupTimeout)
	err := setup(setupCtx, c)
	cancelSetup()
	if err != nil {
		if ctx.Err() == nil {
			l.log.Warn("hermes bot chat setup failed", "err", err)
		}
		return false
	}
	l.setCur(c)
	defer l.clearCur(c)
	l.readyOnce.Do(func() { close(l.ready) })

	go l.heartbeat(connCtx, c, closeConn)
	stream(connCtx, c)
	if err := c.Err(); err != nil && ctx.Err() == nil {
		l.log.Info("hermes connection ended", "err", err)
	}
	return true
}

// heartbeat pings c every pingEvery and closes it when a ping fails (an
// error answer still proves the connection alive).
func (l *link) heartbeat(ctx context.Context, c *Conn, closeConn func()) {
	t := time.NewTicker(l.pingEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.Done():
			return
		case <-t.C:
		}
		pctx, cancel := context.WithTimeout(ctx, l.pingTimeout)
		err := c.Call(pctx, "gateway.ping", nil, nil)
		cancel()
		if err != nil && ctx.Err() == nil && asRPCError(err) == nil {
			l.log.Warn("hermes heartbeat failed; reconnecting", "err", err)
			closeConn()
			return
		}
	}
}

// botChatID is the Bot Chat's session id ("" until the first setup).
func (l *link) botChatID() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.botChat
}

// setBotChat records the Bot Chat's id and returns the previous one.
func (l *link) setBotChat(id string) (prev string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	prev, l.botChat = l.botChat, id
	return prev
}

func (l *link) setCur(c *Conn) {
	l.mu.Lock()
	l.cur = c
	close(l.curChanged)
	l.curChanged = make(chan struct{})
	l.mu.Unlock()
}

func (l *link) clearCur(c *Conn) {
	l.mu.Lock()
	if l.cur == c {
		l.cur = nil
		close(l.curChanged)
		l.curChanged = make(chan struct{})
	}
	l.mu.Unlock()
}

// callPolicy is how a session call gets its connection.
type callPolicy int

const (
	// noWait uses the ready connection, or fails with ErrNotConnected.
	noWait callPolicy = iota
	// waitConn waits for a ready connection (bounded by ctx).
	waitConn
	// retryNewConn waits like waitConn, and sends the call again on the next
	// connection when the current one drops under it. Only for calls Hermes
	// treats as idempotent.
	retryNewConn
)

// conn is a ready connection other than not, and the Bot Chat's id. With
// noWait it fails with ErrNotConnected while there is none; otherwise it
// waits for one.
func (l *link) conn(ctx context.Context, pol callPolicy, not *Conn) (*Conn, string, error) {
	for {
		l.mu.Lock()
		c, id, ch := l.cur, l.botChat, l.curChanged
		l.mu.Unlock()
		if c != nil && c != not {
			return c, id, nil
		}
		if pol == noWait {
			return nil, "", ErrNotConnected
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return nil, "", ctx.Err()
		}
	}
}
