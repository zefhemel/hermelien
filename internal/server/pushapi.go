package server

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"hermelien/internal/auth"
	"hermelien/internal/httpx"
	"hermelien/internal/journal"
	"hermelien/internal/push"
)

// PushConfig turns Web Push on.
type PushConfig struct {
	VAPID  *push.VAPID  // the server's key pair (GET /api/push serves its public key)
	Sender *push.Sender // posts the pushes
	// AllowEndpoints are extra push endpoint URL prefixes accepted beside the
	// known push services (tests: a local fake service).
	AllowEndpoints []string
}

const (
	// deviceCookie names the device a push subscription was stored from, so
	// the server knows which subscription belongs to which socket.
	deviceCookie       = "hermelien_device"
	deviceCookieMaxAge = 400 * 24 * 60 * 60 // seconds: 400 days, the most browsers keep
	deviceIDLen        = 22                 // base64url of 16 random bytes

	maxSubscriptionBody = 8 << 10 // bytes of a PUT/DELETE body
	maxEndpointLen      = 2048    // bytes of a push endpoint URL

	errCopyBadSubscription = "That subscription isn't valid."
)

// deviceOf is r's device cookie if it is well-formed (22 base64url chars),
// else "".
func deviceOf(r *http.Request) string {
	c, err := r.Cookie(deviceCookie)
	if err != nil || len(c.Value) != deviceIDLen {
		return ""
	}
	for _, ch := range c.Value {
		ok := ch >= 'A' && ch <= 'Z' || ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || ch == '-' || ch == '_'
		if !ok {
			return ""
		}
	}
	return c.Value
}

// newDeviceID is a fresh device id (16 random bytes, base64url).
func newDeviceID() string {
	id := make([]byte, 16)
	rand.Read(id) // never fails (crypto/rand)
	return base64.RawURLEncoding.EncodeToString(id)
}

// setDeviceCookie gives r's device the id device, for 400 days.
func setDeviceCookie(w http.ResponseWriter, r *http.Request, device string) {
	http.SetCookie(w, &http.Cookie{
		Name:     deviceCookie,
		Value:    device,
		Path:     "/",
		MaxAge:   deviceCookieMaxAge,
		HttpOnly: true,
		Secure:   auth.HTTPS(r),
		SameSite: http.SameSiteStrictMode,
	})
}

// deviceFor is r's device: its cookie, or a new id given to it now (the
// cookie is set on w, which must not have been written yet).
func deviceFor(w http.ResponseWriter, r *http.Request) string {
	if d := deviceOf(r); d != "" {
		return d
	}
	d := newDeviceID()
	setDeviceCookie(w, r, d)
	return d
}

// pushServiceSuffixes are the host suffixes of the known push services
// (Mozilla, Apple, Windows); FCM is one exact host.
var pushServiceSuffixes = []string{".push.services.mozilla.com", ".push.apple.com", ".notify.windows.com"}

// endpointAllowed reports whether the server may POST pushes to raw: an
// https URL without userinfo on a known push service's host, or one starting
// with a prefix in extra; at most 2048 bytes either way. (The server sends
// requests there, and login may be off on a tailnet.)
func endpointAllowed(raw string, extra []string) bool {
	if len(raw) > maxEndpointLen {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Host == "" {
		return false
	}
	for _, p := range extra {
		if p != "" && strings.HasPrefix(raw, p) {
			return true
		}
	}
	if u.Scheme != "https" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if host == "fcm.googleapis.com" || host == "updates.push.services.mozilla.com" {
		return true
	}
	for _, s := range pushServiceSuffixes {
		if strings.HasSuffix(host, s) {
			return true
		}
	}
	return false
}

// servePushKey answers the VAPID public key the client subscribes with.
func (s *Server) servePushKey(w http.ResponseWriter, r *http.Request) {
	httpx.WriteJSON(w, http.StatusOK, map[string]string{"publicKey": s.cfg.Push.VAPID.PublicKey()})
}

// subscriptionBody is PushSubscription.toJSON() (other fields ignored).
type subscriptionBody struct {
	Endpoint string `json:"endpoint"`
	Keys     struct {
		P256DH string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
}

// readSubscription decodes r's JSON body (at most maxSubscriptionBody).
func readSubscription(r *http.Request) (subscriptionBody, bool) {
	var b subscriptionBody
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxSubscriptionBody+1))
	if err != nil || len(raw) > maxSubscriptionBody {
		return b, false
	}
	return b, json.Unmarshal(raw, &b) == nil
}

func badSubscription(w http.ResponseWriter) {
	httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": errCopyBadSubscription})
}

// putPushSubscription stores this device's subscription (replacing its older
// ones), giving the device its cookie if it has none yet.
func (s *Server) putPushSubscription(w http.ResponseWriter, r *http.Request) {
	b, ok := readSubscription(r)
	if !ok || !endpointAllowed(b.Endpoint, s.cfg.Push.AllowEndpoints) {
		badSubscription(w)
		return
	}
	keys, err := push.ParseKeys(b.Keys.P256DH, b.Keys.Auth)
	if err != nil {
		badSubscription(w)
		return
	}
	// The socket's upgrade normally gave this device its cookie already.
	device := deviceOf(r)
	newDevice := device == ""
	if newDevice {
		device = newDeviceID()
	}
	origin := "http://" + r.Host
	if auth.HTTPS(r) {
		origin = "https://" + r.Host
	}
	err = s.j.PutPushSubscription(journal.PushSubscription{
		Endpoint:  b.Endpoint,
		P256DH:    keys.P256DH,
		Auth:      keys.Auth,
		Device:    device,
		Origin:    origin,
		CreatedAt: time.Now().UTC(),
	})
	if err != nil {
		s.log.Error("storing a push subscription failed", "err", err)
		httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": errCopyServer})
		return
	}
	if newDevice {
		setDeviceCookie(w, r, device)
	}
	w.WriteHeader(http.StatusNoContent)
}

// deletePushSubscription forgets the subscription with the body's endpoint
// (204 also when there was none).
func (s *Server) deletePushSubscription(w http.ResponseWriter, r *http.Request) {
	b, ok := readSubscription(r)
	if !ok {
		badSubscription(w)
		return
	}
	if _, err := s.j.DeletePushSubscription(b.Endpoint); err != nil {
		s.log.Error("deleting a push subscription failed", "err", err)
		httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": errCopyServer})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
