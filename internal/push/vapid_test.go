package push

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoadOrCreateVAPID(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sub", "vapid.pem")
	v1, err := LoadOrCreateVAPID(path)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, want 0600", fi.Mode().Perm())
	}
	raw, _ := os.ReadFile(path)
	if blk, _ := pem.Decode(raw); blk == nil || blk.Type != "PRIVATE KEY" {
		t.Errorf("not a PRIVATE KEY PEM block: %q", raw)
	}
	v2, err := LoadOrCreateVAPID(path)
	if err != nil {
		t.Fatal(err)
	}
	if v1.PublicKey() != v2.PublicKey() {
		t.Error("second load returned a different key")
	}
	if pk := b64(t, v1.PublicKey()); len(pk) != 65 || pk[0] != 4 {
		t.Errorf("public key not a 65-byte uncompressed point: %d bytes", len(pk))
	}

	garbage := filepath.Join(dir, "garbage.pem")
	junk := []byte("not a key\n")
	if err := os.WriteFile(garbage, junk, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreateVAPID(garbage); err == nil {
		t.Error("garbage file: no error")
	}
	if after, _ := os.ReadFile(garbage); !bytes.Equal(after, junk) {
		t.Error("garbage file was overwritten")
	}
}

func TestAuthorizationJWT(t *testing.T) {
	v, err := GenerateVAPID()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	h, err := v.Authorization("https://fcm.googleapis.com/fcm/send/abc", "https://box.tail1.ts.net", now)
	if err != nil {
		t.Fatal(err)
	}
	rest, ok := strings.CutPrefix(h, "vapid t=")
	if !ok {
		t.Fatalf("header %q", h)
	}
	jwt, k, ok := strings.Cut(rest, ", k=")
	if !ok {
		t.Fatalf("header %q", h)
	}
	if k != v.PublicKey() {
		t.Errorf("k = %q, want %q", k, v.PublicKey())
	}
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		t.Fatalf("jwt %q", jwt)
	}
	var hdr map[string]string
	if err := json.Unmarshal(b64(t, parts[0]), &hdr); err != nil {
		t.Fatal(err)
	}
	if hdr["typ"] != "JWT" || hdr["alg"] != "ES256" || len(hdr) != 2 {
		t.Errorf("header = %v", hdr)
	}
	var claims struct {
		Aud string `json:"aud"`
		Exp int64  `json:"exp"`
		Sub string `json:"sub"`
	}
	if err := json.Unmarshal(b64(t, parts[1]), &claims); err != nil {
		t.Fatal(err)
	}
	if claims.Aud != "https://fcm.googleapis.com" {
		t.Errorf("aud = %q", claims.Aud)
	}
	if claims.Exp != now.Add(12*time.Hour).Unix() {
		t.Errorf("exp = %d", claims.Exp)
	}
	if claims.Sub != "https://box.tail1.ts.net" {
		t.Errorf("sub = %q", claims.Sub)
	}
	sig := b64(t, parts[2])
	if len(sig) != 64 {
		t.Fatalf("signature is %d bytes", len(sig))
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	r := new(big.Int).SetBytes(sig[:32])
	s := new(big.Int).SetBytes(sig[32:])
	if !ecdsa.Verify(&v.priv.PublicKey, digest[:], r, s) {
		t.Error("signature does not verify")
	}
}

func TestAuthorizationAudKeepsPort(t *testing.T) {
	v, err := GenerateVAPID()
	if err != nil {
		t.Fatal(err)
	}
	h, err := v.Authorization("https://127.0.0.1:8443/push/x", "mailto:owner@hermelien.invalid", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	jwt := strings.TrimPrefix(strings.Split(h, ", k=")[0], "vapid t=")
	claims, _ := base64.RawURLEncoding.DecodeString(strings.Split(jwt, ".")[1])
	if !strings.Contains(string(claims), `"aud":"https://127.0.0.1:8443"`) {
		t.Errorf("claims %s", claims)
	}
	if _, err := v.Authorization("not a url", "mailto:x@y.invalid", time.Now()); err == nil {
		t.Error("bad endpoint: no error")
	}
}

func TestNewVAPIDRejectsOtherCurves(t *testing.T) {
	if _, err := NewVAPID(nil); err == nil {
		t.Error("nil key: no error")
	}
	p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewVAPID(p384); err == nil {
		t.Error("P-384 key: no error")
	}
	p256, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewVAPID(p256); err != nil {
		t.Errorf("P-256 key: %v", err)
	}
}
