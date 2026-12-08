// Package server is Hermelien's HTTP side: the PWA's static files, the client
// WebSocket (cursor sync, live deltas, idempotent sends), history paging and
// the QA metrics endpoint. It drives each agent's Hermes events through the
// translator into the journal and fans them out to clients.
package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"hermelien/internal/auth"
	"hermelien/internal/hermes"
	"hermelien/internal/journal"
	"hermelien/internal/protocol"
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

	// AgentInfo describes the agents (name, title, avatar) by id, as the
	// initial looks (read once by New). Agents without an entry are shown by id.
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
	agents map[string]*agent // by agent id
	j      *journal.Journal
	hub    *hub      // journal writes and fan-out
	idx    *msgIndex // what is journaled (read model)
	log    *slog.Logger
	mux    *http.ServeMux

	ctx    context.Context // lives until Run returns
	cancel context.CancelFunc
	wg     sync.WaitGroup // background submits

	initSnap protocol.Snapshot

	answers *claims // answer and queueAction frames, handled once per clientId

	etags sync.Map // static file name -> ETag (files without a mod time)

	looks looks // agent names, colours and pictures; Config is read-only after New

	metricsMu sync.Mutex
	metrics   []metricsBatch // oldest first
	metricsN  int            // samples in metrics
}

// New returns a server for agents over journal j.
func New(cfg Config, ports map[string]AgentPort, j *journal.Journal) *Server {
	log := cfg.Logger
	if log == nil {
		log = slog.Default()
	}
	if cfg.Static == nil && cfg.StaticDir != "" {
		cfg.Static = os.DirFS(cfg.StaticDir)
	}
	idx := newMsgIndex()
	s := &Server{cfg: cfg, agents: map[string]*agent{}, j: j, log: log, hub: newHub(j, log, idx), idx: idx, answers: newClaims()}
	for id, port := range ports {
		if port != nil {
			s.agents[id] = newAgent(id, port)
		}
	}
	s.looks.seed(cfg, s.agents)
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
		a := s.agents[id]
		if !s.hasMessagesFor(id) {
			wg.Add(1)
			go func() { defer wg.Done(); s.backfill(s.ctx, a) }()
		}
		wg.Add(1)
		go func() { defer wg.Done(); s.pump(s.ctx, a) }()
		wg.Add(1)
		go func() { defer wg.Done(); s.refreshTasks(s.ctx, a) }()
	}
	if s.cfg.Bots != nil {
		wg.Add(1)
		go func() { defer wg.Done(); s.lookLoop(s.ctx, ids) }()
	}
	<-s.ctx.Done()
	wg.Wait()
	return ctx.Err()
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// ---- seeding (perf tests) ----------------------------------------------------

// Seed journals n synthetic messages for agentID (perf tests with a fake
// gateway). It does nothing if the journal already holds them.
func (s *Server) Seed(agentID string, n int) error {
	if n <= 0 || s.idx.hasMessage("seed:0") {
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
