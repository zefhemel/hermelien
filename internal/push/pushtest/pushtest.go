// Package pushtest is a fake Web Push service for tests: it holds the
// user-agent keys of the subscriptions it hands out, records every push it
// receives, decrypts it (RFC 8291, receiver side), and answers status codes
// the test chooses.
package pushtest

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"hermelien/internal/push"
)

// Received is one push the service got.
type Received struct {
	Name      string // the subscription's name
	Header    http.Header
	Plaintext []byte // nil if it didn't decrypt
}

type subscription struct {
	key        *ecdh.PrivateKey
	auth       []byte
	codes      []int // next responses
	retryAfter string
}

// Service is a running fake push service.
type Service struct {
	URL string

	t        testing.TB
	mu       sync.Mutex
	subs     map[string]*subscription
	received []Received
}

// New starts a service, closed when the test ends.
func New(t testing.TB) *Service {
	t.Helper()
	s := &Service{t: t, subs: map[string]*subscription{}}
	srv := httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(srv.Close)
	s.URL = srv.URL
	return s
}

// Subscribe makes a subscription named name, at s.URL+"/sub/"+name, with a
// fresh key pair and auth secret.
func (s *Service) Subscribe(t testing.TB, name string) push.Target {
	t.Helper()
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, 16)
	if _, err := rand.Read(auth); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.subs[name] = &subscription{key: key, auth: auth}
	s.mu.Unlock()
	return push.Target{
		Endpoint: s.URL + "/sub/" + name,
		Keys:     push.Keys{P256DH: key.PublicKey().Bytes(), Auth: auth},
		Subject:  "mailto:owner@hermelien.invalid",
	}
}

// Respond queues the status codes of the next pushes to name; after them the
// service answers 201 again.
func (s *Service) Respond(name string, codes ...int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sub := s.sub(name); sub != nil {
		sub.codes = append(sub.codes, codes...)
	}
}

// RetryAfter sets the Retry-After header of name's non-2xx answers ("" for
// none).
func (s *Service) RetryAfter(name, value string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sub := s.sub(name); sub != nil {
		sub.retryAfter = value
	}
}

// sub returns the subscription named name (s.mu held), failing the test if
// there is none.
func (s *Service) sub(name string) *subscription {
	sub := s.subs[name]
	if sub == nil {
		s.t.Errorf("pushtest: no subscription %q", name)
	}
	return sub
}

// Received returns the pushes received so far, in order.
func (s *Service) Received() []Received {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Received(nil), s.received...)
}

// Wait waits up to d for at least n pushes and returns them all; it fails the
// test on timeout.
func (s *Service) Wait(t testing.TB, n int, d time.Duration) []Received {
	t.Helper()
	deadline := time.Now().Add(d)
	for {
		got := s.Received()
		if len(got) >= n {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("pushtest: got %d pushes in %v, want %d", len(got), d, n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (s *Service) serve(w http.ResponseWriter, r *http.Request) {
	name, ok := strings.CutPrefix(r.URL.Path, "/sub/")
	if !ok || r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sub := s.subs[name]
	if sub == nil {
		w.WriteHeader(http.StatusGone)
		return
	}
	plain, err := decrypt(body, sub.key, sub.auth)
	if err != nil {
		s.t.Errorf("pushtest: push to %q: %v", name, err)
	}
	s.received = append(s.received, Received{Name: name, Header: r.Header.Clone(), Plaintext: plain})
	code := http.StatusCreated
	if len(sub.codes) > 0 {
		code, sub.codes = sub.codes[0], sub.codes[1:]
	}
	if code >= 300 && sub.retryAfter != "" {
		w.Header().Set("Retry-After", sub.retryAfter)
	}
	w.WriteHeader(code)
}

// decrypt opens a single-record aes128gcm body (RFC 8188 header: salt, rs,
// idlen, keyid = the sender's public key) as the user agent (RFC 8291).
func decrypt(body []byte, ua *ecdh.PrivateKey, auth []byte) ([]byte, error) {
	if len(body) < 21 {
		return nil, errors.New("body shorter than its header")
	}
	salt, rs, idlen := body[:16], binary.BigEndian.Uint32(body[16:20]), int(body[20])
	if len(body) < 21+idlen {
		return nil, errors.New("body shorter than its key id")
	}
	asPubBytes, ciphertext := body[21:21+idlen], body[21+idlen:]
	if uint32(len(ciphertext)) > rs {
		return nil, errors.New("more than one record")
	}
	asPub, err := ecdh.P256().NewPublicKey(asPubBytes)
	if err != nil {
		return nil, err
	}
	secret, err := ua.ECDH(asPub)
	if err != nil {
		return nil, err
	}
	prkKey, err := hkdf.Extract(sha256.New, secret, auth)
	if err != nil {
		return nil, err
	}
	info := "WebPush: info\x00" + string(ua.PublicKey().Bytes()) + string(asPubBytes)
	ikm, err := hkdf.Expand(sha256.New, prkKey, info, 32)
	if err != nil {
		return nil, err
	}
	prk, err := hkdf.Extract(sha256.New, ikm, salt)
	if err != nil {
		return nil, err
	}
	cek, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	record, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return nil, err
	}
	end := len(record)
	for end > 0 && record[end-1] == 0 {
		end--
	}
	if end == 0 || record[end-1] != 0x02 {
		return nil, errors.New("no last-record delimiter")
	}
	return record[:end-1], nil
}
