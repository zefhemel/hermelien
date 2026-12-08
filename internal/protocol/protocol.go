// Package protocol defines the Hermelien wire types spoken between the Go
// server and the PWA. It is the source of truth; web/src/protocol.ts mirrors
// it field for field, and testdata/fixtures.json holds canonical examples that
// both sides test against. Every JSON tag is camelCase. Nothing here knows
// about Hermes.
package protocol

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Message roles.
const (
	RoleUser  = "user"
	RoleAgent = "agent"
)

// Message states. The client additionally has "sending" for optimistic
// messages that were not acked yet; the server never sends it.
const (
	StateStreaming = "streaming"
	StateComplete  = "complete"
	StateFailed    = "failed"
)

// Journaled event types.
const (
	TypeAgentUpserted   = "agent.upserted"   // Data: Agent
	TypeMessageUpserted = "message.upserted" // Data: Message
	TypeAgentStatus     = "agent.status"     // Data: Status
)

// Agent is one Hermes agent (profile) as the app shows it.
type Agent struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Title string `json:"title"`
	// Avatar is the URL of the agent's picture, or "" to draw its face.
	Avatar string `json:"avatar"`
	// Color is the agent's tint (a CSS color: #hex, rgb() or hsl()), or "".
	Color string `json:"color"`
	// Shape is the face's shape (e.g. "squircle", "cloud"), or "" for the default.
	Shape  string `json:"shape"`
	Status string `json:"status"`
	Unread int    `json:"unread"`
}

// Message is one chat bubble.
type Message struct {
	ID      string `json:"id"`
	AgentID string `json:"agentId"`
	// ClientID is the client-generated idempotency key of a user message
	// (empty for agent messages and for user messages sent elsewhere).
	ClientID  string    `json:"clientId,omitempty"`
	Role      string    `json:"role"`  // RoleUser | RoleAgent
	Text      string    `json:"text"`  // markdown
	State     string    `json:"state"` // StateStreaming | StateComplete | StateFailed
	CreatedAt time.Time `json:"createdAt"`
	// Activity is what the agent did while working on this reply (tool
	// calls), in order. Agent messages only; absent when it did nothing.
	Activity []Step `json:"activity,omitempty"`
}

// Step states.
const (
	StepRunning = "running"
	StepDone    = "done"
	StepFailed  = "failed"
)

// Step is one thing an agent did while working on a reply: a tool call.
type Step struct {
	ID   string `json:"id"`
	Tool string `json:"tool"` // the agent's tool name, e.g. "terminal"
	// Detail is a short description of the call from the agent (e.g. the
	// command run); may be empty.
	Detail     string `json:"detail,omitempty"`
	State      string `json:"state"` // StepRunning | StepDone | StepFailed
	DurationMs int64  `json:"durationMs,omitempty"`
}

// Status is the Data of an agent.status event: the agent's one-line status
// ("Thinking…", "Typing…", or "" when idle).
type Status struct {
	Status string `json:"status"`
}

// Event is one journaled event. Seq is assigned by the journal (0 before
// that) and is global and monotonic across agents.
type Event struct {
	Seq     int64           `json:"seq"`
	Type    string          `json:"type"`
	AgentID string          `json:"agentId"`
	Data    json.RawMessage `json:"data"`
}

func newEvent(typ, agentID string, data any) Event {
	b, err := json.Marshal(data)
	if err != nil {
		// Only plain structs of this package are marshaled here.
		panic(fmt.Sprintf("protocol: marshal %s: %v", typ, err))
	}
	return Event{Type: typ, AgentID: agentID, Data: b}
}

// AgentUpserted returns an agent.upserted event for a.
func AgentUpserted(a Agent) Event { return newEvent(TypeAgentUpserted, a.ID, a) }

// MessageUpserted returns a message.upserted event for m.
func MessageUpserted(m Message) Event { return newEvent(TypeMessageUpserted, m.AgentID, m) }

// AgentStatus returns an agent.status event.
func AgentStatus(agentID, status string) Event {
	return newEvent(TypeAgentStatus, agentID, Status{Status: status})
}

// Decode returns the event's Data as Agent, Message or Status.
func (e Event) Decode() (any, error) {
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
	}
	return nil, fmt.Errorf("protocol: unknown event type %q", e.Type)
}

// EntityID is the id of the entity an event upserts: the agent id for
// agent.upserted and agent.status, the message id for message.upserted. Later
// events with the same (Type, EntityID) supersede earlier ones.
func (e Event) EntityID() string {
	if e.Type == TypeMessageUpserted {
		var m struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(e.Data, &m) == nil {
			return m.ID
		}
		return ""
	}
	return e.AgentID
}

// Live is a streaming text delta for a message. It is sent to connected
// clients only, never journaled. Offset is the length of the message text
// before Delta, in UTF-16 code units (JavaScript string length).
type Live struct {
	AgentID   string `json:"agentId"`
	MessageID string `json:"messageId"`
	Offset    int    `json:"offset"`
	Delta     string `json:"delta"`
}

// Snapshot is the latest state of every entity, with at most the last 200
// messages per agent. Sent instead of events when a client's cursor is older
// than the compacted journal.
type Snapshot struct {
	Cursor   int64     `json:"cursor"`
	Agents   []Agent   `json:"agents"`
	Messages []Message `json:"messages"`
}

// ---- Frames ----------------------------------------------------------------
//
// Every frame is a JSON object tagged by "t". The Go structs carry no tag
// field: MarshalJSON writes it, DecodeClientFrame/DecodeServerFrame read it.

// Client → server frames.
type (
	HelloFrame struct {
		Cursor int64 `json:"cursor"`
	}
	SendFrame struct {
		ClientID string `json:"clientId"`
		AgentID  string `json:"agentId"`
		Text     string `json:"text"`
	}
	HistoryFrame struct {
		AgentID string `json:"agentId"`
		Before  string `json:"before"`
		Limit   int    `json:"limit"`
	}
)

// Server → client frames.
type (
	EventsFrame struct {
		Events []Event `json:"events"`
		Cursor int64   `json:"cursor"`
	}
	SnapshotFrame struct{ Snapshot }
	LiveFrame     struct{ Live }
	AckFrame      struct {
		ClientID  string `json:"clientId"`
		MessageID string `json:"messageId"`
	}
	ErrorFrame struct {
		ClientID string `json:"clientId,omitempty"`
		Message  string `json:"message"` // friendly copy, never raw Hermes errors
	}
)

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
	return tagged("hello", plain(f))
}

func (f SendFrame) MarshalJSON() ([]byte, error) {
	type plain SendFrame
	return tagged("send", plain(f))
}

func (f HistoryFrame) MarshalJSON() ([]byte, error) {
	type plain HistoryFrame
	return tagged("history", plain(f))
}

func (f EventsFrame) MarshalJSON() ([]byte, error) {
	type plain EventsFrame
	if f.Events == nil {
		f.Events = []Event{}
	}
	return tagged("events", plain(f))
}

func (f SnapshotFrame) MarshalJSON() ([]byte, error) {
	s := f.Snapshot
	if s.Agents == nil {
		s.Agents = []Agent{}
	}
	if s.Messages == nil {
		s.Messages = []Message{}
	}
	return tagged("snapshot", s)
}

func (f LiveFrame) MarshalJSON() ([]byte, error) { return tagged("live", f.Live) }

func (f AckFrame) MarshalJSON() ([]byte, error) {
	type plain AckFrame
	return tagged("ack", plain(f))
}

func (f ErrorFrame) MarshalJSON() ([]byte, error) {
	type plain ErrorFrame
	return tagged("error", plain(f))
}

// FrameType returns the "t" tag of a frame value ("" if v is not a frame).
func FrameType(v any) string {
	switch v.(type) {
	case HelloFrame:
		return "hello"
	case SendFrame:
		return "send"
	case HistoryFrame:
		return "history"
	case EventsFrame:
		return "events"
	case SnapshotFrame:
		return "snapshot"
	case LiveFrame:
		return "live"
	case AckFrame:
		return "ack"
	case ErrorFrame:
		return "error"
	}
	return ""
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

// DecodeClientFrame decodes a client → server frame into HelloFrame,
// SendFrame or HistoryFrame.
func DecodeClientFrame(b []byte) (any, error) {
	t, err := frameTag(b)
	if err != nil {
		return nil, err
	}
	switch t {
	case "hello":
		return decodeInto[HelloFrame](b)
	case "send":
		return decodeInto[SendFrame](b)
	case "history":
		return decodeInto[HistoryFrame](b)
	}
	return nil, fmt.Errorf("protocol: unknown client frame %q", t)
}

// DecodeServerFrame decodes a server → client frame into EventsFrame,
// SnapshotFrame, LiveFrame, AckFrame or ErrorFrame.
func DecodeServerFrame(b []byte) (any, error) {
	t, err := frameTag(b)
	if err != nil {
		return nil, err
	}
	switch t {
	case "events":
		return decodeInto[EventsFrame](b)
	case "snapshot":
		s, err := decodeInto[Snapshot](b)
		return SnapshotFrame{s}, err
	case "live":
		l, err := decodeInto[Live](b)
		return LiveFrame{l}, err
	case "ack":
		return decodeInto[AckFrame](b)
	case "error":
		return decodeInto[ErrorFrame](b)
	}
	return nil, fmt.Errorf("protocol: unknown server frame %q", t)
}
