package server

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"hermelien/internal/hermes"
	"hermelien/internal/protocol"
	"hermelien/internal/translate"
)

// Answers to prompts and actions on background tasks (client frames
// "answer" and "task"), and the periodic refresh of running tasks.
//
// Ordering: every change to an agent's translator that yields journal events
// happens under that agent's agentRT.mu together with the append (the pump
// does the same), so an older snapshot of a prompt or task is never
// journaled after a newer one. Hermes calls are made without the lock.

// Friendly copy for answer and task errors.
const (
	errCopyAnswer     = "Couldn't send your answer. Try again."
	errCopyBadAnswer  = "That answer couldn't be sent."
	errCopyNoSteer    = "It can't take new instructions right now."
	errCopyTaskGone   = "That has already finished."
	errCopyBadTask    = "That couldn't be sent."
	errCopyTaskAction = "Couldn't reach Hermes. Try again."
)

const (
	answerTimeout   = 30 * time.Second
	taskTimeout     = 30 * time.Second
	answerMemory    = 1024 // answer clientIds remembered for repeats
	maxSteerText    = 8 << 10
	refreshAfterAct = 2 * time.Second // a stop is followed by a refresh this soon
)

// agentRT is one agent's translator and the lock that keeps its journal
// writes in order.
type agentRT struct {
	mu          sync.Mutex
	reconcileMu sync.Mutex // one reconcile at a time (server.go)
	tr          *translate.Translator
	kick        chan struct{} // asks refreshTasks for an early refresh
}

func newAgentRT(agentID string) *agentRT {
	return &agentRT{tr: translate.New(agentID), kick: make(chan struct{}, 1)}
}

// journalLocked appends events from an agent's translator; call with its
// agentRT.mu held.
func (s *Server) journalLocked(agentID string, events []protocol.Event) {
	if len(events) == 0 {
		return
	}
	if _, err := s.hub.append(events...); err != nil {
		s.log.Error("journal append failed", "agent", agentID, "err", err)
	}
}

// answerClaim is an answer frame's clientId: its ack result once known, and
// the sessions waiting for it while it is in flight.
type answerClaim struct {
	result  string     // "" while in flight
	waiters []*session // sessions to tell the outcome
}

// claimAnswer decides what an answer frame with clientID does: handle it
// (fresh), or not (a repeat). A repeat of a finished answer is acked again
// with its result here; a repeat of one still in flight (say, resent on a new
// connection after the old one dropped) is told the outcome when it lands.
func (s *Server) claimAnswer(sess *session, clientID string) (fresh bool) {
	s.answersMu.Lock()
	defer s.answersMu.Unlock()
	if c, seen := s.answers[clientID]; seen {
		if c.result != "" {
			sess.enqueue(protocol.AckFrame{ClientID: clientID, Result: c.result})
		} else if !slices.Contains(c.waiters, sess) {
			c.waiters = append(c.waiters, sess)
		}
		return false
	}
	s.answers[clientID] = &answerClaim{waiters: []*session{sess}}
	s.answerIDs = append(s.answerIDs, clientID)
	for len(s.answerIDs) > answerMemory {
		delete(s.answers, s.answerIDs[0])
		s.answerIDs = s.answerIDs[1:]
	}
	return true
}

// finishAnswerClaim records an answer's ack result and acks every waiting
// session; result "" means it failed: the waiters get errMsg and the
// clientId is forgotten, so a retry is handled afresh.
func (s *Server) finishAnswerClaim(clientID, result, errMsg string) {
	s.answersMu.Lock()
	c := s.answers[clientID]
	var waiters []*session
	if c != nil {
		waiters, c.waiters = c.waiters, nil
		if result == "" {
			delete(s.answers, clientID)
		} else {
			c.result = result
		}
	}
	s.answersMu.Unlock()
	for _, w := range waiters {
		if result == "" {
			w.enqueue(protocol.ErrorFrame{ClientID: clientID, Message: errMsg})
		} else {
			w.enqueue(protocol.AckFrame{ClientID: clientID, Result: result})
		}
	}
}

// handleAnswer answers a prompt. A prompt that is not open (or is being
// answered already) is acked as already resolved without calling Hermes;
// otherwise Hermes gets the answer and the prompt's new state is journaled
// (answered, answered elsewhere or expired) and acked. If the answer does
// not reach Hermes the prompt stays open and the client gets an error.
func (s *Server) handleAnswer(sess *session, f protocol.AnswerFrame) {
	if f.ClientID == "" || len(f.ClientID) > maxClientIDLen || f.PromptID == "" {
		sess.enqueue(protocol.ErrorFrame{ClientID: f.ClientID, Message: errCopyBadAnswer})
		return
	}
	port, rt := s.agents[f.AgentID], s.rt[f.AgentID]
	if port == nil || rt == nil {
		sess.enqueue(protocol.ErrorFrame{ClientID: f.ClientID, Message: errCopyNoAgent})
		return
	}
	if !s.claimAnswer(sess, f.ClientID) {
		return
	}
	ans, err := rt.tr.BeginAnswer(f.PromptID, f.Choice, f.Answers)
	switch {
	case errors.Is(err, translate.ErrPromptClosed):
		s.finishAnswerClaim(f.ClientID, protocol.ResultAlreadyResolved, "")
		return
	case errors.Is(err, translate.ErrPromptUnavailable):
		s.finishAnswerClaim(f.ClientID, "", errCopyAnswer)
		return
	case err != nil:
		s.finishAnswerClaim(f.ClientID, "", errCopyBadAnswer)
		return
	}

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		ctx, cancel := context.WithTimeout(s.ctx, answerTimeout)
		res, err := port.Answer(ctx, ans)
		cancel()
		rt.mu.Lock()
		if err != nil {
			s.journalLocked(f.AgentID, rt.tr.AbortAnswer(f.PromptID))
			rt.mu.Unlock()
			if s.ctx.Err() == nil {
				s.log.Warn("hermes answer failed", "agent", f.AgentID, "err", err)
			}
			s.finishAnswerClaim(f.ClientID, "", errCopyAnswer)
			return
		}
		events := rt.tr.FinishAnswer(f.PromptID, res)
		s.journalLocked(f.AgentID, events)
		rt.mu.Unlock()
		s.finishAnswerClaim(f.ClientID, ackResult(f.PromptID, events, res), "")
	}()
}

// ackResult is what an answer's ack says: the prompt's journaled state
// (a closing reason Hermes sent meanwhile may have refined Hermes's result).
func ackResult(promptID string, events []protocol.Event, res hermes.AnswerResult) string {
	for _, e := range events {
		if e.Type != protocol.TypePromptUpserted || e.EntityID() != promptID {
			continue
		}
		v, err := e.Decode()
		if err != nil {
			continue
		}
		switch v.(protocol.Prompt).State {
		case protocol.PromptAnswered:
			return protocol.ResultResolved
		case protocol.PromptAnsweredElsewhere:
			return protocol.ResultAlreadyResolved
		default:
			return protocol.ResultExpired
		}
	}
	switch res {
	case hermes.AnswerResolved:
		return protocol.ResultResolved
	case hermes.AnswerAlreadyResolved:
		return protocol.ResultAlreadyResolved
	}
	return protocol.ResultExpired
}

// handleTaskAction stops or steers a task: stop goes to the subagent, the
// process or the turn by the task's kind; steer is for subagents only. The
// client gets a bare ack when Hermes took it, an error otherwise.
func (s *Server) handleTaskAction(sess *session, f protocol.TaskActionFrame) {
	text := strings.TrimSpace(f.Text)
	bad := f.ClientID == "" || len(f.ClientID) > maxClientIDLen || f.TaskID == ""
	switch f.Action {
	case protocol.TaskActionStop:
	case protocol.TaskActionSteer:
		bad = bad || text == "" || len(text) > maxSteerText || !utf8.ValidString(text)
	default:
		bad = true
	}
	if bad {
		sess.enqueue(protocol.ErrorFrame{ClientID: f.ClientID, Message: errCopyBadTask})
		return
	}
	port, rt := s.agents[f.AgentID], s.rt[f.AgentID]
	if port == nil || rt == nil {
		sess.enqueue(protocol.ErrorFrame{ClientID: f.ClientID, Message: errCopyNoAgent})
		return
	}
	target, ok := rt.tr.TaskTarget(f.TaskID)
	if !ok || target.HermesID == "" || !target.Running {
		sess.enqueue(protocol.ErrorFrame{ClientID: f.ClientID, Message: errCopyTaskGone})
		return
	}
	if f.Action == protocol.TaskActionSteer && (target.Kind != protocol.TaskSubagent || !target.CanSteer) {
		sess.enqueue(protocol.ErrorFrame{ClientID: f.ClientID, Message: errCopyNoSteer})
		return
	}
	if f.Action == protocol.TaskActionStop && target.Kind == protocol.TaskTurn && target.Generation == 0 {
		// Without the turn's generation Hermes cannot be asked to stop it.
		sess.enqueue(protocol.ErrorFrame{ClientID: f.ClientID, Message: errCopyTaskAction})
		return
	}

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		ctx, cancel := context.WithTimeout(s.ctx, taskTimeout)
		defer cancel()
		var err error
		rejected := false
		switch {
		case f.Action == protocol.TaskActionSteer:
			var queued bool
			queued, err = port.SteerSubagent(ctx, target.HermesID, text)
			rejected = err == nil && !queued
		case target.Kind == protocol.TaskSubagent:
			err = port.StopSubagent(ctx, target.HermesID)
		case target.Kind == protocol.TaskProcess:
			err = port.StopProcess(ctx, target.HermesID)
		case target.Kind == protocol.TaskTurn:
			err = port.StopTurn(ctx, target.Generation)
		default:
			err = errors.New("unknown task kind " + target.Kind)
		}
		switch {
		case rejected:
			sess.enqueue(protocol.ErrorFrame{ClientID: f.ClientID, Message: errCopyNoSteer})
		case err != nil:
			if s.ctx.Err() == nil {
				s.log.Warn("hermes task action failed", "agent", f.AgentID, "action", f.Action, "err", err)
			}
			sess.enqueue(protocol.ErrorFrame{ClientID: f.ClientID, Message: errCopyTaskAction})
		default:
			sess.enqueue(protocol.AckFrame{ClientID: f.ClientID})
			if f.Action == protocol.TaskActionStop {
				select {
				case rt.kick <- struct{}{}:
				default:
				}
			}
		}
	}()
}

// refreshTasks checks running subagents and background processes with
// Hermes every Config.TaskRefresh (and soon after a stop) while any runs,
// and journals what changed: work whose own events were missed is settled.
func (s *Server) refreshTasks(ctx context.Context, agentID string, port AgentPort) {
	rt := s.rt[agentID]
	every := s.cfg.TaskRefresh
	if every <= 0 {
		every = taskRefreshEvery
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-rt.kick:
			// Give Hermes a moment to act on the stop.
			t := time.NewTimer(min(refreshAfterAct, every))
			select {
			case <-ctx.Done():
				t.Stop()
				return
			case <-t.C:
			}
		}
		subs, procs := rt.tr.RunningWork()
		if subs {
			cctx, cancel := context.WithTimeout(ctx, taskTimeout)
			list, err := port.Subagents(cctx)
			cancel()
			if err == nil {
				rt.mu.Lock()
				s.journalLocked(agentID, rt.tr.ReconcileSubagents(list))
				rt.mu.Unlock()
			} else if !errors.Is(err, hermes.ErrNotConnected) && ctx.Err() == nil {
				s.log.Debug("subagent refresh failed", "agent", agentID, "err", err)
			}
		}
		if procs {
			cctx, cancel := context.WithTimeout(ctx, taskTimeout)
			list, err := port.Processes(cctx)
			cancel()
			if err == nil {
				rt.mu.Lock()
				s.journalLocked(agentID, rt.tr.ReconcileProcesses(list))
				rt.mu.Unlock()
			} else if !errors.Is(err, hermes.ErrNotConnected) && ctx.Err() == nil {
				s.log.Debug("process refresh failed", "agent", agentID, "err", err)
			}
		}
	}
}
