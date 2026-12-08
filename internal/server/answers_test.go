package server

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"hermelien/internal/hermes"
	"hermelien/internal/journal"
	"hermelien/internal/protocol"
)

func answerOnce(clientID string) protocol.AnswerFrame {
	return protocol.AnswerFrame{ClientID: clientID, PromptID: "p:ap1", AgentID: "default", Choice: protocol.ChoiceOnce}
}

func TestAnswerApprovalJournalsAnswered(t *testing.T) {
	fa := newFakeAgent()
	e := newActionEnv(t, fa, Config{}, nil)
	e.feed(fa, approvalEvent())
	e.waitPrompt("p:ap1", protocol.PromptOpen)
	c := e.synced()

	c.send(answerOnce("a1"))
	if a := c.ack("a1"); a.Result != string(protocol.ResultResolved) || a.MessageID != "" {
		t.Fatalf("ack %+v", a)
	}
	p := e.waitPrompt("p:ap1", protocol.PromptAnswered)
	if p.Answer != "Allowed once" {
		t.Errorf("answer summary %q", p.Answer)
	}
	want := []hermes.Answer{{PromptID: "ap1", Kind: hermes.PromptApproval, Generation: 7, Choice: "once"}}
	if got := fa.answerCalls(); len(got) != 1 || got[0].PromptID != want[0].PromptID || got[0].Kind != want[0].Kind ||
		got[0].Generation != want[0].Generation || got[0].Choice != want[0].Choice {
		t.Fatalf("hermes got %+v, want %+v", got, want)
	}
	// Hermes's own settled event for our answer changes nothing.
	e.feed(fa, hev("approval.settled", "adm1", 7, `{"prompt_id":"ap1"}`))
	// A repeat of the same frame (a client retry) gets the same ack, and
	// Hermes is not asked again.
	c.send(answerOnce("a1"))
	if a := c.ack("a1"); a.Result != string(protocol.ResultResolved) {
		t.Fatalf("repeat ack %+v", a)
	}
	got := readJournal(t, e.j)
	if n := len(fa.answerCalls()); n != 1 {
		t.Errorf("hermes answered %d times", n)
	}
	if got.prompts["p:ap1"].State != protocol.PromptAnswered || got.upserts["p:ap1"] != 2 {
		t.Errorf("journal: %+v (%d upserts)", got.prompts["p:ap1"], got.upserts["p:ap1"])
	}
}

// Two devices (or a double tap) answer the same prompt: Hermes gets one
// answer, the other side sees it as already resolved.
func TestAnswerTwiceIsIdempotent(t *testing.T) {
	fa := newFakeAgent()
	fa.gate = make(chan struct{})
	e := newActionEnv(t, fa, Config{}, nil)
	e.feed(fa, approvalEvent())
	e.waitPrompt("p:ap1", protocol.PromptOpen)
	c1, c2 := e.synced(), e.synced()

	var wg sync.WaitGroup
	for _, x := range []struct {
		c  *client
		id string
	}{{c1, "x1"}, {c2, "x2"}} {
		wg.Add(1)
		go func() { defer wg.Done(); x.c.send(answerOnce(x.id)) }()
	}
	wg.Wait()
	// Exactly one reaches Hermes; the other is acked at once.
	for len(fa.answerCalls()) == 0 {
		if e.ctx.Err() != nil {
			t.Fatal("hermes never got the answer")
		}
		time.Sleep(5 * time.Millisecond)
	}
	acks := map[string]chan protocol.AckFrame{"x1": make(chan protocol.AckFrame, 1), "x2": make(chan protocol.AckFrame, 1)}
	go func() { acks["x1"] <- c1.ack("x1") }()
	go func() { acks["x2"] <- c2.ack("x2") }()
	var early protocol.AckFrame
	select {
	case early = <-acks["x1"]:
	case early = <-acks["x2"]:
	case <-e.ctx.Done():
		t.Fatal("no early ack")
	}
	if early.Result != string(protocol.ResultAlreadyResolved) {
		t.Fatalf("early ack %+v", early)
	}
	close(fa.gate)
	late := <-acks[map[string]string{"x1": "x2", "x2": "x1"}[early.ClientID]]
	if late.Result != string(protocol.ResultResolved) {
		t.Fatalf("late ack %+v", late)
	}
	if n := len(fa.answerCalls()); n != 1 {
		t.Fatalf("hermes answered %d times", n)
	}
	e.waitPrompt("p:ap1", protocol.PromptAnswered)
	// A third tap after the fact: already resolved, no Hermes call.
	c1.send(answerOnce("x3"))
	if a := c1.ack("x3"); a.Result != string(protocol.ResultAlreadyResolved) {
		t.Fatalf("third ack %+v", a)
	}
	if n := len(fa.answerCalls()); n != 1 {
		t.Fatalf("hermes answered %d times", n)
	}
}

func TestAnswerExpired(t *testing.T) {
	fa := newFakeAgent()
	fa.answer = func(hermes.Answer) (hermes.AnswerResult, error) { return hermes.AnswerExpired, nil }
	e := newActionEnv(t, fa, Config{}, nil)
	e.feed(fa, approvalEvent())
	e.waitPrompt("p:ap1", protocol.PromptOpen)
	c := e.synced()
	c.send(answerOnce("a1"))
	if a := c.ack("a1"); a.Result != string(protocol.ResultExpired) {
		t.Fatalf("ack %+v", a)
	}
	if p := e.waitPrompt("p:ap1", protocol.PromptExpired); p.Answer != "" {
		t.Errorf("expired prompt has an answer: %+v", p)
	}
}

// Hermes said someone else answered first.
func TestAnswerAlreadyResolvedByHermes(t *testing.T) {
	fa := newFakeAgent()
	fa.answer = func(hermes.Answer) (hermes.AnswerResult, error) { return hermes.AnswerAlreadyResolved, nil }
	e := newActionEnv(t, fa, Config{}, nil)
	e.feed(fa, approvalEvent())
	e.waitPrompt("p:ap1", protocol.PromptOpen)
	c := e.synced()
	c.send(answerOnce("a1"))
	if a := c.ack("a1"); a.Result != string(protocol.ResultAlreadyResolved) {
		t.Fatalf("ack %+v", a)
	}
	e.waitPrompt("p:ap1", protocol.PromptAnsweredElsewhere)
}

// An answer that does not reach Hermes leaves the prompt open, says so in
// plain words, and can be sent again.
func TestAnswerFailureKeepsPromptOpen(t *testing.T) {
	fa := newFakeAgent()
	var calls int
	fa.answer = func(hermes.Answer) (hermes.AnswerResult, error) {
		calls++
		if calls == 1 {
			return "", hermes.ErrNotConnected
		}
		return hermes.AnswerResolved, nil
	}
	e := newActionEnv(t, fa, Config{}, nil)
	e.feed(fa, approvalEvent())
	e.waitPrompt("p:ap1", protocol.PromptOpen)
	c := e.synced()
	c.send(answerOnce("a1"))
	if x := c.errorFrame("a1"); x.Message != errCopyAnswer {
		t.Fatalf("error %+v", x)
	}
	if got := readJournal(t, e.j); got.prompts["p:ap1"].State != protocol.PromptOpen || got.upserts["p:ap1"] != 1 {
		t.Fatalf("prompt after a failed answer: %+v", got.prompts["p:ap1"])
	}
	c.send(answerOnce("a1")) // the client retries with the same frame
	if a := c.ack("a1"); a.Result != string(protocol.ResultResolved) {
		t.Fatalf("retry ack %+v", a)
	}
	e.waitPrompt("p:ap1", protocol.PromptAnswered)
}

func TestAnswerRejectsBadFrames(t *testing.T) {
	fa := newFakeAgent()
	e := newActionEnv(t, fa, Config{}, nil)
	e.feed(fa, approvalEvent())
	e.feed(fa, hev("connection.request", "adm1", 7, `{"op_id":"op1","timeout_seconds":60}`))
	e.waitPrompt("p:op1", protocol.PromptOpen)
	c := e.synced()
	for i, f := range []protocol.AnswerFrame{
		{ClientID: "b0", PromptID: "p:ap1", AgentID: "default", Choice: "session"},
		{ClientID: "b1", PromptID: "p:ap1", AgentID: "default"},
		{ClientID: "b2", PromptID: "p:op1", AgentID: "default", Choice: "once"},
	} {
		c.send(f)
		if x := c.errorFrame(f.ClientID); x.Message != errCopyBadAnswer {
			t.Errorf("%d: %+v", i, x)
		}
	}
	c.send(protocol.AnswerFrame{ClientID: "b3", PromptID: "p:ap1", AgentID: "nobody", Choice: "once"})
	if x := c.errorFrame("b3"); x.Message != errCopyNoAgent {
		t.Errorf("unknown agent: %+v", x)
	}
	// An unknown prompt is not open: already resolved.
	c.send(protocol.AnswerFrame{ClientID: "b4", PromptID: "p:nope", AgentID: "default", Choice: "once"})
	if a := c.ack("b4"); a.Result != string(protocol.ResultAlreadyResolved) {
		t.Errorf("unknown prompt: %+v", a)
	}
	if n := len(fa.answerCalls()); n != 0 {
		t.Fatalf("hermes got %d answers", n)
	}
	if got := readJournal(t, e.j); got.prompts["p:ap1"].State != protocol.PromptOpen {
		t.Fatalf("prompt %+v", got.prompts["p:ap1"])
	}
}

// Review Focus 2: a prompt that ended while we were not connected (the phone
// slept, Hermes timed it out) is closed by the next resume's open list, live
// and after a restart.
func TestReconnectClosesPromptsNoLongerOpen(t *testing.T) {
	restored := protocol.Prompt{ID: "p:old", AgentID: "default", Kind: protocol.PromptApproval, State: protocol.PromptOpen,
		CreatedAt: time.Now().UTC(), Title: "Hermes wants to delete files or folders", Choices: []protocol.ApprovalChoice{"once", "deny"}}
	fa := newFakeAgent()
	e := newActionEnv(t, fa, Config{}, func(j *journal.Journal) {
		if _, err := j.Append(protocol.PromptUpserted(restored)); err != nil {
			t.Fatal(err)
		}
	})
	e.feed(fa, approvalEvent())
	e.waitPrompt("p:ap1", protocol.PromptOpen)
	c := e.synced()
	// Restored from the journal, not yet confirmed by Hermes: try again.
	c.send(protocol.AnswerFrame{ClientID: "r1", PromptID: "p:old", AgentID: "default", Choice: "once"})
	if x := c.errorFrame("r1"); x.Message != errCopyAnswer {
		t.Fatalf("restored prompt: %+v", x)
	}
	e.feed(fa, hermes.Event{Body: hermes.ResumeSnapshot{}})
	e.waitPrompt("p:old", protocol.PromptExpired)
	e.waitPrompt("p:ap1", protocol.PromptExpired)
	c.send(answerOnce("a1"))
	if a := c.ack("a1"); a.Result != string(protocol.ResultAlreadyResolved) {
		t.Fatalf("ack %+v", a)
	}
	if n := len(fa.answerCalls()); n != 0 {
		t.Fatalf("hermes got %d answers", n)
	}
}

// Review Focus 3: a prompt still open on reconnect is kept (no duplicate)
// and can be answered, live and after a restart.
func TestReconnectKeepsOpenPrompt(t *testing.T) {
	restored := protocol.Prompt{ID: "p:old", AgentID: "default", Kind: protocol.PromptApproval, State: protocol.PromptOpen,
		CreatedAt: time.Now().UTC(), Title: "Hermes wants to delete files or folders", Choices: []protocol.ApprovalChoice{"once", "deny"}}
	fa := newFakeAgent()
	e := newActionEnv(t, fa, Config{}, func(j *journal.Journal) {
		if _, err := j.Append(protocol.PromptUpserted(restored)); err != nil {
			t.Fatal(err)
		}
	})
	e.feed(fa, approvalEvent())
	e.waitPrompt("p:ap1", protocol.PromptOpen)
	e.feed(fa, hermes.Event{Body: hermes.ResumeSnapshot{Prompts: []hermes.OpenPrompt{
		{ID: "ap1", Kind: hermes.PromptApproval, Generation: 7, Command: "rm -rf /tmp/x", Description: "recursive delete", Choices: []string{"once", "deny"}},
		{ID: "old", Kind: hermes.PromptApproval, Generation: 9, Command: "rm -rf /", Description: "delete in root path", Choices: []string{"once", "deny"}},
	}}})
	c := e.synced()
	c.send(answerOnce("a1"))
	if a := c.ack("a1"); a.Result != string(protocol.ResultResolved) {
		t.Fatalf("ack %+v", a)
	}
	c.send(protocol.AnswerFrame{ClientID: "a2", PromptID: "p:old", AgentID: "default", Choice: "deny"})
	if a := c.ack("a2"); a.Result != string(protocol.ResultResolved) {
		t.Fatalf("restored ack %+v", a)
	}
	got := e.waitJournal("both answered", func(j journaled) bool {
		return j.prompts["p:ap1"].State == protocol.PromptAnswered && j.prompts["p:old"].State == protocol.PromptAnswered
	})
	if got.upserts["p:ap1"] != 2 || got.upserts["p:old"] != 2 {
		t.Errorf("duplicate upserts: %v", got.upserts)
	}
	answers := fa.answerCalls()
	if len(answers) != 2 || answers[1].PromptID != "old" || answers[1].Generation != 9 || answers[1].Choice != "deny" {
		t.Fatalf("hermes got %+v", answers)
	}
}

// End to end against the recorded manual-mode approval: a client sends the
// probe message, gets the approval card, answers Allow once, and the reply
// completes.
func TestApprovalEndToEnd(t *testing.T) {
	e := newEnv(t, nil, recDir+"approval.jsonl")
	c := e.dial()
	c.send(protocol.HelloFrame{Cursor: 0})
	c.until(isEvents)
	c.send(protocol.SendFrame{ClientID: "c1", AgentID: "default", Text: "Use the terminal tool to run exactly this one command"})
	var prompt protocol.Prompt
	c.until(func(f any) bool {
		ef, ok := f.(protocol.EventsFrame)
		if !ok {
			return false
		}
		for _, ev := range ef.Events {
			if v, err := ev.Decode(); err == nil {
				if p, ok := v.(protocol.Prompt); ok && p.State == protocol.PromptOpen {
					prompt = p
					return true
				}
			}
		}
		return false
	})
	if prompt.Kind != protocol.PromptApproval || !strings.HasPrefix(prompt.Title, "Hermes wants to ") ||
		!strings.Contains(prompt.Detail, "rm -rf") || fmt.Sprint(prompt.Choices) != "[once always deny]" {
		t.Fatalf("prompt %+v", prompt)
	}
	c.send(protocol.AnswerFrame{ClientID: "ans1", PromptID: prompt.ID, AgentID: "default", Choice: protocol.ChoiceOnce})
	if a := c.ack("ans1"); a.Result != string(protocol.ResultResolved) {
		t.Fatalf("ack %+v", a)
	}
	c.until(agentComplete)
	got := readJournal(t, e.j)
	if p := got.prompts[prompt.ID]; p.State != protocol.PromptAnswered || p.Answer != "Allowed once" || got.upserts[prompt.ID] != 2 {
		t.Fatalf("journaled %+v (%d upserts)", p, got.upserts[prompt.ID])
	}
}

// A phone that loses its connection mid-answer resends the same answer on
// its new connection while the first is still with Hermes: the new
// connection gets the ack too (Hermes is still asked once).
func TestAnswerRepeatOnNewConnectionIsAcked(t *testing.T) {
	fa := newFakeAgent()
	fa.gate = make(chan struct{})
	e := newActionEnv(t, fa, Config{}, nil)
	e.feed(fa, approvalEvent())
	e.waitPrompt("p:ap1", protocol.PromptOpen)
	c1, c2 := e.synced(), e.synced()
	c1.send(answerOnce("x1"))
	for len(fa.answerCalls()) == 0 {
		if e.ctx.Err() != nil {
			t.Fatal("hermes never got the answer")
		}
		time.Sleep(5 * time.Millisecond)
	}
	c2.send(answerOnce("x1"))
	time.Sleep(50 * time.Millisecond) // let the repeat arrive while in flight
	close(fa.gate)
	if a := c2.ack("x1"); a.Result != string(protocol.ResultResolved) {
		t.Fatalf("repeat ack %+v", a)
	}
	if a := c1.ack("x1"); a.Result != string(protocol.ResultResolved) {
		t.Fatalf("first ack %+v", a)
	}
	if n := len(fa.answerCalls()); n != 1 {
		t.Fatalf("hermes answered %d times", n)
	}
}
