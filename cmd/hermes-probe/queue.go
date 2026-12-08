package main

// Queue scripts: Hermes's own server-side prompt queue (the "Up next" tray).
//
//	queue:       a slow turn, two prompt.submit {queued: true} sends behind
//	             it, prompt.cancel of the second, then everything runs out.
//	queue-steer: a slow turn, one queued send, prompt.steer_queued of it.
//
// The recorded connection replays for a client that does capabilities,
// session.list, session.resume, prompt.submit (the slow turn), the queued
// submits and then prompt.cancel / prompt.steer_queued. Probe-only calls (an
// idle queued submit, the transcript read after a steer) run afterwards on
// unrecorded side connections and are only logged.
//
// Live rules: Bot Chat only, idle before each probe, harmless prompts, no
// settings changes, never prompt.replace_queued.

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"time"

	"hermelien/internal/hermes"
)

const (
	queueSlowPrompt  = "Use the terminal tool to run exactly `sleep 20`, then reply with exactly: done"
	queueOnePrompt   = "Reply with exactly: one"
	queueTwoPrompt   = "Reply with exactly: two"
	queueSteerPrompt = "When you reply, add a final line with exactly: steered"
	queueIdlePrompt  = "Reply with exactly: idle"
)

// submitReceipt is prompt.submit's admission receipt.
type submitReceipt struct {
	AdmissionID string `json:"admission_id"`
	Status      string `json:"status"`
}

// submit sends prompt.submit and logs the raw receipt.
func (p *probe) submit(ctx context.Context, s *session, text string, queued bool) (submitReceipt, error) {
	params := map[string]any{"session_id": s.id, "text": text, "submission_id": newID()}
	if queued {
		params["queued"] = true
	}
	out, err := p.call(ctx, s.c, "prompt.submit", params)
	if err != nil {
		return submitReceipt{}, fmt.Errorf("prompt.submit %q: %w", text, err)
	}
	log.Printf("prompt.submit queued=%v %q: %s", queued, text, out)
	var r submitReceipt
	_ = json.Unmarshal(out, &r)
	return r, nil
}

// queueWatch follows a session's events: completions per admission, the last
// pending list, and the first tool.start.
type queueWatch struct {
	s         *session
	completes map[string]string // admission_id → outcome ("" for a normal reply)
	pending   []pendingRow
	toolStart bool
}

type pendingRow struct {
	AdmissionID string   `json:"admission_id"`
	Status      string   `json:"status"`
	Steering    bool     `json:"steering"`
	Controls    []string `json:"controls"`
	Text        string   `json:"text"`
}

func newQueueWatch(s *session) *queueWatch {
	return &queueWatch{s: s, completes: map[string]string{}}
}

// see records one notification and logs the queue-relevant ones.
func (w *queueWatch) see(f hermes.Frame) {
	if eventOf(f).SessionID != w.s.id {
		return
	}
	if eventOf(f).Seq > w.s.lastSeq {
		w.s.lastSeq = eventOf(f).Seq
	}
	switch eventOf(f).Type {
	case "tool.start":
		w.toolStart = true
	case "session.info":
		var pl struct {
			Pending *[]pendingRow `json:"pending"`
			Running *bool         `json:"running"`
		}
		_ = json.Unmarshal(eventOf(f).Payload, &pl)
		if pl.Pending != nil {
			w.pending = *pl.Pending
			log.Printf("session.info seq=%d running=%v pending=%s", eventOf(f).Seq, deref(pl.Running), mustJSON(w.pending))
		}
	case "message.start":
		log.Printf("message.start seq=%d admission=%s payload=%.300s", eventOf(f).Seq, admissionOf(f), eventOf(f).Payload)
	case "message.complete":
		var pl struct {
			Text    any    `json:"text"`
			Outcome string `json:"outcome"`
			Status  string `json:"status"`
		}
		_ = json.Unmarshal(eventOf(f).Payload, &pl)
		a := admissionOf(f)
		w.completes[a] = pl.Outcome
		log.Printf("message.complete seq=%d admission=%s outcome=%q status=%q text=%.120q", eventOf(f).Seq, a, pl.Outcome, pl.Status, fmt.Sprint(pl.Text))
	}
}

func deref(b *bool) any {
	if b == nil {
		return nil
	}
	return *b
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// until feeds notifications to w until cond holds or d passes; it reports
// whether cond held. Server requests are logged, never answered.
func (w *queueWatch) until(ctx context.Context, d time.Duration, cond func() bool) (bool, error) {
	deadline := time.NewTimer(d)
	defer deadline.Stop()
	for !cond() {
		select {
		case f, ok := <-w.s.c.Notifications():
			if !ok {
				return false, fmt.Errorf("connection closed")
			}
			w.see(f)
		case f, ok := <-w.s.c.ServerRequests():
			if ok {
				log.Printf("server request %s %s: not answered", f.Method, f.ID)
			}
		case <-deadline.C:
			return false, nil
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	return true, nil
}

func (w *queueWatch) listed(admission, status string) bool {
	for _, r := range w.pending {
		if r.AdmissionID == admission && (status == "" || r.Status == status) {
			return true
		}
	}
	return false
}

// startSlowTurn submits the slow turn and waits until its sleep runs, so a
// steer has an agent to go to.
func (p *probe) startSlowTurn(ctx context.Context, w *queueWatch) (submitReceipt, error) {
	slow, err := p.submit(ctx, w.s, queueSlowPrompt, false)
	if err != nil {
		return slow, err
	}
	ok, err := w.until(ctx, 60*time.Second, func() bool { return w.toolStart })
	if err != nil {
		return slow, err
	}
	if !ok {
		log.Printf("no tool.start within 60 s; going on")
	}
	return slow, nil
}

// queue: slow turn, two queued sends, cancel the second, run out.
func (p *probe) queue(ctx context.Context) error {
	c, s, err := p.openM2(ctx)
	if err != nil {
		return err
	}
	w := newQueueWatch(s)
	slow, err := p.startSlowTurn(ctx, w)
	if err != nil {
		c.Close()
		return err
	}
	one, err := p.submit(ctx, s, queueOnePrompt, true)
	if err != nil {
		c.Close()
		return err
	}
	two, err := p.submit(ctx, s, queueTwoPrompt, true)
	if err != nil {
		c.Close()
		return err
	}
	if ok, err := w.until(ctx, 10*time.Second, func() bool { return w.listed(two.AdmissionID, "queued") }); err != nil {
		c.Close()
		return err
	} else if !ok {
		log.Printf("no session.info listed the second queued send within 10 s")
	}
	out, err := p.call(ctx, c, "prompt.cancel", map[string]any{"session_id": s.id, "admission_id": two.AdmissionID})
	log.Printf("prompt.cancel %s: %s %v", two.AdmissionID, out, err)
	done := func() bool {
		_, a := w.completes[slow.AdmissionID]
		_, b := w.completes[one.AdmissionID]
		return a && b
	}
	if ok, err := w.until(ctx, 3*time.Minute, done); err != nil {
		c.Close()
		return err
	} else if !ok {
		log.Printf("the slow turn and the first queued send did not both complete")
	}
	_, _ = w.until(ctx, 3*time.Second, func() bool { return false })
	c.Close()
	return p.idleQueued(ctx)
}

// queueSteer: slow turn, one queued send, steer it into the running turn.
func (p *probe) queueSteer(ctx context.Context) error {
	c, s, err := p.openM2(ctx)
	if err != nil {
		return err
	}
	w := newQueueWatch(s)
	slow, err := p.startSlowTurn(ctx, w)
	if err != nil {
		c.Close()
		return err
	}
	q, err := p.submit(ctx, s, queueSteerPrompt, true)
	if err != nil {
		c.Close()
		return err
	}
	if ok, err := w.until(ctx, 10*time.Second, func() bool { return w.listed(q.AdmissionID, "queued") }); err != nil {
		c.Close()
		return err
	} else if !ok {
		log.Printf("no session.info listed the queued send within 10 s")
	}
	out, err := p.call(ctx, c, "prompt.steer_queued", map[string]any{"session_id": s.id, "admission_id": q.AdmissionID})
	log.Printf("prompt.steer_queued %s: %s %v", q.AdmissionID, out, err)
	done := func() bool {
		_, a := w.completes[slow.AdmissionID]
		_, b := w.completes[q.AdmissionID]
		return a && b
	}
	if ok, err := w.until(ctx, 3*time.Minute, done); err != nil {
		c.Close()
		return err
	} else if !ok {
		log.Printf("the slow turn and the steered admission did not both complete: %v", w.completes)
	}
	_, _ = w.until(ctx, 3*time.Second, func() bool { return false })
	c.Close()
	return p.sideTranscript(ctx)
}

// idleQueued (unrecorded): a queued send while the Bot Chat is idle, to learn
// whether it runs at once.
func (p *probe) idleQueued(ctx context.Context) error {
	p.unrecorded = true
	defer func() { p.unrecorded = false }()
	c, s, err := p.openM2(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	w := newQueueWatch(s)
	start := time.Now()
	r, err := p.submit(ctx, s, queueIdlePrompt, true)
	if err != nil {
		return err
	}
	ok, err := w.until(ctx, 60*time.Second, func() bool {
		_, done := w.completes[r.AdmissionID]
		return done
	})
	if err != nil {
		return err
	}
	log.Printf("idle queued send: completed=%v after %s", ok, time.Since(start).Round(time.Millisecond))
	return nil
}

// sideTranscript (unrecorded): the latest transcript rows after a steer.
func (p *probe) sideTranscript(ctx context.Context) error {
	p.unrecorded = true
	defer func() { p.unrecorded = false }()
	c, s, err := p.openM2(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	out, err := p.call(ctx, c, "session.transcript", map[string]any{"session_id": s.id, "order": "latest", "limit": 6})
	if err != nil {
		return fmt.Errorf("session.transcript: %w", err)
	}
	log.Printf("session.transcript latest 6: %s", redact(out))
	return nil
}
