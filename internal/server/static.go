package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"path"
	"strings"
	"sync"
)

// ---- static files ------------------------------------------------------------

// noCacheFiles are revalidated on every load so a rebuild reaches clients.
var noCacheFiles = map[string]bool{
	"/index.html":           true,
	"/sw.js":                true,
	"/sw-reset.js":          true, // the kill-switch worker
	"/manifest.webmanifest": true,
	"/version.json":         true,
}

var contentTypes = map[string]string{
	".js":          "text/javascript; charset=utf-8",
	".mjs":         "text/javascript; charset=utf-8",
	".css":         "text/css; charset=utf-8",
	".html":        "text/html; charset=utf-8",
	".json":        "application/json",
	".webmanifest": "application/manifest+json",
	".svg":         "image/svg+xml",
	".png":         "image/png",
	".ico":         "image/x-icon",
	".woff2":       "font/woff2",
	".map":         "application/json",
}

// staticHandler serves the built PWA from fs (nil: every path is a 404).
type staticHandler struct {
	fs    fs.FS
	etags sync.Map // static file name -> ETag (files without a mod time)
	log   *slog.Logger
}

// ServeHTTP serves the built PWA from disk (no in-memory caching, so a
// rebuild is live at once). Extensionless paths that accept HTML get
// index.html (client routes); any other missing file is a plain 404, never
// index.html, so a stale chunk fails as a missing script, not a MIME error.
func (h *staticHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	p := path.Clean("/" + r.URL.Path)
	if p == "/" {
		p = "/index.html"
	}
	if h.serveFile(w, r, p) {
		return
	}
	if path.Ext(p) == "" && strings.Contains(r.Header.Get("Accept"), "text/html") && h.serveFile(w, r, "/index.html") {
		return
	}
	http.NotFound(w, r)
}

// serveFile serves the static file at URL path p and reports whether it
// existed. Files without a modification time (the embedded copy) get a
// content-hash ETag instead, so no-cache revalidation still answers 304.
func (h *staticHandler) serveFile(w http.ResponseWriter, r *http.Request, p string) bool {
	if h.fs == nil {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if strings.HasPrefix(seg, ".") && seg != "" {
			return false // no dotfiles
		}
	}
	name := strings.TrimPrefix(p, "/")
	if !fs.ValidPath(name) {
		return false
	}
	f, err := h.fs.Open(name)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			h.log.Warn("static file", "path", p, "err", err)
		}
		return false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || fi.IsDir() {
		return false
	}
	var content io.ReadSeeker
	if rs, ok := f.(io.ReadSeeker); ok {
		content = rs
	} else {
		b, err := io.ReadAll(f)
		if err != nil {
			return false
		}
		content = bytes.NewReader(b)
	}
	hdr := w.Header()
	ext := path.Ext(p)
	ct := contentTypes[ext]
	if ct == "" {
		ct = mime.TypeByExtension(ext)
	}
	if ct != "" {
		hdr.Set("Content-Type", ct)
	}
	hdr.Set("X-Content-Type-Options", "nosniff")
	switch {
	case noCacheFiles[p] || ext == ".html":
		hdr.Set("Cache-Control", "no-cache")
	case strings.HasPrefix(p, "/assets/"):
		hdr.Set("Cache-Control", "public, max-age=31536000, immutable")
	default:
		hdr.Set("Cache-Control", "public, max-age=86400")
	}
	if fi.ModTime().IsZero() {
		tag, err := h.etag(name, content)
		if err != nil {
			return false
		}
		hdr.Set("ETag", tag)
	}
	http.ServeContent(w, r, p, fi.ModTime(), content)
	return true
}

// etag returns a strong ETag of a static file's content, hashed once: files
// without a modification time are the embedded copy, which never changes.
func (h *staticHandler) etag(name string, content io.ReadSeeker) (string, error) {
	if v, ok := h.etags.Load(name); ok {
		return v.(string), nil
	}
	sum := sha256.New()
	if _, err := io.Copy(sum, content); err != nil {
		return "", err
	}
	if _, err := content.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	tag := `"` + hex.EncodeToString(sum.Sum(nil)[:12]) + `"`
	h.etags.Store(name, tag)
	return tag, nil
}
