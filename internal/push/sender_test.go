package push_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hermelien/internal/push"
	"hermelien/internal/push/pushtest"
)

type sleeps struct {
	mu  sync.Mutex
	got []time.Duration
}

func (s *sleeps) sleep(_ context.Context, d time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.got = append(s.got, d)
	return nil
}

func (s *sleeps) list() []time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]time.Duration(nil), s.got...)
}

func newSender(t *testing.T) (*push.Sender, *sleeps) {
	t.Helper()
	v, err := push.GenerateVAPID()
	if err != nil {
		t.Fatal(err)
	}
	sl := &sleeps{}
	return &push.Sender{VAPID: v, Sleep: sl.sleep}, sl
}

func message(payload string) push.Message {
	return push.Message{Payload: []byte(payload), TTL: time.Hour, Urgency: push.UrgencyHigh, Topic: push.TopicFor("default/p:1")}
}

func TestSendDelivers(t *testing.T) {
	svc := pushtest.New(t)
	s, sl := newSender(t)
	target := svc.Subscribe(t, "phone")
	m := message(`{"web_push":8030}`)
	out, err := s.Send(context.Background(), target, m)
	if out != push.Delivered || err != nil {
		t.Fatalf("Send = %v, %v; want Delivered, nil", out, err)
	}
	got := svc.Received()
	if len(got) != 1 {
		t.Fatalf("service got %d requests, want 1", len(got))
	}
	r := got[0]
	if r.Name != "phone" {
		t.Errorf("name = %q", r.Name)
	}
	for k, want := range map[string]string{
		"Content-Encoding": "aes128gcm",
		"Content-Type":     "application/octet-stream",
		"TTL":              "3600",
		"Urgency":          "high",
		"Topic":            push.TopicFor("default/p:1"),
	} {
		if v := r.Header.Get(k); v != want {
			t.Errorf("%s = %q, want %q", k, v, want)
		}
	}
	if a := r.Header.Get("Authorization"); !strings.HasPrefix(a, "vapid t=") || !strings.Contains(a, ", k="+s.VAPID.PublicKey()) {
		t.Errorf("Authorization = %q", a)
	}
	if !bytes.Equal(r.Plaintext, m.Payload) {
		t.Errorf("plaintext = %q, want %q", r.Plaintext, m.Payload)
	}
	if len(sl.list()) != 0 {
		t.Errorf("slept %v on a delivered push", sl.list())
	}
}

func TestSendOmitsEmptyOptionalHeaders(t *testing.T) {
	svc := pushtest.New(t)
	s, _ := newSender(t)
	out, err := s.Send(context.Background(), svc.Subscribe(t, "phone"), push.Message{Payload: []byte("hi")})
	if out != push.Delivered || err != nil {
		t.Fatalf("Send = %v, %v", out, err)
	}
	h := svc.Received()[0].Header
	if h.Get("TTL") != "0" {
		t.Errorf("TTL = %q, want 0 (the header is required)", h.Get("TTL"))
	}
	for _, k := range []string{"Urgency", "Topic"} {
		if _, ok := h[k]; ok {
			t.Errorf("%s sent though empty", k)
		}
	}
}

func TestSendGonePrunes(t *testing.T) {
	for _, code := range []int{410, 404} {
		svc := pushtest.New(t)
		s, sl := newSender(t)
		target := svc.Subscribe(t, "phone")
		svc.Respond("phone", code)
		out, err := s.Send(context.Background(), target, message("x"))
		if out != push.Gone || err != nil {
			t.Errorf("%d: Send = %v, %v; want Gone, nil", code, out, err)
		}
		if n := len(svc.Received()); n != 1 || len(sl.list()) != 0 {
			t.Errorf("%d: %d requests, slept %v; want 1, none", code, n, sl.list())
		}
	}
}

func TestSendRetriesOnce(t *testing.T) {
	for _, tc := range []struct {
		name       string
		codes      []int
		retryAfter string
		want       push.Outcome
		requests   int
		slept      time.Duration
	}{
		{"429 then ok", []int{429, 201}, "2", push.Delivered, 2, 2 * time.Second},
		{"503 twice", []int{503, 503}, "", push.Failed, 2, 5 * time.Second},
		{"capped", []int{500, 201}, "120", push.Delivered, 2, 30 * time.Second},
		{"missing header", []int{429, 201}, "", push.Delivered, 2, 5 * time.Second},
		{"bad header", []int{429, 201}, "soon", push.Delivered, 2, 5 * time.Second},
		{"zero", []int{503, 201}, "0", push.Delivered, 2, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := pushtest.New(t)
			s, sl := newSender(t)
			target := svc.Subscribe(t, "phone")
			svc.Respond("phone", tc.codes...)
			svc.RetryAfter("phone", tc.retryAfter)
			out, err := s.Send(context.Background(), target, message("x"))
			if out != tc.want {
				t.Errorf("Send = %v, %v; want %v", out, err, tc.want)
			}
			if (err != nil) != (tc.want == push.Failed) {
				t.Errorf("err = %v", err)
			}
			if n := len(svc.Received()); n != tc.requests {
				t.Errorf("%d requests, want %d", n, tc.requests)
			}
			if got := sl.list(); len(got) != 1 || got[0] != tc.slept {
				t.Errorf("slept %v, want once for %v", got, tc.slept)
			}
		})
	}
}

func TestSendRetryAfterDate(t *testing.T) {
	svc := pushtest.New(t)
	s, sl := newSender(t)
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }
	target := svc.Subscribe(t, "phone")
	svc.Respond("phone", 429, 201)
	svc.RetryAfter("phone", now.Add(7*time.Second).Format(httpTime))
	if out, err := s.Send(context.Background(), target, message("x")); out != push.Delivered {
		t.Fatalf("Send = %v, %v", out, err)
	}
	if got := sl.list(); len(got) != 1 || got[0] != 7*time.Second {
		t.Errorf("slept %v, want 7s", got)
	}
}

const httpTime = "Mon, 02 Jan 2006 15:04:05 GMT"

func TestSendStopsWhenSleepIsCancelled(t *testing.T) {
	svc := pushtest.New(t)
	s, _ := newSender(t)
	s.Sleep = func(ctx context.Context, d time.Duration) error { return context.Canceled }
	target := svc.Subscribe(t, "phone")
	svc.Respond("phone", 503, 201)
	out, err := s.Send(context.Background(), target, message("x"))
	if out != push.Failed || err == nil {
		t.Errorf("Send = %v, %v; want Failed with an error", out, err)
	}
	if n := len(svc.Received()); n != 1 {
		t.Errorf("%d requests, want 1", n)
	}
}

func TestSendOtherFailure(t *testing.T) {
	svc := pushtest.New(t)
	s, sl := newSender(t)
	target := svc.Subscribe(t, "secret-path-token")
	svc.Respond("secret-path-token", 400)
	out, err := s.Send(context.Background(), target, message("x"))
	if out != push.Failed || err == nil {
		t.Fatalf("Send = %v, %v; want Failed with an error", out, err)
	}
	host := strings.TrimPrefix(svc.URL, "http://")
	if msg := err.Error(); !strings.Contains(msg, "400") || !strings.Contains(msg, host) || strings.Contains(msg, "secret-path-token") {
		t.Errorf("error %q: want status and host %q, not the path", msg, host)
	}
	if len(sl.list()) != 0 || len(svc.Received()) != 1 {
		t.Errorf("400 was retried")
	}
}

func TestSendUnreachableHidesPath(t *testing.T) {
	svc := pushtest.New(t)
	s, _ := newSender(t)
	target := svc.Subscribe(t, "secret-path-token")
	target.Endpoint = "http://127.0.0.1:1/sub/secret-path-token"
	out, err := s.Send(context.Background(), target, message("x"))
	if out != push.Failed || err == nil {
		t.Fatalf("Send = %v, %v; want Failed with an error", out, err)
	}
	if strings.Contains(err.Error(), "secret-path-token") {
		t.Errorf("error %q leaks the endpoint path", err)
	}
}

// A push service that redirects is not followed: the body and the VAPID
// token go to the subscription's endpoint only.
func TestSendDoesNotFollowRedirects(t *testing.T) {
	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { elsewhere.Add(1) }))
	t.Cleanup(other.Close)
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/steal", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redir.Close)
	svc := pushtest.New(t)
	s, _ := newSender(t)
	target := svc.Subscribe(t, "d")
	target.Endpoint = redir.URL + "/sub/d"
	out, err := s.Send(context.Background(), target, message("x"))
	if out != push.Failed || err == nil || !strings.Contains(err.Error(), "307") {
		t.Errorf("Send = %v, %v; want Failed with status 307", out, err)
	}
	if n := elsewhere.Load(); n != 0 {
		t.Errorf("the redirect was followed %d times", n)
	}
}
