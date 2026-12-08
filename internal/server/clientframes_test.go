package server

import (
	"encoding/json"
	"testing"

	"hermelien/internal/protocol"
)

// Malformed client frames are refused when they are decoded (Validate), with
// the error copy of their kind, before any agent, claim or Hermes call: even
// for a prompt that is no longer open (which a well-formed answer would get
// "already_resolved" for).
func TestInvalidClientFramesGetAnErrorFrame(t *testing.T) {
	fa := newFakeAgent()
	e := newActionEnv(t, fa, Config{}, nil)
	c := e.synced()
	for _, tc := range []struct {
		id, raw, want string
	}{
		{"v1", `{"t":"answer","clientId":"v1","promptId":"p:nope","agentId":"default","choice":"once","answers":[{"questionId":"q"}]}`, errCopyBadAnswer},
		{"v2", `{"t":"answer","clientId":"v2","promptId":"p:nope","agentId":"default"}`, errCopyBadAnswer},
		{"v3", `{"t":"answer","clientId":"v3","promptId":"p:nope","agentId":"nobody","choice":"session"}`, errCopyBadAnswer},
		{"v4", `{"t":"task","clientId":"v4","taskId":"t:x","agentId":"default","action":"steer"}`, errCopyBadTask},
		{"v5", `{"t":"task","clientId":"v5","taskId":"t:x","agentId":"default","action":"pause"}`, errCopyBadTask},
		{"v6", `{"t":"queueAction","clientId":"v6","agentId":"default","messageId":"u:x","action":"stop"}`, errCopyBadTask},
		{"v7", `{"t":"queueAction","clientId":"v7","agentId":"default","action":"cancel"}`, errCopyBadTask},
		{"v8", `{"t":"send","clientId":"v8","agentId":"default","text":" "}`, errCopyBadSend},
	} {
		c.send(json.RawMessage(tc.raw))
		if x := c.errorFrame(tc.id); x.Message != tc.want {
			t.Errorf("%s: error %+v, want %q", tc.id, x, tc.want)
		}
	}
	if n := len(fa.answerCalls()) + len(fa.actionCalls()); n != 0 {
		t.Errorf("hermes was called %d times", n)
	}
	// A frame of no known kind has no client to answer: it is dropped, and
	// the socket keeps working.
	c.send(json.RawMessage(`{"t":"history","agentId":"default","before":"","limit":50}`))
	c.send(protocol.PingFrame{})
	c.until(func(f any) bool { _, ok := f.(protocol.PongFrame); return ok })
}
