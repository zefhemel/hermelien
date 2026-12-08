package server

import (
	"net/http"
	"net/http/httptest"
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
