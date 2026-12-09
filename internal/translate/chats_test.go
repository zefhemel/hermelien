package translate

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hermelien/internal/hermes"
	"hermelien/internal/protocol"
)

// chatTurn is a turn touching every kind of output: a queued user input, a
// status, a streamed reply (live), a checklist and a background process
// (tasks), an approval (prompt), a work notice.
func chatTurn() []hermes.Event {
	resume := hermes.Event{Body: hermes.ResumeSnapshot{Pending: []hermes.PendingAdmission{
		{AdmissionID: "A", InputID: "c1", Status: "queued", Text: "hello"},
	}}}
	return []hermes.Event{
		resume,
		ev("message.start", "A", 1, `{}`),
		ev("thinking.delta", "A", 1, `{"text":"(¬_¬) reasoning..."}`),
		delta("A", "Hi", 0, 0),
		ev("todo.updated", "A", 1, `{"revision":1,"todos":[{"id":"1","content":"Read","status":"in_progress"}]}`),
		ev("approval.request", "A", 1, approvalReq),
		ev("subagent.start", "A", 1, `{"subagent_id":"sa-1","goal":"Look it up","delegation_id":"deleg_1"}`),
		ev("message.complete", "A", 1, `{"text":"Hi there","status":"complete"}`),
	}
}

// Every message, task, prompt, status and live delta of a chat's translator
// carries the chat's sessionId; the Bot Chat's carry none.
func TestTranslatorStampsSession(t *testing.T) {
	for _, sid := range []string{"s2", ""} {
		tr := New("a", sid)
		tr.now = func() time.Time { return fixedNow }
		seen := map[protocol.EventType]bool{}
		lives := 0
		for _, e := range chatTurn() {
			e.AgentID = "a"
			evs, live := tr.Apply(e)
			for _, x := range evs {
				seen[x.Type] = true
				if got := x.SessionID(); got != sid {
					t.Errorf("sid %q: %s has sessionId %q", sid, x.Type, got)
				}
				b, _ := json.Marshal(x)
				if sid == "" && strings.Contains(string(b), "sessionId") {
					t.Errorf("Bot Chat event marshals a sessionId: %s", b)
				}
			}
			for _, l := range live {
				lives++
				if l.SessionID != sid {
					t.Errorf("sid %q: live has sessionId %q", sid, l.SessionID)
				}
			}
		}
		for _, ty := range []protocol.EventType{protocol.TypeMessageUpserted, protocol.TypeTaskUpserted, protocol.TypePromptUpserted, protocol.TypeAgentStatus} {
			if !seen[ty] {
				t.Errorf("sid %q: the turn made no %s", sid, ty)
			}
		}
		if lives == 0 {
			t.Errorf("sid %q: no live delta", sid)
		}
	}
	// Transcript rows of a chat carry it too.
	rows := FromChatHistory("a", "s2", []hermes.RawMessage{{ID: "1", Role: "user", Text: "x", CreatedAt: fixedNow}})
	if len(rows) != 1 || rows[0].SessionID != "s2" {
		t.Errorf("FromChatHistory = %+v", rows)
	}
}

// Closing a chat expires its open prompts with the "Open this chat to
// answer" line and forgets them, so a reopen's resume shows them again; its
// status goes idle.
func TestCloseChatExpiresPrompts(t *testing.T) {
	tr := New("a", "s2")
	tr.now = func() time.Time { return fixedNow }
	tr.Apply(ev("message.start", "A", 1, `{}`))
	tr.Apply(delta("A", "Hi", 0, 0))
	tr.Apply(ev("approval.request", "A", 1, approvalReq))
	evs := tr.CloseChat()
	ps := prompts(t, evs)
	if len(ps) != 1 || ps[0].State != protocol.PromptExpired || ps[0].Answer != CopyOpenChatToAnswer || ps[0].SessionID != "s2" {
		t.Fatalf("closing prompts %+v", ps)
	}
	idle := false
	for _, e := range evs {
		if v, _ := e.Decode(); v == (protocol.Status{SessionID: "s2"}) {
			idle = true
		}
	}
	if !idle {
		t.Errorf("no idle status in %v", evs)
	}
	if again := tr.CloseChat(); len(again) != 0 {
		t.Errorf("second close: %v", again)
	}
	// The reopen's resume lists it again: open again.
	evs, _ = tr.Apply(hermes.Event{AgentID: "a", SessionID: "s2", Body: hermes.ResumeSnapshot{Prompts: []hermes.OpenPrompt{{ID: "ap1", Kind: hermes.PromptApproval, Command: "rm -rf /tmp/x"}}}})
	ps = prompts(t, evs)
	if len(ps) != 1 || ps[0].State != protocol.PromptOpen {
		t.Errorf("reopened prompts %+v", ps)
	}
}
