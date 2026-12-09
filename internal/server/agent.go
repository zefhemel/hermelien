package server

import (
	"sync"

	"hermelien/internal/hermes"
	"hermelien/internal/protocol"
	"hermelien/internal/translate"
)

// agent is one agent's connection, its chats' translators and the lock that
// keeps its journal writes in order.
//
// Ordering: every journal write for an agent (its translators' events, the
// user's sends and their outcomes, answers, queue actions, reconciles) is
// made under mu, by commit or apply, together with whatever it was decided
// from. So a change decided from an older state is never journaled after a
// newer one, and the journal's order for an agent is one order across its
// chats, the order the changes were made. Hermes calls are made without the
// lock.
type agent struct {
	id   string
	port AgentPort

	mu          sync.Mutex
	reconcileMu sync.Mutex    // one reconcile at a time (reconcile.go)
	kick        chan struct{} // asks refreshTasks for an early refresh

	// trs are the chats' translators by session id ("" the Bot Chat, always
	// there); a chat's is made when it is first used (under mu) and kept.
	// trMu is a leaf guarding the map only.
	trMu sync.Mutex
	trs  map[string]*translate.Translator
}

func newAgent(id string, port AgentPort) *agent {
	return &agent{id: id, port: port, kick: make(chan struct{}, 1),
		trs: map[string]*translate.Translator{"": translate.New(id, "")}}
}

// tr is chat sid's translator, nil if the chat was never used.
func (a *agent) tr(sid string) *translate.Translator {
	a.trMu.Lock()
	defer a.trMu.Unlock()
	return a.trs[sid]
}

// chatTr is chat sid's translator, made on first use: it then picks up the
// chat's running tasks journaled before a restart (Restore; the returned
// events journal what that settles). Callers hold mu.
func (a *agent) chatTr(s *Server, sid string) (*translate.Translator, []protocol.Event) {
	a.trMu.Lock()
	tr := a.trs[sid]
	if tr != nil {
		a.trMu.Unlock()
		return tr, nil
	}
	tr = translate.New(a.id, sid)
	a.trs[sid] = tr
	a.trMu.Unlock()
	return tr, tr.Restore(nil, s.initSnap.Tasks)
}

// commit runs fn with chat sid's translator under the agent's lock and
// journals the events it returns, then and there. It returns what it
// journaled (nil for nothing, or if the append failed; that is logged).
func (a *agent) commit(s *Server, sid string, fn func(tr *translate.Translator) []protocol.Event) []protocol.Event {
	a.mu.Lock()
	defer a.mu.Unlock()
	tr, restored := a.chatTr(s, sid)
	a.journal(s, restored)
	return a.journal(s, fn(tr))
}

// apply translates one Hermes event with its chat's translator under the
// agent's lock: its events are journaled (user message upserts merged with
// the journal's, see hub.upsertUser), then its live deltas are broadcast. A
// resume after a gap then settles the chat's waiting messages it no longer
// lists (and, in the Bot Chat, the notifier forgets the replies they
// implied), and the completion of a Bot Chat turn Hermes never listed as
// pending looks for its report (fetchReports). It reports whether the
// chat's status went idle.
func (a *agent) apply(s *Server, ev hermes.Event) (idle bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	sid := ev.SessionID
	tr, restored := a.chatTr(s, sid)
	a.journal(s, restored)
	evs, live := tr.Apply(ev)
	if _, err := s.hub.upsertUser(evs, tr.SentAt); err != nil {
		s.log.Error("journal append failed", "agent", a.id, "err", err)
	}
	if r, ok := ev.Body.(hermes.ResumeSnapshot); ok && r.Gap {
		a.journal(s, s.settleStaleWaiting(protocol.ChatKey(a.id, sid), r.Pending))
		if s.notifier != nil && sid == "" {
			s.notifier.gap(a.id)
		}
	}
	if _, ok := ev.Body.(hermes.MessageComplete); ok && tr.TakeUnannounced(ev.AdmissionID) && sid == "" {
		// Perhaps a scheduled job's report Hermes never listed as pending.
		s.fetchReportsLater(a)
	}
	for _, l := range live {
		s.hub.live(l)
	}
	for _, e := range evs {
		if e.Type == protocol.TypeAgentStatus {
			v, _ := e.Decode() // built in-process: never fails
			idle = v.(protocol.Status).Status == translate.StatusIdle
		}
	}
	return idle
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
