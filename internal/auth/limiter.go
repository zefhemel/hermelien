package auth

import (
	"sync"
	"time"
)

// Limiter slows down password guessing per client: the first FreeFailures
// failed logins are free, then each further failure locks the client out for
// twice as long as the last (1 s, 2 s, 4 s, ... up to MaxLockout). A
// successful login, or ForgetAfter without failures, resets the client.
type Limiter struct {
	FreeFailures int
	MaxLockout   time.Duration
	ForgetAfter  time.Duration

	mu      sync.Mutex
	clients map[string]*limitEntry
}

type limitEntry struct {
	fails int
	until time.Time
	last  time.Time
}

const maxLimiterClients = 10000

// NewLimiter returns a Limiter with the default policy.
func NewLimiter() *Limiter {
	return &Limiter{FreeFailures: 5, MaxLockout: 15 * time.Minute, ForgetAfter: time.Hour, clients: map[string]*limitEntry{}}
}

// Wait is how long client must wait before trying again (0: go ahead).
func (l *Limiter) Wait(client string, now time.Time) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.clients[client]
	if e == nil {
		return 0
	}
	if now.Sub(e.last) > l.ForgetAfter && !now.Before(e.until) {
		delete(l.clients, client)
		return 0
	}
	if now.Before(e.until) {
		return e.until.Sub(now)
	}
	return 0
}

// Fail records a failed login.
func (l *Limiter) Fail(client string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.clients[client]
	if e == nil {
		if len(l.clients) >= maxLimiterClients {
			l.sweep(now)
		}
		e = &limitEntry{}
		l.clients[client] = e
	}
	e.fails++
	e.last = now
	if over := e.fails - l.FreeFailures; over > 0 {
		d := time.Second << min(over-1, 20)
		e.until = now.Add(min(d, l.MaxLockout))
	}
}

// Succeed forgets client's failures.
func (l *Limiter) Succeed(client string) {
	l.mu.Lock()
	delete(l.clients, client)
	l.mu.Unlock()
}

func (l *Limiter) sweep(now time.Time) {
	for k, e := range l.clients {
		if now.Sub(e.last) > l.ForgetAfter && !now.Before(e.until) {
			delete(l.clients, k)
		}
	}
}
