package oauth

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"strings"
	"time"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/internal/db"
)

// refreshGrace is how long a retired refresh token still answers what replaced
// it: an answer can be lost on the way, and a client can refresh twice at once.
const refreshGrace = time.Minute

type rotation struct {
	tokens TokenResponse
	at     time.Time
}

// rotationMemory holds the tokens of the last minute's rotations, by the hash
// of the refresh token each one retired. The database only has hashes, so
// repeating an answer takes the answer itself. Service.exchangeMu guards it.
type rotationMemory struct {
	recent map[string]rotation
}

func (m *rotationMemory) remember(retiredHash string, r rotation) {
	maps.DeleteFunc(m.recent, func(_ string, r rotation) bool {
		return time.Since(r.at) >= refreshGrace
	})
	m.recent[retiredHash] = r
}

// replacement returns what a token retired less than refreshGrace ago is
// answered. When what replaced it has been retired too, that is the end of the
// chain: a client that fell two behind would be handed dead tokens otherwise.
func (m *rotationMemory) replacement(retiredHash string) (TokenResponse, bool) {
	last, ok := m.recent[retiredHash]
	if !ok || time.Since(last.at) >= refreshGrace {
		return TokenResponse{}, false
	}
	for {
		next, ok := m.recent[hashToken(last.tokens.RefreshToken)]
		if !ok {
			return last.tokens, true
		}
		last = next
	}
}

// refresh exchanges a refresh token. The caller holds exchangeMu across the
// lookup and the write, so of two requests carrying one token the second finds
// it retired and gets the first one's answer.
func (s *Service) refresh(
	ctx context.Context,
	token, clientID string,
) (TokenResponse, error) {
	hash := hashToken(token)
	g, err := s.store.FindOAuthGrantByRefreshHash(ctx, hash)
	if err == nil {
		return s.rotate(ctx, g, token, clientID)
	}
	if !ent.IsNotFound(err) {
		return TokenResponse{}, fmt.Errorf("find grant by refresh token: %w", err)
	}

	family, _, _ := strings.Cut(token, familySeparator)
	g, err = s.store.FindOAuthGrantByRefreshFamily(ctx, hashToken(family))
	if ent.IsNotFound(err) {
		return TokenResponse{}, invalidGrant("unknown refresh token")
	}
	if err != nil {
		return TokenResponse{}, fmt.Errorf("find grant by retired token: %w", err)
	}
	if g.ClientID != clientID {
		return TokenResponse{}, invalidGrant("refresh token of another client")
	}
	if tokens, ok := s.rotations.replacement(hash); ok {
		return tokens, nil
	}
	if g.PreviousRefreshHash == hash && g.RotatedAt != nil &&
		time.Since(*g.RotatedAt) < refreshGrace {
		return TokenResponse{}, invalidGrant(
			"refresh token retired before a restart",
		)
	}

	if _, err := s.store.DeleteOAuthGrant(ctx, g.Edges.Owner.ID, g.ID); err != nil {
		return TokenResponse{}, fmt.Errorf("revoke grant: %w", err)
	}
	slog.WarnContext(ctx, "retired refresh token used again, app disconnected",
		"oauth.client_host", g.ClientHost,
		"target.user.id", g.Edges.Owner.ID)
	return TokenResponse{}, invalidGrant("retired refresh token used again")
}

func (s *Service) rotate(
	ctx context.Context,
	g *ent.OAuthGrant,
	token, clientID string,
) (TokenResponse, error) {
	now := time.Now()
	if g.ClientID != clientID {
		return TokenResponse{}, invalidGrant("refresh token of another client")
	}
	if !now.Before(g.RefreshExpiresAt) {
		return TokenResponse{}, invalidGrant("expired refresh token")
	}
	hash := hashToken(token)
	family, _, _ := strings.Cut(token, familySeparator)
	tokens := newTokens(g.Scope.String(), family)
	rotated, err := s.store.RotateOAuthGrant(ctx, g.ID, db.RotateOAuthGrantParams{
		RetiredRefreshHash: hash,
		AccessTokenHash:    hashToken(tokens.AccessToken),
		AccessExpiresAt:    now.Add(accessTTL),
		RefreshTokenHash:   hashToken(tokens.RefreshToken),
		RefreshExpiresAt:   now.Add(refreshTTL),
		RotatedAt:          now,
	})
	if err != nil {
		return TokenResponse{}, fmt.Errorf("rotate grant: %w", err)
	}
	if !rotated {
		return TokenResponse{}, invalidGrant("app disconnected meanwhile")
	}
	s.rotations.remember(hash, rotation{tokens: tokens, at: now})
	return tokens, nil
}
