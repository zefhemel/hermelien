package hermes

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// miniGateway is a tiny hermes-gateway-v1 lookalike: it sends gateway.ready,
// answers "echo" with its params, "boom" with an error, and on "notify" emits
// an event notification, a server request and a second notification before
// replying.
func miniGateway(t *testing.T, gotOrigin *string, gotReply chan<- json.RawMessage) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if gotOrigin != nil {
			*gotOrigin = r.Header.Get("Origin")
		}
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"hermes-gateway-v1"}})
		if err != nil {
			return
		}
		defer c.CloseNow()
		ctx := r.Context()
		write := func(v any) {
			b, _ := json.Marshal(v)
			_ = c.Write(ctx, websocket.MessageText, b)
		}
		write(map[string]any{"jsonrpc": "2.0", "method": "event", "params": map[string]any{"type": "gateway.ready", "payload": map[string]any{"replay_epoch": "e1"}}})
		for {
			_, data, err := c.Read(ctx)
			if err != nil {
				return
			}
			var req struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
				Result json.RawMessage `json:"result"`
			}
			_ = json.Unmarshal(data, &req)
			switch {
			case req.Method == "" && req.Result != nil:
				gotReply <- req.Result
			case req.Method == "echo":
				write(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": req.Params})
			case req.Method == "quit":
				return // drop the connection without answering
			case req.Method == "boom":
				write(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": 4022, "message": "nope"}})
			case req.Method == "refuse":
				write(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": 4090, "message": "already running", "data": map[string]any{"reason": "admission_started", "revision": 7}}})
			case req.Method == "notify":
				write(map[string]any{"jsonrpc": "2.0", "method": "event", "params": map[string]any{"type": "message.delta", "session_id": "s1", "seq": 7, "payload": map[string]any{"text": "hi"}}})
				write(map[string]any{"jsonrpc": "2.0", "id": "srv-1", "method": "approval", "params": map[string]any{"session_id": "s1"}})
				write(map[string]any{"jsonrpc": "2.0", "method": "event", "params": map[string]any{"type": "request.cancel", "session_id": "s1", "seq": 8, "payload": map[string]any{"id": "srv-1"}}})
				write(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"ok": true}})
			}
		}
	}))
}

func wsURL(s *httptest.Server) string { return "ws" + strings.TrimPrefix(s.URL, "http") }

func TestConnCallNotifyServerRequest(t *testing.T) {
	var origin string
	replies := make(chan json.RawMessage, 1)
	srv := miniGateway(t, &origin, replies)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var recorded []string
	c, err := Dial(ctx, AttachResult{URL: wsURL(srv), Protocol: "hermes-gateway-v1", Protocols: []string{"hermes-gateway-v1", "hermes-gateway-ticket.t"}},
		WithRecorder(func(dir string, raw json.RawMessage) { recorded = append(recorded, dir) }))
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer c.Close()
	if origin != "" {
		t.Fatalf("expected no Origin header, got %q", origin)
	}

	ready := <-c.Inbound()
	var rp sessionEvent
	_ = json.Unmarshal(ready.Params, &rp)
	if ready.Method != "event" || rp.Type != "gateway.ready" || ready.IsRequest() {
		t.Fatalf("first frame = %+v", ready)
	}

	var out map[string]string
	if err := c.Call(ctx, "echo", map[string]string{"a": "b"}, &out); err != nil || out["a"] != "b" {
		t.Fatalf("echo: %v %v", out, err)
	}

	err = c.Call(ctx, "boom", nil, nil)
	var rerr *RPCError
	if !errors.As(err, &rerr) || rerr.Code != 4022 || rerr.Message != "nope" || rerr.Reason != "" || rerr.Data != nil {
		t.Fatalf("boom err = %v", err)
	}

	// A refusal's data.reason is decoded with the error, and its whole data
	// is kept.
	err = c.Call(ctx, "refuse", nil, nil)
	if !errors.As(err, &rerr) || rerr.Code != 4090 || rerr.Reason != "admission_started" {
		t.Fatalf("refuse err = %#v", err)
	}
	if got := string(rerr.Data); got != `{"reason":"admission_started","revision":7}` {
		t.Errorf("refuse data = %s", got)
	}
	if !rerr.HasReason("not_found", "admission_started") || rerr.HasReason("not_found") || rerr.HasReason() {
		t.Errorf("HasReason does not match reason %q", rerr.Reason)
	}
	if (*RPCError)(nil).HasReason("admission_started") {
		t.Error("a nil RPCError has a reason")
	}

	if err := c.Call(ctx, "notify", nil, nil); err != nil {
		t.Fatalf("notify: %v", err)
	}
	// Notifications and server requests arrive on one channel, in order.
	n := <-c.Inbound()
	var np sessionEvent
	_ = json.Unmarshal(n.Params, &np)
	if n.IsRequest() || np.Type != "message.delta" || np.SessionID != "s1" || np.Seq != 7 || !strings.Contains(string(np.Payload), "hi") {
		t.Fatalf("notification = %+v", n)
	}
	sr := <-c.Inbound()
	if !sr.IsRequest() || sr.Method != "approval" || string(sr.ID) != `"srv-1"` {
		t.Fatalf("server request = %+v", sr)
	}
	cn := <-c.Inbound()
	_ = json.Unmarshal(cn.Params, &np)
	if cn.IsRequest() || np.Type != "request.cancel" {
		t.Fatalf("frame after the server request = %+v, want its request.cancel", cn)
	}
	if err := c.Reply(sr.ID, map[string]string{"choice": "deny"}); err != nil {
		t.Fatalf("Reply: %v", err)
	}
	select {
	case r := <-replies:
		if !strings.Contains(string(r), "deny") {
			t.Fatalf("reply = %s", r)
		}
	case <-ctx.Done():
		t.Fatal("server never got the reply")
	}
	if len(recorded) == 0 || recorded[0] != "in" {
		t.Fatalf("recorder saw %v", recorded)
	}
}

func TestConnRejectsWrongSubprotocol(t *testing.T) {
	srv := miniGateway(t, nil, nil)
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := Dial(ctx, AttachResult{URL: wsURL(srv), Protocol: "hermes-gateway-v2", Protocols: []string{"hermes-gateway-v1"}})
	if err == nil {
		t.Fatal("expected error when selected subprotocol differs")
	}
}

func TestConnCallFailsWhenClosed(t *testing.T) {
	srv := miniGateway(t, nil, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := Dial(ctx, AttachResult{URL: wsURL(srv), Protocol: "hermes-gateway-v1", Protocols: []string{"hermes-gateway-v1"}})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	if err := c.Call(ctx, "quit", nil, nil); !errors.Is(err, ErrClosed) {
		t.Fatalf("in-flight call on dropped conn: got %v, want ErrClosed", err)
	}
	<-c.Done()
	if err := c.Call(ctx, "echo", nil, nil); !errors.Is(err, ErrClosed) {
		t.Fatalf("call after close: got %v, want ErrClosed", err)
	}
	// Inbound is closed after the reader exits.
	for range c.Inbound() {
	}
}

func TestRPCErrorLegacyCode(t *testing.T) {
	cases := []struct {
		e    *RPCError
		want bool
	}{
		{nil, false},
		{&RPCError{Code: 4001}, true},
		{&RPCError{Code: 4001, Reason: "not_found"}, false},
		{&RPCError{Code: 4044}, false},
	}
	for _, tc := range cases {
		if got := tc.e.legacyCode(4001); got != tc.want {
			t.Errorf("%+v.legacyCode(4001) = %v, want %v", tc.e, got, tc.want)
		}
	}
	if !(&RPCError{Code: 4044}).legacyCode(4044) {
		t.Error("RPCError{Code: 4044}.legacyCode(4044) = false, want true")
	}
	if (&RPCError{Code: 4044, Reason: "process_not_found"}).legacyCode(4044) {
		t.Error("a refusal with a reason is not a legacy code")
	}
}
