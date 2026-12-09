package server

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"time"
	"unicode/utf8"

	"hermelien/internal/hermes"
	"hermelien/internal/httpx"
	"hermelien/internal/protocol"
	"hermelien/internal/translate"
)

// The sessions REST endpoints: an agent's chats, and archiving one.

const (
	sessionsTimeout = 30 * time.Second
	sessionsMax     = 200
	// maxRequestID is the longest create requestId Hermes takes.
	maxRequestID = 256
)

// serveSessions answers GET /api/agents/{id}/sessions?q=&cursor=&limit=
// with a page of the agent's chats (protocol.SessionPage), the Bot Chat
// first on the first page. Open and Running follow the subscription set: a
// chat is open while the server holds it, and running while its status
// line is not idle.
func (s *Server) serveSessions(w http.ResponseWriter, r *http.Request) {
	a := s.agents[r.PathValue("id")]
	if a == nil {
		httpx.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "Unknown agent."})
		return
	}
	q := r.URL.Query()
	limit := 0
	if v, err := strconv.Atoi(q.Get("limit")); err == nil && v > 0 {
		limit = min(v, sessionsMax)
	}
	ctx, cancel := context.WithTimeout(r.Context(), sessionsTimeout)
	defer cancel()
	page, err := a.port.Sessions(ctx, hermes.SessionQuery{Query: q.Get("q"), Cursor: q.Get("cursor"), Limit: limit})
	if err != nil {
		s.log.Warn("sessions from hermes failed", "agent", a.id, "err", err)
		httpx.WriteJSON(w, http.StatusBadGateway, map[string]string{"error": errCopyUnreachable})
		return
	}
	s.chats.noteSessions(a.id, page.Sessions)
	out := protocol.SessionPage{Sessions: make([]protocol.SessionSummary, 0, len(page.Sessions))}
	for _, sum := range page.Sessions {
		sid := ""
		if !sum.Home {
			sid = s.chatID(a, sum.ID)
		}
		open := sid == "" || s.chats.isOpen(a.id, sid)
		busy := open && s.idx.status(protocol.ChatKey(a.id, sid)) != translate.StatusIdle
		out.Sessions = append(out.Sessions, protocol.SessionSummary{
			ID:           sum.ID,
			Title:        sum.Title,
			Preview:      cmp.Or(sum.Preview, sum.LastReply),
			Source:       sum.Source,
			LastActiveAt: sum.LastActiveAt,
			Messages:     sum.Messages,
			Running:      sum.Running || busy,
			Home:         sid == "",
			Open:         open,
			ReadOnly:     sum.ReadOnly && sid != "",
		})
	}
	if page.Next != "" {
		next := page.Next
		out.Next = &next
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

// serveArchive answers POST /api/agents/{id}/sessions/{sid}/archive
// {archived, requestId}: 204 once Hermes did it, 409 for the Bot Chat and
// for a chat whose turn runs, 502 when Hermes can't be reached. An open
// chat is closed first (by Hermes; its prompts expire here, and other
// devices viewing it are told chatClosed{archived}).
func (s *Server) serveArchive(w http.ResponseWriter, r *http.Request) {
	a := s.agents[r.PathValue("id")]
	if a == nil {
		httpx.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "Unknown agent."})
		return
	}
	var body struct {
		Archived  *bool  `json:"archived"`
		RequestID string `json:"requestId"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&body); err != nil || body.Archived == nil {
		httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "Bad request."})
		return
	}
	sid := s.chatID(a, r.PathValue("sid"))
	if sid == "" {
		httpx.WriteJSON(w, http.StatusConflict, map[string]string{"error": "The Bot Chat can't be archived."})
		return
	}
	if s.chats.isOpen(a.id, sid) && s.idx.status(protocol.ChatKey(a.id, sid)) != translate.StatusIdle {
		httpx.WriteJSON(w, http.StatusConflict, map[string]string{"error": errCopyArchiveRunning})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), sessionsTimeout)
	defer cancel()
	err := a.port.ArchiveSession(ctx, sid, *body.Archived, body.RequestID)
	switch {
	case errors.Is(err, hermes.ErrHomeChat):
		httpx.WriteJSON(w, http.StatusConflict, map[string]string{"error": "The Bot Chat can't be archived."})
		return
	case errors.Is(err, hermes.ErrChatRunning):
		httpx.WriteJSON(w, http.StatusConflict, map[string]string{"error": errCopyArchiveRunning})
		return
	}
	// Hermes closes an open chat before it archives it.
	if !slices.Contains(a.port.OpenChats(), sid) {
		reason := protocol.ChatArchived
		if err != nil {
			reason = protocol.ChatUnreachable
		}
		s.chatClosedByAgent(a, sid, reason)
	}
	if err != nil {
		s.log.Warn("archiving a chat failed", "agent", a.id, "err", err)
		httpx.WriteJSON(w, http.StatusBadGateway, map[string]string{"error": errCopyUnreachable})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// serveCreateChat answers POST /api/agents/{id}/sessions {requestId} with
// 201 {id}: a new chat, created in Hermes (untitled: Hermes titles it from
// its first message). requestId is passed on as the create's idempotency
// key (at most maxRequestID characters, else 400), so a retried POST gets
// the same chat. It is refused (409, before anything is created) when it
// couldn't be opened, every open chat being viewed or busy; 502 when
// Hermes can't be reached. The new chat is known
// writable, so its first send needs no lookup (Hermes may not list it
// before its first message).
func (s *Server) serveCreateChat(w http.ResponseWriter, r *http.Request) {
	a := s.agents[r.PathValue("id")]
	if a == nil {
		httpx.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "Unknown agent."})
		return
	}
	var body struct {
		RequestID string `json:"requestId"`
	}
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&body)
	// Hermes takes a request_id of at most 256 characters.
	if err != nil && !errors.Is(err, io.EOF) || utf8.RuneCountInString(body.RequestID) > maxRequestID {
		httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "Bad request."})
		return
	}
	if s.chats.full(a.id) {
		httpx.WriteJSON(w, http.StatusConflict, map[string]string{"error": errCopyChatLimit})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), sessionsTimeout)
	defer cancel()
	sid, err := a.port.CreateChat(ctx, body.RequestID)
	if err != nil {
		s.log.Warn("creating a chat failed", "agent", a.id, "err", err)
		httpx.WriteJSON(w, http.StatusBadGateway, map[string]string{"error": errCopyUnreachable})
		return
	}
	s.chats.noteCreated(a.id, sid)
	s.chats.sessionsChanged(a.id)
	httpx.WriteJSON(w, http.StatusCreated, map[string]string{"id": sid})
}

const errCopyArchiveRunning = "It's still working. Try again when it's done."
