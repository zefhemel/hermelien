package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/coder/websocket"

	"hermelien/internal/auth"
)

func TestLoginGuardsEverythingButTheShell(t *testing.T) {
	j := openJournal(t)
	a, err := auth.New("zef", "s3cret", j, nil)
	if err != nil {
		t.Fatal(err)
	}
	shell := fstest.MapFS{"index.html": {Data: []byte("<!doctype html>")}, "sw.js": {Data: []byte("x")}}
	hs := httptest.NewServer(New(Config{Static: shell, Auth: a}, nil, j))
	t.Cleanup(hs.Close)

	session := func(cookie string) auth.SessionInfo {
		t.Helper()
		req, _ := http.NewRequest("GET", hs.URL+"/api/session", nil)
		if cookie != "" {
			req.Header.Set("Cookie", cookie)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var si auth.SessionInfo
		_ = json.NewDecoder(res.Body).Decode(&si)
		return si
	}
	status := func(method, path, cookie string) int {
		t.Helper()
		req, _ := http.NewRequest(method, hs.URL+path, nil)
		req.Header.Set("Accept", "text/html")
		if cookie != "" {
			req.Header.Set("Cookie", cookie)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}

	// The shell loads without a session; the rest is refused.
	for path, want := range map[string]int{
		"/":                          200,
		"/sw.js":                     200,
		"/api/version":               401,
		"/api/history":               401,
		"/api/sessions/title":        401,
		"/api/agents/default/avatar": 401,
		"/debug/metrics":             401,
	} {
		if got := status("GET", path, ""); got != want {
			t.Errorf("GET %s: %d, want %d", path, got, want)
		}
	}
	if got := status("POST", "/api/upgrade", ""); got != 401 {
		t.Errorf("POST /api/upgrade: %d", got)
	}
	if si := session(""); !si.Auth || si.Authenticated {
		t.Fatalf("session %+v", si)
	}

	// /ws is refused before the upgrade.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	wsURL := "ws" + strings.TrimPrefix(hs.URL, "http") + "/ws"
	_, res, err := websocket.Dial(ctx, wsURL, nil)
	if err == nil || res == nil || res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("ws without a session: err %v res %v", err, res)
	}

	// Log in.
	res2, err := http.Post(hs.URL+"/api/login", "application/json", strings.NewReader(`{"username":"zef","password":"s3cret"}`))
	if err != nil {
		t.Fatal(err)
	}
	res2.Body.Close()
	var cookie string
	for _, c := range res2.Cookies() {
		if c.Name == auth.CookieName {
			cookie = c.Name + "=" + c.Value
		}
	}
	if res2.StatusCode != http.StatusNoContent || cookie == "" {
		t.Fatalf("login: %d", res2.StatusCode)
	}
	if si := session(cookie); !si.Authenticated {
		t.Fatal("not authenticated after login")
	}
	if got := status("GET", "/api/version", cookie); got != 200 {
		t.Fatalf("GET /api/version with a session: %d", got)
	}
	ws, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: http.Header{"Cookie": {cookie}}})
	if err != nil {
		t.Fatalf("ws with a session: %v", err)
	}
	ws.Close(websocket.StatusNormalClosure, "")

	// A login form on another site can't log you in (or out).
	req, _ := http.NewRequest("POST", hs.URL+"/api/login", strings.NewReader(`{"username":"zef","password":"s3cret"}`))
	req.Header.Set("Origin", "https://evil.example")
	res3, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res3.Body.Close()
	if res3.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin login: %d", res3.StatusCode)
	}

	if got := status("POST", "/api/logout", cookie); got != http.StatusNoContent {
		t.Fatalf("logout: %d", got)
	}
	if got := status("GET", "/api/version", cookie); got != 401 {
		t.Fatalf("after logout: %d", got)
	}
}

func TestSessionEndpointWithoutLogin(t *testing.T) {
	hs := httptest.NewServer(New(Config{}, nil, openJournal(t)))
	t.Cleanup(hs.Close)
	res, err := http.Get(hs.URL + "/api/session")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var si auth.SessionInfo
	_ = json.NewDecoder(res.Body).Decode(&si)
	if si.Auth || !si.Authenticated {
		t.Fatalf("%+v", si)
	}
}
