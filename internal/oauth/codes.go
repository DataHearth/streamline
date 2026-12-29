package oauth

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"maps"
	"sync"
	"time"

	"github.com/datahearth/streamline/ent/apikey"
)

const codeTTL = time.Minute

// authorizationCode is what the user allowed, waiting for the client to come
// and get it. The resource is not in it: there is only one.
type authorizationCode struct {
	userID uint32
	// jti is the session the user consented from, and passwordHash the
	// account's when they did. Changing a password disconnects every app and
	// ends the other sessions: a code from before must not bring an app back.
	jti          string
	passwordHash string
	client       Client
	redirectURI  string
	challenge    string
	scope        apikey.Scope
	issuedAt     time.Time
}

// verifies reports whether verifier is what the S256 challenge was made from.
func (c authorizationCode) verifies(verifier string) bool {
	sum := sha256.Sum256([]byte(verifier))
	return subtle.ConstantTimeCompare(
		[]byte(base64.RawURLEncoding.EncodeToString(sum[:])),
		[]byte(c.challenge),
	) == 1
}

// validChallenge reports whether challenge is a SHA-256 digest in unpadded
// base64url, the only form an S256 one has.
func validChallenge(challenge string) bool {
	sum, err := base64.RawURLEncoding.DecodeString(challenge)
	return err == nil && len(sum) == sha256.Size
}

// codeStore holds the codes issued and not used yet, by hash.
type codeStore struct {
	mu      sync.Mutex
	pending map[string]authorizationCode
}

func (s *codeStore) put(hash string, c authorizationCode) {
	s.mu.Lock()
	defer s.mu.Unlock()
	maps.DeleteFunc(s.pending, func(_ string, c authorizationCode) bool {
		return time.Since(c.issuedAt) >= codeTTL
	})
	s.pending[hash] = c
}

// take returns a code still valid and forgets it, whatever the exchange that
// asked for it comes to.
func (s *codeStore) take(hash string) (authorizationCode, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.pending[hash]
	delete(s.pending, hash)
	return c, ok && time.Since(c.issuedAt) < codeTTL
}
