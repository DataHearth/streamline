package jobs

import (
	"context"
	"errors"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/mock"

	dlmocks "github.com/datahearth/streamline/internal/download/mocks"
	"github.com/datahearth/streamline/internal/testutil/configtest"
)

var _ = Describe("Cleanup", Label("unit"), func() {
	BeforeEach(func() {
		configtest.Setup(map[string]any{
			"events": map[string]any{"retention": "2160h"},
		})
	})

	// This suite registers no events client, so the events purge is the one
	// that fails: the two before it have run, and the run says which did not.
	It("runs every purge and reports the one that failed", func() {
		c := dlmocks.NewMockCleaner(GinkgoT())
		c.EXPECT().PurgeOldRecords(mock.Anything).Return(nil).Once()
		c.EXPECT().PurgeOrphanedTorrents(mock.Anything).Return(nil).Once()
		Expect(Cleanup(c)(context.Background())).
			To(MatchError(ContainSubstring("purge old events")))
	})

	// A client that cannot be listed stops the record purge, and only that one.
	It("runs the other purges when the record purge fails, and reports it", func() {
		boom := errors.New("download client unreachable")
		c := dlmocks.NewMockCleaner(GinkgoT())
		c.EXPECT().PurgeOldRecords(mock.Anything).Return(boom).Once()
		c.EXPECT().PurgeOrphanedTorrents(mock.Anything).Return(nil).Once()
		Expect(Cleanup(c)(context.Background())).To(MatchError(boom))
	})

	It("reports a failed orphan purge", func() {
		boom := errors.New("orphan boom")
		c := dlmocks.NewMockCleaner(GinkgoT())
		c.EXPECT().PurgeOldRecords(mock.Anything).Return(nil).Once()
		c.EXPECT().PurgeOrphanedTorrents(mock.Anything).Return(boom).Once()
		Expect(Cleanup(c)(context.Background())).To(MatchError(boom))
	})

	It(
		"reports a retention it cannot read instead of passing for a clean run",
		func() {
			configtest.Setup(map[string]any{
				"events": map[string]any{"retention": "garbage"},
			})
			c := dlmocks.NewMockCleaner(GinkgoT())
			c.EXPECT().PurgeOldRecords(mock.Anything).Return(nil).Once()
			c.EXPECT().PurgeOrphanedTorrents(mock.Anything).Return(nil).Once()
			Expect(Cleanup(c)(context.Background())).
				To(MatchError(ContainSubstring("events.retention")))
		},
	)
})
