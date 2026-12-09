package protocol_test

import (
	"errors"
	"strings"
	"testing"

	"hermelien/internal/protocol"
)

// Every client frame the server must refuse: decoding fails with an
// *InvalidFrameError that still carries the frame (so the server can answer
// its clientId).
func TestDecodeClientFrameRejectsInvalidFrames(t *testing.T) {
	long := strings.Repeat("x", protocol.MaxClientIDLen+1)
	for _, raw := range []string{
		// send
		`{"t":"send","agentId":"default","text":"hi"}`,
		`{"t":"send","clientId":"` + long + `","agentId":"default","text":"hi"}`,
		`{"t":"send","clientId":"c","agentId":"default","text":"  "}`,
		`{"t":"send","clientId":"c","agentId":"default","text":"` + strings.Repeat("x", protocol.MaxSendBytes+1) + `"}`,
		// answer: exactly one of choice and answers, a known choice
		`{"t":"answer","clientId":"c","promptId":"p","agentId":"a","choice":"once","answers":[{"questionId":"q"}]}`,
		`{"t":"answer","clientId":"c","promptId":"p","agentId":"a"}`,
		`{"t":"answer","clientId":"c","promptId":"p","agentId":"a","choice":"session"}`,
		`{"t":"answer","clientId":"c","agentId":"a","choice":"once"}`,
		`{"t":"answer","promptId":"p","agentId":"a","choice":"once"}`,
		// task: a known action; a steer needs text
		`{"t":"task","clientId":"c","taskId":"t","agentId":"a","action":"pause"}`,
		`{"t":"task","clientId":"c","taskId":"t","agentId":"a","action":"steer"}`,
		`{"t":"task","clientId":"c","taskId":"t","agentId":"a","action":"steer","text":"  "}`,
		`{"t":"task","clientId":"c","taskId":"t","agentId":"a","action":"steer","text":"` + strings.Repeat("x", protocol.MaxSteerBytes+1) + `"}`,
		`{"t":"task","clientId":"c","agentId":"a","action":"stop"}`,
		// queueAction: a known action on a message
		`{"t":"queueAction","clientId":"c","agentId":"a","messageId":"u:c","action":"stop"}`,
		`{"t":"queueAction","clientId":"c","agentId":"a","action":"cancel"}`,
		`{"t":"queueAction","agentId":"a","messageId":"u:c","action":"cancel"}`,
	} {
		f, err := protocol.DecodeClientFrame([]byte(raw))
		var inv *protocol.InvalidFrameError
		if !errors.As(err, &inv) {
			t.Errorf("DecodeClientFrame(%.80s) = %#v, %v; want an InvalidFrameError", raw, f, err)
			continue
		}
		if inv.Frame == nil || f != nil {
			t.Errorf("%.80s: frame %#v in error, %#v returned", raw, inv.Frame, f)
		}
	}
}

func TestDecodeClientFrameAcceptsValidFrames(t *testing.T) {
	for _, raw := range []string{
		`{"t":"hello","cursor":0}`,
		`{"t":"ping"}`,
		`{"t":"visibility","visible":false}`,
		`{"t":"send","clientId":"c","agentId":"","text":"hi"}`,
		`{"t":"answer","clientId":"c","promptId":"p","agentId":"a","choice":"deny"}`,
		`{"t":"answer","clientId":"c","promptId":"p","agentId":"a","answers":[{"questionId":"q","skipped":true}]}`,
		`{"t":"task","clientId":"c","taskId":"t","agentId":"a","action":"stop"}`,
		`{"t":"task","clientId":"c","taskId":"t","agentId":"a","action":"steer","text":"faster"}`,
		`{"t":"queueAction","clientId":"c","agentId":"a","messageId":"u:c","action":"steer"}`,
	} {
		if _, err := protocol.DecodeClientFrame([]byte(raw)); err != nil {
			t.Errorf("DecodeClientFrame(%s): %v", raw, err)
		}
	}
}

// History is paged over HTTP; the old "history" frame is gone.
func TestHistoryFrameIsUnknown(t *testing.T) {
	_, err := protocol.DecodeClientFrame([]byte(`{"t":"history","agentId":"a","before":"","limit":50}`))
	var inv *protocol.InvalidFrameError
	if err == nil || errors.As(err, &inv) {
		t.Errorf("history frame: %v; want an unknown-frame error", err)
	}
}

func TestDecodeViewFrameRejectsEmptyAgent(t *testing.T) {
	for _, raw := range []string{`{"t":"view"}`, `{"t":"view","agentId":"","sessionId":"s"}`} {
		_, err := protocol.DecodeClientFrame([]byte(raw))
		var inv *protocol.InvalidFrameError
		if !errors.As(err, &inv) {
			t.Errorf("DecodeClientFrame(%s) = %v, want *InvalidFrameError", raw, err)
		}
	}
}
