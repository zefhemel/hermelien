package server

import (
	"io"
	"net/http"
	"strings"
	"sync"
)

// ---- /debug/scenario (QA only) -----------------------------------------------
//
// The iOS Simulator driver can't run JavaScript in the page (no Web
// Inspector), so it labels QA scenarios here instead:
//
//	curl -X PUT --data S3-safari-iphone localhost:8740/debug/scenario
//
// QA clients (web/src/qa/metrics.ts) poll GET /debug/scenario and label their
// samples with it from then on.

type qaScenario struct {
	mu   sync.Mutex
	name string
}

func (q *qaScenario) put(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 256))
	if err != nil {
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	q.mu.Lock()
	q.name = strings.TrimSpace(string(body))
	q.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func (q *qaScenario) get(w http.ResponseWriter, r *http.Request) {
	q.mu.Lock()
	name := q.name
	q.mu.Unlock()
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]string{"scenario": name})
}
