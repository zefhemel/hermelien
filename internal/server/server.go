// Package server is Hermelien's HTTP side: the PWA's static files, the client
// WebSocket (cursor sync, live deltas, idempotent sends), history paging and
// the QA metrics endpoint. It drives each agent's Hermes events through the
// translator into the journal and fans them out to clients.
package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"mime"
	"net/http"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"hermelien/internal/auth"
	"hermelien/internal/hermes"
	"hermelien/internal/journal"
	"hermelien/internal/protocol"
	"hermelien/internal/translate"
	"hermelien/internal/update"
)

// AgentPort is what the server needs from an agent connection
// (*hermes.Agent implements it).
type AgentPort interface {
	Submit(ctx context.Context, text, key string) (hermes.SubmitResult, error)
	History(ctx context.Context, before string, limit int) ([]hermes.RawMessage, error)
	Events() <-chan hermes.Event
	BotChatID() string

	// Prompts and background work (actions.go).
	Answer(ctx context.Context, ans hermes.Answer) (hermes.AnswerResult, error)
	Subagents(ctx context.Context) ([]hermes.Subagent, error)
	StopSubagent(ctx context.Context, id string) error
	SteerSubagent(ctx context.Context, id, text string) (queued bool, err error)
	Processes(ctx context.Context) ([]hermes.Process, error)
	StopProcess(ctx context.Context, id string) error
	StopTurn(ctx context.Context, generation int64) error

	// Waiting messages in Hermes's queue (actions.go).
	CancelQueued(ctx context.Context, admissionID string) (hermes.QueueResult, error)
	SteerQueued(ctx context.Context, admissionID string) (hermes.QueueResult, error)
}

// Config configures a Server.
type Config struct {
	Addr string
	// Static is the built PWA (web/dist): the embedded copy, or os.DirFS of a
	// directory (read on every request, so a rebuild is live at once).
	Static fs.FS
	// StaticDir, when Static is nil, serves this directory (os.DirFS).
	StaticDir string
	QA        bool // enables /debug/metrics

	// AgentInfo describes the agents (name, title, avatar) by id. Agents
	// without an entry are shown by id.
	AgentInfo map[string]protocol.Agent
	// AgentAvatars are the agents' pictures by id, served at Avatar.URL.
	AgentAvatars map[string]Avatar
	// Bots edits the agents' bot settings; nil disables the settings API.
	Bots BotEditor
	// OriginPatterns are extra hosts allowed to open /ws cross-origin (see
	// websocket.AcceptOptions); same-origin is always allowed.
	OriginPatterns []string
	// AllowedHosts are extra Host header patterns (path.Match, with or
	// without a port) this server answers to. Loopback names, IP literals,
	// *.localhost, *.ts.net (Tailscale Serve) and OriginPatterns always are;
	// any other Host is refused, so a hostile page whose name rebinds to
	// 127.0.0.1 can't talk to the server (DNS rebinding).
	AllowedHosts []string
	// Updates serves /api/version and /api/upgrade; nil reports a dev build
	// and turns upgrades off.
	Updates *update.Checker
	// TaskRefresh is how often running subagents and background processes
	// are checked with Hermes (0: every 15 s).
	TaskRefresh time.Duration
	// Auth, when set, requires a login session for /ws, /api/* (except
	// login, logout and session) and /debug/*. The PWA's static files stay
	// public: the app shell shows the login form.
	Auth   *auth.Auth
	Logger *slog.Logger
}

const (
	backfillMessages = 200
	historyDefault   = 50
	historyMax       = 200
	historyTimeout   = 30 * time.Second
	historySeekPages = 10
	taskRefreshEvery = 15 * time.Second
	metricsRing      = 10000 // samples kept by /debug/metrics
	metricsMaxBody   = 1 << 20
)

// Server serves Hermelien. Create it with New, start the agent pumps with
// Run, and serve HTTP with ServeHTTP.
type Server struct {
	cfg    Config
	agents map[string]AgentPort
	j      *journal.Journal
	hub    *hub
	log    *slog.Logger
	mux    *http.ServeMux

	ctx    context.Context // lives until Run returns
	cancel context.CancelFunc
	wg     sync.WaitGroup // background submits

	initSnap protocol.Snapshot

	// rt is each agent's translator (by agent id).
	rt map[string]*agentRT

	answersMu sync.Mutex
	answers   map[string]*answerClaim // answer frames by clientId
	answerIDs []string                // clientIds of answers, oldest first (bounds the map)

	etags sync.Map // static file name -> ETag (files without a mod time)

	lookMu sync.RWMutex // guards cfg.AgentInfo and cfg.AgentAvatars after startup

	metricsMu sync.Mutex
	metrics   []metricsBatch // oldest first
	metricsN  int            // samples in metrics
}

// New returns a server for agents over journal j.
func New(cfg Config, agents map[string]AgentPort, j *journal.Journal) *Server {
	if agents == nil {
		agents = map[string]AgentPort{}
	}
	log := cfg.Logger
	if log == nil {
		log = slog.Default()
	}
	if cfg.Static == nil && cfg.StaticDir != "" {
		cfg.Static = os.DirFS(cfg.StaticDir)
	}
	s := &Server{cfg: cfg, agents: agents, j: j, log: log, hub: newHub(j, log), rt: map[string]*agentRT{}, answers: map[string]*answerClaim{}}
	for id := range agents {
		s.rt[id] = newAgentRT(id)
	}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	snap, err := s.hub.load()
	if err != nil {
		log.Error("reading the journal failed", "err", err)
	}
	s.initSnap = snap

	s.mux = http.NewServeMux()
	s.mux.HandleFunc("GET /ws", s.serveWS)
	s.mux.HandleFunc("GET /api/history", s.serveHistory)
	s.mux.HandleFunc("GET /api/agents/{id}/avatar", s.serveAvatar)
	s.mux.HandleFunc("GET /api/agents/{id}/settings", s.getBotSettings)
	s.mux.HandleFunc("PATCH /api/agents/{id}/settings", s.patchBotSettings)
	s.mux.HandleFunc("PUT /api/agents/{id}/picture", s.putBotPicture)
	s.mux.HandleFunc("DELETE /api/agents/{id}/picture", s.putBotPicture)
	s.mux.HandleFunc("GET /api/session", cfg.Auth.ServeSession)
	if cfg.Auth != nil {
		s.mux.HandleFunc("POST /api/login", cfg.Auth.ServeLogin)
		s.mux.HandleFunc("POST /api/logout", cfg.Auth.ServeLogout)
	}
	s.mux.HandleFunc("GET /api/version", s.serveVersion)
	s.mux.HandleFunc("POST /api/upgrade", s.serveUpgrade)
	s.mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Not found."})
	})
	if cfg.QA {
		s.mux.HandleFunc("POST /debug/metrics", s.postMetrics)
		s.mux.HandleFunc("GET /debug/metrics", s.getMetrics)
		s.mux.HandleFunc("GET /debug/metrics/summary", s.getMetricsSummary)
		qs := &qaScenario{}
		s.mux.HandleFunc("PUT /debug/scenario", qs.put)
		s.mux.HandleFunc("GET /debug/scenario", qs.get)
	}
	s.mux.HandleFunc("/debug/", http.NotFound)
	s.mux.HandleFunc("/", s.serveStatic)
	return s
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.hostAllowed(r.Host) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Unknown host."})
		return
	}
	if unsafeMethod(r.Method) && !s.sameOrigin(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Cross-origin request refused."})
		return
	}
	if s.cfg.Auth != nil && needsSession(r.URL.Path) && !s.cfg.Auth.Valid(w, r) {
		// /ws too: refused before the WebSocket upgrade.
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Log in to Hermelien first."})
		return
	}
	s.mux.ServeHTTP(w, r)
}

// Run journals the agents, backfills empty chats from Hermes history, and
// translates every agent's events into the journal until ctx ends.
func (s *Server) Run(ctx context.Context) error {
	defer s.wg.Wait()
	defer s.cancel()
	stop := context.AfterFunc(ctx, s.cancel)
	defer stop()

	if err := s.startup(); err != nil {
		s.log.Error("journal startup writes failed", "err", err)
	}
	ids := make([]string, 0, len(s.agents))
	for id := range s.agents {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var wg sync.WaitGroup
	for _, id := range ids {
		port := s.agents[id]
		if !s.hasMessagesFor(id) {
			wg.Add(1)
			go func() { defer wg.Done(); s.backfill(s.ctx, id, port) }()
		}
		wg.Add(1)
		go func() { defer wg.Done(); s.pump(s.ctx, id, port) }()
		wg.Add(1)
		go func() { defer wg.Done(); s.refreshTasks(s.ctx, id, port) }()
	}
	if s.cfg.Bots != nil {
		wg.Add(1)
		go func() { defer wg.Done(); s.lookLoop(s.ctx, ids) }()
	}
	<-s.ctx.Done()
	wg.Wait()
	return ctx.Err()
}

// startup journals each agent's info and settles what a previous run left
// in flight: the status line is reset, and replies that were still streaming
// when it stopped are marked failed (their deltas were never journaled).
func (s *Server) startup() error {
	snap := s.initSnap
	have := map[string]protocol.Agent{}
	for _, a := range snap.Agents {
		have[a.ID] = a
	}
	var events []protocol.Event
	ids := make([]string, 0, len(s.agents))
	for id := range s.agents {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		want := s.cfg.AgentInfo[id]
		want.ID = id
		if want.Name == "" {
			want.Name = id
		}
		want.Status, want.Unread = "", 0
		got, ok := have[id]
		if !ok || got.Name != want.Name || got.Title != want.Title || got.Avatar != want.Avatar || got.Color != want.Color || got.Shape != want.Shape {
			events = append(events, protocol.AgentUpserted(want))
		} else if got.Status != "" {
			events = append(events, protocol.AgentStatus(id, ""))
		}
	}
	for _, m := range snap.Messages {
		if m.State == protocol.StateStreaming {
			m.State = protocol.StateFailed
			events = append(events, protocol.MessageUpserted(m))
		}
	}
	// Open prompts and running tasks: the translators pick them up again
	// (the next resume settles the prompts; turn tasks end here).
	for _, id := range ids {
		events = append(events, s.rt[id].tr.Restore(snap.Prompts, snap.Tasks)...)
	}
	_, err := s.hub.append(events...)
	return err
}

func (s *Server) hasMessagesFor(agentID string) bool {
	s.hub.mu.Lock()
	defer s.hub.mu.Unlock()
	return s.hub.agentMsgs[agentID] > 0
}

// pump translates one agent's Hermes events into journaled events and live
// deltas.
func (s *Server) pump(ctx context.Context, agentID string, port AgentPort) {
	rt := s.rt[agentID]
	events := port.Events()
	for {
		var ev hermes.Event
		var ok bool
		select {
		case ev, ok = <-events:
		case <-ctx.Done():
			return
		}
		if !ok {
			return
		}
		if ev.Kind == hermes.KindResync {
			s.log.Warn("hermes events may have been missed; reconciling with the transcript", "agent", agentID)
			s.reconcileLater(agentID, port, s.gapAt(agentID, nil))
			continue
		}
		if ev.Kind == hermes.KindOpenPrompts && ev.Gap {
			// The first resume since start, or one after a resync: what
			// happened in between was not replayed.
			s.reconcileLater(agentID, port, s.gapAt(agentID, &ev))
		}
		rt.mu.Lock()
		evs, live := rt.tr.Apply(ev)
		evs = s.mergeUserMessages(evs, rt.tr.SentAt)
		if len(evs) > 0 {
			if _, err := s.hub.append(evs...); err != nil {
				s.log.Error("journal append failed", "agent", agentID, "err", err)
			}
		}
		if ev.Kind == hermes.KindOpenPrompts && ev.Gap {
			s.journalLocked(agentID, s.settleStaleWaiting(agentID, ev.Pending))
		}
		for _, l := range live {
			s.hub.live(l)
		}
		rt.mu.Unlock()
	}
}

// reconcileMessages is how many of the latest transcript messages a
// reconcile reads.
const reconcileMessages = 50

// gap is what was known when events went missing (see reconcile).
type gap struct {
	// open are the replies streaming at the gap.
	open []translate.OpenTurn
	// resumed: the session's state at the resume after the gap (nil for a
	// resync without a resume).
	resumed *hermes.Event
}

// gapAt captures the replies streaming at a gap; call it from pump, before
// later events close them.
func (s *Server) gapAt(agentID string, resumed *hermes.Event) gap {
	return gap{open: s.rt[agentID].tr.OpenTurns(), resumed: resumed}
}

// reconcileLater runs reconcile in the background (it reads the transcript
// from Hermes, so it must not hold up the event pump), one at a time per
// agent.
func (s *Server) reconcileLater(agentID string, port AgentPort, g gap) {
	rt := s.rt[agentID]
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		rt.reconcileMu.Lock()
		defer rt.reconcileMu.Unlock()
		s.reconcile(s.ctx, agentID, port, g)
	}()
}

// reconcile brings the journal up to date with the Bot Chat's transcript
// after events were missed (the replay ring moved on, the replay epoch
// changed, Hermelien was not running): docs/hermes-protocol-notes.md row 7,
// "refetch via session.transcript instead of replaying".
//
//   - A reply that was streaming at the gap and is finished in the
//     transcript (a newer assistant message that starts with what streamed)
//     completes with its final text. One the session no longer runs nor
//     queues, and that the transcript lacks, fails.
//   - The transcript is read as turns: a user message and the assistant
//     messages after it. A user message the journal lacks (a prompt typed
//     in Hermes Desktop or the CLI during the gap) is journaled, under its
//     transcript id, with its replies. So are the replies of a journaled
//     prompt that has no finished reply in the journal (its reply came
//     during the gap). Replies of a turn the journal has are not: the
//     transcript splits a reply around its tool calls, the journal does not.
func (s *Server) reconcile(ctx context.Context, agentID string, port AgentPort, g gap) {
	if !s.hasMessagesFor(agentID) {
		return // an empty chat is backfilled instead
	}
	hctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	raw, err := port.History(hctx, "", reconcileMessages)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			s.log.Warn("reconciling with the transcript failed", "agent", agentID, "err", err)
		}
		return
	}
	rows := translate.FromHistory(agentID, raw)
	used := make([]bool, len(rows))

	rt := s.rt[agentID]
	rt.mu.Lock()
	defer rt.mu.Unlock()
	var events []protocol.Event
	pending := map[string]bool{}
	if g.resumed != nil {
		for _, adm := range g.resumed.Pending {
			pending[adm.AdmissionID] = true
		}
	}
	for _, t := range g.open {
		if pending[t.AdmissionID] {
			continue // still running or queued: its events keep coming
		}
		found := -1
		prefix := strings.TrimSpace(t.Text)
		for i, m := range rows {
			if !used[i] && m.Role == protocol.RoleAgent && !m.CreatedAt.Before(t.CreatedAt.Add(-2*time.Second)) &&
				strings.HasPrefix(strings.TrimSpace(m.Text), prefix) {
				found = i
				break
			}
		}
		switch {
		case found >= 0:
			used[found] = true
			events = append(events, rt.tr.Settle(t.AdmissionID, rows[found].Text)...)
		case g.resumed != nil:
			events = append(events, rt.tr.Abandon(t.AdmissionID)...)
		}
	}
	// Journal the settled replies first: they count as the journal's below.
	s.journalLocked(agentID, events)
	n := len(events)
	events = nil

	snap, err := s.j.Snapshot(snapshotPerAgent)
	if err != nil {
		s.log.Error("reading the journal failed", "err", err)
		return
	}
	var users, replies []time.Time // journaled, by CreatedAt
	for _, m := range snap.Messages {
		if m.AgentID != agentID {
			continue
		}
		switch {
		case m.Role == protocol.RoleUser:
			// Only messages that were sent bound a turn: a waiting or
			// cancelled one (in Hermes's queue, or never run) would split
			// the window of the turn it sits in.
			if m.State == protocol.StateComplete || m.State == protocol.StateFailed {
				users = append(users, m.CreatedAt)
			}
		case m.State != protocol.StateStreaming:
			replies = append(replies, m.CreatedAt)
		}
	}
	// answered reports whether a finished reply is journaled after the user
	// message journaled at u and before the next journaled user message.
	answered := func(u time.Time) bool {
		next := time.Time{}
		for _, t := range users {
			if t.After(u) && (next.IsZero() || t.Before(next)) {
				next = t
			}
		}
		for _, t := range replies {
			if !t.Before(u) && (next.IsZero() || t.Before(next)) {
				return true
			}
		}
		return false
	}
	known := false // the current turn's replies are journaled
	inTurn := false
	for i, m := range rows {
		if m.Role == protocol.RoleUser {
			inTurn = true
			id := m.ID
			if m.ClientID != "" {
				if as := s.hub.journaledAs(m.ClientID); as != "" {
					id = as
				}
			}
			at, ok := s.hub.messageTime(id)
			if !ok {
				events = append(events, protocol.MessageUpserted(m))
				known = false
				continue
			}
			known = answered(at)
			continue
		}
		// An assistant message older than the window's first prompt
		// belongs to a turn the journal had long before the gap.
		if used[i] || !inTurn || known || s.hub.hasMessage(m.ID) || s.hub.knownReply(agentID, m.Text) {
			continue
		}
		events = append(events, protocol.MessageUpserted(m))
	}
	s.journalLocked(agentID, events)
	if n += len(events); n > 0 {
		s.log.Info("reconciled the chat with the transcript", "agent", agentID, "events", n)
	}
}

// mergeUserMessages passes on the translator's user message upserts that
// change what is journaled (see hub.mergeUser). The translator reports every
// prompt Hermes lists as pending, Hermelien's own sends too, which were
// journaled (under the same id) before they were submitted: their state
// changes (queued, steering, started, cancelled) are journaled, repeats are
// not.
func (s *Server) mergeUserMessages(evs []protocol.Event, sentAt func(id string) (time.Time, bool)) []protocol.Event {
	out := evs[:0]
	for _, e := range evs {
		if e.Type == protocol.TypeMessageUpserted {
			if v, err := e.Decode(); err == nil {
				if m, ok := v.(protocol.Message); ok && m.Role == protocol.RoleUser {
					at, sent := sentAt(m.ID)
					merged, keep := s.hub.mergeUser(m, at, sent)
					if !keep {
						continue
					}
					e = protocol.MessageUpserted(merged)
				}
			}
		}
		out = append(out, e)
	}
	return out
}

// settleStaleWaiting completes the journaled waiting messages (queued or
// steering) that a resume after a gap no longer lists as pending: they ran
// (or were steered in) while events were missed, say while Hermelien was
// down, when no translator followed them. As the translator does for the
// ones it follows, a message gone across a gap counts as sent. Call after
// the resume's own events are journaled, with the agent's agentRT.mu held.
func (s *Server) settleStaleWaiting(agentID string, pending []hermes.PendingAdmission) []protocol.Event {
	listed := map[string]bool{}
	for _, p := range pending {
		if p.InputID != "" {
			listed[p.InputID] = true
		}
	}
	var events []protocol.Event
	for _, m := range s.hub.staleWaiting(agentID, listed) {
		m.State, m.CanSteer = protocol.StateComplete, false
		events = append(events, protocol.MessageUpserted(m))
	}
	return events
}

// backfill journals the latest Bot Chat messages of an agent whose chat is
// empty in the journal (first run).
func (s *Server) backfill(ctx context.Context, agentID string, port AgentPort) {
	delay := time.Second
	for attempt := 1; ; attempt++ {
		hctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		raw, err := port.History(hctx, "", backfillMessages)
		cancel()
		if err == nil {
			var events []protocol.Event
			for _, m := range s.filterHistory(translate.FromHistory(agentID, raw)) {
				if !s.hub.hasMessage(m.ID) {
					events = append(events, protocol.MessageUpserted(m))
				}
			}
			if _, err := s.hub.append(events...); err != nil {
				s.log.Error("journal backfill failed", "agent", agentID, "err", err)
			} else if len(events) > 0 {
				s.log.Info("backfilled chat history", "agent", agentID, "messages", len(events))
			}
			return
		}
		if ctx.Err() != nil {
			return
		}
		if attempt >= 3 {
			s.log.Warn("backfilling chat history failed; continuing without it", "agent", agentID, "err", err)
			return
		}
		t := time.NewTimer(delay)
		select {
		case <-t.C:
		case <-ctx.Done():
			t.Stop()
			return
		}
		delay *= 4
	}
}

// filterHistory drops transcript copies of user messages Hermelien journaled
// under another id (its own sends, "u:"+clientId, matched by clientId =
// submission_id).
func (s *Server) filterHistory(msgs []protocol.Message) []protocol.Message {
	out := msgs[:0]
	for _, m := range msgs {
		if m.Role == protocol.RoleUser && m.ClientID != "" {
			if id := s.hub.journaledAs(m.ClientID); id != "" && id != m.ID {
				continue
			}
		}
		out = append(out, m)
	}
	return out
}

// ---- /api/history ------------------------------------------------------------

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// serveHistory answers GET /api/history?agentId=&before=&limit= with the
// messages older than before (a message id), oldest first, read from Hermes.
func (s *Server) serveHistory(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	agentID, before := q.Get("agentId"), q.Get("before")
	port := s.agents[agentID]
	if port == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Unknown agent."})
		return
	}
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
		t, ok := s.hub.messageTime(before)
		if ok {
			msgs, err = s.historyBefore(ctx, agentID, port, t, limit)
		}
	}
	if err != nil {
		s.log.Warn("history from hermes failed", "agent", agentID, "err", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": errCopyUnreachable})
		return
	}
	if msgs == nil {
		msgs = []protocol.Message{}
	}
	writeJSON(w, http.StatusOK, msgs)
}

func (s *Server) history(ctx context.Context, agentID string, port AgentPort, before string, limit int) ([]protocol.Message, error) {
	raw, err := port.History(ctx, before, limit)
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
		raw, err := port.History(ctx, before, limit)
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

// ---- /debug/metrics (QA only) ------------------------------------------------

// A QA build of the PWA (web/src/qa/metrics.ts) posts batches of samples:
//
//	{"scenario": "...", "ua": "...", "standalone": bool, "samples": [{"k": kind, "t": ms, "v": value, ...}]}
//
// Sample kinds: "vv" (visualViewport height, with "top"), "gap" (composer
// bottom minus visual viewport bottom, px), "scrollY" (window.scrollY),
// "jump" (unexpected list scroll jump, px), "shift" (layout-shift value),
// "longtask" (duration, ms), "frame" (rAF gap over 20 ms, ms) and "i2p"
// (input-to-paint latency of a send, ms). The server keeps the newest
// metricsRing samples.

type metricSample struct {
	K string  `json:"k"`
	V float64 `json:"v"`
}

type metricsBatch struct {
	Scenario string
	Samples  []metricSample
	Raw      json.RawMessage
}

// MetricsSummary is one scenario's numbers in GET /debug/metrics/summary.
type MetricsSummary struct {
	Samples           int     `json:"samples"`
	MaxGapPx          float64 `json:"maxGapPx"`   // max |gap|
	MaxScrollY        float64 `json:"maxScrollY"` // max |scrollY|
	UnexpectedJumps   int     `json:"unexpectedJumps"`
	LayoutShift       float64 `json:"layoutShift"` // sum of layout-shift values
	LongTasks         int     `json:"longTasks"`
	FramesOver20ms    int     `json:"framesOver20ms"`
	P95InputToPaintMs float64 `json:"p95InputToPaintMs"` // nearest rank; 0 without sends
}

func (s *Server) postMetrics(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, metricsMaxBody+1))
	if err != nil || len(body) > metricsMaxBody {
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	var head struct {
		Scenario string         `json:"scenario"`
		Samples  []metricSample `json:"samples"`
	}
	if err := json.Unmarshal(body, &head); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	s.metricsMu.Lock()
	s.metrics = append(s.metrics, metricsBatch{Scenario: head.Scenario, Samples: head.Samples, Raw: body})
	s.metricsN += len(head.Samples)
	drop := 0
	for s.metricsN > metricsRing && drop < len(s.metrics)-1 {
		s.metricsN -= len(s.metrics[drop].Samples)
		drop++
	}
	if drop > 0 {
		s.metrics = append([]metricsBatch(nil), s.metrics[drop:]...)
	}
	s.metricsMu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

// getMetrics answers GET /debug/metrics?scenario= with the posted batches,
// oldest first.
func (s *Server) getMetrics(w http.ResponseWriter, r *http.Request) {
	scenario := r.URL.Query().Get("scenario")
	s.metricsMu.Lock()
	out := []json.RawMessage{}
	for _, b := range s.metrics {
		if scenario == "" || b.Scenario == scenario {
			out = append(out, b.Raw)
		}
	}
	s.metricsMu.Unlock()
	writeJSON(w, http.StatusOK, out)
}

// getMetricsSummary answers GET /debug/metrics/summary?scenario= with a
// MetricsSummary per scenario.
func (s *Server) getMetricsSummary(w http.ResponseWriter, r *http.Request) {
	scenario := r.URL.Query().Get("scenario")
	s.metricsMu.Lock()
	byScenario := map[string][]metricSample{}
	for _, b := range s.metrics {
		if scenario == "" || b.Scenario == scenario {
			byScenario[b.Scenario] = append(byScenario[b.Scenario], b.Samples...)
		}
	}
	s.metricsMu.Unlock()
	out := make(map[string]MetricsSummary, len(byScenario))
	for name, samples := range byScenario {
		out[name] = summarize(samples)
	}
	writeJSON(w, http.StatusOK, out)
}

func summarize(samples []metricSample) MetricsSummary {
	sum := MetricsSummary{Samples: len(samples)}
	var i2p []float64
	abs := func(v float64) float64 {
		if v < 0 {
			return -v
		}
		return v
	}
	for _, x := range samples {
		switch x.K {
		case "gap":
			sum.MaxGapPx = max(sum.MaxGapPx, abs(x.V))
		case "scrollY":
			sum.MaxScrollY = max(sum.MaxScrollY, abs(x.V))
		case "jump":
			sum.UnexpectedJumps++
		case "shift":
			sum.LayoutShift += x.V
		case "longtask":
			sum.LongTasks++
		case "frame":
			sum.FramesOver20ms++
		case "i2p":
			i2p = append(i2p, x.V)
		}
	}
	if len(i2p) > 0 {
		sort.Float64s(i2p)
		rank := int(math.Ceil(0.95 * float64(len(i2p))))
		sum.P95InputToPaintMs = i2p[max(rank, 1)-1]
	}
	return sum
}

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

// serveStatic serves the built PWA from disk (no in-memory caching, so a
// rebuild is live at once). Extensionless paths that accept HTML get
// index.html (client routes); any other missing file is a plain 404, never
// index.html, so a stale chunk fails as a missing script, not a MIME error.
func (s *Server) serveStatic(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	p := path.Clean("/" + r.URL.Path)
	if p == "/" {
		p = "/index.html"
	}
	if s.serveFile(w, r, p) {
		return
	}
	if path.Ext(p) == "" && strings.Contains(r.Header.Get("Accept"), "text/html") && s.serveFile(w, r, "/index.html") {
		return
	}
	http.NotFound(w, r)
}

// serveFile serves the static file at URL path p and reports whether it
// existed. Files without a modification time (the embedded copy) get a
// content-hash ETag instead, so no-cache revalidation still answers 304.
func (s *Server) serveFile(w http.ResponseWriter, r *http.Request, p string) bool {
	if s.cfg.Static == nil {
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
	f, err := s.cfg.Static.Open(name)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			s.log.Warn("static file", "path", p, "err", err)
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
	h := w.Header()
	ext := path.Ext(p)
	ct := contentTypes[ext]
	if ct == "" {
		ct = mime.TypeByExtension(ext)
	}
	if ct != "" {
		h.Set("Content-Type", ct)
	}
	h.Set("X-Content-Type-Options", "nosniff")
	switch {
	case noCacheFiles[p] || ext == ".html":
		h.Set("Cache-Control", "no-cache")
	case strings.HasPrefix(p, "/assets/"):
		h.Set("Cache-Control", "public, max-age=31536000, immutable")
	default:
		h.Set("Cache-Control", "public, max-age=86400")
	}
	if fi.ModTime().IsZero() {
		tag, err := s.etag(name, content)
		if err != nil {
			return false
		}
		h.Set("ETag", tag)
	}
	http.ServeContent(w, r, p, fi.ModTime(), content)
	return true
}

// etag returns a strong ETag of a static file's content, hashed once: files
// without a modification time are the embedded copy, which never changes.
func (s *Server) etag(name string, content io.ReadSeeker) (string, error) {
	if v, ok := s.etags.Load(name); ok {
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
	s.etags.Store(name, tag)
	return tag, nil
}

// ---- seeding (perf tests) ----------------------------------------------------

// Seed journals n synthetic messages for agentID (perf tests with a fake
// gateway). It does nothing if the journal already holds them.
func (s *Server) Seed(agentID string, n int) error {
	if n <= 0 || s.hub.hasMessage("seed:0") {
		return nil
	}
	start := time.Now().Add(-time.Duration(n) * time.Minute).UTC()
	const batch = 1000
	events := make([]protocol.Event, 0, batch)
	for i := 0; i < n; i++ {
		role := protocol.RoleUser
		if i%2 == 1 {
			role = protocol.RoleAgent
		}
		events = append(events, protocol.MessageUpserted(protocol.Message{
			ID:        "seed:" + strconv.Itoa(i),
			AgentID:   agentID,
			Role:      role,
			Text:      seedText(i),
			State:     protocol.StateComplete,
			CreatedAt: start.Add(time.Duration(i) * time.Minute),
		}))
		if len(events) == batch || i == n-1 {
			if _, err := s.hub.append(events...); err != nil {
				return fmt.Errorf("seed: %w", err)
			}
			events = events[:0]
		}
	}
	return nil
}

// seedText varies message length and shape the way a real chat does.
func seedText(i int) string {
	switch i % 7 {
	case 0:
		return fmt.Sprintf("Message %d: short one.", i)
	case 1:
		return fmt.Sprintf("Reply %d. %s", i, strings.Repeat("A sentence of an ordinary answer that wraps over a few lines. ", 1+i%5))
	case 2:
		return fmt.Sprintf("Question %d?", i)
	case 3:
		return fmt.Sprintf("Here is code for %d:\n\n```go\nfunc f%d() int {\n\treturn %d\n}\n```\n\nThat should do it.", i, i, i)
	case 4:
		return fmt.Sprintf("Ok %d", i)
	case 5:
		return fmt.Sprintf("Summary %d:\n\n- first point\n- second point with **bold**\n- third point\n\n| a | b |\n|---|---|\n| %d | %d |", i, i, i*2)
	default:
		return fmt.Sprintf("Thanks! (%d)", i)
	}
}
