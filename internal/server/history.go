package server

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"hermelien/internal/httpx"
	"hermelien/internal/protocol"
	"hermelien/internal/translate"
)

// filterHistory drops transcript copies of user messages Hermelien journaled
// under another id (its own sends, "u:"+clientId, matched by clientId =
// submission_id), and of machine rows journaled live (see machineRowAt).
func (s *Server) filterHistory(msgs []protocol.Message) []protocol.Message {
	out := msgs[:0]
	for _, m := range msgs {
		if _, ok := s.idx.machineRowAt(m); ok {
			continue
		}
		if m.Role == protocol.RoleUser && m.ClientID != "" {
			if id := s.idx.journaledAs(m.ClientID); id != "" && id != m.ID {
				continue
			}
		}
		out = append(out, m)
	}
	return out
}

// serveHistory answers GET /api/history?agentId=&before=&limit= with the
// messages older than before (a message id), oldest first, read from Hermes.
func (s *Server) serveHistory(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	agentID, before := q.Get("agentId"), q.Get("before")
	a := s.agents[agentID]
	if a == nil {
		httpx.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "Unknown agent."})
		return
	}
	port := a.port
	limit := historyDefault
	if v, err := strconv.Atoi(q.Get("limit")); err == nil && v > 0 {
		limit = min(v, historyMax)
	}
	ctx, cancel := context.WithTimeout(r.Context(), historyTimeout)
	defer cancel()

	var msgs []protocol.Message
	var err error
	switch row, isRow := translate.HistoryRowID(before); {
	case before == "":
		msgs, err = s.history(ctx, agentID, port, "", limit)
	case isRow:
		msgs, err = s.history(ctx, agentID, port, row, limit)
	default:
		// A live message (sent or streamed through Hermelien): page back
		// from its time.
		t, ok := s.idx.messageTime(before)
		if ok {
			msgs, err = s.historyBefore(ctx, agentID, port, t, limit)
		}
	}
	if err != nil {
		s.log.Warn("history from hermes failed", "agent", agentID, "err", err)
		httpx.WriteJSON(w, http.StatusBadGateway, map[string]string{"error": errCopyUnreachable})
		return
	}
	if msgs == nil {
		msgs = []protocol.Message{}
	}
	httpx.WriteJSON(w, http.StatusOK, msgs)
}

func (s *Server) history(ctx context.Context, agentID string, port AgentPort, before string, limit int) ([]protocol.Message, error) {
	raw, err := port.History(ctx, "", before, limit)
	if err != nil {
		return nil, err
	}
	return s.filterHistory(translate.FromHistory(agentID, raw)), nil
}

// historyBefore returns up to limit messages created before t, walking back
// from the latest transcript page.
func (s *Server) historyBefore(ctx context.Context, agentID string, port AgentPort, t time.Time, limit int) ([]protocol.Message, error) {
	var out []protocol.Message // oldest first
	before := ""
	for i := 0; i < historySeekPages && len(out) < limit; i++ {
		raw, err := port.History(ctx, "", before, limit)
		if err != nil {
			return nil, err
		}
		if len(raw) == 0 {
			break
		}
		var page []protocol.Message
		for _, m := range s.filterHistory(translate.FromHistory(agentID, raw)) {
			if m.CreatedAt.Before(t) {
				page = append(page, m)
			}
		}
		out = append(page, out...)
		before = raw[0].ID
	}
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}
