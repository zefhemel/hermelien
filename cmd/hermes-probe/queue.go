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

// submit sends prompt.submit and logs the receipt.
func (s *session) submit(ctx context.Context, text string, queued bool) (hermes.SubmitResult, error) {
	r, err := s.Submit(ctx, hermes.Submission{Text: text, SubmissionID: newID(), Queued: queued})
	if err != nil {
		return r, fmt.Errorf("%q: %w", text, err)
	}
	log.Printf("prompt.submit queued=%v %q: admission=%s status=%s", queued, text, r.AdmissionID, r.Status)
	return r, nil
}

// queueWatch follows a session's events: completions per admission, the last
// pending list, and the first tool.start.
type queueWatch struct {
	s         *session
	completes map[string]string // admission_id → outcome ("" for a normal reply)
	pending   []hermes.PendingAdmission
	toolStart bool
}

func newQueueWatch(s *session) *queueWatch {
	return &queueWatch{s: s, completes: map[string]string{}}
}

// see records one notification and logs the queue-relevant ones (message
// completions with Hermes's own words, which the typed event normalises).
func (w *queueWatch) see(f hermes.Frame) {
	e, ok := w.s.see(f)
	if !ok {
		return
	}
	fe := eventOf(f)
	switch b := e.Body.(type) {
	case hermes.ToolCall:
		w.toolStart = w.toolStart || !b.Done
	case hermes.SessionInfo:
		if b.Pending != nil {
			w.pending = *b.Pending
			log.Printf("session.info seq=%d running=%v pending=%s", fe.Seq, deref(b.Running), mustJSON(w.pending))
		}
	case hermes.MessageStart, hermes.WakeUp:
		log.Printf("message.start seq=%d admission=%s payload=%.300s", fe.Seq, e.AdmissionID, fe.Payload)
	}
	if text, ok := completeOf(f, e); ok {
		var pl struct {
			Outcome string `json:"outcome"`
			Status  string `json:"status"`
		}
		_ = json.Unmarshal(fe.Payload, &pl)
		w.completes[e.AdmissionID] = pl.Outcome
		log.Printf("message.complete seq=%d admission=%s outcome=%q status=%q text=%.120q", fe.Seq, e.AdmissionID, pl.Outcome, pl.Status, text)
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
		case f, ok := <-w.s.Conn().Inbound():
			if !ok {
				return false, fmt.Errorf("connection closed")
			}
			if f.IsRequest() {
				logRequest(f)
				continue
			}
			w.see(f)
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
func (w *queueWatch) startSlowTurn(ctx context.Context) (hermes.SubmitResult, error) {
	slow, err := w.s.submit(ctx, queueSlowPrompt, false)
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
	s, err := p.openM2(ctx)
	if err != nil {
		return err
	}
	if err := queueAndCancel(ctx, s); err != nil {
		s.close()
		return err
	}
	s.close()
	return p.idleQueued(ctx)
}

func queueAndCancel(ctx context.Context, s *session) error {
	w := newQueueWatch(s)
	slow, err := w.startSlowTurn(ctx)
	if err != nil {
		return err
	}
	one, err := s.submit(ctx, queueOnePrompt, true)
	if err != nil {
		return err
	}
	two, err := s.submit(ctx, queueTwoPrompt, true)
	if err != nil {
		return err
	}
	if ok, err := w.until(ctx, 10*time.Second, func() bool { return w.listed(two.AdmissionID, "queued") }); err != nil {
		return err
	} else if !ok {
		log.Printf("no session.info listed the second queued send within 10 s")
	}
	res, err := s.CancelQueued(ctx, two.AdmissionID)
	log.Printf("prompt.cancel %s: %s %v", two.AdmissionID, res, err)
	done := func() bool {
		_, a := w.completes[slow.AdmissionID]
		_, b := w.completes[one.AdmissionID]
		return a && b
	}
	if ok, err := w.until(ctx, 3*time.Minute, done); err != nil {
		return err
	} else if !ok {
		log.Printf("the slow turn and the first queued send did not both complete")
	}
	_, _ = w.until(ctx, 3*time.Second, func() bool { return false })
	return nil
}

// queueSteer: slow turn, one queued send, steer it into the running turn.
func (p *probe) queueSteer(ctx context.Context) error {
	s, err := p.openM2(ctx)
	if err != nil {
		return err
	}
	if err := queueAndSteer(ctx, s); err != nil {
		s.close()
		return err
	}
	s.close()
	return p.sideTranscript(ctx)
}

func queueAndSteer(ctx context.Context, s *session) error {
	w := newQueueWatch(s)
	slow, err := w.startSlowTurn(ctx)
	if err != nil {
		return err
	}
	q, err := s.submit(ctx, queueSteerPrompt, true)
	if err != nil {
		return err
	}
	if ok, err := w.until(ctx, 10*time.Second, func() bool { return w.listed(q.AdmissionID, "queued") }); err != nil {
		return err
	} else if !ok {
		log.Printf("no session.info listed the queued send within 10 s")
	}
	res, err := s.SteerQueued(ctx, q.AdmissionID)
	log.Printf("prompt.steer_queued %s: %s %v", q.AdmissionID, res, err)
	done := func() bool {
		_, a := w.completes[slow.AdmissionID]
		_, b := w.completes[q.AdmissionID]
		return a && b
	}
	if ok, err := w.until(ctx, 3*time.Minute, done); err != nil {
		return err
	} else if !ok {
		log.Printf("the slow turn and the steered admission did not both complete: %v", w.completes)
	}
	_, _ = w.until(ctx, 3*time.Second, func() bool { return false })
	return nil
}

// idleQueued (unrecorded): a queued send while the Bot Chat is idle, to learn
// whether it runs at once.
func (p *probe) idleQueued(ctx context.Context) error {
	p.unrecorded = true
	defer func() { p.unrecorded = false }()
	s, err := p.openM2(ctx)
	if err != nil {
		return err
	}
	defer s.close()
	w := newQueueWatch(s)
	start := time.Now()
	r, err := s.submit(ctx, queueIdlePrompt, true)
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

// sideTranscript (unrecorded): the latest transcript rows after a steer,
// raw (tool rows and automation rows included; the library's Transcript
// keeps only chat bubbles).
func (p *probe) sideTranscript(ctx context.Context) error {
	p.unrecorded = true
	defer func() { p.unrecorded = false }()
	s, err := p.openM2(ctx)
	if err != nil {
		return err
	}
	defer s.close()
	out, err := p.call(ctx, s.Conn(), "session.transcript", transcriptParams{SessionID: s.ID, Order: "latest", Limit: 6})
	if err != nil {
		return fmt.Errorf("session.transcript: %w", err)
	}
	log.Printf("session.transcript latest 6: %s", redact(out))
	return nil
}
