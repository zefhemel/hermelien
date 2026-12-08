package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"hermelien/internal/hermes"
	"hermelien/internal/protocol"
)

// BotEditor reads and changes an agent's bot settings (hermes.Bots in
// production). Look returns the agent's current header info and picture.
type BotEditor interface {
	Get(ctx context.Context, agentID string) (hermes.BotSettings, error)
	Update(ctx context.Context, agentID string, u hermes.BotUpdate) error
	SetPicture(ctx context.Context, agentID string, data []byte) error
	Look(ctx context.Context, agentID string) (protocol.Agent, Avatar, error)
}

const (
	botTimeout      = 30 * time.Second
	lookRefreshEach = time.Minute
)

func (s *Server) botAgent(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	if s.cfg.Bots == nil || s.agents[id] == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Unknown agent."})
		return "", false
	}
	return id, true
}

func (s *Server) botError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, hermes.ErrInvalid):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	case errors.Is(err, hermes.ErrConflict):
		writeJSON(w, http.StatusConflict, map[string]string{"error": hermes.ErrConflict.Error()})
	default:
		s.log.Warn("bot settings via hermes failed", "err", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": errCopyUnreachable})
	}
}

// GET /api/agents/{id}/settings
func (s *Server) getBotSettings(w http.ResponseWriter, r *http.Request) {
	id, ok := s.botAgent(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), botTimeout)
	defer cancel()
	st, err := s.cfg.Bots.Get(ctx, id)
	if err != nil {
		s.botError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// PATCH /api/agents/{id}/settings with a hermes.BotUpdate.
func (s *Server) patchBotSettings(w http.ResponseWriter, r *http.Request) {
	id, ok := s.botAgent(w, r)
	if !ok {
		return
	}
	var u hermes.BotUpdate
	if err := json.NewDecoder(io.LimitReader(r.Body, hermes.MaxSoul+64<<10)).Decode(&u); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Bad request."})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), botTimeout)
	defer cancel()
	if err := s.cfg.Bots.Update(ctx, id, u); err != nil {
		s.botError(w, err)
		return
	}
	s.refreshLook(ctx, id)
	s.getBotSettings(w, r)
}

// PUT /api/agents/{id}/picture with the image bytes; DELETE removes it.
func (s *Server) putBotPicture(w http.ResponseWriter, r *http.Request) {
	id, ok := s.botAgent(w, r)
	if !ok {
		return
	}
	var data []byte
	if r.Method == http.MethodPut {
		b, err := io.ReadAll(io.LimitReader(r.Body, hermes.MaxPicture+1))
		if err != nil || len(b) == 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Bad request."})
			return
		}
		data = b
	}
	ctx, cancel := context.WithTimeout(r.Context(), botTimeout)
	defer cancel()
	if err := s.cfg.Bots.SetPicture(ctx, id, data); err != nil {
		s.botError(w, err)
		return
	}
	s.refreshLook(ctx, id)
	w.WriteHeader(http.StatusNoContent)
}

// refreshLook re-reads an agent's header info and picture and publishes an
// agent.upserted when it changed (edited here, or in Hermes Desktop).
func (s *Server) refreshLook(ctx context.Context, id string) {
	if s.cfg.Bots == nil {
		return
	}
	a, av, err := s.cfg.Bots.Look(ctx, id)
	if err != nil {
		s.log.Warn("reading the bot's look failed", "agent", id, "err", err)
		return
	}
	a.ID = id
	if a.Name == "" {
		a.Name = id
	}
	if av.Data != nil {
		a.Avatar = av.URL(id)
	}
	s.lookMu.Lock()
	old := s.cfg.AgentInfo[id]
	changed := old.Name != a.Name || old.Title != a.Title || old.Color != a.Color || old.Shape != a.Shape || old.Avatar != a.Avatar
	if changed {
		if s.cfg.AgentInfo == nil {
			s.cfg.AgentInfo = map[string]protocol.Agent{}
		}
		if s.cfg.AgentAvatars == nil {
			s.cfg.AgentAvatars = map[string]Avatar{}
		}
		s.cfg.AgentInfo[id] = a
		if av.Data != nil {
			s.cfg.AgentAvatars[id] = av
		} else {
			delete(s.cfg.AgentAvatars, id)
		}
	}
	s.lookMu.Unlock()
	if !changed {
		return
	}
	a.Status = s.hub.status(id)
	if _, err := s.hub.append(protocol.AgentUpserted(a)); err != nil {
		s.log.Warn("journaling the bot's look failed", "err", err)
	}
}

// lookLoop picks up changes made elsewhere (Hermes Desktop) every minute.
func (s *Server) lookLoop(ctx context.Context, ids []string) {
	t := time.NewTicker(lookRefreshEach)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		for _, id := range ids {
			c, cancel := context.WithTimeout(ctx, botTimeout)
			s.refreshLook(c, id)
			cancel()
		}
	}
}
