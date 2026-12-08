package translate

import (
	"sort"
	"strings"
	"time"
	"unicode/utf16"

	"hermelien/internal/hermes"
	"hermelien/internal/protocol"
)

// segmentSeparator joins the text segments of one turn (an assistant turn
// that writes, calls tools, then writes again).
const segmentSeparator = "\n\n"

// finishedMemory bounds how many finished admissions are remembered to drop
// re-delivered events of a turn that already completed.
const finishedMemory = 256

// turn is the agent reply of one Hermes admission. It is live while it
// streams; an ended one is only remembered (its message is dropped).
type turn struct {
	msg      protocol.Message
	units    int // UTF-16 length of msg.Text
	segment  int // current Hermes segment
	segUnits int // UTF-16 units of the current segment already applied
	boundary bool
	done     bool // the reply ended
}

func (tr *turn) ended() bool { return tr.done }

// turnEnded reports whether the turn of admissionID is known to have ended
// (its re-delivered events are dropped).
func (t *Translator) turnEnded(admissionID string) bool {
	tr, ok := t.turns.get(admissionID)
	return ok && tr.ended()
}

// turnKnown reports whether the turn of admissionID is open or ended.
func (t *Translator) turnKnown(admissionID string) bool {
	_, ok := t.turns.get(admissionID)
	return ok
}

// turnsOpen reports whether any turn is still streaming.
func (t *Translator) turnsOpen() bool {
	for _, tr := range t.turns.each {
		if !tr.ended() {
			return true
		}
	}
	return false
}

// ensureTurn is the open turn of admissionID, opened here if needed (joined
// mid-turn: a restart, a resync). Opening it sends its waiting message (if
// any) and returns the reply's first (streaming) upsert.
func (t *Translator) ensureTurn(adm string) (*turn, []protocol.Event) {
	if tr, ok := t.turns.live(adm); ok {
		return tr, nil
	}
	events := t.sendInput(adm)
	tr, up := t.open(adm)
	return tr, append(events, up)
}

// endTurn ends the open turn of adm (nothing if it is not open): complete,
// with text unless it is "", or failed. Its checklist task ends with it, and
// the status goes idle when no turn is left.
func (t *Translator) endTurn(adm, text string, failed bool) []protocol.Event {
	tr, ok := t.turns.live(adm)
	if !ok {
		return nil
	}
	if text != "" {
		tr.msg.Text = text
	}
	tr.msg.State = protocol.StateComplete
	if failed {
		tr.msg.State = protocol.StateFailed
	}
	events := []protocol.Event{t.close(adm, tr)}
	events = append(events, t.endTurnTask(adm, failed)...)
	if !t.turnsOpen() {
		events = t.setStatus(events, StatusIdle)
	}
	return events
}

// open starts tracking a turn and returns it with its first (streaming)
// upsert.
func (t *Translator) open(admissionID string) (*turn, protocol.Event) {
	tr := &turn{msg: protocol.Message{
		ID:        MessageIDForAdmission(admissionID),
		AgentID:   t.agentID,
		Role:      protocol.RoleAgent,
		State:     protocol.StateStreaming,
		CreatedAt: t.now().UTC(),
	}}
	t.turns.add(admissionID, tr)
	t.latest = admissionID
	return tr, protocol.MessageUpserted(tr.snapshot())
}

// close ends a turn and returns its final upsert.
func (t *Translator) close(admissionID string, tr *turn) protocol.Event {
	// Steps still running when the reply ended are over too.
	for i := range tr.msg.Activity {
		if tr.msg.Activity[i].State == protocol.StepRunning {
			tr.msg.Activity[i].State = protocol.StepDone
			if tr.msg.State == protocol.StateFailed {
				tr.msg.Activity[i].State = protocol.StepFailed
			}
		}
	}
	ev := protocol.MessageUpserted(tr.snapshot())
	*tr = turn{done: true} // only remembered from here on
	t.turns.end(admissionID)
	return ev
}

// OpenTurn is a reply still streaming (see OpenTurns).
type OpenTurn struct {
	AdmissionID string
	Text        string // streamed so far
	CreatedAt   time.Time
}

// OpenTurns lists the replies still streaming, oldest first.
func (t *Translator) OpenTurns() []OpenTurn {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := []OpenTurn{}
	for adm, tr := range t.turns.each {
		if !tr.ended() {
			out = append(out, OpenTurn{AdmissionID: adm, Text: tr.msg.Text, CreatedAt: tr.msg.CreatedAt})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].AdmissionID < out[j].AdmissionID
	})
	return out
}

// Settle completes a reply still streaming with its final text, found in the
// transcript after its message.complete was missed (a gap). Nothing if the
// turn is not open.
func (t *Translator) Settle(admissionID, text string) []protocol.Event {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.endTurn(admissionID, text, false)
}

// Abandon fails a reply still streaming that the session no longer runs nor
// queues and that the transcript does not have (it was interrupted while
// events were missed). Nothing if the turn is not open.
func (t *Translator) Abandon(admissionID string) []protocol.Event {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.endTurn(admissionID, "", true)
}

// snapshot is the turn's message with its own copy of the activity, so a
// returned event never changes when later steps update the turn.
func (tr *turn) snapshot() protocol.Message {
	m := tr.msg
	if m.Activity != nil {
		m.Activity = append([]protocol.Step(nil), m.Activity...)
	}
	return m
}

// applyTool records a tool call starting or finishing. It reports whether the
// activity changed (a re-sent start does not).
func (tr *turn) applyTool(p hermes.ToolCall) bool {
	i := -1
	for j, s := range tr.msg.Activity {
		if s.ID == p.ID {
			i = j
			break
		}
	}
	if !p.Done {
		if i >= 0 {
			return false
		}
		tr.msg.Activity = append(tr.msg.Activity, protocol.Step{
			ID: p.ID, Tool: p.Name, Detail: shortDetail(p.Context), State: protocol.StepRunning,
		})
		return true
	}
	if i < 0 {
		tr.msg.Activity = append(tr.msg.Activity, protocol.Step{ID: p.ID, Tool: p.Name, Detail: shortDetail(p.Context)})
		i = len(tr.msg.Activity) - 1
	}
	s := &tr.msg.Activity[i]
	s.State = protocol.StepDone
	if p.Failed {
		s.State = protocol.StepFailed
	}
	if p.DurationS != nil && *p.DurationS > 0 {
		s.DurationMs = max(1, int64(*p.DurationS*1000+0.5))
	}
	return true
}

// applyDelta appends the new part of a Hermes delta to the message text and
// returns it as a live delta. Hermes may re-send a chunk; offsets within a
// segment say what was already sent, so overlaps are trimmed.
func (tr *turn) applyDelta(p hermes.MessageDelta) (protocol.Live, bool) {
	if p.Boundary {
		tr.boundary = true
		return protocol.Live{}, false
	}
	switch {
	case p.Segment < tr.segment:
		return protocol.Live{}, false // a stale chunk of an earlier segment
	case p.Segment > tr.segment || tr.boundary:
		tr.segment, tr.segUnits, tr.boundary = p.Segment, 0, false
	}
	chunk := utf16.Encode([]rune(p.Text))
	if p.Offset != nil {
		skip := tr.segUnits - *p.Offset
		if skip >= len(chunk) {
			return protocol.Live{}, false
		}
		if skip > 0 {
			chunk = chunk[skip:]
		}
		// A gap (offset beyond what we have) is appended anyway; the
		// complete message carries the authoritative text.
	}
	if len(chunk) == 0 {
		return protocol.Live{}, false
	}
	delta := string(utf16.Decode(chunk))
	tr.segUnits += len(chunk)
	if tr.units == 0 {
		// Hermes may open the text after a tool call with blank lines that the
		// final text does not have.
		if delta = strings.TrimLeft(delta, "\r\n"); delta == "" {
			return protocol.Live{}, false
		}
	} else if tr.segUnits == len(chunk) {
		delta = segmentSeparator + delta
	}
	l := protocol.Live{MessageID: tr.msg.ID, Offset: tr.units, Delta: delta}
	tr.msg.Text += delta
	tr.units += len(utf16.Encode([]rune(delta)))
	return l, true
}
