package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

// The embedded PWA has no modification times: the same cache rules apply,
// and revalidation works through a content ETag.
func TestStaticFromEmbeddedFS(t *testing.T) {
	fsys := fstest.MapFS{
		"index.html":               {Data: []byte("<!doctype html><title>embedded</title>")},
		"sw.js":                    {Data: []byte("self.x=1")},
		"version.json":             {Data: []byte(`{"build":"e"}`)},
		"assets/index-Drlz2TxO.js": {Data: []byte("console.log(1)")},
		".vite/manifest.json":      {Data: []byte("{}")},
	}
	hs := httptest.NewServer(New(Config{Static: fsys}, nil, openJournal(t)))
	t.Cleanup(hs.Close)

	for _, tc := range []struct{ path, cache string }{
		{"/", "no-cache"},
		{"/index.html", "no-cache"},
		{"/sw.js", "no-cache"},
		{"/version.json", "no-cache"},
		{"/assets/index-Drlz2TxO.js", "public, max-age=31536000, immutable"},
	} {
		res, _ := get(t, hs.URL+tc.path, "text/html")
		if res.StatusCode != 200 {
			t.Fatalf("%s: status %d", tc.path, res.StatusCode)
		}
		if got := res.Header.Get("Cache-Control"); got != tc.cache {
			t.Errorf("%s: Cache-Control %q, want %q", tc.path, got, tc.cache)
		}
		tag := res.Header.Get("ETag")
		if tag == "" {
			t.Fatalf("%s: no ETag", tc.path)
		}
		req, _ := http.NewRequest("GET", hs.URL+tc.path, nil)
		req.Header.Set("If-None-Match", tag)
		res2, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res2.Body.Close()
		if res2.StatusCode != http.StatusNotModified {
			t.Errorf("%s: revalidation status %d, want 304", tc.path, res2.StatusCode)
		}
	}
	if res, _ := get(t, hs.URL+"/.vite/manifest.json", ""); res.StatusCode != 404 {
		t.Errorf("dotfile served: %d", res.StatusCode)
	}
	if res, body := get(t, hs.URL+"/chat/route", "text/html"); res.StatusCode != 200 || body != "<!doctype html><title>embedded</title>" {
		t.Errorf("SPA route: %d %q", res.StatusCode, body)
	}
}

func staticServer(t *testing.T) (string, *httptest.Server) {
	t.Helper()
	dir := t.TempDir()
	write := func(name, body string) {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("index.html", "<!doctype html><title>v1</title>")
	write("sw.js", "self.x=1")
	write("manifest.webmanifest", `{"name":"Hermelien"}`)
	write("version.json", `{"buildId":"b1"}`)
	write("assets/index-Drlz2TxO.js", "console.log(1)")
	write("icons/icon-192.png", "png")
	srv := New(Config{Static: os.DirFS(dir)}, nil, openJournal(t))
	hs := httptest.NewServer(srv)
	t.Cleanup(hs.Close)
	return dir, hs
}

func get(t *testing.T, url, accept string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest("GET", url, nil)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res, string(b)
}

func TestStaticCacheHeaders(t *testing.T) {
	_, hs := staticServer(t)
	const html = "text/html,application/xhtml+xml"
	for _, tc := range []struct {
		path, cache, ctype string
	}{
		{"/index.html", "no-cache", "text/html"},
		{"/", "no-cache", "text/html"},
		{"/sw.js", "no-cache", "text/javascript"},
		{"/manifest.webmanifest", "no-cache", "application/manifest+json"},
		{"/version.json", "no-cache", "application/json"},
		{"/assets/index-Drlz2TxO.js", "public, max-age=31536000, immutable", "text/javascript"},
		{"/icons/icon-192.png", "public, max-age=86400", "image/png"},
	} {
		res, _ := get(t, hs.URL+tc.path, html)
		if res.StatusCode != 200 {
			t.Errorf("%s: status %d", tc.path, res.StatusCode)
			continue
		}
		if got := res.Header.Get("Cache-Control"); got != tc.cache {
			t.Errorf("%s: Cache-Control %q, want %q", tc.path, got, tc.cache)
		}
		if got := res.Header.Get("Content-Type"); !strings.HasPrefix(got, tc.ctype) {
			t.Errorf("%s: Content-Type %q, want %q", tc.path, got, tc.ctype)
		}
	}
}

func TestMissingAssetIs404NotIndex(t *testing.T) {
	_, hs := staticServer(t)
	for _, p := range []string{"/assets/gone-abc123.js", "/icons/gone.png", "/nope.css"} {
		res, body := get(t, hs.URL+p, "text/html,*/*")
		if res.StatusCode != http.StatusNotFound {
			t.Errorf("%s: status %d", p, res.StatusCode)
		}
		if strings.Contains(strings.ToLower(body), "<!doctype") || strings.HasPrefix(res.Header.Get("Content-Type"), "text/html") {
			t.Errorf("%s: HTML body for a missing file: %q", p, body)
		}
	}
	res, body := get(t, hs.URL+"/some/route", "text/html,application/xhtml+xml")
	if res.StatusCode != 200 || !strings.Contains(body, "<title>v1</title>") {
		t.Fatalf("SPA route: status %d body %q", res.StatusCode, body)
	}
	if got := res.Header.Get("Cache-Control"); got != "no-cache" {
		t.Fatalf("SPA route: Cache-Control %q", got)
	}
	// An extensionless path that does not accept HTML is not a page.
	res, _ = get(t, hs.URL+"/some/route", "application/json")
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("non-HTML extensionless path: status %d", res.StatusCode)
	}
	// Traversal stays inside the static dir.
	res, _ = get(t, hs.URL+"/../../etc/passwd", "*/*")
	if res.StatusCode == 200 {
		t.Fatal("path traversal served a file")
	}
}

func TestStaticPicksUpRebuiltFiles(t *testing.T) {
	dir, hs := staticServer(t)
	_, body := get(t, hs.URL+"/index.html", "")
	if !strings.Contains(body, "v1") {
		t.Fatalf("first body %q", body)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<!doctype html><title>v2</title>"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, body = get(t, hs.URL+"/index.html", "")
	if !strings.Contains(body, "v2") {
		t.Fatalf("after rebuild body %q", body)
	}
	_, body = get(t, hs.URL+"/", "text/html")
	if !strings.Contains(body, "v2") {
		t.Fatalf("after rebuild / body %q", body)
	}
}
