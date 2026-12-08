package server

import (
	"context"
	"net/http"
	"strings"
	"time"

	"hermelien/internal/httpx"
)

// titleTimeout bounds one title lookup (the agent's own list call is bounded
// too; this covers waiting for it).
const titleTimeout = 5 * time.Second

// parseSessionRef splits an @session ref, "<profile>/<id>" or a bare "<id>",
// into its profile ("" for a bare id) and session id.
func parseSessionRef(ref string) (profile, id string) {
	if p, rest, ok := strings.Cut(ref, "/"); ok {
		return p, rest
	}
	return "", ref
}

// serveSessionTitle answers GET /api/sessions/title?agentId=&ref= with
// {"title": …} for an @session ref in agentId's chat: "" when the title isn't
// known. A ref names its profile's agent, a bare id agentId's; a profile
// Hermelien doesn't serve gets "" without asking Hermes.
func (s *Server) serveSessionTitle(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	agentID := q.Get("agentId")
	if s.agents[agentID] == nil {
		httpx.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "Unknown agent."})
		return
	}
	profile, id := parseSessionRef(q.Get("ref"))
	if profile == "" {
		profile = agentID
	}
	title := ""
	if a := s.agents[profile]; a != nil && id != "" {
		ctx, cancel := context.WithTimeout(r.Context(), titleTimeout)
		defer cancel()
		t, err := a.port.SessionTitle(ctx, id)
		if err != nil {
			s.log.Debug("session title lookup failed", "agent", profile, "session", id, "err", err)
		}
		title = t
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]string{"title": title})
}
