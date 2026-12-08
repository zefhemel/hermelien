package server

import (
	"context"
	"strings"
	"time"

	"hermelien/internal/hermes"
	"hermelien/internal/protocol"
	"hermelien/internal/translate"
)

// reconcileMessages is how many of the latest transcript messages a
// reconcile reads.
const reconcileMessages = 50

// gap is what was known when events went missing (see reconcile).
type gap struct {
	// open are the replies streaming at the gap.
	open []translate.OpenTurn
	// resumed: the session's state at the resume after the gap (nil for a
	// resync without a resume).
	resumed *hermes.ResumeSnapshot
}

// gapAt captures the replies streaming at a gap; call it from pump, before
// later events close them.
func gapAt(a *agent, resumed *hermes.ResumeSnapshot) gap {
	return gap{open: a.tr.OpenTurns(), resumed: resumed}
}

// reconcileLater runs reconcile in the background (it reads the transcript
// from Hermes, so it must not hold up the event pump), one at a time per
// agent.
func (s *Server) reconcileLater(a *agent, g gap) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		a.reconcileMu.Lock()
		defer a.reconcileMu.Unlock()
		s.reconcile(s.ctx, a, g)
	}()
}

// reconcile brings the journal up to date with the Bot Chat's transcript
// after events were missed (the replay ring moved on, the replay epoch
// changed, Hermelien was not running): docs/hermes-protocol-notes.md row 7,
// "refetch via session.transcript instead of replaying".
//
//   - A reply that was streaming at the gap and is finished in the
//     transcript (a newer assistant message that starts with what streamed)
//     completes with its final text. One the session no longer runs nor
//     queues, and that the transcript lacks, fails.
//   - The transcript is read as turns: a user message and the assistant
//     messages after it. A user message the journal lacks (a prompt typed
//     in Hermes Desktop or the CLI during the gap) is journaled, under its
//     transcript id, with its replies. So are the replies of a journaled
//     prompt that has no finished reply in the journal (its reply came
//     during the gap). Replies of a turn the journal has are not: the
//     transcript splits a reply around its tool calls, the journal does not.
func (s *Server) reconcile(ctx context.Context, a *agent, g gap) {
	agentID := a.id
	if !s.hasMessagesFor(agentID) {
		return // an empty chat is backfilled instead
	}
	hctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	raw, err := a.port.History(hctx, "", reconcileMessages)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			s.log.Warn("reconciling with the transcript failed", "agent", agentID, "err", err)
		}
		return
	}
	rows := translate.FromHistory(agentID, raw)
	used := make([]bool, len(rows))

	// Journal the settled replies first: they count as the journal's below.
	n := 0
	a.commit(s, func(tr *translate.Translator) []protocol.Event {
		var events []protocol.Event
		pending := map[string]bool{}
		if g.resumed != nil {
			for _, adm := range g.resumed.Pending {
				pending[adm.AdmissionID] = true
			}
		}
		for _, t := range g.open {
			if pending[t.AdmissionID] {
				continue // still running or queued: its events keep coming
			}
			found := -1
			prefix := strings.TrimSpace(t.Text)
			for i, m := range rows {
				if !used[i] && m.Role == protocol.RoleAgent && !m.CreatedAt.Before(t.CreatedAt.Add(-2*time.Second)) &&
					strings.HasPrefix(strings.TrimSpace(m.Text), prefix) {
					found = i
					break
				}
			}
			switch {
			case found >= 0:
				used[found] = true
				events = append(events, tr.Settle(t.AdmissionID, rows[found].Text)...)
			case g.resumed != nil:
				events = append(events, tr.Abandon(t.AdmissionID)...)
			}
		}
		n = len(events)
		return events
	})

	ok := true
	a.commit(s, func(*translate.Translator) []protocol.Event {
		snap, err := s.j.Snapshot(snapshotPerAgent)
		if err != nil {
			s.log.Error("reading the journal failed", "err", err)
			ok = false
			return nil
		}
		events := s.transcriptGaps(agentID, rows, used, snap)
		n += len(events)
		return events
	})
	if ok && n > 0 {
		s.log.Info("reconciled the chat with the transcript", "agent", agentID, "events", n)
	}
}

// transcriptGaps is what reconcile journals from the transcript rows not
// used to settle replies: the user messages the journal lacks, and the
// replies of turns whose finished reply the journal lacks (see reconcile).
// snap is the journal as it is now.
func (s *Server) transcriptGaps(agentID string, rows []protocol.Message, used []bool, snap protocol.Snapshot) []protocol.Event {
	var events []protocol.Event
	var users, replies []time.Time // journaled, by CreatedAt
	for _, m := range snap.Messages {
		if m.AgentID != agentID {
			continue
		}
		switch {
		case m.Role == protocol.RoleUser:
			// Only messages that were sent bound a turn: a waiting or
			// cancelled one (in Hermes's queue, or never run) would split
			// the window of the turn it sits in.
			if m.State == protocol.StateComplete || m.State == protocol.StateFailed {
				users = append(users, m.CreatedAt)
			}
		case m.State != protocol.StateStreaming:
			replies = append(replies, m.CreatedAt)
		}
	}
	// answered reports whether a finished reply is journaled after the user
	// message journaled at u and before the next journaled user message.
	answered := func(u time.Time) bool {
		next := time.Time{}
		for _, t := range users {
			if t.After(u) && (next.IsZero() || t.Before(next)) {
				next = t
			}
		}
		for _, t := range replies {
			if !t.Before(u) && (next.IsZero() || t.Before(next)) {
				return true
			}
		}
		return false
	}
	known := false // the current turn's replies are journaled
	inTurn := false
	for i, m := range rows {
		if m.Role == protocol.RoleUser {
			inTurn = true
			id := m.ID
			if m.ClientID != "" {
				if as := s.idx.journaledAs(m.ClientID); as != "" {
					id = as
				}
			}
			at, ok := s.idx.messageTime(id)
			if !ok {
				events = append(events, protocol.MessageUpserted(m))
				known = false
				continue
			}
			known = answered(at)
			continue
		}
		// An assistant message older than the window's first prompt
		// belongs to a turn the journal had long before the gap.
		if used[i] || !inTurn || known || s.idx.hasMessage(m.ID) || s.idx.knownReply(agentID, m.Text) {
			continue
		}
		events = append(events, protocol.MessageUpserted(m))
	}
	return events
}

// settleStaleWaiting completes the journaled waiting messages (queued or
// steering) that a resume after a gap no longer lists as pending: they ran
// (or were steered in) while events were missed, say while Hermelien was
// down, when no translator followed them. As the translator does for the
// ones it follows, a message gone across a gap counts as sent. Call after
// the resume's own events are journaled, with the agent's mu held.
func (s *Server) settleStaleWaiting(agentID string, pending []hermes.PendingAdmission) []protocol.Event {
	listed := map[string]bool{}
	for _, p := range pending {
		if p.InputID != "" {
			listed[p.InputID] = true
		}
	}
	var events []protocol.Event
	for _, m := range s.idx.staleWaiting(agentID, listed) {
		m.State, m.CanSteer = protocol.StateComplete, false
		events = append(events, protocol.MessageUpserted(m))
	}
	return events
}
