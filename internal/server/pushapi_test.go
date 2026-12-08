package server

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"hermelien/internal/auth"
	"hermelien/internal/journal"
	"hermelien/internal/push"
	"hermelien/internal/push/pushtest"
)

const errCopyBadSubscriptionJSON = `{"error":"That subscription isn't valid."}`

// pushEnv is a server with push on, endpoints of svc allowed.
type pushEnv struct {
	t     *testing.T
	hs    *httptest.Server
	j     *journal.Journal
	vapid *push.VAPID
	svc   *pushtest.Service
}

func newPushEnv(t *testing.T) *pushEnv {
	t.Helper()
	v, err := push.GenerateVAPID()
	if err != nil {
		t.Fatal(err)
	}
	svc := pushtest.New(t)
	j := openJournal(t)
	cfg := Config{Static: fstest.MapFS{}, Push: &PushConfig{VAPID: v, Sender: &push.Sender{VAPID: v}, AllowEndpoints: []string{svc.URL + "/sub/"}}}
	hs := httptest.NewServer(New(cfg, nil, j))
	t.Cleanup(hs.Close)
	return &pushEnv{t: t, hs: hs, j: j, vapid: v, svc: svc}
}

// do sends a request with body (a string or a value to marshal) and cookies.
func (p *pushEnv) do(method, path string, body any, header http.Header) *http.Response {
	p.t.Helper()
	var r io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		r = strings.NewReader(b)
	default:
		raw, err := json.Marshal(b)
		if err != nil {
			p.t.Fatal(err)
		}
		r = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, p.hs.URL+path, r)
	if err != nil {
		p.t.Fatal(err)
	}
	for k, vs := range header {
		req.Header[k] = vs
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		p.t.Fatal(err)
	}
	p.t.Cleanup(func() { res.Body.Close() })
	return res
}

type subKeys struct {
	P256DH string `json:"p256dh"`
	Auth   string `json:"auth"`
}

type subBody struct {
	Endpoint string  `json:"endpoint"`
	Keys     subKeys `json:"keys"`
}

// subscription is a browser's PushSubscription.toJSON() for a fresh
// subscription named name at the fake push service.
func (p *pushEnv) subscription(name string) subBody {
	tg := p.svc.Subscribe(p.t, name)
	b64 := base64.RawURLEncoding.EncodeToString
	return subBody{Endpoint: tg.Endpoint, Keys: subKeys{P256DH: b64(tg.Keys.P256DH), Auth: b64(tg.Keys.Auth)}}
}

func (p *pushEnv) rows() []journal.PushSubscription {
	p.t.Helper()
	subs, err := p.j.PushSubscriptions()
	if err != nil {
		p.t.Fatal(err)
	}
	return subs
}

func deviceSetCookie(res *http.Response) *http.Cookie {
	for _, c := range res.Cookies() {
		if c.Name == deviceCookie {
			return c
		}
	}
	return nil
}

func TestPushKey(t *testing.T) {
	p := newPushEnv(t)
	res := p.do("GET", "/api/push", nil, nil)
	if res.StatusCode != 200 {
		t.Fatalf("GET /api/push: %d", res.StatusCode)
	}
	var got struct {
		PublicKey string `json:"publicKey"`
	}
	if err := json.NewDecoder(res.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got.PublicKey != p.vapid.PublicKey() {
		t.Errorf("publicKey %q, want %q", got.PublicKey, p.vapid.PublicKey())
	}

	// Push off: every push route is unknown.
	off := httptest.NewServer(New(Config{Static: fstest.MapFS{}}, nil, openJournal(t)))
	t.Cleanup(off.Close)
	for _, m := range []string{"GET /api/push", "PUT /api/push/subscription", "DELETE /api/push/subscription"} {
		method, path, _ := strings.Cut(m, " ")
		req, _ := http.NewRequest(method, off.URL+path, strings.NewReader(`{}`))
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 404 {
			t.Errorf("push off: %s: %d, want 404", m, res.StatusCode)
		}
	}
}

func TestPutPushSubscription(t *testing.T) {
	p := newPushEnv(t)
	sub := p.subscription("phone")
	res := p.do("PUT", "/api/push/subscription", sub, nil)
	if res.StatusCode != 204 {
		b, _ := io.ReadAll(res.Body)
		t.Fatalf("PUT: %d %s", res.StatusCode, b)
	}
	c := deviceSetCookie(res)
	if c == nil {
		t.Fatalf("no %s cookie set: %v", deviceCookie, res.Header["Set-Cookie"])
	}
	if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" || c.MaxAge != 34560000 || c.Secure {
		t.Errorf("cookie %+v", c)
	}
	if len(c.Value) != 22 {
		t.Errorf("device %q is not 22 chars", c.Value)
	}
	rows := p.rows()
	if len(rows) != 1 {
		t.Fatalf("rows %+v", rows)
	}
	r := rows[0]
	if r.Endpoint != sub.Endpoint || r.Device != c.Value || r.Origin != p.hs.URL || len(r.P256DH) != 65 || len(r.Auth) != 16 {
		t.Errorf("row %+v (origin want %s, device %s)", r, p.hs.URL, c.Value)
	}

	// The device keeps its cookie and its one row; a new subscription from
	// it replaces the old one.
	h := http.Header{"Cookie": {deviceCookie + "=" + c.Value}}
	again := p.subscription("phone2")
	res = p.do("PUT", "/api/push/subscription", again, h)
	if res.StatusCode != 204 {
		t.Fatalf("second PUT: %d", res.StatusCode)
	}
	if c2 := deviceSetCookie(res); c2 != nil {
		t.Errorf("second PUT set the cookie again: %+v", c2)
	}
	rows = p.rows()
	if len(rows) != 1 || rows[0].Endpoint != again.Endpoint || rows[0].Device != c.Value {
		t.Errorf("rows %+v, want only %s of device %s", rows, again.Endpoint, c.Value)
	}

	// Behind an https proxy the origin is https and the cookie Secure.
	res = p.do("PUT", "/api/push/subscription", p.subscription("tablet"), http.Header{"X-Forwarded-Proto": {"https"}})
	if res.StatusCode != 204 {
		t.Fatalf("https PUT: %d", res.StatusCode)
	}
	if c := deviceSetCookie(res); c == nil || !c.Secure {
		t.Errorf("https cookie %+v, want Secure", c)
	}
	var found bool
	for _, r := range p.rows() {
		if strings.HasSuffix(r.Endpoint, "/tablet") {
			found = true
			if want := "https://" + strings.TrimPrefix(p.hs.URL, "http://"); r.Origin != want {
				t.Errorf("origin %q, want %q", r.Origin, want)
			}
		}
	}
	if !found {
		t.Error("the https subscription was not stored")
	}
}

func TestPutPushSubscriptionRefuses(t *testing.T) {
	p := newPushEnv(t)
	good := p.subscription("ok")
	with := func(endpoint string) subBody { s := good; s.Endpoint = endpoint; return s }
	badKey := good
	badKey.Keys.P256DH = base64.RawURLEncoding.EncodeToString(make([]byte, 65)) // not a curve point
	shortAuth := good
	shortAuth.Keys.Auth = base64.RawURLEncoding.EncodeToString(make([]byte, 15))
	// Valid but for its size.
	big := map[string]any{"endpoint": good.Endpoint, "keys": good.Keys, "expirationTime": nil, "pad": strings.Repeat("x", 8<<10)}

	for name, body := range map[string]any{
		"http":      with("http://fcm.googleapis.com/x"),
		"unknown":   with("https://evil.example/x"),
		"ip":        with("https://127.0.0.1/x"),
		"userinfo":  with("https://user@fcm.googleapis.com/x"),
		"bad p256":  badKey,
		"auth 15":   shortAuth,
		"over 8 KB": big,
		"bad JSON":  `{"endpoint":`,
		"no keys":   `{"endpoint":"https://fcm.googleapis.com/fcm/send/x"}`,
	} {
		res := p.do("PUT", "/api/push/subscription", body, nil)
		b, _ := io.ReadAll(res.Body)
		if res.StatusCode != 400 || strings.TrimSpace(string(b)) != errCopyBadSubscriptionJSON {
			t.Errorf("%s: %d %s", name, res.StatusCode, b)
		}
		if c := deviceSetCookie(res); c != nil {
			t.Errorf("%s: refused but set a cookie", name)
		}
	}
	if rows := p.rows(); len(rows) != 0 {
		t.Errorf("refused subscriptions were stored: %+v", rows)
	}

	for _, ep := range []string{
		"https://fcm.googleapis.com/fcm/send/x",
		"https://web.push.apple.com/x",
		"https://updates.push.services.mozilla.com/wpush/v2/x",
		"https://wns2-par02p.notify.windows.com/w/?token=x",
	} {
		if res := p.do("PUT", "/api/push/subscription", with(ep), nil); res.StatusCode != 204 {
			t.Errorf("%s: %d, want 204", ep, res.StatusCode)
		}
	}
}

func TestEndpointAllowed(t *testing.T) {
	extra := []string{"http://127.0.0.1:9999/sub/"}
	for raw, want := range map[string]bool{
		"https://fcm.googleapis.com/fcm/send/x":                   true,
		"https://FCM.googleapis.com:443/fcm/send/x":               true,
		"https://updates.push.services.mozilla.com/wpush/v2/x":    true,
		"https://a.push.services.mozilla.com/x":                   true,
		"https://web.push.apple.com/x":                            true,
		"https://wns2-par02p.notify.windows.com/w/?token=x":       true,
		"https://push.apple.com/x":                                false, // the bare suffix
		"https://evilpush.apple.com/x":                            false,
		"https://fcm.googleapis.com.evil.example/x":               false,
		"https://user@fcm.googleapis.com/x":                       false,
		"http://fcm.googleapis.com/x":                             false,
		"https://127.0.0.1/x":                                     false,
		"fcm.googleapis.com/x":                                    false,
		"https://fcm.googleapis.com/" + strings.Repeat("x", 2048): false,
		"http://127.0.0.1:9999/sub/a":                             true,
		"http://127.0.0.1:9999/other":                             false,
		"http://127.0.0.1:9999@evil.example/sub/a":                false,
	} {
		if got := endpointAllowed(raw, extra); got != want {
			t.Errorf("endpointAllowed(%.60q) = %v, want %v", raw, got, want)
		}
	}
}

func TestDeletePushSubscription(t *testing.T) {
	p := newPushEnv(t)
	sub := p.subscription("phone")
	if res := p.do("PUT", "/api/push/subscription", sub, nil); res.StatusCode != 204 {
		t.Fatalf("PUT: %d", res.StatusCode)
	}
	if res := p.do("DELETE", "/api/push/subscription", map[string]string{"endpoint": sub.Endpoint}, nil); res.StatusCode != 204 {
		t.Fatalf("DELETE: %d", res.StatusCode)
	}
	if rows := p.rows(); len(rows) != 0 {
		t.Errorf("rows after delete: %+v", rows)
	}
	if res := p.do("DELETE", "/api/push/subscription", map[string]string{"endpoint": sub.Endpoint}, nil); res.StatusCode != 204 {
		t.Errorf("DELETE of an unknown endpoint: %d", res.StatusCode)
	}
	if res := p.do("DELETE", "/api/push/subscription", `{"endpoint":`, nil); res.StatusCode != 400 {
		t.Errorf("DELETE with bad JSON: %d", res.StatusCode)
	}
}

func TestPushAPINeedsLogin(t *testing.T) {
	j := openJournal(t)
	a, err := auth.New("zef", "s3cret", j, nil)
	if err != nil {
		t.Fatal(err)
	}
	v, err := push.GenerateVAPID()
	if err != nil {
		t.Fatal(err)
	}
	hs := httptest.NewServer(New(Config{Static: fstest.MapFS{}, Auth: a, Push: &PushConfig{VAPID: v}}, nil, j))
	t.Cleanup(hs.Close)
	for _, m := range []string{"GET /api/push", "PUT /api/push/subscription", "DELETE /api/push/subscription"} {
		method, path, _ := strings.Cut(m, " ")
		req, _ := http.NewRequest(method, hs.URL+path, strings.NewReader(`{}`))
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 401 {
			t.Errorf("%s without a session: %d, want 401", m, res.StatusCode)
		}
	}
}
