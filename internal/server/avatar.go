package server

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
)

// Avatar is an agent's picture.
type Avatar struct {
	Data []byte
	MIME string // image/png, image/jpeg or image/webp
}

// URL is where the server serves the picture of agent id. It carries a hash
// of the bytes, so a changed picture gets a new URL and the old one can be
// cached forever.
func (a Avatar) URL(id string) string {
	sum := sha256.Sum256(a.Data)
	return "/api/agents/" + url.PathEscape(id) + "/avatar?v=" + hex.EncodeToString(sum[:6])
}

// serveAvatar answers GET /api/agents/{id}/avatar.
func (s *Server) serveAvatar(w http.ResponseWriter, r *http.Request) {
	s.lookMu.RLock()
	a, ok := s.cfg.AgentAvatars[r.PathValue("id")]
	s.lookMu.RUnlock()
	if !ok || len(a.Data) == 0 {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", a.MIME)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.URL.Query().Get("v") != "" {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	_, _ = w.Write(a.Data)
}
