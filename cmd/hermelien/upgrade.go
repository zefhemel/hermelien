package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"hermelien/internal/buildinfo"
	"hermelien/internal/update"
)

// The control socket lets `hermelien upgrade` ask a running server (same OS
// user, found through --db) to upgrade itself, so the process that serves the
// app is the one that restarts. It sits next to the journal, in a directory
// only that user can open, so it needs no login.
const controlSocketName = "control.sock"

// maxSocketPath stays under the smallest sun_path (104 bytes on macOS).
const maxSocketPath = 100

func controlSocket(dbPath string) string {
	return filepath.Join(filepath.Dir(dbPath), controlSocketName)
}

func currentBuild() update.Build {
	return update.Build{Version: buildinfo.Version, Commit: buildinfo.Commit, BuildTime: buildinfo.Time()}
}

func updateSource(api, repo string) update.Source {
	return update.Source{API: api, Repo: repo, Token: os.Getenv("GITHUB_TOKEN")}
}

// serveControl serves GET /version and POST /upgrade on the control socket
// until ctx ends. Failing to listen is logged, not fatal.
func serveControl(ctx context.Context, log *slog.Logger, path string, c *update.Checker) {
	if len(path) > maxSocketPath {
		log.Warn("control socket path too long; `hermelien upgrade` can't reach this server", "path", path)
		return
	}
	// A socket left by a crash (or a restart) is stale: whoever listens now owns it.
	_ = os.Remove(path)
	l, err := net.Listen("unix", path)
	if err != nil {
		log.Warn("control socket unavailable; `hermelien upgrade` can't reach this server", "path", path, "err", err)
		return
	}
	_ = os.Chmod(path, 0o600)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /version", c.ServeStatus)
	mux.HandleFunc("POST /upgrade", c.ServeUpgrade)
	hs := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		_ = hs.Close() // closes l, which removes the socket file
	}()
	_ = hs.Serve(l)
}

func controlClient(path string) *http.Client {
	return &http.Client{
		Timeout: 6 * time.Minute,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", path)
			},
		},
	}
}

// runUpgrade is `hermelien upgrade`: it upgrades the server running for --db
// through its control socket (the server installs and restarts itself), or,
// with no server running, replaces this binary on disk.
func runUpgrade(args []string) error {
	fs := flag.NewFlagSet("hermelien upgrade", flag.ContinueOnError)
	home, _ := os.UserHomeDir()
	dbPath := fs.String("db", filepath.Join(home, ".hermelien", "journal.db"), "journal database of the server to upgrade (its control socket sits next to it)")
	api := fs.String("update-api", update.DefaultAPI, "GitHub API base URL")
	repo := fs.String("update-repo", update.DefaultRepo, "GitHub repository with the edge release")
	force := fs.Bool("force", false, "install the edge build even if it isn't newer (e.g. on a dev build)")
	check := fs.Bool("check", false, "only say whether an update is available")
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "Usage: hermelien upgrade [--force] [--check]\n\n"+
			"Installs the latest edge build. If a Hermelien server is running for --db,\n"+
			"it is told to upgrade and restart itself; otherwise this binary is replaced.\n\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if err := applyEnv(fs, nil); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	sock := controlSocket(*dbPath)
	cl := controlClient(sock)
	running, err := controlStatus(ctx, cl)
	if err == nil {
		return upgradeServer(ctx, cl, running, *force, *check)
	}

	c := &update.Checker{Source: updateSource(*api, *repo), Build: currentBuild()}
	if *check {
		return printCheck(ctx, c)
	}
	exe, err := update.Executable()
	if err != nil {
		return err
	}
	fmt.Printf("No Hermelien server is running for %s; upgrading %s.\n", *dbPath, exe)
	r, err := c.Upgrade(ctx, *force)
	switch {
	case errors.Is(err, update.ErrUpToDate):
		fmt.Printf("Already up to date (%s).\n", buildinfo.Version)
		return nil
	case err != nil:
		return err
	}
	fmt.Printf("Installed %s at %s. Start Hermelien to run it.\n", r.Version, exe)
	return nil
}

func printCheck(ctx context.Context, c *update.Checker) error {
	if _, err := c.Check(ctx); err != nil {
		return err
	}
	st := c.Status()
	if st.UpdateAvailable {
		fmt.Printf("Update available: %s (published %s); running %s.\n", st.Latest.Version, st.Latest.PublishedAt.Format(time.RFC3339), st.Version)
	} else {
		fmt.Printf("Up to date (%s; edge is %s).\n", st.Version, st.Latest.Version)
	}
	return nil
}

func controlStatus(ctx context.Context, cl *http.Client) (update.Status, error) {
	var st update.Status
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://hermelien/version", nil)
	res, err := cl.Do(req)
	if err != nil {
		return st, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return st, fmt.Errorf("control socket: HTTP %d", res.StatusCode)
	}
	return st, json.NewDecoder(res.Body).Decode(&st)
}

func upgradeServer(ctx context.Context, cl *http.Client, running update.Status, force, check bool) error {
	fmt.Printf("Hermelien %s is running.\n", running.Version)
	if check {
		if running.UpdateAvailable {
			fmt.Printf("Update available: %s.\n", running.Latest.Version)
		} else if running.Latest != nil {
			fmt.Printf("Up to date as of its last check (edge is %s).\n", running.Latest.Version)
		} else {
			fmt.Println("It hasn't found a release yet.")
		}
		return nil
	}
	url := "http://hermelien/upgrade"
	if force {
		url += "?force=1"
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, url, nil)
	res, err := cl.Do(req)
	if err != nil {
		return fmt.Errorf("asking the server to upgrade: %w", err)
	}
	body, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	res.Body.Close()
	var out struct {
		Version string `json:"version"`
		Error   string `json:"error"`
	}
	_ = json.Unmarshal(body, &out)
	if res.StatusCode == http.StatusConflict && !force {
		fmt.Println(out.Error)
		return nil
	}
	if res.StatusCode != http.StatusOK {
		if out.Error == "" {
			out.Error = strings.TrimSpace(string(body))
		}
		return errors.New(out.Error)
	}
	fmt.Printf("Installed %s; the server is restarting…\n", out.Version)
	deadline := time.Now().Add(time.Minute)
	for time.Now().Before(deadline) {
		time.Sleep(300 * time.Millisecond)
		st, err := controlStatus(ctx, cl)
		if err == nil && st.Version == out.Version && !st.StartedAt.Equal(running.StartedAt) {
			fmt.Printf("Hermelien %s is running.\n", st.Version)
			return nil
		}
	}
	return fmt.Errorf("the server didn't come back as %s within a minute; check its logs", out.Version)
}
