// Package server is Hermelien's HTTP side: the PWA's static files, the client
// WebSocket (cursor sync, live deltas, idempotent sends), history paging and
// the QA metrics endpoint. It drives each agent's Hermes events through the
// translator into the journal and fans them out to clients.
package server

import (
	"context"
	"io/fs"
	"log/slog"
	"net/http"
	"sort"
	"sync"
	"time"

	"hermelien/internal/auth"
	"hermelien/internal/hermes"
	"hermelien/internal/httpx"
	"hermelien/internal/journal"
	"hermelien/internal/protocol"
	"hermelien/internal/update"
)

// AgentPort is what the server needs from an agent connection
// (*hermes.Agent implements it).
type AgentPort interface {
	// Every chat action takes the chat first: "" is the Bot Chat.
	Submit(ctx context.Context, chat, text, key string) (hermes.SubmitResult, error)
	History(ctx context.Context, chat, before string, limit int) ([]hermes.RawMessage, error)
	Events() <-chan hermes.Event
	BotChatID() string

	// Prompts and background work (actions.go).
	Answer(ctx context.Context, chat string, ans hermes.Answer) (hermes.AnswerResult, error)
	Subagents(ctx context.Context, chat string) ([]hermes.Subagent, error)
	StopSubagent(ctx context.Context, chat, id string) error
	SteerSubagent(ctx context.Context, chat, id, text string) (queued bool, err error)
	Processes(ctx context.Context, chat string) ([]hermes.Process, error)
	StopProcess(ctx context.Context, chat, id string) error
	StopTurn(ctx context.Context, chat string, generation int64) error

	// Waiting messages in Hermes's queue (actions.go).
	CancelQueued(ctx context.Context, chat, admissionID string) (hermes.QueueResult, error)
	SteerQueued(ctx context.Context, chat, admissionID string) (hermes.QueueResult, error)

	// SessionTitle is a stored session's title ("" when unknown), for
	// @session refs (titles.go).
	SessionTitle(ctx context.Context, id string) (string, error)

	// Chats besides the Bot Chat: holding them open (chats.go), and the
	// catalog (sessions.go, history.go).
	OpenChat(ctx context.Context, sid string) error
	CloseChat(ctx context.Context, sid string) error
	OpenChats() []string
	Sessions(ctx context.Context, q hermes.SessionQuery) (hermes.SessionPage, error)
	SessionTranscript(ctx context.Context, sid, before string, limit int) ([]hermes.RawMessage, error)
	ArchiveSession(ctx context.Context, sid string, archived bool, requestID string) error
	// CreateChat creates a new (untitled) chat and returns its id;
	// requestID is its idempotency key.
	CreateChat(ctx context.Context, requestID string) (string, error)
}

// Config configures a Server.
type Config struct {
	// Static is the built PWA (web/dist): the embedded copy, or os.DirFS of a
	// directory (read on every request, so a rebuild is live at once).
	Static fs.FS
	QA     bool // enables /debug/metrics and /debug/scenario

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
	Auth *auth.Auth
	// Push turns Web Push on (GET /api/push, PUT and DELETE
	// /api/push/subscription); nil: push is off and those answer 404.
	Push   *PushConfig
	Logger *slog.Logger
}

const (
	backfillMessages = 200
	historyDefault   = 50
	historyMax       = 200
	historyTimeout   = 30 * time.Second
	historySeekPages = 10
	taskRefreshEvery = 15 * time.Second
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
	wg     sync.WaitGroup // background work Run waits for (see spawn)
	// spawnMu guards stopped: once Run waits on wg, spawn adds nothing.
	spawnMu sync.Mutex
	stopped bool

	initSnap protocol.Snapshot

	claims *claims // answer and queueAction frames, handled once per clientId

	chats *chatSubs // the open chats besides the Bot Chats, following what devices view

	looks looks // agent names, colours and pictures; Config is read-only after New

	notifier *notifier // decides pushes; nil when push is off
}

// New returns a server for agents over journal j.
func New(cfg Config, ports map[string]AgentPort, j *journal.Journal) *Server {
	log := cfg.Logger
	if log == nil {
		log = slog.Default()
	}
	idx := newMsgIndex()
	s := &Server{cfg: cfg, agents: map[string]*agent{}, j: j, log: log, hub: newHub(j, log, idx), idx: idx, claims: newClaims()}
	for id, port := range ports {
		if port != nil {
			s.agents[id] = newAgent(id, port)
		}
	}
	s.looks.seed(cfg, s.agents)
	s.chats = newChatSubs(s)
	s.ctx, s.cancel = context.WithCancel(context.Background())
	snap, err := s.hub.load()
	if err != nil {
		log.Error("reading the journal failed", "err", err)
	}
	s.initSnap = snap
	if cfg.Push != nil {
		s.notifier = newNotifier(snap, func(id string) string { return s.looks.get(id).Name }, log)
		s.notifier.sentHere = func(m protocol.Message) bool { return m.ClientID != "" && s.idx.sentHere(m.ClientID) }
		s.hub.notify = func(events []protocol.Event, p presence) { s.notifier.observe(events, p) }
	}

	s.mux = http.NewServeMux()
	s.mux.HandleFunc("GET /ws", s.serveWS)
	s.mux.HandleFunc("GET /api/history", s.serveHistory)
	s.mux.HandleFunc("GET /api/sessions/title", s.serveSessionTitle)
	s.mux.HandleFunc("GET /api/agents/{id}/sessions", s.serveSessions)
	s.mux.HandleFunc("POST /api/agents/{id}/sessions", s.serveCreateChat)
	s.mux.HandleFunc("POST /api/agents/{id}/sessions/{sid}/archive", s.serveArchive)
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
	if cfg.Push != nil {
		s.mux.HandleFunc("GET /api/push", s.servePushKey)
		s.mux.HandleFunc("PUT /api/push/subscription", s.putPushSubscription)
		s.mux.HandleFunc("DELETE /api/push/subscription", s.deletePushSubscription)
	}
	s.mux.HandleFunc("GET /api/version", s.serveVersion)
	s.mux.HandleFunc("POST /api/upgrade", s.serveUpgrade)
	s.mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "Not found."})
	})
	if cfg.QA {
		newQAHandler().mount(s.mux)
	}
	s.mux.HandleFunc("/debug/", http.NotFound)
	s.mux.Handle("/", &staticHandler{fs: cfg.Static, log: log})
	return s
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.hostAllowed(r.Host) {
		httpx.WriteJSON(w, http.StatusForbidden, map[string]string{"error": "Unknown host."})
		return
	}
	if unsafeMethod(r.Method) && !s.sameOrigin(r) {
		httpx.WriteJSON(w, http.StatusForbidden, map[string]string{"error": "Cross-origin request refused."})
		return
	}
	if s.cfg.Auth != nil && needsSession(r.URL.Path) && !s.cfg.Auth.Valid(w, r) {
		// /ws too: refused before the WebSocket upgrade.
		httpx.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "Log in to Hermelien first."})
		return
	}
	s.mux.ServeHTTP(w, r)
}

// spawn runs fn in the background, tracked by wg, and reports whether it
// did: once Run stops (it then waits on wg) it runs nothing, so no Add races
// that Wait.
func (s *Server) spawn(fn func()) bool {
	s.spawnMu.Lock()
	defer s.spawnMu.Unlock()
	if s.stopped {
		return false
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		fn()
	}()
	return true
}

// Run journals the agents, backfills empty chats from Hermes history, and
// translates every agent's events into the journal until ctx ends.
func (s *Server) Run(ctx context.Context) error {
	defer s.wg.Wait()
	defer func() {
		s.spawnMu.Lock()
		s.stopped = true
		s.spawnMu.Unlock()
	}()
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
	if s.notifier != nil {
		wg.Add(1)
		go func() { defer wg.Done(); s.pushLoop(s.ctx) }()
	}
	if s.cfg.Bots != nil {
		wg.Add(1)
		go func() { defer wg.Done(); s.lookLoop(s.ctx, ids) }()
	}
	<-s.ctx.Done()
	wg.Wait()
	return ctx.Err()
}
