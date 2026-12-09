package translate

import (
	"slices"
	"strings"
	"time"

	"hermelien/internal/hermes"
	"hermelien/internal/protocol"
)

// inputMemory bounds how many user messages that left Hermes's queue are
// remembered (to emit each state once).
const inputMemory = 1000

// inputPhase is where a user message from Hermes's queue stands.
type inputPhase int

const (
	// phaseHidden: followed but not shown. Hermes listed it as queued while
	// the session was idle (an idle send is listed like this for an instant):
	// it is about to start.
	phaseHidden inputPhase = iota
	// phaseQueued: waiting behind the running turn.
	phaseQueued
	// phaseSteering: handed to the running turn, not yet taken.
	phaseSteering
	// phaseSent: it left the queue to run (terminal).
	phaseSent
	// phaseCancelled: it left the queue without running (terminal).
	phaseCancelled
)

// state is the message state a phase shows as ("" for hidden: never shown).
func (p inputPhase) state() protocol.MessageState {
	switch p {
	case phaseQueued:
		return protocol.StateQueued
	case phaseSteering:
		return protocol.StateSteering
	case phaseSent:
		return protocol.StateComplete
	case phaseCancelled:
		return protocol.StateCancelled
	}
	return ""
}

// terminal: the message left the queue; later stimuli change nothing.
func (p inputPhase) terminal() bool { return p == phaseSent || p == phaseCancelled }

// ended: the message left the queue (registry).
func (in *input) ended() bool { return in.phase.terminal() }

// waiting: shown as waiting (queued or steering).
func (p inputPhase) waiting() bool { return p == phaseQueued || p == phaseSteering }

// input is a user message from Hermes's queue.
type input struct {
	msg       protocol.Message
	phase     inputPhase
	admission string
	// sentAt is when it was witnessed leaving the queue to run (phaseSent and
	// witnessed only): its turn started, a steer was taken, or Hermes listed
	// it as started. A message sent while hidden, or only after a gap, was
	// not witnessed: when it ran is unknown.
	sentAt    time.Time
	witnessed bool
}

// inputQueue follows the prompts Hermes lists as pending (session.info, or a
// resume's snapshot; the list is always complete) as user messages, with id
// UserMessageID(input id): the id Hermelien gives its own sends (their input
// id is the clientId), so a prompt typed into the Bot Chat from another
// client (Hermes Desktop, the CLI) shows up in Hermelien too.
//
// Each message moves through inputPhase, one method per stimulus, and an
// upsert is emitted on each visible change:
//
//   - listed: Hermes lists it as queued (or steering, while handed to the
//     running turn). One first listed as queued while the session is idle is
//     hidden: it is about to start. One listed as started is sent.
//   - unlisted: it left the list. A steering message was taken (sent); a
//     hidden one was taken by Hermes (sent: not a cancel, which would undo
//     the send a client journaled); a queued one was cancelled. After a gap
//     (events missed) any of them may have run, so it is sent, keeping its
//     time.
//   - started: its turn started (sent).
//   - settled: Hermes completed its admission without running it, as
//     cancelled or steered.
//
// A message witnessed being sent takes that moment as its time, so it sits
// in the chat where it took effect: before the reply of the turn it starts
// (whose message opens just after), after the reply it steered, after the
// turn it waited behind. Automation turns (wake-ups after background work)
// and other non-typed rows are not user messages, as in the transcript; a
// scheduled job's report (an automation row) is followed by reportQueue.
type inputQueue struct {
	agentID   string
	sessionID string
	now       func() time.Time

	inputs      *registry[string, *input] // by input id
	byAdmission map[string]string         // input id by admission id
	listing     map[string]bool           // input ids in the latest listing
}

func newInputQueue(agentID, sessionID string, now func() time.Time) *inputQueue {
	q := &inputQueue{
		agentID:     agentID,
		sessionID:   sessionID,
		now:         now,
		inputs:      newRegistry[string, *input](inputMemory),
		byAdmission: map[string]string{},
	}
	q.inputs.evicted = func(id string, in *input) {
		if q.byAdmission[in.admission] == id {
			delete(q.byAdmission, in.admission)
		}
	}
	return q
}

// listed applies Hermes's complete list of pending rows. idle: the session
// runs nothing (no turn running, no reply open here). gap: events were
// missed before this list, so when a row listed as started ran is unknown
// (it keeps its time). Follow it with unlisted, for the rows that left.
func (q *inputQueue) listed(rows []hermes.PendingAdmission, idle, gap bool) []protocol.Event {
	var events []protocol.Event
	q.listing = map[string]bool{}
	for _, r := range rows {
		if r.InputID == "" || strings.TrimSpace(r.Text) == "" || r.Automation || r.DisplayKind != "" {
			continue
		}
		q.listing[r.InputID] = true
		phase := phaseQueued
		switch {
		case r.Steering:
			phase = phaseSteering
		case r.Status != "queued":
			phase = phaseSent
		}
		in, ok := q.inputs.get(r.InputID)
		if !ok {
			in = q.add(r.InputID, r.AdmissionID)
		} else if in.ended() {
			continue
		}
		if phase == phaseQueued && in.phase == phaseHidden && idle {
			in.msg.Text = r.Text
			continue
		}
		m := in.msg
		if phase == phaseSent && !gap {
			// Listed as started (not seen queued first, or reordered): sent
			// now, as started would stamp it.
			m.CreatedAt = q.now().UTC()
			in.sentAt, in.witnessed = m.CreatedAt, true
		}
		m.Text = r.Text
		m.CanSteer = phase == phaseQueued && slices.Contains(r.Controls, "steer")
		events = append(events, q.update(in, phase, m)...)
	}
	return events
}

// unlisted settles the messages the latest listing left out (see listed).
func (q *inputQueue) unlisted(gap bool) []protocol.Event {
	var events []protocol.Event
	for id, in := range q.inputs.each {
		if q.listing[id] || in.ended() {
			continue
		}
		switch {
		case gap, in.phase == phaseHidden:
			events = append(events, q.set(in, phaseSent)...)
		case in.phase == phaseSteering:
			events = append(events, q.send(in, q.now().UTC())...)
		default:
			events = append(events, q.set(in, phaseCancelled)...)
		}
	}
	q.listing = nil
	return events
}

// started: the turn of admission adm started at at, so its message (if
// any) is sent.
func (q *inputQueue) started(adm string, at time.Time) []protocol.Event {
	in := q.live(adm)
	if in == nil {
		return nil
	}
	return q.send(in, at)
}

// settled: Hermes completed admission adm, which has no turn open here, with
// outcome o (gen is its execution generation, 0 if none). It reports whether
// the completion belongs to a queued message rather than a turn: a steered
// one, or a cancelled one that is still waiting here or never ran (no
// generation). Its message (if any) is then sent or cancelled. A cancelled
// completion of a turn that ran and is not waiting here (say one stopped
// after a restart before any of its events arrived) is not handled: it ends
// that turn.
func (q *inputQueue) settled(adm string, o hermes.Outcome, gen int64) (handled bool, ev []protocol.Event) {
	in := q.live(adm)
	if o != hermes.OutcomeSteered && (o != hermes.OutcomeCancelled || (in == nil && gen != 0)) {
		return false, nil
	}
	if in == nil {
		return true, nil
	}
	if o == hermes.OutcomeSteered {
		return true, q.send(in, q.now().UTC())
	}
	return true, q.set(in, phaseCancelled)
}

// live is the message of admission adm, or nil if there is none or it is
// terminal.
func (q *inputQueue) live(adm string) *input {
	if in, ok := q.inputs.live(q.byAdmission[adm]); ok {
		return in
	}
	return nil
}

// sentAt is when the user message msgID was witnessed being sent, and false
// if it was not.
func (q *inputQueue) sentAt(msgID string) (time.Time, bool) {
	id, ok := strings.CutPrefix(msgID, userPrefix)
	if !ok {
		return time.Time{}, false
	}
	if in, ok := q.inputs.get(id); ok && in.witnessed {
		return in.sentAt, true
	}
	return time.Time{}, false
}

// known reports whether admission adm is (or was) a typed input Hermes
// listed as pending.
func (q *inputQueue) known(adm string) bool {
	_, ok := q.byAdmission[adm]
	return ok
}

// admissionOf is the admission of the user message msgID, or "" if unknown.
func (q *inputQueue) admissionOf(msgID string) string {
	id, ok := strings.CutPrefix(msgID, userPrefix)
	if !ok {
		return ""
	}
	if in, ok := q.inputs.get(id); ok {
		return in.admission
	}
	return ""
}

// add starts following the user message of input id inputID, hidden.
func (q *inputQueue) add(inputID, admissionID string) *input {
	in := &input{admission: admissionID, msg: protocol.Message{
		ID:        UserMessageID(inputID),
		AgentID:   q.agentID,
		SessionID: q.sessionID,
		ClientID:  inputID,
		Role:      protocol.RoleUser,
		CreatedAt: q.now().UTC(),
	}}
	q.inputs.add(inputID, in)
	q.byAdmission[admissionID] = inputID
	return in
}

// send moves a message to sent. One witnessed waiting takes at as its time.
func (q *inputQueue) send(in *input, at time.Time) []protocol.Event {
	m := in.msg
	if in.phase.waiting() {
		m.CreatedAt = at
		in.sentAt, in.witnessed = at, true
	}
	m.CanSteer = false
	return q.update(in, phaseSent, m)
}

// set moves a message to phase, keeping its time.
func (q *inputQueue) set(in *input, phase inputPhase) []protocol.Event {
	m := in.msg
	m.CanSteer = false
	return q.update(in, phase, m)
}

// update moves a message to phase with m (its state is the phase's),
// returning its upsert if it changed.
func (q *inputQueue) update(in *input, phase inputPhase, m protocol.Message) []protocol.Event {
	m.State = phase.state()
	in.phase = phase
	if in.ended() {
		q.inputs.end(in.msg.ClientID)
	}
	if m.Text == in.msg.Text && m.State == in.msg.State && m.CanSteer == in.msg.CanSteer {
		return nil
	}
	in.msg = m
	return []protocol.Event{protocol.MessageUpserted(m)}
}
