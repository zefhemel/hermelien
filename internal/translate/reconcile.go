package translate

import (
	"sort"
	"strings"
	"time"

	"hermelien/internal/hermes"
	"hermelien/internal/protocol"
)

// JournalView is what ReconcileGap reads of one agent's journal. Its answers
// are taken as of the call: the events ReconcileGap returns are not in it.
type JournalView interface {
	// SentUserAt is the journaled CreatedAt of user message msgID, false
	// if it is not journaled.
	SentUserAt(msgID string) (time.Time, bool)
	// ReplyKnown reports whether a finished chat reply with this text
	// (trimmed) is journaled.
	ReplyKnown(text string) bool
	// AnsweredBetween reports whether a reply (a chat agent message that
	// is neither streaming nor silent) is journaled with CreatedAt in
	// [from, to); a zero to is open-ended.
	AnsweredBetween(from, to time.Time) bool
	// NextSentUser is the earliest CreatedAt after after of a user message
	// journaled sent (complete or failed): waiting and cancelled ones do
	// not bound a turn.
	NextSentUser(after time.Time) (time.Time, bool)
	// HasMessage reports whether message id is journaled.
	HasMessage(id string) bool
	// MachineRowAt is the journaled CreatedAt of another copy of machine
	// row m (a message with a Kind): one with the same kind, title and
	// text, another id, journaled within 15 minutes of m. False if none.
	MachineRowAt(m protocol.Message) (time.Time, bool)
}

// GapMark is what a translator knew at a gap: the replies streaming then.
// Take it (GapMark) when the gap is noticed, before later events close them,
// and hand it to ReconcileGap.
type GapMark struct {
	open []openTurn
}

// openTurn is a reply streaming at a gap.
type openTurn struct {
	admissionID string
	text        string // streamed so far
	createdAt   time.Time
}

// GapMark records the replies streaming now, oldest first.
func (t *Translator) GapMark() GapMark {
	t.mu.Lock()
	defer t.mu.Unlock()
	var open []openTurn
	for adm, tr := range t.turns.each {
		if !tr.ended() {
			open = append(open, openTurn{admissionID: adm, text: tr.msg.Text, createdAt: tr.msg.CreatedAt})
		}
	}
	sort.Slice(open, func(i, j int) bool {
		if !open[i].createdAt.Equal(open[j].createdAt) {
			return open[i].createdAt.Before(open[j].createdAt)
		}
		return open[i].admissionID < open[j].admissionID
	})
	return GapMark{open: open}
}

// endedReply is a reply ReconcileGap ended: it counts as journaled for the
// rest of the reconcile.
type endedReply struct {
	text      string
	createdAt time.Time
}

// ReconcileGap brings the journal up to date with the Bot Chat's transcript
// after events were missed (the replay ring moved on, the replay epoch
// changed, Hermelien was not running): docs/hermes-protocol-notes.md row 7,
// "refetch via session.transcript instead of replaying". rows are the latest
// transcript messages (FromHistory), oldest first; steers the ids of those
// that are steers (Steers); pending the admissions the resume after the gap
// lists as running or queued (nil for a resync without a resume); mark what
// was streaming at the gap; view the journal now.
//
//   - A reply that was streaming at the gap and is finished in the
//     transcript (a newer assistant message that starts with what streamed)
//     completes with its final text. One the session no longer runs nor
//     queues, and that the transcript lacks, fails (only with a resume).
//   - The transcript is read as turns: a user message and the assistant
//     messages after it. A user message the journal lacks (a prompt typed
//     in Hermes Desktop or the CLI during the gap) is journaled, under its
//     transcript id, with its replies. So are the replies of a journaled
//     prompt that has no finished reply in the journal (its reply came
//     during the gap). Replies of a turn the journal has are not: the
//     transcript splits a reply around its tool calls, the journal does not.
//   - A steer is handed to the running turn, so it sits among that turn's
//     replies and starts no turn: one the journal lacks (typed in another
//     app) is journaled, and the turn's replies stay as known or unknown as
//     they were.
//   - A compaction notice (Hermes summarized what came before it) is no
//     reply: it settles nothing, answers no turn, and is journaled if the
//     journal lacks it, inside a known turn too.
//
// The replies settled here come first, and count as journaled for the
// transcript's turns.
func (t *Translator) ReconcileGap(rows []protocol.Message, steers map[string]bool, pending map[string]bool, mark GapMark, view JournalView) []protocol.Event {
	t.mu.Lock()
	defer t.mu.Unlock()
	used := make([]bool, len(rows))
	events, ended := t.settleGap(rows, used, pending, mark)
	return append(events, transcriptGaps(rows, used, steers, gapView{view, ended})...)
}

// Steers is the set of message ids (as FromHistory gives them) of the
// transcript rows that are steers: the owner's words handed to the running
// turn, from Hermelien or another app.
func Steers(msgs []hermes.RawMessage) map[string]bool {
	out := map[string]bool{}
	for _, m := range msgs {
		if m.Role == "user" && m.DisplayKind == "steer" {
			out[historyPrefix+m.ID] = true
		}
	}
	return out
}

// settleGap ends the replies streaming at the gap that are no longer pending
// (see ReconcileGap), marking the transcript rows it settles them with as
// used. It returns their events and the replies it ended.
func (t *Translator) settleGap(rows []protocol.Message, used []bool, pending map[string]bool, mark GapMark) ([]protocol.Event, []endedReply) {
	var events []protocol.Event
	var ended []endedReply
	for _, o := range mark.open {
		if pending[o.admissionID] {
			continue // still running or queued: its events keep coming
		}
		found := -1
		prefix := strings.TrimSpace(o.text)
		for i, m := range rows {
			if !used[i] && m.Role == protocol.RoleAgent && m.Kind == "" && !m.CreatedAt.Before(o.createdAt.Add(-2*time.Second)) &&
				strings.HasPrefix(strings.TrimSpace(m.Text), prefix) {
				found = i
				break
			}
		}
		var text string
		switch {
		case found >= 0:
			used[found] = true
			text = rows[found].Text
		case pending != nil:
		default:
			continue
		}
		tr, ok := t.turns.live(o.admissionID)
		if !ok {
			continue
		}
		e := endedReply{text: tr.msg.Text, createdAt: tr.msg.CreatedAt}
		if text != "" {
			e.text = text
		}
		ended = append(ended, e)
		events = append(events, t.endTurn(o.admissionID, text, found < 0 || rows[found].State == protocol.StateFailed)...)
	}
	return events, ended
}

// gapView is the journal with the replies settleGap ended added.
type gapView struct {
	JournalView
	ended []endedReply
}

func (v gapView) ReplyKnown(text string) bool {
	if v.JournalView.ReplyKnown(text) {
		return true
	}
	for _, e := range v.ended {
		if e.text != "" && strings.TrimSpace(e.text) == strings.TrimSpace(text) {
			return true
		}
	}
	return false
}

// answered reports whether a finished reply is journaled after the user
// message journaled at u and before the next journaled sent user message.
func (v gapView) answered(u time.Time) bool {
	next, _ := v.NextSentUser(u)
	if v.AnsweredBetween(u, next) {
		return true
	}
	for _, e := range v.ended {
		if !e.createdAt.Before(u) && (next.IsZero() || e.createdAt.Before(next)) {
			return true
		}
	}
	return false
}

// transcriptGaps is what ReconcileGap journals from the transcript rows not
// used to settle replies: the user messages the journal lacks, and the
// replies of turns whose finished reply the journal lacks. A steer starts
// no turn.
func transcriptGaps(rows []protocol.Message, used []bool, steers map[string]bool, view gapView) []protocol.Event {
	var events []protocol.Event
	known := false // the current turn's replies are journaled
	inTurn := false
	for i, m := range rows {
		if m.Role == protocol.RoleUser && steers[m.ID] {
			if _, ok := journaledUser(m, view); !ok {
				events = append(events, protocol.MessageUpserted(m))
			}
			continue
		}
		if m.Role == protocol.RoleUser {
			inTurn = true
			at, ok := journaledUser(m, view)
			if !ok {
				events = append(events, protocol.MessageUpserted(m))
				known = false
				continue
			}
			known = view.answered(at)
			continue
		}
		// An agent notice (a compaction marker) is no reply: journaled
		// once, known turn or not, the turn's state untouched.
		if m.Kind != "" {
			if inTurn && !view.HasMessage(m.ID) {
				events = append(events, protocol.MessageUpserted(m))
			}
			continue
		}
		// An assistant message older than the window's first prompt
		// belongs to a turn the journal had long before the gap.
		if used[i] || !inTurn || known || view.HasMessage(m.ID) || view.ReplyKnown(m.Text) {
			continue
		}
		events = append(events, protocol.MessageUpserted(m))
	}
	return events
}

// journaledUser is the journaled time of transcript user message m: under
// the id Hermelien journals its clientId's messages with, else its own, else
// (a machine row, such as a report) its live copy's.
func journaledUser(m protocol.Message, view JournalView) (time.Time, bool) {
	if m.ClientID != "" {
		if at, ok := view.SentUserAt(UserMessageID(m.ClientID)); ok {
			return at, true
		}
	}
	if at, ok := view.SentUserAt(m.ID); ok {
		return at, true
	}
	if m.Kind != "" {
		return view.MachineRowAt(m)
	}
	return time.Time{}, false
}
