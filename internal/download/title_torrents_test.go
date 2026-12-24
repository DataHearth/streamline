package download

import (
	"context"
	"errors"
	"fmt"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/mock"

	"github.com/datahearth/streamline/ent"
	dbmocks "github.com/datahearth/streamline/internal/db/mocks"
	"github.com/datahearth/streamline/internal/testutil/configtest"
)

// titleClient records the removals it is asked for and answers the hashes in
// fail with their error.
type titleClient struct {
	stubClient

	fail    map[string]error
	asked   []string
	deleted []bool
}

func (c *titleClient) RemoveTorrent(
	_ context.Context,
	hash string,
	deleteFiles bool,
) error {
	c.asked = append(c.asked, hash)
	c.deleted = append(c.deleted, deleteFiles)
	return c.fail[hash]
}

var _ = Describe("RemoveOwedTorrents", Label("unit", "downloads"), func() {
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
	// owe has the store list one owed torrent per hash, ids counting from 1.
	owe := func(client string, hashes ...string) {
		GinkgoHelper()
		out := make([]*ent.TitleTorrentRemoval, 0, len(hashes))
		for i, h := range hashes {
			out = append(out, &ent.TitleTorrentRemoval{
				ID: uint32(i + 1), Client: client, Hash: h,
			})
		}
		store.EXPECT().ListTitleTorrentRemovals(mock.Anything).
			Return(out, nil).Once()
	}
	// settles expects the row of each id to go.
	settles := func(ids ...uint32) {
		GinkgoHelper()
		for _, id := range ids {
			store.EXPECT().DeleteTitleTorrentRemoval(mock.Anything, id).
				Return(nil).Once()
		}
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

	It("removes each torrent with its data and settles its row", func() {
		owe("embedded", "a", "b")
		owned([]string{"a", "b"})
		settles(1, 2)

		Expect(mgr.RemoveOwedTorrents(ctx)).To(Succeed())

		Expect(client.asked).To(Equal([]string{"a", "b"}))
		Expect(client.deleted).To(Equal([]bool{true, true}))
	})

	It("spares a torrent another title's record still names", func() {
		owe("embedded", "a", "shared")
		owned([]string{"a", "shared"}, "shared")
		settles(1, 2)

		Expect(mgr.RemoveOwedTorrents(ctx)).To(Succeed())

		Expect(client.asked).To(Equal([]string{"a"}))
	})

	It("removes nothing when it cannot tell what is still owned", func() {
		owe("embedded", "a")
		store.EXPECT().OwnedTorrentHashes(mock.Anything, []string{"a"}).
			Return(nil, errors.New("db boom")).Once()

		Expect(mgr.RemoveOwedTorrents(ctx)).
			To(MatchError(ContainSubstring("db boom")))

		Expect(client.asked).To(BeEmpty())
	})

	It("settles a torrent the client no longer holds", func() {
		owe("embedded", "gone", "b")
		owned([]string{"gone", "b"})
		client.fail["gone"] = fmt.Errorf("%w: gone", ErrTorrentNotFound)
		settles(1, 2)

		Expect(mgr.RemoveOwedTorrents(ctx)).To(Succeed())

		Expect(client.asked).To(Equal([]string{"gone", "b"}))
	})

	// A client that is down answers each call after its timeout: one failure
	// is enough to stop asking it, and the rows left are the next pass's.
	It("gives up on a client at its first failure and keeps the rest owed", func() {
		owe("embedded", "a", "bad", "c")
		owned([]string{"a", "bad", "c"})
		client.fail["bad"] = errors.New("connection refused")
		settles(1)

		Expect(mgr.RemoveOwedTorrents(ctx)).To(Succeed())

		Expect(client.asked).To(Equal([]string{"a", "bad"}))
	})

	It("does not ask a disabled client, and owes it nothing more", func() {
		setup(false)
		owe("embedded", "a")
		owned([]string{"a"})
		settles(1)

		Expect(mgr.RemoveOwedTorrents(ctx)).To(Succeed())

		Expect(client.asked).To(BeEmpty())
	})

	It("does not ask a client the config no longer has", func() {
		owe("ghost", "a")
		owned([]string{"a"})
		settles(1)

		Expect(mgr.RemoveOwedTorrents(ctx)).To(Succeed())

		Expect(client.asked).To(BeEmpty())
	})

	It("does nothing with nothing owed", func() {
		owe("embedded")

		Expect(mgr.RemoveOwedTorrents(ctx)).To(Succeed())
	})
})
