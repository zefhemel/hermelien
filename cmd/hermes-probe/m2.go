package main

// M2 scripts: approvals, questions (clarify), subagents and background
// processes. They announce themselves like Hermelien (server_requests: true,
// kind "webapp"), wait until the Bot Chat is idle before submitting (another
// automated job shares it), and record until the turn completes.
//
// Safety rules for the real install: approvals are answered "once" (only for
// the probe's own command; anything else gets "deny"), never "always";
// server requests other than a batch "clarify" are never answered, not even
// with an error; /approvals manual is always reverted with /approvals smart.

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"

	"hermelien/internal/hermes"
)

const (
	approvalProbeDir    = "/tmp/hermelien-approval-probe"
	approvalProbePrompt = "Use the terminal tool to run exactly this one command and nothing else: `mkdir -p " + approvalProbeDir + " && rm -rf " + approvalProbeDir + "`"
	clarifyProbePrompt  = `Before doing anything else, call the clarify tool once with two questions: (1) "Pick a colour" with choices red, green, blue; (2) "Pick fruits" with multi_select true and choices apple, pear, plum. Then tell me my answers.`
	subagentProbePrompt = "Use the delegate tool to start one subagent whose goal is: list three prime numbers and report them. Then summarise its answer in one line."
	processProbePrompt  = "Start `sleep 20; echo done` as a background process with the terminal tool, tell me it started, and stop."
)

// turnHandler receives what arrives while a turn runs.
type turnHandler struct {
	event   func(f hermes.Frame) // event notifications (all sessions)
	request func(f hermes.Frame) // server→client requests
}

// openM2 connects with Hermelien's capabilities, opens the Bot Chat and
// waits until no turn is running on it.
func (p *probe) openM2(ctx context.Context) (*session, error) {
	p.m2 = true
	s, err := p.open(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.waitIdle(ctx); err != nil {
		s.close()
		return nil, err
	}
	return s, nil
}

// waitIdle re-resumes the Bot Chat every 10 s while session.resume reports a
// running turn (another client's), so the probe never interleaves with it.
func (s *session) waitIdle(ctx context.Context) error {
	for s.running {
		log.Printf("Bot Chat is running a turn; waiting")
		s.drain(ctx, 10*time.Second)
		if err := ctx.Err(); err != nil {
			return err
		}
		snap, err := s.Resume(ctx)
		if err != nil {
			return err
		}
		s.running = snap.Running
		s.lastSeq = max(s.lastSeq, s.LastSeq)
	}
	return nil
}

// runTurn submits sub and hands every notification and server request to h
// until the turn's message.complete (matched by admission id when Hermes
// sends one). Handlers run on this goroutine and may call the gateway.
func (s *session) runTurn(ctx context.Context, sub hermes.Submission, h turnHandler) (string, error) {
	sub.SubmissionID = newID()
	r, err := s.Submit(ctx, sub)
	if err != nil {
		return "", err
	}
	for {
		select {
		case f, ok := <-s.Conn().Inbound():
			if !ok {
				return "", fmt.Errorf("connection closed before message.complete")
			}
			if f.IsRequest() {
				if h.request != nil {
					h.request(f)
				} else {
					logRequest(f)
				}
				continue
			}
			e, mine := s.see(f)
			if h.event != nil {
				h.event(f)
			}
			if c, ok := e.Body.(hermes.MessageComplete); mine && ok && (e.AdmissionID == "" || e.AdmissionID == r.AdmissionID) {
				return c.Text, nil
			}
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
}

// frameEvent is the session event an "event" notification carries (zero for
// other frames).
type frameEvent struct {
	Type      string          `json:"type"`
	SessionID string          `json:"session_id"`
	Seq       int64           `json:"seq"`
	Payload   json.RawMessage `json:"payload"`
}

func eventOf(f hermes.Frame) frameEvent {
	var e frameEvent
	if f.Method == "event" {
		_ = json.Unmarshal(f.Params, &e)
	}
	return e
}

// promptOf is the prompt an approval.request / clarify.request event of s's
// session opens.
func (s *session) promptOf(f hermes.Frame, kind string) (hermes.OpenPrompt, bool) {
	if eventOf(f).Type != kind || eventOf(f).SessionID != s.ID {
		return hermes.OpenPrompt{}, false
	}
	po, ok := hermes.DecodeEvent(f.Params).Body.(hermes.PromptOpened)
	return po.Prompt, ok
}

type (
	slashParams struct {
		SessionID string `json:"session_id"`
		Command   string `json:"command"`
	}
	configGetParams struct {
		Key string `json:"key"`
	}
)

// slash runs a slash command on the Bot Chat (slash.exec, as Hermes Desktop does).
func (p *probe) slash(ctx context.Context, s *session, command string) error {
	out, err := p.call(ctx, s.Conn(), "slash.exec", slashParams{SessionID: s.ID, Command: command})
	if err != nil {
		return fmt.Errorf("slash.exec %s: %w", command, err)
	}
	log.Printf("slash.exec %s: %.200s", command, out)
	return nil
}

// approvalMode reads approvals.mode (config.get is read-only).
func (p *probe) approvalMode(ctx context.Context, s *session) string {
	var res struct {
		Value string `json:"value"`
	}
	if err := s.Conn().Call(ctx, "config.get", configGetParams{Key: "approvals.mode"}, &res); err != nil {
		log.Printf("config.get approvals.mode: %v", err)
		return ""
	}
	return res.Value
}

// approval records an approval card. With manual set it switches the profile
// to /approvals manual first and back to /approvals smart afterwards (even on
// failure); without it (approval-smart) it shows what smart mode alone does.
//
// The recorded connection must replay for an adapter that only resumes,
// submits and answers once: the mode switch runs on unrecorded side
// connections, and the -second-answer repeat is sent after the turn completed
// (a repeat in the middle of the turn would hold the rest of the turn back on
// replay until a second answer arrived).
func (p *probe) approval(ctx context.Context, manual bool) error {
	if manual {
		if err := p.setApprovalMode(ctx, "manual"); err != nil {
			return err
		}
		defer func() {
			rctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			if err := p.setApprovalMode(rctx, "smart"); err != nil {
				log.Printf("RESTORE FAILED, run /approvals smart by hand: %v", err)
			}
		}()
	}
	s, err := p.openM2(ctx)
	if err != nil {
		return err
	}
	defer s.close()
	type answer struct {
		prompt hermes.OpenPrompt
		choice string
	}
	var answered []answer
	reply, err := s.runTurn(ctx, hermes.Submission{Text: approvalProbePrompt}, turnHandler{
		event: func(f hermes.Frame) {
			pr, ok := s.promptOf(f, "approval.request")
			if !ok {
				return
			}
			choice := "once"
			if !strings.Contains(pr.Command, approvalProbeDir) {
				choice = "deny" // not the probe's command: never allow it
			}
			log.Printf("approval.request choices=%v; answering %s", pr.Choices, choice)
			res, err := s.Respond(ctx, pr, choice)
			log.Printf("approval.respond: %s %v", res, err)
			answered = append(answered, answer{pr, choice})
		},
	})
	if err != nil {
		return err
	}
	log.Printf("approval cards: %d; reply: %.160q", len(answered), reply)
	s.drain(ctx, 3*time.Second)
	if p.secondAnswer {
		for _, a := range answered {
			res, err := s.Respond(ctx, a.prompt, a.choice)
			log.Printf("approval.respond (second, after the turn): %s %v", res, err)
		}
		s.drain(ctx, 1500*time.Millisecond)
	}
	return nil
}

// setApprovalMode runs /approvals <mode> on the Bot Chat over an unrecorded
// side connection (once the Bot Chat is idle) and logs approvals.mode
// before and after.
func (p *probe) setApprovalMode(ctx context.Context, mode string) error {
	p.unrecorded = true
	defer func() { p.unrecorded = false }()
	s, err := p.openM2(ctx)
	if err != nil {
		return err
	}
	defer s.close()
	log.Printf("approvals.mode before /approvals %s: %q", mode, p.approvalMode(ctx, s))
	if err := p.slash(ctx, s, "/approvals "+mode); err != nil {
		return err
	}
	s.drain(ctx, 1500*time.Millisecond)
	log.Printf("approvals.mode after /approvals %s: %q", mode, p.approvalMode(ctx, s))
	return nil
}

// clarify records questions. Per-question controls (clarify.request events)
// are answered with clarify.respond; a batch (the "clarify" server request,
// when submitted with clarify_batch) with clarify.lock per question.
func (p *probe) clarify(ctx context.Context, batch bool) error {
	s, err := p.openM2(ctx)
	if err != nil {
		return err
	}
	defer s.close()
	reply, err := s.runTurn(ctx, hermes.Submission{Text: clarifyProbePrompt, ClarifyBatch: batch}, turnHandler{
		event: func(f hermes.Frame) {
			pr, ok := s.promptOf(f, "clarify.request")
			if !ok {
				return
			}
			answer := hermes.EncodeClarifyAnswer(clarifyAnswer(pr.Question, pr.Choices, pr.MultiSelect), pr.MultiSelect)
			log.Printf("clarify.request %q %v multi=%v; answering %s", pr.Question, pr.Choices, pr.MultiSelect, answer)
			res, err := s.Respond(ctx, pr, answer)
			log.Printf("clarify.respond: %s %v", res, err)
		},
		request: func(f hermes.Frame) {
			if f.Method != "clarify" {
				logRequest(f)
				return
			}
			var pr struct {
				Questions []struct {
					QID         string   `json:"qid"`
					Question    string   `json:"question"`
					Choices     []string `json:"choices"`
					MultiSelect bool     `json:"multi_select"`
				} `json:"questions"`
			}
			_ = json.Unmarshal(f.Params, &pr)
			var rid string
			_ = json.Unmarshal(f.ID, &rid)
			for _, q := range pr.Questions {
				answer := hermes.EncodeClarifyAnswer(clarifyAnswer(q.Question, q.Choices, q.MultiSelect), q.MultiSelect)
				log.Printf("clarify batch %s %q %v multi=%v; locking %s", q.QID, q.Question, q.Choices, q.MultiSelect, answer)
				res, err := s.Lock(ctx, rid, q.QID, answer)
				log.Printf("clarify.lock: %s %v", res, err)
			}
		},
	})
	if err != nil {
		return err
	}
	log.Printf("reply: %.200q", reply)
	s.drain(ctx, 3*time.Second)
	return nil
}

// clarifyAnswer picks the probe's answers: apple and plum for a
// multi-select question (the fruits), else "red" (the colour) or the first
// choice.
func clarifyAnswer(question string, choices []string, multi bool) hermes.ClarifyAnswer {
	clean := func(c string) string { return strings.TrimSuffix(c, " (Recommended)") }
	if multi {
		var picked []string
		for _, c := range choices {
			if cc := clean(c); strings.EqualFold(cc, "apple") || strings.EqualFold(cc, "plum") {
				picked = append(picked, c)
			}
		}
		if len(picked) == 0 {
			picked = []string{"apple", "plum"}
		}
		return hermes.ClarifyAnswer{Choices: picked}
	}
	for _, c := range choices {
		if strings.EqualFold(clean(c), "red") {
			return hermes.ClarifyAnswer{Choices: []string{c}}
		}
	}
	if len(choices) > 0 {
		return hermes.ClarifyAnswer{Choices: choices[:1]}
	}
	if q := strings.ToLower(question); strings.Contains(q, "colour") || strings.Contains(q, "color") {
		return hermes.ClarifyAnswer{Other: "red"}
	}
	return hermes.ClarifyAnswer{}
}

// subagent records a delegated subagent, calling subagent.list once while it
// runs (at its first subagent.* event) and once after the turn.
func (p *probe) subagent(ctx context.Context) error {
	s, err := p.openM2(ctx)
	if err != nil {
		return err
	}
	defer s.close()
	listed := false
	list := func(when string) {
		out, err := p.call(ctx, s.Conn(), "subagent.list", sessionParams{SessionID: s.ID})
		log.Printf("subagent.list (%s): %.300s %v", when, out, err)
	}
	onEvent := func(f hermes.Frame) {
		if !listed && strings.HasPrefix(eventOf(f).Type, "subagent.") && eventOf(f).Type != "subagent.complete" {
			listed = true
			list("running")
		}
	}
	reply, err := s.runTurn(ctx, hermes.Submission{Text: subagentProbePrompt}, turnHandler{event: onEvent})
	if err != nil {
		return err
	}
	log.Printf("reply: %.200q", reply)
	// delegate may run the subagent in the background: then Hermes wakes the
	// agent with a new turn (display_kind async_delegation_complete).
	woke, err := s.waitWake(ctx, 120*time.Second, onEvent)
	if err != nil {
		return err
	}
	log.Printf("wake-up turn completed: %v", woke)
	if !listed {
		log.Printf("no subagent.* event reached this viewer")
	}
	list("after")
	s.drain(ctx, 3*time.Second)
	return nil
}

// process records a background process: process.list right after the turn
// (while `sleep 20` runs), then waits for the process to finish (and for the
// wake-up turn Hermes may start, display_kind process_complete), then lists
// again.
func (p *probe) process(ctx context.Context) error {
	s, err := p.openM2(ctx)
	if err != nil {
		return err
	}
	defer s.close()
	list := func(when string) {
		out, err := p.call(ctx, s.Conn(), "process.list", sessionParams{SessionID: s.ID})
		log.Printf("process.list (%s): %.400s %v", when, out, err)
	}
	reply, err := s.runTurn(ctx, hermes.Submission{Text: processProbePrompt}, turnHandler{})
	if err != nil {
		return err
	}
	log.Printf("reply: %.200q", reply)
	list("during")
	woke, err := s.waitWake(ctx, 75*time.Second, nil)
	if err != nil {
		return err
	}
	log.Printf("wake-up turn completed: %v", woke)
	list("after")
	s.drain(ctx, 3*time.Second)
	return nil
}

// waitWake records until the next turn on the session completes (a wake-up
// turn started by Hermes itself) or d passes. on sees every notification.
func (s *session) waitWake(ctx context.Context, d time.Duration, on func(hermes.Frame)) (bool, error) {
	deadline := time.NewTimer(d)
	defer deadline.Stop()
	for {
		select {
		case f, ok := <-s.Conn().Inbound():
			if !ok {
				return false, fmt.Errorf("connection closed")
			}
			if f.IsRequest() {
				logRequest(f)
				continue
			}
			if on != nil {
				on(f)
			}
			e, mine := s.see(f)
			if !mine {
				continue
			}
			if eventOf(f).Type == "message.start" {
				log.Printf("message.start after the turn: %.300s", eventOf(f).Payload)
			}
			if _, ok := e.Body.(hermes.MessageComplete); ok {
				return true, nil
			}
		case <-deadline.C:
			return false, nil
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
}
