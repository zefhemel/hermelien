// Package journal is the server's append-only SQLite log of Hermelien events.
// Every event gets a global, monotonic seq across all agents; clients sync by
// sending the last seq they have. The journal is a sync aid, not the source of
// truth (Hermes is), so old entries can be compacted away. A client whose
// cursor falls into the compacted range gets a Snapshot instead of a diff.
package journal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"sync"
	"time"

	"hermelien/internal/protocol"

	_ "modernc.org/sqlite"
)

const schema = `
CREATE TABLE IF NOT EXISTS events (
	seq       INTEGER PRIMARY KEY,
	type      TEXT NOT NULL,
	agent_id  TEXT NOT NULL,
	entity_id TEXT NOT NULL,
	data      BLOB NOT NULL
);
CREATE INDEX IF NOT EXISTS events_entity ON events(type, entity_id, seq);
CREATE TABLE IF NOT EXISTS meta (
	key   TEXT PRIMARY KEY,
	value INTEGER NOT NULL
);
INSERT OR IGNORE INTO meta(key, value) VALUES ('last_seq', 0), ('compacted_through', 0);
`

// Journal is safe for concurrent use. Writes are serialized; reads run
// concurrently against WAL snapshots.
type Journal struct {
	db *sql.DB
	mu sync.Mutex // serializes Append and Compact (seq assignment)
}

// Open opens or creates the journal database at path.
func Open(path string) (*Journal, error) {
	dsn := "file:" + (&url.URL{Path: path}).EscapedPath() +
		"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)&_txlock=immediate"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("journal: open %s: %w", path, err)
	}
	if _, err := db.Exec(schema + sessionsSchema + pushSchema); err != nil {
		db.Close()
		return nil, fmt.Errorf("journal: init %s: %w", path, err)
	}
	return &Journal{db: db}, nil
}

// Close closes the database.
func (j *Journal) Close() error { return j.db.Close() }

func getMeta(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, key string) (int64, error) {
	var v int64
	err := q.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, key).Scan(&v)
	return v, err
}

// Append journals events in order, assigning each the next seq (starting at
// 1, never reused, even after compaction). It returns copies with Seq set.
func (j *Journal) Append(events ...protocol.Event) ([]protocol.Event, error) {
	if len(events) == 0 {
		return []protocol.Event{}, nil
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	ctx := context.Background()
	tx, err := j.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("journal: append: %w", err)
	}
	defer tx.Rollback()
	last, err := getMeta(ctx, tx, "last_seq")
	if err != nil {
		return nil, fmt.Errorf("journal: append: %w", err)
	}
	ins, err := tx.PrepareContext(ctx, `INSERT INTO events(seq, type, agent_id, entity_id, data) VALUES (?, ?, ?, ?, ?)`)
	if err != nil {
		return nil, fmt.Errorf("journal: append: %w", err)
	}
	defer ins.Close()
	out := make([]protocol.Event, len(events))
	for i, e := range events {
		if e.Type == "" {
			return nil, errors.New("journal: append: event without type")
		}
		last++
		e.Seq = last
		e.Data = append(json.RawMessage(nil), e.Data...)
		if _, err := ins.ExecContext(ctx, e.Seq, e.Type, e.AgentID, e.EntityID(), []byte(e.Data)); err != nil {
			return nil, fmt.Errorf("journal: append: %w", err)
		}
		out[i] = e
	}
	if _, err := tx.ExecContext(ctx, `UPDATE meta SET value = ? WHERE key = 'last_seq'`, last); err != nil {
		return nil, fmt.Errorf("journal: append: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("journal: append: %w", err)
	}
	return out, nil
}

// Since returns the events after cursor in seq order, at most max of them
// (max <= 0 means no limit). gap is true when the journal cannot bring a
// client at cursor up to date with a diff: events after cursor were compacted
// away (cursor < oldest retained seq - 1), or cursor is ahead of the journal
// (the journal was reset). The caller then sends a Snapshot instead.
func (j *Journal) Since(cursor int64, max int) (events []protocol.Event, gap bool, err error) {
	ctx := context.Background()
	tx, err := j.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, false, fmt.Errorf("journal: since: %w", err)
	}
	defer tx.Rollback()
	last, err := getMeta(ctx, tx, "last_seq")
	if err != nil {
		return nil, false, fmt.Errorf("journal: since: %w", err)
	}
	through, err := getMeta(ctx, tx, "compacted_through")
	if err != nil {
		return nil, false, fmt.Errorf("journal: since: %w", err)
	}
	if cursor < through || cursor > last {
		return []protocol.Event{}, true, nil
	}
	limit := int64(-1)
	if max > 0 {
		limit = int64(max)
	}
	rows, err := tx.QueryContext(ctx,
		`SELECT seq, type, agent_id, data FROM events WHERE seq > ? ORDER BY seq LIMIT ?`, cursor, limit)
	if err != nil {
		return nil, false, fmt.Errorf("journal: since: %w", err)
	}
	defer rows.Close()
	events = []protocol.Event{}
	for rows.Next() {
		var e protocol.Event
		var data []byte
		if err := rows.Scan(&e.Seq, &e.Type, &e.AgentID, &data); err != nil {
			return nil, false, fmt.Errorf("journal: since: %w", err)
		}
		e.Data = data
		events = append(events, e)
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("journal: since: %w", err)
	}
	return events, false, nil
}

// TaskRetention is how long an ended task stays in snapshots.
const TaskRetention = 24 * time.Hour

// ChatRetention: a limited snapshot leaves out the messages of a chat other
// than the Bot Chat whose newest message is older than this (it is paged
// from Hermes's transcript when next opened).
const ChatRetention = 7 * 24 * time.Hour

// Snapshot folds the journal into the latest state of every entity: all
// agents (with their Bot Chat's latest status), the last perAgent messages
// of each chat (agent and sessionId), ordered by CreatedAt (ties in journal
// order), the open prompts (by CreatedAt) and the tasks that run or ended
// within TaskRetention (by StartedAt). With perAgent >= 0 a chat other than
// the Bot Chat whose newest message is older than ChatRetention is left out;
// perAgent < 0 keeps every message. The statuses of chats other than the Bot
// Chat are not carried (Agent.Status is the Bot Chat's). Cursor is the seq
// the snapshot is current up to.
func (j *Journal) Snapshot(perAgent int) (protocol.Snapshot, error) {
	ctx := context.Background()
	snap := protocol.Snapshot{Agents: []protocol.Agent{}, Messages: []protocol.Message{}, Prompts: []protocol.Prompt{}, Tasks: []protocol.Task{}}
	endedSince := time.Now().Add(-TaskRetention)
	tx, err := j.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return snap, fmt.Errorf("journal: snapshot: %w", err)
	}
	defer tx.Rollback()
	if snap.Cursor, err = getMeta(ctx, tx, "last_seq"); err != nil {
		return snap, fmt.Errorf("journal: snapshot: %w", err)
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT e.seq, e.type, e.agent_id, e.data, g.first
		FROM events e
		JOIN (SELECT MAX(seq) AS last, MIN(seq) AS first FROM events GROUP BY type, entity_id) g
		  ON e.seq = g.last
		ORDER BY e.seq`)
	if err != nil {
		return snap, fmt.Errorf("journal: snapshot: %w", err)
	}
	defer rows.Close()

	type agentState struct {
		agent     protocol.Agent
		agentSeq  int64
		status    string
		statusSeq int64
		hasUpsert bool
	}
	agents := map[string]*agentState{}
	agentOf := func(id string) *agentState {
		a := agents[id]
		if a == nil {
			a = &agentState{}
			agents[id] = a
		}
		return a
	}
	byChat := map[string][]firstSeen[protocol.Message]{} // by chat key
	var prompts []firstSeen[protocol.Prompt]
	var tasks []firstSeen[protocol.Task]
	for rows.Next() {
		var e protocol.Event
		var data []byte
		var first int64
		if err := rows.Scan(&e.Seq, &e.Type, &e.AgentID, &data, &first); err != nil {
			return snap, fmt.Errorf("journal: snapshot: %w", err)
		}
		e.Data = data
		v, err := e.Decode()
		if err != nil {
			continue // unknown or corrupt entry: skip rather than fail the sync
		}
		switch d := v.(type) {
		case protocol.Agent:
			a := agentOf(d.ID)
			a.agent, a.agentSeq, a.hasUpsert = d, e.Seq, true
		case protocol.Status:
			if d.SessionID != "" {
				continue // a chat's status line, not the agent's
			}
			a := agentOf(e.AgentID)
			a.status, a.statusSeq = d.Status, e.Seq
		case protocol.Message:
			key := protocol.ChatKey(d.AgentID, d.SessionID)
			byChat[key] = append(byChat[key], firstSeen[protocol.Message]{d, first})
		case protocol.Prompt:
			if d.State == protocol.PromptOpen {
				prompts = append(prompts, firstSeen[protocol.Prompt]{d, first})
			}
		case protocol.Task:
			if d.EndedAt == nil || d.EndedAt.After(endedSince) {
				tasks = append(tasks, firstSeen[protocol.Task]{d, first})
			}
		}
	}
	if err := rows.Err(); err != nil {
		return snap, fmt.Errorf("journal: snapshot: %w", err)
	}

	ids := make([]string, 0, len(agents))
	for id, a := range agents {
		if a.hasUpsert {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	for _, id := range ids {
		a := agents[id]
		if a.statusSeq > a.agentSeq {
			a.agent.Status = a.status
		}
		snap.Agents = append(snap.Agents, a.agent)
	}

	chatKeys := make([]string, 0, len(byChat))
	for key := range byChat {
		chatKeys = append(chatKeys, key)
	}
	sort.Strings(chatKeys)
	activeSince := time.Now().Add(-ChatRetention)
	for _, key := range chatKeys {
		ms := byChat[key]
		sortByTime(ms, func(m protocol.Message) time.Time { return m.CreatedAt })
		if perAgent >= 0 && ms[len(ms)-1].v.SessionID != "" && ms[len(ms)-1].v.CreatedAt.Before(activeSince) {
			continue // a chat not open lately
		}
		if perAgent >= 0 && len(ms) > perAgent {
			ms = ms[len(ms)-perAgent:]
		}
		for _, s := range ms {
			snap.Messages = append(snap.Messages, s.v)
		}
	}

	sortByTime(prompts, func(p protocol.Prompt) time.Time { return p.CreatedAt })
	for _, p := range prompts {
		snap.Prompts = append(snap.Prompts, p.v)
	}
	sortByTime(tasks, func(t protocol.Task) time.Time { return t.StartedAt })
	for _, t := range tasks {
		snap.Tasks = append(snap.Tasks, t.v)
	}
	return snap, nil
}

// firstSeen is an entity with the seq of its first journal event, the
// tie-break when two entities share a timestamp.
type firstSeen[T any] struct {
	v     T
	first int64
}

// sortByTime orders items by at(item), ties by first appearance.
func sortByTime[T any](items []firstSeen[T], at func(T) time.Time) {
	sort.SliceStable(items, func(a, b int) bool {
		ta, tb := at(items[a].v), at(items[b].v)
		if !ta.Equal(tb) {
			return ta.Before(tb)
		}
		return items[a].first < items[b].first
	})
}

// Compact drops all but the last keepLast events, except that the latest
// event of every entity is kept so Snapshot stays complete. Clients whose
// cursor is older than the retained tail get gap=true from Since.
func (j *Journal) Compact(keepLast int) error {
	if keepLast < 0 {
		keepLast = 0
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	ctx := context.Background()
	tx, err := j.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("journal: compact: %w", err)
	}
	defer tx.Rollback()
	last, err := getMeta(ctx, tx, "last_seq")
	if err != nil {
		return fmt.Errorf("journal: compact: %w", err)
	}
	through := last - int64(keepLast) // events with seq <= through may be dropped
	if through <= 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM events
		WHERE seq <= ?
		  AND seq NOT IN (SELECT MAX(seq) FROM events GROUP BY type, entity_id)`, through); err != nil {
		return fmt.Errorf("journal: compact: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE meta SET value = MAX(value, ?) WHERE key = 'compacted_through'`, through); err != nil {
		return fmt.Errorf("journal: compact: %w", err)
	}
	return tx.Commit()
}
