package server

import (
	"log/slog"
	"net/url"
	"sync"
	"time"

	"hermelien/internal/bounded"
	"hermelien/internal/protocol"
	"hermelien/internal/push"
	"hermelien/internal/translate"
)

// audience is which subscribed devices a notification goes to.
type audience int

const (
	// notForeground: every device that is not in the foreground ("needs
	// you" pushes: a laptop left visible must not silence the phone).
	notForeground audience = iota
	// noneForeground: every device, but only if none is in the foreground
	// (replies: chat the owner is already following).
	noneForeground
)

// notification is a push the notifier decided on.
type notification struct {
	key string // dedupe key ("p|<id>", "t|<id>", "m|<id>")
	push.Notification
	urgency  push.Urgency
	ttl      time.Duration
	audience audience
}

// rule turns one journaled event (and its decoded value) into a
// notification, or reports false.
type rule func(n *notifier, b *batch, e protocol.Event, v any) (notification, bool)

// notifyRules are the push rules. Order matters; the first rule that returns
// true wins.
var notifyRules = []rule{promptRule, taskRule, reportRule, messageRule}

// batch is what the notifier knows about one append as a whole.
type batch struct {
	// endedTask is, per agent, the tag of a subagent or process task that
	// ended (done or failed) in this append: an agent message first seen
	// beside it is Hermes's wake-up turn, that task's follow-up.
	endedTask map[string]string
}

// msgClass is what an agent message's push is: its tag and audience,
// decided when the message is first seen.
type msgClass struct {
	tag      string
	audience audience
	silent   bool // never pushes (not a reply to the owner in another chat)
}

const (
	notifySeenMax = 4096
	notifyQueue   = 256
	bodyRunes     = 140

	promptTTLDefault = time.Hour
	promptTTLMin     = 60 * time.Second
	itemTTL          = 24 * time.Hour
)

// notifier decides from the journal stream what to push (see the rules) and
// queues it for the delivery loop (pushsend.go). Its mutex is a leaf: lock
// order agent.mu → hub.mu → notifier.mu. It never calls into the hub or the
// journal.
type notifier struct {
	mu sync.Mutex
	// seen are the dedupe keys of what was notified (or seeded at start).
	seen *bounded.FIFO[string, struct{}]
	// class maps an agent message id to its push class, set on first sight.
	class *bounded.FIFO[string, msgClass]
	// userSent: per chat (protocol.ChatKey), the id of a user message sent
	// since the chat's previous agent message appeared, while no reply was
	// streaming (the next agent message is a reply).
	userSent map[string]string
	// streaming: per chat, the id of the agent message that is streaming (a
	// user message sent meanwhile is steered into it, and makes no reply).
	streaming map[string]string
	// chats maps the chat keys in userSent and streaming to their agent, so
	// gap clears exactly one agent's chats.
	chats map[string]string
	// sentHere reports whether user message m was sent from Hermelien
	// (nil: every user message counts as the owner's).
	sentHere func(m protocol.Message) bool
	name     func(agentID string) string
	now      func() time.Time
	jobs     chan job
	log      *slog.Logger
}

// job is a decided notification and who was looking when it was decided.
type job struct {
	n notification
	p presence
}

// newNotifier returns a notifier that remembers what seed (the journal at
// startup) already shows, so nothing is pushed again after a restart.
func newNotifier(seed protocol.Snapshot, name func(string) string, log *slog.Logger) *notifier {
	n := &notifier{
		seen:      bounded.New[string, struct{}](notifySeenMax),
		class:     bounded.New[string, msgClass](notifySeenMax),
		userSent:  map[string]string{},
		streaming: map[string]string{},
		chats:     map[string]string{},
		name:      name,
		now:       time.Now,
		jobs:      make(chan job, notifyQueue),
		log:       log,
	}
	for _, p := range seed.Prompts {
		if p.State == protocol.PromptOpen {
			n.seen.Put("p|"+qid(p.SessionID, p.ID), struct{}{})
		}
	}
	for _, t := range seed.Tasks {
		if t.State == protocol.TaskDone || t.State == protocol.TaskFailed || t.State == protocol.TaskCancelled {
			n.seen.Put("t|"+qid(t.SessionID, t.ID), struct{}{})
		}
	}
	// Messages in order, classified as if they arrived live, so a user
	// message sent just before a restart still makes the next one a reply.
	b := &batch{endedTask: map[string]string{}}
	for _, m := range seed.Messages {
		if _, hist := translate.HistoryRowID(m.ID); hist {
			continue
		}
		if m.Kind != "" { // a report or notice: never the owner's message
			if m.Kind == protocol.KindReport && m.State == protocol.StateComplete {
				n.seen.Put("m|"+qid(m.SessionID, m.ID), struct{}{})
			}
			continue
		}
		switch m.Role {
		case protocol.RoleUser:
			if m.State == protocol.StateComplete {
				n.seen.Put("u|"+qid(m.SessionID, m.ID), struct{}{})
				n.userSent[chatOf(m)] = m.ID
				n.chats[chatOf(m)] = m.AgentID
			}
		case protocol.RoleAgent:
			n.classify(b, m)
			if m.State == protocol.StateComplete || m.State == protocol.StateFailed {
				n.seen.Put("m|"+qid(m.SessionID, m.ID), struct{}{})
			}
		}
	}
	return n
}

// observe decides the notifications of events appended together, seen with
// presence p, and queues them without blocking (a full queue drops them with
// a warning). It returns what it decided.
func (n *notifier) observe(events []protocol.Event, p presence) []notification {
	n.mu.Lock()
	defer n.mu.Unlock()
	decoded := make([]any, len(events))
	b := &batch{endedTask: map[string]string{}}
	for i, e := range events {
		v, err := e.Decode()
		if err != nil {
			continue
		}
		decoded[i] = v
		if t, ok := v.(protocol.Task); ok && t.SessionID == "" && pushesEnd(t) && !n.isSeen("t|"+qid(t.SessionID, t.ID)) {
			b.endedTask[t.AgentID] = t.AgentID + "/" + t.ID
		}
	}
	var out []notification
	for i, e := range events {
		if decoded[i] == nil {
			continue
		}
		for _, r := range notifyRules {
			if nt, ok := r(n, b, e, decoded[i]); ok {
				n.seen.Put(nt.key, struct{}{})
				out = append(out, nt)
				select {
				case n.jobs <- job{n: nt, p: p}:
				default:
					n.log.Warn("push queue full; dropped", "tag", nt.Tag)
				}
				break
			}
		}
	}
	return out
}

func (n *notifier) isSeen(key string) bool {
	_, ok := n.seen.Get(key)
	return ok
}

// title is the agent's name, falling back to its id.
func (n *notifier) title(agentID string) string {
	if name := n.name(agentID); name != "" {
		return name
	}
	return agentID
}

// pushesEnd reports whether t is a background task that ended in a way that
// pushes (the owner stopping it does not; a turn is its reply's checklist).
func pushesEnd(t protocol.Task) bool {
	return (t.Kind == protocol.TaskSubagent || t.Kind == protocol.TaskProcess) &&
		(t.State == protocol.TaskDone || t.State == protocol.TaskFailed)
}

// itemPath is the deep link to an agent's prompt or task.
func itemPath(agentID, itemID string) string {
	return "/?" + url.Values{"agent": {agentID}, "open": {itemID}}.Encode()
}

// chatPath is the deep link to an agent's chat: the Bot Chat, or with a
// session id another chat.
func chatPath(agentID, sessionID string) string {
	v := url.Values{"agent": {agentID}}
	if sessionID != "" {
		v.Set("session", sessionID)
	}
	return "/?" + v.Encode()
}

// promptRule: a prompt newly open (an approval, a question, or something
// for the computer) pushes its title, or a question's first question; never
// an approval's Detail (the command), as notifications show on lock screens.
func promptRule(n *notifier, _ *batch, _ protocol.Event, v any) (notification, bool) {
	p, ok := v.(protocol.Prompt)
	if !ok || p.SessionID != "" || p.State != protocol.PromptOpen || n.isSeen("p|"+qid(p.SessionID, p.ID)) {
		return notification{}, false
	}
	body := push.PlainText(p.Title, bodyRunes)
	if p.Kind == protocol.PromptQuestion && len(p.Questions) > 0 {
		if q := push.PlainText(p.Questions[0].Text, bodyRunes); q != "" {
			body = q
		}
	}
	ttl := promptTTLDefault
	if p.ExpiresAt != nil {
		ttl = min(max(p.ExpiresAt.Sub(n.now()), promptTTLMin), itemTTL)
	}
	return notification{
		key: "p|" + qid(p.SessionID, p.ID),
		Notification: push.Notification{
			AgentID: p.AgentID, Title: n.title(p.AgentID), Body: body,
			Tag: p.AgentID + "/" + p.ID, Path: itemPath(p.AgentID, p.ID), Renotify: true,
		},
		urgency: push.UrgencyHigh, ttl: ttl, audience: notForeground,
	}, true
}

// taskRule: a subagent or process task that finished or failed.
func taskRule(n *notifier, _ *batch, _ protocol.Event, v any) (notification, bool) {
	t, ok := v.(protocol.Task)
	if !ok || t.SessionID != "" || !pushesEnd(t) || n.isSeen("t|"+qid(t.SessionID, t.ID)) {
		return notification{}, false
	}
	verb := "Finished: "
	if t.State == protocol.TaskFailed {
		verb = "Failed: "
	}
	return notification{
		key: "t|" + qid(t.SessionID, t.ID),
		Notification: push.Notification{
			AgentID: t.AgentID, Title: n.title(t.AgentID), Body: push.PlainText(verb+t.Title, bodyRunes),
			Tag: t.AgentID + "/" + t.ID, Path: itemPath(t.AgentID, t.ID),
		},
		urgency: push.UrgencyNormal, ttl: itemTTL, audience: notForeground,
	}, true
}

// reportRule: a scheduled report delivered to the chat pushes proactively
// under the chat tag, so the agent's follow-up replaces it. It is a user row
// but not the owner's message: the follow-up is proactive, not a reply.
func reportRule(n *notifier, _ *batch, _ protocol.Event, v any) (notification, bool) {
	m, ok := v.(protocol.Message)
	if !ok || m.SessionID != "" || m.Kind != protocol.KindReport || m.State != protocol.StateComplete || n.isSeen("m|"+qid(m.SessionID, m.ID)) {
		return notification{}, false
	}
	if _, hist := translate.HistoryRowID(m.ID); hist {
		return notification{}, false
	}
	text := m.Text
	if m.Title != "" {
		text = m.Title + ": " + text
	}
	body := push.PlainText(text, bodyRunes)
	if body == "" {
		return notification{}, false
	}
	return notification{
		key: "m|" + qid(m.SessionID, m.ID),
		Notification: push.Notification{
			AgentID: m.AgentID, Title: n.title(m.AgentID), Body: body,
			Tag: m.AgentID + "/chat", Path: chatPath(m.AgentID, ""),
		},
		urgency: push.UrgencyNormal, ttl: itemTTL, audience: notForeground,
	}, true
}

// messageRule: a user message sent makes the agent's next message a reply
// (pushed only when nothing is in front), unless it was steered into a reply
// already streaming or then failed or was cancelled; other agent messages are
// proactive, or a finished task's follow-up (taking its tag). History rows,
// reports (reportRule) and notices never push here, nor count as the owner's
// message; silent replies are never complete, so never push. In a chat other
// than the Bot Chat only that "it answered you" reply pushes, to a message
// sent from Hermelien (sentHere).
func messageRule(n *notifier, b *batch, _ protocol.Event, v any) (notification, bool) {
	m, ok := v.(protocol.Message)
	if !ok || m.Kind != "" {
		return notification{}, false
	}
	if _, hist := translate.HistoryRowID(m.ID); hist {
		return notification{}, false
	}
	chat := chatOf(m)
	if m.Role == protocol.RoleUser {
		switch {
		case m.State == protocol.StateComplete && !n.isSeen("u|"+qid(m.SessionID, m.ID)):
			n.seen.Put("u|"+qid(m.SessionID, m.ID), struct{}{})
			// In another chat only a message sent from Hermelien makes
			// a reply (one typed on Desktop doesn't).
			here := m.SessionID == "" || n.sentHere == nil || n.sentHere(m)
			if n.streaming[chat] == "" && here { // else steered into that reply
				n.userSent[chat] = m.ID
				n.chats[chat] = m.AgentID
			}
		case m.State == protocol.StateFailed || m.State == protocol.StateCancelled:
			if n.userSent[chat] == m.ID { // it never ran
				delete(n.userSent, chat)
			}
		}
		return notification{}, false
	}
	if m.Role != protocol.RoleAgent {
		return notification{}, false
	}
	if m.State == protocol.StateStreaming {
		n.streaming[chat] = m.ID
		n.chats[chat] = m.AgentID
	} else if n.streaming[chat] == m.ID {
		delete(n.streaming, chat)
	}
	c := n.classify(b, m)
	if c.silent || m.State != protocol.StateComplete || n.isSeen("m|"+qid(m.SessionID, m.ID)) {
		return notification{}, false
	}
	body := push.PlainText(m.Text, bodyRunes)
	if body == "" {
		return notification{}, false
	}
	return notification{
		key: "m|" + qid(m.SessionID, m.ID),
		Notification: push.Notification{
			AgentID: m.AgentID, Title: n.title(m.AgentID), Body: body,
			Tag: c.tag, Path: chatPath(m.AgentID, m.SessionID),
		},
		urgency: push.UrgencyNormal, ttl: itemTTL, audience: c.audience,
	}, true
}

// classify returns agent message m's class, deciding it on first sight.
func (n *notifier) classify(b *batch, m protocol.Message) msgClass {
	if c, ok := n.class.Get(qid(m.SessionID, m.ID)); ok {
		return c
	}
	chat := chatOf(m)
	if m.SessionID != "" { // another chat: only a reply to the owner pushes
		c := msgClass{silent: true}
		if n.userSent[chat] != "" {
			c = msgClass{tag: m.AgentID + "/chat/" + m.SessionID, audience: noneForeground}
			delete(n.userSent, chat)
		}
		n.class.Put(qid(m.SessionID, m.ID), c)
		return c
	}
	c := msgClass{tag: m.AgentID + "/chat", audience: notForeground} // proactive
	switch {
	case b.endedTask[m.AgentID] != "":
		c.tag = b.endedTask[m.AgentID] // follow-up
	case n.userSent[chat] != "":
		c.audience = noneForeground // reply
		delete(n.userSent, chat)
	}
	n.class.Put(qid(m.SessionID, m.ID), c)
	return c
}

// gap forgets what the agent's live messages implied before events were
// missed: the messages a gap settles as sent ran unseen (their replies
// arrive as history rows), and a streaming message's end may be lost.
func (n *notifier) gap(agentID string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, m := range []map[string]string{n.userSent, n.streaming} {
		for k := range m {
			if n.chats[k] == agentID {
				delete(m, k)
			}
		}
	}
}

// qid qualifies a message, prompt or task id by its chat, so equal ids in two
// chats never share a dedupe or class entry. The Bot Chat's key is the bare id.
func qid(sessionID, id string) string {
	if sessionID == "" {
		return id
	}
	return sessionID + "\x00" + id
}
