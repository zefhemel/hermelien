package server

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
)

func TestStateChangingRequestsMustBeSameOrigin(t *testing.T) {
	hs := httptest.NewServer(New(Config{OriginPatterns: []string{"localhost:5173"}}, nil, openJournal(t)))
	t.Cleanup(hs.Close)
	host := hs.Listener.Addr().String()
	for _, tc := range []struct {
		origin, fetchSite string
		want              int
	}{
		{"https://evil.example", "", http.StatusForbidden},
		{"http://" + host, "", http.StatusNotFound}, // passes the guard; no updater
		{"http://localhost:5173", "", http.StatusNotFound},
		{"", "", http.StatusNotFound}, // not a browser
		{"", "cross-site", http.StatusForbidden},
		{"null", "", http.StatusForbidden},
	} {
		req, _ := http.NewRequest(http.MethodPost, hs.URL+"/api/upgrade", nil)
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		if tc.fetchSite != "" {
			req.Header.Set("Sec-Fetch-Site", tc.fetchSite)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != tc.want {
			t.Errorf("origin %q site %q: status %d, want %d", tc.origin, tc.fetchSite, res.StatusCode, tc.want)
		}
	}
	// Reads are never blocked.
	req, _ := http.NewRequest(http.MethodGet, hs.URL+"/api/version", nil)
	req.Header.Set("Origin", "https://evil.example")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/version: %d", res.StatusCode)
	}
}

// DNS rebinding: a hostile page whose name resolves to 127.0.0.1 is
// "same-origin" with itself (Origin host == Host), so the Host header itself
// must be one this server answers to.
func TestRefusesUnknownHostHeaders(t *testing.T) {
	hs := httptest.NewServer(New(Config{OriginPatterns: []string{"localhost:5173"}, AllowedHosts: []string{"hermes.lan"}}, nil, openJournal(t)))
	t.Cleanup(hs.Close)
	port := hs.Listener.Addr().(*net.TCPAddr).Port
	p := ":" + strconv.Itoa(port)
	for _, tc := range []struct {
		method, path, host string
		want               int
	}{
		{http.MethodGet, "/ws", "evil.example" + p, http.StatusForbidden},
		{http.MethodPost, "/api/upgrade", "evil.example" + p, http.StatusForbidden},
		{http.MethodGet, "/api/version", "evil.example" + p, http.StatusForbidden},
		{http.MethodGet, "/", "evil.example", http.StatusForbidden},
		{http.MethodGet, "/api/version", "127.0.0.1" + p, http.StatusOK},
		{http.MethodGet, "/api/version", "localhost" + p, http.StatusOK},
		{http.MethodGet, "/api/version", "[::1]" + p, http.StatusOK},
		{http.MethodGet, "/api/version", "app.localhost" + p, http.StatusOK},
		{http.MethodGet, "/api/version", "192.168.1.20" + p, http.StatusOK},
		{http.MethodGet, "/api/version", "mac.tail1234.ts.net", http.StatusOK},
		{http.MethodGet, "/api/version", "hermes.lan" + p, http.StatusOK},
		{http.MethodGet, "/api/version", "localhost:5173", http.StatusOK},
	} {
		req, _ := http.NewRequest(tc.method, hs.URL+tc.path, nil)
		req.Host = tc.host
		if tc.method != http.MethodGet {
			req.Header.Set("Origin", "http://"+tc.host)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != tc.want {
			t.Errorf("%s %s Host %q: status %d, want %d", tc.method, tc.path, tc.host, res.StatusCode, tc.want)
		}
	}
}
