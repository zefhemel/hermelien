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

// gapAt captures the replies of chat sid streaming at a gap; call it from
// pump, before later events close them.
func gapAt(a *agent, sid string, resumed *hermes.ResumeSnapshot) gap {
	g := gap{resumed: resumed}
	if tr := a.tr(sid); tr != nil {
		g.mark = tr.GapMark()
	}
	return g
}

// reconcileLater runs reconcile for chat sid in the background (it reads
// the transcript from Hermes, so it must not hold up the event pump), one
// at a time per agent.
func (s *Server) reconcileLater(a *agent, sid string, g gap) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		a.reconcileMu.Lock()
		defer a.reconcileMu.Unlock()
		s.reconcile(s.ctx, a, sid, g)
	}()
}

// transcript reads a page of chat sid's transcript: the Bot Chat's
// through History, any other session's through SessionTranscript (open or
// not).
func (a *agent) transcript(ctx context.Context, sid, before string, limit int) ([]hermes.RawMessage, error) {
	if sid == "" {
		return a.port.History(ctx, "", before, limit)
	}
	return a.port.SessionTranscript(ctx, sid, before, limit)
}

// reconcile brings the journal up to date with chat sid's transcript after
// events were missed, or when the chat opens: it reads the latest
// transcript messages and journals what translate.ReconcileGap plans from
// them (settled replies, then the transcript's turns the journal lacks),
// deciding and journaling under one hold of the agent's lock. An empty Bot
// Chat is backfilled instead (at start); another empty chat journals the
// page as it is.
func (s *Server) reconcile(ctx context.Context, a *agent, sid string, g gap) {
	agentID, key := a.id, protocol.ChatKey(a.id, sid)
	if sid == "" && !s.hasMessagesFor(key) {
		return // an empty chat is backfilled instead
	}
	hctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	raw, err := a.transcript(hctx, sid, "", reconcileMessages)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			s.log.Warn("reconciling with the transcript failed", "agent", agentID, "err", err)
		}
		return
	}
	rows := translate.FromChatHistory(agentID, sid, raw)
	if !s.hasMessagesFor(key) {
		added := a.commit(s, sid, func(*translate.Translator) []protocol.Event {
			var events []protocol.Event
			for _, m := range s.filterHistory(rows) {
				if !s.idx.hasMessage(m.ID) {
					events = append(events, protocol.MessageUpserted(m))
				}
			}
			return events
		})
		if len(added) > 0 {
			s.log.Debug("journaled an opened chat's latest messages", "agent", agentID, "messages", len(added))
		}
		return
	}
	var pending map[string]bool // nil without a resume: nothing is abandoned
	if g.resumed != nil {
		pending = map[string]bool{}
		for _, adm := range g.resumed.Pending {
			pending[adm.AdmissionID] = true
		}
	}
	added := a.commit(s, sid, func(tr *translate.Translator) []protocol.Event {
		return tr.ReconcileGap(rows, translate.Steers(raw), pending, g.mark, s.idx.view(key))
	})
	if len(added) > 0 {
		s.log.Info("reconciled the chat with the transcript", "agent", agentID, "events", len(added))
	}
}

// settleStaleWaiting completes the journaled waiting messages (queued or
// steering) of a chat (by chat key) that a resume after a gap no longer
// lists as pending: they ran
// (or were steered in) while events were missed, say while Hermelien was
// down, when no translator followed them. As the translator does for the
// ones it follows, a message gone across a gap counts as sent. Call after
// the resume's own events are journaled, with the agent's mu held.
func (s *Server) settleStaleWaiting(chatKey string, pending []hermes.PendingAdmission) []protocol.Event {
	listed := map[string]bool{}
	for _, p := range pending {
		if p.InputID != "" {
			listed[p.InputID] = true
		}
	}
	var events []protocol.Event
	for _, m := range s.idx.staleWaiting(chatKey, listed) {
		m.State, m.CanSteer = protocol.StateComplete, false
		events = append(events, protocol.MessageUpserted(m))
	}
	return events
}
