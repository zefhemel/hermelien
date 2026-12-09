package server

import (
	"context"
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
	// mark: the replies streaming at the gap.
	mark translate.GapMark
	// resumed: the session's state at the resume after the gap (nil for a
	// resync without a resume).
	resumed *hermes.ResumeSnapshot
}

// gapAt captures the replies streaming at a gap; call it from pump, before
// later events close them.
func gapAt(a *agent, resumed *hermes.ResumeSnapshot) gap {
	return gap{mark: a.tr.GapMark(), resumed: resumed}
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
// after events were missed: it reads the latest transcript messages and
// journals what translate.ReconcileGap plans from them (settled replies,
// then the transcript's turns the journal lacks), deciding and journaling
// under one hold of the agent's lock.
func (s *Server) reconcile(ctx context.Context, a *agent, g gap) {
	agentID := a.id
	if !s.hasMessagesFor(agentID) {
		return // an empty chat is backfilled instead
	}
	hctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	raw, err := a.port.History(hctx, "", "", reconcileMessages)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			s.log.Warn("reconciling with the transcript failed", "agent", agentID, "err", err)
		}
		return
	}
	rows := translate.FromHistory(agentID, raw)
	var pending map[string]bool // nil without a resume: nothing is abandoned
	if g.resumed != nil {
		pending = map[string]bool{}
		for _, adm := range g.resumed.Pending {
			pending[adm.AdmissionID] = true
		}
	}
	added := a.commit(s, func(tr *translate.Translator) []protocol.Event {
		return tr.ReconcileGap(rows, translate.Steers(raw), pending, g.mark, s.idx.view(agentID))
	})
	if len(added) > 0 {
		s.log.Info("reconciled the chat with the transcript", "agent", agentID, "events", len(added))
	}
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
