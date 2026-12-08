// Package auth is Hermelien's optional login: one username and password
// (HERMELIEN_USERNAME / HERMELIEN_PASSWORD), checked in constant time, with
// per-client backoff on failures. A login creates a session: a random 32-byte
// token in an HttpOnly, SameSite=Lax cookie, stored only as its SHA-256 in the
// journal database (so sessions survive restarts and upgrades). Sessions
// slide: each expires after the idle time without use, and last-seen is
// written at most every touch interval. Sessions remember a hash of the
// credentials they were made with, so changing the username or password logs
// everyone out.
package auth

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"hermelien/internal/httpx"
	"hermelien/internal/journal"
)

const (
	CookieName = "hermelien_session"

	DefaultIdle       = 30 * 24 * time.Hour
	DefaultTouchEvery = 5 * time.Minute

	maxLoginBody = 4 << 10
)

// Store keeps sessions (*journal.Journal).
type Store interface {
	PutSession(journal.Session) error
	GetSession(tokenHash []byte) (journal.Session, bool, error)
	TouchSession(tokenHash []byte, t time.Time) error
	DeleteSession(tokenHash []byte) error
	PurgeSessions(credHash []byte, idleBefore time.Time) (int64, error)
}

// Auth checks logins and sessions.
type Auth struct {
	userSum, passSum [32]byte
	credHash         []byte
	store            Store
	log              *slog.Logger

	idle       time.Duration
	touchEvery time.Duration
	now        func() time.Time
	limiter    *Limiter

	mu    sync.Mutex
	cache map[string]time.Time // token hash -> last seen written to the store
}

// Option tunes an Auth built by New.
type Option func(*Auth)

// WithIdle sets how long a session lives without use (default DefaultIdle).
func WithIdle(d time.Duration) Option { return func(a *Auth) { a.idle = d } }

// WithTouchEvery sets how often a session's last use is written (default
// DefaultTouchEvery).
func WithTouchEvery(d time.Duration) Option { return func(a *Auth) { a.touchEvery = d } }

// WithClock replaces time.Now.
func WithClock(now func() time.Time) Option { return func(a *Auth) { a.now = now } }

// WithLimiter replaces the default login backoff policy.
func WithLimiter(l *Limiter) Option { return func(a *Auth) { a.limiter = l } }

// New returns an Auth for username and password over store, and purges
// sessions that are idle or were made with other credentials.
func New(username, password string, store Store, log *slog.Logger, opts ...Option) (*Auth, error) {
	if username == "" || password == "" {
		return nil, errors.New("auth: username and password are both required")
	}
	if log == nil {
		log = slog.Default()
	}
	salt := sha256.Sum256([]byte("hermelien-session\x00" + username))
	key, err := pbkdf2.Key(sha256.New, password, salt[:], 100_000, 32)
	if err != nil {
		return nil, err
	}
	a := &Auth{
		userSum:    sha256.Sum256([]byte(username)),
		passSum:    sha256.Sum256([]byte(password)),
		credHash:   key,
		store:      store,
		log:        log,
		idle:       DefaultIdle,
		touchEvery: DefaultTouchEvery,
		now:        time.Now,
		limiter:    NewLimiter(),
		cache:      map[string]time.Time{},
	}
	for _, o := range opts {
		o(a)
	}
	if n, err := store.PurgeSessions(a.credHash, a.now().Add(-a.idle)); err != nil {
		return nil, err
	} else if n > 0 {
		log.Info("removed expired or outdated login sessions", "n", n)
	}
	return a, nil
}

func hashToken(token string) []byte {
	h := sha256.Sum256([]byte(token))
	return h[:]
}

// Valid reports whether r carries a live session, sliding its expiry (and
// the cookie's) when it was last recorded more than the touch interval ago.
func (a *Auth) Valid(w http.ResponseWriter, r *http.Request) bool {
	c, err := r.Cookie(CookieName)
	if err != nil || c.Value == "" || len(c.Value) > 100 {
		return false
	}
	th := hashToken(c.Value)
	key := string(th)
	now := a.now()

	a.mu.Lock()
	seen, cached := a.cache[key]
	a.mu.Unlock()
	if !cached {
		s, ok, err := a.store.GetSession(th)
		if err != nil {
			a.log.Warn("reading a login session failed", "err", err)
			return false
		}
		if !ok || subtle.ConstantTimeCompare(s.CredHash, a.credHash) != 1 {
			return false
		}
		seen = s.LastSeen
	}
	if now.Sub(seen) > a.idle {
		a.forget(key, th)
		return false
	}
	if now.Sub(seen) >= a.touchEvery {
		if err := a.store.TouchSession(th, now); err != nil {
			a.log.Warn("recording a login session's use failed", "err", err)
		} else {
			seen = now
			a.setCookie(w, r, c.Value)
		}
	}
	a.mu.Lock()
	a.cache[key] = seen
	a.mu.Unlock()
	return true
}

func (a *Auth) forget(key string, th []byte) {
	a.mu.Lock()
	delete(a.cache, key)
	a.mu.Unlock()
	if err := a.store.DeleteSession(th); err != nil {
		a.log.Warn("deleting a login session failed", "err", err)
	}
}

// HTTPS reports whether the client reached us over HTTPS, directly or
// through a proxy such as `tailscale serve` (X-Forwarded-Proto).
func HTTPS(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func (a *Auth) setCookie(w http.ResponseWriter, r *http.Request, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   int(a.idle / time.Second),
		HttpOnly: true,
		Secure:   HTTPS(r),
		SameSite: http.SameSiteLaxMode,
	})
}

func clearCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name: CookieName, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: HTTPS(r), SameSite: http.SameSiteLaxMode,
	})
}

// ServeLogin is POST /api/login with {"username", "password"}: 204 and a
// session cookie, 401 on wrong credentials, 429 (Retry-After) while the
// client is backing off.
func (a *Auth) ServeLogin(w http.ResponseWriter, r *http.Request) {
	ip := ClientIP(r)
	now := a.now()
	if wait := a.limiter.Wait(ip, now); wait > 0 {
		secs := int((wait + time.Second - 1) / time.Second)
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		httpx.WriteJSON(w, http.StatusTooManyRequests, map[string]any{
			"error":      "Too many attempts. Try again in a moment.",
			"retryAfter": secs,
		})
		return
	}
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxLoginBody)).Decode(&body); err != nil {
		httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "Bad request."})
		return
	}
	u, p := sha256.Sum256([]byte(body.Username)), sha256.Sum256([]byte(body.Password))
	userOK := subtle.ConstantTimeCompare(u[:], a.userSum[:])
	passOK := subtle.ConstantTimeCompare(p[:], a.passSum[:])
	if userOK&passOK != 1 {
		a.limiter.Fail(ip, now)
		a.log.Warn("failed login", "client", ip)
		httpx.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "Wrong username or password."})
		return
	}
	a.limiter.Succeed(ip)
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "Couldn't log in."})
		return
	}
	token := base64.RawURLEncoding.EncodeToString(raw[:])
	th := hashToken(token)
	if err := a.store.PutSession(journal.Session{TokenHash: th, CredHash: a.credHash, CreatedAt: now, LastSeen: now}); err != nil {
		a.log.Error("storing a login session failed", "err", err)
		httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "Couldn't log in."})
		return
	}
	a.mu.Lock()
	a.cache[string(th)] = now
	a.mu.Unlock()
	// Expired sessions go now and then; logins are rare.
	if _, err := a.store.PurgeSessions(a.credHash, now.Add(-a.idle)); err != nil {
		a.log.Warn("purging login sessions failed", "err", err)
	}
	a.setCookie(w, r, token)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// ServeLogout is POST /api/logout: ends the session and clears the cookie.
func (a *Auth) ServeLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(CookieName); err == nil && c.Value != "" {
		th := hashToken(c.Value)
		a.forget(string(th), th)
	}
	clearCookie(w, r)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// SessionInfo is GET /api/session's answer.
type SessionInfo struct {
	Auth          bool `json:"auth"`          // login is on
	Authenticated bool `json:"authenticated"` // this request has a session (always true when auth is off)
}

// ServeSession is GET /api/session for a (possibly nil) Auth.
func (a *Auth) ServeSession(w http.ResponseWriter, r *http.Request) {
	if a == nil {
		httpx.WriteJSON(w, http.StatusOK, SessionInfo{Auth: false, Authenticated: true})
		return
	}
	httpx.WriteJSON(w, http.StatusOK, SessionInfo{Auth: true, Authenticated: a.Valid(w, r)})
}

// ClientIP is the client's address for rate limiting: the peer address, or,
// for requests from a local proxy (tailscale serve, a reverse proxy on this
// machine), the address it appended to X-Forwarded-For.
func ClientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			if last := strings.TrimSpace(parts[len(parts)-1]); last != "" {
				return last
			}
		}
	}
	return host
}
