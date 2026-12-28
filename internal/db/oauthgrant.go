package db

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/oauthgrant"
	"github.com/datahearth/streamline/ent/user"
)

// ErrOAuthOwnerChanged refuses a grant whose owner is gone, or has another
// password than when they allowed the app.
var ErrOAuthOwnerChanged = errors.New("account changed since the consent")

type UpsertOAuthGrantParams struct {
	OwnerID uint32
	// OwnerPasswordHash is the owner's as they allowed the app. A password
	// change disconnects every app, so it is compared where the grant is
	// written: read any earlier, a change in between would miss this one.
	OwnerPasswordHash string
	ClientID          string
	ClientName        string
	ClientHost        string
	Scope             oauthgrant.Scope
	AccessTokenHash   string
	AccessExpiresAt   time.Time
	RefreshTokenHash  string
	RefreshFamilyHash string
	RefreshExpiresAt  time.Time
}

type RotateOAuthGrantParams struct {
	// RetiredRefreshHash is the refresh token being exchanged: the write
	// happens only while it is still the grant's current one, and keeps it as
	// the previous one.
	RetiredRefreshHash string
	AccessTokenHash    string
	AccessExpiresAt    time.Time
	RefreshTokenHash   string
	RefreshExpiresAt   time.Time
	RotatedAt          time.Time
}

// UpsertOAuthGrant stores what a user just allowed an app. An app connected
// again keeps its row and loses its old tokens, the retired refresh tokens
// included.
func (db *DB) UpsertOAuthGrant(
	ctx context.Context,
	p UpsertOAuthGrantParams,
) (*ent.OAuthGrant, error) {
	tx, err := db.client.Tx(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	g, err := upsertOAuthGrant(ctx, tx.Client(), p)
	if err != nil {
		tx.Rollback()
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit oauth grant upsert: %w", err)
	}
	// Unwrapped, or a later edge query on it would go through the closed tx.
	return g.Unwrap(), nil
}

func upsertOAuthGrant(
	ctx context.Context,
	client *ent.Client,
	p UpsertOAuthGrantParams,
) (*ent.OAuthGrant, error) {
	owner, err := client.User.Get(ctx, p.OwnerID)
	if err != nil && !ent.IsNotFound(err) {
		return nil, err
	}
	if err != nil || owner.PasswordHash != p.OwnerPasswordHash {
		return nil, ErrOAuthOwnerChanged
	}

	id, err := client.OAuthGrant.Query().
		Where(
			oauthgrant.ClientID(p.ClientID),
			oauthgrant.HasOwnerWith(user.IDEQ(p.OwnerID)),
		).
		OnlyID(ctx)
	if ent.IsNotFound(err) {
		return client.OAuthGrant.Create().
			SetOwnerID(p.OwnerID).
			SetClientID(p.ClientID).
			SetClientName(p.ClientName).
			SetClientHost(p.ClientHost).
			SetScope(p.Scope).
			SetAccessTokenHash(p.AccessTokenHash).
			SetAccessExpiresAt(p.AccessExpiresAt).
			SetRefreshTokenHash(p.RefreshTokenHash).
			SetRefreshFamilyHash(p.RefreshFamilyHash).
			SetRefreshExpiresAt(p.RefreshExpiresAt).
			Save(ctx)
	}
	if err != nil {
		return nil, err
	}
	return client.OAuthGrant.UpdateOneID(id).
		SetClientName(p.ClientName).
		SetClientHost(p.ClientHost).
		SetScope(p.Scope).
		SetAccessTokenHash(p.AccessTokenHash).
		SetAccessExpiresAt(p.AccessExpiresAt).
		SetRefreshTokenHash(p.RefreshTokenHash).
		SetRefreshFamilyHash(p.RefreshFamilyHash).
		SetRefreshExpiresAt(p.RefreshExpiresAt).
		ClearPreviousRefreshHash().
		ClearRotatedAt().
		Save(ctx)
}

func (db *DB) FindOAuthGrantByAccessHash(
	ctx context.Context,
	hash string,
) (*ent.OAuthGrant, error) {
	return db.client.OAuthGrant.Query().
		Where(oauthgrant.AccessTokenHash(hash)).
		WithOwner().
		Only(ctx)
}

func (db *DB) FindOAuthGrantByRefreshHash(
	ctx context.Context,
	hash string,
) (*ent.OAuthGrant, error) {
	return db.client.OAuthGrant.Query().
		Where(oauthgrant.RefreshTokenHash(hash)).
		WithOwner().
		Only(ctx)
}

func (db *DB) FindOAuthGrantByRefreshFamily(
	ctx context.Context,
	hash string,
) (*ent.OAuthGrant, error) {
	return db.client.OAuthGrant.Query().
		Where(oauthgrant.RefreshFamilyHash(hash)).
		WithOwner().
		Only(ctx)
}

// RotateOAuthGrant replaces the grant's tokens and reports whether it did:
// false when RetiredRefreshHash is not the current one, so of two exchanges of
// one refresh token only one can win.
func (db *DB) RotateOAuthGrant(
	ctx context.Context,
	id uint32,
	p RotateOAuthGrantParams,
) (bool, error) {
	n, err := db.client.OAuthGrant.Update().
		Where(
			oauthgrant.IDEQ(id),
			oauthgrant.RefreshTokenHash(p.RetiredRefreshHash),
		).
		SetAccessTokenHash(p.AccessTokenHash).
		SetAccessExpiresAt(p.AccessExpiresAt).
		SetRefreshTokenHash(p.RefreshTokenHash).
		SetRefreshExpiresAt(p.RefreshExpiresAt).
		SetPreviousRefreshHash(p.RetiredRefreshHash).
		SetRotatedAt(p.RotatedAt).
		Save(ctx)
	return n > 0, err
}

// ListOAuthGrantsByUser returns the user's connected apps, newest first.
func (db *DB) ListOAuthGrantsByUser(
	ctx context.Context,
	userID uint32,
) ([]*ent.OAuthGrant, error) {
	return db.client.OAuthGrant.Query().
		Where(oauthgrant.HasOwnerWith(user.IDEQ(userID))).
		Order(ent.Desc(oauthgrant.FieldCreateTime)).
		All(ctx)
}

// CountOAuthGrantsByUser counts the apps that can still refresh, for the
// per-user cap: an expired one connects nothing and only waits for the purge.
func (db *DB) CountOAuthGrantsByUser(
	ctx context.Context,
	userID uint32,
) (int, error) {
	return db.client.OAuthGrant.Query().
		Where(
			oauthgrant.HasOwnerWith(user.IDEQ(userID)),
			oauthgrant.RefreshExpiresAtGT(time.Now()),
		).
		Count(ctx)
}

// DeleteOAuthGrant deletes a grant scoped by userID and returns the number of
// rows deleted (0 when it does not exist or belongs to another user).
func (db *DB) DeleteOAuthGrant(
	ctx context.Context,
	userID, id uint32,
) (int, error) {
	return db.client.OAuthGrant.Delete().
		Where(
			oauthgrant.IDEQ(id),
			oauthgrant.HasOwnerWith(user.IDEQ(userID)),
		).
		Exec(ctx)
}

// DeleteOAuthGrantsByUser deletes every grant userID owns. Password rotation
// calls it beside DeleteAPIKeysByUser: a refresh token renews itself for as
// long as it is used, so one taken before the rotation would outlive it.
func (db *DB) DeleteOAuthGrantsByUser(
	ctx context.Context,
	userID uint32,
) (int, error) {
	return db.client.OAuthGrant.Delete().
		Where(oauthgrant.HasOwnerWith(user.IDEQ(userID))).
		Exec(ctx)
}

func (db *DB) TouchOAuthGrant(
	ctx context.Context,
	id uint32,
	at time.Time,
) error {
	return db.client.OAuthGrant.UpdateOneID(id).SetLastUsedAt(at).Exec(ctx)
}

// PurgeOAuthGrants deletes every grant whose refresh token expired before the
// cutoff and returns the number of rows deleted.
func (db *DB) PurgeOAuthGrants(
	ctx context.Context,
	before time.Time,
) (int, error) {
	return db.client.OAuthGrant.Delete().
		Where(oauthgrant.RefreshExpiresAtLT(before)).
		Exec(ctx)
}
