package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"hermelien/internal/auth"
)

func TestParseSessionRef(t *testing.T) {
	for ref, want := range map[string][2]string{
		"default/abc": {"default", "abc"},
		"abc":         {"", "abc"},
		"":            {"", ""},
	} {
		if p, id := parseSessionRef(ref); p != want[0] || id != want[1] {
			t.Errorf("parseSessionRef(%q) = %q, %q; want %q, %q", ref, p, id, want[0], want[1])
		}
	}
}

// getTitle asks the title endpoint and returns the status and the title.
func getTitle(t *testing.T, base, agentID, ref string) (int, string) {
	t.Helper()
	res, err := http.Get(base + "/api/sessions/title?agentId=" + url.QueryEscape(agentID) + "&ref=" + url.QueryEscape(ref))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var body struct {
		Title *string `json:"title"`
	}
	_ = json.NewDecoder(res.Body).Decode(&body)
	if res.StatusCode == http.StatusOK && body.Title == nil {
		t.Fatalf("200 without a title field")
	}
	if body.Title == nil {
		return res.StatusCode, ""
	}
	return res.StatusCode, *body.Title
}

func TestSessionTitleEndpoint(t *testing.T) {
	port := newStubPort(0, time.Now())
	port.titles = map[string]string{"x1": "Trip planning"}
	e := newStubEnv(t, port, nil)

	for _, tc := range []struct {
		agentID, ref string
		status       int
		title        string
		calls        int32
	}{
		{"default", "default/x1", 200, "Trip planning", 1},
		{"default", "x1", 200, "Trip planning", 1},
		{"default", "default/unknown", 200, "", 1},
		{"default", "otherprofile/x1", 200, "", 0}, // a profile Hermelien doesn't serve: no Hermes call
		{"default", "", 200, "", 0},
		{"nobody", "default/x1", 404, "", 0},
	} {
		before := port.titleCalls.Load()
		status, title := getTitle(t, e.hs.URL, tc.agentID, tc.ref)
		if status != tc.status || title != tc.title {
			t.Errorf("agentId=%s ref=%s: %d %q, want %d %q", tc.agentID, tc.ref, status, title, tc.status, tc.title)
		}
		if n := port.titleCalls.Load() - before; n != tc.calls {
			t.Errorf("agentId=%s ref=%s: %d SessionTitle calls, want %d", tc.agentID, tc.ref, n, tc.calls)
		}
	}
}

func TestSessionTitleEndpointHidesAHermesError(t *testing.T) {
	port := newStubPort(0, time.Now())
	port.titleErr = errors.New("not connected")
	e := newStubEnv(t, port, nil)
	if status, title := getTitle(t, e.hs.URL, "default", "default/x1"); status != 200 || title != "" {
		t.Fatalf("%d %q, want 200 with no title", status, title)
	}
}

func TestSessionTitleEndpointNeedsALogin(t *testing.T) {
	j := openJournal(t)
	a, err := auth.New("zef", "s3cret", j, nil)
	if err != nil {
		t.Fatal(err)
	}
	port := newStubPort(0, time.Now())
	port.titles = map[string]string{"x1": "Trip planning"}
	hs := httptest.NewServer(New(Config{Static: os.DirFS(t.TempDir()), Auth: a}, map[string]AgentPort{"default": port}, j))
	t.Cleanup(hs.Close)

	if status, _ := getTitle(t, hs.URL, "default", "x1"); status != http.StatusUnauthorized {
		t.Fatalf("without a session: %d, want 401", status)
	}
	if n := port.titleCalls.Load(); n != 0 {
		t.Fatalf("%d SessionTitle calls without a session", n)
	}
	res, err := http.Post(hs.URL+"/api/login", "application/json", strings.NewReader(`{"username":"zef","password":"s3cret"}`))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	req, _ := http.NewRequest("GET", hs.URL+"/api/sessions/title?agentId=default&ref=x1", nil)
	for _, c := range res.Cookies() {
		req.AddCookie(c)
	}
	res2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res2.Body.Close()
	var body struct{ Title string }
	_ = json.NewDecoder(res2.Body).Decode(&body)
	if res2.StatusCode != 200 || body.Title != "Trip planning" {
		t.Fatalf("with a session: %d %q", res2.StatusCode, body.Title)
	}
}
