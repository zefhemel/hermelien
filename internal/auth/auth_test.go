package auth

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hermelien/internal/journal"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func setup(t *testing.T, user, pass string, j *journal.Journal) (*Auth, *clock) {
	t.Helper()
	if j == nil {
		j = openJournal(t)
	}
	c := &clock{t: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}
	a, err := New(user, pass, j, nil, WithClock(c.now))
	if err != nil {
		t.Fatal(err)
	}
	return a, c
}

func openJournal(t *testing.T) *journal.Journal {
	t.Helper()
	j, err := journal.Open(filepath.Join(t.TempDir(), "journal.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { j.Close() })
	return j
}

func login(a *Auth, user, pass string, mod func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/api/login", strings.NewReader(`{"username":"`+user+`","password":"`+pass+`"}`))
	r.RemoteAddr = "100.64.0.7:5555"
	if mod != nil {
		mod(r)
	}
	w := httptest.NewRecorder()
	a.ServeLogin(w, r)
	return w
}

func sessionCookie(t *testing.T, w *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range w.Result().Cookies() {
		if c.Name == CookieName {
			return c
		}
	}
	t.Fatalf("no session cookie (status %d)", w.Code)
	return nil
}

func valid(a *Auth, c *http.Cookie) (bool, *httptest.ResponseRecorder) {
	r := httptest.NewRequest(http.MethodGet, "/api/version", nil)
	if c != nil {
		r.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
	}
	w := httptest.NewRecorder()
	return a.Valid(w, r), w
}

func TestLoginAndSession(t *testing.T) {
	a, _ := setup(t, "zef", "s3cret", nil)
	if w := login(a, "zef", "wrong", nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("wrong password: %d", w.Code)
	}
	if w := login(a, "zeff", "s3cret", nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("wrong user: %d", w.Code)
	}
	w := login(a, "zef", "s3cret", func(r *http.Request) { r.Header.Set("X-Forwarded-Proto", "https") })
	if w.Code != http.StatusNoContent {
		t.Fatalf("login: %d %s", w.Code, w.Body)
	}
	c := sessionCookie(t, w)
	if !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || !c.Secure || c.Path != "/" || len(c.Value) < 40 {
		t.Fatalf("cookie %+v", c)
	}
	if c.MaxAge != int(DefaultIdle/time.Second) {
		t.Fatalf("MaxAge %d", c.MaxAge)
	}
	if ok, _ := valid(a, c); !ok {
		t.Fatal("fresh session invalid")
	}
	if ok, _ := valid(a, nil); ok {
		t.Fatal("no cookie is valid")
	}
	if ok, _ := valid(a, &http.Cookie{Name: CookieName, Value: "forged"}); ok {
		t.Fatal("forged cookie is valid")
	}

	// Plain HTTP: no Secure flag (it would never be sent back).
	if c := sessionCookie(t, login(a, "zef", "s3cret", nil)); c.Secure {
		t.Fatal("Secure cookie over plain HTTP")
	}

	// Logout ends it.
	r := httptest.NewRequest(http.MethodPost, "/api/logout", nil)
	r.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
	lw := httptest.NewRecorder()
	a.ServeLogout(lw, r)
	if lw.Code != http.StatusNoContent || sessionCookie(t, lw).MaxAge >= 0 {
		t.Fatalf("logout: %d", lw.Code)
	}
	if ok, _ := valid(a, c); ok {
		t.Fatal("session valid after logout")
	}
}

func TestSessionSlidesAndExpires(t *testing.T) {
	j := openJournal(t)
	a, clk := setup(t, "zef", "s3cret", j)
	c := sessionCookie(t, login(a, "zef", "s3cret", nil))
	th := hashToken(c.Value)

	// Used again within TouchEvery: nothing written.
	clk.t = clk.t.Add(time.Minute)
	ok, w := valid(a, c)
	if !ok || len(w.Result().Cookies()) != 0 {
		t.Fatalf("ok=%v cookies=%v", ok, w.Result().Cookies())
	}
	s, _, _ := j.GetSession(th)
	if !s.LastSeen.Equal(s.CreatedAt) {
		t.Fatal("last seen written within TouchEvery")
	}

	// Later: last seen and the cookie are refreshed.
	clk.t = clk.t.Add(10 * time.Minute)
	ok, w = valid(a, c)
	if !ok || len(w.Result().Cookies()) != 1 {
		t.Fatalf("ok=%v cookies=%v", ok, w.Result().Cookies())
	}
	s, _, _ = j.GetSession(th)
	if !s.LastSeen.Equal(clk.t) {
		t.Fatalf("last seen %v, want %v", s.LastSeen, clk.t)
	}

	// Kept alive by use, it outlives Idle from its creation.
	for i := 0; i < 3; i++ {
		clk.t = clk.t.Add(20 * 24 * time.Hour)
		if ok, _ := valid(a, c); !ok {
			t.Fatalf("session died while in use (step %d)", i)
		}
	}

	// Unused for longer than Idle: gone, also from the store.
	clk.t = clk.t.Add(DefaultIdle + time.Minute)
	if ok, _ := valid(a, c); ok {
		t.Fatal("idle session still valid")
	}
	if _, found, _ := j.GetSession(th); found {
		t.Fatal("expired session still stored")
	}
}

func TestSessionsSurviveRestartButNotNewCredentials(t *testing.T) {
	j := openJournal(t)
	a, _ := setup(t, "zef", "s3cret", j)
	c := sessionCookie(t, login(a, "zef", "s3cret", nil))

	again, _ := setup(t, "zef", "s3cret", j) // a restart (or self-upgrade)
	if ok, _ := valid(again, c); !ok {
		t.Fatal("session lost across a restart")
	}

	changed, _ := setup(t, "zef", "n3w", j)
	if ok, _ := valid(changed, c); ok {
		t.Fatal("session survived a password change")
	}
	if _, found, _ := j.GetSession(hashToken(c.Value)); found {
		t.Fatal("outdated session not purged")
	}
	if _, err := New("", "x", j, nil); err == nil {
		t.Fatal("empty username accepted")
	}
}

func TestLoginRateLimit(t *testing.T) {
	a, clk := setup(t, "zef", "s3cret", nil)
	for i := 0; i < 5; i++ {
		if w := login(a, "zef", "guess", nil); w.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: %d", i, w.Code)
		}
	}
	// The sixth failure starts the backoff.
	if w := login(a, "zef", "guess", nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("attempt 6: %d", w.Code)
	}
	w := login(a, "zef", "s3cret", nil)
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "1" {
		t.Fatalf("locked out: %d Retry-After %q", w.Code, w.Header().Get("Retry-After"))
	}
	// Other clients aren't affected.
	if w := login(a, "zef", "s3cret", func(r *http.Request) { r.RemoteAddr = "100.64.0.8:1" }); w.Code != http.StatusNoContent {
		t.Fatalf("other client: %d", w.Code)
	}
	clk.t = clk.t.Add(time.Second)
	if w := login(a, "zef", "guess", nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("after the lockout: %d", w.Code)
	}
	if w := login(a, "zef", "s3cret", nil); w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "2" {
		t.Fatalf("doubling: %d %q", w.Code, w.Header().Get("Retry-After"))
	}
	clk.t = clk.t.Add(2 * time.Second)
	if w := login(a, "zef", "s3cret", nil); w.Code != http.StatusNoContent {
		t.Fatalf("correct login after waiting: %d", w.Code)
	}
	if w := login(a, "zef", "guess", nil); w.Code != http.StatusUnauthorized {
		t.Fatal("a success didn't reset the backoff")
	}
}

func TestLimiterCaps(t *testing.T) {
	l := NewLimiter()
	now := time.Now()
	for i := 0; i < 100; i++ {
		l.Fail("x", now)
	}
	if w := l.Wait("x", now); w != l.MaxLockout {
		t.Fatalf("wait %v", w)
	}
	later := now.Add(l.MaxLockout + l.ForgetAfter + time.Second)
	if w := l.Wait("x", later); w != 0 || len(l.clients) != 0 {
		t.Fatalf("not forgotten: %v", w)
	}
}

func TestClientIP(t *testing.T) {
	for _, tc := range []struct{ remote, xff, want string }{
		{"100.64.0.7:1234", "", "100.64.0.7"},
		{"100.64.0.7:1234", "1.2.3.4", "100.64.0.7"}, // only a local proxy is trusted
		{"127.0.0.1:1234", "6.6.6.6, 100.64.0.9", "100.64.0.9"},
		{"[::1]:1234", "100.64.0.9", "100.64.0.9"},
		{"127.0.0.1:1234", "", "127.0.0.1"},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = tc.remote
		if tc.xff != "" {
			r.Header.Set("X-Forwarded-For", tc.xff)
		}
		if got := ClientIP(r); got != tc.want {
			t.Errorf("%s / %q: %q, want %q", tc.remote, tc.xff, got, tc.want)
		}
	}
}
