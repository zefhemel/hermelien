package pushtest

import (
	"bytes"
	"net/http"
	"testing"
	"time"

	"hermelien/internal/push"
)

func post(t *testing.T, target push.Target, plaintext []byte) int {
	t.Helper()
	body, err := push.Encrypt(plaintext, target.Keys)
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodPost, target.Endpoint, bytes.NewReader(body))
	req.Header.Set("Content-Encoding", "aes128gcm")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func TestServiceDecrypts(t *testing.T) {
	s := New(t)
	a := s.Subscribe(t, "a")
	b := s.Subscribe(t, "b")
	if a.Endpoint != s.URL+"/sub/a" {
		t.Errorf("endpoint = %q", a.Endpoint)
	}
	if bytes.Equal(a.Keys.P256DH, b.Keys.P256DH) || bytes.Equal(a.Keys.Auth, b.Keys.Auth) {
		t.Error("subscriptions share keys")
	}
	if code := post(t, a, []byte("hello a")); code != http.StatusCreated {
		t.Errorf("status = %d, want 201", code)
	}
	if code := post(t, b, bytes.Repeat([]byte("b"), push.MaxPlaintext)); code != http.StatusCreated {
		t.Errorf("status = %d, want 201", code)
	}
	got := s.Wait(t, 2, time.Second)
	if got[0].Name != "a" || string(got[0].Plaintext) != "hello a" || got[0].Header.Get("Content-Encoding") != "aes128gcm" {
		t.Errorf("first = %+v", got[0])
	}
	if got[1].Name != "b" || len(got[1].Plaintext) != push.MaxPlaintext {
		t.Errorf("second = %s, %d bytes", got[1].Name, len(got[1].Plaintext))
	}
}

func TestServiceRespond(t *testing.T) {
	s := New(t)
	a := s.Subscribe(t, "a")
	s.Respond("a", 429, 410)
	s.RetryAfter("a", "3")
	for _, want := range []int{429, 410, 201, 201} {
		if code := post(t, a, []byte("x")); code != want {
			t.Errorf("status = %d, want %d", code, want)
		}
	}
	if n := len(s.Received()); n != 4 {
		t.Errorf("received %d, want 4", n)
	}
}

func TestServiceUnknownSubscriptionIsGone(t *testing.T) {
	s := New(t)
	a := s.Subscribe(t, "a")
	a.Endpoint = s.URL + "/sub/nobody"
	if code := post(t, a, []byte("x")); code != http.StatusGone {
		t.Errorf("status = %d, want 410", code)
	}
}
