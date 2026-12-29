package download

import (
	"context"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/stretchr/testify/mock"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/downloadrecord"
	dbmocks "github.com/datahearth/streamline/internal/db/mocks"
	"github.com/datahearth/streamline/internal/testutil/configtest"
)

// queueClient is a builtin client whose torrent read is the spec's.
type queueClient struct {
	stubClient
	restoring atomic.Bool
	reads     atomic.Int32
	get       func(ctx context.Context) (*Torrent, error)
}

func (c *queueClient) Restoring() bool { return c.restoring.Load() }

func (c *queueClient) GetTorrent(
	ctx context.Context,
	_ string,
) (*Torrent, error) {
	c.reads.Add(1)
	return c.get(ctx)
}

var _ = Describe("Queue refresh", Label("unit", "downloads"), func() {
	var (
		ctx    context.Context
		store  *dbmocks.MockStore
		client *queueClient
		mgr    *download
	)

	downloading := func() []*ent.DownloadRecord {
		rec := &ent.DownloadRecord{
			ID: 5, Title: "Dune", TorrentHash: "abc",
			DownloadClientName: "embedded",
			Status:             downloadrecord.StatusDownloading,
		}
		rec.Edges.Movie = &ent.Movie{ID: 1, Title: "Dune"}
		return []*ent.DownloadRecord{rec}
	}

	// expire ends the cached snapshot's TTL, so the next Queue refreshes.
	expire := func() {
		mgr.qmu.Lock()
		defer mgr.qmu.Unlock()
		mgr.qAt = time.Now().Add(-time.Hour)
	}

	BeforeEach(func() {
		ctx = context.Background()
		store = dbmocks.NewMockStore(GinkgoT())
		client = &queueClient{}
		mgr = New(store, client).(*download)
		configtest.Setup(map[string]any{
			"download_clients": []map[string]any{{
				"name": "embedded", "client_type": "builtin",
				"download_dir": "/downloads", "enabled": true,
			}},
		})
		store.EXPECT().ListActiveDownloadRecords(mock.Anything).
			Return(downloading(), nil)

		timeout := queueClientTimeout
		queueClientTimeout = 100 * time.Millisecond
		DeferCleanup(func() { queueClientTimeout = timeout })
	})

	stalledAt := func(progress float64) func(context.Context) (*Torrent, error) {
		return func(context.Context) (*Torrent, error) {
			return &Torrent{Progress: progress, Status: StatusStalled}, nil
		}
	}
	blocked := func(ctx context.Context) (*Torrent, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}

	Describe("a download its client calls downloading", func() {
		reading := func(t Torrent) func(context.Context) (*Torrent, error) {
			t.Status = StatusDownloading
			return func(context.Context) (*Torrent, error) { return &t, nil }
		}
		status := func(idle time.Duration, t Torrent) string {
			GinkgoHelper()
			mgr.idle.m = map[uint32]*idleState{5: {idle: idle}}
			client.get = reading(t)
			expire()
			snap, err := mgr.Queue(ctx)
			Expect(err).NotTo(HaveOccurred())
			Expect(snap.Items[0].Idle).To(Equal(idle))
			return snap.Items[0].Status
		}

		It("shows as stalled after ten minutes with no data", func() {
			Expect(status(9*time.Minute, Torrent{})).To(Equal("downloading"))
			Expect(status(10*time.Minute, Torrent{})).To(Equal("stalled"))
		})

		It("does not while it is halted, or receiving again", func() {
			Expect(status(time.Hour, Torrent{Halted: true})).
				To(Equal("downloading"))
			Expect(status(time.Hour, Torrent{DownloadSpeed: 10})).
				To(Equal("downloading"))
		})
	})

	It("answers within the read timeout when a client does not", func() {
		client.get = blocked

		start := time.Now()
		snap, err := mgr.Queue(ctx)

		Expect(err).NotTo(HaveOccurred())
		Expect(time.Since(start)).To(BeNumerically("<", time.Second))
		Expect(snap.Items).To(HaveLen(1))
		Expect(snap.Items[0].Status).To(Equal("downloading"))
		Expect(snap.Items[0].Progress).To(BeZero())
	})

	It("keeps the last status and progress when a client does not answer", func() {
		client.get = stalledAt(0.4)
		_, err := mgr.Queue(ctx)
		Expect(err).NotTo(HaveOccurred())

		client.get = blocked
		expire()
		snap, err := mgr.Queue(ctx)

		Expect(err).NotTo(HaveOccurred())
		Expect(snap.Items[0].Status).To(Equal("stalled"))
		Expect(snap.Items[0].Progress).To(Equal(0.4))
	})

	It("does not read a restoring client, and keeps what it last read", func() {
		client.get = stalledAt(0.4)
		_, err := mgr.Queue(ctx)
		Expect(err).NotTo(HaveOccurred())

		client.restoring.Store(true)
		client.get = blocked
		expire()
		start := time.Now()
		snap, err := mgr.Queue(ctx)

		Expect(err).NotTo(HaveOccurred())
		Expect(time.Since(start)).To(BeNumerically("<", queueClientTimeout))
		Expect(client.reads.Load()).To(BeEquivalentTo(1))
		Expect(snap.Items[0].Status).To(Equal("stalled"))
		Expect(snap.Items[0].Progress).To(Equal(0.4))
	})

	It("drops the last progress of a torrent the client no longer has", func() {
		client.get = stalledAt(0.4)
		_, err := mgr.Queue(ctx)
		Expect(err).NotTo(HaveOccurred())

		client.get = func(context.Context) (*Torrent, error) {
			return nil, ErrTorrentNotFound
		}
		expire()
		snap, err := mgr.Queue(ctx)

		Expect(err).NotTo(HaveOccurred())
		Expect(snap.Items[0].Status).To(Equal("downloading"))
		Expect(snap.Items[0].Progress).To(BeZero())
	})

	It("reads the records again once told that one moved", func() {
		progress := 0.1
		client.get = func(context.Context) (*Torrent, error) {
			progress += 0.1
			return &Torrent{Progress: progress, Status: StatusDownloading}, nil
		}
		read := func() float64 {
			GinkgoHelper()
			snap, err := mgr.Queue(ctx)
			Expect(err).NotTo(HaveOccurred())
			return snap.Items[0].Progress
		}
		Expect(read()).To(Equal(0.2))
		Expect(read()).To(Equal(0.2), "the snapshot is fresh")

		mgr.ForgetQueue()

		Expect(read()).To(BeNumerically("~", 0.3))
		Expect(read()).To(BeNumerically("~", 0.3), "and fresh again")
	})

	It("reads the clients for a caller that hung up", func() {
		client.get = func(ctx context.Context) (*Torrent, error) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			return &Torrent{Progress: 0.7, Status: StatusDownloading}, nil
		}
		gone, cancel := context.WithCancel(ctx)
		cancel()

		snap, err := mgr.Queue(gone)

		Expect(err).NotTo(HaveOccurred())
		Expect(snap.Items[0].Progress).To(Equal(0.7))
	})
})
