package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"hermelien/internal/hermes"
	"hermelien/internal/journal"
	"hermelien/internal/protocol"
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

func (f *fakeAgent) Answer(ctx context.Context, _ string, a hermes.Answer) (hermes.AnswerResult, error) {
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

func (f *fakeAgent) Subagents(context.Context, string) ([]hermes.Subagent, error) {
	f.record("list subagents")
	f.mu.Lock()
	fn := f.subagents
	f.mu.Unlock()
	if fn == nil {
		return []hermes.Subagent{}, nil
	}
	return fn()
}

func (f *fakeAgent) Processes(context.Context, string) ([]hermes.Process, error) {
	f.record("list processes")
	f.mu.Lock()
	fn := f.processes
	f.mu.Unlock()
	if fn == nil {
		return []hermes.Process{}, nil
	}
	return fn()
}

func (f *fakeAgent) StopSubagent(_ context.Context, _, id string) error {
	f.record("stop subagent " + id)
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stopErr
}

func (f *fakeAgent) SteerSubagent(_ context.Context, _, id, text string) (bool, error) {
	f.record("steer subagent " + id + ": " + text)
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.steerOK, nil
}

func (f *fakeAgent) StopProcess(_ context.Context, _, id string) error {
	f.record("stop process " + id)
	return nil
}

func (f *fakeAgent) StopTurn(_ context.Context, _ string, gen int64) error {
	f.record(fmt.Sprintf("stop turn %d", gen))
	return nil
}

func (f *fakeAgent) CancelQueued(_ context.Context, _, admissionID string) (hermes.QueueResult, error) {
	f.record("cancel " + admissionID)
	return f.queueResult(), nil
}

func (f *fakeAgent) SteerQueued(_ context.Context, _, admissionID string) (hermes.QueueResult, error) {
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
