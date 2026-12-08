package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"hermelien/internal/rectest"
	"hermelien/internal/update"
)

// TestSelfUpgrade builds three versions of the server and checks the whole
// upgrade path against a fake GitHub release: A upgrades to B through
// POST /api/upgrade, then `hermelien upgrade` (through the control socket)
// takes it to C. The process keeps its PID throughout (syscall.Exec).
func TestSelfUpgrade(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the server three times")
	}
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("unix only")
	}
	rec, _ := filepath.Abs("../../internal/hermes/testdata/recordings/chat.jsonl")
	rectest.Need(t, rec)

	build := t.TempDir()
	published := time.Now().UTC().Truncate(time.Second)
	bins := map[string]string{}
	for i, v := range []string{"aaaaaaa", "bbbbbbb", "ccccccc"} {
		out := filepath.Join(build, v)
		bt := published.Add(time.Duration(i-2) * time.Hour).Format(time.RFC3339)
		ld := fmt.Sprintf("-X hermelien/internal/buildinfo.Version=%s -X hermelien/internal/buildinfo.Commit=%s -X hermelien/internal/buildinfo.BuildTime=%s",
			v, strings.Repeat(v[:1], 40), bt)
		cmd := exec.Command("go", "build", "-ldflags", ld, "-o", out, ".")
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go build %s: %v\n%s", v, err, b)
		}
		bins[v] = out
	}

	// The fake release serves whichever build `serving` names.
	var mu sync.Mutex
	serving := "bbbbbbb"
	mux := http.NewServeMux()
	var rel *httptest.Server
	mux.HandleFunc("GET /repos/zefhemel/hermelien/releases/tags/edge", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		v := serving
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"name":             "edge " + v,
			"target_commitish": strings.Repeat(v[:1], 40),
			"published_at":     published.Format(time.RFC3339),
			"assets": []map[string]string{
				{"name": update.AssetName(), "browser_download_url": rel.URL + "/dl/" + v},
				{"name": "checksums.txt", "browser_download_url": rel.URL + "/dl/" + v + ".sums"},
			},
		})
	})
	mux.HandleFunc("GET /dl/{file}", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("file")
		b, err := os.ReadFile(bins[strings.TrimSuffix(name, ".sums")])
		if err != nil {
			http.NotFound(w, r)
			return
		}
		if strings.HasSuffix(name, ".sums") {
			sum := sha256.Sum256(b)
			fmt.Fprintf(w, "%s  %s\n", hex.EncodeToString(sum[:]), update.AssetName())
			return
		}
		_, _ = w.Write(b)
	})
	rel = httptest.NewServer(mux)
	defer rel.Close()

	// Install A somewhere writable, through a symlink like ~/.local/bin often is.
	inst := t.TempDir()
	exe := filepath.Join(inst, "hermelien-real")
	copyFile(t, bins["aaaaaaa"], exe)
	link := filepath.Join(inst, "hermelien")
	if err := os.Symlink(exe, link); err != nil {
		t.Fatal(err)
	}
	// Short path: the control socket lives next to the journal.
	dbDir, err := os.MkdirTemp("", "hup")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dbDir)
	db := filepath.Join(dbDir, "journal.db")
	port := freePort(t)
	base := fmt.Sprintf("http://127.0.0.1:%d", port)

	var logs bytes.Buffer
	srv := exec.Command(link, "--addr", fmt.Sprintf("127.0.0.1:%d", port), "--db", db, "--hermes=fake:"+rec, "--update-interval=0")
	srv.Env = append(os.Environ(), "HERMELIEN_UPDATE_API="+rel.URL)
	srv.Stdout, srv.Stderr = &logs, &logs
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- srv.Wait() }()
	defer func() {
		_ = srv.Process.Signal(os.Interrupt)
		select {
		case <-exited:
		case <-time.After(5 * time.Second):
			_ = srv.Process.Kill()
		}
		if t.Failed() {
			t.Logf("server log:\n%s", logs.String())
		}
	}()

	waitVersion := func(want string) {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) {
			select {
			case err := <-exited:
				t.Fatalf("server exited (%v) instead of restarting in place", err)
			default:
			}
			res, err := http.Get(base + "/api/version")
			if err == nil {
				var st update.Status
				_ = json.NewDecoder(res.Body).Decode(&st)
				res.Body.Close()
				if st.Version == want {
					return
				}
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("server never reported version %s", want)
	}
	waitVersion("aaaaaaa")

	// A cross-origin page can't trigger it.
	req, _ := http.NewRequest(http.MethodPost, base+"/api/upgrade", nil)
	req.Header.Set("Origin", "https://evil.example")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin upgrade: status %d", res.StatusCode)
	}

	// A → B through the API, as the app's button does.
	req, _ = http.NewRequest(http.MethodPost, base+"/api/upgrade", nil)
	req.Header.Set("Origin", base)
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var out update.UpgradeResult
	_ = json.NewDecoder(res.Body).Decode(&out)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || out.Version != "bbbbbbb" {
		t.Fatalf("upgrade: status %d %+v", res.StatusCode, out)
	}
	waitVersion("bbbbbbb")
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatal("the symlink was replaced instead of its target")
	}

	// B → C with the CLI, which finds the server through its control socket.
	mu.Lock()
	serving = "ccccccc"
	mu.Unlock()
	cli := exec.Command(bins["aaaaaaa"], "upgrade", "--db", db, "--update-api", rel.URL)
	b, err := cli.CombinedOutput()
	if err != nil {
		t.Fatalf("hermelien upgrade: %v\n%s", err, b)
	}
	if !strings.Contains(string(b), "Hermelien ccccccc is running") {
		t.Fatalf("hermelien upgrade said:\n%s", b)
	}
	waitVersion("ccccccc")

	// Up to date now.
	b, _ = exec.Command(bins["aaaaaaa"], "upgrade", "--db", db).CombinedOutput()
	if !strings.Contains(string(b), "already up to date") {
		t.Fatalf("second hermelien upgrade said:\n%s", b)
	}
	if got, _ := os.ReadFile(exe); !bytes.Equal(got, mustRead(t, bins["ccccccc"])) {
		t.Fatal("the installed binary is not C")
	}
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	if err := os.WriteFile(to, mustRead(t, from), 0o755); err != nil {
		t.Fatal(err)
	}
}

func mustRead(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}
