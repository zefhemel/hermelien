package push

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/asn1"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"math/big"
	"net/url"
	"os"
	"path/filepath"
	"time"
)

// VAPID is the server's application-server key pair (RFC 8292).
type VAPID struct {
	priv *ecdsa.PrivateKey
}

// NewVAPID wraps a P-256 private key.
func NewVAPID(priv *ecdsa.PrivateKey) (*VAPID, error) {
	if priv == nil || priv.Curve != elliptic.P256() {
		return nil, errors.New("push: VAPID key must be P-256")
	}
	return &VAPID{priv: priv}, nil
}

// GenerateVAPID makes a fresh key pair.
func GenerateVAPID() (*VAPID, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	return NewVAPID(priv)
}

// LoadOrCreateVAPID reads the PKCS#8 PEM key at path, or, when the file is
// missing, generates one and writes it there atomically with mode 0600
// (creating the directory with 0700). A file that exists but can't be read
// or isn't a P-256 key is an error and is left as it is.
func LoadOrCreateVAPID(path string) (*VAPID, error) {
	raw, err := os.ReadFile(path)
	if err == nil {
		return parseVAPID(path, raw)
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("push: read VAPID key: %w", err)
	}
	v, err := GenerateVAPID()
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(v.priv)
	if err != nil {
		return nil, err
	}
	if err := writeFileAtomic(path, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})); err != nil {
		return nil, fmt.Errorf("push: write VAPID key: %w", err)
	}
	return v, nil
}

func parseVAPID(path string, raw []byte) (*VAPID, error) {
	blk, _ := pem.Decode(raw)
	if blk == nil || blk.Type != "PRIVATE KEY" {
		return nil, fmt.Errorf("push: %s: no PRIVATE KEY PEM block", path)
	}
	key, err := x509.ParsePKCS8PrivateKey(blk.Bytes)
	if err != nil {
		return nil, fmt.Errorf("push: %s: %w", path, err)
	}
	priv, ok := key.(*ecdsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("push: %s: not an ECDSA key", path)
	}
	v, err := NewVAPID(priv)
	if err != nil {
		return nil, fmt.Errorf("%w (%s)", err, path)
	}
	return v, nil
}

// writeFileAtomic writes data to a 0600 temp file beside path and renames it
// into place, so a crash never leaves a half-written key.
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".vapid-*.tmp") // CreateTemp uses mode 0600
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp) // a no-op after the rename
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// PublicKey is the uncompressed public point, base64url without padding: the
// applicationServerKey browsers subscribe with.
func (v *VAPID) PublicKey() string {
	pub, err := v.priv.PublicKey.ECDH()
	if err != nil {
		panic(err) // unreachable: NewVAPID only admits P-256 keys
	}
	return base64.RawURLEncoding.EncodeToString(pub.Bytes())
}

// Authorization is the Authorization header for a push to endpoint:
// "vapid t=<ES256 JWT>, k=<public key>", valid for 12 hours from now.
func (v *VAPID) Authorization(endpoint, subject string, now time.Time) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("push: bad endpoint %q", endpoint)
	}
	claims, err := json.Marshal(struct {
		Aud string `json:"aud"`
		Exp int64  `json:"exp"`
		Sub string `json:"sub"`
	}{u.Scheme + "://" + u.Host, now.Add(12 * time.Hour).Unix(), subject})
	if err != nil {
		return "", err
	}
	enc := base64.RawURLEncoding
	signing := enc.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256"}`)) + "." + enc.EncodeToString(claims)
	digest := sha256.Sum256([]byte(signing))
	der, err := ecdsa.SignASN1(rand.Reader, v.priv, digest[:])
	if err != nil {
		return "", err
	}
	var rs struct{ R, S *big.Int }
	if _, err := asn1.Unmarshal(der, &rs); err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	rs.R.FillBytes(sig[:32])
	rs.S.FillBytes(sig[32:])
	return "vapid t=" + signing + "." + enc.EncodeToString(sig) + ", k=" + v.PublicKey(), nil
}
