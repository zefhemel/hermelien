// Command hermelien is the Hermelien server: it attaches to the local Hermes
// gateway, journals the default agent's Bot Chat, and serves the PWA and its
// sync WebSocket.
//
//	go run ./cmd/hermelien                         # real install, 127.0.0.1:8740
//	go run ./cmd/hermelien --hermes=fake:internal/hermes/testdata/recordings/chat.jsonl --db /tmp/h.db --qa
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"hermelien/internal/auth"
	"hermelien/internal/buildinfo"
	"hermelien/internal/hermes"
	"hermelien/internal/hermes/fakegw"
	"hermelien/internal/journal"
	"hermelien/internal/protocol"
	"hermelien/internal/push"
	"hermelien/internal/server"
	"hermelien/internal/update"
	"hermelien/web"
)

// agentID is the only agent M1 talks to.
const agentID = "default"

const (
	compactEvery = time.Hour
	compactKeep  = 50000
)

// errRestart: run shut down cleanly after installing an update; main execs
// the new binary in this process.
var errRestart = errors.New("restart after upgrade")

func main() {
	var err error
	if len(os.Args) > 1 && os.Args[1] == "upgrade" {
		err = runUpgrade(os.Args[2:])
	} else {
		err = run()
	}
	if errors.Is(err, errRestart) {
		var exe string
		if exe, err = update.Executable(); err == nil {
			err = update.Restart(exe) // returns only on failure
		}
		err = fmt.Errorf("restarting after the upgrade: %w (start Hermelien again to run the new version)", err)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "hermelien:", err)
		os.Exit(1)
	}
}

func run() error {
	home, _ := os.UserHomeDir()
	addr := flag.String("addr", "127.0.0.1:8740", "listen address")
	hermesBin := flag.String("hermes-bin", defaultHermesBin(home), "hermes CLI binary")
	dbPath := flag.String("db", filepath.Join(home, ".hermelien", "journal.db"), "journal database")
	static := flag.String("static", "", "serve the PWA from this directory (e.g. web/dist) instead of the copy built into the binary")
	showVersion := flag.Bool("version", false, "print the version and exit")
	qa := flag.Bool("qa", false, "enable QA endpoints (/debug/metrics)")
	hermesMode := flag.String("hermes", "", `"" for the real install, or "fake:<recording.jsonl>[,<recording.jsonl>…]" to replay recordings`)
	seed := flag.Int("seed-messages", 0, "journal N synthetic messages (perf tests; --hermes=fake only)")
	hosts := flag.String("allow-host", "", "comma-separated extra host names this server answers to (loopback names, IP addresses and *.ts.net always work; any other Host header is refused)")
	origins := flag.String("allow-origin", "", "comma-separated extra hosts allowed to open /ws and call the API cross-origin (e.g. a Vite dev server)")
	updateEvery := flag.Duration("update-interval", 6*time.Hour, "how often to check GitHub for a newer edge build (also at startup); 0 turns checks off")
	updateAPI := flag.String("update-api", update.DefaultAPI, "GitHub API base URL for update checks")
	updateRepo := flag.String("update-repo", update.DefaultRepo, "GitHub repository with the edge release")
	pushAllow := flag.String("push-allow-endpoint", "", "extra push endpoint URL prefixes to accept (tests only)")
	flag.Usage = usage
	flag.Parse()
	if err := applyEnv(flag.CommandLine, nil); err != nil {
		return err
	}
	if *showVersion {
		fmt.Println(buildinfo.String())
		return nil
	}

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	slog.SetDefault(log)

	staticFS, staticFrom, err := pickStatic(*static)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	fake := strings.HasPrefix(*hermesMode, "fake:")
	switch {
	case *hermesMode != "" && !fake:
		return fmt.Errorf("--hermes must be empty or fake:<recordings>")
	case *seed > 0 && !fake:
		return errors.New("--seed-messages needs --hermes=fake:…")
	}

	if err := os.MkdirAll(filepath.Dir(*dbPath), 0o700); err != nil {
		return err
	}
	pushCfg, vapidPath, err := loadPush(*dbPath, *pushAllow)
	if err != nil {
		return err
	}
	log.Info("push notifications on", "key", vapidPath)
	j, err := journal.Open(*dbPath)
	if err != nil {
		return err
	}
	defer j.Close()

	login, err := setupAuth(j, log)
	if err != nil {
		return err
	}

	info := protocol.Agent{ID: agentID, Name: agentID}
	var dial hermes.DialFunc
	var avatar server.Avatar
	var bots server.BotEditor
	if fake {
		paths := splitList(strings.TrimPrefix(*hermesMode, "fake:"))
		gw, err := fakegw.Open(paths...)
		if err != nil {
			return err
		}
		defer gw.Close()
		dial = func(ctx context.Context, _ hermes.AttachMode) (*hermes.Conn, error) {
			return hermes.Dial(ctx, gw.AttachResult())
		}
		log.Info("using the fake gateway", "recordings", paths)
	} else {
		dial = hermes.AttachDialer(*hermesBin, agentID)
		// Bot editing stays off in fake mode: fakegw only replays recordings,
		// which hold no profiles.describe/get_asset/configure/set_asset
		// answers, and every profile call would use up a recorded connection
		// the agent's replay needs.
		profiles := hermes.NewProfiles(dial, 60*time.Second)
		info, avatar = setupAgent(ctx, log, profiles, info)
		bots = profiles
	}

	agent := hermes.NewAgent(agentID, dial)
	extra := splitList(*origins)
	avatars := map[string]server.Avatar{}
	if avatar.Data != nil {
		avatars[agentID] = avatar
		info.Avatar = avatar.URL(agentID)
	}
	restart := make(chan *update.Release, 1)
	updates := &update.Checker{
		Source: updateSource(*updateAPI, *updateRepo),
		Build:  currentBuild(),
		Log:    log,
		OnInstalled: func(r *update.Release) {
			select {
			case restart <- r:
			default:
			}
		},
	}
	if err := seedMessages(j, agentID, *seed); err != nil {
		return err
	}
	if *seed > 0 {
		log.Info("seeded messages", "n", *seed)
	}
	srv := server.New(server.Config{
		Static:         staticFS,
		QA:             *qa,
		AgentInfo:      map[string]protocol.Agent{agentID: info},
		AgentAvatars:   avatars,
		Bots:           bots,
		OriginPatterns: extra,
		AllowedHosts:   splitList(*hosts),
		Updates:        updates,
		Auth:           login,
		Push:           pushCfg,
		Logger:         log,
	}, map[string]server.AgentPort{agentID: agent}, j)
	if staticFS == nil {
		log.Warn("no built PWA (not embedded, and no web/dist here); only the API is served")
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	agentDone := make(chan struct{})
	go func() { defer close(agentDone); agent.Run(runCtx) }()
	srvDone := make(chan struct{})
	go func() { defer close(srvDone); srv.Run(runCtx) }()
	go compactLoop(runCtx, log, j)
	go updates.Run(runCtx, *updateEvery)
	controlDone := make(chan struct{})
	go func() { defer close(controlDone); serveControl(runCtx, log, controlSocket(*dbPath), updates) }()

	hs := &http.Server{Addr: *addr, Handler: srv, ReadHeaderTimeout: 10 * time.Second}
	errc := make(chan error, 1)
	go func() { errc <- hs.ListenAndServe() }()
	log.Info("hermelien listening", "addr", "http://"+*addr, "version", buildinfo.Version, "static", staticFrom, "qa", *qa)

	var result error
	select {
	case err := <-errc:
		cancel()
		return err
	case <-ctx.Done():
		log.Info("shutting down")
	case r := <-restart:
		log.Info("update installed; restarting", "version", r.Version)
		result = errRestart
	}
	sctx, scancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer scancel()
	cancel()
	_ = hs.Shutdown(sctx)
	<-srvDone
	<-agentDone
	<-controlDone
	return result // the deferred closes (journal, fake gateway) run before main execs
}

// loadPush reads the server's VAPID key pair from vapid.pem beside the
// journal database (creating it on first start) and turns push on. allow is
// the --push-allow-endpoint value. It returns the key file's path for the log.
func loadPush(dbPath, allow string) (*server.PushConfig, string, error) {
	path := filepath.Join(filepath.Dir(dbPath), "vapid.pem")
	vapid, err := push.LoadOrCreateVAPID(path)
	if err != nil {
		return nil, "", fmt.Errorf("push keys: %w", err)
	}
	return &server.PushConfig{
		VAPID:          vapid,
		Sender:         &push.Sender{VAPID: vapid},
		AllowEndpoints: splitList(allow),
	}, path, nil
}

// setupAuth turns the login on when HERMELIEN_USERNAME and
// HERMELIEN_PASSWORD are both set (nil, nil when neither is).
func setupAuth(j *journal.Journal, log *slog.Logger) (*auth.Auth, error) {
	user, pass := os.Getenv("HERMELIEN_USERNAME"), os.Getenv("HERMELIEN_PASSWORD")
	switch {
	case user == "" && pass == "":
		log.Info("login is off (set HERMELIEN_USERNAME and HERMELIEN_PASSWORD to require one)")
		return nil, nil
	case user == "" || pass == "":
		return nil, errors.New("set both HERMELIEN_USERNAME and HERMELIEN_PASSWORD to require a login, or neither")
	}
	a, err := auth.New(user, pass, j, log)
	if err != nil {
		return nil, err
	}
	log.Info("login is on", "username", user)
	return a, nil
}

// pickStatic chooses where the PWA is served from: --static if given (read
// from disk on every request, for development), else the copy embedded in a
// release build, else ./web/dist when it exists (a dev build run from the
// repository root).
func pickStatic(dir string) (fs.FS, string, error) {
	if dir != "" {
		if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
			return nil, "", fmt.Errorf("--static %s: not a directory", dir)
		}
		return os.DirFS(dir), dir, nil
	}
	if web.Dist != nil {
		return web.Dist, "embedded", nil
	}
	if fi, err := os.Stat("web/dist"); err == nil && fi.IsDir() {
		return os.DirFS("web/dist"), "web/dist", nil
	}
	return nil, "none", nil
}

func defaultHermesBin(home string) string {
	if p, err := exec.LookPath("hermes"); err == nil {
		return p
	}
	return filepath.Join(home, ".local", "bin", "hermes")
}

// setupAgent reads the agent's profile (display name, title, color, avatar) and makes sure
// Hermes Desktop's agent marker exists when no profile carries it, the way
// Desktop sets up an install. Failures are logged, never fatal.
func setupAgent(ctx context.Context, log *slog.Logger, profiles hermes.Profiles, info protocol.Agent) (protocol.Agent, server.Avatar) {
	var avatar server.Avatar
	all, err := profiles.List(ctx)
	if err != nil {
		log.Warn("listing hermes profiles failed; using defaults", "err", err)
		return info, avatar
	}
	marked := false
	var self *hermes.AgentInfo
	for i, p := range all {
		marked = marked || p.HasBotsMarker
		if p.ID == info.ID {
			self = &all[i]
		}
	}
	if self == nil {
		return info, avatar
	}
	look, err := profiles.Look(ctx, self.ID)
	if err != nil {
		log.Warn("reading the agent's look failed; using its listing", "err", err)
		look = self.BotLook
	}
	info, avatar = server.LookOf(self.ID, look)
	if !marked && self.ProfileYAML != "" {
		changed, err := hermes.EnsureBotsMarker(self.ProfileYAML)
		switch {
		case err != nil:
			log.Warn("writing the hermes-bots marker failed", "err", err)
		case changed:
			log.Info("wrote the hermes-bots marker", "file", self.ProfileYAML)
		}
	}
	return info, avatar
}

func compactLoop(ctx context.Context, log *slog.Logger, j *journal.Journal) {
	t := time.NewTicker(compactEvery)
	defer t.Stop()
	for {
		if err := j.Compact(compactKeep); err != nil {
			log.Warn("journal compaction failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// splitList splits a comma-separated flag value, dropping blanks.
func splitList(v string) []string {
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
