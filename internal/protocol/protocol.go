// Package protocol defines the Hermelien wire types spoken between the Go
// server and the PWA. It is the source of truth: cmd/protogen generates
// web/src/protocol.gen.ts from it (go generate), and testdata/fixtures.json
// holds canonical examples that both sides test against. Every JSON tag is
// camelCase. Nothing here knows about Hermes.
package protocol

//go:generate go run hermelien/cmd/protogen -out ../../web/src/protocol.gen.ts

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"
)

// Role is who wrote a message.
type Role string

const (
	RoleUser  Role = "user"
	RoleAgent Role = "agent"
)

// MessageState is where a message is in its life. The client additionally
// has "sending" for optimistic messages that were not acked yet; the server
// never sends it.
type MessageState string

const (
	StateStreaming MessageState = "streaming"
	StateComplete  MessageState = "complete"
	StateFailed    MessageState = "failed"

	// Waiting messages (user messages only): sent while the agent was busy,
	// held in Hermes's queue until the current reply ends. They are not chat
	// bubbles until they become StateComplete (Hermes started them, or a
	// steer handed them to the running reply).
	StateQueued    MessageState = "queued"    // waiting its turn
	StateSteering  MessageState = "steering"  // being handed to the running reply
	StateCancelled MessageState = "cancelled" // removed from the queue before it ran

	// StateSilent: the reply ended with nothing to say (no text, or only a
	// Hermes silence marker). Never a chat row, and never counts as a reply.
	StateSilent MessageState = "silent"
)

// MessageKind is what a message is, beyond ordinary chat ("" = chat).
type MessageKind string

const (
	KindReport MessageKind = "scheduled_report" // a scheduled job's output delivered to the chat
	KindNotice MessageKind = "notice"           // a one-line machine notice (background work, compaction)
)

// EventType is the type of a journaled event. Each constant's "Data:"
// comment names the type of its Data (cmd/protogen reads it).
type EventType string

const (
	TypeAgentUpserted   EventType = "agent.upserted"   // Data: Agent
	TypeMessageUpserted EventType = "message.upserted" // Data: Message
	TypeAgentStatus     EventType = "agent.status"     // Data: Status
	TypePromptUpserted  EventType = "prompt.upserted"  // Data: Prompt
	TypeTaskUpserted    EventType = "task.upserted"    // Data: Task
)

// Agent is one Hermes agent (profile) as the app shows it.
type Agent struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Title string `json:"title"`
	// Avatar is the URL of the agent's picture, or "" to draw its face.
	Avatar string `json:"avatar"`
	// Color is the agent's tint (a CSS color: #hex, rgb() or hsl()), or "".
	// Optional for the client: caches from before it existed lack it.
	Color string `json:"color" ts:"string?"`
	// Shape is the face's shape (e.g. "squircle", "cloud"), or "" for the
	// default. Optional for the client, as Color.
	Shape  string `json:"shape" ts:"string?"`
	Status string `json:"status"`
	Unread int    `json:"unread"`
}

// Message is one chat bubble.
type Message struct {
	ID      string `json:"id"`
	AgentID string `json:"agentId"`
	// SessionID is the Hermes session (chat) it belongs to; "" is the Bot Chat.
	SessionID string `json:"sessionId,omitempty" ts:"string?"`
	// ClientID is the client-generated idempotency key of a user message
	// (empty for agent messages and for user messages sent elsewhere).
	ClientID string `json:"clientId,omitempty"`
	Role     Role   `json:"role"`
	// Text is markdown.
	Text      string       `json:"text"`
	State     MessageState `json:"state"`
	CreatedAt time.Time    `json:"createdAt"`
	// Activity is what the agent did while working on this reply (tool
	// calls), in order. Agent messages only; absent when it did nothing.
	Activity []Step `json:"activity,omitempty"`
	// CanSteer: a waiting message (StateQueued) Hermes can hand to the
	// running reply (QueueActionSteer).
	CanSteer bool `json:"canSteer,omitempty"`
	// Kind is what the message is beyond chat ("" = chat). Optional for the
	// client: journals and caches from before it existed lack it.
	Kind MessageKind `json:"kind,omitempty" ts:"MessageKind?"`
	// Title is a report's job name (KindReport), else "".
	Title string `json:"title,omitempty" ts:"string?"`
	// TaskID is the task a finished-work notice (KindNotice) is about, "".
	TaskID string `json:"taskId,omitempty" ts:"string?"`
}

// StepState is where a step is.
type StepState string

const (
	StepRunning StepState = "running"
	StepDone    StepState = "done"
	StepFailed  StepState = "failed"
	StepPending StepState = "pending" // not started yet (a task's checklist item)
)

// Step is one thing an agent did while working on a reply: a tool call.
type Step struct {
	ID   string `json:"id"`
	Tool string `json:"tool"` // the agent's tool name, e.g. "terminal"
	// Detail is a short description of the call from the agent (e.g. the
	// command run); may be empty.
	Detail     string    `json:"detail,omitempty"`
	State      StepState `json:"state"`
	DurationMs int64     `json:"durationMs,omitempty"`
}

// PromptKind is what a prompt asks for.
type PromptKind string

const (
	PromptApproval   PromptKind = "approval"    // allow or refuse something the agent wants to do
	PromptQuestion   PromptKind = "question"    // one or more questions with choices and/or free text
	PromptOnComputer PromptKind = "on_computer" // needs the owner at the computer; never answered here
)

// PromptState is where a prompt is.
type PromptState string

const (
	PromptOpen              PromptState = "open"
	PromptAnswered          PromptState = "answered"           // answered from Hermelien
	PromptAnsweredElsewhere PromptState = "answered_elsewhere" // answered on another device or app
	PromptExpired           PromptState = "expired"            // the agent stopped waiting
	PromptCancelled         PromptState = "cancelled"          // the turn was interrupted or the agent shut down
)

// ApprovalChoice is an approval's answer, in the order the buttons show them.
type ApprovalChoice string

const (
	ChoiceOnce   ApprovalChoice = "once"
	ChoiceAlways ApprovalChoice = "always"
	ChoiceDeny   ApprovalChoice = "deny"
)

// AnswerResult is the result of an answer frame, carried by its ack.
type AnswerResult string

const (
	ResultResolved        AnswerResult = "resolved"
	ResultAlreadyResolved AnswerResult = "already_resolved"
	ResultExpired         AnswerResult = "expired"
)

// QueueResult is the result of a queueAction frame, carried by its ack.
type QueueResult string

const (
	ResultDone        QueueResult = "done"        // Hermes did it
	ResultStarted     QueueResult = "started"     // the message already started running
	ResultGone        QueueResult = "gone"        // Hermes no longer has the message
	ResultUnavailable QueueResult = "unavailable" // Hermes cannot do it right now
)

// Prompt is something the agent is waiting on the owner for: an approval, a
// question, or something only possible at the computer.
type Prompt struct {
	ID      string `json:"id"`
	AgentID string `json:"agentId"`
	// SessionID is the Hermes session (chat) it belongs to; "" is the Bot Chat.
	SessionID string      `json:"sessionId,omitempty" ts:"string?"`
	Kind      PromptKind  `json:"kind"`
	State     PromptState `json:"state"`
	CreatedAt time.Time   `json:"createdAt"`
	ExpiresAt *time.Time  `json:"expiresAt,omitempty"`
	// MessageID is the agent message the prompt belongs to ("" if unknown).
	MessageID string `json:"messageId"`
	// Title is a plain-language sentence, e.g. "Hermes wants to delete a folder".
	Title string `json:"title"`
	// Detail is the command or an extra line; may be "".
	Detail string `json:"detail"`
	// Cautious is set when the agent's safety check advised against it.
	Cautious bool `json:"cautious"`
	// Choices are the approval choices offered: a subset of once|always|deny,
	// in that order. Approvals only.
	Choices []ApprovalChoice `json:"choices,omitempty"`
	// Questions are the questions asked, in order. Questions only.
	Questions []Question `json:"questions,omitempty"`
	// Answer is a human summary of the answer once answered ("Allowed
	// once", "red; apple, plum"), else "".
	Answer string `json:"answer"`
}

// Question is one question of a question prompt.
type Question struct {
	ID      string   `json:"id"`
	Text    string   `json:"text"`
	Choices []string `json:"choices,omitempty"` // empty: free text only
	// Recommended is the index of the recommended choice, -1 for none.
	Recommended int  `json:"recommended"`
	Multi       bool `json:"multi"` // several choices may be picked
}

// TaskKind is what a task is.
type TaskKind string

const (
	TaskSubagent TaskKind = "subagent"
	TaskProcess  TaskKind = "process"
	TaskTurn     TaskKind = "turn"
)

// TaskState is where a task is.
type TaskState string

const (
	TaskRunning   TaskState = "running"
	TaskNeedsYou  TaskState = "needs_you"
	TaskDone      TaskState = "done"
	TaskFailed    TaskState = "failed"
	TaskCancelled TaskState = "cancelled"
)

// Task is a piece of background work: a delegated subagent, a background
// process, or a long turn.
type Task struct {
	ID      string `json:"id"`
	AgentID string `json:"agentId"`
	// SessionID is the Hermes session (chat) it belongs to; "" is the Bot Chat.
	SessionID string     `json:"sessionId,omitempty" ts:"string?"`
	Kind      TaskKind   `json:"kind"`
	State     TaskState  `json:"state"`
	Title     string     `json:"title"`
	Summary   string     `json:"summary"`
	Steps     []Step     `json:"steps,omitempty"`
	StartedAt time.Time  `json:"startedAt"`
	EndedAt   *time.Time `json:"endedAt,omitempty"`
	CanSteer  bool       `json:"canSteer"`
	CanStop   bool       `json:"canStop"`
	// MessageID is the agent message the task belongs to ("" if unknown).
	MessageID string `json:"messageId"`
}

// Status is the Data of an agent.status event: the agent's one-line status
// ("Thinking…", "Typing…", or "" when idle).
type Status struct {
	Status string `json:"status"`
	// SessionID is the Hermes session (chat) it belongs to; "" is the Bot Chat.
	SessionID string `json:"sessionId,omitempty" ts:"string?"`
}

// Event is one journaled event. Seq is assigned by the journal (0 before
// that) and is global and monotonic across agents.
type Event struct {
	Seq     int64           `json:"seq"`
	Type    EventType       `json:"type"`
	AgentID string          `json:"agentId"`
	Data    json.RawMessage `json:"data"`

	// entityID and value are set by the constructors below, so consumers of
	// events built in-process need not decode the JSON the process just
	// encoded. They are not serialised. Events read from JSON (the journal)
	// leave them unset and decode lazily; nothing is cached on such an event,
	// so copying an Event by value shares no mutable state.
	entityID string
	value    any
}

// newEvent marshals data once and keeps data itself as the decoded value, so
// Decode on an in-process event costs nothing. The cached value shares its
// slices, maps and pointers with the argument: producers must not mutate
// anything they passed to a constructor after emitting the event.
func newEvent(typ EventType, agentID string, data any) Event {
	b, err := json.Marshal(data)
	if err != nil {
		// Only plain structs of this package are marshaled here.
		panic(fmt.Sprintf("protocol: marshal %s: %v", typ, err))
	}
	return Event{Type: typ, AgentID: agentID, Data: b, entityID: entityOf(typ, agentID, data), value: data}
}

func entityOf(typ EventType, agentID string, data any) string {
	switch d := data.(type) {
	case Message:
		return chatEntity(d.SessionID, d.ID)
	case Prompt:
		return chatEntity(d.SessionID, d.ID)
	case Task:
		return chatEntity(d.SessionID, d.ID)
	case Status:
		return ChatKey(agentID, d.SessionID)
	}
	return agentID
}

// chatEntity is the journal's entity key of a chat's message, prompt or
// task: its id in the Bot Chat (sessionID ""), else sessionID + "\x00" + id,
// so the same id in two chats never supersedes across them.
func chatEntity(sessionID, id string) string {
	if sessionID == "" {
		return id
	}
	return sessionID + "\x00" + id
}

// AgentUpserted returns an agent.upserted event for a.
func AgentUpserted(a Agent) Event { return newEvent(TypeAgentUpserted, a.ID, a) }

// MessageUpserted returns a message.upserted event for m.
func MessageUpserted(m Message) Event { return newEvent(TypeMessageUpserted, m.AgentID, m) }

// AgentStatus returns an agent.status event for the agent's Bot Chat.
func AgentStatus(agentID, status string) Event {
	return ChatStatus(agentID, "", status)
}

// ChatStatus returns an agent.status event for a chat of the agent
// (sessionID "" is the Bot Chat).
func ChatStatus(agentID, sessionID, status string) Event {
	return newEvent(TypeAgentStatus, agentID, Status{Status: status, SessionID: sessionID})
}

// PromptUpserted returns a prompt.upserted event for p.
func PromptUpserted(p Prompt) Event { return newEvent(TypePromptUpserted, p.AgentID, p) }

// TaskUpserted returns a task.upserted event for t.
func TaskUpserted(t Task) Event { return newEvent(TypeTaskUpserted, t.AgentID, t) }

// Decode returns the event's Data as Agent, Message, Status, Prompt or Task.
// An event built in-process returns the value it was built from; one read from
// JSON parses Data.
func (e Event) Decode() (any, error) {
	if e.value != nil {
		return e.value, nil
	}
	var err error
	switch e.Type {
	case TypeAgentUpserted:
		var a Agent
		err = json.Unmarshal(e.Data, &a)
		return a, err
	case TypeMessageUpserted:
		var m Message
		err = json.Unmarshal(e.Data, &m)
		return m, err
	case TypeAgentStatus:
		var s Status
		err = json.Unmarshal(e.Data, &s)
		return s, err
	case TypePromptUpserted:
		var p Prompt
		err = json.Unmarshal(e.Data, &p)
		return p, err
	case TypeTaskUpserted:
		var t Task
		err = json.Unmarshal(e.Data, &t)
		return t, err
	}
	return nil, fmt.Errorf("protocol: unknown event type %q", e.Type)
}

// EntityID is the journal key of the entity an event upserts: the agent id
// for agent.upserted, the chat key (ChatKey) for agent.status, and for
// message.upserted, prompt.upserted and task.upserted the entity's own id in
// the Bot Chat, sessionId + "\x00" + id in any other chat. Later events with
// the same (Type, EntityID) supersede earlier ones.
func (e Event) EntityID() string {
	if e.value != nil {
		return e.entityID
	}
	switch e.Type {
	case TypeMessageUpserted, TypePromptUpserted, TypeTaskUpserted:
		var m struct {
			ID        string `json:"id"`
			SessionID string `json:"sessionId"`
		}
		if json.Unmarshal(e.Data, &m) == nil {
			return chatEntity(m.SessionID, m.ID)
		}
		return ""
	case TypeAgentStatus:
		return ChatKey(e.AgentID, e.SessionID())
	}
	return e.AgentID
}

// SessionID is the chat an event belongs to: the sessionId of its message,
// prompt, task or status, "" for the Bot Chat and for agent.upserted.
func (e Event) SessionID() string {
	switch v := e.value.(type) {
	case Message:
		return v.SessionID
	case Prompt:
		return v.SessionID
	case Task:
		return v.SessionID
	case Status:
		return v.SessionID
	case Agent:
		return ""
	}
	if e.Type == TypeAgentUpserted {
		return ""
	}
	var d struct {
		SessionID string `json:"sessionId"`
	}
	if json.Unmarshal(e.Data, &d) != nil {
		return ""
	}
	return d.SessionID
}

// Live is a streaming text delta for a message. It is sent to connected
// clients only, never journaled. Offset is the length of the message text
// before Delta, in UTF-16 code units (JavaScript string length).
type Live struct {
	AgentID   string `json:"agentId"`
	MessageID string `json:"messageId"`
	// SessionID is the Hermes session (chat) it belongs to; "" is the Bot Chat.
	SessionID string `json:"sessionId,omitempty" ts:"string?"`
	Offset    int    `json:"offset"`
	Delta     string `json:"delta"`
}

// Snapshot is the latest state of every entity, with at most the last 200
// messages per agent, the open prompts, and the running tasks plus those that
// ended within the last 24 hours. Sent instead of events when a client's
// cursor is older than the compacted journal.
type Snapshot struct {
	Cursor   int64     `json:"cursor"`
	Agents   []Agent   `json:"agents"`
	Messages []Message `json:"messages"`
	Prompts  []Prompt  `json:"prompts"`
	Tasks    []Task    `json:"tasks"`
}

// ---- Frames ----------------------------------------------------------------
//
// Every frame is a JSON object tagged by "t". The Go structs carry no tag
// field: MarshalJSON writes it, DecodeClientFrame reads it (both through
// frameTable).

// Client → server frames.
type (
	HelloFrame struct {
		Cursor int64 `json:"cursor"`
		// Features are what the client understands beyond the base protocol
		// (FeatureChats). Absent from older clients.
		Features []string `json:"features,omitempty"`
	}
	// ViewFrame says which chat of an agent the client has in front: the
	// server keeps that chat's session open while it is viewed. An empty
	// SessionID is the Bot Chat.
	ViewFrame struct {
		AgentID   string `json:"agentId"`
		SessionID string `json:"sessionId,omitempty"`
	}
	SendFrame struct {
		ClientID  string `json:"clientId"`
		AgentID   string `json:"agentId"`
		SessionID string `json:"sessionId,omitempty"`
		Text      string `json:"text"`
	}
	// AnswerFrame answers a prompt: Choice for an approval (once|always|deny),
	// Answers (one per question, in order) for a question prompt.
	AnswerFrame struct {
		ClientID  string           `json:"clientId"`
		PromptID  string           `json:"promptId"`
		AgentID   string           `json:"agentId"`
		SessionID string           `json:"sessionId,omitempty"`
		Choice    ApprovalChoice   `json:"choice,omitempty"`
		Answers   []QuestionAnswer `json:"answers,omitempty"`
	}
	// TaskActionFrame stops a task or steers it with new instructions (Text).
	TaskActionFrame struct {
		ClientID  string     `json:"clientId"`
		TaskID    string     `json:"taskId"`
		AgentID   string     `json:"agentId"`
		SessionID string     `json:"sessionId,omitempty"`
		Action    TaskAction `json:"action"`
		Text      string     `json:"text,omitempty"`
	}
	// QueueActionFrame steers or cancels a waiting message (MessageID, a
	// user message in StateQueued).
	QueueActionFrame struct {
		ClientID  string      `json:"clientId"`
		AgentID   string      `json:"agentId"`
		SessionID string      `json:"sessionId,omitempty"`
		MessageID string      `json:"messageId"`
		Action    QueueAction `json:"action"`
	}
	// PingFrame asks for a PongFrame: a client checks that its socket is
	// still alive (a suspended phone tab can keep a dead one).
	PingFrame struct{}
	// VisibilityFrame says whether the client's page is visible (in the
	// foreground). Clients send it after every hello and on every visibility
	// change; a session counts as foreground from a visible frame until a
	// hidden one or the end of its socket.
	VisibilityFrame struct {
		Visible bool `json:"visible"`
	}
)

// FeatureChats is the hello feature of a client that speaks about several
// chats per agent (sessionId, view, chatClosed).
const FeatureChats = "chats"

// ChatClosedReason is why the server closed a chat.
type ChatClosedReason string

const (
	ChatUnreachable ChatClosedReason = "unreachable" // Hermes could not keep or reopen it
	ChatArchived    ChatClosedReason = "archived"    // it was archived
	ChatLimit       ChatClosedReason = "limit"       // too many chats were open; this one was dropped
)

// ChatKey is the key of a chat: the agent id for the Bot Chat (sessionID
// ""), else agentID + "/" + sessionID.
func ChatKey(agentID, sessionID string) string {
	if sessionID == "" {
		return agentID
	}
	return agentID + "/" + sessionID
}

// SessionSummary is one chat of an agent in the sessions list.
//
// protogen:root
type SessionSummary struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	// Preview is a short line of the chat: Hermes's preview, else the last reply.
	Preview string `json:"preview"`
	// Source is where the chat started (e.g. "desktop", "telegram").
	Source       string    `json:"source"`
	LastActiveAt time.Time `json:"lastActiveAt"`
	Messages     int       `json:"messages"`
	Running      bool      `json:"running"`
	// Home: it is the agent's Bot Chat.
	Home bool `json:"home"`
	// Open: the server holds it open now.
	Open bool `json:"open"`
	// ReadOnly: a messaging-lane chat (the server's verdict; the client never
	// guesses from Source). It has no composer and refuses sends.
	ReadOnly bool `json:"readOnly"`
}

// SessionPage is one page of an agent's sessions list; Next is the cursor of
// the following page, nil on the last.
//
// protogen:root
type SessionPage struct {
	Sessions []SessionSummary `json:"sessions"`
	Next     *string          `json:"next,omitempty"`
}

// QuestionAnswer is the answer to one question: the picked choices, free
// text ("Other"), or skipped.
type QuestionAnswer struct {
	QuestionID string   `json:"questionId"`
	Choices    []string `json:"choices,omitempty"`
	Other      string   `json:"other,omitempty"`
	Skipped    bool     `json:"skipped,omitempty"`
}

// TaskAction is what a task frame does to its task.
type TaskAction string

const (
	TaskActionStop  TaskAction = "stop"
	TaskActionSteer TaskAction = "steer"
)

// QueueAction is what a queueAction frame does to its waiting message.
type QueueAction string

const (
	QueueActionSteer  QueueAction = "steer"  // hand the message to the running reply now
	QueueActionCancel QueueAction = "cancel" // remove it from the queue
)

// Server → client frames.
type (
	EventsFrame struct {
		Events []Event `json:"events"`
		Cursor int64   `json:"cursor"`
	}
	SnapshotFrame struct{ Snapshot }
	LiveFrame     struct{ Live }
	// AckFrame acknowledges a send (MessageID set), an answer or a queue
	// action (Result set, MessageID ""); task actions are acked with neither.
	AckFrame struct {
		ClientID  string `json:"clientId"`
		MessageID string `json:"messageId"`
		// Result is an AnswerResult for an answer, a QueueResult for a queue
		// action.
		Result string `json:"result,omitempty" ts:"AnswerResult|QueueResult"`
	}
	ErrorFrame struct {
		ClientID string `json:"clientId,omitempty"`
		Message  string `json:"message"` // friendly copy, never raw Hermes errors
	}
	// PongFrame answers a PingFrame.
	PongFrame struct{}
	// SessionsChangedFrame says an agent's list of chats changed; the client
	// refetches it if it shows it. Throttled by the server.
	SessionsChangedFrame struct {
		AgentID string `json:"agentId"`
	}
	// ChatClosedFrame says the server closed an open chat (see Reason).
	ChatClosedFrame struct {
		AgentID   string           `json:"agentId"`
		SessionID string           `json:"sessionId"`
		Reason    ChatClosedReason `json:"reason"`
	}
)

// frameDef is one row of the frame table: a frame's "t" tag, which side
// sends it, and how to decode it.
type frameDef struct {
	tag        string
	fromClient bool
	decode     func([]byte) (any, error)
}

// frameTable is the one list of frames. MarshalJSON finds a frame's tag in
// it (by Go type), and the Decode functions find a decoder by tag.
var frameTable = map[reflect.Type]frameDef{
	reflect.TypeFor[HelloFrame]():       {"hello", true, decodeAs[HelloFrame]},
	reflect.TypeFor[SendFrame]():        {"send", true, decodeAs[SendFrame]},
	reflect.TypeFor[AnswerFrame]():      {"answer", true, decodeAs[AnswerFrame]},
	reflect.TypeFor[TaskActionFrame]():  {"task", true, decodeAs[TaskActionFrame]},
	reflect.TypeFor[QueueActionFrame](): {"queueAction", true, decodeAs[QueueActionFrame]},
	reflect.TypeFor[PingFrame]():        {"ping", true, decodeAs[PingFrame]},
	reflect.TypeFor[VisibilityFrame]():  {"visibility", true, decodeAs[VisibilityFrame]},
	reflect.TypeFor[ViewFrame]():        {"view", true, decodeAs[ViewFrame]},
	reflect.TypeFor[EventsFrame]():      {"events", false, decodeAs[EventsFrame]},
	reflect.TypeFor[SnapshotFrame](): {"snapshot", false, func(b []byte) (any, error) {
		s, err := decodeInto[Snapshot](b)
		return SnapshotFrame{s}, err
	}},
	reflect.TypeFor[LiveFrame](): {"live", false, func(b []byte) (any, error) {
		l, err := decodeInto[Live](b)
		return LiveFrame{l}, err
	}},
	reflect.TypeFor[AckFrame]():             {"ack", false, decodeAs[AckFrame]},
	reflect.TypeFor[ErrorFrame]():           {"error", false, decodeAs[ErrorFrame]},
	reflect.TypeFor[PongFrame]():            {"pong", false, decodeAs[PongFrame]},
	reflect.TypeFor[SessionsChangedFrame](): {"sessionsChanged", false, decodeAs[SessionsChangedFrame]},
	reflect.TypeFor[ChatClosedFrame]():      {"chatClosed", false, decodeAs[ChatClosedFrame]},
}

// decodeFrame decodes b as the frame its "t" tag names, from the client
// (fromClient) or the server.
func decodeFrame(b []byte, fromClient bool) (any, error) {
	t, err := frameTag(b)
	if err != nil {
		return nil, err
	}
	for _, d := range frameTable {
		if d.tag == t && d.fromClient == fromClient {
			return d.decode(b)
		}
	}
	side := "server"
	if fromClient {
		side = "client"
	}
	return nil, fmt.Errorf("protocol: unknown %s frame %q", side, t)
}

// tagFor is the "t" tag of frame type F.
func tagFor[F any]() string { return frameTable[reflect.TypeFor[F]()].tag }

func tagged(t string, v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	if len(b) < 2 || b[0] != '{' {
		return nil, fmt.Errorf("protocol: frame %q is not an object", t)
	}
	out := make([]byte, 0, len(b)+len(t)+8)
	out = append(out, `{"t":`...)
	out = append(out, fmt.Sprintf("%q", t)...)
	if len(b) > 2 {
		out = append(out, ',')
	}
	return append(out, b[1:]...), nil
}

func (f HelloFrame) MarshalJSON() ([]byte, error) {
	type plain HelloFrame
	return tagged(tagFor[HelloFrame](), plain(f))
}

func (f SendFrame) MarshalJSON() ([]byte, error) {
	type plain SendFrame
	return tagged(tagFor[SendFrame](), plain(f))
}

func (f AnswerFrame) MarshalJSON() ([]byte, error) {
	type plain AnswerFrame
	return tagged(tagFor[AnswerFrame](), plain(f))
}

func (f TaskActionFrame) MarshalJSON() ([]byte, error) {
	type plain TaskActionFrame
	return tagged(tagFor[TaskActionFrame](), plain(f))
}

func (f QueueActionFrame) MarshalJSON() ([]byte, error) {
	type plain QueueActionFrame
	return tagged(tagFor[QueueActionFrame](), plain(f))
}

func (f PingFrame) MarshalJSON() ([]byte, error) {
	type plain PingFrame
	return tagged(tagFor[PingFrame](), plain(f))
}

func (f VisibilityFrame) MarshalJSON() ([]byte, error) {
	type plain VisibilityFrame
	return tagged(tagFor[VisibilityFrame](), plain(f))
}

func (f ViewFrame) MarshalJSON() ([]byte, error) {
	type plain ViewFrame
	return tagged(tagFor[ViewFrame](), plain(f))
}

func (f SessionsChangedFrame) MarshalJSON() ([]byte, error) {
	type plain SessionsChangedFrame
	return tagged(tagFor[SessionsChangedFrame](), plain(f))
}

func (f ChatClosedFrame) MarshalJSON() ([]byte, error) {
	type plain ChatClosedFrame
	return tagged(tagFor[ChatClosedFrame](), plain(f))
}

func (f PongFrame) MarshalJSON() ([]byte, error) {
	type plain PongFrame
	return tagged(tagFor[PongFrame](), plain(f))
}

func (f EventsFrame) MarshalJSON() ([]byte, error) {
	type plain EventsFrame
	if f.Events == nil {
		f.Events = []Event{}
	}
	return tagged(tagFor[EventsFrame](), plain(f))
}

func (f SnapshotFrame) MarshalJSON() ([]byte, error) {
	s := f.Snapshot
	if s.Agents == nil {
		s.Agents = []Agent{}
	}
	if s.Messages == nil {
		s.Messages = []Message{}
	}
	if s.Prompts == nil {
		s.Prompts = []Prompt{}
	}
	if s.Tasks == nil {
		s.Tasks = []Task{}
	}
	return tagged(tagFor[SnapshotFrame](), s)
}

func (f LiveFrame) MarshalJSON() ([]byte, error) { return tagged(tagFor[LiveFrame](), f.Live) }

func (f AckFrame) MarshalJSON() ([]byte, error) {
	type plain AckFrame
	return tagged(tagFor[AckFrame](), plain(f))
}

func (f ErrorFrame) MarshalJSON() ([]byte, error) {
	type plain ErrorFrame
	return tagged(tagFor[ErrorFrame](), plain(f))
}

func frameTag(b []byte) (string, error) {
	var head struct {
		T string `json:"t"`
	}
	if err := json.Unmarshal(b, &head); err != nil {
		return "", fmt.Errorf("protocol: bad frame: %w", err)
	}
	if head.T == "" {
		return "", errors.New(`protocol: frame without "t"`)
	}
	return head.T, nil
}

func decodeInto[T any](b []byte) (T, error) {
	var v T
	err := json.Unmarshal(b, &v)
	return v, err
}

// decodeAs is decodeInto with the result as any.
func decodeAs[T any](b []byte) (any, error) { return decodeInto[T](b) }

// DecodeClientFrame decodes a client → server frame into HelloFrame,
// SendFrame, AnswerFrame, TaskActionFrame, QueueActionFrame, PingFrame,
// VisibilityFrame or ViewFrame.
// A frame that decodes but breaks its rules (Validate) is returned only in
// the error, an *InvalidFrameError.
func DecodeClientFrame(b []byte) (ClientFrame, error) {
	v, err := decodeFrame(b, true)
	if err != nil {
		return nil, err
	}
	f, ok := v.(ClientFrame)
	if !ok {
		return nil, fmt.Errorf("protocol: %T is not a client frame", v)
	}
	if err := f.Validate(); err != nil {
		return nil, &InvalidFrameError{Frame: f, Err: err}
	}
	return f, nil
}
