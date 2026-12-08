//go:build contract

package hermes_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hermelien/internal/hermes"
)

// Contract tests run against the real local Hermes install (profile
// "default" only): go test -tags contract ./internal/hermes -run Contract -v

func hermesBin(t *testing.T) string {
	if b := os.Getenv("HERMES_BIN"); b != "" {
		return b
	}
	if b, err := exec.LookPath("hermes"); err == nil {
		return b
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "bin", "hermes")
}

func newKey() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func waitComplete(t *testing.T, ctx context.Context, a *hermes.Agent, want string) hermes.Event {
	t.Helper()
	for {
		select {
		case e, ok := <-a.Events():
			if !ok {
				t.Fatal("events closed")
			}
			if e.Kind != "message.complete" {
				continue
			}
			var pl struct {
				Text string `json:"text"`
			}
			_ = json.Unmarshal(e.Payload, &pl)
			if strings.Contains(strings.ToLower(pl.Text), want) {
				return e
			}
		case <-ctx.Done():
			t.Fatalf("no message.complete containing %q", want)
		}
	}
}

func TestContractDefaultAgent(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
	defer cancel()
	a := hermes.NewAgent("default", hermes.AttachDialer(hermesBin(t), "default"))
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	defer func() { cancel(); <-done }()

	select {
	case <-a.Ready():
	case <-time.After(60 * time.Second):
		t.Fatal("agent not ready within 60s")
	}
	t.Logf("Bot Chat: %s", a.BotChatID())
	if a.BotChatID() == "" {
		t.Fatal("no Bot Chat id")
	}

	hist, err := a.History(ctx, "", 5)
	if err != nil {
		t.Fatalf("History: %v", err)
	}
	if len(hist) == 0 {
		t.Fatal("History returned no messages for an existing Bot Chat")
	}
	older, err := a.History(ctx, hist[0].ID, 5)
	if err != nil {
		t.Fatalf("History page 2: %v", err)
	}
	for _, m := range older {
		if m.CreatedAt.After(hist[0].CreatedAt) {
			t.Errorf("page 2 message %s is newer than page 1's oldest", m.ID)
		}
	}

	pctx, pcancel := context.WithTimeout(ctx, 120*time.Second)
	defer pcancel()
	if _, err := a.Submit(pctx, "Reply with exactly: pong", newKey()); err != nil {
		t.Fatalf("Submit: %v", err)
	}
	e := waitComplete(t, pctx, a, "pong")
	if e.Cursor == "" || e.AdmissionID == "" {
		t.Errorf("message.complete event = %+v", e)
	}
}

// The notes left open whether a connection that resumed the Bot Chat also
// receives turns submitted by another client (e.g. Hermes Desktop). A second,
// separate connection plays the other client here.
func TestContractSeesOtherClientsTurns(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
	defer cancel()
	bin := hermesBin(t)
	a := hermes.NewAgent("default", hermes.AttachDialer(bin, "default"))
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	defer func() { cancel(); <-done }()
	select {
	case <-a.Ready():
	case <-time.After(60 * time.Second):
		t.Fatal("agent not ready within 60s")
	}

	other, err := hermes.AttachDialer(bin, "default")(ctx, hermes.AttachDiscover)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if err := other.Call(ctx, "session.resume", map[string]any{"session_id": a.BotChatID(), "omit_messages": true}, nil); err != nil {
		t.Fatalf("other client resume: %v", err)
	}
	if err := other.Call(ctx, "prompt.submit", map[string]any{
		"session_id": a.BotChatID(), "text": "Reply with exactly: pang", "submission_id": newKey(),
	}, nil); err != nil {
		t.Fatalf("other client submit: %v", err)
	}
	pctx, pcancel := context.WithTimeout(ctx, 120*time.Second)
	defer pcancel()
	waitComplete(t, pctx, a, "pang")
}
