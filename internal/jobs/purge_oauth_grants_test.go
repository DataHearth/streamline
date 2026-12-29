package jobs

import (
	"bytes"
	"context"
	"errors"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/mock"

	oauthmocks "github.com/datahearth/streamline/internal/oauth/mocks"
)

var _ = Describe("PurgeOAuthGrants", Label("unit"), func() {
	var (
		ctx    context.Context
		purger *oauthmocks.MockGrantPurger
	)

	BeforeEach(func() {
		ctx = context.Background()
		purger = oauthmocks.NewMockGrantPurger(GinkgoT())
	})

	It("passes a cutoff that lags now by OAuthGrantPurgeGrace", func() {
		var captured time.Time
		purger.EXPECT().
			Purge(mock.Anything, mock.AnythingOfType("time.Time")).
			Run(func(_ context.Context, before time.Time) {
				captured = before
			}).
			Return(0, nil).
			Once()

		before := time.Now()
		Expect(PurgeOAuthGrants(purger)(ctx)).To(Succeed())
		after := time.Now()

		Expect(captured).To(BeTemporally(">=",
			before.Add(-OAuthGrantPurgeGrace).Add(-time.Second)))
		Expect(captured).To(BeTemporally("<=",
			after.Add(-OAuthGrantPurgeGrace).Add(time.Second)))
	})

	It("logs the count when rows were purged", func() {
		var buf bytes.Buffer
		GinkgoWriter.TeeTo(&buf)
		DeferCleanup(GinkgoWriter.ClearTeeWriters)

		purger.EXPECT().
			Purge(mock.Anything, mock.AnythingOfType("time.Time")).
			Return(3, nil).
			Once()

		Expect(PurgeOAuthGrants(purger)(ctx)).To(Succeed())
		Expect(buf.String()).To(ContainSubstring("purged expired connected apps"))
		Expect(buf.String()).To(ContainSubstring("count=3"))
	})

	It("propagates purger error", func() {
		boom := errors.New("db down")
		purger.EXPECT().
			Purge(mock.Anything, mock.AnythingOfType("time.Time")).
			Return(0, boom).
			Once()

		Expect(PurgeOAuthGrants(purger)(ctx)).To(MatchError(boom))
	})
})
