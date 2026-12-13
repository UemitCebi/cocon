package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"strings"
	"time"
)

// TokenKind distinguishes login sessions from personal API tokens.
type TokenKind string

const (
	KindSession  TokenKind = "session"
	KindPersonal TokenKind = "personal"
	KindAgent    TokenKind = "agent"
)

// Token prefixes let secret scanners recognize leaked cocon tokens.
const (
	SessionPrefix  = "ccs_"
	PersonalPrefix = "cct_"
	AgentPrefix    = "cca_"
	secretBytes    = 32
)

// SessionTTL is the lifetime of a login session.
const SessionTTL = 24 * time.Hour

// NewToken returns a fresh secret of kind and its SHA-256 hash. Only the hash
// is stored; the secret is shown once.
func NewToken(kind TokenKind) (secret string, hash []byte, err error) {
	b := make([]byte, secretBytes)
	if _, err := rand.Read(b); err != nil {
		return "", nil, err
	}
	prefix := PersonalPrefix
	switch kind {
	case KindSession:
		prefix = SessionPrefix
	case KindAgent:
		prefix = AgentPrefix
	}
	secret = prefix + base64.RawURLEncoding.EncodeToString(b)
	return secret, HashToken(secret), nil
}

// HashToken returns the stored form of a secret. The secret has full
// entropy, so a fast hash is sufficient.
func HashToken(secret string) []byte {
	h := sha256.Sum256([]byte(secret))
	return h[:]
}

// LooksLikeToken reports whether s has a cocon token prefix and length; it
// spares the database a lookup for obviously wrong values.
func LooksLikeToken(s string) bool {
	if !strings.HasPrefix(s, SessionPrefix) && !strings.HasPrefix(s, PersonalPrefix) && !strings.HasPrefix(s, AgentPrefix) {
		return false
	}
	return len(s) == len(SessionPrefix)+base64.RawURLEncoding.EncodedLen(secretBytes)
}
