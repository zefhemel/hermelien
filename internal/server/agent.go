package server

import (
	"sync"

	"hermelien/internal/hermes"
	"hermelien/internal/protocol"
	"hermelien/internal/translate"
)

// agent is one agent's connection, translator and the lock that keeps its
// journal writes in order.
//
// Ordering: every journal write for an agent (its translator's events, the
// user's sends and their outcomes, answers, queue actions, reconciles) is
// made under mu, by commit or apply, together with whatever it was decided
// from. So a change decided from an older state is never journaled after a
// newer one, and the journal's order for an agent is the order the changes
// were made. Hermes calls are made without the lock.
type agent struct {
	id   string
	port AgentPort
	tr   *translate.Translator

	mu          sync.Mutex
	reconcileMu sync.Mutex    // one reconcile at a time (server.go)
	kick        chan struct{} // asks refreshTasks for an early refresh
}

func newAgent(id string, port AgentPort) *agent {
	return &agent{id: id, port: port, tr: translate.New(id), kick: make(chan struct{}, 1)}
}

// commit runs fn with the agent's translator under the agent's lock and
// journals the events it returns, then and there. It returns what it
// journaled (nil for nothing, or if the append failed; that is logged).
func (a *agent) commit(s *Server, fn func(tr *translate.Translator) []protocol.Event) []protocol.Event {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.journal(s, fn(a.tr))
}

// apply translates one Hermes event under the agent's lock: its events are
// journaled (user message upserts merged with the journal's, see
// hub.upsertUser), then its live deltas are broadcast. A resume after a gap
// then settles the waiting messages it no longer lists (and the notifier
// forgets the replies they implied), and the completion of a turn Hermes never
// listed as pending looks for its report (fetchReports).
func (a *agent) apply(s *Server, ev hermes.Event) {
	a.mu.Lock()
	defer a.mu.Unlock()
	evs, live := a.tr.Apply(ev)
	if _, err := s.hub.upsertUser(evs, a.tr.SentAt); err != nil {
		s.log.Error("journal append failed", "agent", a.id, "err", err)
	}
	if r, ok := ev.Body.(hermes.ResumeSnapshot); ok && r.Gap {
		a.journal(s, s.settleStaleWaiting(a.id, r.Pending))
		if s.notifier != nil {
			s.notifier.gap(a.id)
		}
	}
	if _, ok := ev.Body.(hermes.MessageComplete); ok && a.tr.TakeUnannounced(ev.AdmissionID) {
		// Perhaps a scheduled job's report Hermes never listed as pending.
		s.fetchReportsLater(a)
	}
	for _, l := range live {
		s.hub.live(l)
	}
}

// journal appends events; callers hold mu.
func (a *agent) journal(s *Server, events []protocol.Event) []protocol.Event {
	if len(events) == 0 {
		return nil
	}
	out, err := s.hub.append(events...)
	if err != nil {
		s.log.Error("journal append failed", "agent", a.id, "err", err)
		return nil
	}
	return out
}
