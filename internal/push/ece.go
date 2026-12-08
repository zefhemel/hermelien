package push

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
)

// RecordSize is the aes128gcm record size (rs) every push body declares.
const RecordSize = 4096

// MaxPlaintext is the most plaintext one record holds: the record size less
// the header (16 salt + 4 rs + 1 idlen + 65 key), the GCM tag and the 0x02
// padding delimiter.
const MaxPlaintext = RecordSize - 86 - 16 - 1

// Keys are a subscription's user-agent keys: its P-256 public key and its
// 16-byte authentication secret.
type Keys struct {
	P256DH []byte
	Auth   []byte
}

// ParseKeys decodes a subscription's keys as browsers send them (base64url,
// padded or not; std base64 is accepted too) and checks them.
func ParseKeys(p256dh, auth string) (Keys, error) {
	pub, err := decodeB64(p256dh)
	if err != nil {
		return Keys{}, fmt.Errorf("p256dh: %w", err)
	}
	if len(pub) != 65 {
		return Keys{}, fmt.Errorf("p256dh: %d bytes, want 65", len(pub))
	}
	if _, err := ecdh.P256().NewPublicKey(pub); err != nil {
		return Keys{}, fmt.Errorf("p256dh: %w", err)
	}
	sec, err := decodeB64(auth)
	if err != nil {
		return Keys{}, fmt.Errorf("auth: %w", err)
	}
	if len(sec) != 16 {
		return Keys{}, fmt.Errorf("auth: %d bytes, want 16", len(sec))
	}
	return Keys{P256DH: pub, Auth: sec}, nil
}

// decodeB64 reads base64url or std base64, with or without padding.
func decodeB64(s string) ([]byte, error) {
	s = strings.TrimRight(s, "=")
	s = strings.NewReplacer("+", "-", "/", "_").Replace(s)
	return base64.RawURLEncoding.DecodeString(s)
}

// Encrypt seals plaintext for one subscription as a single aes128gcm record
// (RFC 8291), with a fresh ephemeral key and salt.
func Encrypt(plaintext []byte, k Keys) ([]byte, error) {
	as, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	return encrypt(plaintext, k, as, salt)
}

// encrypt is Encrypt's deterministic core: RFC 8291 §3.3–3.4 key derivation
// and the RFC 8188 record layout.
func encrypt(plaintext []byte, k Keys, as *ecdh.PrivateKey, salt []byte) ([]byte, error) {
	if len(plaintext) > MaxPlaintext {
		return nil, fmt.Errorf("push: plaintext is %d bytes, max %d", len(plaintext), MaxPlaintext)
	}
	if len(salt) != 16 {
		return nil, errors.New("push: salt must be 16 bytes")
	}
	ua, err := ecdh.P256().NewPublicKey(k.P256DH)
	if err != nil {
		return nil, fmt.Errorf("push: p256dh: %w", err)
	}
	secret, err := as.ECDH(ua)
	if err != nil {
		return nil, err
	}
	asPub := as.PublicKey().Bytes()

	prkKey, err := hkdf.Extract(sha256.New, secret, k.Auth)
	if err != nil {
		return nil, err
	}
	info := "WebPush: info\x00" + string(k.P256DH) + string(asPub)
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

	body := make([]byte, 0, 86+len(plaintext)+1+gcm.Overhead())
	body = append(body, salt...)
	body = binary.BigEndian.AppendUint32(body, RecordSize)
	body = append(body, byte(len(asPub)))
	body = append(body, asPub...)
	record := append(append(make([]byte, 0, len(plaintext)+1), plaintext...), 0x02)
	return gcm.Seal(body, nonce, record, nil), nil
}
