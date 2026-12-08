// Package jsonrpc holds the JSON-RPC 2.0 framing shared by the Hermes
// client (internal/hermes) and the fake gateway (internal/hermes/fakegw).
package jsonrpc

import "encoding/json"

// Envelope is any JSON-RPC frame as read: a request or notification
// (Method set), or a response (ID set, Method empty, Result or Error set).
type Envelope struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

// HasID reports whether the frame carries an id (a request expecting an
// answer, or a response); a null id is none.
func (e Envelope) HasID() bool { return len(e.ID) > 0 && string(e.ID) != "null" }

// IsResponse reports whether the frame answers a request.
func (e Envelope) IsResponse() bool { return e.Method == "" && e.HasID() }

// IDKey normalizes a JSON id (number or string) to a comparable key: a
// number's decimal text, a string's contents, otherwise the raw JSON.
func IDKey(id json.RawMessage) string {
	var n json.Number
	if err := json.Unmarshal(id, &n); err == nil {
		return n.String()
	}
	var s string
	if err := json.Unmarshal(id, &s); err == nil {
		return s
	}
	return string(id)
}

// WithID returns frame with its "id" replaced by id (null when empty); a
// frame that is not a JSON object is returned unchanged.
func WithID(frame, id json.RawMessage) []byte {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(frame, &m); err != nil {
		return frame
	}
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	m["id"] = id
	b, err := json.Marshal(m)
	if err != nil {
		return frame
	}
	return b
}
