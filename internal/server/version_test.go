package server

import (
	"net/http"
	"net/http/httptest"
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
