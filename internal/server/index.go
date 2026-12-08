package server

import (
	"container/list"
	"hash/fnv"
	"sort"
	"strings"
	"sync"
	"time"

	"hermelien/internal/protocol"
	"hermelien/internal/translate"
)

// Memory bounds of the index. userWindow and sendMemory are global, across
// all agents; replyMemory is per agent. The translator follows a user
// message only while Hermes lists it, and a client retries only its unacked
// sends, so the user window and send states are needed only for recent
// messages. Which id a clientId was journaled under (transcript copies, in
// history pages and reconciles) is not bounded: past sendMemory it falls
// back to msgTimes (see journaledAsLocked).
const (
	// userWindow is how many user messages past waiting are remembered,
	// across all agents (merging the translator's later news of them,
	// sentUserAt).
	userWindow = 2000
	// sendMemory is how many sends' states are remembered by clientId,
	// across all agents (idempotency of a resend).
	sendMemory = 2000
	// replyMemory is how many finished reply texts are remembered per agent
	// (a reconcile recognizing replies it already has).
	replyMemory = 2000
	// turnMemory is how many of an agent's newest messages (by CreatedAt)
	// a reconcile sees as turn bounds and replies: as many as a snapshot
	// carries.
	turnMemory = snapshotPerAgent
)

// msgIndex is the read model of the journal: what the server looks up about
// journaled messages, statuses and sends. hub.appendLocked indexes every
// journaled event, under hub.mu, so a decision taken from the index under
// hub.mu holds until its append (see hub.upsertUser).
//
// Locking: mu is a leaf. It is taken alone or under hub.mu (lock order
// agent.mu → hub.mu → msgIndex.mu), and nothing else is locked while it is
// held (hub.upsertUser asks the translator before it takes mu).
type msgIndex struct {
	mu sync.Mutex
	// msgTimes is the CreatedAt of every journaled message (history paging
	// before a live message id, whether a message is journaled).
	msgTimes map[string]time.Time
	// agentMsgs counts journaled messages per agent.
	agentMsgs map[string]int
	// users is every waiting user message (queued or steering) as last
	// journaled, by id; recent the newest userWindow other user messages,
	// across agents.
	// A translator upsert of either is journaled only if it changes its
	// state (see upsertUser).
	users  map[string]protocol.Message
	recent *fifo[string, recentUser]
	// sends tracks the newest sendMemory user sends by clientId, across
	// agents (idempotency).
	sends *fifo[string, *sendState]
	// cancels are the waiting user messages Hermelien itself cancelled in
	// Hermes's queue, until they are journaled cancelled (then the recent
	// window remembers it): final, Hermes's later news of them changes
	// nothing.
	cancels map[string]bool
	// statuses is each agent's latest journaled status line.
	statuses map[string]string
	// agentTexts holds a hash of each agent's newest finished replies'
	// texts: a reconcile with the transcript after a gap recognizes replies
	// it already has (see Server.reconcile).
	agentTexts map[string]*fifo[uint64, struct{}]
	// turnMarks holds each agent's newest turnMemory messages (by
	// CreatedAt) as turn marks, by id: the sent user messages that bound a
	// turn and the finished replies that answer it (see journalView).
	turnMarks map[string]map[string]turnMark
}

// turnMark is a journaled message as a reconcile reads turns from it.
type turnMark struct {
	createdAt time.Time
	// sentUser: a user message journaled complete or failed (a waiting or
	// cancelled one does not bound a turn).
	sentUser bool
	// reply: an agent message not streaming.
	reply bool
}

// recentUser is a user message past waiting, as last journaled.
type recentUser struct {
	msg protocol.Message
	// cancelledHere: Hermelien cancelled it (final).
	cancelledHere bool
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

func newMsgIndex() *msgIndex {
	return &msgIndex{
		msgTimes:   map[string]time.Time{},
		agentMsgs:  map[string]int{},
		users:      map[string]protocol.Message{},
		recent:     newFifo[string, recentUser](userWindow),
		sends:      newFifo[string, *sendState](sendMemory),
		cancels:    map[string]bool{},
		statuses:   map[string]string{},
		agentTexts: map[string]*fifo[uint64, struct{}]{},
		turnMarks:  map[string]map[string]turnMark{},
	}
}

func textHash(s string) uint64 {
	h := fnv.New64a()
	h.Write([]byte(strings.TrimSpace(s)))
	return h.Sum64()
}

func waitingState(state protocol.MessageState) bool {
	return state == protocol.StateQueued || state == protocol.StateSteering
}

// index records a journaled message.
func (x *msgIndex) index(m protocol.Message) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if _, seen := x.msgTimes[m.ID]; !seen {
		x.agentMsgs[m.AgentID]++
	}
	x.msgTimes[m.ID] = m.CreatedAt
	x.markTurn(m)
	if m.Role == protocol.RoleAgent && m.State != protocol.StateStreaming && m.Text != "" {
		texts := x.agentTexts[m.AgentID]
		if texts == nil {
			texts = newFifo[uint64, struct{}](replyMemory)
			x.agentTexts[m.AgentID] = texts
		}
		texts.put(textHash(m.Text), struct{}{})
	}
	if m.Role != protocol.RoleUser {
		return
	}
	prev, hadRecent := x.recent.get(m.ID)
	if waitingState(m.State) {
		if hadRecent {
			if prev.cancelledHere {
				x.cancels[m.ID] = true
			}
			x.recent.delete(m.ID)
		}
		x.users[m.ID] = m
	} else {
		delete(x.users, m.ID)
		x.recent.put(m.ID, recentUser{msg: m, cancelledHere: x.cancels[m.ID] || (hadRecent && prev.cancelledHere)})
		delete(x.cancels, m.ID)
	}
	if m.ClientID != "" {
		st, ok := x.sends.get(m.ClientID)
		if !ok {
			st = &sendState{status: sendDone, messageID: m.ID, createdAt: m.CreatedAt}
			x.sends.put(m.ClientID, st)
		}
		if m.State == protocol.StateFailed && st.status != sendSubmitting {
			st.status = sendFailed
		}
	}
}

// markTurn records m among its agent's turn marks, dropping the oldest (by
// CreatedAt) past turnMemory. Callers hold mu.
func (x *msgIndex) markTurn(m protocol.Message) {
	marks := x.turnMarks[m.AgentID]
	if marks == nil {
		marks = map[string]turnMark{}
		x.turnMarks[m.AgentID] = marks
	}
	marks[m.ID] = turnMark{
		createdAt: m.CreatedAt,
		sentUser:  m.Role == protocol.RoleUser && (m.State == protocol.StateComplete || m.State == protocol.StateFailed),
		reply:     m.Role != protocol.RoleUser && m.State != protocol.StateStreaming,
	}
	if len(marks) <= turnMemory {
		return
	}
	oldest, first := "", true
	for id, mk := range marks {
		if first || mk.createdAt.Before(marks[oldest].createdAt) {
			oldest, first = id, false
		}
	}
	delete(marks, oldest)
}

// view is agentID's journal as a reconcile reads it.
func (x *msgIndex) view(agentID string) translate.JournalView {
	return journalView{x: x, agentID: agentID}
}

// journalView is msgIndex as translate.JournalView for one agent.
type journalView struct {
	x       *msgIndex
	agentID string
}

// SentUserAt reads the recent window of sent user messages, then any
// journaled message (a waiting or cancelled one too).
func (v journalView) SentUserAt(msgID string) (time.Time, bool) {
	if at, ok := v.x.sentUserAt(msgID); ok {
		return at, true
	}
	return v.x.messageTime(msgID)
}

func (v journalView) ReplyKnown(text string) bool { return v.x.knownReply(v.agentID, text) }

func (v journalView) HasMessage(id string) bool { return v.x.hasMessage(id) }

func (v journalView) AnsweredBetween(from, to time.Time) bool {
	v.x.mu.Lock()
	defer v.x.mu.Unlock()
	for _, mk := range v.x.turnMarks[v.agentID] {
		if mk.reply && !mk.createdAt.Before(from) && (to.IsZero() || mk.createdAt.Before(to)) {
			return true
		}
	}
	return false
}

func (v journalView) NextSentUser(after time.Time) (time.Time, bool) {
	v.x.mu.Lock()
	defer v.x.mu.Unlock()
	var next time.Time
	for _, mk := range v.x.turnMarks[v.agentID] {
		if mk.sentUser && mk.createdAt.After(after) && (next.IsZero() || mk.createdAt.Before(next)) {
			next = mk.createdAt
		}
	}
	return next, !next.IsZero()
}

// setStatus records an agent's journaled status line.
func (x *msgIndex) setStatus(agentID, status string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.statuses[agentID] = status
}

// status is an agent's latest status line.
func (x *msgIndex) status(agentID string) string {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.statuses[agentID]
}

// hasMessagesFor reports whether any message of agentID is journaled.
func (x *msgIndex) hasMessagesFor(agentID string) bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.agentMsgs[agentID] > 0
}

// knownReply reports whether a finished agent reply with this text is
// journaled for agentID (among its newest replyMemory).
func (x *msgIndex) knownReply(agentID, text string) bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	texts := x.agentTexts[agentID]
	if texts == nil {
		return false
	}
	_, ok := texts.get(textHash(text))
	return ok
}

func (x *msgIndex) messageTime(id string) (time.Time, bool) {
	x.mu.Lock()
	defer x.mu.Unlock()
	t, ok := x.msgTimes[id]
	return t, ok
}

func (x *msgIndex) hasMessage(id string) bool {
	_, ok := x.messageTime(id)
	return ok
}

// userMessage is the user message id as last journaled (waiting, or among
// the recent window).
func (x *msgIndex) userMessage(id string) (protocol.Message, bool) {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.userLocked(id)
}

func (x *msgIndex) userLocked(id string) (protocol.Message, bool) {
	if m, ok := x.users[id]; ok {
		return m, true
	}
	r, ok := x.recent.get(id)
	return r.msg, ok
}

// sentUserAt is the time of user message id if it was sent (journaled
// complete or failed) and is in the recent window.
func (x *msgIndex) sentUserAt(id string) (time.Time, bool) {
	x.mu.Lock()
	defer x.mu.Unlock()
	r, ok := x.recent.get(id)
	if !ok || (r.msg.State != protocol.StateComplete && r.msg.State != protocol.StateFailed) {
		return time.Time{}, false
	}
	return r.msg.CreatedAt, true
}

// cancelledHere records that Hermelien cancelled user message id in Hermes's
// queue.
func (x *msgIndex) cancelledHere(id string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.cancels[id] = true
}

// staleWaiting lists agentID's user messages journaled queued or steering
// whose input id (clientId) is not in listed, leaving out sends still being
// submitted (Hermes may not list them yet).
func (x *msgIndex) staleWaiting(agentID string, listed map[string]bool) []protocol.Message {
	x.mu.Lock()
	defer x.mu.Unlock()
	var out []protocol.Message
	for _, m := range x.users {
		if m.AgentID != agentID || listed[m.ClientID] {
			continue
		}
		if st, ok := x.sends.get(m.ClientID); ok && st.status == sendSubmitting {
			continue
		}
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}

// upsertUser decides what of a translator upsert of user message m is
// journaled (see hub.upsertUser): the merged message, and whether to journal
// it. sentAt and sent are the translator's SentAt for it.
func (x *msgIndex) upsertUser(m protocol.Message, sentAt time.Time, sent bool) (protocol.Message, bool) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if m.ClientID != "" {
		if id := x.journaledAsLocked(m.ClientID); id != "" && id != m.ID {
			return m, false
		}
	}
	j, ok := x.userLocked(m.ID)
	if !ok {
		_, known := x.msgTimes[m.ID]
		return m, !known
	}
	if x.cancels[m.ID] || (j.State == m.State && j.CanSteer == m.CanSteer) {
		return m, false
	}
	if r, ok := x.recent.get(m.ID); ok && r.cancelledHere {
		return m, false
	}
	if sent && m.State == protocol.StateComplete && waitingState(j.State) {
		j.CreatedAt = sentAt
	}
	j.State, j.CanSteer = m.State, m.CanSteer
	return j, true
}

// journaledAs returns the id of the user message journaled for clientID
// ("" if none).
func (x *msgIndex) journaledAs(clientID string) string {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.journaledAsLocked(clientID)
}

// journaledAsLocked is journaledAs; callers hold mu. A clientId past
// sendMemory was journaled under UserMessageID(clientID), the id every user
// message with a clientId is journaled under (Hermelien's sends and the
// translator's prompts alike), if msgTimes has it.
func (x *msgIndex) journaledAsLocked(clientID string) string {
	if st, ok := x.sends.get(clientID); ok {
		return st.messageID
	}
	if id := translate.UserMessageID(clientID); x.hasMessageLocked(id) {
		return id
	}
	return ""
}

func (x *msgIndex) hasMessageLocked(id string) bool {
	_, ok := x.msgTimes[id]
	return ok
}

// claimSend decides what a send frame with clientID does. It returns
// (state, true) when the caller must journal and submit the message (a new
// send, or a retry of a failed one), and (state, false) when it is a
// duplicate that only gets its ack again.
func (x *msgIndex) claimSend(clientID, messageID string, now time.Time) (sendState, bool) {
	x.mu.Lock()
	defer x.mu.Unlock()
	st, ok := x.sends.get(clientID)
	switch {
	case !ok:
		st = &sendState{status: sendSubmitting, messageID: messageID, createdAt: now}
		x.sends.put(clientID, st)
		return *st, true
	case st.status == sendFailed:
		st.status = sendSubmitting
		return *st, true
	}
	return *st, false
}

// finishSend records the outcome of a submission.
func (x *msgIndex) finishSend(clientID string, status sendStatus) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if st, ok := x.sends.get(clientID); ok {
		st.status = status
	}
}

// releaseSend forgets a claim whose message never made it into the journal.
func (x *msgIndex) releaseSend(clientID string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if st, ok := x.sends.get(clientID); ok && st.status == sendSubmitting {
		if _, journaled := x.msgTimes[st.messageID]; journaled {
			st.status = sendFailed
		} else {
			x.sends.delete(clientID)
		}
	}
}

// fifo is a map that keeps its newest max entries (by last put), dropping
// the oldest. Not safe for concurrent use.
type fifo[K comparable, V any] struct {
	max   int
	byKey map[K]*list.Element
	order *list.List // of fifoEntry, oldest first
}

type fifoEntry[K comparable, V any] struct {
	key K
	val V
}

func newFifo[K comparable, V any](max int) *fifo[K, V] {
	return &fifo[K, V]{max: max, byKey: map[K]*list.Element{}, order: list.New()}
}

func (f *fifo[K, V]) get(k K) (V, bool) {
	if e, ok := f.byKey[k]; ok {
		return e.Value.(fifoEntry[K, V]).val, true
	}
	var zero V
	return zero, false
}

// put sets k to v, making it the newest entry.
func (f *fifo[K, V]) put(k K, v V) {
	if e, ok := f.byKey[k]; ok {
		e.Value = fifoEntry[K, V]{k, v}
		f.order.MoveToBack(e)
		return
	}
	f.byKey[k] = f.order.PushBack(fifoEntry[K, V]{k, v})
	for f.order.Len() > f.max {
		oldest := f.order.Front()
		delete(f.byKey, oldest.Value.(fifoEntry[K, V]).key)
		f.order.Remove(oldest)
	}
}

func (f *fifo[K, V]) delete(k K) {
	if e, ok := f.byKey[k]; ok {
		f.order.Remove(e)
		delete(f.byKey, k)
	}
}

func (f *fifo[K, V]) len() int { return len(f.byKey) }
