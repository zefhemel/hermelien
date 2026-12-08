package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// The simulator driver labels scenarios on the server; QA clients poll it.
func TestQAScenarioDriverSetAndGet(t *testing.T) {
	hs := qaServer(t)

	read := func() string {
		t.Helper()
		res, body := get(t, hs.URL+"/debug/scenario", "")
		if res.StatusCode != 200 {
			t.Fatalf("GET /debug/scenario: status %d", res.StatusCode)
		}
		var v struct {
			Scenario string `json:"scenario"`
		}
		if err := json.Unmarshal([]byte(body), &v); err != nil {
			t.Fatalf("json: %v (%q)", err, body)
		}
		return v.Scenario
	}
	if got := read(); got != "" {
		t.Fatalf("initial scenario = %q, want empty", got)
	}
	req, _ := http.NewRequest(http.MethodPut, hs.URL+"/debug/scenario", strings.NewReader("S3-safari-iphone\n"))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode/100 != 2 {
		t.Fatalf("PUT: status %d", res.StatusCode)
	}
	if got := read(); got != "S3-safari-iphone" {
		t.Fatalf("scenario = %q, want S3-safari-iphone", got)
	}
}

func TestQAScenarioDriverOnlyWithQA(t *testing.T) {
	hs := httptest.NewServer(New(Config{Static: os.DirFS(t.TempDir())}, nil, openJournal(t)))
	t.Cleanup(hs.Close)
	res, _ := get(t, hs.URL+"/debug/scenario", "")
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("without --qa: status %d, want 404", res.StatusCode)
	}
}
