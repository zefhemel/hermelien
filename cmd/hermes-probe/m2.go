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

// openM2 connects with Hermelien's capabilities, resumes the Bot Chat and
// waits until no turn is running on it.
func (p *probe) openM2(ctx context.Context) (*hermes.Conn, *session, error) {
	p.m2 = true
	c, err := p.connect(ctx)
	if err != nil {
		return nil, nil, err
	}
	s, err := p.ensureBotChat(ctx, c)
	if err != nil {
		c.Close()
		return nil, nil, err
	}
	if err := p.waitIdle(ctx, s); err != nil {
		c.Close()
		return nil, nil, err
	}
	return c, s, nil
}

// waitIdle re-resumes the Bot Chat every 10 s while session.resume reports a
// running turn (another client's), so the probe never interleaves with it.
func (p *probe) waitIdle(ctx context.Context, s *session) error {
	for s.running {
		log.Printf("Bot Chat is running a turn; waiting")
		drain(ctx, s.c, 10*time.Second, s)
		if err := ctx.Err(); err != nil {
			return err
		}
		r, err := resume(ctx, s.c, s.id)
		if err != nil {
			return err
		}
		s.running = r.running
		s.lastSeq = max(s.lastSeq, r.lastSeq)
	}
	return nil
}

// runTurn submits text and hands every notification and server request to h
// until the turn's message.complete (matched by admission id when Hermes
// sends one). Handlers run on this goroutine and may call the gateway.
func (p *probe) runTurn(ctx context.Context, s *session, text string, extra map[string]any, h turnHandler) (string, error) {
	params := map[string]any{"session_id": s.id, "text": text, "submission_id": newID()}
	for k, v := range extra {
		params[k] = v
	}
	var sub struct {
		AdmissionID string `json:"admission_id"`
	}
	if err := s.c.Call(ctx, "prompt.submit", params, &sub); err != nil {
		return "", fmt.Errorf("prompt.submit: %w", err)
	}
	reqs := s.c.ServerRequests()
	for {
		select {
		case f, ok := <-s.c.Notifications():
			if !ok {
				return "", fmt.Errorf("connection closed before message.complete")
			}
			if eventOf(f).SessionID == s.id && eventOf(f).Seq > s.lastSeq {
				s.lastSeq = eventOf(f).Seq
			}
			if h.event != nil {
				h.event(f)
			}
			if eventOf(f).Type == "message.complete" && eventOf(f).SessionID == s.id && (admissionOf(f) == "" || admissionOf(f) == sub.AdmissionID) {
				var pl struct {
					Text any `json:"text"`
				}
				_ = json.Unmarshal(eventOf(f).Payload, &pl)
				return fmt.Sprint(pl.Text), nil
			}
		case f, ok := <-reqs:
			if !ok {
				reqs = nil
				continue
			}
			if h.request != nil {
				h.request(f)
			} else {
				log.Printf("server request %s %s: not answered", f.Method, f.ID)
			}
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
}

// admissionOf returns the event's admission_id, or "" when it has none (then
// any message.complete for the session ends the turn).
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

func admissionOf(f hermes.Frame) string {
	var p struct {
		AdmissionID string `json:"admission_id"`
	}
	_ = json.Unmarshal(f.Params, &p)
	return p.AdmissionID
}

// slash runs a slash command on the Bot Chat (slash.exec, as Hermes Desktop does).
func (p *probe) slash(ctx context.Context, s *session, command string) error {
	out, err := p.call(ctx, s.c, "slash.exec", map[string]any{"session_id": s.id, "command": command})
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
	if err := s.c.Call(ctx, "config.get", map[string]any{"key": "approvals.mode"}, &res); err != nil {
		log.Printf("config.get approvals.mode: %v", err)
		return ""
	}
	return res.Value
}

type controlPayload struct {
	PromptID            string          `json:"prompt_id"`
	ExecutionGeneration json.RawMessage `json:"execution_generation"`
	Command             string          `json:"command"`
	Question            string          `json:"question"`
	Choices             []string        `json:"choices"`
	MultiSelect         bool            `json:"multi_select"`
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
	c, s, err := p.openM2(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	cards := 0
	var answered []map[string]any
	reply, err := p.runTurn(ctx, s, approvalProbePrompt, nil, turnHandler{
		event: func(f hermes.Frame) {
			if eventOf(f).Type != "approval.request" || eventOf(f).SessionID != s.id {
				return
			}
			cards++
			var pl controlPayload
			_ = json.Unmarshal(eventOf(f).Payload, &pl)
			choice := "once"
			if !strings.Contains(pl.Command, approvalProbeDir) {
				choice = "deny" // not the probe's command: never allow it
			}
			params := map[string]any{"session_id": s.id, "execution_generation": pl.ExecutionGeneration, "prompt_id": pl.PromptID, "choice": choice}
			log.Printf("approval.request choices=%v; answering %s", pl.Choices, choice)
			out, err := p.call(ctx, c, "approval.respond", params)
			log.Printf("approval.respond: %s %v", out, err)
			answered = append(answered, params)
		},
	})
	if err != nil {
		return err
	}
	log.Printf("approval cards: %d; reply: %.160q", cards, reply)
	drain(ctx, c, 3*time.Second, nil)
	if p.secondAnswer {
		for _, params := range answered {
			out, err := p.call(ctx, c, "approval.respond", params)
			log.Printf("approval.respond (second, after the turn): %s %v", out, err)
		}
		drain(ctx, c, 1500*time.Millisecond, nil)
	}
	return nil
}

// setApprovalMode runs /approvals <mode> on the Bot Chat over an unrecorded
// side connection (once the Bot Chat is idle) and logs approvals.mode
// before and after.
func (p *probe) setApprovalMode(ctx context.Context, mode string) error {
	p.unrecorded = true
	defer func() { p.unrecorded = false }()
	c, s, err := p.openM2(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	log.Printf("approvals.mode before /approvals %s: %q", mode, p.approvalMode(ctx, s))
	if err := p.slash(ctx, s, "/approvals "+mode); err != nil {
		return err
	}
	drain(ctx, c, 1500*time.Millisecond, nil)
	log.Printf("approvals.mode after /approvals %s: %q", mode, p.approvalMode(ctx, s))
	return nil
}

// clarify records questions. Per-question controls (clarify.request events)
// are answered with clarify.respond; a batch (the "clarify" server request,
// when submitted with clarify_batch) with clarify.lock per question.
func (p *probe) clarify(ctx context.Context, batch bool) error {
	c, s, err := p.openM2(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	var extra map[string]any
	if batch {
		extra = map[string]any{"clarify_batch": true}
	}
	reply, err := p.runTurn(ctx, s, clarifyProbePrompt, extra, turnHandler{
		event: func(f hermes.Frame) {
			if eventOf(f).Type != "clarify.request" || eventOf(f).SessionID != s.id {
				return
			}
			var pl controlPayload
			_ = json.Unmarshal(eventOf(f).Payload, &pl)
			answer := clarifyAnswer(pl.Question, pl.Choices, pl.MultiSelect)
			log.Printf("clarify.request %q %v multi=%v; answering %s", pl.Question, pl.Choices, pl.MultiSelect, answer)
			out, err := p.call(ctx, c, "clarify.respond", map[string]any{
				"session_id": s.id, "execution_generation": pl.ExecutionGeneration, "prompt_id": pl.PromptID, "answer": answer,
			})
			log.Printf("clarify.respond: %s %v", out, err)
		},
		request: func(f hermes.Frame) {
			if f.Method != "clarify" {
				log.Printf("server request %s %s: not answered", f.Method, f.ID)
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
				answer := clarifyAnswer(q.Question, q.Choices, q.MultiSelect)
				log.Printf("clarify batch %s %q %v multi=%v; locking %s", q.QID, q.Question, q.Choices, q.MultiSelect, answer)
				out, err := p.call(ctx, c, "clarify.lock", map[string]any{"request_id": rid, "question_id": q.QID, "answer": answer})
				log.Printf("clarify.lock: %s %v", out, err)
			}
		},
	})
	if err != nil {
		return err
	}
	log.Printf("reply: %.200q", reply)
	drain(ctx, c, 3*time.Second, nil)
	return nil
}

// clarifyAnswer picks the probe's answers: "red" for the colour, apple and
// plum (a JSON array string) for the fruits; otherwise the first choice.
func clarifyAnswer(question string, choices []string, multi bool) string {
	clean := func(c string) string { return strings.TrimSuffix(c, " (Recommended)") }
	if multi {
		var picked []string
		for _, c := range choices {
			if c := clean(c); strings.EqualFold(c, "apple") || strings.EqualFold(c, "plum") {
				picked = append(picked, c)
			}
		}
		if len(picked) == 0 {
			picked = []string{"apple", "plum"}
		}
		b, _ := json.Marshal(picked)
		return string(b)
	}
	for _, c := range choices {
		if strings.EqualFold(clean(c), "red") {
			return clean(c)
		}
	}
	if len(choices) > 0 {
		return clean(choices[0])
	}
	if strings.Contains(strings.ToLower(question), "colour") || strings.Contains(strings.ToLower(question), "color") {
		return "red"
	}
	return ""
}

// subagent records a delegated subagent, calling subagent.list once while it
// runs (at its first subagent.* event) and once after the turn.
func (p *probe) subagent(ctx context.Context) error {
	c, s, err := p.openM2(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	listed := false
	list := func(when string) {
		out, err := p.call(ctx, c, "subagent.list", map[string]any{"session_id": s.id})
		log.Printf("subagent.list (%s): %.300s %v", when, out, err)
	}
	reply, err := p.runTurn(ctx, s, subagentProbePrompt, nil, turnHandler{
		event: func(f hermes.Frame) {
			if !listed && strings.HasPrefix(eventOf(f).Type, "subagent.") && eventOf(f).Type != "subagent.complete" {
				listed = true
				list("running")
			}
		},
	})
	if err != nil {
		return err
	}
	log.Printf("reply: %.200q", reply)
	// delegate may run the subagent in the background: then Hermes wakes the
	// agent with a new turn (display_kind async_delegation_complete).
	woke, err := p.waitWake(ctx, s, 120*time.Second, func(f hermes.Frame) {
		if !listed && strings.HasPrefix(eventOf(f).Type, "subagent.") && eventOf(f).Type != "subagent.complete" {
			listed = true
			list("running")
		}
	})
	if err != nil {
		return err
	}
	log.Printf("wake-up turn completed: %v", woke)
	if !listed {
		log.Printf("no subagent.* event reached this viewer")
	}
	list("after")
	drain(ctx, c, 3*time.Second, nil)
	return nil
}

// process records a background process: process.list right after the turn
// (while `sleep 20` runs), then waits for the process to finish (and for the
// wake-up turn Hermes may start, display_kind process_complete), then lists
// again.
func (p *probe) process(ctx context.Context) error {
	c, s, err := p.openM2(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	list := func(when string) {
		out, err := p.call(ctx, c, "process.list", map[string]any{"session_id": s.id})
		log.Printf("process.list (%s): %.400s %v", when, out, err)
	}
	reply, err := p.runTurn(ctx, s, processProbePrompt, nil, turnHandler{})
	if err != nil {
		return err
	}
	log.Printf("reply: %.200q", reply)
	list("during")
	woke, err := p.waitWake(ctx, s, 75*time.Second, nil)
	if err != nil {
		return err
	}
	log.Printf("wake-up turn completed: %v", woke)
	list("after")
	drain(ctx, c, 3*time.Second, nil)
	return nil
}

// waitWake records until the next turn on the session completes (a wake-up
// turn started by Hermes itself) or d passes. on sees every notification.
func (p *probe) waitWake(ctx context.Context, s *session, d time.Duration, on func(hermes.Frame)) (bool, error) {
	deadline := time.NewTimer(d)
	defer deadline.Stop()
	for {
		select {
		case f, ok := <-s.c.Notifications():
			if !ok {
				return false, fmt.Errorf("connection closed")
			}
			if on != nil {
				on(f)
			}
			if eventOf(f).SessionID == s.id && eventOf(f).Type == "message.start" {
				log.Printf("message.start after the turn: %.300s", eventOf(f).Payload)
			}
			if eventOf(f).SessionID == s.id && eventOf(f).Type == "message.complete" {
				return true, nil
			}
		case f, ok := <-s.c.ServerRequests():
			if ok {
				log.Printf("server request %s %s: not answered", f.Method, f.ID)
			}
		case <-deadline.C:
			return false, nil
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
}
