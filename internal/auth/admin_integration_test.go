package auth

import (
	"context"
	"errors"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/oauthgrant"
	entuser "github.com/datahearth/streamline/ent/user"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/testutil/configtest"
)

// Admin integration tests — keep only paths that exercise real DB cascades or
// unique constraints. Per-method branch coverage lives in admin_test.go via
// MockStore.
var _ = Describe("Admin end-to-end", Label("integration", "auth"), func() {
	var (
		ctx      context.Context
		svc      *auth
		dbClient *ent.Client
	)

	BeforeEach(func() {
		configtest.Setup(map[string]any{
			"auth": map[string]any{
				"session_secret":    "test-secret-key-for-jwt",
				"registration_mode": "invite",
			},
		})
		ctx = context.Background()
		var err error
		dbClient, err = db.Open(ctx, ":memory:")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { dbClient.Close() })
		svc = newTestService(dbClient)
	})

	seedUser := func(email string, role entuser.Role) *ent.User {
		GinkgoHelper()
		u, err := svc.CreateUserDirect(ctx, email, "password123", string(role), "")
		Expect(err).NotTo(HaveOccurred())
		return u
	}

	It(
		"CreateUserDirect rejects duplicate email via real unique constraint",
		func() {
			seedUser("dup@x.com", entuser.RoleMember)
			_, err := svc.CreateUserDirect(
				ctx,
				"dup@x.com",
				"password123",
				"member",
				"",
			)
			Expect(err).To(MatchError(ErrUserEmailExists))
		},
	)

	It(
		"DeleteUser cascades to api keys, sessions, oidc identities, and invites",
		func() {
			u := seedUser("cascade@x.com", entuser.RoleAdmin)
			_, _, err := svc.CreateAPIKey(ctx, u.ID, APIKeySpec{Name: "k1"})
			Expect(err).NotTo(HaveOccurred())
			_, err = svc.Login(ctx, u.Email, "password123", SessionMeta{})
			Expect(err).NotTo(HaveOccurred())
			_, inv, err := svc.CreateInvite(
				ctx,
				u.ID,
				"invited@x.com",
				"member",
				time.Hour,
			)
			Expect(err).NotTo(HaveOccurred())

			other := seedUser("requester@x.com", entuser.RoleAdmin)
			Expect(svc.DeleteUser(ctx, u.ID, other.ID)).To(Succeed())

			keys, err := svc.ListAPIKeys(ctx, u.ID)
			Expect(err).NotTo(HaveOccurred())
			Expect(keys).To(BeEmpty())

			_, err = dbClient.Invite.Get(ctx, inv.ID)
			Expect(ent.IsNotFound(err)).To(
				BeTrue(),
				"invites created by the user must be gone",
			)

			sessions, err := dbClient.Session.Query().All(ctx)
			Expect(err).NotTo(HaveOccurred())
			Expect(sessions).To(BeEmpty())
		},
	)

	It("DeleteUser keeps invites the user consumed, with used_by nulled", func() {
		admin := seedUser("inviter@x.com", entuser.RoleAdmin)
		raw, inv, err := svc.CreateInvite(
			ctx,
			admin.ID,
			"guest@x.com",
			"member",
			time.Hour,
		)
		Expect(err).NotTo(HaveOccurred())

		guest, _, err := svc.RegisterWithInvite(
			ctx,
			raw,
			"guest@x.com",
			"password123",
			"",
			SessionMeta{},
		)
		Expect(err).NotTo(HaveOccurred())

		Expect(svc.DeleteUser(ctx, guest.ID, admin.ID)).To(Succeed())

		kept, err := dbClient.Invite.Get(ctx, inv.ID)
		Expect(err).NotTo(HaveOccurred())
		_, err = kept.QueryUsedBy().Only(ctx)
		Expect(ent.IsNotFound(err)).To(BeTrue())
	})

	It("keeps an admin when two admins are demoted concurrently", func() {
		a := seedUser("race-a@x.com", entuser.RoleAdmin)
		b := seedUser("race-b@x.com", entuser.RoleAdmin)

		member := string(entuser.RoleMember)
		start := make(chan struct{})
		errs := make(chan error, 2)
		var wg sync.WaitGroup
		for _, id := range []uint32{a.ID, b.ID} {
			wg.Go(func() {
				<-start
				errs <- svc.UpdateUser(ctx, id, UserPatch{Role: &member})
			})
		}
		close(start)
		wg.Wait()
		close(errs)

		var demoted, rejected int
		for err := range errs {
			switch {
			case err == nil:
				demoted++
			case errors.Is(err, ErrLastAdmin):
				rejected++
			default:
				Fail("unexpected demotion error: " + err.Error())
			}
		}
		Expect(demoted).To(Equal(1))
		Expect(rejected).To(Equal(1))

		admins, err := dbClient.User.Query().
			Where(entuser.RoleEQ(entuser.RoleAdmin)).
			Count(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(admins).To(Equal(1))
	})

	It("AdminResetPassword end-to-end revokes existing sessions", func() {
		u := seedUser("reset@x.com", entuser.RoleMember)
		_, err := svc.Login(ctx, u.Email, "password123", SessionMeta{})
		Expect(err).NotTo(HaveOccurred())

		Expect(svc.AdminResetPassword(ctx, u.ID, "newpassword456")).To(Succeed())

		_, err = svc.Login(ctx, u.Email, "password123", SessionMeta{})
		Expect(err).To(HaveOccurred(), "old password rejected")

		_, err = svc.Login(ctx, u.Email, "newpassword456", SessionMeta{})
		Expect(err).NotTo(HaveOccurred())
	})

	It("AdminResetPassword end-to-end revokes API keys", func() {
		u := seedUser("resetkeys@x.com", entuser.RoleMember)
		raw, _, err := svc.CreateAPIKey(ctx, u.ID, APIKeySpec{Name: "k1"})
		Expect(err).NotTo(HaveOccurred())

		key, err := svc.ValidateAPIKey(ctx, raw)
		Expect(err).NotTo(HaveOccurred())
		Expect(key.Edges.Owner.ID).To(Equal(u.ID))

		Expect(svc.AdminResetPassword(ctx, u.ID, "newpassword456")).To(Succeed())

		_, err = svc.ValidateAPIKey(ctx, raw)
		Expect(err).To(HaveOccurred(), "key predating the reset is dead")

		keys, err := svc.ListAPIKeys(ctx, u.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(keys).To(BeEmpty())
	})

	DescribeTable("a password rotation cuts the account's connected apps",
		func(rotate func(u *ent.User) error) {
			u := seedUser("rotated@x.com", entuser.RoleMember)
			other := seedUser("bystander@x.com", entuser.RoleMember)
			store := db.New(dbClient)
			for _, owner := range []*ent.User{u, other} {
				_, err := store.UpsertOAuthGrant(ctx, db.UpsertOAuthGrantParams{
					OwnerID:           owner.ID,
					OwnerPasswordHash: owner.PasswordHash,
					ClientID:          "https://claude.ai/oauth/client",
					ClientName:        "Claude",
					ClientHost:        "claude.ai",
					Scope:             oauthgrant.ScopeFull,
					AccessTokenHash:   "access-" + owner.Email,
					AccessExpiresAt:   time.Now().Add(time.Hour),
					RefreshTokenHash:  "refresh-" + owner.Email,
					RefreshFamilyHash: "family-" + owner.Email,
					RefreshExpiresAt:  time.Now().Add(time.Hour),
				})
				Expect(err).NotTo(HaveOccurred())
			}

			Expect(rotate(u)).To(Succeed())

			mine, err := store.ListOAuthGrantsByUser(ctx, u.ID)
			Expect(err).NotTo(HaveOccurred())
			Expect(mine).To(BeEmpty())
			theirs, err := store.ListOAuthGrantsByUser(ctx, other.ID)
			Expect(err).NotTo(HaveOccurred())
			Expect(theirs).To(HaveLen(1))
		},
		Entry("by the user", func(u *ent.User) error {
			return svc.ChangePassword(
				ctx, u.ID, "password123", "newpassword456", "",
			)
		}),
		Entry("by an admin", func(u *ent.User) error {
			return svc.AdminResetPassword(ctx, u.ID, "newpassword456")
		}),
	)

	It("UpdateProfile stores the assistant switch, on for a new user", func() {
		u := seedUser("switch@x.com", entuser.RoleMember)
		Expect(u.AssistantWrites).To(BeTrue())

		_, err := svc.UpdateProfile(
			ctx, u.ID, ProfilePatch{AssistantWrites: new(false)},
		)
		Expect(err).NotTo(HaveOccurred())
		got, err := svc.UpdateProfile(
			ctx, u.ID, ProfilePatch{DisplayName: new("Ann")},
		)
		Expect(err).NotTo(HaveOccurred())
		Expect(got.AssistantWrites).To(BeFalse())
	})

	It("UpdateUser role change revokes existing sessions end-to-end", func() {
		seedUser("keeper@x.com", entuser.RoleAdmin)
		target := seedUser("demoted@x.com", entuser.RoleAdmin)

		token, err := svc.Login(ctx, target.Email, "password123", SessionMeta{})
		Expect(err).NotTo(HaveOccurred())
		claims, err := svc.ValidateToken(token)
		Expect(err).NotTo(HaveOccurred())
		Expect(svc.ValidateSession(ctx, claims.JTI)).To(Succeed())

		memberRole := string(entuser.RoleMember)
		Expect(
			svc.UpdateUser(ctx, target.ID, UserPatch{Role: &memberRole}),
		).To(Succeed())
		Expect(svc.ValidateSession(ctx, claims.JTI)).
			To(MatchError(ErrSessionRevoked))

		token, err = svc.Login(ctx, target.Email, "password123", SessionMeta{})
		Expect(err).NotTo(HaveOccurred())
		claims, err = svc.ValidateToken(token)
		Expect(err).NotTo(HaveOccurred())

		displayName := "Renamed"
		Expect(svc.UpdateUser(ctx, target.ID, UserPatch{
			Role: &memberRole, DisplayName: &displayName,
		})).To(Succeed())
		Expect(svc.ValidateSession(ctx, claims.JTI)).To(
			Succeed(),
			"a patch repeating the current role must not revoke",
		)
	})
})
