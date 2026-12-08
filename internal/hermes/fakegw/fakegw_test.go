package fakegw

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"hermelien/internal/hermes"

	"hermelien/internal/rectest"
)

const (
	chatRec   = "../testdata/recordings/chat.jsonl"
	replayRec = "../testdata/recordings/replay.jsonl"
)

// recordedCalls returns the (method, params) of every client request in one
// connection of a recording, in order: what the probe sent.
func recordedCalls(t *testing.T, path string, conn int) []struct {
	Method string
	Params json.RawMessage
} {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []struct {
		Method string
		Params json.RawMessage
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 64<<20)
	for sc.Scan() {
		var l struct {
			Dir   string `json:"dir"`
			Conn  int    `json:"conn"`
			Frame struct {
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			} `json:"frame"`
		}
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			t.Fatal(err)
		}
		if l.Dir == "out" && l.Conn == conn {
			out = append(out, struct {
				Method string
				Params json.RawMessage
			}{l.Frame.Method, l.Frame.Params})
		}
	}
	return out
}

func dial(t *testing.T, ctx context.Context, s *Server) *hermes.Conn {
	t.Helper()
	c, err := hermes.Dial(ctx, s.AttachResult())
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// collectUntil reads notifications until one has the given event type.
func collectUntil(t *testing.T, ctx context.Context, c *hermes.Conn, typ string) []hermes.Frame {
	t.Helper()
	var got []hermes.Frame
	for {
		select {
		case f, ok := <-c.Notifications():
			if !ok {
				t.Fatalf("notifications closed before %s; got %d frames", typ, len(got))
			}
			got = append(got, f)
			if f.Type == typ {
				return got
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %s; got %d frames", typ, len(got))
		}
	}
}

func TestFakeReplaysChat(t *testing.T) {
	s := New(rectest.Path(t, chatRec))
	defer s.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c := dial(t, ctx, s)

	ready := <-c.Notifications()
	if ready.Type != "gateway.ready" {
		t.Fatalf("first notification = %q, want gateway.ready", ready.Type)
	}

	calls := recordedCalls(t, rectest.Path(t, chatRec), 1)
	if len(calls) != 4 {
		t.Fatalf("chat.jsonl has %d requests, want 4", len(calls))
	}
	var submit struct {
		AdmissionID string `json:"admission_id"`
		Status      string `json:"status"`
	}
	for _, call := range calls {
		var out any
		if call.Method == "prompt.submit" {
			out = &submit
		}
		if err := c.Call(ctx, call.Method, call.Params, out); err != nil {
			t.Fatalf("%s: %v", call.Method, err)
		}
	}
	if submit.AdmissionID == "" || submit.Status != "queued" {
		t.Fatalf("prompt.submit result = %+v", submit)
	}

	frames := collectUntil(t, ctx, c, "message.complete")
	var deltas int
	for _, f := range frames {
		if f.Type == "message.delta" {
			deltas++
		}
	}
	if deltas == 0 {
		t.Error("no message.delta before message.complete")
	}
	var done struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(frames[len(frames)-1].Payload, &done); err != nil || !strings.Contains(done.Text, "pong") {
		t.Fatalf("message.complete text = %q (%v), want pong", done.Text, err)
	}

	reqs := s.Requests()
	if len(reqs) != 4 || reqs[3].Method != "prompt.submit" || !strings.Contains(string(reqs[3].Params), "pong") {
		t.Fatalf("Requests() = %+v", reqs)
	}
}

func TestFakeRewritesIDsAndAnswersPing(t *testing.T) {
	s := New(rectest.Path(t, chatRec))
	defer s.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c := dial(t, ctx, s)

	// An unrecorded ping shifts our ids off the recording's (1, 2, …).
	var pong struct {
		OK bool `json:"ok"`
	}
	if err := c.Call(ctx, "gateway.ping", nil, &pong); err != nil || !pong.OK {
		t.Fatalf("gateway.ping = %+v, %v", pong, err)
	}
	var list struct {
		Sessions []struct {
			Title string `json:"title"`
		} `json:"sessions"`
	}
	calls := recordedCalls(t, rectest.Path(t, chatRec), 1)
	if err := c.Call(ctx, calls[0].Method, calls[0].Params, nil); err != nil {
		t.Fatal(err)
	}
	if err := c.Call(ctx, calls[1].Method, calls[1].Params, &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Sessions) == 0 || list.Sessions[0].Title != "Bot Chat" {
		t.Fatalf("session.list = %+v", list)
	}
}

func TestFakeUnknownMethodIsAnError(t *testing.T) {
	s := New(rectest.Path(t, chatRec))
	defer s.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c := dial(t, ctx, s)
	err := c.Call(ctx, "no.such.method", nil, nil)
	var rerr *hermes.RPCError
	if !errors.As(err, &rerr) {
		t.Fatalf("err = %v, want RPCError", err)
	}
}

func TestFakeDropConnectionsAndReconnect(t *testing.T) {
	s := New(rectest.Path(t, replayRec))
	defer s.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	ar := s.AttachResult()
	c1, err := hermes.Dial(ctx, ar)
	if err != nil {
		t.Fatal(err)
	}
	defer c1.Close()
	firstInstance := ar.InstanceID

	// A ticket is single-use, like the real gateway's.
	if c, err := hermes.Dial(ctx, ar); err == nil {
		c.Close()
		t.Fatal("reusing an attach ticket should fail")
	}

	s.DropConnections()
	select {
	case <-c1.Done():
	case <-ctx.Done():
		t.Fatal("connection not dropped")
	}
	if got := s.AttachResult().InstanceID; got == firstInstance {
		t.Fatalf("instance id unchanged after restart: %q", got)
	}

	// The next connection follows the recording's second connection.
	c2 := dial(t, ctx, s)
	for _, call := range recordedCalls(t, rectest.Path(t, replayRec), 2) {
		if err := c2.Call(ctx, call.Method, call.Params, nil); err != nil {
			t.Fatalf("%s: %v", call.Method, err)
		}
	}
	frames := collectUntil(t, ctx, c2, "message.complete")
	var done struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(frames[len(frames)-1].Payload, &done)
	if !strings.Contains(done.Text, "replay") {
		t.Fatalf("conn 2 message.complete = %q", done.Text)
	}
	s.DropConnections()

	// The third connection replays session.events.since.
	c3 := dial(t, ctx, s)
	var since struct {
		Events []struct {
			Seq int64 `json:"seq"`
		} `json:"events"`
	}
	for _, call := range recordedCalls(t, rectest.Path(t, replayRec), 3) {
		var out any
		if call.Method == "session.events.since" {
			out = &since
		}
		if err := c3.Call(ctx, call.Method, call.Params, out); err != nil {
			t.Fatalf("%s: %v", call.Method, err)
		}
	}
	if len(since.Events) == 0 || since.Events[0].Seq != 40 {
		t.Fatalf("events.since = %+v", since)
	}
}

func TestFakeSpeedSpacesFrames(t *testing.T) {
	s := New(rectest.Path(t, chatRec))
	s.Speed = 0.05 // chat.jsonl spans ~5 s after the submit → ~250 ms
	defer s.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c := dial(t, ctx, s)
	for _, call := range recordedCalls(t, rectest.Path(t, chatRec), 1) {
		if err := c.Call(ctx, call.Method, call.Params, nil); err != nil {
			t.Fatal(err)
		}
	}
	start := time.Now()
	collectUntil(t, ctx, c, "message.complete")
	if el := time.Since(start); el < 150*time.Millisecond {
		t.Fatalf("stream took %v, want it spaced by Speed", el)
	}
}
