package server

import (
	"log/slog"
	"sync"
	"time"
	"unicode/utf16"

	"hermelien/internal/journal"
	"hermelien/internal/protocol"
)

// sinceBatch is how many journal events go into one events frame when a
// client catches up.
const sinceBatch = 1000

// snapshotPerAgent is how many recent messages per chat a snapshot carries.
const snapshotPerAgent = 200

// hub owns the journal's write side and fans journaled events and live
// deltas out to the client sessions that said hello. Every journaled event
// is indexed in idx (the read model) before it is broadcast. A session whose
// hello lacked the "chats" feature (an older client) gets the Bot Chats
// only: no entity, live delta or snapshot item with a sessionId.
//
// Ordering: appends, broadcasts and subscriptions all happen under mu, so a
// client that subscribes at cursor c receives every event after c exactly
// once (from Since, then from broadcasts), and broadcasts go out in seq
// order across agents. Lock order: agent.mu → hub.mu → translator.mu, with
// msgIndex.mu and notifier.mu leaves (see msgIndex, notifier).
type hub struct {
	j   *journal.Journal
	log *slog.Logger
	idx *msgIndex

	mu       sync.Mutex
	sessions map[*session]struct{}
	// streaming is the text streamed so far of every message still in
	// flight, so a client that joins mid-stream can catch up.
	streaming map[string]*streamState

	// notify, when set (push is on), is told every append after its
	// broadcast, with the presence of that moment. Set once in New.
	notify func(events []protocol.Event, p presence)
}

type streamState struct {
	agentID   string
	sessionID string
	text      string
	units     int // UTF-16 length of text
}

func newHub(j *journal.Journal, log *slog.Logger, idx *msgIndex) *hub {
	return &hub{
		j:         j,
		log:       log,
		idx:       idx,
		sessions:  map[*session]struct{}{},
		streaming: map[string]*streamState{},
	}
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
		h.indexMessage(m)
	}
	return snap, nil
}

// indexMessage records a journaled message. Callers hold mu.
func (h *hub) indexMessage(m protocol.Message) {
	h.idx.index(m)
	if m.State != protocol.StateStreaming {
		delete(h.streaming, m.ID)
	} else if h.streaming[m.ID] == nil {
		h.streaming[m.ID] = &streamState{agentID: m.AgentID, sessionID: m.SessionID}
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
		v, _ := e.Decode() // built in-process: never fails
		switch d := v.(type) {
		case protocol.Message:
			h.indexMessage(d)
		case protocol.Status:
			h.idx.setStatus(protocol.ChatKey(e.AgentID, d.SessionID), d.Status)
		case protocol.Agent:
			h.idx.setStatus(e.AgentID, d.Status)
		}
	}
	// Every session subscribed under mu, so it has seen all before out.
	frame := protocol.EventsFrame{Events: out, Cursor: out[len(out)-1].Seq}
	var botChats *protocol.EventsFrame // out for older clients, made once
	for s := range h.sessions {
		if s.chats {
			s.enqueue(frame)
			continue
		}
		if botChats == nil {
			botChats = &protocol.EventsFrame{Events: botChatEvents(out), Cursor: frame.Cursor}
		}
		if len(botChats.Events) > 0 {
			s.enqueue(*botChats)
		}
	}
	if h.notify != nil {
		h.notify(out, h.presenceLocked())
	}
	return out, nil
}

// live records a streaming delta and broadcasts it (never journaled).
func (h *hub) live(l protocol.Live) {
	h.mu.Lock()
	defer h.mu.Unlock()
	st := h.streaming[l.MessageID]
	if st == nil {
		st = &streamState{agentID: l.AgentID, sessionID: l.SessionID}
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
		if s.chats || l.SessionID == "" {
			s.enqueue(protocol.LiveFrame{Live: l})
		}
	}
}

// dropStreaming forgets the streaming text of chat sid of agentID (a chat
// that closed: its replies' ends come, if ever, with a reopen's replay).
func (h *hub) dropStreaming(agentID, sid string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for id, st := range h.streaming {
		if st.agentID == agentID && st.sessionID == sid {
			delete(h.streaming, id)
		}
	}
}

// toChats sends a live-only frame to the sessions that speak about chats
// (hello feature "chats").
func (h *hub) toChats(frame any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for s := range h.sessions {
		if s.chats {
			s.enqueue(frame)
		}
	}
}

// botChatEvents is events without those of chats other than the Bot Chat.
func botChatEvents(events []protocol.Event) []protocol.Event {
	out := make([]protocol.Event, 0, len(events))
	for _, e := range events {
		if e.SessionID() == "" {
			out = append(out, e)
		}
	}
	return out
}

// botChatSnapshot is snap without the entities of chats other than the
// Bot Chat.
func botChatSnapshot(snap protocol.Snapshot) protocol.Snapshot {
	out := snap
	out.Messages = keep(snap.Messages, func(m protocol.Message) bool { return m.SessionID == "" })
	out.Prompts = keep(snap.Prompts, func(p protocol.Prompt) bool { return p.SessionID == "" })
	out.Tasks = keep(snap.Tasks, func(t protocol.Task) bool { return t.SessionID == "" })
	return out
}

func keep[T any](items []T, ok func(T) bool) []T {
	out := make([]T, 0, len(items))
	for _, it := range items {
		if ok(it) {
			out = append(out, it)
		}
	}
	return out
}

// subscribe brings s up to date from cursor (events, or a snapshot when the
// cursor predates the compacted journal) and subscribes it to broadcasts.
// chats is whether its client speaks about chats (else it gets the Bot
// Chats only).
func (h *hub) subscribe(s *session, cursor int64, chats bool) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	s.chats = chats
	events, gap, err := h.j.Since(cursor, sinceBatch)
	if err != nil {
		return err
	}
	if gap {
		snap, err := h.j.Snapshot(snapshotPerAgent)
		if err != nil {
			return err
		}
		if !chats {
			snap = botChatSnapshot(snap)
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
			n := len(events)
			if !chats {
				events = botChatEvents(events)
			}
			s.enqueue(protocol.EventsFrame{Events: events, Cursor: cursor})
			if n < sinceBatch {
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
	h.sessions[s] = struct{}{}
	// Text streamed so far of in-flight messages (offset 0: the client
	// keeps what it already has and appends only the rest).
	for id, st := range h.streaming {
		if st.text != "" && (chats || st.sessionID == "") {
			s.enqueue(protocol.LiveFrame{Live: protocol.Live{AgentID: st.agentID, MessageID: id, SessionID: st.sessionID, Delta: st.text}})
		}
	}
	return nil
}

// presence is who is looking right now: whether any subscribed session is
// visible, and the devices of the visible ones (every session is given a
// device at upgrade; one without would count for any but name no device).
type presence struct {
	any     bool
	devices map[string]bool
}

// setVisible records what s's client said about its page's visibility.
func (h *hub) setVisible(s *session, visible bool) {
	h.mu.Lock()
	s.visible = visible
	h.mu.Unlock()
}

// presenceLocked is the presence of this moment. Callers hold mu.
func (h *hub) presenceLocked() presence {
	p := presence{devices: map[string]bool{}}
	for s := range h.sessions {
		if !s.visible {
			continue
		}
		p.any = true
		if s.device != "" {
			p.devices[s.device] = true
		}
	}
	return p
}

func (h *hub) remove(s *session) {
	h.mu.Lock()
	delete(h.sessions, s)
	h.mu.Unlock()
}

// upsertUser journals a translator's events, its user message upserts
// merged with what is journaled, deciding and appending under one hold of mu
// (so nothing is journaled between the decision and the append: the index
// the decision reads changes only by appends). The
// translator reports every prompt Hermes lists as pending, Hermelien's own
// sends too, which were journaled (under the same id) before they were
// submitted: their state changes (queued, steering, started, cancelled) are
// journaled, repeats are not.
//
// A user message the journal lacks is journaled as is. One journaled but no
// longer indexed (past msgIndex's recent window), one journaled under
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
			v, _ := e.Decode() // built in-process: never fails
			if m, ok := v.(protocol.Message); ok && m.Role == protocol.RoleUser {
				at, sent := sentAt(m.ID)
				merged, keep := h.idx.upsertUser(m, at, sent)
				if !keep {
					continue
				}
				e = protocol.MessageUpserted(merged)
			}
		}
		out = append(out, e)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return h.appendLocked(out...)
}
