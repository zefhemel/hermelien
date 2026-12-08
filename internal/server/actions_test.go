package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"hermelien/internal/hermes"
	"hermelien/internal/journal"
	"hermelien/internal/protocol"
	"hermelien/internal/translate"
)

// fakeAgent is a stubPort that answers prompts and controls tasks as told,
// recording every call.
type fakeAgent struct {
	*stubPort

	mu        sync.Mutex
	answers   []hermes.Answer
	answer    func(hermes.Answer) (hermes.AnswerResult, error) // nil: resolved
	gate      chan struct{}                                    // non-nil: Answer waits for it
	calls     []string
	steerOK   bool
	stopErr   error // StopSubagent's error
	subagents func() ([]hermes.Subagent, error)
	processes func() ([]hermes.Process, error)
	queueRes  hermes.QueueResult // CancelQueued's and SteerQueued's answer ("": done)
}

func newFakeAgent() *fakeAgent {
	return &fakeAgent{stubPort: newStubPort(0, time.Unix(1_800_000_000, 0)), steerOK: true}
}

func (f *fakeAgent) Answer(ctx context.Context, a hermes.Answer) (hermes.AnswerResult, error) {
	f.mu.Lock()
	f.answers = append(f.answers, a)
	gate, answer := f.gate, f.answer
	f.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	if answer != nil {
		return answer(a)
	}
	return hermes.AnswerResolved, nil
}

func (f *fakeAgent) record(call string) {
	f.mu.Lock()
	f.calls = append(f.calls, call)
	f.mu.Unlock()
}

func (f *fakeAgent) Subagents(context.Context) ([]hermes.Subagent, error) {
	f.record("list subagents")
	f.mu.Lock()
	fn := f.subagents
	f.mu.Unlock()
	if fn == nil {
		return []hermes.Subagent{}, nil
	}
	return fn()
}

func (f *fakeAgent) Processes(context.Context) ([]hermes.Process, error) {
	f.record("list processes")
	f.mu.Lock()
	fn := f.processes
	f.mu.Unlock()
	if fn == nil {
		return []hermes.Process{}, nil
	}
	return fn()
}

func (f *fakeAgent) StopSubagent(_ context.Context, id string) error {
	f.record("stop subagent " + id)
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stopErr
}

func (f *fakeAgent) SteerSubagent(_ context.Context, id, text string) (bool, error) {
	f.record("steer subagent " + id + ": " + text)
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.steerOK, nil
}

func (f *fakeAgent) StopProcess(_ context.Context, id string) error {
	f.record("stop process " + id)
	return nil
}

func (f *fakeAgent) StopTurn(_ context.Context, gen int64) error {
	f.record(fmt.Sprintf("stop turn %d", gen))
	return nil
}

func (f *fakeAgent) CancelQueued(_ context.Context, admissionID string) (hermes.QueueResult, error) {
	f.record("cancel " + admissionID)
	return f.queueResult(), nil
}

func (f *fakeAgent) SteerQueued(_ context.Context, admissionID string) (hermes.QueueResult, error) {
	f.record("steer " + admissionID)
	return f.queueResult(), nil
}

func (f *fakeAgent) queueResult() hermes.QueueResult {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.queueRes == "" {
		return hermes.QueueDone
	}
	return f.queueRes
}

func (f *fakeAgent) answerCalls() []hermes.Answer {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]hermes.Answer(nil), f.answers...)
}

// actionCalls are the recorded calls other than the refresh's lists.
func (f *fakeAgent) actionCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		if !strings.HasPrefix(c, "list ") {
			out = append(out, c)
		}
	}
	return out
}

func newActionEnv(t *testing.T, fa *fakeAgent, cfg Config, prep func(j *journal.Journal)) *env {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	j := openJournal(t)
	if prep != nil {
		prep(j)
	}
	cfg.Static = os.DirFS(t.TempDir())
	srv := New(cfg, map[string]AgentPort{"default": fa}, j)
	done := make(chan struct{})
	go func() { srv.Run(ctx); close(done) }()
	hs := httptest.NewServer(srv)
	t.Cleanup(func() {
		hs.CloseClientConnections()
		hs.Close()
		cancel()
		<-done
	})
	return &env{t: t, j: j, srv: srv, hs: hs, ctx: ctx}
}

// feed hands the server one Hermes event.
func (e *env) feed(fa *fakeAgent, ev hermes.Event) {
	e.t.Helper()
	ev.AgentID = "default"
	select {
	case fa.events <- ev:
	case <-e.ctx.Done():
		e.t.Fatal("the server did not take the event")
	}
}

// hev is the event an agent delivers for a Hermes session event of kind.
func hev(kind, adm string, gen int64, payload string) hermes.Event {
	return hermes.DecodeEvent(json.RawMessage(fmt.Sprintf(`{"type":%q,"admission_id":%q,"execution_generation":%d,"payload":%s}`,
		kind, adm, gen, payload)))
}

// delivered is e as the agent "default" delivers it at cursor.
func delivered(e hermes.Event, cursor string) hermes.Event {
	e.AgentID, e.Cursor = "default", cursor
	return e
}

const approvalPayload = `{"kind":"approval","prompt_id":"ap1","command":"rm -rf /tmp/x","description":"recursive delete","choices":["once","deny","session","always"],"timeout_s":300}`

func approvalEvent() hermes.Event { return hev("approval.request", "adm1", 7, approvalPayload) }

// journaled folds the journal into the latest prompt and task of every id
// and counts their upserts.
type journaled struct {
	prompts map[string]protocol.Prompt
	tasks   map[string]protocol.Task
	upserts map[string]int
}

func readJournal(t *testing.T, j *journal.Journal) journaled {
	t.Helper()
	out := journaled{prompts: map[string]protocol.Prompt{}, tasks: map[string]protocol.Task{}, upserts: map[string]int{}}
	events, _, err := j.Since(0, 1_000_000)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		v, err := e.Decode()
		if err != nil {
			continue
		}
		switch d := v.(type) {
		case protocol.Prompt:
			out.prompts[d.ID] = d
			out.upserts[d.ID]++
		case protocol.Task:
			out.tasks[d.ID] = d
			out.upserts[d.ID]++
		}
	}
	return out
}

// waitJournal polls the journal until ok holds.
func (e *env) waitJournal(what string, ok func(journaled) bool) journaled {
	e.t.Helper()
	for {
		got := readJournal(e.t, e.j)
		if ok(got) {
			return got
		}
		if e.ctx.Err() != nil {
			e.t.Fatalf("timed out waiting for %s: prompts %+v tasks %+v", what, got.prompts, got.tasks)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (e *env) waitPrompt(id string, state protocol.PromptState) protocol.Prompt {
	e.t.Helper()
	got := e.waitJournal(id+" "+string(state), func(j journaled) bool { return j.prompts[id].State == state })
	return got.prompts[id]
}

func (e *env) waitTask(id string, state protocol.TaskState) protocol.Task {
	e.t.Helper()
	got := e.waitJournal(id+" "+string(state), func(j journaled) bool { return j.tasks[id].State == state })
	return got.tasks[id]
}

func (e *env) synced() *client {
	e.t.Helper()
	c := e.dial()
	c.send(protocol.HelloFrame{Cursor: 0})
	c.until(isEvents)
	return c
}

func ackOf(clientID string) func(any) bool {
	return func(f any) bool { a, ok := f.(protocol.AckFrame); return ok && a.ClientID == clientID }
}

func errorOf(clientID string) func(any) bool {
	return func(f any) bool { x, ok := f.(protocol.ErrorFrame); return ok && x.ClientID == clientID }
}

func (c *client) ack(clientID string) protocol.AckFrame {
	c.t.Helper()
	got := c.until(func(f any) bool { return ackOf(clientID)(f) || errorOf(clientID)(f) })
	a, ok := got[len(got)-1].(protocol.AckFrame)
	if !ok {
		c.t.Fatalf("want an ack for %s, got %+v", clientID, got[len(got)-1])
	}
	return a
}

func (c *client) errorFrame(clientID string) protocol.ErrorFrame {
	c.t.Helper()
	got := c.until(func(f any) bool { return ackOf(clientID)(f) || errorOf(clientID)(f) })
	x, ok := got[len(got)-1].(protocol.ErrorFrame)
	if !ok {
		c.t.Fatalf("want an error for %s, got %+v", clientID, got[len(got)-1])
	}
	return x
}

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

const (
	subagentStart = `{"subagent_id":"sa-1","goal":"Find a flight"}`
	processDone   = `{"name":"terminal","tool_id":"c1","args":{"background":true,"command":"sleep 20"},"result":"{\"session_id\":\"proc_ab\"}"}`
	todos         = `{"todos":[{"id":"1","content":"Read the logs","status":"in_progress"}]}`
)

func TestStopTaskRoutesByKind(t *testing.T) {
	fa := newFakeAgent()
	e := newActionEnv(t, fa, Config{}, nil)
	e.feed(fa, hev("subagent.start", "adm", 5, subagentStart))
	e.feed(fa, hev("tool.complete", "adm", 5, processDone))
	e.feed(fa, hev("todo.updated", "adm", 5, todos))
	e.waitTask("t:turn:adm", protocol.TaskRunning)
	c := e.synced()

	for i, id := range []string{"t:sa-1", "t:proc_ab", "t:turn:adm"} {
		cid := fmt.Sprintf("s%d", i)
		c.send(protocol.TaskActionFrame{ClientID: cid, TaskID: id, AgentID: "default", Action: protocol.TaskActionStop})
		if a := c.ack(cid); a.Result != "" || a.MessageID != "" {
			t.Errorf("%s: ack %+v", id, a)
		}
	}
	c.send(protocol.TaskActionFrame{ClientID: "st1", TaskID: "t:sa-1", AgentID: "default", Action: protocol.TaskActionSteer, Text: " Only direct flights "})
	c.ack("st1")
	want := []string{"stop subagent sa-1", "stop process proc_ab", "stop turn 5", "steer subagent sa-1: Only direct flights"}
	if got := fa.actionCalls(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("calls %q, want %q", got, want)
	}

	// Rejected steering, steering what cannot be steered, unknown tasks.
	fa.mu.Lock()
	fa.steerOK = false
	fa.mu.Unlock()
	c.send(protocol.TaskActionFrame{ClientID: "st2", TaskID: "t:sa-1", AgentID: "default", Action: protocol.TaskActionSteer, Text: "hurry"})
	if x := c.errorFrame("st2"); x.Message != errCopyNoSteer {
		t.Errorf("rejected steer: %+v", x)
	}
	c.send(protocol.TaskActionFrame{ClientID: "st3", TaskID: "t:proc_ab", AgentID: "default", Action: protocol.TaskActionSteer, Text: "hurry"})
	if x := c.errorFrame("st3"); x.Message != errCopyNoSteer {
		t.Errorf("process steer: %+v", x)
	}
	c.send(protocol.TaskActionFrame{ClientID: "st4", TaskID: "t:nope", AgentID: "default", Action: protocol.TaskActionStop})
	if x := c.errorFrame("st4"); x.Message != errCopyTaskGone {
		t.Errorf("unknown task: %+v", x)
	}
	c.send(protocol.TaskActionFrame{ClientID: "st5", TaskID: "t:sa-1", AgentID: "default", Action: protocol.TaskActionSteer, Text: "  "})
	if x := c.errorFrame("st5"); x.Message != errCopyBadTask {
		t.Errorf("empty steer: %+v", x)
	}
	if got := fa.actionCalls(); len(got) != 5 {
		t.Fatalf("calls %q", got)
	}
}

// Stopping fails in Hermes: the owner is told in plain words.
func TestStopTaskFailure(t *testing.T) {
	fa := newFakeAgent()
	fa.stopErr = errors.New("subagent.interrupt: rpc error 5000: boom")
	e := newActionEnv(t, fa, Config{}, nil)
	e.feed(fa, hev("subagent.start", "adm", 5, subagentStart))
	e.waitTask("t:sa-1", protocol.TaskRunning)
	c := e.synced()
	c.send(protocol.TaskActionFrame{ClientID: "s1", TaskID: "t:sa-1", AgentID: "default", Action: protocol.TaskActionStop})
	if x := c.errorFrame("s1"); x.Message != errCopyTaskAction {
		t.Fatalf("error %+v", x)
	}
}

func TestSnapshotIncludesOpenPromptsAndRecentTasks(t *testing.T) {
	now := time.Now().UTC()
	old := now.Add(-48 * time.Hour)
	fa := newFakeAgent()
	e := newActionEnv(t, fa, Config{}, func(j *journal.Journal) {
		var evs []protocol.Event
		for i := 0; i < 50; i++ {
			evs = append(evs, protocol.MessageUpserted(protocol.Message{
				ID: fmt.Sprintf("m%d", i), AgentID: "default", Role: protocol.RoleAgent, Text: "x",
				State: protocol.StateComplete, CreatedAt: time.Unix(int64(1000+i), 0),
			}))
		}
		evs = append(evs,
			protocol.PromptUpserted(protocol.Prompt{ID: "p:open", AgentID: "default", Kind: protocol.PromptQuestion, State: protocol.PromptOpen, CreatedAt: now, Title: "Hermes has a question",
				Questions: []protocol.Question{{ID: "q", Text: "Which?", Recommended: -1}}}),
			protocol.PromptUpserted(protocol.Prompt{ID: "p:done", AgentID: "default", Kind: protocol.PromptApproval, State: protocol.PromptAnswered, CreatedAt: now, Title: "x", Answer: "Allowed once"}),
			protocol.TaskUpserted(protocol.Task{ID: "t:proc_run", AgentID: "default", Kind: protocol.TaskProcess, State: protocol.TaskRunning, Title: "Running a command in the background", StartedAt: now, CanStop: true}),
			protocol.TaskUpserted(protocol.Task{ID: "t:sa-done", AgentID: "default", Kind: protocol.TaskSubagent, State: protocol.TaskDone, Title: "Recent", StartedAt: now, EndedAt: &now}),
			protocol.TaskUpserted(protocol.Task{ID: "t:sa-old", AgentID: "default", Kind: protocol.TaskSubagent, State: protocol.TaskDone, Title: "Old", StartedAt: old, EndedAt: &old}),
		)
		if _, err := j.Append(evs...); err != nil {
			t.Fatal(err)
		}
		if err := j.Compact(5); err != nil {
			t.Fatal(err)
		}
	})
	c := e.dial()
	c.send(protocol.HelloFrame{Cursor: 2})
	got := c.until(func(f any) bool { _, ok := f.(protocol.SnapshotFrame); return ok || isEvents(f) })
	snap, ok := got[len(got)-1].(protocol.SnapshotFrame)
	if !ok {
		t.Fatalf("want snapshot, got %s", describe(got))
	}
	var ps, ts []string
	for _, p := range snap.Prompts {
		ps = append(ps, p.ID)
	}
	for _, tk := range snap.Tasks {
		ts = append(ts, tk.ID)
	}
	if strings.Join(ps, ",") != "p:open" || strings.Join(ts, ",") != "t:proc_run,t:sa-done" {
		t.Fatalf("snapshot prompts %v tasks %v", ps, ts)
	}
}

// The periodic refresh settles background work whose events were missed,
// and journals only changes.
func TestRefreshTasksJournalsChangesOnly(t *testing.T) {
	fa := newFakeAgent()
	var mu sync.Mutex
	status := "running"
	fa.processes = func() ([]hermes.Process, error) {
		mu.Lock()
		defer mu.Unlock()
		code := 3
		return []hermes.Process{{ID: "proc_ab", Status: status, ExitCode: &code}}, nil
	}
	fa.subagents = func() ([]hermes.Subagent, error) { return nil, hermes.ErrNotConnected }
	e := newActionEnv(t, fa, Config{TaskRefresh: 10 * time.Millisecond}, nil)
	e.feed(fa, hev("tool.complete", "adm", 5, processDone))
	e.feed(fa, hev("subagent.start", "adm", 5, subagentStart))
	e.waitTask("t:sa-1", protocol.TaskRunning)
	// Several refreshes while nothing changes.
	for n := 0; n < 3; {
		fa.mu.Lock()
		n = strings.Count(strings.Join(fa.calls, "|"), "list processes")
		fa.mu.Unlock()
		if e.ctx.Err() != nil {
			t.Fatal("no refreshes")
		}
		time.Sleep(5 * time.Millisecond)
	}
	got := readJournal(t, e.j)
	if got.upserts["t:proc_ab"] != 1 || got.upserts["t:sa-1"] != 1 {
		t.Fatalf("refresh journaled no-ops: %v", got.upserts)
	}
	mu.Lock()
	status = "exited"
	mu.Unlock()
	tk := e.waitTask("t:proc_ab", protocol.TaskFailed)
	if tk.Summary != "Finished with an error (exit code 3)" || tk.EndedAt == nil {
		t.Fatalf("task %+v", tk)
	}
	// Not connected for subagents: the subagent is left alone.
	if got := readJournal(t, e.j); got.tasks["t:sa-1"].State != protocol.TaskRunning {
		t.Fatalf("subagent %+v", got.tasks["t:sa-1"])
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

// Ended tasks are not stopped or steered again, and a subagent that no
// longer accepts steering is not steered.
func TestTaskActionOnEndedOrUnsteerableTask(t *testing.T) {
	fa := newFakeAgent()
	e := newActionEnv(t, fa, Config{}, nil)
	e.feed(fa, hev("subagent.start", "adm", 5, subagentStart))
	e.waitTask("t:sa-1", protocol.TaskRunning)
	// A refresh learns it stopped accepting steering.
	e.srv.agents["default"].commit(e.srv, func(tr *translate.Translator) []protocol.Event {
		return tr.ReconcileSubagents([]hermes.Subagent{{ID: "sa-1", Status: hermes.SubagentStatusRunning, AcceptingSteer: false}})
	})
	c := e.synced()
	c.send(protocol.TaskActionFrame{ClientID: "st1", TaskID: "t:sa-1", AgentID: "default", Action: protocol.TaskActionSteer, Text: "hurry"})
	if x := c.errorFrame("st1"); x.Message != errCopyNoSteer {
		t.Errorf("unsteerable: %+v", x)
	}
	e.feed(fa, hev("subagent.complete", "adm", 5, `{"subagent_id":"sa-1","status":"completed","summary":"done"}`))
	e.waitTask("t:sa-1", protocol.TaskDone)
	c.send(protocol.TaskActionFrame{ClientID: "st2", TaskID: "t:sa-1", AgentID: "default", Action: protocol.TaskActionStop})
	if x := c.errorFrame("st2"); x.Message != errCopyTaskGone {
		t.Errorf("ended stop: %+v", x)
	}
	if got := fa.actionCalls(); len(got) != 0 {
		t.Fatalf("calls %q", got)
	}
}

// queuedEnv has the bot busy and Hermelien's send q1 waiting in Hermes's
// queue as admission A1 (steerable).
func queuedEnv(t *testing.T) (*env, *fakeAgent, *client) {
	t.Helper()
	fa := newFakeAgent()
	fa.queued.Store(true)
	e := newActionEnv(t, fa, Config{}, nil)
	c := e.synced()
	e.busy(fa)
	c.send(protocol.SendFrame{ClientID: "q1", AgentID: "default", Text: "later"})
	c.ack("q1")
	started := `{"admission_id":"T1","input_id":"x","status":"started","automation":true,"text":"t"}`
	e.feed(fa, sessionInfo(true, started, pendingRow("A1", "q1", "queued", "later", "steer")))
	e.waitUpserts("u:q1", 2)
	return e, fa, c
}

func queueAction(clientID, messageID string, action protocol.QueueAction) protocol.QueueActionFrame {
	return protocol.QueueActionFrame{ClientID: clientID, AgentID: "default", MessageID: messageID, Action: action}
}

func TestQueueActionCancel(t *testing.T) {
	e, fa, c := queuedEnv(t)
	c.send(queueAction("x1", "u:q1", protocol.QueueActionCancel))
	if a := c.ack("x1"); a.Result != string(protocol.ResultDone) {
		t.Fatalf("ack %+v", a)
	}
	// Journaled before the ack, without waiting for Hermes's events.
	got := upsertsOf(t, e.j, "u:q1")
	if s := states(got); !reflect.DeepEqual(s, []string{"queued", "queued+steer", "cancelled"}) {
		t.Fatalf("states %q", s)
	}
	if last := got[len(got)-1]; last.Text != "later" || !last.CreatedAt.Equal(got[0].CreatedAt) {
		t.Fatalf("cancel changed the message: %+v", last)
	}
	if calls := fa.actionCalls(); !reflect.DeepEqual(calls, []string{"cancel A1"}) {
		t.Fatalf("calls %q", calls)
	}
	// A cancel Hermelien made is final, even against a later "complete".
	done := got[len(got)-1]
	done.State = protocol.StateComplete
	if evs, _ := e.srv.hub.upsertUser([]protocol.Event{protocol.MessageUpserted(done)}, sentNow); len(evs) != 0 {
		t.Fatalf("own cancel overridden: %+v", evs)
	}
	// Hermes's own news of it changes nothing.
	e.feed(fa, hev("message.complete", "A1", 0, `{"outcome":"cancelled"}`))
	e.feed(fa, sessionInfo(true, `{"admission_id":"T1","input_id":"x","status":"started","automation":true,"text":"t"}`))
	e.feed(fa, hev("message.complete", "T1", 1, `{"text":"done","status":"complete"}`))
	e.waitJournal("idle", func(journaled) bool { return e.srv.idx.status("default") == "" })
	if n := len(upsertsOf(t, e.j, "u:q1")); n != 3 {
		t.Errorf("%d upserts after Hermes's news", n)
	}
}

func TestQueueActionSteer(t *testing.T) {
	e, fa, c := queuedEnv(t)
	c.send(queueAction("x1", "u:q1", protocol.QueueActionSteer))
	if a := c.ack("x1"); a.Result != string(protocol.ResultDone) {
		t.Fatalf("ack %+v", a)
	}
	if s := states(upsertsOf(t, e.j, "u:q1")); !reflect.DeepEqual(s, []string{"queued", "queued+steer", "steering"}) {
		t.Fatalf("states %q", s)
	}
	if calls := fa.actionCalls(); !reflect.DeepEqual(calls, []string{"steer A1"}) {
		t.Fatalf("calls %q", calls)
	}
	// Hermes lists it steering, then the turn takes it.
	started := `{"admission_id":"T1","input_id":"x","status":"started","automation":true,"text":"t"}`
	e.feed(fa, sessionInfo(true, started, `{"admission_id":"A1","input_id":"q1","status":"queued","steering":true,"automation":false,"text":"later"}`))
	e.feed(fa, sessionInfo(true, started))
	got := e.waitUpserts("u:q1", 4)
	if s := states(got); !reflect.DeepEqual(s, []string{"queued", "queued+steer", "steering", "complete"}) {
		t.Fatalf("states %q", s)
	}
	// Sent when the turn took it: it is re-stamped then, so it sits after
	// what came before the steer took effect (live and after a reload).
	if !got[3].CreatedAt.After(got[2].CreatedAt) {
		t.Errorf("consumed steer kept its send time %v (sent %v)", got[3].CreatedAt, got[2].CreatedAt)
	}
}

func TestQueueActionRefusals(t *testing.T) {
	e, fa, c := queuedEnv(t)
	for i, tc := range []struct {
		res    hermes.QueueResult
		result protocol.QueueResult
		err    string
	}{
		{hermes.QueueStarted, protocol.ResultStarted, "It already started."},
		{hermes.QueueGone, protocol.ResultGone, ""},
		{hermes.QueueUnavailable, protocol.ResultUnavailable, "It can't take that right now."},
	} {
		fa.mu.Lock()
		fa.queueRes = tc.res
		fa.mu.Unlock()
		id := fmt.Sprintf("r%d", i)
		c.send(queueAction(id, "u:q1", protocol.QueueActionSteer))
		if a := c.ack(id); a.Result != string(tc.result) {
			t.Fatalf("%s: ack %+v", tc.res, a)
		}
		if tc.err != "" {
			if x := c.errorFrame(id); x.Message != tc.err {
				t.Fatalf("%s: error %+v", tc.res, x)
			}
		} else {
			c.quiet(100*time.Millisecond, errorOf(id))
		}
	}
	// Refusals leave the message as it was.
	if s := states(upsertsOf(t, e.j, "u:q1")); !reflect.DeepEqual(s, []string{"queued", "queued+steer"}) {
		t.Fatalf("states %q", s)
	}
	n := len(fa.actionCalls())

	// Unknown, or not waiting: Hermes is not asked.
	c.send(queueAction("u1", "u:nope", protocol.QueueActionCancel))
	if x := c.errorFrame("u1"); x.Message != errCopyBadTask {
		t.Errorf("unknown message: %+v", x)
	}
	c.send(queueAction("u2", "a:A1", protocol.QueueActionCancel))
	if x := c.errorFrame("u2"); x.Message != errCopyBadTask {
		t.Errorf("not a user message: %+v", x)
	}
	e.feed(fa, hev("message.complete", "T1", 1, `{"text":"done","status":"complete"}`))
	e.feed(fa, hev("message.start", "A1", 2, `{}`))
	e.waitUpserts("u:q1", 3)
	c.send(queueAction("u3", "u:q1", protocol.QueueActionCancel))
	if x := c.errorFrame("u3"); x.Message != "It already started." {
		t.Errorf("started message: %+v", x)
	}
	if got := fa.actionCalls(); len(got) != n {
		t.Fatalf("hermes asked: %q", got[n:])
	}
}

func TestQueueActionIdempotent(t *testing.T) {
	e, fa, c := queuedEnv(t)
	// Twice at once (a repeat while in flight is told the outcome once),
	// then again once it is done.
	c.send(queueAction("x1", "u:q1", protocol.QueueActionCancel))
	c.send(queueAction("x1", "u:q1", protocol.QueueActionCancel))
	if a := c.ack("x1"); a.Result != string(protocol.ResultDone) {
		t.Fatalf("ack %+v", a)
	}
	c.send(queueAction("x1", "u:q1", protocol.QueueActionCancel))
	if a := c.ack("x1"); a.Result != string(protocol.ResultDone) {
		t.Fatalf("ack %+v", a)
	}
	// A later repeat (another connection) too.
	c2 := e.synced()
	c2.send(queueAction("x1", "u:q1", protocol.QueueActionCancel))
	if a := c2.ack("x1"); a.Result != string(protocol.ResultDone) {
		t.Fatalf("repeat ack %+v", a)
	}
	if calls := fa.actionCalls(); !reflect.DeepEqual(calls, []string{"cancel A1"}) {
		t.Fatalf("calls %q", calls)
	}
	if n := len(upsertsOf(t, e.j, "u:q1")); n != 3 {
		t.Errorf("%d upserts", n)
	}
}

// journalUser is a user message as journaled by an earlier run.
func journalUser(t *testing.T, j *journal.Journal, clientID string, state protocol.MessageState, at time.Time) {
	t.Helper()
	m := protocol.Message{ID: "u:" + clientID, AgentID: "default", ClientID: clientID, Role: protocol.RoleUser,
		Text: "text of " + clientID, State: state, CreatedAt: at}
	if _, err := j.Append(protocol.MessageUpserted(m)); err != nil {
		t.Fatal(err)
	}
}

// resumeAfterGap is the first resume after a (re)start: Hermes's queue as it
// is now.
func resumeAfterGap(rows ...hermes.PendingAdmission) hermes.Event {
	rows = append([]hermes.PendingAdmission{{AdmissionID: "T1", InputID: "x", Status: "started", Automation: true, Text: "t"}}, rows...)
	return hermes.Event{Body: hermes.ResumeSnapshot{Gap: true, Running: true, Pending: rows}}
}

// Messages that waited when Hermelien stopped: the ones Hermes no longer
// lists ran (or were steered in) meanwhile and are complete; the ones still
// listed keep waiting and can be cancelled as before.
func TestRestartSettlesStaleQueued(t *testing.T) {
	fa := newFakeAgent()
	at := time.Now().Add(-time.Hour).UTC()
	e := newActionEnv(t, fa, Config{}, func(j *journal.Journal) {
		journalUser(t, j, "q-stale", protocol.StateQueued, at)
		journalUser(t, j, "q-steer", protocol.StateSteering, at.Add(time.Second))
		journalUser(t, j, "q-live", protocol.StateQueued, at.Add(2*time.Second))
	})
	c := e.synced()
	e.feed(fa, resumeAfterGap(hermes.PendingAdmission{AdmissionID: "A2", InputID: "q-live", Status: "queued", Text: "text of q-live", Controls: []string{"steer"}}))

	for _, id := range []string{"u:q-stale", "u:q-steer"} {
		got := e.waitUpserts(id, 2)
		if last := got[len(got)-1]; last.State != protocol.StateComplete || last.Text != "text of "+id[2:] || !last.CreatedAt.Equal(got[0].CreatedAt) {
			t.Fatalf("%s: %+v", id, last)
		}
	}
	if s := states(e.waitUpserts("u:q-live", 2)); !reflect.DeepEqual(s, []string{"queued", "queued+steer"}) {
		t.Fatalf("still waiting: %q", s)
	}

	c.send(queueAction("x1", "u:q-live", protocol.QueueActionCancel))
	if a := c.ack("x1"); a.Result != string(protocol.ResultDone) {
		t.Fatalf("ack %+v", a)
	}
	if calls := fa.actionCalls(); !reflect.DeepEqual(calls, []string{"cancel A2"}) {
		t.Fatalf("calls %q", calls)
	}
	if s := states(upsertsOf(t, e.j, "u:q-live")); !reflect.DeepEqual(s, []string{"queued", "queued+steer", "cancelled"}) {
		t.Fatalf("cancelled: %q", s)
	}
	for _, id := range []string{"u:q-stale", "u:q-steer"} {
		if n := len(upsertsOf(t, e.j, id)); n != 2 {
			t.Errorf("%s: %d upserts", id, n)
		}
	}
}

// A cancelled the translator reported (the row left Hermes's list without a
// start) is not final: Hermes listing it as started later makes it complete.
func TestReportedCancelYieldsToComplete(t *testing.T) {
	fa := newFakeAgent()
	e := newActionEnv(t, fa, Config{}, func(j *journal.Journal) {
		journalUser(t, j, "desk-c", protocol.StateCancelled, time.Now().Add(-time.Minute).UTC())
	})
	e.feed(fa, resumeAfterGap(hermes.PendingAdmission{AdmissionID: "A3", InputID: "desk-c", Status: "started", Text: "text of desk-c"}))
	got := e.waitUpserts("u:desk-c", 2)
	if s := states(got); !reflect.DeepEqual(s, []string{"cancelled", "complete"}) {
		t.Fatalf("states %q", s)
	}
}

// sentNow reports every message as just sent.
func sentNow(string) (time.Time, bool) { return time.Now().UTC(), true }

// upsertUser takes the moment a waiting message was sent only when it was seen
// being sent (queued or steering → complete); other changes, and a completion
// a gap left unseen, keep the journaled time.
func TestMergeUserRestampsSentWaiting(t *testing.T) {
	e, _, _ := queuedEnv(t)
	j, ok := e.srv.idx.userMessage("u:q1")
	if !ok || j.State != protocol.StateQueued {
		t.Fatalf("journaled %+v", j)
	}
	later := j.CreatedAt.Add(time.Hour)
	notSent := func(string) (time.Time, bool) { return time.Time{}, false }
	sent := func(string) (time.Time, bool) { return later, true }
	merge := func(m protocol.Message, at func(string) (time.Time, bool)) protocol.Message {
		t.Helper()
		evs, err := e.srv.hub.upsertUser([]protocol.Event{protocol.MessageUpserted(m)}, at)
		if err != nil {
			t.Fatal(err)
		}
		if len(evs) != 1 {
			t.Fatalf("merge of %+v dropped", m)
		}
		return decodeMessage(t, evs[0])
	}
	up := j
	up.CreatedAt, up.CanSteer = later.Add(time.Minute), false
	if m := merge(up, sent); !m.CreatedAt.Equal(j.CreatedAt) {
		t.Errorf("a still-queued change moved the time to %v", m.CreatedAt)
	}
	// Completed after a gap: it keeps its time, before the reply the
	// transcript brings.
	up.State = protocol.StateComplete
	gapped := merge(up, notSent)
	if gapped.State != protocol.StateComplete || !gapped.CreatedAt.Equal(j.CreatedAt) {
		t.Errorf("after a gap %+v, want its time %v kept", gapped, j.CreatedAt)
	}
}

func TestMergeUserTakesSendTime(t *testing.T) {
	e, _, _ := queuedEnv(t)
	j, _ := e.srv.idx.userMessage("u:q1")
	later := j.CreatedAt.Add(time.Hour)
	up := j
	up.State, up.CanSteer = protocol.StateComplete, false
	evs, err := e.srv.hub.upsertUser([]protocol.Event{protocol.MessageUpserted(up)}, func(id string) (time.Time, bool) {
		return later, id == "u:q1"
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 {
		t.Fatalf("send dropped: %v", evs)
	}
	if m := decodeMessage(t, evs[0]); m.State != protocol.StateComplete || !m.CreatedAt.Equal(later) || m.Text != "later" {
		t.Errorf("sent %+v, want complete at %v", m, later)
	}
}

func decodeMessage(t *testing.T, e protocol.Event) protocol.Message {
	t.Helper()
	v, err := e.Decode()
	if err != nil {
		t.Fatal(err)
	}
	m, ok := v.(protocol.Message)
	if !ok {
		t.Fatalf("not a message: %T", v)
	}
	return m
}

// A waiting message whose run a gap hid completes with its own time, so it
// stays before the reply the transcript brings (as settleStaleWaiting does
// for the ones the translator never followed).
func TestGapCompletedWaitingKeepsItsTime(t *testing.T) {
	e, fa, _ := queuedEnv(t)
	first := upsertsOf(t, e.j, "u:q1")[0]
	time.Sleep(5 * time.Millisecond)
	e.feed(fa, resumeAfterGap())
	got := e.waitUpserts("u:q1", 3)
	last := got[len(got)-1]
	if last.State != protocol.StateComplete || !last.CreatedAt.Equal(first.CreatedAt) {
		t.Fatalf("after the gap %+v, want complete at %v", last, first.CreatedAt)
	}
}
