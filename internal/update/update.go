// Package update checks the rolling "edge" GitHub release for a newer build
// and replaces the running binary with it.
//
// Nothing installs on its own: a Checker only looks (at startup and then
// periodically) so the app can offer the update; Upgrade installs it when
// asked (the app's button, POST /api/upgrade, or `hermelien upgrade`).
//
// Installing downloads hermelien-<GOOS>-<GOARCH> from the release, checks
// its SHA-256 against the release's checksums.txt, makes sure it runs
// (`<new> --version`), and renames it over the running executable (resolved
// through symlinks) from a temp file in the same directory, so the swap is
// atomic. The caller then restarts in place with Restart (syscall.Exec: same
// PID, so systemd and launchd don't notice).
package update

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	DefaultAPI  = "https://api.github.com"
	DefaultRepo = "zefhemel/hermelien"
	DefaultTag  = "edge"

	maxBinary    = 256 << 20
	maxChecksums = 64 << 10
	maxRelease   = 4 << 20
)

var (
	// ErrUpToDate: the release is the build already running (or older).
	ErrUpToDate = errors.New("already up to date")
	// ErrBusy: an upgrade is already running.
	ErrBusy = errors.New("an upgrade is already in progress")
	// ErrNoRelease: the release (or its asset for this platform) doesn't exist.
	ErrNoRelease = errors.New("no release build for this platform")
)

// Source is where releases come from.
type Source struct {
	API   string // GitHub REST API base URL (DefaultAPI)
	Repo  string // owner/name (DefaultRepo)
	Tag   string // release tag (DefaultTag)
	Token string // optional GitHub token, sent to the API only (rate limits)
	HTTP  *http.Client
}

func (s Source) withDefaults() Source {
	if s.API == "" {
		s.API = DefaultAPI
	}
	if s.Repo == "" {
		s.Repo = DefaultRepo
	}
	if s.Tag == "" {
		s.Tag = DefaultTag
	}
	if s.HTTP == nil {
		s.HTTP = &http.Client{Timeout: 5 * time.Minute}
	}
	return s
}

// Build identifies a binary.
type Build struct {
	Version   string    // short commit SHA, or "dev"
	Commit    string    // full commit SHA, when known
	BuildTime time.Time // zero when unknown
}

// Dev reports whether b is an unstamped development build.
func (b Build) Dev() bool { return b.Version == "" || b.Version == "dev" }

// Release is the published edge build.
type Release struct {
	Version     string // short commit SHA
	Commit      string // full commit SHA
	PublishedAt time.Time
	assets      map[string]string // name -> download URL
}

var hexSHA = regexp.MustCompile(`^[0-9a-f]{7,40}$`)

// Latest fetches the release.
func (s Source) Latest(ctx context.Context) (*Release, error) {
	s = s.withDefaults()
	url := fmt.Sprintf("%s/repos/%s/releases/tags/%s", strings.TrimRight(s.API, "/"), s.Repo, s.Tag)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if s.Token != "" {
		req.Header.Set("Authorization", "Bearer "+s.Token)
	}
	res, err := s.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("checking for updates: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return nil, ErrNoRelease
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("checking for updates: %s: HTTP %d", url, res.StatusCode)
	}
	var body struct {
		Name            string    `json:"name"`
		TargetCommitish string    `json:"target_commitish"`
		PublishedAt     time.Time `json:"published_at"`
		Assets          []struct {
			Name string `json:"name"`
			URL  string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, maxRelease)).Decode(&body); err != nil {
		return nil, fmt.Errorf("checking for updates: %w", err)
	}
	commit := strings.ToLower(body.TargetCommitish)
	if !hexSHA.MatchString(commit) {
		// The workflow names the release "edge <sha>" too.
		f := strings.Fields(body.Name)
		if len(f) == 0 || !hexSHA.MatchString(strings.ToLower(f[len(f)-1])) {
			return nil, fmt.Errorf("checking for updates: the release names no commit (target %q, name %q)", body.TargetCommitish, body.Name)
		}
		commit = strings.ToLower(f[len(f)-1])
	}
	r := &Release{Commit: commit, Version: commit[:min(7, len(commit))], PublishedAt: body.PublishedAt, assets: map[string]string{}}
	for _, a := range body.Assets {
		r.assets[a.Name] = a.URL
	}
	return r, nil
}

// AssetName is this platform's binary in a release.
func AssetName() string { return fmt.Sprintf("hermelien-%s-%s", runtime.GOOS, runtime.GOARCH) }

// HasBinary reports whether r has a binary for this platform and checksums.
func (r *Release) HasBinary() bool {
	return r != nil && r.assets[AssetName()] != "" && r.assets["checksums.txt"] != ""
}

// Newer reports whether r is a newer build than cur: a different commit,
// published after cur was built. Dev builds are never offered updates.
func Newer(cur Build, r *Release) bool {
	if r == nil || cur.Dev() || !r.HasBinary() {
		return false
	}
	if cur.Commit != "" && strings.EqualFold(cur.Commit, r.Commit) {
		return false
	}
	if strings.HasPrefix(r.Commit, strings.ToLower(cur.Version)) {
		return false
	}
	return cur.BuildTime.IsZero() || r.PublishedAt.After(cur.BuildTime)
}

// Executable is the running binary's path, resolved through symlinks.
func Executable() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(exe)
}

// Install downloads r's binary for this platform, verifies it, and atomically
// replaces the file at exe with it.
func (s Source) Install(ctx context.Context, r *Release, exe string) error {
	s = s.withDefaults()
	if !r.HasBinary() {
		return ErrNoRelease
	}
	dir := filepath.Dir(exe)
	tmp, err := os.CreateTemp(dir, ".hermelien-upgrade-*")
	if err != nil {
		return fmt.Errorf("can't replace %s: its directory isn't writable by this user (%w); upgrade as the user who owns it, or install it somewhere this user can write", exe, err)
	}
	tmpName := tmp.Name()
	done := false
	defer func() {
		if !done {
			tmp.Close()
			os.Remove(tmpName)
		}
	}()

	sums, err := s.download(ctx, r.assets["checksums.txt"], maxChecksums)
	if err != nil {
		return fmt.Errorf("downloading checksums.txt: %w", err)
	}
	want, ok := checksum(sums, AssetName())
	if !ok {
		return fmt.Errorf("checksums.txt has no entry for %s", AssetName())
	}

	body, err := s.open(ctx, r.assets[AssetName()])
	if err != nil {
		return fmt.Errorf("downloading %s: %w", AssetName(), err)
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(body, maxBinary+1))
	body.Close()
	if err != nil {
		return fmt.Errorf("downloading %s: %w", AssetName(), err)
	}
	if n > maxBinary {
		return fmt.Errorf("downloading %s: too large", AssetName())
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return fmt.Errorf("%s: checksum mismatch (got %s, want %s)", AssetName(), got, want)
	}
	mode := os.FileMode(0o755)
	if fi, err := os.Stat(exe); err == nil {
		mode = fi.Mode().Perm() | 0o100
	}
	if err := tmp.Chmod(mode); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := runs(ctx, tmpName); err != nil {
		return err
	}
	if err := os.Rename(tmpName, exe); err != nil {
		return fmt.Errorf("replacing %s: %w", exe, err)
	}
	done = true
	return nil
}

// runs checks that the downloaded binary starts on this machine.
func runs(ctx context.Context, path string) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "--version").Output()
	if err != nil || !strings.HasPrefix(string(out), "hermelien ") {
		return fmt.Errorf("the downloaded binary doesn't run here (%v, output %q)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (s Source) open(ctx context.Context, url string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/octet-stream")
	res, err := s.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		return nil, fmt.Errorf("HTTP %d", res.StatusCode)
	}
	return res.Body, nil
}

func (s Source) download(ctx context.Context, url string, limit int64) ([]byte, error) {
	body, err := s.open(ctx, url)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	b, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, errors.New("too large")
	}
	return b, nil
}

// checksum finds name's SHA-256 in sha256sum output ("<hex>  <name>", or
// "<hex> *<name>" in binary mode).
func checksum(sums []byte, name string) (string, bool) {
	sc := bufio.NewScanner(strings.NewReader(string(sums)))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == name && len(f[0]) == 64 {
			return strings.ToLower(f[0]), true
		}
	}
	return "", false
}

// Status is what GET /api/version answers.
type Status struct {
	Version         string     `json:"version"`
	Commit          string     `json:"commit,omitempty"`
	BuildTime       *time.Time `json:"buildTime,omitempty"`
	Latest          *Latest    `json:"latest,omitempty"`
	UpdateAvailable bool       `json:"updateAvailable"`
	CheckedAt       *time.Time `json:"checkedAt,omitempty"`
	// StartedAt is when this process started: it changes when the server
	// restarts after an upgrade (even to the same version, with force).
	StartedAt time.Time `json:"startedAt"`
}

var started = time.Now()

// Latest is the release in a Status.
type Latest struct {
	Version     string    `json:"version"`
	PublishedAt time.Time `json:"publishedAt"`
}

// Checker remembers the latest release and installs it on request.
type Checker struct {
	Source Source
	Build  Build
	// Exe is the binary to replace; "" means Executable().
	Exe string
	// OnInstalled runs after a successful install (the caller restarts).
	OnInstalled func(*Release)
	Log         interface{ Warn(string, ...any) }

	mu        sync.Mutex
	latest    *Release
	checkedAt time.Time
	upgrading sync.Mutex
}

// Check fetches the release and remembers it.
func (c *Checker) Check(ctx context.Context) (*Release, error) {
	r, err := c.Source.Latest(ctx)
	if err != nil && !errors.Is(err, ErrNoRelease) {
		return nil, err
	}
	c.mu.Lock()
	c.latest, c.checkedAt = r, time.Now()
	c.mu.Unlock()
	if r == nil {
		return nil, ErrNoRelease
	}
	return r, nil
}

// Run checks now and then every interval until ctx ends.
func (c *Checker) Run(ctx context.Context, every time.Duration) {
	if every <= 0 {
		return
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		cctx, cancel := context.WithTimeout(ctx, time.Minute)
		if _, err := c.Check(cctx); err != nil && !errors.Is(err, ErrNoRelease) && ctx.Err() == nil && c.Log != nil {
			c.Log.Warn("update check failed", "err", err)
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Status is the running build and what the last check found.
func (c *Checker) Status() Status {
	st := Status{Version: c.Build.Version, Commit: c.Build.Commit, StartedAt: started}
	if st.Version == "" {
		st.Version = "dev"
	}
	if !c.Build.BuildTime.IsZero() {
		t := c.Build.BuildTime
		st.BuildTime = &t
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.checkedAt.IsZero() {
		t := c.checkedAt
		st.CheckedAt = &t
	}
	if c.latest != nil {
		st.Latest = &Latest{Version: c.latest.Version, PublishedAt: c.latest.PublishedAt}
		st.UpdateAvailable = Newer(c.Build, c.latest)
	}
	return st
}

// Upgrade fetches the release and installs it if it is newer (or anyway,
// with force), then calls OnInstalled.
func (c *Checker) Upgrade(ctx context.Context, force bool) (*Release, error) {
	r, err := c.install(ctx, force)
	if err == nil && c.OnInstalled != nil {
		c.OnInstalled(r)
	}
	return r, err
}

// install is Upgrade without OnInstalled.
func (c *Checker) install(ctx context.Context, force bool) (*Release, error) {
	if !c.upgrading.TryLock() {
		return nil, ErrBusy
	}
	defer c.upgrading.Unlock()
	r, err := c.Check(ctx)
	if err != nil {
		return nil, err
	}
	if !r.HasBinary() {
		return nil, ErrNoRelease
	}
	if !force && !Newer(c.Build, r) {
		return r, ErrUpToDate
	}
	exe := c.Exe
	if exe == "" {
		if exe, err = Executable(); err != nil {
			return nil, err
		}
	}
	if err := c.Source.Install(ctx, r, exe); err != nil {
		return nil, err
	}
	return r, nil
}
