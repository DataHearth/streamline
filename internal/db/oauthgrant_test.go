package db

import (
	"context"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/oauthgrant"
	"github.com/datahearth/streamline/ent/user"
	"github.com/datahearth/streamline/internal/role"
)

var _ = Describe("OAuth grant store", Label("integration", "db"), func() {
	const clientID = "https://claude.ai/oauth/client"

	var (
		ctx    context.Context
		client *ent.Client
		store  *DB
		userID uint32
	)

	createUser := func(email string) uint32 {
		GinkgoHelper()
		u, err := store.CreateUser(ctx, CreateUserParams{
			Email:      email,
			Role:       role.Seed(user.RoleMember),
			AuthMethod: user.AuthMethodLocal,
		})
		Expect(err).NotTo(HaveOccurred())
		return u.ID
	}

	params := func(owner uint32, clientID, tokens string) UpsertOAuthGrantParams {
		return UpsertOAuthGrantParams{
			OwnerID:           owner,
			ClientID:          clientID,
			ClientName:        "Claude",
			ClientHost:        "claude.ai",
			Scope:             oauthgrant.ScopeRead,
			AccessTokenHash:   tokens + "-access",
			AccessExpiresAt:   time.Now().Add(time.Hour),
			RefreshTokenHash:  tokens + "-refresh",
			RefreshFamilyHash: tokens + "-family",
			RefreshExpiresAt:  time.Now().Add(30 * 24 * time.Hour),
		}
	}

	upsert := func(p UpsertOAuthGrantParams) *ent.OAuthGrant {
		GinkgoHelper()
		g, err := store.UpsertOAuthGrant(ctx, p)
		Expect(err).NotTo(HaveOccurred())
		return g
	}

	// The versioned migrations, not ent's auto-migrate, define the cascade and
	// the unique indexes under test, so the database is a file.
	BeforeEach(func() {
		ctx = context.Background()
		var err error
		client, err = Open(
			ctx,
			filepath.Join(GinkgoT().TempDir(), "streamline.db"),
		)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { Expect(client.Close()).To(Succeed()) })
		store = New(client)
		userID = createUser("owner@example.com")
	})

	Describe("UpsertOAuthGrant", func() {
		It("replaces the row of the same owner and client", func() {
			first := upsert(params(userID, clientID, "first"))
			rotated, err := store.RotateOAuthGrant(
				ctx, first.ID, RotateOAuthGrantParams{
					RetiredRefreshHash: "first-refresh",
					AccessTokenHash:    "rotated-access",
					AccessExpiresAt:    time.Now().Add(time.Hour),
					RefreshTokenHash:   "rotated-refresh",
					RefreshExpiresAt:   time.Now().Add(time.Hour),
					RotatedAt:          time.Now(),
				},
			)
			Expect(err).NotTo(HaveOccurred())
			Expect(rotated).To(BeTrue())

			p := params(userID, clientID, "second")
			p.ClientName = "Claude again"
			p.Scope = oauthgrant.ScopeFull
			second := upsert(p)

			Expect(second.ID).To(Equal(first.ID))
			row := client.OAuthGrant.Query().OnlyX(ctx)
			Expect(row.ClientName).To(Equal("Claude again"))
			Expect(row.Scope).To(Equal(oauthgrant.ScopeFull))
			Expect(row.AccessTokenHash).To(Equal("second-access"))
			Expect(row.RefreshTokenHash).To(Equal("second-refresh"))
			Expect(row.RefreshFamilyHash).To(Equal("second-family"))
			Expect(row.PreviousRefreshHash).To(BeEmpty())
			Expect(row.RotatedAt).To(BeNil())
		})

		It("stores nothing once the owner's password has changed", func() {
			p := params(userID, clientID, "a")
			Expect(store.UpdateUserPassword(ctx, userID, "new")).To(Succeed())

			_, err := store.UpsertOAuthGrant(ctx, p)

			Expect(err).To(MatchError(ErrOAuthOwnerChanged))
			Expect(client.OAuthGrant.Query().CountX(ctx)).To(BeZero())
		})

		It("stores nothing for an owner who is gone", func() {
			client.User.DeleteOneID(userID).ExecX(ctx)

			_, err := store.UpsertOAuthGrant(ctx, params(userID, clientID, "a"))

			Expect(err).To(MatchError(ErrOAuthOwnerChanged))
		})

		It("keeps one row per client and per owner", func() {
			other := createUser("other@example.com")
			upsert(params(userID, clientID, "a"))
			upsert(params(userID, "https://chatgpt.com/client", "b"))
			upsert(params(other, clientID, "c"))

			Expect(client.OAuthGrant.Query().CountX(ctx)).To(Equal(3))
		})
	})

	Describe("lookups by hash", func() {
		It("find the grant with its owner loaded", func() {
			g := upsert(params(userID, clientID, "t"))
			ok, err := store.RotateOAuthGrant(ctx, g.ID, RotateOAuthGrantParams{
				RetiredRefreshHash: "t-refresh",
				AccessTokenHash:    "t2-access",
				AccessExpiresAt:    time.Now().Add(time.Hour),
				RefreshTokenHash:   "t2-refresh",
				RefreshExpiresAt:   time.Now().Add(time.Hour),
				RotatedAt:          time.Now(),
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(ok).To(BeTrue())

			for hash, find := range map[string]func(
				context.Context, string,
			) (*ent.OAuthGrant, error){
				"t2-access":  store.FindOAuthGrantByAccessHash,
				"t2-refresh": store.FindOAuthGrantByRefreshHash,
				"t-family":   store.FindOAuthGrantByRefreshFamily,
			} {
				got, err := find(ctx, hash)
				Expect(err).NotTo(HaveOccurred(), hash)
				Expect(got.ID).To(Equal(g.ID), hash)
				Expect(got.Edges.Owner).NotTo(BeNil(), hash)
				Expect(got.Edges.Owner.ID).To(Equal(userID), hash)

				_, err = find(ctx, "unknown")
				Expect(ent.IsNotFound(err)).To(BeTrue(), hash)
			}
		})
	})

	Describe("RotateOAuthGrant", func() {
		It("moves the retired hash aside and stores the new tokens", func() {
			g := upsert(params(userID, clientID, "t"))
			at := time.Now().Truncate(time.Second)
			ok, err := store.RotateOAuthGrant(ctx, g.ID, RotateOAuthGrantParams{
				RetiredRefreshHash: "t-refresh",
				AccessTokenHash:    "t2-access",
				AccessExpiresAt:    at.Add(time.Hour),
				RefreshTokenHash:   "t2-refresh",
				RefreshExpiresAt:   at.Add(2 * time.Hour),
				RotatedAt:          at,
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(ok).To(BeTrue())

			row := client.OAuthGrant.GetX(ctx, g.ID)
			Expect(row.AccessTokenHash).To(Equal("t2-access"))
			Expect(row.AccessExpiresAt).To(BeTemporally("==", at.Add(time.Hour)))
			Expect(row.RefreshTokenHash).To(Equal("t2-refresh"))
			Expect(row.RefreshExpiresAt).To(
				BeTemporally("==", at.Add(2*time.Hour)),
			)
			Expect(row.PreviousRefreshHash).To(Equal("t-refresh"))
			Expect(row.RotatedAt).To(HaveValue(BeTemporally("==", at)))
		})

		It("changes nothing for a hash that is no longer current", func() {
			g := upsert(params(userID, clientID, "t"))
			before := client.OAuthGrant.GetX(ctx, g.ID)

			ok, err := store.RotateOAuthGrant(ctx, g.ID, RotateOAuthGrantParams{
				RetiredRefreshHash: "stale-refresh",
				AccessTokenHash:    "t2-access",
				AccessExpiresAt:    time.Now(),
				RefreshTokenHash:   "t2-refresh",
				RefreshExpiresAt:   time.Now(),
				RotatedAt:          time.Now(),
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(ok).To(BeFalse())

			after := client.OAuthGrant.GetX(ctx, g.ID)
			Expect(after.AccessTokenHash).To(Equal(before.AccessTokenHash))
			Expect(after.RefreshTokenHash).To(Equal(before.RefreshTokenHash))
			Expect(after.PreviousRefreshHash).To(BeEmpty())
			Expect(after.RotatedAt).To(BeNil())
			Expect(after.UpdateTime).To(BeTemporally("==", before.UpdateTime))
		})
	})

	Describe("CountOAuthGrantsByUser", func() {
		It("leaves out a grant whose refresh token expired", func() {
			upsert(params(userID, clientID, "live"))
			expired := params(userID, "https://old.example/client", "old")
			expired.RefreshExpiresAt = time.Now().Add(-time.Minute)
			upsert(expired)
			upsert(params(createUser("other@example.com"), clientID, "other"))

			n, err := store.CountOAuthGrantsByUser(ctx, userID)
			Expect(err).NotTo(HaveOccurred())
			Expect(n).To(Equal(1))
		})
	})

	Describe("ListOAuthGrantsByUser", func() {
		It("returns only the owner's grants", func() {
			mine := upsert(params(userID, clientID, "mine"))
			upsert(params(createUser("other@example.com"), clientID, "other"))

			got, err := store.ListOAuthGrantsByUser(ctx, userID)
			Expect(err).NotTo(HaveOccurred())
			Expect(got).To(HaveLen(1))
			Expect(got[0].ID).To(Equal(mine.ID))
		})
	})

	Describe("TouchOAuthGrant", func() {
		It("stamps last_used_at", func() {
			g := upsert(params(userID, clientID, "t"))
			Expect(g.LastUsedAt).To(BeNil())
			at := time.Now().Truncate(time.Second)

			Expect(store.TouchOAuthGrant(ctx, g.ID, at)).To(Succeed())
			Expect(client.OAuthGrant.GetX(ctx, g.ID).LastUsedAt).To(
				HaveValue(BeTemporally("==", at)),
			)
		})
	})

	Describe("deletion", func() {
		It("DeleteOAuthGrant refuses another user's grant", func() {
			g := upsert(params(userID, clientID, "t"))
			other := createUser("other@example.com")

			n, err := store.DeleteOAuthGrant(ctx, other, g.ID)
			Expect(err).NotTo(HaveOccurred())
			Expect(n).To(BeZero())
			Expect(client.OAuthGrant.Query().CountX(ctx)).To(Equal(1))

			n, err = store.DeleteOAuthGrant(ctx, userID, g.ID)
			Expect(err).NotTo(HaveOccurred())
			Expect(n).To(Equal(1))
		})

		It("DeleteOAuthGrantsByUser leaves other accounts alone", func() {
			other := createUser("other@example.com")
			upsert(params(userID, clientID, "a"))
			upsert(params(userID, "https://chatgpt.com/client", "b"))
			kept := upsert(params(other, clientID, "c"))

			n, err := store.DeleteOAuthGrantsByUser(ctx, userID)
			Expect(err).NotTo(HaveOccurred())
			Expect(n).To(Equal(2))
			Expect(client.OAuthGrant.Query().OnlyX(ctx).ID).To(Equal(kept.ID))
		})

		It("goes with the owner", func() {
			upsert(params(userID, clientID, "t"))
			Expect(store.DeleteUser(ctx, userID)).To(Succeed())
			Expect(client.OAuthGrant.Query().CountX(ctx)).To(BeZero())
		})

		It("PurgeOAuthGrants drops what expired before the cutoff", func() {
			old := params(userID, "https://old.example/client", "old")
			old.RefreshExpiresAt = time.Now().Add(-30 * 24 * time.Hour)
			upsert(old)
			recent := params(userID, "https://recent.example/client", "recent")
			recent.RefreshExpiresAt = time.Now().Add(-time.Hour)
			upsert(recent)
			upsert(params(userID, clientID, "live"))

			n, err := store.PurgeOAuthGrants(
				ctx, time.Now().Add(-7*24*time.Hour),
			)
			Expect(err).NotTo(HaveOccurred())
			Expect(n).To(Equal(1))
			left, err := store.ListOAuthGrantsByUser(ctx, userID)
			Expect(err).NotTo(HaveOccurred())
			Expect(left).To(HaveLen(2))
		})
	})

	Describe("User.assistant_writes", func() {
		It("is on for a new user and follows UpdateUser", func() {
			u, err := store.FindUserByID(ctx, userID)
			Expect(err).NotTo(HaveOccurred())
			Expect(u.AssistantWrites).To(BeTrue())

			u, err = store.UpdateUser(
				ctx, userID, UpdateUserParams{AssistantWrites: new(false)},
			)
			Expect(err).NotTo(HaveOccurred())
			Expect(u.AssistantWrites).To(BeFalse())

			u, err = store.UpdateUser(
				ctx, userID, UpdateUserParams{DisplayName: new("Ann")},
			)
			Expect(err).NotTo(HaveOccurred())
			Expect(u.AssistantWrites).To(BeFalse())
		})
	})
})
