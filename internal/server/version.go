package server

import (
	"net/http"
	"net/url"
	"path"
	"strings"
)

// GET /api/version: the running build and the latest release, if checked.
func (s *Server) serveVersion(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Updates == nil {
		writeJSON(w, http.StatusOK, map[string]any{"version": "dev", "updateAvailable": false})
		return
	}
	s.cfg.Updates.ServeStatus(w, r)
}

// POST /api/upgrade: install the latest release and restart.
func (s *Server) serveUpgrade(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Updates == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Updates are off."})
		return
	}
	s.log.Info("upgrade requested", "remote", r.RemoteAddr)
	s.cfg.Updates.ServeUpgrade(w, r)
}

// sameOrigin reports whether a state-changing request may proceed: requests
// without an Origin header (not from a browser page: curl, scripts) pass, and
// browser requests must come from this host or an --allow-origin host, the
// same rule /ws applies. With SameSite=Lax session cookies this keeps other
// sites (including other hosts on the same tailnet) from acting for a
// logged-in user.
func (s *Server) sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return r.Header.Get("Sec-Fetch-Site") != "cross-site"
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	if strings.EqualFold(u.Host, r.Host) {
		return true
	}
	host := strings.ToLower(u.Host)
	for _, p := range s.cfg.OriginPatterns {
		if ok, _ := path.Match(strings.ToLower(p), host); ok {
			return true
		}
	}
	return false
}

// needsSession reports whether path is behind the login (when it is on):
// everything but the PWA's static files and the login endpoints.
func needsSession(p string) bool {
	switch p {
	case "/api/login", "/api/logout", "/api/session":
		return false
	}
	return p == "/ws" || strings.HasPrefix(p, "/api/") || strings.HasPrefix(p, "/debug/")
}

func unsafeMethod(m string) bool {
	return m != http.MethodGet && m != http.MethodHead && m != http.MethodOptions
}
