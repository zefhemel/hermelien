package server

import (
	"hash/fnv"
	"sort"
	"strings"
	"sync"
	"time"

	"hermelien/internal/bounded"
	"hermelien/internal/protocol"
	"hermelien/internal/translate"
)

// Memory bounds of the index. userWindow and sendMemory are global, across
// all agents; replyMemory is per chat. (The index keeps what it knows per
// agent by chat key, protocol.ChatKey: an agent's Bot Chat is its agent id.) The translator follows a user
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
	// machineMemory is how many distinct machine rows (kind, title and
	// text) are remembered per agent, and machineCopies how many journaled
	// copies of each (the newest journaled).
	machineMemory = 2000
	machineCopies = 8
	// machineRowWindow is how far apart in time a live machine row and its
	// transcript copy may be journaled (see machineRowAt).
	machineRowWindow = 15 * time.Minute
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
	// agentMsgs counts journaled messages per chat (by chat key).
	agentMsgs map[string]int
	// users is every waiting user message (queued or steering) as last
	// journaled, by id; recent the newest userWindow other user messages,
	// across agents.
	// A translator upsert of either is journaled only if it changes its
	// state (see upsertUser).
	users  map[string]protocol.Message
	recent *bounded.FIFO[string, recentUser]
	// sends tracks the newest sendMemory user sends by clientId, across
	// agents (idempotency).
	sends *bounded.FIFO[string, *sendState]
	// cancels are the waiting user messages Hermelien itself cancelled in
	// Hermes's queue, until they are journaled cancelled (then the recent
	// window remembers it): final, Hermes's later news of them changes
	// nothing.
	cancels map[string]bool
	// statuses is each chat's latest journaled status line (by chat key).
	statuses map[string]string
	// agentTexts holds a hash of each agent's newest finished replies'
	// texts: a reconcile with the transcript after a gap recognizes replies
	// it already has (see Server.reconcile).
	agentTexts map[string]*bounded.FIFO[uint64, struct{}]
	// turnMarks holds each agent's newest turnMemory messages (by
	// CreatedAt) as turn marks, by id: the sent user messages that bound a
	// turn and the finished replies that answer it (see journalView).
	turnMarks map[string]map[string]turnMark
	// machineRows holds each agent's journaled live machine rows (messages
	// with a Kind, not transcript copies), by the hash of kind, title and text: a live copy and its
	// transcript copy are the same row (see machineRowAt).
	machineRows map[string]*bounded.FIFO[uint64, []machineRow]
}

// machineRow is one journaled copy of a machine row.
type machineRow struct {
	id        string
	createdAt time.Time
}

// turnMark is a journaled message as a reconcile reads turns from it.
type turnMark struct {
	createdAt time.Time
	// sentUser: a user message journaled complete or failed (a waiting or
	// cancelled one does not bound a turn).
	sentUser bool
	// reply: an agent message that answers a turn (isReply).
	reply bool
	// agentChat: an agent chat message (no Kind), streaming too: a turn
	// that has one has its reply in the journal (see journaledReplies).
	agentChat bool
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
	// here: a send frame claimed it (claimSend), not another app's message
	// journaled from Hermes's queue.
	here bool
}

func newMsgIndex() *msgIndex {
	return &msgIndex{
		msgTimes:   map[string]time.Time{},
		agentMsgs:  map[string]int{},
		users:      map[string]protocol.Message{},
		recent:     bounded.New[string, recentUser](userWindow),
		sends:      bounded.New[string, *sendState](sendMemory),
		cancels:    map[string]bool{},
		statuses:   map[string]string{},
		agentTexts: map[string]*bounded.FIFO[uint64, struct{}]{},
		turnMarks:  map[string]map[string]turnMark{},

		machineRows: map[string]*bounded.FIFO[uint64, []machineRow]{},
	}
}

func textHash(s string) uint64 {
	h := fnv.New64a()
	h.Write([]byte(strings.TrimSpace(s)))
	return h.Sum64()
}

// machineHash identifies a machine row by its kind, title and text.
func machineHash(m protocol.Message) uint64 {
	h := fnv.New64a()
	h.Write([]byte(string(m.Kind) + "\x00" + m.Title + "\x00" + m.Text))
	return h.Sum64()
}

func waitingState(state protocol.MessageState) bool {
	return state == protocol.StateQueued || state == protocol.StateSteering
}

// isReply reports whether m, an agent message, counts as a reply: a chat
// message (no Kind) that is finished and not silent.
func isReply(m protocol.Message) bool {
	return m.Kind == "" && m.State != protocol.StateStreaming && m.State != protocol.StateSilent
}

// index records a journaled message.
func (x *msgIndex) index(m protocol.Message) {
	x.mu.Lock()
	defer x.mu.Unlock()
	chat := chatOf(m)
	if _, seen := x.msgTimes[m.ID]; !seen {
		x.agentMsgs[chat]++
	}
	x.msgTimes[m.ID] = m.CreatedAt
	x.markTurn(m)
	if _, transcript := translate.HistoryRowID(m.ID); m.Kind != "" && !transcript {
		x.rememberMachineRow(m)
	}
	if m.Role == protocol.RoleAgent && isReply(m) && m.Text != "" {
		texts := x.agentTexts[chat]
		if texts == nil {
			texts = bounded.New[uint64, struct{}](replyMemory)
			x.agentTexts[chat] = texts
		}
		texts.Put(textHash(m.Text), struct{}{})
	}
	if m.Role != protocol.RoleUser {
		return
	}
	prev, hadRecent := x.recent.Get(m.ID)
	if waitingState(m.State) {
		if hadRecent {
			if prev.cancelledHere {
				x.cancels[m.ID] = true
			}
			x.recent.Delete(m.ID)
		}
		x.users[m.ID] = m
	} else {
		delete(x.users, m.ID)
		x.recent.Put(m.ID, recentUser{msg: m, cancelledHere: x.cancels[m.ID] || (hadRecent && prev.cancelledHere)})
		delete(x.cancels, m.ID)
	}
	if m.ClientID != "" {
		st, ok := x.sends.Get(m.ClientID)
		if !ok {
			st = &sendState{status: sendDone, messageID: m.ID, createdAt: m.CreatedAt}
			x.sends.Put(m.ClientID, st)
		}
		if m.State == protocol.StateFailed && st.status != sendSubmitting {
			st.status = sendFailed
		}
	}
}

// markTurn records m among its agent's turn marks, dropping the oldest (by
// CreatedAt, then the smallest id) past turnMemory. Callers hold mu.
func (x *msgIndex) markTurn(m protocol.Message) {
	marks := x.turnMarks[chatOf(m)]
	if marks == nil {
		marks = map[string]turnMark{}
		x.turnMarks[chatOf(m)] = marks
	}
	marks[m.ID] = turnMark{
		createdAt: m.CreatedAt,
		sentUser:  m.Role == protocol.RoleUser && (m.State == protocol.StateComplete || m.State == protocol.StateFailed),
		reply:     m.Role != protocol.RoleUser && isReply(m),
		agentChat: m.Role == protocol.RoleAgent && m.Kind == "",
	}
	if len(marks) <= turnMemory {
		return
	}
	oldest, first := "", true
	for id, mk := range marks {
		o := marks[oldest].createdAt
		if first || mk.createdAt.Before(o) || (mk.createdAt.Equal(o) && id < oldest) {
			oldest, first = id, false
		}
	}
	delete(marks, oldest)
}

// rememberMachineRow records journaled machine row m among its agent's
// (an upsert of a remembered id moves it). Only live copies (rep:, n:) are
// remembered: two transcript copies (r:) are two rows, never one row's
// copies. Callers hold mu.
func (x *msgIndex) rememberMachineRow(m protocol.Message) {
	rows := x.machineRows[chatOf(m)]
	if rows == nil {
		rows = bounded.New[uint64, []machineRow](machineMemory)
		x.machineRows[chatOf(m)] = rows
	}
	key := machineHash(m)
	prev, _ := rows.Get(key)
	copies := make([]machineRow, 0, len(prev)+1)
	for _, r := range prev {
		if r.id != m.ID {
			copies = append(copies, r)
		}
	}
	copies = append(copies, machineRow{id: m.ID, createdAt: m.CreatedAt})
	if len(copies) > machineCopies {
		copies = copies[len(copies)-machineCopies:]
	}
	rows.Put(key, copies)
}

// machineRowAt is the CreatedAt of a journaled live copy of machine row m: a
// live message (not a transcript copy) of m's agent with m's (non-empty) Kind, Title and Text, another
// ID, and a CreatedAt within machineRowWindow of m's; the nearest if
// several. False for a chat message or without such a copy.
func (x *msgIndex) machineRowAt(m protocol.Message) (time.Time, bool) {
	if m.Kind == "" {
		return time.Time{}, false
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	rows := x.machineRows[chatOf(m)]
	if rows == nil {
		return time.Time{}, false
	}
	copies, _ := rows.Get(machineHash(m))
	var at time.Time
	best := time.Duration(-1)
	for _, r := range copies {
		d := r.createdAt.Sub(m.CreatedAt).Abs()
		if r.id != m.ID && d <= machineRowWindow && (best < 0 || d < best) {
			at, best = r.createdAt, d
		}
	}
	return at, best >= 0
}

// view is a chat's journal (by chat key) as a reconcile reads it.
func (x *msgIndex) view(chat string) translate.JournalView {
	return journalView{x: x, chat: chat}
}

// journalView is msgIndex as translate.JournalView for one chat.
type journalView struct {
	x    *msgIndex
	chat string
}

// SentUserAt reads the recent window of sent user messages, then any
// journaled message (a waiting or cancelled one too).
func (v journalView) SentUserAt(msgID string) (time.Time, bool) {
	if at, ok := v.x.sentUserAt(msgID); ok {
		return at, true
	}
	return v.x.messageTime(msgID)
}

func (v journalView) ReplyKnown(text string) bool { return v.x.knownReply(v.chat, text) }

func (v journalView) HasMessage(id string) bool { return v.x.hasMessage(id) }

func (v journalView) MachineRowAt(m protocol.Message) (time.Time, bool) { return v.x.machineRowAt(m) }

func (v journalView) AnsweredBetween(from, to time.Time) bool {
	v.x.mu.Lock()
	defer v.x.mu.Unlock()
	for _, mk := range v.x.turnMarks[v.chat] {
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
	for _, mk := range v.x.turnMarks[v.chat] {
		if mk.sentUser && mk.createdAt.After(after) && (next.IsZero() || mk.createdAt.Before(next)) {
			next = mk.createdAt
		}
	}
	return next, !next.IsZero()
}

// chatOf is the chat key of message m.
func chatOf(m protocol.Message) string { return protocol.ChatKey(m.AgentID, m.SessionID) }

// setStatus records a chat's journaled status line (by chat key).
func (x *msgIndex) setStatus(chat, status string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.statuses[chat] = status
}

// status is a chat's latest status line (by chat key).
func (x *msgIndex) status(chat string) string {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.statuses[chat]
}

// hasMessagesFor reports whether any message of a chat (by chat key; an
// agent id is its Bot Chat) is journaled.
func (x *msgIndex) hasMessagesFor(chat string) bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.agentMsgs[chat] > 0
}

// knownReply reports whether a finished agent reply with this text is
// journaled for a chat (among its newest replyMemory).
func (x *msgIndex) knownReply(chat, text string) bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.knownReplyLocked(chat, text)
}

func (x *msgIndex) knownReplyLocked(chat, text string) bool {
	texts := x.agentTexts[chat]
	if texts == nil {
		return false
	}
	_, ok := texts.Get(textHash(text))
	return ok
}

// journaledReplies marks the transcript rows (of one chat, oldest first)
// that copy agent replies the journal has under other ids (admission ids):
// the agent chat rows of a turn whose user message is journaled and has a
// journaled agent chat message (finished or streaming) before the chat's
// next sent user message (the transcript splits a reply around its tool
// calls, the journal does not), and agent chat rows with the text of a
// known reply of that chat. A row journaled under its own id is no copy.
// A steer (steers, by row id) is handed to the running turn: it starts no
// turn, so the current turn's state carries past it.
func (x *msgIndex) journaledReplies(rows []protocol.Message, steers map[string]bool) []bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	out := make([]bool, len(rows))
	known := false // the current turn's reply is journaled
	for i, m := range rows {
		chat := chatOf(m)
		if m.Role == protocol.RoleUser && steers[m.ID] {
			continue
		}
		if m.Role == protocol.RoleUser {
			at, ok := x.userTimeLocked(m)
			known = ok && x.repliedLocked(chat, at)
			continue
		}
		if m.Role != protocol.RoleAgent || m.Kind != "" || x.hasMessageLocked(m.ID) {
			continue
		}
		out[i] = known || x.knownReplyLocked(chat, m.Text)
	}
	return out
}

// userTimeLocked is the journaled CreatedAt of transcript user row m: under
// the id its clientId was journaled as, else its own. Callers hold mu.
func (x *msgIndex) userTimeLocked(m protocol.Message) (time.Time, bool) {
	if m.ClientID != "" {
		if id := x.journaledAsLocked(m.ClientID); id != "" {
			if t, ok := x.msgTimes[id]; ok {
				return t, true
			}
		}
	}
	t, ok := x.msgTimes[m.ID]
	return t, ok
}

// repliedLocked reports whether an agent chat message of chat is among its
// turn marks at or after from and before the chat's next sent user message
// after from. Callers hold mu.
func (x *msgIndex) repliedLocked(chat string, from time.Time) bool {
	marks := x.turnMarks[chat]
	var next time.Time
	for _, mk := range marks {
		if mk.sentUser && mk.createdAt.After(from) && (next.IsZero() || mk.createdAt.Before(next)) {
			next = mk.createdAt
		}
	}
	for _, mk := range marks {
		if mk.agentChat && !mk.createdAt.Before(from) && (next.IsZero() || mk.createdAt.Before(next)) {
			return true
		}
	}
	return false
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
	r, ok := x.recent.Get(id)
	return r.msg, ok
}

// sentUserAt is the time of user message id if it was sent (journaled
// complete or failed) and is in the recent window.
func (x *msgIndex) sentUserAt(id string) (time.Time, bool) {
	x.mu.Lock()
	defer x.mu.Unlock()
	r, ok := x.recent.Get(id)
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

// staleWaiting lists a chat's user messages (by chat key) journaled queued
// or steering whose input id (clientId) is not in listed, leaving out sends
// still being submitted (Hermes may not list them yet).
func (x *msgIndex) staleWaiting(chat string, listed map[string]bool) []protocol.Message {
	x.mu.Lock()
	defer x.mu.Unlock()
	var out []protocol.Message
	for _, m := range x.users {
		if chatOf(m) != chat || listed[m.ClientID] {
			continue
		}
		if st, ok := x.sends.Get(m.ClientID); ok && st.status == sendSubmitting {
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
	if r, ok := x.recent.Get(m.ID); ok && r.cancelledHere {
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
	if st, ok := x.sends.Get(clientID); ok {
		return st.messageID
	}
	if id := translate.UserMessageID(clientID); x.hasMessageLocked(id) {
		return id
	}
	return ""
}

// sentHere reports whether clientID is a send made here (a send frame,
// claimSend), not a user message another app typed, which the index learns
// of when it is journaled.
func (x *msgIndex) sentHere(clientID string) bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	st, ok := x.sends.Get(clientID)
	return ok && st.here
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
	st, ok := x.sends.Get(clientID)
	switch {
	case !ok:
		st = &sendState{status: sendSubmitting, messageID: messageID, createdAt: now, here: true}
		x.sends.Put(clientID, st)
		return *st, true
	case st.status == sendFailed:
		st.status, st.here = sendSubmitting, true
		return *st, true
	}
	return *st, false
}

// finishSend records the outcome of a submission.
func (x *msgIndex) finishSend(clientID string, status sendStatus) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if st, ok := x.sends.Get(clientID); ok {
		st.status = status
	}
}

// releaseSend forgets a claim whose message never made it into the journal.
func (x *msgIndex) releaseSend(clientID string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if st, ok := x.sends.Get(clientID); ok && st.status == sendSubmitting {
		if _, journaled := x.msgTimes[st.messageID]; journaled {
			st.status = sendFailed
		} else {
			x.sends.Delete(clientID)
		}
	}
}
