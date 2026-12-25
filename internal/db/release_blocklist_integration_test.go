package db

import (
	"context"
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/downloadrecord"
	entmovie "github.com/datahearth/streamline/ent/movie"
)

var _ = Describe("Blocklist entries", Label("integration", "db"), func() {
	var (
		ctx     context.Context
		client  *ent.Client
		store   *DB
		movieID uint32
	)

	BeforeEach(func() {
		ctx = context.Background()
		var err error
		client, err = Open(ctx, ":memory:")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { client.Close() })
		store = New(client)
		movieID = client.Movie.Create().
			SetTitle("The Glass Harbour").SetOriginalTitle("The Glass Harbour").
			SetYear(2025).SetTmdbID(1).SetStatus(entmovie.StatusAvailable).
			SaveX(ctx).ID
	})

	record := func(
		hash string,
		status downloadrecord.Status,
		edit ...func(*CreateDownloadRecordParams),
	) *ent.DownloadRecord {
		GinkgoHelper()
		p := CreateDownloadRecordParams{
			Title: "Rel-" + hash, Size: 1, TorrentHash: hash, Status: status,
			MovieID: movieID, DownloadClientName: "qbit",
		}
		for _, f := range edit {
			f(&p)
		}
		rec, err := store.CreateDownloadRecord(ctx, p)
		Expect(err).NotTo(HaveOccurred())
		return rec
	}
	listed := func() []uint32 {
		GinkgoHelper()
		recs, total, err := store.ListBlockedDownloadRecords(ctx, 50, 0)
		Expect(err).NotTo(HaveOccurred())
		Expect(total).To(BeEquivalentTo(len(recs)))
		ids := make([]uint32, len(recs))
		for i, r := range recs {
			ids[i] = r.ID
		}
		return ids
	}

	It("blocks an imported release and allows it again, moving nothing", func() {
		day := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
		rec := record("done", downloadrecord.StatusCompleted)
		client.DownloadRecord.UpdateOne(rec).
			SetUpdateTime(day).SetImportedAt(day).ExecX(ctx)

		Expect(store.BlockDownloadRecord(ctx, rec.ID)).To(Succeed())

		got := client.DownloadRecord.GetX(ctx, rec.ID)
		Expect(got.Status).To(Equal(downloadrecord.StatusCompleted))
		Expect(
			got.RejectedAt,
		).To(HaveValue(BeTemporally("~", time.Now(), time.Minute)))
		Expect(got.RejectedReason).To(Equal(downloadrecord.RejectedReasonByHand))
		Expect(
			got.UpdateTime,
		).To(BeTemporally("==", day), "its place in the history")
		Expect(client.Movie.GetX(ctx, movieID).Status).
			To(Equal(entmovie.StatusAvailable))
		Expect(listed()).To(Equal([]uint32{rec.ID}))
		bl, err := store.RejectedReleases(ctx)
		Expect(err).NotTo(HaveOccurred())
		at, ok := bl.BlockedAt(BlockMovie, movieID, "done", "other")
		Expect(ok).To(BeTrue())
		Expect(at).To(BeTemporally("==", *got.RejectedAt))

		By("being kept by both clean-ups, since it is the entry")
		Expect(store.DeleteCompletedDownloadRecordsBefore(ctx, time.Now(), nil)).
			To(BeZero())
		Expect(store.DeleteAllCompletedDownloadRecords(ctx, nil)).To(BeZero())

		Expect(store.UnblockDownloadRecord(ctx, rec.ID)).To(Succeed())
		got = client.DownloadRecord.GetX(ctx, rec.ID)
		Expect(got.Rejected).To(BeFalse())
		Expect(got.RejectedAt).To(BeNil())
		Expect(got.RejectedReason).To(BeEmpty())
		Expect(got.UpdateTime).To(BeTemporally("==", day))
		Expect(listed()).To(BeEmpty())
		Expect(ent.IsNotFound(store.UnblockDownloadRecord(ctx, rec.ID))).To(BeTrue())
	})

	It("stamps when and why a rejected download was, and drops its path", func() {
		rec := record("held", downloadrecord.StatusDownloading,
			func(p *CreateDownloadRecordParams) { p.SavePath = "/downloads/x" })
		Expect(store.RejectDownloadingRecord(
			ctx, rec.ID, downloadrecord.RejectedReasonUnusable, "image",
		)).To(Succeed())

		got := client.DownloadRecord.GetX(ctx, rec.ID)
		Expect(got.RejectedAt).NotTo(BeNil())
		Expect(got.RejectedReason).To(Equal(downloadrecord.RejectedReasonUnusable))
		Expect(got.SavePath).To(BeEmpty())

		By("not being retried once allowed again: its files are gone")
		Expect(store.UnblockDownloadRecord(ctx, rec.ID)).To(Succeed())
		Expect(client.DownloadRecord.GetX(ctx, rec.ID).SavePath).To(BeEmpty())
	})

	It("lists the newest first, a page at a time", func() {
		ids := make([]uint32, 0, 3)
		for i := range 3 {
			rec := record(fmt.Sprint("n", i), downloadrecord.StatusFailed)
			client.DownloadRecord.UpdateOne(rec).SetRejected(true).
				SetRejectedAt(time.Unix(int64(1000+i), 0)).ExecX(ctx)
			ids = append(ids, rec.ID)
		}
		Expect(listed()).To(Equal([]uint32{ids[2], ids[1], ids[0]}))
		recs, total, err := store.ListBlockedDownloadRecords(ctx, 1, 1)
		Expect(err).NotTo(HaveOccurred())
		Expect(total).To(BeEquivalentTo(3))
		Expect(recs).To(HaveLen(1))
		Expect(recs[0].ID).To(Equal(ids[1]))
		Expect(recs[0].Edges.Movie.Title).To(Equal("The Glass Harbour"))
	})

	It("refuses what names no release or no title", func() {
		for _, rec := range []*ent.DownloadRecord{
			record("live", downloadrecord.StatusDownloading),
			record("held", downloadrecord.StatusHeld),
			record("up", downloadrecord.StatusFailed,
				func(p *CreateDownloadRecordParams) { p.Uploaded = true }),
			record("lost", downloadrecord.StatusCompleted,
				func(p *CreateDownloadRecordParams) { p.MovieID = 0 }),
		} {
			Expect(ent.IsNotFound(store.BlockDownloadRecord(ctx, rec.ID))).
				To(BeTrue(), rec.Title)
		}
		Expect(listed()).To(BeEmpty())
	})

	It("leaves an entry whose title was deleted off the list", func() {
		rec := record("gone", downloadrecord.StatusCompleted)
		Expect(store.BlockDownloadRecord(ctx, rec.ID)).To(Succeed())
		client.DownloadRecord.UpdateOne(rec).ClearMovie().ExecX(ctx)
		Expect(listed()).To(BeEmpty())
	})
})
