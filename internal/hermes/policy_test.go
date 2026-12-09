package hermes_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"hermelien/internal/hermes"
	"hermelien/internal/hermes/fakegw"
)

// Each session method's connection policy:
//
//   - noWait: while disconnected it fails at once with ErrNotConnected; a
//     call the connection drops under fails.
//   - waitConn: while disconnected it waits for a connection (bounded by
//     ctx); a call the connection drops under is not sent again.
//   - retryNewConn: it waits like waitConn, and a call the connection drops
//     under is sent again on the next connection.
type policyCase struct {
	name, method, pol string
	// result answers the call on the next connection (retryNewConn only).
	result string
	// call makes the call; failed reports a result that is a failure
	// without an error (SteerQueued's QueueUnavailable).
	call func(ctx context.Context, a *hermes.Agent) (failed bool, err error)
}

var policyCases = []policyCase{
	{name: "Submit", method: "prompt.submit", pol: "retryNewConn", result: `{"admission_id":"adm-1","status":"queued"}`,
		call: func(ctx context.Context, a *hermes.Agent) (bool, error) {
			_, err := a.Submit(ctx, "", "hi", "k1")
			return false, err
		}},
	{name: "CancelQueued", method: "prompt.cancel", pol: "retryNewConn", result: `{"status":"cancelled"}`,
		call: func(ctx context.Context, a *hermes.Agent) (bool, error) {
			res, err := a.CancelQueued(ctx, "", "adm-1")
			return res != hermes.QueueDone, err
		}},
	{name: "SteerQueued", method: "prompt.steer_queued", pol: "waitConn",
		call: func(ctx context.Context, a *hermes.Agent) (bool, error) {
			res, err := a.SteerQueued(ctx, "", "adm-1")
			return res != hermes.QueueDone, err
		}},
	{name: "History", method: "session.transcript", pol: "waitConn",
		call: func(ctx context.Context, a *hermes.Agent) (bool, error) {
			_, err := a.History(ctx, "", "", 10)
			return false, err
		}},
	{name: "Answer/approval", method: "approval.respond", pol: "noWait",
		call: func(ctx context.Context, a *hermes.Agent) (bool, error) {
			_, err := a.Answer(ctx, "", hermes.Answer{PromptID: "p1", Kind: hermes.PromptApproval, Generation: 1, Choice: "deny"})
			return false, err
		}},
	{name: "Answer/clarify", method: "clarify.respond", pol: "noWait",
		call: func(ctx context.Context, a *hermes.Agent) (bool, error) {
			_, err := a.Answer(ctx, "", hermes.Answer{PromptID: "p1", Kind: hermes.PromptClarify, Generation: 1,
				Answers: []hermes.ClarifyAnswer{{Other: "x"}}})
			return false, err
		}},
	{name: "Answer/batch", method: "clarify.lock", pol: "noWait",
		call: func(ctx context.Context, a *hermes.Agent) (bool, error) {
			_, err := a.Answer(ctx, "", hermes.Answer{PromptID: "p1", Kind: hermes.PromptClarifyBatch, Generation: 1,
				Answers: []hermes.ClarifyAnswer{{QID: "q1", Other: "x"}}})
			return false, err
		}},
	{name: "Subagents", method: "subagent.list", pol: "noWait",
		call: func(ctx context.Context, a *hermes.Agent) (bool, error) {
			_, err := a.Subagents(ctx, "")
			return false, err
		}},
	{name: "SubagentTail", method: "subagent.tail", pol: "noWait",
		call: func(ctx context.Context, a *hermes.Agent) (bool, error) {
			_, err := a.SubagentTail(ctx, "", "sa-1")
			return false, err
		}},
	{name: "StopSubagent", method: "subagent.interrupt", pol: "noWait",
		call: func(ctx context.Context, a *hermes.Agent) (bool, error) {
			return false, a.StopSubagent(ctx, "", "sa-1")
		}},
	{name: "SteerSubagent", method: "subagent.steer", pol: "noWait",
		call: func(ctx context.Context, a *hermes.Agent) (bool, error) {
			_, err := a.SteerSubagent(ctx, "", "sa-1", "faster")
			return false, err
		}},
	{name: "Processes", method: "process.list", pol: "noWait",
		call: func(ctx context.Context, a *hermes.Agent) (bool, error) {
			_, err := a.Processes(ctx, "")
			return false, err
		}},
	{name: "StopProcess", method: "process.kill", pol: "noWait",
		call: func(ctx context.Context, a *hermes.Agent) (bool, error) {
			return false, a.StopProcess(ctx, "", "proc_1")
		}},
	{name: "StopTurn", method: "session.interrupt", pol: "noWait",
		call: func(ctx context.Context, a *hermes.Agent) (bool, error) {
			return false, a.StopTurn(ctx, "", 7)
		}},
}

func TestCallPolicyWhileDisconnected(t *testing.T) {
	for _, tc := range policyCases {
		t.Run(tc.name, func(t *testing.T) {
			a := hermes.NewAgent("default", nil) // never runs: no connection
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			_, err := tc.call(ctx, a)
			if tc.pol == "noWait" {
				if !errors.Is(err, hermes.ErrNotConnected) {
					t.Fatalf("err = %v, want ErrNotConnected at once", err)
				}
				if ctx.Err() != nil {
					t.Fatal("waited for a connection")
				}
				return
			}
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("err = %v, want it to wait for a connection until ctx ends", err)
			}
		})
	}
}

// dropRecording is a session whose first connection never answers method,
// and whose second answers it with result.
func dropRecording(t *testing.T, method, result string) string {
	t.Helper()
	p := sessionRecording(t, plainResume, "out", call(4, method))
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if result == "" {
		result = "{}"
	}
	fmt.Fprintf(f, `{"dir":"out","t_ms":0,"conn":2,"frame":%s}`+"\n", call(1, method))
	fmt.Fprintf(f, `{"dir":"in","t_ms":0,"conn":2,"frame":%s}`+"\n", reply(1, result))
	return p
}

func TestCallPolicyWhenTheConnectionDrops(t *testing.T) {
	for _, tc := range policyCases {
		t.Run(tc.name, func(t *testing.T) {
			s := fakegw.New(dropRecording(t, tc.method, tc.result))
			defer s.Close()
			a, ctx := startAgent(t, s)
			type outcome struct {
				failed bool
				err    error
			}
			done := make(chan outcome, 1)
			go func() {
				failed, err := tc.call(ctx, a)
				done <- outcome{failed, err}
			}()
			for len(requests(s, tc.method)) == 0 {
				select {
				case o := <-done:
					t.Fatalf("returned before the call was sent: %+v", o)
				case <-ctx.Done():
					t.Fatalf("%s never sent", tc.method)
				case <-time.After(5 * time.Millisecond):
				}
			}
			s.DropConnections()
			var o outcome
			select {
			case o = <-done:
			case <-ctx.Done():
				t.Fatal("call never returned")
			}
			sent := len(requests(s, tc.method))
			if tc.pol == "retryNewConn" {
				if o.err != nil || o.failed || sent != 2 {
					t.Fatalf("got failed=%v err=%v after %d sends; want success on a second send", o.failed, o.err, sent)
				}
				return
			}
			if (o.err == nil && !o.failed) || sent != 1 {
				t.Fatalf("got failed=%v err=%v after %d sends; want one send that failed", o.failed, o.err, sent)
			}
			if o.err != nil && !errors.Is(o.err, hermes.ErrClosed) {
				t.Errorf("err = %v, want ErrClosed", o.err)
			}
		})
	}
}
