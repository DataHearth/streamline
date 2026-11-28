package searchwindow

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/internal/download"
	"github.com/datahearth/streamline/internal/indexer"
	"github.com/datahearth/streamline/internal/scheduler"
	"github.com/datahearth/streamline/internal/testutil/configtest"
)

var _ = Describe("searchwindow", Label("unit"), func() {
	Describe("Current", func() {
		BeforeEach(func() {
			configtest.Setup(map[string]any{
				"library": map[string]any{
					"no_match_cooldown": "2h",
					"max_grab_failures": 4,
				},
			})
		})

		It("reads the cap and cooldown from the library config", func() {
			w, err := Current(context.Background())
			Expect(err).NotTo(HaveOccurred())
			Expect(w.MaxGrabFailures).To(Equal(uint8(4)))
			Expect(w.NotSearchedSince).To(
				BeTemporally("~", time.Now().Add(-2*time.Hour), time.Minute))
		})

		It("waives both throttles on a manual run", func() {
			got := make(chan context.Context, 4)
			s := scheduler.New()
			s.Register("probe", time.Hour, func(ctx context.Context) error {
				got <- ctx
				return nil
			})
			root, cancel := context.WithCancel(context.Background())
			DeferCleanup(cancel)
			go s.Start(root)
			Eventually(got).Should(Receive())
			Eventually(func() bool {
				info, err := s.Get("probe")
				Expect(err).NotTo(HaveOccurred())
				return info.Running
			}).Should(BeFalse())
			Expect(s.RunNow("probe")).To(Succeed())
			var manual context.Context
			Eventually(got).Should(Receive(&manual))

			w, err := Current(manual)
			Expect(err).NotTo(HaveOccurred())
			Expect(w.MaxGrabFailures).To(Equal(uint8(math.MaxUint8)))
			Expect(w.NotSearchedSince).To(BeTemporally("~", time.Now(), time.Minute))
		})
	})
})

var _ = Describe("ReleaseBlameless", Label("unit", "searchwindow"), func() {
	DescribeTable(
		"spares the title a strike for a failure that is not the release's",
		func(err error) {
			Expect(
				ReleaseBlameless(
					fmt.Errorf("grab %q: %w", "Dune", err),
				),
			).To(BeTrue())
		},
		Entry("the download client is unreachable", download.ErrUnreachable),
		Entry("its credentials are refused", download.ErrUnauthorized),
		Entry("it answers an unexpected status", download.ErrUnexpectedStatus),
		Entry("it answers something unreadable", download.ErrBadResponse),
		Entry("it holds its maximum number of torrents", download.ErrClientFull),
		Entry("its disk is full", download.ErrNoSpace),
		Entry("the title is already downloading", download.ErrAlreadyDownloading),
		Entry(
			"the torrent is already in the client",
			download.ErrTorrentAlreadyExists,
		),
		Entry("the indexer is unreachable", indexer.ErrUnreachable),
	)

	DescribeTable("counts a strike for a failure that is the release's",
		func(err error) {
			Expect(ReleaseBlameless(err)).To(BeFalse())
		},
		Entry("none of its files is wanted", download.ErrNoWantedFiles),
		Entry("its link is not the indexer's", download.ErrUntrustedSource),
		Entry("its name cannot be a download path", download.ErrUnsafeTorrentName),
		Entry("the client refused it", download.ErrTorrentRefused),
		Entry("its link is dead", errors.New("indexer returned status 404")),
	)
})
