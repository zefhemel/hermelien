package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hermelien/internal/protocol"
)

func TestServeAvatar(t *testing.T) {
	a := Avatar{Data: []byte("\x89PNG fake"), MIME: "image/png"}
	s := &Server{}
	s.looks.set("default", protocol.Agent{}, &a)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/agents/{id}/avatar", s.serveAvatar)

	u := a.URL("default")
	if !strings.HasPrefix(u, "/api/agents/default/avatar?v=") {
		t.Fatalf("url %q", u)
	}
	if u == (Avatar{Data: []byte("other")}).URL("default") {
		t.Error("a different picture must get a different URL")
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", u, nil))
	if rec.Code != 200 || rec.Body.String() != string(a.Data) || rec.Header().Get("Content-Type") != "image/png" {
		t.Errorf("got %d %q %q", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Errorf("versioned avatar Cache-Control %q", cc)
	}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/agents/nobody/avatar", nil))
	if rec.Code != 404 {
		t.Errorf("unknown agent: %d", rec.Code)
	}
}
