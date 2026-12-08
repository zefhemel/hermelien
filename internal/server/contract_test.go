//go:build contract

package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"strings"
	"testing"
	"time"

	"hermelien/internal/protocol"
)

// TestContractSmoke talks to a running Hermelien server attached to the real
// install (profile "default"):
//
//	go run ./cmd/hermelien --static /tmp/none &
//	go test -tags contract ./internal/server -run ContractSmoke -v
//
// HERMELIEN_URL overrides the server (default http://127.0.0.1:8740).
func TestContractSmoke(t *testing.T) {
	base := os.Getenv("HERMELIEN_URL")
	if base == "" {
		base = "http://127.0.0.1:8740"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
	defer cancel()
	c := dialClient(t, ctx, base)
	c.send(protocol.HelloFrame{Cursor: 0})
	c.until(func(f any) bool {
		_, snap := f.(protocol.SnapshotFrame)
		return snap || isEvents(f)
	})

	var b [16]byte
	_, _ = rand.Read(b[:])
	clientID := hex.EncodeToString(b[:])
	c.send(protocol.SendFrame{ClientID: clientID, AgentID: "default", Text: "Reply with exactly: pong"})

	var acked, userSeen, sawLive bool
	got := c.until(func(f any) bool {
		switch f := f.(type) {
		case protocol.AckFrame:
			acked = acked || f.ClientID == clientID
		case protocol.LiveFrame:
			sawLive = true
		case protocol.ErrorFrame:
			t.Fatalf("error frame: %+v", f)
		}
		for _, m := range messagesIn(f) {
			if m.ClientID == clientID && m.Role == protocol.RoleUser {
				userSeen = true
			}
			if userSeen && m.Role == protocol.RoleAgent && m.State == protocol.StateComplete &&
				strings.Contains(strings.ToLower(m.Text), "pong") {
				return true
			}
		}
		return false
	})
	if !acked || !userSeen {
		t.Fatalf("ack=%v user message=%v", acked, userSeen)
	}
	t.Logf("%d frames, live deltas: %v", len(got), sawLive)
}
