package journal

import (
	"bytes"
	"testing"
	"time"
)

func sub(endpoint, device string, key byte, at time.Time) PushSubscription {
	return PushSubscription{
		Endpoint:  endpoint,
		P256DH:    bytes.Repeat([]byte{key}, 65),
		Auth:      bytes.Repeat([]byte{key + 1}, 16),
		Device:    device,
		Origin:    "https://h.ts.net",
		CreatedAt: at,
	}
}

func eqSub(t *testing.T, got, want PushSubscription) {
	t.Helper()
	if got.Endpoint != want.Endpoint || !bytes.Equal(got.P256DH, want.P256DH) || !bytes.Equal(got.Auth, want.Auth) ||
		got.Device != want.Device || got.Origin != want.Origin || !got.CreatedAt.Equal(want.CreatedAt) {
		t.Errorf("subscription = %+v, want %+v", got, want)
	}
}

func endpoints(t *testing.T, j *Journal) []string {
	t.Helper()
	subs, err := j.PushSubscriptions()
	if err != nil {
		t.Fatalf("PushSubscriptions: %v", err)
	}
	var out []string
	for _, s := range subs {
		out = append(out, s.Endpoint)
	}
	return out
}

func TestPushSubscriptionRoundTrip(t *testing.T) {
	j, _ := openTemp(t)
	t0 := time.UnixMilli(1_700_000_000_000)
	a := sub("https://push.example/a", "d1", 1, t0)
	b := sub("https://push.example/b", "d2", 3, t0.Add(time.Second))
	for _, s := range []PushSubscription{a, b} {
		if err := j.PutPushSubscription(s); err != nil {
			t.Fatalf("Put: %v", err)
		}
	}
	subs, err := j.PushSubscriptions()
	if err != nil {
		t.Fatal(err)
	}
	if len(subs) != 2 {
		t.Fatalf("got %d subscriptions, want 2", len(subs))
	}
	eqSub(t, subs[0], a)
	eqSub(t, subs[1], b)

	a2 := sub(a.Endpoint, "d1", 7, t0.Add(time.Hour))
	if err := j.PutPushSubscription(a2); err != nil {
		t.Fatal(err)
	}
	subs, _ = j.PushSubscriptions()
	if len(subs) != 2 {
		t.Fatalf("after re-put: %d subscriptions, want 2", len(subs))
	}
	want := a2
	want.CreatedAt = t0 // keeps the first created_at
	eqSub(t, subs[0], want)

	ok, err := j.DeletePushSubscription(a.Endpoint)
	if err != nil || !ok {
		t.Fatalf("Delete = %v, %v; want true, nil", ok, err)
	}
	ok, err = j.DeletePushSubscription(a.Endpoint)
	if err != nil || ok {
		t.Fatalf("second Delete = %v, %v; want false, nil", ok, err)
	}
	if got := endpoints(t, j); len(got) != 1 || got[0] != b.Endpoint {
		t.Errorf("after delete: %v", got)
	}
}

func TestPutPushSubscriptionReplacesDevice(t *testing.T) {
	j, _ := openTemp(t)
	t0 := time.UnixMilli(1_700_000_000_000)
	for i, s := range []PushSubscription{
		sub("https://push.example/a", "d1", 1, t0),
		sub("https://push.example/b", "d1", 3, t0.Add(time.Second)),
	} {
		if err := j.PutPushSubscription(s); err != nil {
			t.Fatalf("Put %d: %v", i, err)
		}
	}
	if got := endpoints(t, j); len(got) != 1 || got[0] != "https://push.example/b" {
		t.Fatalf("same device: %v, want only b", got)
	}
	for _, s := range []PushSubscription{
		sub("https://push.example/c", "", 5, t0.Add(2*time.Second)),
		sub("https://push.example/d", "", 7, t0.Add(3*time.Second)),
	} {
		if err := j.PutPushSubscription(s); err != nil {
			t.Fatal(err)
		}
	}
	got := endpoints(t, j)
	want := []string{"https://push.example/b", "https://push.example/c", "https://push.example/d"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}
