package hermes

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// Session titles, for the @session refs in chat text: one session.list on
// the Bot Chat's link answers the mounted (live) sessions, cached; an id it
// lacks is looked up in the stored (closed) sessions, cached per id.

const (
	// titleTTL is how long one session.list answers title lookups.
	titleTTL = 5 * time.Minute
	// titleMissRefresh: an id the cached list lacks (or a stale list whose
	// refresh failed) lists again at most this often.
	titleMissRefresh = time.Minute
	// titleTimeout bounds one session.list, the wait for a connection
	// included.
	titleTimeout = 5 * time.Second
	// titleListLimit is how many sessions one list asks for.
	titleListLimit = 200
	// titleFindLimit is how many stored sessions one id lookup asks for (a
	// query matches substrings, so the id may not be alone).
	titleFindLimit = 5
	// titleFoundMax bounds the stored lookups remembered.
	titleFoundMax = 1000
)

// SessionTitle is the title of session id (its id, session_id or
// resolved_id): from the live sessions, else from a stored-sessions query
// for the id; "" when neither has it. A failed lookup answers what the
// cache had, with the error.
func (a *Agent) SessionTitle(ctx context.Context, id string) (string, error) {
	title, found, err := a.titles.lookup(ctx, id, a.listTitles)
	if found || err != nil || id == "" {
		return title, err
	}
	return a.titles.find(ctx, id, a.findStoredTitle)
}

// findStoredTitle is the title of the stored session named id, "" when the
// stored query for id lists none by that id.
func (a *Agent) findStoredTitle(ctx context.Context, id string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, titleTimeout)
	defer cancel()
	res, err := a.listSessions(ctx, sessionListParams{Scope: "stored", Picker: true, Query: id, Limit: titleFindLimit})
	if err != nil {
		return "", fmt.Errorf("hermes session titles: %w", err)
	}
	for _, r := range res.Sessions {
		if r.ID == id || r.SessionID == id || r.ResolvedID == id {
			return r.Title, nil
		}
	}
	return "", nil
}

// listTitles lists the newest sessions, hidden ones included, as titles by
// every id they go by.
func (a *Agent) listTitles(ctx context.Context) (map[string]string, error) {
	ctx, cancel := context.WithTimeout(ctx, titleTimeout)
	defer cancel()
	c, _, err := a.link.conn(ctx, waitConn, nil)
	if err != nil {
		return nil, fmt.Errorf("hermes session titles: %w", err)
	}
	var res sessionListResult
	if err := c.Call(ctx, "session.list", sessionListParams{IncludeHidden: true, Limit: titleListLimit}, &res); err != nil {
		return nil, fmt.Errorf("session.list: %w", err)
	}
	return res.titles(), nil
}

// titles maps each listed session's id, session_id and resolved_id to its
// title ("" for an untitled one: listed, so no stored lookup is needed).
func (r sessionListResult) titles() map[string]string {
	out := map[string]string{}
	for _, s := range r.Sessions {
		for _, id := range []string{s.ID, s.SessionID, s.ResolvedID} {
			if id != "" {
				out[id] = s.Title
			}
		}
	}
	return out
}

// titleCache is the last session list. One list runs at a time; lookups
// that need it meanwhile wait for it.
type titleCache struct {
	now func() time.Time

	mu     sync.Mutex
	byID   map[string]string
	listed time.Time    // when byID was listed
	tried  time.Time    // when the last list started
	flight *titleFlight // the list running now, if any

	found   *boundedMap[string, foundTitle] // id → its stored lookup
	finding map[string]*titleFlight         // id → its stored lookup running now
}

// foundTitle is one stored lookup's answer ("" for none) and when it was
// made.
type foundTitle struct {
	title string
	at    time.Time
}

type titleFlight struct {
	done chan struct{}
	err  error // set before done closes
}

func newTitleCache() *titleCache {
	return &titleCache{
		now:     time.Now,
		found:   newBoundedMap[string, foundTitle](titleFoundMax),
		finding: map[string]*titleFlight{},
	}
}

// find answers id's title from its last stored lookup while that is
// fresh (titleTTL for a title, titleMissRefresh for none), else looks it up
// again with find; one lookup per id runs at a time, and other callers wait
// for it. A failed lookup answers what the last one had, with the error. A
// waiting caller gives up with its ctx; the lookup runs on for the others,
// bounded by find itself.
func (c *titleCache) find(ctx context.Context, id string, find func(context.Context, string) (string, error)) (string, error) {
	c.mu.Lock()
	f := c.finding[id]
	if f == nil {
		prev, ok := c.found.Get(id)
		ttl := titleMissRefresh
		if prev.title != "" {
			ttl = titleTTL
		}
		if ok && c.now().Sub(prev.at) < ttl {
			c.mu.Unlock()
			return prev.title, nil
		}
		f = &titleFlight{done: make(chan struct{})}
		c.finding[id] = f
		go c.runFind(context.WithoutCancel(ctx), id, f, find)
	}
	c.mu.Unlock()

	select {
	case <-f.done:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	prev, _ := c.found.Get(id)
	return prev.title, f.err
}

func (c *titleCache) runFind(ctx context.Context, id string, f *titleFlight, find func(context.Context, string) (string, error)) {
	title, err := find(ctx, id)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err == nil {
		c.found.Put(id, foundTitle{title: title, at: c.now()})
	}
	f.err = err
	delete(c.finding, id)
	close(f.done)
}

// lookup answers id's title from the cache, and whether the list has id
// at all (an untitled session is found with ""), listing (with list) first
// when the cache is older than titleTTL or lacks id, at most once per
// titleMissRefresh. A waiting lookup gives up with its ctx; the list runs on
// for the others, bounded by list itself.
func (c *titleCache) lookup(ctx context.Context, id string, list func(context.Context) (map[string]string, error)) (title string, found bool, err error) {
	if id == "" {
		return "", false, nil
	}
	c.mu.Lock()
	f := c.flight
	if f == nil {
		now := c.now()
		title, ok := c.byID[id]
		fresh := c.byID != nil && now.Sub(c.listed) < titleTTL
		due := c.tried.IsZero() || now.Sub(c.tried) >= titleMissRefresh
		if (fresh && ok) || !due {
			c.mu.Unlock()
			return title, ok, nil
		}
		f = &titleFlight{done: make(chan struct{})}
		c.flight, c.tried = f, now
		go c.run(context.WithoutCancel(ctx), f, list)
	}
	c.mu.Unlock()

	select {
	case <-f.done:
	case <-ctx.Done():
		return "", false, ctx.Err()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	title, found = c.byID[id]
	return title, found, f.err
}

func (c *titleCache) run(ctx context.Context, f *titleFlight, list func(context.Context) (map[string]string, error)) {
	got, err := list(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err == nil {
		c.byID, c.listed = got, c.now()
	}
	f.err = err
	c.flight = nil
	close(f.done)
}
