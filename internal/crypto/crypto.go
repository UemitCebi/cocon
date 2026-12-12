// Package crypto implements envelope encryption for credentials (SPEC §11,
// ADR 0017): data is sealed with a random data key, the data key with the
// tenant key, the tenant key with the installation's master key. All layers
// use AES-256-GCM with associated data that binds a ciphertext to its owner,
// so a row copied to another tenant or credential does not decrypt.
package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// KeySize is the size of every key (AES-256).
const KeySize = 32

// ErrDecrypt is returned for any authentication failure (wrong key, tampered
// data or associated data that does not match).
var ErrDecrypt = errors.New("crypto: decryption failed")

// MasterKey wraps tenant keys. Its ID (a hash prefix) is stored next to each
// wrapped key so keys can be rotated later without guessing.
type MasterKey struct {
	id  string
	key []byte
}

// ParseMasterKey decodes a base64 (std or URL) encoded 32-byte key.
func ParseMasterKey(s string) (*MasterKey, error) {
	s = strings.TrimSpace(s)
	var key []byte
	var err error
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if key, err = enc.DecodeString(s); err == nil {
			break
		}
	}
	if err != nil {
		return nil, errors.New("crypto: master key must be base64")
	}
	if len(key) != KeySize {
		return nil, fmt.Errorf("crypto: master key must be %d bytes, got %d", KeySize, len(key))
	}
	sum := sha256.Sum256(append([]byte("cocon-master-key-id:"), key...))
	return &MasterKey{id: "mk_" + hex.EncodeToString(sum[:6]), key: key}, nil
}

// ID identifies the master key without revealing it.
func (m *MasterKey) ID() string { return m.id }

// NewKey returns a random 32-byte key.
func NewKey() []byte {
	k := make([]byte, KeySize)
	if _, err := rand.Read(k); err != nil {
		panic("crypto: random source failed: " + err.Error()) // never happens on supported platforms
	}
	return k
}

// WrapTenantKey seals a tenant key with the master key, bound to the tenant.
func (m *MasterKey) WrapTenantKey(tenantKey []byte, tenantID string) ([]byte, error) {
	return Seal(m.key, tenantKey, []byte("tenant-key:"+tenantID))
}

// UnwrapTenantKey opens a wrapped tenant key.
func (m *MasterKey) UnwrapTenantKey(wrapped []byte, tenantID string) ([]byte, error) {
	return Open(m.key, wrapped, []byte("tenant-key:"+tenantID))
}

// Sealed is an encrypted payload with its wrapped data key.
type Sealed struct {
	Ciphertext []byte
	WrappedKey []byte
}

// SealData encrypts plaintext with a fresh data key, wraps that key with the
// tenant key, and binds both to aad (e.g. tenant and credential ID).
func SealData(tenantKey, plaintext, aad []byte) (Sealed, error) {
	dek := NewKey()
	ct, err := Seal(dek, plaintext, aad)
	if err != nil {
		return Sealed{}, err
	}
	wk, err := Seal(tenantKey, dek, append([]byte("data-key:"), aad...))
	if err != nil {
		return Sealed{}, err
	}
	return Sealed{Ciphertext: ct, WrappedKey: wk}, nil
}

// OpenData reverses SealData.
func OpenData(tenantKey []byte, s Sealed, aad []byte) ([]byte, error) {
	dek, err := Open(tenantKey, s.WrappedKey, append([]byte("data-key:"), aad...))
	if err != nil {
		return nil, err
	}
	return Open(dek, s.Ciphertext, aad)
}

// Seal encrypts with AES-256-GCM; the random nonce is prepended.
func Seal(key, plaintext, aad []byte) ([]byte, error) {
	gcm, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return gcm.Seal(nonce, nonce, plaintext, aad), nil
}

// Open decrypts the output of Seal.
func Open(key, sealed, aad []byte) ([]byte, error) {
	gcm, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	if len(sealed) < gcm.NonceSize()+gcm.Overhead() {
		return nil, ErrDecrypt
	}
	n := gcm.NonceSize()
	pt, err := gcm.Open(nil, sealed[:n], sealed[n:], aad)
	if err != nil {
		return nil, ErrDecrypt
	}
	return pt, nil
}

func newGCM(key []byte) (cipher.AEAD, error) {
	if len(key) != KeySize {
		return nil, fmt.Errorf("crypto: key must be %d bytes", KeySize)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}
