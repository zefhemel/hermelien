package server

import (
	"maps"
	"net/http"
	"testing"
	"time"

	"github.com/coder/websocket"

	"hermelien/internal/protocol"
)

// presence is presenceLocked for tests, which don't hold mu.
func (h *hub) presence() presence {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.presenceLocked()
}

// waitPresence polls the hub's presence until ok holds (at most 2 s).
func waitPresence(t *testing.T, e *env, what string, ok func(presence) bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		p := e.srv.hub.presence()
		if ok(p) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("presence never became %s: %+v", what, p)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestPresenceFollowsVisibility(t *testing.T) {
	e := newActionEnv(t, newFakeAgent(), Config{}, nil)
	c := e.synced()
	if p := e.srv.hub.presence(); p.any {
		t.Fatalf("a client that only said hello is foreground: %+v", p)
	}
	c.send(protocol.VisibilityFrame{Visible: true})
	waitPresence(t, e, "foreground", func(p presence) bool { return p.any })
	c.send(protocol.VisibilityFrame{Visible: false})
	waitPresence(t, e, "background", func(p presence) bool { return !p.any })
	c.send(protocol.VisibilityFrame{Visible: true})
	waitPresence(t, e, "foreground again", func(p presence) bool { return p.any })
	c.ws.Close(websocket.StatusNormalClosure, "")
	waitPresence(t, e, "background after close", func(p presence) bool { return !p.any })
}

func TestPresenceDevices(t *testing.T) {
	e := newActionEnv(t, newFakeAgent(), Config{}, nil)
	const dev = "AAAAAAAAAAAAAAAAAAAAAA" // 22 base64url chars
	h := http.Header{}
	h.Set("Cookie", deviceCookie+"="+dev)
	c := dialClientWith(t, e.ctx, e.hs.URL, &websocket.DialOptions{HTTPHeader: h})
	c.send(protocol.HelloFrame{})
	c.until(isEvents)
	c.send(protocol.VisibilityFrame{Visible: true})
	waitPresence(t, e, "the device in front", func(p presence) bool { return p.any && p.devices[dev] })
	before := maps.Clone(e.srv.hub.presence().devices)

	// A client without the cookie is given a device of its own at upgrade
	// (it is a new device, not this one).
	anon := e.synced()
	anon.send(protocol.VisibilityFrame{Visible: true})
	c.send(protocol.VisibilityFrame{Visible: false})
	waitPresence(t, e, "only the new client in front", func(p presence) bool { return p.any && !p.devices[dev] && len(p.devices) == 1 })
	anonDevs := maps.Clone(e.srv.hub.presence().devices)
	if len(anonDevs) != 1 {
		t.Errorf("devices %v, want the new client's only (had %v)", anonDevs, before)
	}
	c.send(protocol.VisibilityFrame{Visible: true})
	waitPresence(t, e, "both in front", func(p presence) bool { return p.any && p.devices[dev] })
	want := maps.Clone(before)
	maps.Copy(want, anonDevs)
	if p := e.srv.hub.presence(); !maps.Equal(p.devices, want) {
		t.Errorf("devices %v, want %v", p.devices, want)
	}
}

func TestDeviceOf(t *testing.T) {
	for _, tc := range []struct{ cookie, want string }{
		{"AAAAAAAAAAAAAAAAAAAAAA", "AAAAAAAAAAAAAAAAAAAAAA"},
		{"abc-_DEF0123456789xyzQ", "abc-_DEF0123456789xyzQ"},
		{"short", ""},
		{"AAAAAAAAAAAAAAAAAAAAAAA", ""}, // 23
		{"AAAAAAAAAAAAAAAAAAAAA=", ""},  // padding
		{"AAAAAAAAAAAAAAAAAAAA+/", ""},  // std alphabet
		{"", ""},
	} {
		r, _ := http.NewRequest("GET", "/ws", nil)
		if tc.cookie != "" {
			r.AddCookie(&http.Cookie{Name: deviceCookie, Value: tc.cookie})
		}
		if got := deviceOf(r); got != tc.want {
			t.Errorf("deviceOf(%q) = %q, want %q", tc.cookie, got, tc.want)
		}
	}
}
