package translate

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"hermelien/internal/hermes"
	"hermelien/internal/protocol"
)

func prompts(t *testing.T, events []protocol.Event) []protocol.Prompt {
	t.Helper()
	var out []protocol.Prompt
	for _, e := range events {
		if e.Type != protocol.TypePromptUpserted {
			continue
		}
		v, err := e.Decode()
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, v.(protocol.Prompt))
	}
	return out
}

// lastPrompts is the latest state of every prompt upserted, by id.
func lastPrompts(t *testing.T, events []protocol.Event) map[string]protocol.Prompt {
	t.Helper()
	out := map[string]protocol.Prompt{}
	for _, p := range prompts(t, events) {
		out[p.ID] = p
	}
	return out
}

// ev is the event the agent "default" delivers for a Hermes session event
// of kind (payload is its raw JSON).
func ev(kind, adm string, gen int64, payload string) hermes.Event {
	e := hermes.DecodeEvent(json.RawMessage(fmt.Sprintf(`{"type":%q,"admission_id":%q,"execution_generation":%d,"payload":%s}`,
		kind, adm, gen, payload)))
	e.AgentID = "default"
	return e
}

const approvalReq = `{"kind":"approval","prompt_id":"ap1","execution_generation":7,"command":"rm -rf /tmp/x","description":"recursive delete","choices":["once","deny","session","always"],"timeout_s":300}`

// The recorded manual-mode approval: an open card with the command as its
// detail and Allow once / Always allow / Don't allow, then settled by the
// probe (another client, as far as this translator knows).
func TestApprovalPrompt(t *testing.T) {
	steps, events, _ := run(newTest(), recordedEvents(t, "approval.jsonl"))
	ps := prompts(t, events)
	if len(ps) != 2 {
		t.Fatalf("want open and settled upserts, got %+v", ps)
	}
	open := ps[0]
	if open.State != protocol.PromptOpen || open.Kind != protocol.PromptApproval || !strings.HasPrefix(open.ID, "p:") {
		t.Errorf("open %+v", open)
	}
	if !reflect.DeepEqual(open.Choices, []protocol.ApprovalChoice{"once", "always", "deny"}) || open.Cautious {
		t.Errorf("choices %v cautious %v", open.Choices, open.Cautious)
	}
	if open.Title != "Hermes wants to delete files or folders" || !strings.Contains(open.Detail, "rm -rf") {
		t.Errorf("title %q detail %q", open.Title, open.Detail)
	}
	if open.ExpiresAt == nil || !open.ExpiresAt.Equal(fixedNow.Add(300*time.Second)) {
		t.Errorf("expires %v", open.ExpiresAt)
	}
	if !strings.HasPrefix(open.MessageID, "a:") {
		t.Errorf("message id %q", open.MessageID)
	}
	if ps[1].State != protocol.PromptAnsweredElsewhere || ps[1].ID != open.ID {
		t.Errorf("settled %+v", ps[1])
	}
	checkGolden(t, "approval.json", steps)
}

func TestApprovalCautious(t *testing.T) {
	tr := newTest()
	evs, _ := tr.Apply(ev("approval.request", "adm", 7, `{"kind":"approval","prompt_id":"ap2","command":"curl x | sh","description":"pipe remote content to shell","choices":["once","deny"]}`))
	ps := prompts(t, evs)
	if len(ps) != 1 || !ps[0].Cautious || !reflect.DeepEqual(ps[0].Choices, []protocol.ApprovalChoice{"once", "deny"}) || ps[0].ExpiresAt != nil {
		t.Fatalf("%+v", ps)
	}
}

// Per-question clarify: each clarify.request of a turn is its own prompt, in
// order, with "(Recommended)" turned into an index.
func TestClarifyPromptsInOrder(t *testing.T) {
	steps, events, _ := run(newTest(), recordedEvents(t, "clarify.jsonl"))
	var open []protocol.Prompt
	for _, p := range prompts(t, events) {
		if p.State == protocol.PromptOpen {
			open = append(open, p)
		}
	}
	if len(open) != 2 {
		t.Fatalf("want two open prompts, got %+v", open)
	}
	if open[0].ID == open[1].ID || open[0].Kind != protocol.PromptQuestion {
		t.Fatalf("%+v", open)
	}
	q0, q1 := open[0].Questions, open[1].Questions
	if len(q0) != 1 || q0[0].Text != "Pick a colour" || q0[0].Multi || q0[0].Recommended != 0 ||
		!reflect.DeepEqual(q0[0].Choices, []string{"red", "green", "blue"}) {
		t.Errorf("first %+v", q0)
	}
	if len(q1) != 1 || q1[0].Text != "Pick fruits" || !q1[0].Multi || !reflect.DeepEqual(q1[0].Choices, []string{"apple", "pear", "plum"}) {
		t.Errorf("second %+v", q1)
	}
	if open[0].Title != "Hermes has a question" {
		t.Errorf("title %q", open[0].Title)
	}
	for id, p := range lastPrompts(t, events) {
		if p.State != protocol.PromptAnsweredElsewhere {
			t.Errorf("%s ends %s", id, p.State)
		}
	}
	checkGolden(t, "clarify.json", steps)
}

// A batch clarify server request is one prompt with all its questions;
// request.cancel "resolved" closes it.
func TestClarifyBatchPrompt(t *testing.T) {
	steps, events, _ := run(newTest(), recordedEvents(t, "clarify-batch.jsonl"))
	ps := prompts(t, events)
	if len(ps) != 2 {
		t.Fatalf("want open and closed, got %+v", ps)
	}
	p := ps[0]
	if p.Kind != protocol.PromptQuestion || len(p.Questions) != 2 || p.Title != "Hermes has 2 questions" {
		t.Fatalf("%+v", p)
	}
	if p.Questions[0].ID != "q0" || p.Questions[1].ID != "q1" || !p.Questions[1].Multi || p.Questions[1].Recommended != 0 {
		t.Errorf("questions %+v", p.Questions)
	}
	if !strings.HasPrefix(p.MessageID, "a:") {
		t.Errorf("message id %q (the running turn)", p.MessageID)
	}
	if ps[1].State != protocol.PromptAnsweredElsewhere {
		t.Errorf("closed %+v", ps[1])
	}
	checkGolden(t, "clarify-batch.json", steps)
}

// Review Focus 1: a prompt answered on another device closes as answered
// elsewhere; a late answer from here then is refused without a Hermes call,
// and a prompt answered from here never turns into "answered elsewhere".
func TestPromptSettledElsewhere(t *testing.T) {
	tr := newTest()
	tr.Apply(ev("approval.request", "adm", 7, approvalReq))
	evs, _ := tr.Apply(ev("approval.settled", "adm", 7, `{"prompt_id":"ap1","execution_generation":7}`))
	ps := prompts(t, evs)
	if len(ps) != 1 || ps[0].State != protocol.PromptAnsweredElsewhere || ps[0].Answer != "" {
		t.Fatalf("%+v", ps)
	}
	if _, err := tr.BeginAnswer("p:ap1", "once", nil); !errors.Is(err, ErrPromptClosed) {
		t.Errorf("late answer: %v", err)
	}
	// A re-delivered request does not reopen it.
	if evs, _ := tr.Apply(ev("approval.request", "adm", 7, approvalReq)); len(evs) != 0 {
		t.Errorf("re-delivered request: %+v", evs)
	}

	// Answered here: the settled event that our own answer causes (it may
	// arrive before the answer's result) leaves it "answered".
	tr = newTest()
	tr.Apply(ev("approval.request", "adm", 7, approvalReq))
	ans, err := tr.BeginAnswer("p:ap1", "once", nil)
	if err != nil {
		t.Fatal(err)
	}
	if ans.Kind != hermes.PromptApproval || ans.PromptID != "ap1" || ans.Generation != 7 || ans.Choice != "once" {
		t.Errorf("answer %+v", ans)
	}
	if _, err := tr.BeginAnswer("p:ap1", "deny", nil); !errors.Is(err, ErrPromptClosed) {
		t.Errorf("second answer while answering: %v", err)
	}
	if evs, _ := tr.Apply(ev("approval.settled", "adm", 7, `{"prompt_id":"ap1"}`)); len(evs) != 0 {
		t.Errorf("settled while answering: %+v", evs)
	}
	ps = prompts(t, tr.FinishAnswer("p:ap1", hermes.AnswerResolved))
	if len(ps) != 1 || ps[0].State != protocol.PromptAnswered || ps[0].Answer != "Allowed once" {
		t.Fatalf("%+v", ps)
	}

	// A late tap that Hermes reports already resolved shows the answered
	// state, never an error.
	tr = newTest()
	tr.Apply(ev("approval.request", "adm", 7, approvalReq))
	if _, err := tr.BeginAnswer("p:ap1", "deny", nil); err != nil {
		t.Fatal(err)
	}
	ps = prompts(t, tr.FinishAnswer("p:ap1", hermes.AnswerAlreadyResolved))
	if len(ps) != 1 || ps[0].State != protocol.PromptAnsweredElsewhere {
		t.Fatalf("%+v", ps)
	}
}

func TestAnswerFailureKeepsPromptOpen(t *testing.T) {
	tr := newTest()
	tr.Apply(ev("approval.request", "adm", 7, approvalReq))
	if _, err := tr.BeginAnswer("p:ap1", "once", nil); err != nil {
		t.Fatal(err)
	}
	if evs := tr.AbortAnswer("p:ap1"); len(evs) != 0 {
		t.Errorf("abort: %+v", evs)
	}
	if _, err := tr.BeginAnswer("p:ap1", "once", nil); err != nil {
		t.Fatalf("answer again after a failure: %v", err)
	}
	// Closed elsewhere while our failed attempt ran: the abort applies it.
	tr.Apply(ev("approval.settled", "adm", 7, `{"prompt_id":"ap1"}`))
	ps := prompts(t, tr.AbortAnswer("p:ap1"))
	if len(ps) != 1 || ps[0].State != protocol.PromptAnsweredElsewhere {
		t.Fatalf("%+v", ps)
	}
}

// A batch answered on another device and one that timed out both make
// clarify.lock report "expired"; the request.cancel reason tells them apart.
func TestBatchExpiredUsesCancelReason(t *testing.T) {
	for _, tc := range []struct {
		reason string
		want   protocol.PromptState
	}{
		{"resolved", protocol.PromptAnsweredElsewhere},
		{"timeout", protocol.PromptExpired},
		{"", protocol.PromptExpired}, // no cancel seen
	} {
		tr := newTest()
		tr.Apply(batchRequest())
		if _, err := tr.BeginAnswer("p:srq-1", "", []protocol.QuestionAnswer{
			{QuestionID: "q0", Choices: []string{"red"}}, {QuestionID: "q1", Skipped: true}, {QuestionID: "q2", Skipped: true},
		}); err != nil {
			t.Fatal(err)
		}
		if tc.reason != "" {
			tr.Apply(ev("request.cancel", "", 0, `{"id":"srq-1","method":"clarify","reason":"`+tc.reason+`"}`))
		}
		ps := prompts(t, tr.FinishAnswer("p:srq-1", hermes.AnswerExpired))
		if len(ps) != 1 || ps[0].State != tc.want {
			t.Errorf("%q: %+v", tc.reason, ps)
		}
	}
}

func batchRequest() hermes.Event {
	return hermes.Event{AgentID: "default", Body: hermes.PromptOpened{Prompt: hermes.OpenPrompt{
		ID: "srq-1", Kind: hermes.PromptClarifyBatch, Method: "clarify",
		Questions: []hermes.BatchQuestion{
			{QID: "q0", Question: "Pick a colour", Choices: []string{"red (Recommended)", "green"}},
			{QID: "q1", Question: "Pick fruits", Choices: []string{"apple", "pear", "plum"}, MultiSelect: true},
			{QID: "q2", Question: "Anything else?"},
		},
	}}}
}

// Answers are checked against the prompt and turned into what Hermes takes;
// the summary reads like the answer.
func TestBeginAnswerQuestions(t *testing.T) {
	tr := newTest()
	tr.Apply(batchRequest())
	other := `kiwi, "gold"`
	ans, err := tr.BeginAnswer("p:srq-1", "", []protocol.QuestionAnswer{
		// out of order on purpose: sent in question order
		{QuestionID: "q1", Choices: []string{"apple", "plum"}, Other: other},
		{QuestionID: "q2", Skipped: true},
		{QuestionID: "q0", Choices: []string{"red"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if ans.Kind != hermes.PromptClarifyBatch || ans.PromptID != "srq-1" || len(ans.Answers) != 3 {
		t.Fatalf("%+v", ans)
	}
	if ans.Answers[0].QID != "q0" || ans.Answers[1].QID != "q1" || !ans.Answers[2].Skipped {
		t.Errorf("order %+v", ans.Answers)
	}
	// Review Focus 5: free text with commas and quotes stays one item.
	enc := hermes.EncodeClarifyAnswer(ans.Answers[1], true)
	var picks []string
	if err := json.Unmarshal([]byte(enc), &picks); err != nil || !reflect.DeepEqual(picks, []string{"apple", "plum", other}) {
		t.Errorf("encoded %s: %v %v", enc, picks, err)
	}
	ps := prompts(t, tr.FinishAnswer("p:srq-1", hermes.AnswerResolved))
	if len(ps) != 1 || ps[0].Answer != `red; apple, plum, kiwi, "gold"; skipped` {
		t.Fatalf("%+v", ps)
	}

	// Single clarify control.
	tr = newTest()
	tr.Apply(ev("clarify.request", "adm", 9, `{"kind":"clarify","prompt_id":"c1","question":"Pick","choices":["a (Recommended)","b"],"multi_select":false,"timeout_s":90}`))
	ans, err = tr.BeginAnswer("p:c1", "", []protocol.QuestionAnswer{{QuestionID: "c1", Other: "neither"}})
	if err != nil {
		t.Fatal(err)
	}
	if ans.Kind != hermes.PromptClarify || ans.Generation != 9 || len(ans.Answers) != 1 || ans.Answers[0].Other != "neither" {
		t.Errorf("%+v", ans)
	}
	tr.AbortAnswer("p:c1")

	bad := []struct {
		name    string
		id      string
		choice  protocol.ApprovalChoice
		answers []protocol.QuestionAnswer
	}{
		{"choice on a question", "p:c1", "once", nil},
		{"no answers", "p:c1", "", nil},
		{"unknown question", "p:c1", "", []protocol.QuestionAnswer{{QuestionID: "zz", Other: "x"}}},
		{"unknown choice", "p:c1", "", []protocol.QuestionAnswer{{QuestionID: "c1", Choices: []string{"c"}}}},
		{"two picks on single", "p:c1", "", []protocol.QuestionAnswer{{QuestionID: "c1", Choices: []string{"a", "b"}}}},
		{"empty answer", "p:c1", "", []protocol.QuestionAnswer{{QuestionID: "c1", Other: "  "}}},
		{"twice", "p:c1", "", []protocol.QuestionAnswer{{QuestionID: "c1", Other: "x"}, {QuestionID: "c1", Other: "y"}}},
	}
	for _, b := range bad {
		if _, err := tr.BeginAnswer(b.id, b.choice, b.answers); !errors.Is(err, ErrInvalidAnswer) {
			t.Errorf("%s: %v", b.name, err)
		}
	}
	// A batch needs every question answered (Hermes keeps it open otherwise).
	tr2 := newTest()
	tr2.Apply(batchRequest())
	if _, err := tr2.BeginAnswer("p:srq-1", "", []protocol.QuestionAnswer{{QuestionID: "q0", Choices: []string{"red"}}}); !errors.Is(err, ErrInvalidAnswer) {
		t.Errorf("partial batch: %v", err)
	}
	// Approval choices must be offered ("always" is not, here; "session" never is).
	tr3 := newTest()
	tr3.Apply(ev("approval.request", "adm", 7, `{"kind":"approval","prompt_id":"ap2","command":"x","description":"y","choices":["once","deny"]}`))
	for _, c := range []protocol.ApprovalChoice{"always", "session", ""} {
		if _, err := tr3.BeginAnswer("p:ap2", c, nil); !errors.Is(err, ErrInvalidAnswer) {
			t.Errorf("choice %q: %v", c, err)
		}
	}
	// On-computer prompts are never answered here.
	tr3.Apply(hermes.Event{AgentID: "default", Body: hermes.PromptOpened{Prompt: hermes.OpenPrompt{ID: "srq-s", Kind: hermes.PromptOnComputer, Method: "sudo"}}})
	if _, err := tr3.BeginAnswer("p:srq-s", "once", nil); !errors.Is(err, ErrInvalidAnswer) {
		t.Errorf("on computer: %v", err)
	}
	if _, err := tr3.BeginAnswer("p:nope", "once", nil); !errors.Is(err, ErrPromptClosed) {
		t.Errorf("unknown: %v", err)
	}
}

func TestRequestCancelReasons(t *testing.T) {
	for _, tc := range []struct {
		reason string
		want   protocol.PromptState
	}{
		{"resolved", protocol.PromptAnsweredElsewhere},
		{"timeout", protocol.PromptExpired},
		{"interrupted", protocol.PromptCancelled},
		{"shutdown", protocol.PromptCancelled},
		{"session_closed", protocol.PromptCancelled},
		{"something_new", protocol.PromptCancelled},
	} {
		tr := newTest()
		tr.Apply(batchRequest())
		evs, _ := tr.Apply(ev("request.cancel", "adm", 0, `{"id":"srq-1","method":"clarify","reason":"`+tc.reason+`"}`))
		ps := prompts(t, evs)
		if len(ps) != 1 || ps[0].State != tc.want {
			t.Errorf("%s: %+v", tc.reason, ps)
		}
		// Only once.
		if evs, _ := tr.Apply(ev("request.cancel", "adm", 0, `{"id":"srq-1","reason":"timeout"}`)); len(evs) != 0 {
			t.Errorf("%s: second cancel %+v", tc.reason, evs)
		}
	}
	// A cancel for a request never shown does nothing.
	if evs, _ := newTest().Apply(ev("request.cancel", "", 0, `{"id":"srq-x","reason":"resolved"}`)); len(evs) != 0 {
		t.Errorf("%+v", evs)
	}
}

// A control settled once its wait is over timed out (Hermes denies an
// unanswered approval after timeout_s); that is "expired", not "elsewhere".
func TestSettledAfterTimeoutIsExpired(t *testing.T) {
	tr := newTest()
	tr.Apply(ev("approval.request", "adm", 7, approvalReq))
	tr.now = func() time.Time { return fixedNow.Add(299 * time.Second) }
	evs, _ := tr.Apply(ev("approval.settled", "adm", 7, `{"prompt_id":"ap1"}`))
	if ps := prompts(t, evs); len(ps) != 1 || ps[0].State != protocol.PromptExpired {
		t.Fatalf("%+v", ps)
	}
}

func TestOnComputerTitles(t *testing.T) {
	const detail = "Do this on the computer running Hermes."
	for _, tc := range []struct {
		req  hermes.OpenPrompt
		want string
	}{
		{hermes.OpenPrompt{ID: "srq-a", Method: "sudo", Command: "apt install x"}, "Hermes needs your computer password"},
		{hermes.OpenPrompt{ID: "srq-b", Method: "secret", EnvVar: "OPENAI_API_KEY"}, "Hermes needs a key or password (OPENAI_API_KEY stays on the computer)"},
		{hermes.OpenPrompt{ID: "srq-c", Method: "secret"}, "Hermes needs a key or password"},
		{hermes.OpenPrompt{ID: "srq-d", Method: "vault.unlock_prompt"}, "Hermes needs your password manager"},
		{hermes.OpenPrompt{ID: "srq-e", Method: "vault.save_login"}, "Hermes needs your password manager"},
		{hermes.OpenPrompt{ID: "srq-f", Method: "setup_beat"}, "Hermes needs you to finish a setup step"},
		{hermes.OpenPrompt{ID: "op-1", Method: "connection.request", TimeoutS: 600}, "Hermes needs you to connect an account"},
	} {
		tc.req.Kind = hermes.PromptOnComputer
		evs, _ := newTest().Apply(hermes.Event{AgentID: "default", Body: hermes.PromptOpened{Prompt: tc.req}})
		ps := prompts(t, evs)
		if len(ps) != 1 {
			t.Fatalf("%s: %+v", tc.req.Method, ps)
		}
		p := ps[0]
		if p.Kind != protocol.PromptOnComputer || p.Title != tc.want || p.Detail != detail || p.ID != "p:"+tc.req.ID {
			t.Errorf("%s: %+v", tc.req.Method, p)
		}
		if strings.Contains(p.Title, "apt") {
			t.Errorf("sudo command leaked: %q", p.Title)
		}
	}
	// A live connection.request event, closed by its settling update.
	tr := newTest()
	evs, _ := tr.Apply(ev("connection.request", "adm", 0, `{"op_id":"op-9","timeout_seconds":600,"targets":[]}`))
	ps := prompts(t, evs)
	if len(ps) != 1 || ps[0].Title != "Hermes needs you to connect an account" || ps[0].ExpiresAt == nil {
		t.Fatalf("%+v", ps)
	}
	evs, _ = tr.Apply(ev("connection.update", "", 0, `{"op_id":"op-9","settled":true,"settled_by":"deadline"}`))
	if ps := prompts(t, evs); len(ps) != 1 || ps[0].State != protocol.PromptExpired {
		t.Fatalf("%+v", ps)
	}
}

// Review Focus 2/3 at the translator: after a resume, a prompt still listed
// stays open (no duplicate upsert), one no longer listed is expired.
func TestOpenPromptsReconcile(t *testing.T) {
	tr := newTest()
	tr.Apply(ev("approval.request", "adm", 7, approvalReq))
	tr.Apply(batchRequest())
	listed := hermes.OpenPrompt{ID: "ap1", Kind: hermes.PromptApproval, Generation: 7, Command: "rm -rf /tmp/x", Description: "recursive delete", Choices: []string{"once", "deny", "session", "always"}, TimeoutS: 300}
	evs, _ := tr.Apply(hermes.Event{AgentID: "default", Body: hermes.ResumeSnapshot{Prompts: []hermes.OpenPrompt{listed}}})
	ps := prompts(t, evs)
	if len(ps) != 1 || ps[0].ID != "p:srq-1" || ps[0].State != protocol.PromptExpired {
		t.Fatalf("%+v", ps)
	}
	if _, err := tr.BeginAnswer("p:ap1", "once", nil); err != nil {
		t.Errorf("still answerable: %v", err)
	}

	// A prompt first seen in the list (missed while away) is shown.
	tr = newTest()
	evs, _ = tr.Apply(hermes.Event{AgentID: "default", Body: hermes.ResumeSnapshot{Prompts: []hermes.OpenPrompt{listed}}})
	if ps := prompts(t, evs); len(ps) != 1 || ps[0].State != protocol.PromptOpen {
		t.Fatalf("%+v", ps)
	}

	// After a restart: prompts restored from the journal are known but can't
	// be answered until Hermes lists them again.
	tr = newTest()
	tr.Restore([]protocol.Prompt{{ID: "p:ap1", AgentID: "default", Kind: protocol.PromptApproval, State: protocol.PromptOpen, Choices: []protocol.ApprovalChoice{"once", "deny"}},
		{ID: "p:gone", AgentID: "default", Kind: protocol.PromptApproval, State: protocol.PromptOpen}}, nil)
	if _, err := tr.BeginAnswer("p:ap1", "once", nil); !errors.Is(err, ErrPromptUnavailable) {
		t.Errorf("restored: %v", err)
	}
	evs, _ = tr.Apply(hermes.Event{AgentID: "default", Body: hermes.ResumeSnapshot{Prompts: []hermes.OpenPrompt{listed}}})
	if ps := prompts(t, evs); len(ps) != 1 || ps[0].ID != "p:gone" || ps[0].State != protocol.PromptExpired {
		t.Fatalf("%+v", ps)
	}
	if _, err := tr.BeginAnswer("p:ap1", "once", nil); err != nil {
		t.Errorf("relisted: %v", err)
	}
}

func TestHumanizeCommand(t *testing.T) {
	for _, tc := range []struct{ desc, want string }{
		{"delete in root path", "delete files or folders"},
		{"recursive delete", "delete files or folders"},
		{"recursive delete of home directory", "delete your home folder"},
		{"recursive delete of root filesystem", "delete everything on the computer"},
		{"find -exec/-execdir rm", "delete files or folders"},
		{"xargs with rm", "delete files or folders"},
		{"world/other-writable permissions", "change who can access files"},
		{"recursive chown to root", "change who can access files"},
		{"stop/restart system service", "stop or restart a system service"},
		{"force kill processes", "stop running programs"},
		{"kill all processes", "stop running programs"},
		{"SQL DROP", "delete a database table"},
		{"SQL TRUNCATE", "empty a database table"},
		{"format filesystem (mkfs)", "erase a disk"},
		{"dd to raw block device", "erase a disk"},
		{"system shutdown/reboot", "shut down or restart the computer"},
		{"pipe remote content to shell", "run a script from the internet"},
		{"git reset --hard (destroys uncommitted changes)", "throw away unsaved code changes"},
		{"git force push (rewrites remote history)", "overwrite code history on the server"},
		{"stop/restart hermes gateway (kills running agents)", "stop or restart Hermes itself"},
		{"delete/move/wipe Hermes home or session store", "change Hermes's own files"},
		{"copy/move file into sensitive credential/SSH/shell-rc path", "change files that hold your keys or passwords"},
		{"overwrite system config", "change system settings files"},
		{"docker/podman volume rm/prune (volume data destruction)", "delete container data"},
		{"package manager uninstall", "uninstall software"},
		{"sudo with privilege flag (stdin/askpass/shell/list)", "run a command as administrator"},
		{"fork bomb", "run a command that could freeze the computer"},
		{"Recursive Delete", "delete files or folders"},
	} {
		if got := HumanizeCommand("cmd", tc.desc); got != "Hermes wants to "+tc.want {
			t.Errorf("%q: %q", tc.desc, got)
		}
	}
	for _, d := range []string{"", "something brand new"} {
		if got := HumanizeCommand("cmd", d); got != "Hermes wants to run a command that needs your OK" {
			t.Errorf("%q: %q", d, got)
		}
	}
}

// Every pattern description Hermes had when this was written gets a
// specific sentence (none falls back to the generic one).
func TestHumanizeCommandCoversKnownPatterns(t *testing.T) {
	for _, d := range knownPatternDescriptions {
		if got := HumanizeCommand("", d); strings.HasSuffix(got, "needs your OK") {
			t.Errorf("%q has no sentence", d)
		}
	}
}

// Descriptions from approval/detection/patterns.py (hermes-agent a6d60eda2aa).
var knownPatternDescriptions = []string{
	"SQL DROP", "SQL TRUNCATE", "chmod +x followed by immediate execution",
	"copy/move file into sensitive credential/SSH/shell-rc path", "copy/move file into system config path",
	"create a file in a sensitive credential/SSH/shell-rc path", "dd to raw block device", "delete backups (wbadmin)",
	"delete in root path", "delete volume shadow copies (vssadmin)", "delete/move/wipe Hermes home or session store",
	"disk copy", "disk partitioning (diskpart)", "execute remote content via Invoke-Expression",
	"execute remote content via command substitution", "execute remote script via process substitution",
	"find -delete", "find -exec/-execdir rm", "force kill processes", "force kill processes (taskkill /F)",
	"force stop service (Stop-Service -Force)", "fork bomb", "format drive (format.com)", "format filesystem",
	"git branch force delete", "git clean with force (deletes untracked files)", "git force push (rewrites remote history)",
	"git reset --hard (destroys uncommitted changes)", "grant Everyone access (icacls)",
	"hermes update (restarts gateway, kills running agents)", "in-place edit of Hermes config/env",
	"in-place edit of sensitive credential/SSH/shell-rc path", "in-place edit of system config", "init 0/6 (shutdown/reboot)",
	"kill all processes", "kill hermes/gateway process (self-termination)",
	"kill process via pgrep/pidof expansion (self-termination)", "kill processes by regex (killall -r)",
	"link a file into a sensitive credential/SSH/shell-rc path", "modify boot configuration (bcdedit /set)",
	"overwrite Hermes session/credential store", "overwrite project env/config file", "overwrite system config",
	"overwrite system file via redirection", "package manager uninstall", "pipe decoded content to shell (possible command obfuscation)",
	"pipe remote content to shell", "recursive chown to root", "recursive delete", "recursive delete of home directory",
	"recursive delete of root filesystem", "recursive world/other-writable (long flag)", "redirect to raw block device",
	"reset ACLs recursively (icacls /reset)", "reverse shell via socat EXEC:/SYSTEM:", "shell execution via heredoc",
	"start gateway outside systemd (use 'systemctl --user restart hermes-gateway')", "stop/delete service (sc)",
	"stop/restart hermes gateway (kills running agents)", "stop/restart hermes launchd service (kills running agents)",
	"stop/restart system service", "sudo with combined-flag privilege escalation", "system shutdown/reboot",
	"systemctl poweroff/reboot", "wipe disk (Clear-Disk)", "wipe free space (cipher /w)", "world/other-writable permissions",
	"write to block device", "xargs with rm", "registry delete (reg delete)", "PowerShell encoded command execution",
	"Windows PowerShell destructive delete", "docker restart/stop/kill (container lifecycle)",
	"docker/podman rm (container destruction)", "docker with remote daemon redirect (-H/--host)",
	"docker/podman container/system prune, podman system reset (deletes stopped containers and unused data)",
	"docker context use (switches default daemon for future commands)", "access to SSH keys (Windows path)",
	"pipe remote content to PowerShell (iwr | iex)", "Windows destructive delete (recursive/quiet switch)",
}
