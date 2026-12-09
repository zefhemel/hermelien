package server

import (
	"context"
	"sort"
	"time"

	"hermelien/internal/hermes"
	"hermelien/internal/protocol"
	"hermelien/internal/translate"
)

// startup journals each agent's info and settles what a previous run left
// in flight: the status line is reset, and replies that were still streaming
// when it stopped are marked failed (their deltas were never journaled).
// Messages journaled before rich message types are read again (see
// translate.Upgrade).
func (s *Server) startup() error {
	snap := s.initSnap
	have := map[string]protocol.Agent{}
	for _, a := range snap.Agents {
		have[a.ID] = a
	}
	var events []protocol.Event
	ids := make([]string, 0, len(s.agents))
	for id := range s.agents {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		want := s.looks.get(id)
		want.Status, want.Unread = "", 0
		got, ok := have[id]
		if !ok || !sameLook(got, want) {
			events = append(events, protocol.AgentUpserted(want))
		} else if got.Status != "" {
			events = append(events, protocol.AgentStatus(id, ""))
		}
	}
	for _, m := range snap.Messages {
		if m.State == protocol.StateStreaming {
			m.State = protocol.StateFailed
			events = append(events, protocol.MessageUpserted(m))
		} else if up, ok := translate.Upgrade(m); ok {
			// Journaled before rich message types: read as it is now.
			events = append(events, protocol.MessageUpserted(up))
		}
	}
	// Open prompts and running tasks: the Bot Chats' translators pick them
	// up again (the next resume settles the prompts; turn tasks end here).
	// Other chats start closed: their open prompts expire (a chat's
	// translator picks up its tasks when it is next used).
	for _, id := range ids {
		events = append(events, s.agents[id].tr("").Restore(snap.Prompts, snap.Tasks)...)
	}
	for _, p := range snap.Prompts {
		if p.SessionID != "" && p.State == protocol.PromptOpen {
			p.State, p.Answer = protocol.PromptExpired, translate.CopyOpenChatToAnswer
			events = append(events, protocol.PromptUpserted(p))
		}
	}
	_, err := s.hub.append(events...)
	return err
}

func (s *Server) hasMessagesFor(agentID string) bool {
	return s.idx.hasMessagesFor(agentID)
}

// pump translates one agent's Hermes events into journaled events and live
// deltas, each with its chat's translator. Events of a chat that isn't open
// (anymore) are dropped; the Agent's own closes and the sessions list's
// changes go to the subscription set.
func (s *Server) pump(ctx context.Context, a *agent) {
	events := a.port.Events()
	for {
		var ev hermes.Event
		var ok bool
		select {
		case ev, ok = <-events:
		case <-ctx.Done():
			return
		}
		if !ok {
			return
		}
		sid := ev.SessionID
		switch b := ev.Body.(type) {
		case hermes.SessionsChanged:
			s.chats.sessionsChanged(a.id)
			continue
		case hermes.ChatClosed:
			s.chatClosedByAgent(a, sid, protocol.ChatClosedReason(b.Reason))
			continue
		}
		if sid != "" && !s.chats.isOpen(a.id, sid) {
			continue // closed meanwhile
		}
		switch b := ev.Body.(type) {
		case hermes.Resync:
			s.log.Warn("hermes events may have been missed; reconciling with the transcript", "agent", a.id)
			s.reconcileLater(a, sid, gapAt(a, sid, nil))
			continue
		case hermes.ResumeSnapshot:
			if b.Gap {
				// The first resume since start, or one after a resync: what
				// happened in between was not replayed.
				s.reconcileLater(a, sid, gapAt(a, sid, &b))
			}
		}
		if a.apply(s, ev) && sid != "" {
			s.chats.turnIdle(a.id, sid)
		}
	}
}

// backfill journals the latest Bot Chat messages of an agent whose chat is
// empty in the journal (first run).
func (s *Server) backfill(ctx context.Context, a *agent) {
	agentID := a.id
	delay := time.Second
	for attempt := 1; ; attempt++ {
		hctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		raw, err := a.port.History(hctx, "", "", backfillMessages)
		cancel()
		if err == nil {
			added := a.commit(s, "", func(*translate.Translator) []protocol.Event {
				var events []protocol.Event
				for _, m := range s.filterHistory(translate.FromHistory(agentID, raw)) {
					if !s.idx.hasMessage(m.ID) {
						events = append(events, protocol.MessageUpserted(m))
					}
				}
				return events
			})
			if len(added) > 0 {
				s.log.Info("backfilled chat history", "agent", agentID, "messages", len(added))
			}
			return
		}
		if ctx.Err() != nil {
			return
		}
		if attempt >= 3 {
			s.log.Warn("backfilling chat history failed; continuing without it", "agent", agentID, "err", err)
			return
		}
		t := time.NewTimer(delay)
		select {
		case <-t.C:
		case <-ctx.Done():
			t.Stop()
			return
		}
		delay *= 4
	}
}
