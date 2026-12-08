package server

import (
	"encoding/json"
	"io"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"

	"hermelien/internal/httpx"
)

// ---- /debug/metrics (QA only) ------------------------------------------------

// A QA build of the PWA (web/src/qa/metrics.ts) posts batches of samples:
//
//	{"scenario": "...", "ua": "...", "standalone": bool, "samples": [{"k": kind, "t": ms, "v": value, ...}]}
//
// Sample kinds: "vv" (visualViewport height, with "top"), "gap" (composer
// bottom minus visual viewport bottom, px), "scrollY" (window.scrollY),
// "jump" (unexpected list scroll jump, px), "shift" (layout-shift value),
// "longtask" (duration, ms), "frame" (rAF gap over 20 ms, ms) and "i2p"
// (input-to-paint latency of a send, ms).

const (
	metricsRing    = 10000 // newest samples kept by /debug/metrics
	metricsMaxBody = 1 << 20
)

// qaHandler serves the QA-only /debug endpoints: the metrics the QA build of
// the PWA posts, and the scenario label the simulator driver sets.
type qaHandler struct {
	metricsMu sync.Mutex
	metrics   []metricsBatch // oldest first
	metricsN  int            // samples in metrics

	scenarioMu sync.Mutex
	scenario   string
}

func newQAHandler() *qaHandler { return &qaHandler{} }

// mount registers the QA endpoints on mux.
func (q *qaHandler) mount(mux *http.ServeMux) {
	mux.HandleFunc("POST /debug/metrics", q.postMetrics)
	mux.HandleFunc("GET /debug/metrics", q.getMetrics)
	mux.HandleFunc("GET /debug/metrics/summary", q.getMetricsSummary)
	mux.HandleFunc("PUT /debug/scenario", q.putScenario)
	mux.HandleFunc("GET /debug/scenario", q.getScenario)
}

type metricSample struct {
	K string  `json:"k"`
	V float64 `json:"v"`
}

type metricsBatch struct {
	Scenario string
	Samples  []metricSample
	Raw      json.RawMessage
}

// MetricsSummary is one scenario's numbers in GET /debug/metrics/summary.
type MetricsSummary struct {
	Samples           int     `json:"samples"`
	MaxGapPx          float64 `json:"maxGapPx"`   // max |gap|
	MaxScrollY        float64 `json:"maxScrollY"` // max |scrollY|
	UnexpectedJumps   int     `json:"unexpectedJumps"`
	LayoutShift       float64 `json:"layoutShift"` // sum of layout-shift values
	LongTasks         int     `json:"longTasks"`
	FramesOver20ms    int     `json:"framesOver20ms"`
	P95InputToPaintMs float64 `json:"p95InputToPaintMs"` // nearest rank; 0 without sends
}

func (q *qaHandler) postMetrics(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, metricsMaxBody+1))
	if err != nil || len(body) > metricsMaxBody {
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	var head struct {
		Scenario string         `json:"scenario"`
		Samples  []metricSample `json:"samples"`
	}
	if err := json.Unmarshal(body, &head); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	q.metricsMu.Lock()
	q.metrics = append(q.metrics, metricsBatch{Scenario: head.Scenario, Samples: head.Samples, Raw: body})
	q.metricsN += len(head.Samples)
	drop := 0
	for q.metricsN > metricsRing && drop < len(q.metrics)-1 {
		q.metricsN -= len(q.metrics[drop].Samples)
		drop++
	}
	if drop > 0 {
		q.metrics = append([]metricsBatch(nil), q.metrics[drop:]...)
	}
	q.metricsMu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

// getMetrics answers GET /debug/metrics?scenario= with the posted batches,
// oldest first.
func (q *qaHandler) getMetrics(w http.ResponseWriter, r *http.Request) {
	scenario := r.URL.Query().Get("scenario")
	q.metricsMu.Lock()
	out := []json.RawMessage{}
	for _, b := range q.metrics {
		if scenario == "" || b.Scenario == scenario {
			out = append(out, b.Raw)
		}
	}
	q.metricsMu.Unlock()
	httpx.WriteJSON(w, http.StatusOK, out)
}

// getMetricsSummary answers GET /debug/metrics/summary?scenario= with a
// MetricsSummary per scenario.
func (q *qaHandler) getMetricsSummary(w http.ResponseWriter, r *http.Request) {
	scenario := r.URL.Query().Get("scenario")
	q.metricsMu.Lock()
	byScenario := map[string][]metricSample{}
	for _, b := range q.metrics {
		if scenario == "" || b.Scenario == scenario {
			byScenario[b.Scenario] = append(byScenario[b.Scenario], b.Samples...)
		}
	}
	q.metricsMu.Unlock()
	out := make(map[string]MetricsSummary, len(byScenario))
	for name, samples := range byScenario {
		out[name] = summarize(samples)
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func summarize(samples []metricSample) MetricsSummary {
	sum := MetricsSummary{Samples: len(samples)}
	var i2p []float64
	abs := func(v float64) float64 {
		if v < 0 {
			return -v
		}
		return v
	}
	for _, x := range samples {
		switch x.K {
		case "gap":
			sum.MaxGapPx = max(sum.MaxGapPx, abs(x.V))
		case "scrollY":
			sum.MaxScrollY = max(sum.MaxScrollY, abs(x.V))
		case "jump":
			sum.UnexpectedJumps++
		case "shift":
			sum.LayoutShift += x.V
		case "longtask":
			sum.LongTasks++
		case "frame":
			sum.FramesOver20ms++
		case "i2p":
			i2p = append(i2p, x.V)
		}
	}
	if len(i2p) > 0 {
		sort.Float64s(i2p)
		rank := int(math.Ceil(0.95 * float64(len(i2p))))
		sum.P95InputToPaintMs = i2p[max(rank, 1)-1]
	}
	return sum
}

// ---- /debug/scenario (QA only) -----------------------------------------------
//
// The iOS Simulator driver can't run JavaScript in the page (no Web
// Inspector), so it labels QA scenarios here instead:
//
//	curl -X PUT --data S3-safari-iphone localhost:8740/debug/scenario
//
// QA clients (web/src/qa/metrics.ts) poll GET /debug/scenario and label their
// samples with it from then on.

func (q *qaHandler) putScenario(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 256))
	if err != nil {
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	q.scenarioMu.Lock()
	q.scenario = strings.TrimSpace(string(body))
	q.scenarioMu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func (q *qaHandler) getScenario(w http.ResponseWriter, r *http.Request) {
	q.scenarioMu.Lock()
	name := q.scenario
	q.scenarioMu.Unlock()
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, map[string]string{"scenario": name})
}
