package download

import (
	"context"
	"errors"
	"fmt"
	"sync"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/mock"

	"github.com/datahearth/streamline/internal/db"
	dbmocks "github.com/datahearth/streamline/internal/db/mocks"
	"github.com/datahearth/streamline/internal/testutil/configtest"
)

// titleClient records the removals it is asked for and answers the hashes in
// fail with their error.
type titleClient struct {
	stubClient

	mu      sync.Mutex
	fail    map[string]error
	asked   []string
	deleted []bool
}

func (c *titleClient) RemoveTorrent(
	_ context.Context,
	hash string,
	deleteFiles bool,
) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asked = append(c.asked, hash)
	c.deleted = append(c.deleted, deleteFiles)
	return c.fail[hash]
}

func (c *titleClient) removals() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.asked...)
}

var _ = Describe("RemoveTitleTorrents", Label("unit", "downloads"), func() {
	var (
		ctx    context.Context
		store  *dbmocks.MockStore
		client *titleClient
		mgr    *download
	)

	// The engine is handed over as the builtin client, so the entry named
	// "embedded" is the one the fake answers for.
	setup := func(enabled bool) {
		GinkgoHelper()
		configtest.Setup(map[string]any{
			"download_clients": []map[string]any{{
				"name": "embedded", "client_type": "builtin",
				"download_dir": "/downloads", "enabled": enabled,
			}},
		})
	}
	refs := func(hashes ...string) []db.TorrentRef {
		out := make([]db.TorrentRef, 0, len(hashes))
		for _, h := range hashes {
			out = append(out, db.TorrentRef{Client: "embedded", Hash: h})
		}
		return out
	}
	owned := func(hashes []string, still ...string) {
		GinkgoHelper()
		set := map[string]struct{}{}
		for _, h := range still {
			set[h] = struct{}{}
		}
		store.EXPECT().OwnedTorrentHashes(mock.Anything, hashes).
			Return(set, nil).Once()
	}

	BeforeEach(func() {
		ctx = context.Background()
		store = dbmocks.NewMockStore(GinkgoT())
		client = &titleClient{fail: map[string]error{}}
		mgr = New(store, client).(*download)
		setup(true)
	})

	It("removes each torrent with its data", func() {
		owned([]string{"a", "b"})

		mgr.removeTitleTorrents(ctx, refs("a", "b"))

		Expect(client.asked).To(Equal([]string{"a", "b"}))
		Expect(client.deleted).To(Equal([]bool{true, true}))
	})

	It("spares a torrent another title's record still names", func() {
		owned([]string{"a", "shared"}, "shared")

		mgr.removeTitleTorrents(ctx, refs("a", "shared"))

		Expect(client.asked).To(Equal([]string{"a"}))
	})

	It("removes nothing when it cannot tell what is still owned", func() {
		store.EXPECT().OwnedTorrentHashes(mock.Anything, []string{"a"}).
			Return(nil, errors.New("db boom")).Once()

		mgr.removeTitleTorrents(ctx, refs("a"))

		Expect(client.asked).To(BeEmpty())
	})

	It("carries on past a torrent the client no longer holds", func() {
		owned([]string{"gone", "b"})
		client.fail["gone"] = fmt.Errorf("%w: gone", ErrTorrentNotFound)

		mgr.removeTitleTorrents(ctx, refs("gone", "b"))

		Expect(client.asked).To(Equal([]string{"gone", "b"}))
	})

	// A client that is down answers each call after its timeout: one failure
	// is enough to stop asking it.
	It("gives up on a client at its first failure", func() {
		owned([]string{"a", "bad", "c"})
		client.fail["bad"] = errors.New("connection refused")

		mgr.removeTitleTorrents(ctx, refs("a", "bad", "c"))

		Expect(client.asked).To(Equal([]string{"a", "bad"}))
	})

	It("does not ask a disabled client", func() {
		setup(false)
		owned([]string{"a"})

		mgr.removeTitleTorrents(ctx, refs("a"))

		Expect(client.asked).To(BeEmpty())
	})

	It("does not ask a client the config no longer has", func() {
		owned([]string{"a"})

		mgr.removeTitleTorrents(ctx, []db.TorrentRef{{Client: "ghost", Hash: "a"}})

		Expect(client.asked).To(BeEmpty())
	})

	It("returns before the client answers, and outlives its request", func() {
		owned([]string{"a"})
		reqCtx, cancel := context.WithCancel(ctx)
		cancel()

		mgr.RemoveTitleTorrents(reqCtx, refs("a"))

		Eventually(client.removals).Should(Equal([]string{"a"}))
	})

	It("starts nothing for a title with no torrent", func() {
		mgr.RemoveTitleTorrents(ctx, nil)
	})

	Describe("TitleTorrents", func() {
		It("lists what the store holds for the title", func() {
			store.EXPECT().TitleTorrents(mock.Anything, db.TitleSeries, uint32(7)).
				Return(refs("a"), nil).Once()

			Expect(mgr.TitleTorrents(ctx, db.TitleSeries, 7)).To(Equal(refs("a")))
		})

		It("lists none when the read fails, so nothing is removed", func() {
			store.EXPECT().TitleTorrents(mock.Anything, db.TitleMovie, uint32(7)).
				Return(nil, errors.New("db boom")).Once()

			Expect(mgr.TitleTorrents(ctx, db.TitleMovie, 7)).To(BeEmpty())
		})
	})

	Describe("SettleOwnerlessRecords", func() {
		It("passes the store's failure on", func() {
			boom := errors.New("db boom")
			store.EXPECT().SettleOwnerlessRecords(mock.Anything).
				Return(0, boom).Once()

			Expect(mgr.SettleOwnerlessRecords(ctx)).To(MatchError(boom))
		})
	})
})
