package push

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// Urgency is the push's Urgency header (RFC 8030 §5.3).
type Urgency string

const (
	UrgencyNormal Urgency = "normal"
	UrgencyHigh   Urgency = "high"
)

// Message is one push: the plaintext payload and its delivery headers.
type Message struct {
	Payload []byte
	TTL     time.Duration // how long the push service may hold it
	Urgency Urgency       // "" sends no header
	Topic   string        // "" sends no header; see TopicFor
}

// Target is where a push goes: a subscription's endpoint and keys, and the
// VAPID subject ("sub") to sign with.
type Target struct {
	Endpoint string
	Keys     Keys
	Subject  string
}

// Outcome is what became of a push.
type Outcome int

const (
	Delivered Outcome = iota // the push service accepted it
	Gone                     // the subscription is gone (404/410): delete it
	Failed                   // anything else; Send's error says why
)

func (o Outcome) String() string {
	switch o {
	case Delivered:
		return "Delivered"
	case Gone:
		return "Gone"
	case Failed:
		return "Failed"
	}
	return "Outcome(" + strconv.Itoa(int(o)) + ")"
}

const (
	defaultRetryAfter = 5 * time.Second
	maxRetryAfter     = 30 * time.Second
)

// defaultClient never follows a redirect: the endpoint was checked against
// the allowed push services, its target was not (a 3xx is Failed).
var defaultClient = &http.Client{
	Timeout:       30 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// Sender posts encrypted pushes to push services. It is safe for concurrent
// use.
type Sender struct {
	VAPID  *VAPID
	Client *http.Client                                     // nil: a client with a 30 s timeout that follows no redirect
	Now    func() time.Time                                 // nil: time.Now
	Sleep  func(ctx context.Context, d time.Duration) error // nil: waits for d or ctx
}

// Send encrypts m for t and posts it once, or twice when the push service
// answers 429 or 5xx (after its Retry-After: 5 s by default, at most 30 s).
// 404 and 410 are Gone with a nil error. Errors name the endpoint's host,
// never its path, which is the subscription's secret.
func (s *Sender) Send(ctx context.Context, t Target, m Message) (Outcome, error) {
	u, err := url.Parse(t.Endpoint)
	if err != nil || u.Host == "" {
		return Failed, errors.New("push: bad endpoint")
	}
	host := u.Host
	body, err := Encrypt(m.Payload, t.Keys)
	if err != nil {
		return Failed, fmt.Errorf("push %s: %w", host, err)
	}
	auth, err := s.VAPID.Authorization(t.Endpoint, t.Subject, s.now())
	if err != nil {
		return Failed, fmt.Errorf("push %s: %w", host, err)
	}
	for attempt := 0; ; attempt++ {
		code, retryAfter, err := s.post(ctx, t.Endpoint, body, auth, m)
		if err != nil {
			return Failed, fmt.Errorf("push %s: %w", host, err)
		}
		switch {
		case code >= 200 && code < 300:
			return Delivered, nil
		case code == http.StatusNotFound || code == http.StatusGone:
			return Gone, nil
		case (code == http.StatusTooManyRequests || code >= 500) && attempt == 0:
			if err := s.sleep(ctx, s.retryDelay(retryAfter)); err != nil {
				return Failed, fmt.Errorf("push %s: status %d, not retried: %w", host, code, err)
			}
		default:
			return Failed, fmt.Errorf("push %s: status %d", host, code)
		}
	}
}

func (s *Sender) post(ctx context.Context, endpoint string, body []byte, auth string, m Message) (code int, retryAfter string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, "", errors.New("bad request")
	}
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("TTL", strconv.FormatInt(int64(m.TTL/time.Second), 10))
	req.Header.Set("Authorization", auth)
	if m.Urgency != "" {
		req.Header.Set("Urgency", string(m.Urgency))
	}
	if m.Topic != "" {
		req.Header.Set("Topic", m.Topic)
	}
	client := s.Client
	if client == nil {
		client = defaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // *url.Error quotes the whole URL, path included
		}
		return 0, "", err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	return resp.StatusCode, resp.Header.Get("Retry-After"), nil
}

// retryDelay reads a Retry-After value: seconds or an HTTP date.
func (s *Sender) retryDelay(v string) time.Duration {
	d := defaultRetryAfter
	if n, err := strconv.Atoi(v); err == nil && n >= 0 {
		d = time.Duration(n) * time.Second
	} else if at, err := http.ParseTime(v); err == nil {
		d = max(0, at.Sub(s.now()))
	}
	return min(d, maxRetryAfter)
}

func (s *Sender) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Sender) sleep(ctx context.Context, d time.Duration) error {
	if s.Sleep != nil {
		return s.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
