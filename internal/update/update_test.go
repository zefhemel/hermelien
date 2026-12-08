package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const newCommit = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

// fakeRelease serves a GitHub-like release whose binary is a shell script
// printing "hermelien <version>".
type fakeRelease struct {
	*httptest.Server
	binary    []byte
	sums      string
	published time.Time
	commit    string
	apiHits   atomic.Int32
	authSeen  atomic.Value
	noAsset   bool
}

func script(version string) []byte {
	return []byte("#!/bin/sh\necho hermelien " + version + "\n")
}

func newFakeRelease(t *testing.T) *fakeRelease {
	t.Helper()
	f := &fakeRelease{binary: script("bbbbbbb"), published: time.Now().UTC(), commit: newCommit}
	sum := sha256.Sum256(f.binary)
	f.sums = fmt.Sprintf("%s  %s\n%s  hermelien-other-arch\n", hex.EncodeToString(sum[:]), AssetName(), strings.Repeat("0", 64))
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/zefhemel/hermelien/releases/tags/edge", func(w http.ResponseWriter, r *http.Request) {
		f.apiHits.Add(1)
		f.authSeen.Store(r.Header.Get("Authorization"))
		assets := []map[string]string{{"name": "checksums.txt", "browser_download_url": f.URL + "/dl/checksums.txt"}}
		if !f.noAsset {
			assets = append(assets, map[string]string{"name": AssetName(), "browser_download_url": f.URL + "/dl/bin"})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"name":             "edge " + f.commit[:7],
			"target_commitish": f.commit,
			"published_at":     f.published.Format(time.RFC3339),
			"assets":           assets,
		})
	})
	mux.HandleFunc("GET /dl/checksums.txt", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("token sent to the download host")
		}
		_, _ = w.Write([]byte(f.sums))
	})
	mux.HandleFunc("GET /dl/bin", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(f.binary) })
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)
	return f
}

func (f *fakeRelease) source() Source { return Source{API: f.URL} }

func needUnix(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script binaries")
	}
}

// exeFile writes a stand-in for the running binary.
func exeFile(t *testing.T) string {
	t.Helper()
	exe := filepath.Join(t.TempDir(), "hermelien")
	if err := os.WriteFile(exe, script("aaaaaaa"), 0o755); err != nil {
		t.Fatal(err)
	}
	return exe
}

func TestLatestAndNewer(t *testing.T) {
	f := newFakeRelease(t)
	ctx := context.Background()
	s := f.source()
	s.Token = "tok"
	r, err := s.Latest(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if r.Version != "bbbbbbb" || r.Commit != newCommit || !r.HasBinary() {
		t.Fatalf("release %+v", r)
	}
	if got := f.authSeen.Load(); got != "Bearer tok" {
		t.Errorf("Authorization %q", got)
	}

	old := f.published.Add(-time.Hour)
	for _, tc := range []struct {
		name string
		cur  Build
		want bool
	}{
		{"older build", Build{Version: "aaaaaaa", Commit: strings.Repeat("a", 40), BuildTime: old}, true},
		{"same commit", Build{Version: "bbbbbbb", Commit: newCommit, BuildTime: old}, false},
		{"same short sha", Build{Version: "bbbbbbb", BuildTime: old}, false},
		{"built after the release", Build{Version: "ccccccc", BuildTime: f.published.Add(time.Minute)}, false},
		{"dev build", Build{Version: "dev"}, false},
		{"no build time", Build{Version: "aaaaaaa"}, true},
	} {
		if got := Newer(tc.cur, r); got != tc.want {
			t.Errorf("%s: Newer = %v, want %v", tc.name, got, tc.want)
		}
	}

	f.noAsset = true
	r, err = s.Latest(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if r.HasBinary() || Newer(Build{Version: "aaaaaaa"}, r) {
		t.Fatal("a release without this platform's binary is offered")
	}
}

func TestLatestMissingRelease(t *testing.T) {
	hs := httptest.NewServer(http.NotFoundHandler())
	defer hs.Close()
	if _, err := (Source{API: hs.URL}).Latest(context.Background()); !errors.Is(err, ErrNoRelease) {
		t.Fatalf("err %v", err)
	}
}

func TestInstallReplacesTheBinary(t *testing.T) {
	needUnix(t)
	f := newFakeRelease(t)
	exe := exeFile(t)
	s := f.source()
	r, err := s.Latest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Install(context.Background(), r, exe); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(exe)
	if string(got) != string(f.binary) {
		t.Fatalf("exe is %q", got)
	}
	fi, _ := os.Stat(exe)
	if fi.Mode().Perm()&0o100 == 0 {
		t.Fatalf("mode %v", fi.Mode())
	}
	assertNoTemps(t, filepath.Dir(exe))
}

func assertNoTemps(t *testing.T, dir string) {
	t.Helper()
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".hermelien-upgrade-") {
			t.Errorf("temp file left behind: %s", e.Name())
		}
	}
}

func TestInstallRejectsBadDownloads(t *testing.T) {
	needUnix(t)
	for _, tc := range []struct {
		name   string
		mutate func(f *fakeRelease)
		want   string
	}{
		{"checksum mismatch", func(f *fakeRelease) { f.binary = script("evil") }, "checksum mismatch"},
		{"no checksum entry", func(f *fakeRelease) { f.sums = "" }, "no entry"},
		{"doesn't run", func(f *fakeRelease) {
			f.binary = []byte("not a program")
			sum := sha256.Sum256(f.binary)
			f.sums = hex.EncodeToString(sum[:]) + " *" + AssetName() + "\n"
		}, "doesn't run"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeRelease(t)
			exe := exeFile(t)
			s := f.source()
			r, err := s.Latest(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			tc.mutate(f)
			err = s.Install(context.Background(), r, exe)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err %v, want %q", err, tc.want)
			}
			if got, _ := os.ReadFile(exe); string(got) != string(script("aaaaaaa")) {
				t.Fatal("exe changed after a failed install")
			}
			assertNoTemps(t, filepath.Dir(exe))
		})
	}
}

func TestInstallUnwritableDirectory(t *testing.T) {
	needUnix(t)
	if os.Geteuid() == 0 {
		t.Skip("root can write anywhere")
	}
	f := newFakeRelease(t)
	exe := exeFile(t)
	dir := filepath.Dir(exe)
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
	s := f.source()
	r, _ := s.Latest(context.Background())
	err := s.Install(context.Background(), r, exe)
	if err == nil || !strings.Contains(err.Error(), exe) || !strings.Contains(err.Error(), "writable") {
		t.Fatalf("err %v", err)
	}
	if f.apiHits.Load() != 1 {
		t.Fatal("checked the release again")
	}
}

func TestCheckerUpgrade(t *testing.T) {
	needUnix(t)
	f := newFakeRelease(t)
	exe := exeFile(t)
	var installed atomic.Int32
	c := &Checker{
		Source:      f.source(),
		Build:       Build{Version: "bbbbbbb", Commit: newCommit, BuildTime: f.published.Add(-time.Minute)},
		Exe:         exe,
		OnInstalled: func(*Release) { installed.Add(1) },
	}
	ctx := context.Background()
	if st := c.Status(); st.Latest != nil || st.UpdateAvailable || st.Version != "bbbbbbb" {
		t.Fatalf("status before a check %+v", st)
	}
	if _, err := c.Upgrade(ctx, false); !errors.Is(err, ErrUpToDate) {
		t.Fatalf("same build: %v", err)
	}
	if st := c.Status(); st.Latest == nil || st.UpdateAvailable {
		t.Fatalf("status %+v", st)
	}

	c.Build = Build{Version: "dev"}
	if _, err := c.Upgrade(ctx, false); !errors.Is(err, ErrUpToDate) {
		t.Fatalf("dev build without force: %v", err)
	}
	if _, err := c.Upgrade(ctx, true); err != nil {
		t.Fatalf("dev build with force: %v", err)
	}
	if installed.Load() != 1 {
		t.Fatal("OnInstalled not called")
	}

	c.Build = Build{Version: "aaaaaaa", BuildTime: f.published.Add(-time.Hour)}
	if _, err := c.Check(ctx); err != nil {
		t.Fatal(err)
	}
	st := c.Status()
	if !st.UpdateAvailable || st.Latest.Version != "bbbbbbb" {
		t.Fatalf("status %+v", st)
	}
}

func TestServeUpgrade(t *testing.T) {
	needUnix(t)
	f := newFakeRelease(t)
	exe := exeFile(t)
	done := make(chan string, 1)
	c := &Checker{
		Source:      f.source(),
		Build:       Build{Version: "aaaaaaa", BuildTime: f.published.Add(-time.Hour)},
		Exe:         exe,
		OnInstalled: func(r *Release) { done <- r.Version },
	}
	hs := httptest.NewServer(http.HandlerFunc(c.ServeUpgrade))
	defer hs.Close()
	res, err := http.Post(hs.URL, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	var body UpgradeResult
	_ = json.NewDecoder(res.Body).Decode(&body)
	res.Body.Close()
	if res.StatusCode != 200 || body.Version != "bbbbbbb" {
		t.Fatalf("status %d body %+v", res.StatusCode, body)
	}
	select {
	case v := <-done:
		if v != "bbbbbbb" {
			t.Fatal(v)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("OnInstalled not called")
	}

	c.Build = Build{Version: "bbbbbbb", Commit: newCommit}
	res, err = http.Post(hs.URL, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusConflict {
		t.Fatalf("up to date: status %d", res.StatusCode)
	}
}

func TestChecksumParsing(t *testing.T) {
	h := strings.Repeat("ab", 32)
	for _, line := range []string{h + "  hermelien-linux-amd64", h + " *hermelien-linux-amd64"} {
		if got, ok := checksum([]byte("junk\n"+line+"\n"), "hermelien-linux-amd64"); !ok || got != h {
			t.Errorf("%q: %q %v", line, got, ok)
		}
	}
	if _, ok := checksum([]byte(h+"  hermelien-linux-amd64x"), "hermelien-linux-amd64"); ok {
		t.Error("prefix match")
	}
}
