package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func qaServer(t *testing.T) *httptest.Server {
	t.Helper()
	hs := httptest.NewServer(New(Config{Static: os.DirFS(t.TempDir()), QA: true}, nil, openJournal(t)))
	t.Cleanup(hs.Close)
	return hs
}

func postMetrics(t *testing.T, base, body string) {
	t.Helper()
	res, err := http.Post(base+"/debug/metrics", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode/100 != 2 {
		t.Fatalf("POST /debug/metrics: status %d", res.StatusCode)
	}
}

func metricsBody(scenario string, samples ...string) string {
	return fmt.Sprintf(`{"scenario":%q,"ua":"test","standalone":false,"samples":[%s]}`,
		scenario, strings.Join(samples, ","))
}

func sample(k string, v float64) string { return fmt.Sprintf(`{"k":%q,"t":1,"v":%g}`, k, v) }

func TestMetricsSummaryComputesMaxGapPxAndP95(t *testing.T) {
	hs := qaServer(t)

	var s1 []string
	s1 = append(s1,
		sample("gap", 0), sample("gap", -3), sample("gap", 1.5),
		sample("scrollY", 0), sample("scrollY", 4),
		sample("jump", 12), sample("jump", -5),
		sample("shift", 0.1), sample("shift", 0.05),
		sample("longtask", 60), sample("longtask", 80),
		sample("frame", 25), sample("frame", 33), sample("frame", 21),
		`{"k":"vv","t":1,"v":400,"top":12}`,
	)
	for i := 20; i >= 1; i-- { // 1..20 ms, unordered
		s1 = append(s1, sample("i2p", float64(i)))
	}
	// Split over two batches: the summary aggregates per scenario.
	postMetrics(t, hs.URL, metricsBody("s1", s1[:7]...))
	postMetrics(t, hs.URL, metricsBody("s1", s1[7:]...))
	postMetrics(t, hs.URL, metricsBody("s2", sample("gap", 0.5)))

	res, body := get(t, hs.URL+"/debug/metrics/summary", "")
	if res.StatusCode != 200 {
		t.Fatalf("summary: status %d body %q", res.StatusCode, body)
	}
	var got map[string]MetricsSummary
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("summary json: %v (%q)", err, body)
	}
	want := MetricsSummary{
		Samples:           len(s1),
		MaxGapPx:          3,
		MaxScrollY:        4,
		UnexpectedJumps:   2,
		LayoutShift:       0.15,
		LongTasks:         2,
		FramesOver20ms:    3,
		P95InputToPaintMs: 19, // nearest rank: ceil(0.95*20) = 19th of 1..20
	}
	g := got["s1"]
	if diff := g.LayoutShift - want.LayoutShift; diff > 1e-9 || diff < -1e-9 {
		t.Errorf("layoutShift = %v, want %v", g.LayoutShift, want.LayoutShift)
	}
	g.LayoutShift = want.LayoutShift
	if g != want {
		t.Errorf("s1 summary\n got %+v\nwant %+v", g, want)
	}
	if s2 := got["s2"]; s2.MaxGapPx != 0.5 || s2.Samples != 1 || s2.P95InputToPaintMs != 0 {
		t.Errorf("s2 summary %+v", s2)
	}

	// ?scenario= narrows the summary.
	_, body = get(t, hs.URL+"/debug/metrics/summary?scenario=s2", "")
	got = nil
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got["s2"].Samples != 1 {
		t.Errorf("filtered summary %q", body)
	}
}

func TestMetricsRingDropsOldestBeyond10kSamples(t *testing.T) {
	hs := qaServer(t)
	many := func(scenario string, n int) string {
		s := make([]string, n)
		for i := range s {
			s[i] = sample("frame", 21)
		}
		return metricsBody(scenario, s...)
	}
	postMetrics(t, hs.URL, many("old", 4000))
	postMetrics(t, hs.URL, many("mid", 4000))
	postMetrics(t, hs.URL, many("new", 4000)) // 12k > 10k: "old" goes

	_, body := get(t, hs.URL+"/debug/metrics/summary", "")
	var got map[string]MetricsSummary
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if _, ok := got["old"]; ok {
		t.Errorf("oldest batch kept: %v", got)
	}
	if got["mid"].Samples != 4000 || got["new"].Samples != 4000 {
		t.Errorf("summary %v", got)
	}
}

func TestMetricsSummaryOnlyInQA(t *testing.T) {
	_, hs := staticServer(t)
	res, _ := get(t, hs.URL+"/debug/metrics/summary", "")
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("non-QA summary: status %d", res.StatusCode)
	}
}

func TestMetricsRejectsBadSamples(t *testing.T) {
	hs := qaServer(t)
	res, err := http.Post(hs.URL+"/debug/metrics", "application/json",
		strings.NewReader(`{"scenario":"s","samples":"nope"}`))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("status %d", res.StatusCode)
	}
}

func TestDebugMetricsOnlyInQA(t *testing.T) {
	_, hs := staticServer(t)
	res, _ := get(t, hs.URL+"/debug/metrics", "")
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("non-QA /debug/metrics: status %d", res.StatusCode)
	}
	qa := httptest.NewServer(New(Config{Static: os.DirFS(t.TempDir()), QA: true}, nil, openJournal(t)))
	defer qa.Close()
	post, err := http.Post(qa.URL+"/debug/metrics", "application/json",
		strings.NewReader(`{"scenario":"s1","ua":"x","standalone":false,"samples":[{"k":"gap","v":0}]}`))
	if err != nil {
		t.Fatal(err)
	}
	post.Body.Close()
	if post.StatusCode/100 != 2 {
		t.Fatalf("POST status %d", post.StatusCode)
	}
	res, body := get(t, qa.URL+"/debug/metrics?scenario=s1", "")
	if res.StatusCode != 200 || !strings.Contains(body, `"s1"`) {
		t.Fatalf("GET status %d body %q", res.StatusCode, body)
	}
	_, body = get(t, qa.URL+"/debug/metrics?scenario=other", "")
	if strings.Contains(body, `"s1"`) {
		t.Fatalf("scenario filter ignored: %q", body)
	}
}
