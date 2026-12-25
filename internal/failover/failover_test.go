package failover

import (
	"context"
	"errors"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/download"
	"github.com/datahearth/streamline/internal/indexer"
)

type fakeStore struct {
	covered map[uint32]bool
	found   *ent.DownloadRecord
	stamped []uint32
}

func (f *fakeStore) FindStallableRecord(
	context.Context, uint32,
) (*ent.DownloadRecord, error) {
	if f.found == nil {
		return nil, &ent.NotFoundError{}
	}
	return f.found, nil
}

func (f *fakeStore) OtherDownloadInFlight(
	_ context.Context, rec *ent.DownloadRecord,
) (bool, error) {
	return f.covered[rec.ID], nil
}

func (f *fakeStore) SetReplaceSearchedAt(
	_ context.Context, id uint32, _ time.Time,
) error {
	f.stamped = append(f.stamped, id)
	return nil
}

type fakeDownloads struct {
	due      []download.StalledDownload
	check    error
	answers  map[string]error
	tried    []string
	byHand   bool
	refusal  error
	refused  []uint32
	cancelOK bool
}

func (f *fakeDownloads) DueStalled(
	context.Context,
) ([]download.StalledDownload, error) {
	return f.due, nil
}

func (f *fakeDownloads) CheckStalled(context.Context, *ent.DownloadRecord) error {
	return f.check
}

func (f *fakeDownloads) ReplaceStalled(
	ctx context.Context, _ *ent.DownloadRecord, r indexer.SearchResult, byHand bool,
) (*ent.DownloadRecord, error) {
	f.tried = append(f.tried, r.Title)
	f.byHand = byHand
	f.cancelOK = ctx.Err() == nil
	if err := f.answers[r.Title]; err != nil {
		return nil, err
	}
	return &ent.DownloadRecord{ID: 99, Title: r.Title}, nil
}

func (f *fakeDownloads) RefuseStalled(
	_ context.Context, rec *ent.DownloadRecord,
) error {
	if f.refusal != nil {
		return f.refusal
	}
	f.refused = append(f.refused, rec.ID)
	return nil
}

type fakeSearch struct {
	found []indexer.SearchResult
	err   error
	asked []uint32
}

func (f *fakeSearch) ReplacementReleases(
	_ context.Context, rec *ent.DownloadRecord,
) ([]indexer.SearchResult, error) {
	f.asked = append(f.asked, rec.ID)
	return f.found, f.err
}

var _ = Describe("Service", Label("unit", "downloads"), func() {
	var (
		ctx       context.Context
		store     *fakeStore
		downloads *fakeDownloads
		search    *fakeSearch
		svc       *Service
	)

	rec := func(id uint32) *ent.DownloadRecord {
		return &ent.DownloadRecord{
			ID: id, Title: "Old", TorrentHash: "aa",
			Edges: ent.DownloadRecordEdges{Movie: &ent.Movie{ID: id}},
		}
	}
	due := func(id uint32, upgrade bool) download.StalledDownload {
		return download.StalledDownload{Record: rec(id), Upgrade: upgrade}
	}
	named := func(titles ...string) (out []indexer.SearchResult) {
		for _, t := range titles {
			out = append(out, indexer.SearchResult{Title: t})
		}
		return out
	}
	outage := &indexer.UnavailableError{Failures: []indexer.IndexerFailure{{
		Indexer: "Indexer A", Outcome: "timeout", Err: indexer.ErrUnreachable,
	}}}

	BeforeEach(func() {
		ctx = context.Background()
		store = &fakeStore{covered: map[uint32]bool{}}
		downloads = &fakeDownloads{answers: map[string]error{}}
		search = &fakeSearch{found: named("A", "B")}
		svc = New(store, downloads, Searchers{Movies: search})
	})

	Describe("Run", func() {
		It("replaces one download at most, and refuses every upgrade", func() {
			downloads.due = []download.StalledDownload{
				due(1, false), due(2, false), due(3, true), due(4, true),
			}
			Expect(svc.Run(ctx)).To(Succeed())
			Expect(search.asked).To(Equal([]uint32{1}))
			Expect(downloads.tried).To(Equal([]string{"A"}))
			Expect(downloads.byHand).To(BeFalse())
			Expect(downloads.refused).To(Equal([]uint32{3, 4}))
			Expect(store.stamped).To(BeEmpty())
		})

		It("does not search for a title another download covers", func() {
			downloads.due = []download.StalledDownload{due(1, false), due(2, false)}
			store.covered[1] = true
			Expect(svc.Run(ctx)).To(Succeed())
			Expect(search.asked).To(Equal([]uint32{2}))
		})

		It("leaves the download and remembers the search without another release",
			func() {
				downloads.due = []download.StalledDownload{due(1, false)}
				search.found = nil
				Expect(svc.Run(ctx)).To(Succeed())
				Expect(downloads.tried).To(BeEmpty())
				Expect(store.stamped).To(Equal([]uint32{1}))
			})

		It("stops searching for a while once no indexer answered", func() {
			downloads.due = []download.StalledDownload{due(1, false), due(2, true)}
			search.err = outage
			Expect(svc.Run(ctx)).To(Succeed())
			Expect(svc.Run(ctx)).To(Succeed())
			Expect(search.asked).To(Equal([]uint32{1}))
			// The indexers said nothing about this title.
			Expect(store.stamped).To(BeEmpty())
			Expect(downloads.refused).To(Equal([]uint32{2, 2}))

			svc.quietUntil = time.Now().Add(-time.Second)
			Expect(svc.Run(ctx)).To(Succeed())
			Expect(search.asked).To(Equal([]uint32{1, 1}))
		})

		It("goes on to the next when an upgrade came back to life", func() {
			downloads.due = []download.StalledDownload{due(1, true), due(2, false)}
			downloads.refusal = download.ErrStillDownloading
			Expect(svc.Run(ctx)).To(Succeed())
			Expect(downloads.tried).To(Equal([]string{"A"}))
		})

		It("does nothing when the blocked releases cannot be read", func() {
			downloads.due = []download.StalledDownload{due(1, false)}
			search.err = errors.New("read the blocked releases: boom")
			Expect(svc.Run(ctx)).To(Succeed())
			Expect(downloads.tried).To(BeEmpty())
			Expect(store.stamped).To(BeEmpty())
		})
	})

	Describe("which releases are tried", func() {
		BeforeEach(func() {
			downloads.due = []download.StalledDownload{due(1, false)}
		})

		It("passes over the stalled release, whichever tracker offers it", func() {
			search.found = []indexer.SearchResult{
				{Title: "old"}, {Title: "Renamed", InfoHash: "AA"}, {Title: "B"},
			}
			Expect(svc.Run(ctx)).To(Succeed())
			Expect(downloads.tried).To(Equal([]string{"B"}))
		})

		It("tries the next when one is refused for itself", func() {
			downloads.answers["A"] = download.ErrTorrentAlreadyExists
			Expect(svc.Run(ctx)).To(Succeed())
			Expect(downloads.tried).To(Equal([]string{"A", "B"}))
			Expect(store.stamped).To(BeEmpty())
		})

		It("gives up after five", func() {
			search.found = named("A", "B", "C", "D", "E", "F")
			for _, r := range search.found {
				downloads.answers[r.Title] = download.ErrNoWantedFiles
			}
			Expect(svc.Run(ctx)).To(Succeed())
			Expect(downloads.tried).To(HaveLen(maxCandidates))
			Expect(store.stamped).To(Equal([]uint32{1}))
		})

		DescribeTable("stops at a refusal the next release would meet too",
			func(refusal error, stamps bool) {
				downloads.answers["A"] = refusal
				Expect(svc.Run(ctx)).To(Succeed())
				Expect(downloads.tried).To(Equal([]string{"A"}))
				Expect(store.stamped).To(HaveLen(map[bool]int{true: 1}[stamps]))
			},
			Entry("no space", download.ErrNoSpace, true),
			Entry("a full engine", download.ErrClientFull, true),
			Entry("a client that is down", download.ErrUnreachable, true),
			Entry("the download resumed", download.ErrStillDownloading, false),
			Entry("the download moved on", db.ErrNotDownloading, false),
			Entry("another download came", db.ErrTitleCovered, false),
		)
	})

	Describe("Replace", func() {
		BeforeEach(func() { store.found = rec(1) })

		It("replaces at once, and outlives a request that hung up", func() {
			cancelled, cancel := context.WithCancel(ctx)
			cancel()
			created, err := svc.Replace(cancelled, 1)
			Expect(err).NotTo(HaveOccurred())
			Expect(created.Title).To(Equal("A"))
			Expect(downloads.byHand).To(BeTrue())
			Expect(downloads.cancelOK).To(BeTrue())
		})

		It("says so when there is no other release", func() {
			search.found = nil
			_, err := svc.Replace(ctx, 1)
			Expect(err).To(MatchError(ErrNoOtherRelease))
		})

		It("refuses a download that is gone or of no such kind", func() {
			store.found = nil
			_, err := svc.Replace(ctx, 1)
			Expect(err).To(MatchError(ErrNotReplaceable))
		})

		It("searches nothing for a download that finished", func() {
			downloads.check = download.ErrStillDownloading
			_, err := svc.Replace(ctx, 1)
			Expect(err).To(MatchError(download.ErrStillDownloading))
			Expect(search.asked).To(BeEmpty())
		})

		It("takes one replacement of a download at a time", func() {
			done, ok := svc.claim(1)
			Expect(ok).To(BeTrue())
			_, err := svc.Replace(ctx, 1)
			Expect(err).To(MatchError(ErrBusy))
			downloads.due = []download.StalledDownload{due(1, false)}
			Expect(svc.Run(ctx)).To(Succeed())
			Expect(search.asked).To(BeEmpty())
			done()
			_, err = svc.Replace(ctx, 1)
			Expect(err).NotTo(HaveOccurred())
		})

		It("hands on an outage as it is", func() {
			search.err = outage
			_, err := svc.Replace(ctx, 1)
			Expect(indexer.Unavailable(err)).To(BeTrue())
		})
	})
})
