package hermes_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"testing"

	"hermelien/internal/hermes"
	"hermelien/internal/hermes/fakegw"
	"hermelien/internal/rectest"
)

// sessionRecording is a synthetic recording of a connection that finds the
// Bot Chat and resumes it with resumeResult, followed by frames (dir, frame
// pairs) recorded after the resume.
func sessionRecording(t *testing.T, resumeResult string, frames ...string) string {
	t.Helper()
	base := []string{
		"in", `{"jsonrpc":"2.0","method":"event","params":{"type":"gateway.ready","payload":{}}}`,
		"out", `{"jsonrpc":"2.0","id":1,"method":"client.capabilities","params":{}}`,
		"in", `{"jsonrpc":"2.0","id":1,"result":{"server_requests":["clarify","sudo"]}}`,
		"out", `{"jsonrpc":"2.0","id":2,"method":"session.list","params":{}}`,
		"in", `{"jsonrpc":"2.0","id":2,"result":{"sessions":[{"id":"` + botChatID + `","title":"Bot Chat"}]}}`,
		"out", `{"jsonrpc":"2.0","id":3,"method":"session.resume","params":{}}`,
		"in", `{"jsonrpc":"2.0","id":3,"result":` + resumeResult + `}`,
	}
	all := append(base, frames...)
	for i := 1; i < len(all); i += 2 {
		var b bytes.Buffer
		if err := json.Compact(&b, []byte(all[i])); err != nil {
			t.Fatalf("frame %d: %v\n%s", i/2, err, all[i])
		}
		all[i] = b.String()
	}
	return synthRecording(t, all...)
}

// plainResume is a resume result with nothing open.
const plainResume = `{"session_id":"` + botChatID + `","last_sequence":10,"replay_epoch":"e1","execution_generation":7,"prompts":[],"open_requests":[]}`

func eventFrame(typ string, seq int, payload string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","method":"event","params":{"type":%q,"session_id":%q,"seq":%d,"replay_epoch":"e1","execution_generation":7,"payload":%s}}`,
		typ, botChatID, seq, payload)
}

func srqFrame(id, method, params string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":%q,"method":%q,"params":%s}`, id, method, params)
}

func reply(id int, result string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":%s}`, id, result)
}

func replyErr(id int, code int, reason string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"error":{"code":%d,"message":%q,"data":{"reason":%q}}}`, id, code, reason, reason)
}

func call(id int, method string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":%q,"params":{}}`, id, method)
}

func paramKeys(t *testing.T, f hermes.Frame) []string {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(f.Params, &m); err != nil {
		t.Fatalf("params of %s: %v", f.Method, err)
	}
	var keys []string
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func paramsOf(t *testing.T, f hermes.Frame) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(f.Params, &m); err != nil {
		t.Fatalf("params of %s: %v", f.Method, err)
	}
	return m
}

func TestClientCapabilitiesAcceptServerRequests(t *testing.T) {
	s := fakegw.New(sessionRecording(t, plainResume))
	defer s.Close()
	startAgent(t, s)
	reqs := s.Requests()
	if len(reqs) == 0 || reqs[0].Method != "client.capabilities" {
		t.Fatalf("first request = %v, want client.capabilities", reqs)
	}
	var p struct {
		ServerRequests bool `json:"server_requests"`
		Client         struct {
			Name, Kind string
		} `json:"client"`
	}
	if err := json.Unmarshal(reqs[0].Params, &p); err != nil {
		t.Fatal(err)
	}
	if !p.ServerRequests || p.Client.Name != "hermelien" || p.Client.Kind != "webapp" {
		t.Errorf("client.capabilities params = %s", reqs[0].Params)
	}
}

// Review Focus 3: a prompt still open on reconnect is rebuilt from resume.
func TestResumeReportsOpenPrompts(t *testing.T) {
	resume := `{"session_id":"` + botChatID + `","last_sequence":10,"replay_epoch":"e1","execution_generation":12,
		"prompts":[{"kind":"approval","prompt_id":"p-approve","execution_generation":12,"command":"rm -rf /tmp/x","description":"delete in root path","choices":["once","deny","session","always"],"timeout_s":300},
		           {"kind":"clarify","prompt_id":"p-ask","execution_generation":12,"question":"Pick fruits","choices":["apple (Recommended)","pear"],"multi_select":true,"timeout_s":90}],
		"open_requests":[{"id":"srq-aaaaaaaaaaaa","method":"sudo","params":{"session_id":"` + botChatID + `","command":"apt install x"}},
		                 {"id":"srq-bbbbbbbbbbbb","method":"preview.read","params":{"session_id":"` + botChatID + `"}}]}`
	s := fakegw.New(sessionRecording(t, resume))
	defer s.Close()
	a, ctx := startAgent(t, s)
	got := collect(t, ctx, a, is[hermes.ResumeSnapshot])
	ev := got[len(got)-1]
	if ev.Generation != 12 {
		t.Errorf("Generation = %d, want 12", ev.Generation)
	}
	want := []hermes.OpenPrompt{
		{ID: "p-approve", Kind: hermes.PromptApproval, Generation: 12, Command: "rm -rf /tmp/x",
			Description: "delete in root path", Choices: []string{"once", "deny", "session", "always"}, TimeoutS: 300},
		{ID: "p-ask", Kind: hermes.PromptClarify, Generation: 12, Question: "Pick fruits",
			Choices: []string{"apple (Recommended)", "pear"}, MultiSelect: true, TimeoutS: 90},
		{ID: "srq-aaaaaaaaaaaa", Kind: hermes.PromptOnComputer, Method: "sudo", Command: "apt install x"},
	}
	if open := ev.Body.(hermes.ResumeSnapshot).Prompts; !reflect.DeepEqual(open, want) {
		t.Errorf("Prompts =\n%+v\nwant\n%+v", open, want)
	}
}

func TestResumeWithNothingOpenStillReports(t *testing.T) {
	s := fakegw.New(sessionRecording(t, plainResume))
	defer s.Close()
	a, ctx := startAgent(t, s)
	got := collect(t, ctx, a, is[hermes.ResumeSnapshot])
	if open := got[len(got)-1].Body.(hermes.ResumeSnapshot).Prompts; len(open) != 0 {
		t.Errorf("Prompts = %+v, want none", open)
	}
}

func TestEventsCarryExecutionGeneration(t *testing.T) {
	s := fakegw.New(sessionRecording(t, plainResume,
		"in", eventFrame("approval.request", 11, `{"kind":"approval","prompt_id":"p1","execution_generation":7,"command":"ls","description":"d","choices":["once","deny"]}`),
	))
	defer s.Close()
	a, ctx := startAgent(t, s)
	got := collect(t, ctx, a, is[hermes.PromptOpened])
	if ev := got[len(got)-1]; ev.Generation != 7 || ev.Cursor == "" {
		t.Errorf("approval.request event = %+v", ev)
	}
}

func TestApprovalAnswerSendsExactParams(t *testing.T) {
	s := fakegw.New(sessionRecording(t, plainResume,
		"out", call(4, "approval.respond"),
		"in", reply(4, `{"status":"resolved","prompt_id":"p1"}`),
		"out", call(5, "approval.respond"),
		"in", reply(5, `{"status":"already_resolved","prompt_id":"p1"}`),
		"out", call(6, "approval.respond"),
		"in", replyErr(6, 4001, "stale_generation"),
	))
	defer s.Close()
	a, ctx := startAgent(t, s)
	ans := hermes.Answer{PromptID: "p1", Kind: hermes.PromptApproval, Generation: 89, Choice: "once"}
	for i, want := range []hermes.AnswerResult{hermes.AnswerResolved, hermes.AnswerAlreadyResolved, hermes.AnswerExpired} {
		got, err := a.Answer(ctx, "", ans)
		if err != nil || got != want {
			t.Errorf("answer %d = %q, %v; want %q", i+1, got, err, want)
		}
	}
	sent := requests(s, "approval.respond")
	if len(sent) != 3 {
		t.Fatalf("approval.respond sent %d times, want 3", len(sent))
	}
	if keys := paramKeys(t, sent[0]); !reflect.DeepEqual(keys, []string{"choice", "execution_generation", "prompt_id", "session_id"}) {
		t.Errorf("approval.respond keys = %v", keys)
	}
	p := paramsOf(t, sent[0])
	if p["choice"] != "once" || p["prompt_id"] != "p1" || p["execution_generation"] != float64(89) || p["session_id"] != botChatID {
		t.Errorf("approval.respond params = %s", sent[0].Params)
	}

	// Choices Hermelien never offers, and requests it never answers, are
	// refused without touching the wire.
	for _, bad := range []hermes.Answer{
		{PromptID: "p1", Kind: hermes.PromptApproval, Generation: 89, Choice: "session"},
		{PromptID: "p1", Kind: hermes.PromptApproval, Generation: 89, Choice: ""},
		{PromptID: "srq-1", Kind: hermes.PromptOnComputer},
	} {
		if _, err := a.Answer(ctx, "", bad); err == nil {
			t.Errorf("Answer(%+v) succeeded", bad)
		}
	}
	if n := len(requests(s, "approval.respond")); n != 3 {
		t.Errorf("refused answers reached the gateway (%d approval.respond)", n)
	}
}

func TestAnswerNeedsConnection(t *testing.T) {
	a := hermes.NewAgent("default", nil)
	_, err := a.Answer(context.Background(), "", hermes.Answer{PromptID: "p1", Kind: hermes.PromptApproval, Generation: 1, Choice: "deny"})
	if !errors.Is(err, hermes.ErrNotConnected) {
		t.Errorf("err = %v, want ErrNotConnected", err)
	}
}

// Review Focus 5.
func TestClarifyAnswerEncoding(t *testing.T) {
	cases := []struct {
		name  string
		a     hermes.ClarifyAnswer
		multi bool
		want  string
	}{
		{"single", hermes.ClarifyAnswer{Choices: []string{"red (Recommended)"}}, false, "red"},
		{"single plain", hermes.ClarifyAnswer{Choices: []string{"green"}}, false, "green"},
		{"multi", hermes.ClarifyAnswer{Choices: []string{"apple (Recommended)", "plum"}}, true, `["apple","plum"]`},
		{"multi one", hermes.ClarifyAnswer{Choices: []string{"pear"}}, true, `["pear"]`},
		{"multi other with commas and quotes", hermes.ClarifyAnswer{Choices: []string{"apple"}, Other: `x, "y"`}, true, `["apple","x, \"y\""]`},
		{"multi html", hermes.ClarifyAnswer{Other: "a<b & c>d"}, true, `["a<b & c>d"]`},
		{"skipped", hermes.ClarifyAnswer{Skipped: true, Choices: []string{"red"}}, false, ""},
		{"skipped multi", hermes.ClarifyAnswer{Skipped: true}, true, ""},
		{"other on single", hermes.ClarifyAnswer{Other: "purple, mostly"}, false, "purple, mostly"},
		{"open question", hermes.ClarifyAnswer{Other: "tomorrow"}, false, "tomorrow"},
	}
	for _, c := range cases {
		got := hermes.EncodeClarifyAnswer(c.a, c.multi)
		if got != c.want {
			t.Errorf("%s: EncodeClarifyAnswer = %q, want %q", c.name, got, c.want)
		}
		if c.multi && !c.a.Skipped {
			var back []string
			if err := json.Unmarshal([]byte(got), &back); err != nil {
				t.Errorf("%s: %q is not a JSON array: %v", c.name, got, err)
			}
		}
	}
}

// The adapter remembers which questions are multi-select, so an answer with
// one pick still goes out as a JSON array.
func TestClarifyAnswerSendsEncodedString(t *testing.T) {
	s := fakegw.New(sessionRecording(t, plainResume,
		"in", eventFrame("clarify.request", 11, `{"kind":"clarify","prompt_id":"q-multi","execution_generation":7,"question":"Pick fruits","choices":["apple (Recommended)","pear","plum"],"multi_select":true,"timeout_s":90}`),
		"out", call(4, "clarify.respond"),
		"in", reply(4, `{"status":"resolved","prompt_id":"q-multi"}`),
	))
	defer s.Close()
	a, ctx := startAgent(t, s)
	collect(t, ctx, a, is[hermes.PromptOpened])
	res, err := a.Answer(ctx, "", hermes.Answer{PromptID: "q-multi", Kind: hermes.PromptClarify, Generation: 7,
		Answers: []hermes.ClarifyAnswer{{Choices: []string{"plum"}}}})
	if err != nil || res != hermes.AnswerResolved {
		t.Fatalf("Answer = %q, %v", res, err)
	}
	sent := requests(s, "clarify.respond")
	if len(sent) != 1 {
		t.Fatalf("clarify.respond sent %d times", len(sent))
	}
	if keys := paramKeys(t, sent[0]); !reflect.DeepEqual(keys, []string{"answer", "execution_generation", "prompt_id", "session_id"}) {
		t.Errorf("clarify.respond keys = %v", keys)
	}
	if p := paramsOf(t, sent[0]); p["answer"] != `["plum"]` || p["prompt_id"] != "q-multi" || p["execution_generation"] != float64(7) {
		t.Errorf("clarify.respond params = %s", sent[0].Params)
	}
}

func TestClarifyBatchAnswerUsesLock(t *testing.T) {
	s := fakegw.New(sessionRecording(t, plainResume,
		"in", srqFrame("srq-3bdb3447ebd4", "clarify", `{"session_id":"`+botChatID+`","questions":[
			{"qid":"q0","question":"Pick a colour","choices":["red (Recommended)","green","blue"],"multi_select":false},
			{"qid":"q1","question":"Pick fruits","choices":["apple (Recommended)","pear","plum"],"multi_select":true}]}`),
		"out", call(4, "clarify.lock"),
		"in", reply(4, `{"status":"ok","remaining":["q1"]}`),
		"out", call(5, "clarify.lock"),
		"in", reply(5, `{"status":"ok","remaining":[]}`),
		"out", call(6, "clarify.lock"),
		"in", reply(6, `{"status":"expired"}`),
	))
	defer s.Close()
	a, ctx := startAgent(t, s)
	got := collect(t, ctx, a, isServerRequest)
	req, _ := serverRequest(got[len(got)-1])
	wantReq := hermes.OpenPrompt{ID: "srq-3bdb3447ebd4", Kind: hermes.PromptClarifyBatch, Method: "clarify", Questions: []hermes.BatchQuestion{
		{QID: "q0", Question: "Pick a colour", Choices: []string{"red (Recommended)", "green", "blue"}},
		{QID: "q1", Question: "Pick fruits", Choices: []string{"apple (Recommended)", "pear", "plum"}, MultiSelect: true},
	}}
	if !reflect.DeepEqual(req, wantReq) {
		t.Errorf("Request =\n%+v\nwant\n%+v", req, wantReq)
	}

	res, err := a.Answer(ctx, "", hermes.Answer{PromptID: "srq-3bdb3447ebd4", Kind: hermes.PromptClarifyBatch, Answers: []hermes.ClarifyAnswer{
		{QID: "q0", Choices: []string{"red (Recommended)"}},
		{QID: "q1", Choices: []string{"apple (Recommended)", "plum"}},
	}})
	if err != nil || res != hermes.AnswerResolved {
		t.Fatalf("Answer = %q, %v", res, err)
	}
	locks := requests(s, "clarify.lock")
	if len(locks) != 2 {
		t.Fatalf("clarify.lock sent %d times, want 2", len(locks))
	}
	for i, want := range []map[string]any{
		{"request_id": "srq-3bdb3447ebd4", "question_id": "q0", "answer": "red"},
		{"request_id": "srq-3bdb3447ebd4", "question_id": "q1", "answer": `["apple","plum"]`},
	} {
		if got := paramsOf(t, locks[i]); !reflect.DeepEqual(got, want) {
			t.Errorf("clarify.lock %d params = %v, want %v", i, got, want)
		}
	}

	res, err = a.Answer(ctx, "", hermes.Answer{PromptID: "srq-3bdb3447ebd4", Kind: hermes.PromptClarifyBatch,
		Answers: []hermes.ClarifyAnswer{{QID: "q0", Skipped: true}}})
	if err != nil || res != hermes.AnswerExpired {
		t.Errorf("late answer = %q, %v; want expired", res, err)
	}
	if n := len(s.Responses()); n != 0 {
		t.Errorf("answered %d server requests with a response frame", n)
	}
}

// Global constraint: window bridges and unknown server requests are never
// answered, not even with an error.
func TestWindowBridgeRequestsAreNeverAnswered(t *testing.T) {
	sid := `{"session_id":"` + botChatID + `"}`
	frames := []string{}
	for i, m := range []string{"preview.read", "preview.act", "terminal.read", "window.read", "theme.apply", "theme.pick", "tour", "approval", "frobnicate"} {
		frames = append(frames, "in", srqFrame(fmt.Sprintf("srq-%012d", i), m, sid))
	}
	// A sudo request last, so the test knows the others have been handled.
	frames = append(frames, "in", srqFrame("srq-sudo00000000", "sudo", `{"session_id":"`+botChatID+`","command":"make install"}`))
	s := fakegw.New(sessionRecording(t, plainResume, frames...))
	defer s.Close()
	a, ctx := startAgent(t, s)
	got := collect(t, ctx, a, isServerRequest)
	n := 0
	for _, e := range got {
		if isServerRequest(e) {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d server-request events, want 1 (the sudo)", n)
	}
	want := hermes.OpenPrompt{ID: "srq-sudo00000000", Kind: hermes.PromptOnComputer, Method: "sudo", Command: "make install"}
	if req, _ := serverRequest(got[len(got)-1]); !reflect.DeepEqual(req, want) {
		t.Errorf("Request = %+v, want %+v", req, want)
	}
	if err := a.RoundTrip(ctx); err != nil {
		t.Fatal(err)
	}
	if r := s.Responses(); len(r) != 0 {
		t.Errorf("agent answered server requests: %v", r)
	}
}

func TestOnComputerRequestKinds(t *testing.T) {
	sid := `"session_id":"` + botChatID + `"`
	s := fakegw.New(sessionRecording(t, plainResume,
		"in", srqFrame("srq-secret000000", "secret", `{`+sid+`,"env_var":"OPENAI_API_KEY","prompt":"Paste your key"}`),
		"in", srqFrame("srq-vault0000000", "vault.unlock_prompt", `{`+sid+`}`),
		"in", srqFrame("srq-setup0000000", "setup_beat", `{`+sid+`}`),
		"in", srqFrame("srq-other0000000", "sudo", `{"session_id":"someone-else","command":"x"}`),
		"in", srqFrame("srq-last00000000", "sudo", `{`+sid+`,"command":"y"}`),
	))
	defer s.Close()
	a, ctx := startAgent(t, s)
	got := collect(t, ctx, a, func(e hermes.Event) bool {
		req, ok := serverRequest(e)
		return ok && req.ID == "srq-last00000000"
	})
	var methods []string
	for _, e := range got {
		if req, ok := serverRequest(e); ok {
			if req.Kind != hermes.PromptOnComputer {
				t.Errorf("%s: kind %q", req.Method, req.Kind)
			}
			methods = append(methods, req.Method)
			if req.Method == "secret" && req.EnvVar != "OPENAI_API_KEY" {
				t.Errorf("secret env var %q", req.EnvVar)
			}
		}
	}
	if want := []string{"secret", "vault.unlock_prompt", "setup_beat", "sudo"}; !reflect.DeepEqual(methods, want) {
		t.Errorf("methods = %v, want %v (requests for other sessions are dropped)", methods, want)
	}
}

func TestServerRequestsAreDrained(t *testing.T) {
	frames := make([]string, 0, 2002)
	for i := 0; i < 1000; i++ {
		frames = append(frames, "in", srqFrame(fmt.Sprintf("srq-%012x", i), "preview.read", `{"session_id":"`+botChatID+`"}`))
	}
	frames = append(frames, "in", srqFrame("srq-end000000000", "sudo", `{"session_id":"`+botChatID+`","command":"x"}`))
	s := fakegw.New(sessionRecording(t, plainResume, frames...))
	defer s.Close()
	a, ctx := startAgent(t, s)
	collect(t, ctx, a, isServerRequest)
	if n := a.PendingServerRequests(); n != 0 {
		t.Errorf("%d server requests still queued after processing", n)
	}
}

// A server request that arrives after its request.cancel stays dropped: it
// must not leave a prompt open.
func TestCancelledRequestIsNotReported(t *testing.T) {
	sid := `{"session_id":"` + botChatID + `","command":"x"}`
	s := fakegw.New(sessionRecording(t, plainResume,
		"in", eventFrame("request.cancel", 11, `{"id":"srq-gone00000000","method":"sudo","reason":"resolved"}`),
		"in", eventFrame("message.start", 12, `{}`),
		"out", call(4, "gateway.ping"),
		"in", reply(4, `{"ok":true}`),
		"in", srqFrame("srq-gone00000000", "sudo", sid),
		"in", srqFrame("srq-next00000000", "sudo", sid),
	))
	defer s.Close()
	a, ctx := startAgent(t, s)
	collect(t, ctx, a, is[hermes.MessageStart])
	if err := a.RoundTrip(ctx); err != nil {
		t.Fatal(err)
	}
	got := collect(t, ctx, a, isServerRequest)
	if req, _ := serverRequest(got[len(got)-1]); req.ID != "srq-next00000000" {
		t.Errorf("reported %s; the cancelled request must be dropped", req.ID)
	}
}

// A server request and its request.cancel reach the translator in the order
// they arrived: the prompt opens, then closes.
func TestServerRequestAndCancelKeepArrivalOrder(t *testing.T) {
	sid := `{"session_id":"` + botChatID + `","command":"x"}`
	s := fakegw.New(sessionRecording(t, plainResume,
		"in", srqFrame("srq-0rder0000000", "sudo", sid),
		"in", eventFrame("request.cancel", 11, `{"id":"srq-0rder0000000","method":"sudo","reason":"resolved"}`),
		"in", eventFrame("message.start", 12, `{}`),
	))
	defer s.Close()
	a, ctx := startAgent(t, s)
	got := collect(t, ctx, a, is[hermes.MessageStart])
	opened, closed := -1, -1
	for i, e := range got {
		switch b := e.Body.(type) {
		case hermes.PromptOpened:
			if b.Prompt.ID == "srq-0rder0000000" {
				opened = i
			}
		case hermes.PromptClosed:
			if b.ID == "srq-0rder0000000" {
				closed = i
			}
		}
	}
	if opened < 0 || closed < opened {
		t.Errorf("opened at %d, closed at %d; want the request before its cancel: %v", opened, closed, kinds(got))
	}
}

// The live recordings, replayed: the adapter sees the prompt, answers once
// and the turn completes.
func TestApprovalRecordingRoundTrip(t *testing.T) {
	s := fakegw.New(rectest.Path(t, recDir+"approval.jsonl"))
	defer s.Close()
	a, ctx := startAgent(t, s)
	if _, err := a.Submit(ctx, "", "probe", "99be1797481b835067d3f86ab8c3336a"); err != nil {
		t.Fatal(err)
	}
	got := collect(t, ctx, a, is[hermes.PromptOpened])
	ev := got[len(got)-1]
	pl := ev.Body.(hermes.PromptOpened).Prompt
	if ev.Generation == 0 || pl.ID == "" || pl.Kind != hermes.PromptApproval {
		t.Fatalf("approval.request = %+v", ev)
	}
	res, err := a.Answer(ctx, "", hermes.Answer{PromptID: pl.ID, Kind: hermes.PromptApproval, Generation: ev.Generation, Choice: "once"})
	if err != nil || res != hermes.AnswerResolved {
		t.Fatalf("Answer = %q, %v", res, err)
	}
	got = collect(t, ctx, a, is[hermes.MessageComplete])
	if !closedBefore(got, pl.ID, hermes.CloseSettled) {
		t.Errorf("no approval.settled before completion: %v", kinds(got))
	}
	// A late tap after the turn ended.
	res, err = a.Answer(ctx, "", hermes.Answer{PromptID: pl.ID, Kind: hermes.PromptApproval, Generation: ev.Generation, Choice: "once"})
	if err != nil || res != hermes.AnswerExpired {
		t.Errorf("late Answer = %q, %v; want expired", res, err)
	}
}

func TestClarifyBatchRecordingRoundTrip(t *testing.T) {
	s := fakegw.New(rectest.Path(t, recDir+"clarify-batch.jsonl"))
	defer s.Close()
	a, ctx := startAgent(t, s)
	if _, err := a.Submit(ctx, "", "probe", "d9fdf308d7c536a9a35ad2af7b4712a1"); err != nil {
		t.Fatal(err)
	}
	got := collect(t, ctx, a, isServerRequest)
	req, _ := serverRequest(got[len(got)-1])
	if req.Kind != hermes.PromptClarifyBatch || len(req.Questions) != 2 || !req.Questions[1].MultiSelect {
		t.Fatalf("Request = %+v", req)
	}
	res, err := a.Answer(ctx, "", hermes.Answer{PromptID: req.ID, Kind: hermes.PromptClarifyBatch, Answers: []hermes.ClarifyAnswer{
		{QID: req.Questions[0].QID, Choices: []string{req.Questions[0].Choices[0]}},
		{QID: req.Questions[1].QID, Choices: []string{req.Questions[1].Choices[0], req.Questions[1].Choices[2]}},
	}})
	if err != nil || res != hermes.AnswerResolved {
		t.Fatalf("Answer = %q, %v", res, err)
	}
	got = collect(t, ctx, a, is[hermes.MessageComplete])
	if !closedBefore(got, req.ID, hermes.CloseResolved) {
		t.Errorf("no request.cancel before completion: %v", kinds(got))
	}
	locks := requests(s, "clarify.lock")
	if len(locks) != 2 || paramsOf(t, locks[1])["answer"] != `["apple","plum"]` {
		t.Errorf("clarify.lock = %v", locks)
	}
}

func isServerRequest(e hermes.Event) bool {
	_, ok := serverRequest(e)
	return ok
}

// closedBefore reports whether es close the prompt id for reason.
func closedBefore(es []hermes.Event, id string, reason hermes.CloseReason) bool {
	for _, e := range es {
		if c, ok := e.Body.(hermes.PromptClosed); ok && c.ID == id && c.Reason == reason {
			return true
		}
	}
	return false
}
