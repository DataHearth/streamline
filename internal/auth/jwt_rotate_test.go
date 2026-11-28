package auth

import (
	"context"
	"errors"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/mock"

	"github.com/datahearth/streamline/ent"
	dbmocks "github.com/datahearth/streamline/internal/db/mocks"
)

var _ = Describe("RotateJWTSecret", Label("unit", "auth"), func() {
	const ctxType = "*context.valueCtx"

	var (
		ctx       context.Context
		storeMock *dbmocks.MockStore_Expecter
		svc       *auth
	)

	BeforeEach(func() {
		ctx = context.Background()
		store := dbmocks.NewMockStore(GinkgoT())
		storeMock = store.EXPECT()
		m, err := New(store)
		Expect(err).NotTo(HaveOccurred())
		svc = m.(*auth)
	})

	It(
		"swaps the in-memory secret, truncates sessions, and re-issues a token",
		func() {
			oldSecret := *svc.jwtSecret.Load()

			storeMock.TruncateSessions(mock.AnythingOfType(ctxType)).
				Return(nil).Once()
			storeMock.FindUserByID(mock.AnythingOfType(ctxType), uint32(1)).
				Return(&ent.User{ID: 1, Email: "admin@x.com"}, nil).Once()
			storeMock.CreateSession(mock.AnythingOfType(ctxType), mock.AnythingOfType("db.CreateSessionParams")).
				Return(&ent.Session{ID: 1}, nil).
				Once()

			tok, err := svc.RotateJWTSecret(ctx, 1)
			Expect(err).NotTo(HaveOccurred())
			Expect(tok).NotTo(BeEmpty())

			newSecret := *svc.jwtSecret.Load()
			Expect(newSecret).NotTo(Equal(oldSecret))
		},
	)

	It("logs but does not fail when session truncation errors", func() {
		storeMock.TruncateSessions(mock.AnythingOfType(ctxType)).
			Return(errors.New("truncate fail")).Once()
		storeMock.FindUserByID(mock.AnythingOfType(ctxType), uint32(1)).
			Return(&ent.User{ID: 1, Email: "admin@x.com"}, nil).Once()
		storeMock.CreateSession(mock.AnythingOfType(ctxType), mock.AnythingOfType("db.CreateSessionParams")).
			Return(&ent.Session{ID: 1}, nil).
			Once()

		tok, err := svc.RotateJWTSecret(ctx, 1)
		Expect(err).NotTo(HaveOccurred())
		Expect(tok).NotTo(BeEmpty())
	})

	// The trusted-network principal is such a caller: an admin with no row.
	It("changes nothing when the caller has no account to re-issue for", func() {
		before := *svc.jwtSecret.Load()
		storeMock.FindUserByID(mock.AnythingOfType(ctxType), uint32(0)).
			Return(nil, errors.New("not found")).Once()

		_, err := svc.RotateJWTSecret(ctx, 0)
		Expect(err).To(MatchError(ContainSubstring("load caller")))
		Expect(*svc.jwtSecret.Load()).To(Equal(before))
	})

	It("changes nothing when a confirmed rotation has no such caller", func() {
		before := *svc.jwtSecret.Load()
		_, err := svc.PrepareJWTRotation(ctx, 0)
		Expect(err).NotTo(HaveOccurred())
		storeMock.FindUserByID(mock.AnythingOfType(ctxType), uint32(0)).
			Return(nil, errors.New("not found")).Once()

		_, err = svc.ConfirmJWTRotation(ctx, 0)
		Expect(err).To(MatchError(ContainSubstring("load caller")))
		Expect(*svc.jwtSecret.Load()).To(Equal(before))
	})

	Describe("two-step rotation", func() {
		It("changes nothing until the candidate is confirmed", func() {
			before := *svc.jwtSecret.Load()

			secret, err := svc.PrepareJWTRotation(ctx, 1)
			Expect(err).NotTo(HaveOccurred())
			Expect(secret).NotTo(BeEmpty())
			Expect(*svc.jwtSecret.Load()).To(Equal(before))

			storeMock.TruncateSessions(mock.AnythingOfType(ctxType)).
				Return(nil).Once()
			storeMock.FindUserByID(mock.AnythingOfType(ctxType), uint32(1)).
				Return(&ent.User{ID: 1, Email: "admin@x.com"}, nil).Once()
			storeMock.CreateSession(mock.AnythingOfType(ctxType), mock.AnythingOfType("db.CreateSessionParams")).
				Return(&ent.Session{ID: 1}, nil).
				Once()

			tok, err := svc.ConfirmJWTRotation(ctx, 1)
			Expect(err).NotTo(HaveOccurred())
			Expect(tok).NotTo(BeEmpty())
			Expect(string(*svc.jwtSecret.Load())).To(Equal(secret))
		})

		It("refuses to confirm without a candidate", func() {
			_, err := svc.ConfirmJWTRotation(ctx, 1)
			Expect(err).To(MatchError(ErrNoPendingRotation))
		})

		It("consumes the candidate, so confirming twice fails", func() {
			_, err := svc.PrepareJWTRotation(ctx, 1)
			Expect(err).NotTo(HaveOccurred())

			storeMock.TruncateSessions(mock.AnythingOfType(ctxType)).
				Return(nil).Once()
			storeMock.FindUserByID(mock.AnythingOfType(ctxType), uint32(1)).
				Return(&ent.User{ID: 1, Email: "admin@x.com"}, nil).Once()
			storeMock.CreateSession(mock.AnythingOfType(ctxType), mock.AnythingOfType("db.CreateSessionParams")).
				Return(&ent.Session{ID: 1}, nil).
				Once()
			_, err = svc.ConfirmJWTRotation(ctx, 1)
			Expect(err).NotTo(HaveOccurred())

			_, err = svc.ConfirmJWTRotation(ctx, 1)
			Expect(err).To(MatchError(ErrNoPendingRotation))
		})

		It("rejects an expired candidate", func() {
			secret, err := svc.PrepareJWTRotation(ctx, 1)
			Expect(err).NotTo(HaveOccurred())
			svc.pendingRotations.Store(uint32(1), pendingRotation{
				secret:    secret,
				expiresAt: time.Now().Add(-time.Second),
			})

			_, err = svc.ConfirmJWTRotation(ctx, 1)
			Expect(err).To(MatchError(ErrNoPendingRotation))
		})
	})
})
