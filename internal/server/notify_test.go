package server

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"

	"hermelien/internal/protocol"
	"hermelien/internal/push"
)

var notifyNow = time.Unix(1_800_000_000, 0)

// testNotifier is a notifier whose agents are all called "Hermes", at a fixed
// time, logging to log (nil: discarded).
func testNotifier(t *testing.T, seed protocol.Snapshot, log *bytes.Buffer) *notifier {
	t.Helper()
	h := slog.DiscardHandler
	if log != nil {
		h = slog.NewTextHandler(log, nil)
	}
	n := newNotifier(seed, func(string) string { return "Hermes" }, slog.New(h))
	n.now = func() time.Time { return notifyNow }
	return n
}

func nApproval(id string, state protocol.PromptState) protocol.Prompt {
	return protocol.Prompt{ID: id, AgentID: "default", Kind: protocol.PromptApproval, State: state,
		Title: "Hermes wants to delete a folder", Detail: "rm -rf /tmp/x"}
}

func nAgentMsg(id string, state protocol.MessageState, text string) protocol.Message {
	return protocol.Message{ID: id, AgentID: "default", Role: protocol.RoleAgent, State: state, Text: text}
}

func nUserMsg(id string, state protocol.MessageState) protocol.Message {
	return protocol.Message{ID: id, AgentID: "default", Role: protocol.RoleUser, State: state, Text: "Book me a flight"}
}

func nTask(id string, kind protocol.TaskKind, state protocol.TaskState) protocol.Task {
	return protocol.Task{ID: id, AgentID: "default", Kind: kind, State: state, Title: "Research flights"}
}

// ev turns prompts, messages and tasks into journaled events.
func ev(vs ...any) []protocol.Event {
	var out []protocol.Event
	for _, v := range vs {
		switch d := v.(type) {
		case protocol.Prompt:
			out = append(out, protocol.PromptUpserted(d))
		case protocol.Message:
			out = append(out, protocol.MessageUpserted(d))
		case protocol.Task:
			out = append(out, protocol.TaskUpserted(d))
		case protocol.Event:
			out = append(out, d)
		default:
			panic("ev: unknown value")
		}
	}
	return out
}

func observe(n *notifier, vs ...any) []notification {
	return n.observe(ev(vs...), presence{})
}

func one(t *testing.T, got []notification) notification {
	t.Helper()
	if len(got) != 1 {
		t.Fatalf("got %d notifications, want 1: %+v", len(got), got)
	}
	return got[0]
}

func none(t *testing.T, got []notification, what string) {
	t.Helper()
	if len(got) != 0 {
		t.Errorf("%s: got %+v, want no notification", what, got)
	}
}

func TestNotifyPromptOpen(t *testing.T) {
	n := testNotifier(t, protocol.Snapshot{}, nil)
	got := one(t, observe(n, nApproval("p:1", protocol.PromptOpen)))
	want := push.Notification{AgentID: "default", Title: "Hermes", Body: "Hermes wants to delete a folder",
		Tag: "default/p:1", Path: "/?agent=default&open=p%3A1", Renotify: true}
	if got.Notification != want {
		t.Errorf("notification %+v, want %+v", got.Notification, want)
	}
	if got.urgency != push.UrgencyHigh || got.audience != notForeground || got.key != "p|p:1" {
		t.Errorf("urgency %q audience %v key %q", got.urgency, got.audience, got.key)
	}
	none(t, observe(n, nApproval("p:1", protocol.PromptOpen)), "open again")
	none(t, observe(n, nApproval("p:1", protocol.PromptAnswered)), "answered")
	none(t, observe(n, nApproval("p:2", protocol.PromptAnswered)), "answered, never seen open")
}

func TestNotifyOnComputerPrompt(t *testing.T) {
	n := testNotifier(t, protocol.Snapshot{}, nil)
	p := nApproval("p:1", protocol.PromptOpen)
	p.Kind, p.Title = protocol.PromptOnComputer, "Hermes needs you at the computer"
	if got := one(t, observe(n, p)); got.Body != "Hermes needs you at the computer" || got.audience != notForeground {
		t.Errorf("on_computer: %+v", got)
	}
}

func TestNotifyQuestionBody(t *testing.T) {
	n := testNotifier(t, protocol.Snapshot{}, nil)
	q := protocol.Prompt{ID: "p:q", AgentID: "default", Kind: protocol.PromptQuestion, State: protocol.PromptOpen,
		Title: "Hermes has a question", Questions: []protocol.Question{{ID: "1", Text: "Which colour?"}}}
	if got := one(t, observe(n, q)); got.Body != "Which colour?" {
		t.Errorf("body %q", got.Body)
	}
	q.ID, q.Questions = "p:r", nil
	if got := one(t, observe(n, q)); got.Body != "Hermes has a question" {
		t.Errorf("body without questions %q", got.Body)
	}
}

func TestNotifyApprovalHidesDetail(t *testing.T) {
	n := testNotifier(t, protocol.Snapshot{}, nil)
	got := one(t, observe(n, nApproval("p:1", protocol.PromptOpen)))
	if strings.Contains(got.Body, "rm -rf") || strings.Contains(got.Title, "rm -rf") {
		t.Errorf("the command leaked: %+v", got.Notification)
	}
}

func TestNotifyPromptTTL(t *testing.T) {
	at := func(d time.Duration) *time.Time { x := notifyNow.Add(d); return &x }
	for _, tc := range []struct {
		expires *time.Time
		want    time.Duration
	}{
		{at(5 * time.Minute), 5 * time.Minute},
		{at(10 * time.Second), 60 * time.Second},
		{at(-time.Minute), 60 * time.Second},
		{at(48 * time.Hour), 24 * time.Hour},
		{nil, time.Hour},
	} {
		n := testNotifier(t, protocol.Snapshot{}, nil)
		p := nApproval("p:1", protocol.PromptOpen)
		p.ExpiresAt = tc.expires
		if got := one(t, observe(n, p)); got.ttl != tc.want {
			t.Errorf("expires %v: ttl %v, want %v", tc.expires, got.ttl, tc.want)
		}
	}
}

func TestNotifyTaskEnd(t *testing.T) {
	for _, tc := range []struct {
		name  string
		kind  protocol.TaskKind
		state protocol.TaskState
		body  string // "": no notification
	}{
		{"subagent done", protocol.TaskSubagent, protocol.TaskDone, "Finished: Research flights"},
		{"subagent failed", protocol.TaskSubagent, protocol.TaskFailed, "Failed: Research flights"},
		{"process done", protocol.TaskProcess, protocol.TaskDone, "Finished: Research flights"},
		{"process failed", protocol.TaskProcess, protocol.TaskFailed, "Failed: Research flights"},
		{"turn done", protocol.TaskTurn, protocol.TaskDone, ""},
		{"subagent cancelled", protocol.TaskSubagent, protocol.TaskCancelled, ""},
		{"subagent running", protocol.TaskSubagent, protocol.TaskRunning, ""},
		{"subagent needs you", protocol.TaskSubagent, protocol.TaskNeedsYou, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := testNotifier(t, protocol.Snapshot{}, nil)
			got := observe(n, nTask("t:3", tc.kind, tc.state))
			if tc.body == "" {
				none(t, got, tc.name)
				return
			}
			g := one(t, got)
			if g.Body != tc.body || g.Tag != "default/t:3" || g.Path != "/?agent=default&open=t%3A3" ||
				g.urgency != push.UrgencyNormal || g.ttl != 24*time.Hour || g.audience != notForeground || g.Renotify {
				t.Errorf("got %+v", g)
			}
			none(t, observe(n, nTask("t:3", tc.kind, tc.state)), "ended twice")
		})
	}
}

func TestNotifyReplyVsProactive(t *testing.T) {
	n := testNotifier(t, protocol.Snapshot{}, nil)
	none(t, observe(n, nUserMsg("u:1", protocol.StateComplete)), "user message")
	none(t, observe(n, nAgentMsg("a:1", protocol.StateStreaming, "Look")), "streaming")
	got := one(t, observe(n, nAgentMsg("a:1", protocol.StateComplete, "**Looking** into it")))
	if got.Tag != "default/chat" || got.audience != noneForeground || got.Path != "/?agent=default" ||
		got.Body != "Looking into it" || got.Title != "Hermes" || got.urgency != push.UrgencyNormal || got.ttl != 24*time.Hour {
		t.Errorf("reply: %+v", got)
	}
	got = one(t, observe(n, nAgentMsg("a:2", protocol.StateComplete, "Your flight is delayed")))
	if got.Tag != "default/chat" || got.audience != notForeground {
		t.Errorf("proactive: %+v", got)
	}
	// A failed reply pushes nothing.
	observe(n, nUserMsg("u:2", protocol.StateComplete))
	none(t, observe(n, nAgentMsg("a:3", protocol.StateFailed, "partial")), "failed")
}

// A user message that makes no new agent message leaves the next one
// proactive: one steered into the reply that is streaming, one whose submit
// failed, and ones settled after a gap (their replies arrive as history).
func TestNotifyReplyFlagCleared(t *testing.T) {
	proactive := func(t *testing.T, n *notifier, id, what string) {
		t.Helper()
		if got := one(t, observe(n, nAgentMsg(id, protocol.StateComplete, "Your flight is delayed"))); got.audience != notForeground {
			t.Errorf("%s: want proactive: %+v", what, got)
		}
	}
	t.Run("steered", func(t *testing.T) {
		n := testNotifier(t, protocol.Snapshot{}, nil)
		observe(n, nUserMsg("u:1", protocol.StateComplete), nAgentMsg("a:1", protocol.StateStreaming, "Look"))
		observe(n, nUserMsg("u:2", protocol.StateComplete)) // steered in
		one(t, observe(n, nAgentMsg("a:1", protocol.StateComplete, "Looked")))
		proactive(t, n, "a:2", "after a steered message")
	})
	t.Run("submit failed", func(t *testing.T) {
		n := testNotifier(t, protocol.Snapshot{}, nil)
		observe(n, nUserMsg("u:1", protocol.StateComplete))
		observe(n, nUserMsg("u:1", protocol.StateFailed))
		proactive(t, n, "a:1", "after a failed send")
	})
	t.Run("cancelled", func(t *testing.T) {
		n := testNotifier(t, protocol.Snapshot{}, nil)
		observe(n, nUserMsg("u:1", protocol.StateComplete))
		observe(n, nUserMsg("u:1", protocol.StateCancelled))
		proactive(t, n, "a:1", "after a cancelled message")
	})
	t.Run("another message failing keeps the flag", func(t *testing.T) {
		n := testNotifier(t, protocol.Snapshot{}, nil)
		observe(n, nUserMsg("u:1", protocol.StateComplete))
		observe(n, nUserMsg("u:2", protocol.StateFailed))
		if got := one(t, observe(n, nAgentMsg("a:1", protocol.StateComplete, "On it"))); got.audience != noneForeground {
			t.Errorf("want a reply: %+v", got)
		}
	})
	t.Run("settled after a gap", func(t *testing.T) {
		n := testNotifier(t, protocol.Snapshot{}, nil)
		observe(n, nUserMsg("u:1", protocol.StateComplete))
		n.gap("default")
		proactive(t, n, "a:1", "after a gap")
	})
	t.Run("a stuck streaming message", func(t *testing.T) {
		n := testNotifier(t, protocol.Snapshot{}, nil)
		observe(n, nAgentMsg("a:1", protocol.StateStreaming, "Look"))
		n.gap("default") // its end was missed
		observe(n, nUserMsg("u:1", protocol.StateComplete))
		if got := one(t, observe(n, nAgentMsg("a:2", protocol.StateComplete, "On it"))); got.audience != noneForeground {
			t.Errorf("want a reply: %+v", got)
		}
	})
}

func TestNotifyWakeUpReplyTakesTaskTag(t *testing.T) {
	n := testNotifier(t, protocol.Snapshot{}, nil)
	got := one(t, observe(n, nAgentMsg("a:9", protocol.StateStreaming, ""), nTask("t:3", protocol.TaskSubagent, protocol.TaskDone)))
	if got.Tag != "default/t:3" || got.Body != "Finished: Research flights" {
		t.Errorf("task: %+v", got)
	}
	got = one(t, observe(n, nAgentMsg("a:9", protocol.StateComplete, "The flights are researched")))
	if got.Tag != "default/t:3" || got.audience != notForeground || got.Path != "/?agent=default" {
		t.Errorf("follow-up: %+v", got)
	}
}

func TestNotifySkips(t *testing.T) {
	n := testNotifier(t, protocol.Snapshot{}, nil)
	none(t, observe(n, nAgentMsg("r:5", protocol.StateComplete, "old news")), "history row")
	none(t, observe(n, nAgentMsg("a:1", protocol.StateComplete, "")), "empty text")
	none(t, observe(n, nAgentMsg("a:2", protocol.StateComplete, "  \n ")), "whitespace text")
	none(t, observe(n, nAgentMsg("a:3", protocol.StateComplete, "```\ncode only\n```")), "code only")
	none(t, observe(n, protocol.AgentStatus("default", "Thinking…")), "agent.status")
	none(t, observe(n, protocol.AgentUpserted(protocol.Agent{ID: "default", Name: "Hermes"})), "agent.upserted")
	none(t, observe(n, nUserMsg("u:q", protocol.StateQueued)), "queued user message")
	none(t, observe(n, nUserMsg("r:6", protocol.StateComplete)), "user history row")
	got := one(t, observe(n, nAgentMsg("a:4", protocol.StateComplete, "Hello")))
	if got.audience != notForeground {
		t.Errorf("a queued user message and a user history row make no reply: want proactive: %+v", got)
	}
}

func TestNotifySeededFromSnapshot(t *testing.T) {
	ended := notifyNow
	done := nTask("t:1", protocol.TaskSubagent, protocol.TaskDone)
	done.EndedAt = &ended
	snap := protocol.Snapshot{
		Prompts:  []protocol.Prompt{nApproval("p:1", protocol.PromptOpen)},
		Tasks:    []protocol.Task{done},
		Messages: []protocol.Message{nAgentMsg("a:1", protocol.StateComplete, "Hi")},
	}
	n := testNotifier(t, snap, nil)
	none(t, observe(n, nApproval("p:1", protocol.PromptOpen)), "seeded prompt")
	none(t, observe(n, done), "seeded task")
	none(t, observe(n, nAgentMsg("a:1", protocol.StateComplete, "Hi")), "seeded message")
}

// A user message sent just before a restart still makes the next agent
// message a reply.
func TestNotifySeededUserSent(t *testing.T) {
	snap := protocol.Snapshot{Messages: []protocol.Message{
		nAgentMsg("a:1", protocol.StateComplete, "Hi"),
		nUserMsg("u:1", protocol.StateComplete),
	}}
	n := testNotifier(t, snap, nil)
	none(t, observe(n, nUserMsg("u:1", protocol.StateComplete)), "seeded user message")
	if got := one(t, observe(n, nAgentMsg("a:2", protocol.StateComplete, "On it"))); got.audience != noneForeground {
		t.Errorf("reply after restart: %+v", got)
	}
}

func TestNotifyDedupe(t *testing.T) {
	n := testNotifier(t, protocol.Snapshot{}, nil)
	m := nAgentMsg("a:1", protocol.StateComplete, "Hello")
	if got := observe(n, m, m); len(got) != 1 {
		t.Errorf("twice in one batch: %d", len(got))
	}
	none(t, observe(n, m), "third time")
}

func TestPushQueueFullDoesNotBlock(t *testing.T) {
	var log bytes.Buffer
	n := testNotifier(t, protocol.Snapshot{}, &log)
	n.jobs = make(chan job, 1)
	done := make(chan []notification)
	go func() {
		done <- observe(n, nApproval("p:1", protocol.PromptOpen), nApproval("p:2", protocol.PromptOpen), nApproval("p:3", protocol.PromptOpen))
	}()
	select {
	case got := <-done:
		if len(got) != 3 {
			t.Errorf("decided %d, want 3", len(got))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("observe blocked on a full queue")
	}
	if len(n.jobs) != 1 {
		t.Errorf("queued %d, want 1", len(n.jobs))
	}
	if c := strings.Count(log.String(), "push queue full; dropped"); c != 2 {
		t.Errorf("warned %d times, want 2:\n%s", c, log.String())
	}
	if !strings.Contains(log.String(), "tag=default/p:2") {
		t.Errorf("warning lacks the tag:\n%s", log.String())
	}
}

func nReport(id, title, text string) protocol.Message {
	return protocol.Message{ID: id, AgentID: "default", Role: protocol.RoleUser, State: protocol.StateComplete,
		Kind: protocol.KindReport, Title: title, Text: text}
}

func nNotice(id string, role protocol.Role, text string) protocol.Message {
	return protocol.Message{ID: id, AgentID: "default", Role: role, State: protocol.StateComplete,
		Kind: protocol.KindNotice, Text: text}
}

// A scheduled report pushes once, proactively, under the chat tag; the agent
// message that follows it is proactive too, and a silent one pushes nothing.
func TestNotifyScheduledReport(t *testing.T) {
	for _, tc := range []struct {
		name, title, text, body string
	}{
		{"titled", "Morning brief", "**Rain** at noon", "Morning brief: Rain at noon"},
		{"untitled", "", "Rain at noon", "Rain at noon"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := testNotifier(t, protocol.Snapshot{}, nil)
			r := nReport("rep:1", tc.title, tc.text)
			got := one(t, observe(n, r))
			want := push.Notification{AgentID: "default", Title: "Hermes", Body: tc.body,
				Tag: "default/chat", Path: "/?agent=default"}
			if got.Notification != want || got.key != "m|rep:1" || got.urgency != push.UrgencyNormal ||
				got.ttl != 24*time.Hour || got.audience != notForeground {
				t.Errorf("report: %+v", got)
			}
			none(t, observe(n, r), "report again")
		})
	}
	t.Run("then the agent's message", func(t *testing.T) {
		n := testNotifier(t, protocol.Snapshot{}, nil)
		one(t, observe(n, nReport("rep:1", "Morning brief", "Rain at noon")))
		got := one(t, observe(n, nReport("rep:1", "Morning brief", "Rain at noon"),
			nAgentMsg("a:1", protocol.StateComplete, "Take an umbrella")))
		if got.key != "m|a:1" || got.Tag != "default/chat" || got.audience != notForeground {
			t.Errorf("follow-up: want proactive: %+v", got)
		}
	})
	t.Run("then a silent agent message", func(t *testing.T) {
		n := testNotifier(t, protocol.Snapshot{}, nil)
		one(t, observe(n, nReport("rep:1", "Morning brief", "Rain at noon")))
		none(t, observe(n, nAgentMsg("a:1", protocol.StateStreaming, "NO_")), "streaming")
		none(t, observe(n, nAgentMsg("a:1", protocol.StateSilent, "NO_REPLY")), "silent")
		if s := n.streaming["default"]; s != "" {
			t.Errorf("streaming not cleared: %q", s)
		}
	})
	t.Run("history row", func(t *testing.T) {
		n := testNotifier(t, protocol.Snapshot{}, nil)
		none(t, observe(n, nReport("r:7", "Morning brief", "Rain at noon")), "history report")
	})
}

// A silent reply never pushes, and still answers the user's message.
func TestNotifySilentReply(t *testing.T) {
	n := testNotifier(t, protocol.Snapshot{}, nil)
	observe(n, nUserMsg("u:1", protocol.StateComplete))
	none(t, observe(n, nAgentMsg("a:1", protocol.StateStreaming, "")), "streaming")
	none(t, observe(n, nAgentMsg("a:1", protocol.StateSilent, "NO_REPLY")), "silent")
	if s := n.streaming["default"]; s != "" {
		t.Errorf("streaming not cleared: %q", s)
	}
}

// Notices never push and never count as the owner's message.
func TestNotifyNotices(t *testing.T) {
	t.Run("compaction", func(t *testing.T) {
		n := testNotifier(t, protocol.Snapshot{}, nil)
		none(t, observe(n, nNotice("n:1", protocol.RoleAgent, "Context compacted")), "agent notice")
	})
	t.Run("user notice then the agent's message", func(t *testing.T) {
		n := testNotifier(t, protocol.Snapshot{}, nil)
		none(t, observe(n, nNotice("n:2", protocol.RoleUser, "Background task finished")), "user notice")
		if got := one(t, observe(n, nAgentMsg("a:1", protocol.StateComplete, "Done"))); got.audience != notForeground {
			t.Errorf("want proactive: %+v", got)
		}
	})
	t.Run("user notice beside a finished task", func(t *testing.T) {
		n := testNotifier(t, protocol.Snapshot{}, nil)
		observe(n, nTask("t:3", protocol.TaskSubagent, protocol.TaskDone),
			nNotice("n:3", protocol.RoleUser, "Background task finished"),
			nAgentMsg("a:1", protocol.StateStreaming, ""))
		got := one(t, observe(n, nAgentMsg("a:1", protocol.StateComplete, "The flights are researched")))
		if got.Tag != "default/t:3" || got.audience != notForeground {
			t.Errorf("follow-up: %+v", got)
		}
	})
	t.Run("user notice after the owner's message", func(t *testing.T) {
		n := testNotifier(t, protocol.Snapshot{}, nil)
		observe(n, nUserMsg("u:1", protocol.StateComplete))
		observe(n, nNotice("n:4", protocol.RoleUser, "Background task finished"))
		if got := one(t, observe(n, nAgentMsg("a:1", protocol.StateComplete, "On it"))); got.audience != noneForeground {
			t.Errorf("want a reply: %+v", got)
		}
	})
}

// Seeded reports are not pushed again, and kinded user rows make no reply.
func TestNotifySeededKinds(t *testing.T) {
	r := nReport("rep:1", "Morning brief", "Rain at noon")
	snap := protocol.Snapshot{Messages: []protocol.Message{
		nAgentMsg("a:1", protocol.StateComplete, "Hi"),
		r,
		nNotice("n:1", protocol.RoleUser, "Background task finished"),
	}}
	n := testNotifier(t, snap, nil)
	if s := n.userSent["default"]; s != "" {
		t.Errorf("userSent %q, want none", s)
	}
	none(t, observe(n, r), "seeded report")
	if got := one(t, observe(n, nAgentMsg("a:2", protocol.StateComplete, "Take an umbrella"))); got.audience != notForeground {
		t.Errorf("want proactive: %+v", got)
	}
}

func inChat(m protocol.Message, sid string) protocol.Message { m.SessionID = sid; return m }

func TestNotifyChatReplyToOwnMessage(t *testing.T) {
	n := testNotifier(t, protocol.Snapshot{}, nil)
	none(t, observe(n, inChat(nUserMsg("u:s2", protocol.StateComplete), "s2")), "user message")
	none(t, observe(n, inChat(nAgentMsg("a:s2", protocol.StateStreaming, "Look"), "s2")), "streaming")
	got := one(t, observe(n, inChat(nAgentMsg("a:s2", protocol.StateComplete, "Looking into it"), "s2")))
	if got.Tag != "default/chat/s2" || got.Path != "/?agent=default&session=s2" || got.Title != "Hermes" ||
		got.audience != noneForeground || got.Body != "Looking into it" {
		t.Errorf("chat reply: %+v", got)
	}
}

func TestNotifyChatSilentOtherwise(t *testing.T) {
	n := testNotifier(t, protocol.Snapshot{}, nil)
	none(t, observe(n, inChat(nAgentMsg("a:1", protocol.StateComplete, "Unprompted"), "s2")), "unprompted")
	rep := inChat(nReport("r:1", "Daily", "All good"), "s2")
	none(t, observe(n, rep), "report")
	none(t, observe(n, inChat(nNotice("n:1", protocol.RoleAgent, "Heads up"), "s2")), "notice")
	p := nApproval("p:1", protocol.PromptOpen)
	p.SessionID = "s2"
	none(t, observe(n, p), "open prompt")
	tk := nTask("t:1", protocol.TaskSubagent, protocol.TaskDone)
	tk.SessionID = "s2"
	none(t, observe(n, tk), "ended task")
	// An ended task in s2 does not retag the Bot Chat's proactive message.
	if got := one(t, observe(n, nAgentMsg("a:2", protocol.StateComplete, "Bot"))); got.Tag != "default/chat" {
		t.Errorf("bot chat: %+v", got)
	}
}

func TestNotifyUserSentPerChat(t *testing.T) {
	n := testNotifier(t, protocol.Snapshot{}, nil)
	observe(n, inChat(nUserMsg("u:s2", protocol.StateComplete), "s2"))
	if got := one(t, observe(n, nAgentMsg("a:1", protocol.StateComplete, "Proactive"))); got.audience != notForeground {
		t.Errorf("bot chat took s2's user message: %+v", got)
	}
	observe(n, nUserMsg("u:1", protocol.StateComplete))
	none(t, observe(n, inChat(nAgentMsg("a:s2", protocol.StateComplete, "Other"), "s3")), "other chat")
	if got := one(t, observe(n, inChat(nAgentMsg("a:s2b", protocol.StateComplete, "Reply"), "s2"))); got.Tag != "default/chat/s2" {
		t.Errorf("s2 reply: %+v", got)
	}
	if got := one(t, observe(n, nAgentMsg("a:2", protocol.StateComplete, "Reply"))); got.audience != noneForeground {
		t.Errorf("bot chat reply: %+v", got)
	}
	// A gap forgets every chat of the agent.
	observe(n, inChat(nUserMsg("u:s2b", protocol.StateComplete), "s2"))
	n.gap("default")
	none(t, observe(n, inChat(nAgentMsg("a:s2c", protocol.StateComplete, "x"), "s2")), "after gap")
}

func TestNotifySeededUserSentPerChat(t *testing.T) {
	snap := protocol.Snapshot{Messages: []protocol.Message{inChat(nUserMsg("u:s2", protocol.StateComplete), "s2")}}
	n := testNotifier(t, snap, nil)
	if got := one(t, observe(n, inChat(nAgentMsg("a:s2", protocol.StateComplete, "On it"), "s2"))); got.Tag != "default/chat/s2" {
		t.Errorf("reply after restart: %+v", got)
	}
}

// Equal ids in two chats never share dedupe, class or user-sent state.
func TestNotifySameIDInTwoChats(t *testing.T) {
	n := testNotifier(t, protocol.Snapshot{}, nil)
	// Bot Chat proactive message first: its class and seen entry exist.
	if got := one(t, observe(n, nAgentMsg("a:1", protocol.StateComplete, "Proactive"))); got.audience != notForeground {
		t.Errorf("bot chat: %+v", got)
	}
	observe(n, inChat(nUserMsg("u:1", protocol.StateComplete), "s2"))
	got := one(t, observe(n, inChat(nAgentMsg("a:1", protocol.StateComplete, "Reply"), "s2")))
	if got.Tag != "default/chat/s2" || got.audience != noneForeground {
		t.Errorf("s2 with the Bot Chat's ids: %+v", got)
	}
	// And the other way: the Bot Chat's user message id seen in s2 first.
	observe(n, nUserMsg("u:1", protocol.StateComplete))
	if got := one(t, observe(n, nAgentMsg("a:9", protocol.StateComplete, "Reply"))); got.audience != noneForeground {
		t.Errorf("bot chat reply: %+v", got)
	}
}

// gap clears only the agent's own chats, not those of an agent whose id
// extends it.
func TestNotifyGapExactAgent(t *testing.T) {
	n := testNotifier(t, protocol.Snapshot{}, nil)
	m := nUserMsg("u:1", protocol.StateComplete)
	m.AgentID = "a/b"
	observe(n, m)
	n.gap("a")
	if n.userSent["a/b"] == "" {
		t.Error("gap(a) cleared agent a/b")
	}
	n.gap("a/b")
	if n.userSent["a/b"] != "" {
		t.Error("gap(a/b) kept its state")
	}
}

// In a chat other than the Bot Chat only a reply to a message sent from
// Hermelien pushes: one typed on Desktop (that the translator follows from
// Hermes's queue) makes no reply. The Bot Chat's rule is unchanged.
func TestNotifyChatReplyOnlyToHermelienSends(t *testing.T) {
	n := testNotifier(t, protocol.Snapshot{}, nil)
	n.sentHere = func(m protocol.Message) bool { return m.ClientID == "c-here" }
	desk := inChat(nUserMsg("u:c-desk", protocol.StateComplete), "s2")
	desk.ClientID = "c-desk"
	observe(n, desk)
	none(t, observe(n, inChat(nAgentMsg("a:1", protocol.StateComplete, "To Desktop"), "s2")), "reply to a Desktop message")
	here := inChat(nUserMsg("u:c-here", protocol.StateComplete), "s2")
	here.ClientID = "c-here"
	observe(n, here)
	if got := one(t, observe(n, inChat(nAgentMsg("a:2", protocol.StateComplete, "To you"), "s2"))); got.Tag != "default/chat/s2" {
		t.Errorf("reply to a Hermelien send: %+v", got)
	}
	home := nUserMsg("u:c-desk2", protocol.StateComplete)
	home.ClientID = "c-desk2"
	observe(n, home)
	if got := one(t, observe(n, nAgentMsg("a:3", protocol.StateComplete, "Home"))); got.audience != noneForeground {
		t.Errorf("bot chat reply: %+v", got)
	}
}
