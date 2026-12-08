package server

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"hermelien/internal/hermes"
	"hermelien/internal/protocol"
	"hermelien/internal/translate"
)

// Answers to prompts, actions on background tasks and on waiting messages
// (client frames "answer", "task" and "queueAction"), and the periodic
// refresh of running tasks.
//
// Ordering: every change to an agent's translator that yields journal events
// goes through agent.commit, so an older snapshot of a prompt or task is
// never journaled after a newer one (see agent). Hermes calls are made
// without the lock.

// Friendly copy for answer and task errors.
const (
	errCopyAnswer     = "Couldn't send your answer. Try again."
	errCopyBadAnswer  = "That answer couldn't be sent."
	errCopyNoSteer    = "It can't take new instructions right now."
	errCopyTaskGone   = "That has already finished."
	errCopyBadTask    = "That couldn't be sent."
	errCopyTaskAction = "Couldn't reach Hermes. Try again."
	errCopyStarted    = "It already started."
	errCopyQueueBusy  = "It can't take that right now."
)

const (
	answerTimeout   = 30 * time.Second
	taskTimeout     = 30 * time.Second
	queueTimeout    = 30 * time.Second
	maxSteerText    = 8 << 10
	refreshAfterAct = 2 * time.Second // a stop is followed by a refresh this soon
)

// lookup finds the agent a client frame is for. A frame for an agent this
// server does not have gets the usual error and ok is false. (Handlers
// validate the frame's clientId themselves, with their own error copy.)
func (s *Server) lookup(sess *session, clientID, agentID string) (*agent, bool) {
	a := s.agents[agentID]
	if a == nil {
		sess.enqueue(protocol.ErrorFrame{ClientID: clientID, Message: errCopyNoAgent})
		return nil, false
	}
	return a, true
}

// goHermes runs fn in the background, counted by wg (so Run waits for it),
// with a context that ends after timeout or at shutdown. An error fn returns
// is logged as "hermes <what> failed" with attrs (then "err"), unless the
// server is shutting down. fn answers its own client.
func (s *Server) goHermes(timeout time.Duration, what string, fn func(ctx context.Context) error, attrs ...any) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		ctx, cancel := context.WithTimeout(s.ctx, timeout)
		defer cancel()
		if err := fn(ctx); err != nil && s.ctx.Err() == nil {
			s.log.Warn("hermes "+what+" failed", append(attrs, "err", err)...)
		}
	}()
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
	a, ok := s.lookup(sess, f.ClientID, f.AgentID)
	if !ok {
		return
	}
	if !s.answers.claim(sess, f.ClientID) {
		return
	}
	ans, err := a.tr.BeginAnswer(f.PromptID, f.Choice, f.Answers)
	switch {
	case errors.Is(err, translate.ErrPromptClosed):
		s.answers.succeed(f.ClientID, protocol.ResultAlreadyResolved, "")
		return
	case errors.Is(err, translate.ErrPromptUnavailable):
		s.answers.fail(f.ClientID, errCopyAnswer)
		return
	case err != nil:
		s.answers.fail(f.ClientID, errCopyBadAnswer)
		return
	}

	s.goHermes(answerTimeout, "answer", func(ctx context.Context) error {
		res, err := a.port.Answer(ctx, ans)
		if err != nil {
			a.commit(s, func(tr *translate.Translator) []protocol.Event { return tr.AbortAnswer(f.PromptID) })
			s.answers.fail(f.ClientID, errCopyAnswer)
			return err
		}
		var events []protocol.Event
		a.commit(s, func(tr *translate.Translator) []protocol.Event {
			events = tr.FinishAnswer(f.PromptID, res)
			return events
		})
		s.answers.succeed(f.ClientID, ackResult(f.PromptID, events, res), "")
		return nil
	}, "agent", f.AgentID)
}

// ackResult is what an answer's ack says: the prompt's journaled state
// (a closing reason Hermes sent meanwhile may have refined Hermes's result).
func ackResult(promptID string, events []protocol.Event, res hermes.AnswerResult) string {
	for _, e := range events {
		if e.Type != protocol.TypePromptUpserted || e.EntityID() != promptID {
			continue
		}
		v, _ := e.Decode() // built in-process: never fails
		p, _ := v.(protocol.Prompt)
		switch p.State {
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
	a, ok := s.lookup(sess, f.ClientID, f.AgentID)
	if !ok {
		return
	}
	target, ok := a.tr.TaskTarget(f.TaskID)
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

	s.goHermes(taskTimeout, "task action", func(ctx context.Context) error {
		var err error
		rejected := false
		switch {
		case f.Action == protocol.TaskActionSteer:
			var queued bool
			queued, err = a.port.SteerSubagent(ctx, target.HermesID, text)
			rejected = err == nil && !queued
		case target.Kind == protocol.TaskSubagent:
			err = a.port.StopSubagent(ctx, target.HermesID)
		case target.Kind == protocol.TaskProcess:
			err = a.port.StopProcess(ctx, target.HermesID)
		case target.Kind == protocol.TaskTurn:
			err = a.port.StopTurn(ctx, target.Generation)
		default:
			err = errors.New("unknown task kind " + target.Kind)
		}
		switch {
		case rejected:
			sess.enqueue(protocol.ErrorFrame{ClientID: f.ClientID, Message: errCopyNoSteer})
		case err != nil:
			sess.enqueue(protocol.ErrorFrame{ClientID: f.ClientID, Message: errCopyTaskAction})
		default:
			sess.enqueue(protocol.AckFrame{ClientID: f.ClientID})
			if f.Action == protocol.TaskActionStop {
				select {
				case a.kick <- struct{}{}:
				default:
				}
			}
		}
		return err
	}, "agent", f.AgentID, "action", f.Action)
}

// handleQueueAction cancels or steers a message waiting in Hermes's queue.
// Only a message journaled as queued, whose admission the translator knows,
// is acted on; otherwise the client gets an error and Hermes is not asked.
// A clientId is handled once (as answers are). When Hermes does it, the
// message is journaled cancelled or steering at once, then acked "done";
// Hermes's refusals are acked with their result ("started" and
// "unavailable" with error copy too, "gone" without).
func (s *Server) handleQueueAction(sess *session, f protocol.QueueActionFrame) {
	bad := f.ClientID == "" || len(f.ClientID) > maxClientIDLen || f.MessageID == "" ||
		(f.Action != protocol.QueueActionSteer && f.Action != protocol.QueueActionCancel)
	if bad {
		sess.enqueue(protocol.ErrorFrame{ClientID: f.ClientID, Message: errCopyBadTask})
		return
	}
	a, ok := s.lookup(sess, f.ClientID, f.AgentID)
	if !ok {
		return
	}
	if !s.answers.claim(sess, f.ClientID) {
		return
	}
	admission := a.tr.AdmissionFor(f.MessageID)
	msg, known := s.idx.userMessage(f.MessageID)
	switch {
	case admission == "" || !known || msg.AgentID != f.AgentID:
		s.answers.fail(f.ClientID, errCopyBadTask)
		return
	case msg.State == protocol.StateComplete || msg.State == protocol.StateSteering:
		s.answers.fail(f.ClientID, errCopyStarted)
		return
	case msg.State != protocol.StateQueued:
		s.answers.fail(f.ClientID, errCopyTaskGone)
		return
	}

	s.goHermes(queueTimeout, "queue action", func(ctx context.Context) error {
		var res hermes.QueueResult
		var err error
		state := protocol.StateCancelled
		if f.Action == protocol.QueueActionSteer {
			state = protocol.StateSteering
			res, err = a.port.SteerQueued(ctx, admission)
		} else {
			res, err = a.port.CancelQueued(ctx, admission)
		}
		switch {
		case err != nil:
			s.answers.fail(f.ClientID, errCopyTaskAction)
		case res == hermes.QueueDone:
			s.leaveQueue(a, f.MessageID, state)
			s.answers.succeed(f.ClientID, protocol.ResultDone, "")
		case res == hermes.QueueStarted:
			s.answers.succeed(f.ClientID, protocol.ResultStarted, errCopyStarted)
		case res == hermes.QueueGone:
			s.answers.succeed(f.ClientID, protocol.ResultGone, "")
		default:
			s.answers.succeed(f.ClientID, protocol.ResultUnavailable, errCopyQueueBusy)
		}
		return err
	}, "agent", f.AgentID, "action", f.Action)
}

// leaveQueue journals user message id, while it is still queued, in state:
// cancelled or steering (what Hermes just did with it), or complete (its
// turn started).
func (s *Server) leaveQueue(a *agent, id, state string) {
	a.commit(s, func(*translate.Translator) []protocol.Event {
		m, ok := s.idx.userMessage(id)
		if !ok || m.State != protocol.StateQueued {
			return nil
		}
		if state == protocol.StateCancelled {
			s.idx.cancelledHere(id)
		}
		m.State, m.CanSteer = state, false
		return []protocol.Event{protocol.MessageUpserted(m)}
	})
}

// refreshTasks checks running subagents and background processes with
// Hermes every Config.TaskRefresh (and soon after a stop) while any runs,
// and journals what changed: work whose own events were missed is settled.
func (s *Server) refreshTasks(ctx context.Context, a *agent) {
	agentID := a.id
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
		case <-a.kick:
			// Give Hermes a moment to act on the stop.
			t := time.NewTimer(min(refreshAfterAct, every))
			select {
			case <-ctx.Done():
				t.Stop()
				return
			case <-t.C:
			}
		}
		subs, procs := a.tr.RunningWork()
		if subs {
			cctx, cancel := context.WithTimeout(ctx, taskTimeout)
			list, err := a.port.Subagents(cctx)
			cancel()
			if err == nil {
				a.commit(s, func(tr *translate.Translator) []protocol.Event { return tr.ReconcileSubagents(list) })
			} else if !errors.Is(err, hermes.ErrNotConnected) && ctx.Err() == nil {
				s.log.Debug("subagent refresh failed", "agent", agentID, "err", err)
			}
		}
		if procs {
			cctx, cancel := context.WithTimeout(ctx, taskTimeout)
			list, err := a.port.Processes(cctx)
			cancel()
			if err == nil {
				a.commit(s, func(tr *translate.Translator) []protocol.Event { return tr.ReconcileProcesses(list) })
			} else if !errors.Is(err, hermes.ErrNotConnected) && ctx.Err() == nil {
				s.log.Debug("process refresh failed", "agent", agentID, "err", err)
			}
		}
	}
}
