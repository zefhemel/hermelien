package server

import (
	"hash/fnv"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"hermelien/internal/journal"
	"hermelien/internal/protocol"
)

// sinceBatch is how many journal events go into one events frame when a
// client catches up.
const sinceBatch = 1000

// snapshotPerAgent is how many recent messages per agent a snapshot carries.
const snapshotPerAgent = 200

// hub owns the journal's write side and fans journaled events and live
// deltas out to subscribed client sessions.
//
// Ordering: appends, broadcasts and subscriptions all happen under mu, so a
// client that subscribes at cursor c receives every event after c exactly
// once (from Since, then from broadcasts), and broadcasts go out in seq
// order across agents.
type hub struct {
	j   *journal.Journal
	log *slog.Logger

	mu       sync.Mutex
	sessions map[*session]struct{}
	// streaming is the text streamed so far of every message still in
	// flight, so a client that joins mid-stream can catch up.
	streaming map[string]*streamState
	// msgTimes is the CreatedAt of every journaled message (history paging
	// before a live message id).
	msgTimes map[string]time.Time
	// agentMsgs counts journaled messages per agent.
	agentMsgs map[string]int
	// sends tracks user sends by clientId (idempotency).
	sends map[string]*sendState
	// users is every journaled user message as last journaled, by id: a
	// translator upsert of one is journaled only if it changes its state.
	users map[string]protocol.Message
	// cancels are the user messages Hermelien itself cancelled in Hermes's
	// queue (final: Hermes's later news of them changes nothing).
	cancels map[string]bool
	// statuses is each agent's latest journaled status line.
	statuses map[string]string
	// agentTexts holds a hash of every finished agent reply's text, per
	// agent, and lastDone when the newest one was journaled (or, from the
	// journal at load, created): a reconcile with the transcript after a
	// gap recognizes replies it already has (see Server.reconcile).
	agentTexts map[string]map[uint64]bool
	lastDone   map[string]time.Time
}

type streamState struct {
	agentID string
	text    string
	units   int // UTF-16 length of text
}

type sendStatus int

const (
	sendSubmitting sendStatus = iota
	sendDone
	sendFailed
)

type sendState struct {
	status    sendStatus
	messageID string
	createdAt time.Time
}

func newHub(j *journal.Journal, log *slog.Logger) *hub {
	return &hub{
		j:         j,
		log:       log,
		sessions:  map[*session]struct{}{},
		streaming: map[string]*streamState{},
		msgTimes:  map[string]time.Time{},
		agentMsgs: map[string]int{},
		sends:     map[string]*sendState{},
		users:     map[string]protocol.Message{},
		cancels:   map[string]bool{},
		statuses:  map[string]string{},

		agentTexts: map[string]map[uint64]bool{},
		lastDone:   map[string]time.Time{},
	}
}

func textHash(s string) uint64 {
	h := fnv.New64a()
	h.Write([]byte(strings.TrimSpace(s)))
	return h.Sum64()
}

// knownReply reports whether a finished agent reply with this text is
// journaled for agentID.
func (h *hub) knownReply(agentID, text string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.agentTexts[agentID][textHash(text)]
}

// lastReplyAt is when agentID's newest finished reply was journaled (zero if
// none).
func (h *hub) lastReplyAt(agentID string) time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.lastDone[agentID]
}

// status is an agent's latest status line.
func (h *hub) status(agentID string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.statuses[agentID]
}

// load indexes the journal's messages (send idempotency, history paging).
func (h *hub) load() (protocol.Snapshot, error) {
	snap, err := h.j.Snapshot(-1)
	if err != nil {
		return snap, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, m := range snap.Messages {
		h.indexMessage(m, m.CreatedAt)
	}
	return snap, nil
}

// indexMessage records a journaled message, journaled at at. Callers hold mu.
func (h *hub) indexMessage(m protocol.Message, at time.Time) {
	if _, seen := h.msgTimes[m.ID]; !seen {
		h.agentMsgs[m.AgentID]++
	}
	h.msgTimes[m.ID] = m.CreatedAt
	if m.State != protocol.StateStreaming {
		delete(h.streaming, m.ID)
	} else if h.streaming[m.ID] == nil {
		h.streaming[m.ID] = &streamState{agentID: m.AgentID}
	}
	if m.Role == protocol.RoleAgent && m.State != protocol.StateStreaming {
		if h.agentTexts[m.AgentID] == nil {
			h.agentTexts[m.AgentID] = map[uint64]bool{}
		}
		if m.Text != "" {
			h.agentTexts[m.AgentID][textHash(m.Text)] = true
		}
		if at.After(h.lastDone[m.AgentID]) {
			h.lastDone[m.AgentID] = at
		}
	}
	if m.Role == protocol.RoleUser {
		h.users[m.ID] = m
	}
	if m.Role == protocol.RoleUser && m.ClientID != "" {
		st := h.sends[m.ClientID]
		if st == nil {
			st = &sendState{status: sendDone, messageID: m.ID, createdAt: m.CreatedAt}
			h.sends[m.ClientID] = st
		}
		if m.State == protocol.StateFailed && st.status != sendSubmitting {
			st.status = sendFailed
		}
	}
}

// append journals events and broadcasts them to subscribed sessions.
func (h *hub) append(events ...protocol.Event) ([]protocol.Event, error) {
	if len(events) == 0 {
		return nil, nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.appendLocked(events...)
}

func (h *hub) appendLocked(events ...protocol.Event) ([]protocol.Event, error) {
	out, err := h.j.Append(events...)
	if err != nil {
		return nil, err
	}
	for _, e := range out {
		v, err := e.Decode()
		if err != nil {
			continue
		}
		switch d := v.(type) {
		case protocol.Message:
			h.indexMessage(d, time.Now())
		case protocol.Status:
			h.statuses[e.AgentID] = d.Status
		case protocol.Agent:
			h.statuses[e.AgentID] = d.Status
		}
	}
	frame := protocol.EventsFrame{Events: out, Cursor: out[len(out)-1].Seq}
	for s := range h.sessions {
		if !s.subscribed {
			continue
		}
		// Only what the session has not seen (it may have subscribed at a
		// cursor ahead of part of this batch; it cannot, under mu, but
		// stay safe).
		if s.cursor >= frame.Cursor {
			continue
		}
		f := frame
		if s.cursor >= out[0].Seq {
			i := 0
			for i < len(out) && out[i].Seq <= s.cursor {
				i++
			}
			f = protocol.EventsFrame{Events: out[i:], Cursor: frame.Cursor}
		}
		s.cursor = f.Cursor
		s.enqueue(f)
	}
	return out, nil
}

// live records a streaming delta and broadcasts it (never journaled).
func (h *hub) live(l protocol.Live) {
	h.mu.Lock()
	defer h.mu.Unlock()
	st := h.streaming[l.MessageID]
	if st == nil {
		st = &streamState{agentID: l.AgentID}
		h.streaming[l.MessageID] = st
	}
	if l.Offset <= st.units {
		// Append the part not seen yet (overlaps are trimmed by the
		// translator already; this is belt and braces).
		d := utf16.Encode([]rune(l.Delta))
		if skip := st.units - l.Offset; skip < len(d) {
			st.text += string(utf16.Decode(d[skip:]))
			st.units += len(d) - skip
		}
	}
	for s := range h.sessions {
		if s.subscribed {
			s.enqueue(protocol.LiveFrame{Live: l})
		}
	}
}

// subscribe brings s up to date from cursor (events, or a snapshot when the
// cursor predates the compacted journal) and subscribes it to broadcasts.
func (h *hub) subscribe(s *session, cursor int64) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	events, gap, err := h.j.Since(cursor, sinceBatch)
	if err != nil {
		return err
	}
	if gap {
		snap, err := h.j.Snapshot(snapshotPerAgent)
		if err != nil {
			return err
		}
		s.enqueue(protocol.SnapshotFrame{Snapshot: snap})
		cursor = snap.Cursor
	} else {
		for {
			if len(events) == 0 {
				s.enqueue(protocol.EventsFrame{Events: events, Cursor: cursor})
				break
			}
			cursor = events[len(events)-1].Seq
			s.enqueue(protocol.EventsFrame{Events: events, Cursor: cursor})
			if len(events) < sinceBatch {
				break
			}
			if events, _, err = h.j.Since(cursor, sinceBatch); err != nil {
				return err
			}
			if len(events) == 0 {
				break
			}
		}
	}
	s.cursor = cursor
	s.subscribed = true
	h.sessions[s] = struct{}{}
	// Text streamed so far of in-flight messages (offset 0: the client
	// keeps what it already has and appends only the rest).
	for id, st := range h.streaming {
		if st.text != "" {
			s.enqueue(protocol.LiveFrame{Live: protocol.Live{AgentID: st.agentID, MessageID: id, Delta: st.text}})
		}
	}
	return nil
}

func (h *hub) add(s *session) {
	h.mu.Lock()
	h.sessions[s] = struct{}{}
	h.mu.Unlock()
}

func (h *hub) remove(s *session) {
	h.mu.Lock()
	delete(h.sessions, s)
	h.mu.Unlock()
}

func (h *hub) messageTime(id string) (time.Time, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	t, ok := h.msgTimes[id]
	return t, ok
}

func (h *hub) hasMessage(id string) bool {
	_, ok := h.messageTime(id)
	return ok
}

// userMessage is the user message id as last journaled.
func (h *hub) userMessage(id string) (protocol.Message, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	m, ok := h.users[id]
	return m, ok
}

// cancelledHere records that Hermelien cancelled user message id in Hermes's
// queue.
func (h *hub) cancelledHere(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.cancels[id] = true
}

// staleWaiting lists agentID's user messages journaled queued or steering
// whose input id (clientId) is not in listed, leaving out sends still being
// submitted (Hermes may not list them yet).
func (h *hub) staleWaiting(agentID string, listed map[string]bool) []protocol.Message {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []protocol.Message
	for _, m := range h.users {
		if m.AgentID != agentID || (m.State != protocol.StateQueued && m.State != protocol.StateSteering) || listed[m.ClientID] {
			continue
		}
		if st := h.sends[m.ClientID]; st != nil && st.status == sendSubmitting {
			continue
		}
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}

// upsertUser journals a translator's events, its user message upserts
// merged with what is journaled, deciding and appending under one hold of mu
// (so nothing is journaled between the decision and the append). The
// translator reports every prompt Hermes lists as pending, Hermelien's own
// sends too, which were journaled (under the same id) before they were
// submitted: their state changes (queued, steering, started, cancelled) are
// journaled, repeats are not.
//
// A user message the journal lacks is journaled as is. One journaled under
// another id (a transcript copy), one Hermelien cancelled (final, whatever
// Hermes reports after), or one whose state and steerability are unchanged
// is dropped. Otherwise the journaled message takes the new state and
// steerability, keeping its text and time, except that a waiting message
// (queued or steering) seen being sent takes sentAt, the moment it was sent
// (see translate.Translator.SentAt), so it sits where it took effect. One
// completed only because a gap hid its run keeps its time (sent false).
//
// It returns what it journaled.
func (h *hub) upsertUser(evs []protocol.Event, sentAt func(id string) (time.Time, bool)) ([]protocol.Event, error) {
	if len(evs) == 0 {
		return nil, nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]protocol.Event, 0, len(evs))
	for _, e := range evs {
		if e.Type == protocol.TypeMessageUpserted {
			if v, err := e.Decode(); err == nil {
				if m, ok := v.(protocol.Message); ok && m.Role == protocol.RoleUser {
					at, sent := sentAt(m.ID)
					merged, keep := h.mergeUserLocked(m, at, sent)
					if !keep {
						continue
					}
					e = protocol.MessageUpserted(merged)
				}
			}
		}
		out = append(out, e)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return h.appendLocked(out...)
}

// mergeUserLocked decides what of a translator upsert of user message m is
// journaled (see upsertUser). Callers hold mu.
func (h *hub) mergeUserLocked(m protocol.Message, sentAt time.Time, sent bool) (protocol.Message, bool) {
	if m.ClientID != "" {
		if st := h.sends[m.ClientID]; st != nil && st.messageID != m.ID {
			return m, false
		}
	}
	j, ok := h.users[m.ID]
	if !ok {
		_, known := h.msgTimes[m.ID]
		return m, !known
	}
	if h.cancels[m.ID] || (j.State == m.State && j.CanSteer == m.CanSteer) {
		return m, false
	}
	if sent && m.State == protocol.StateComplete && (j.State == protocol.StateQueued || j.State == protocol.StateSteering) {
		j.CreatedAt = sentAt
	}
	j.State, j.CanSteer = m.State, m.CanSteer
	return j, true
}

// journaledAs returns the id of the user message journaled for clientID
// ("" if none).
func (h *hub) journaledAs(clientID string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if st := h.sends[clientID]; st != nil {
		return st.messageID
	}
	return ""
}

// claimSend decides what a send frame with clientID does. It returns
// (state, true) when the caller must journal and submit the message (a new
// send, or a retry of a failed one), and (state, false) when it is a
// duplicate that only gets its ack again.
func (h *hub) claimSend(clientID, messageID string, now time.Time) (sendState, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	st := h.sends[clientID]
	switch {
	case st == nil:
		st = &sendState{status: sendSubmitting, messageID: messageID, createdAt: now}
		h.sends[clientID] = st
		return *st, true
	case st.status == sendFailed:
		st.status = sendSubmitting
		return *st, true
	}
	return *st, false
}

// finishSend records the outcome of a submission.
func (h *hub) finishSend(clientID string, status sendStatus) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if st := h.sends[clientID]; st != nil {
		st.status = status
	}
}

// releaseSend forgets a claim whose message never made it into the journal.
func (h *hub) releaseSend(clientID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if st := h.sends[clientID]; st != nil && st.status == sendSubmitting {
		if _, journaled := h.msgTimes[st.messageID]; journaled {
			st.status = sendFailed
		} else {
			delete(h.sends, clientID)
		}
	}
}
