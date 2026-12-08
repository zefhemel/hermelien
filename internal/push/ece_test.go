package push

import (
	"bytes"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"strings"
	"testing"
)

func b64(t *testing.T, s string) []byte {
	t.Helper()
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		t.Fatalf("decode %q: %v", s, err)
	}
	return b
}

// RFC 8291 §5 / Appendix A.
const (
	rfcPlaintext = "V2hlbiBJIGdyb3cgdXAsIEkgd2FudCB0byBiZSBhIHdhdGVybWVsb24"
	rfcASPriv    = "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"
	rfcUAPublic  = "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4"
	rfcAuth      = "BTBZMqHH6r4Tts7J_aSIgg"
	rfcSalt      = "DGv6ra1nlYgDCS1FRnbzlw"
	rfcBody      = "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPTpK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN"
)

func TestEncryptRFC8291Example(t *testing.T) {
	as, err := ecdh.P256().NewPrivateKey(b64(t, rfcASPriv))
	if err != nil {
		t.Fatal(err)
	}
	k, err := ParseKeys(rfcUAPublic, rfcAuth)
	if err != nil {
		t.Fatal(err)
	}
	body, err := encrypt(b64(t, rfcPlaintext), k, as, b64(t, rfcSalt))
	if err != nil {
		t.Fatal(err)
	}
	if got := base64.RawURLEncoding.EncodeToString(body); got != rfcBody {
		t.Errorf("body\n got %s\nwant %s", got, rfcBody)
	}
}

func testKeys(t *testing.T) Keys {
	t.Helper()
	ua, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, 16)
	rand.Read(auth)
	return Keys{P256DH: ua.PublicKey().Bytes(), Auth: auth}
}

func TestEncryptFreshEachTime(t *testing.T) {
	k := testKeys(t)
	pt := []byte("synthetic test message")
	a, err := Encrypt(pt, k)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Encrypt(pt, k)
	if err != nil {
		t.Fatal(err)
	}
	want := 86 + len(pt) + 1 + 16
	if len(a) != want || len(b) != want {
		t.Fatalf("len = %d, %d; want %d", len(a), len(b), want)
	}
	if bytes.Equal(a[:16], b[:16]) {
		t.Error("salt reused")
	}
	if bytes.Equal(a[21:86], b[21:86]) {
		t.Error("ephemeral key reused")
	}
}

func TestEncryptTooLong(t *testing.T) {
	k := testKeys(t)
	if _, err := Encrypt(make([]byte, MaxPlaintext+1), k); err == nil {
		t.Error("no error for MaxPlaintext+1 bytes")
	}
	if _, err := Encrypt(make([]byte, MaxPlaintext), k); err != nil {
		t.Errorf("MaxPlaintext bytes: %v", err)
	}
}

func TestParseKeys(t *testing.T) {
	k, err := ParseKeys(rfcUAPublic, rfcAuth)
	if err != nil {
		t.Fatalf("valid keys: %v", err)
	}
	if len(k.P256DH) != 65 || len(k.Auth) != 16 {
		t.Errorf("lengths %d, %d", len(k.P256DH), len(k.Auth))
	}

	enc := base64.RawURLEncoding.EncodeToString
	ua := b64(t, rfcUAPublic)
	offCurve := bytes.Clone(ua)
	offCurve[64] ^= 1

	padded := base64.URLEncoding.EncodeToString(ua)
	if !strings.HasSuffix(padded, "=") {
		t.Fatal("test expects padding")
	}
	if _, err := ParseKeys(padded, base64.URLEncoding.EncodeToString(b64(t, rfcAuth))); err != nil {
		t.Errorf("padded base64url: %v", err)
	}
	if _, err := ParseKeys(base64.StdEncoding.EncodeToString(ua), base64.StdEncoding.EncodeToString(b64(t, rfcAuth))); err != nil {
		t.Errorf("std base64: %v", err)
	}

	bad := []struct{ name, p256dh, auth string }{
		{"64-byte p256dh", enc(ua[:64]), rfcAuth},
		{"point not on curve", enc(offCurve), rfcAuth},
		{"15-byte auth", rfcUAPublic, enc(make([]byte, 15))},
		{"non-base64 p256dh", "not base64!!", rfcAuth},
		{"non-base64 auth", rfcUAPublic, "***"},
	}
	for _, c := range bad {
		if _, err := ParseKeys(c.p256dh, c.auth); err == nil {
			t.Errorf("%s: no error", c.name)
		}
	}
}
