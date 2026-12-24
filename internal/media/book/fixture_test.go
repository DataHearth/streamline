package book

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"sync"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/onsi/gomega/gleak"
	"github.com/stretchr/testify/mock"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/internal/db"
	dlmocks "github.com/datahearth/streamline/internal/download/mocks"
	idxmocks "github.com/datahearth/streamline/internal/indexer/mocks"
	"github.com/datahearth/streamline/internal/library/removal"
	"github.com/datahearth/streamline/internal/metadata"
	metamocks "github.com/datahearth/streamline/internal/metadata/mocks"
	"github.com/datahearth/streamline/internal/testutil"
	"github.com/datahearth/streamline/internal/testutil/configtest"
)

// fakePosters records what the service fetches and removes. A mock would fail
// the spec when the background fetch finishes after it.
type fakePosters struct {
	mu      sync.Mutex
	fetched []fetch
	removed []fetch
	// hold, when set, answers every Fetch.
	hold func(ctx context.Context) error
}

type fetch struct {
	kind string
	id   uint32
	src  string
}

func (p *fakePosters) Fetch(
	ctx context.Context,
	kind string,
	id uint32,
	src string,
) error {
	p.mu.Lock()
	p.fetched = append(p.fetched, fetch{kind, id, src})
	hold := p.hold
	p.mu.Unlock()
	if hold != nil {
		return hold(ctx)
	}
	return nil
}

func (p *fakePosters) Follow(
	context.Context,
	string,
	uint32,
	string,
) error {
	return nil
}

func (p *fakePosters) Put(
	context.Context,
	string,
	uint32,
	io.Reader,
) error {
	return nil
}

func (p *fakePosters) Serve(http.ResponseWriter, *http.Request, string, uint32) {}

func (p *fakePosters) Path(
	kind string,
	id uint32,
) string {
	return "/posters/" + kind
}

func (p *fakePosters) Remove(kind string, id uint32) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.removed = append(p.removed, fetch{kind: kind, id: id})
	return nil
}

func (p *fakePosters) fetches() []fetch {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]fetch(nil), p.fetched...)
}

func (p *fakePosters) removals() []fetch {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]fetch(nil), p.removed...)
}

// budgetedProvider is the mock provider with a daily budget the spec controls.
type budgetedProvider struct {
	*metamocks.MockBookProvider
	remaining, reserve int
}

func (b *budgetedProvider) Remaining() int   { return b.remaining }
func (b *budgetedProvider) ScanReserve() int { return b.reserve }

// built is every Service the running spec built.
var built []*Service

// Every AfterEach runs before every DeferCleanup, so a service's background
// work stops, and the spec is checked for goroutines still running, while its
// database, config, directories and mocks still stand.
var _ = AfterEach(func() {
	services := built
	built = nil
	testutil.StopBackground(
		services,
		// The scheduler manualContext starts is the spec's own; its
		// DeferCleanup stops it after this check, and FailOnLeaks checks it
		// then.
		gleak.IgnoringTopFunction(
			"github.com/datahearth/streamline/internal/scheduler.(*Scheduler).Start",
		),
		gleak.IgnoringTopFunction(
			"github.com/datahearth/streamline/internal/scheduler.(*Scheduler).runJob",
		),
	)
})

// stopAfterSpec stops the service's background work when the spec ends.
func stopAfterSpec(s *Service) *Service {
	built = append(built, s)
	return s
}

type fixture struct {
	ctx     context.Context
	client  *ent.Client
	store   *db.DB
	meta    *metamocks.MockBookProvider
	posters *fakePosters
	idx     *idxmocks.MockManager
	dl      *dlmocks.MockDownloader
	svc     *Service
	dir     string
}

func bookConfig() map[string]any {
	return map[string]any{
		"book_quality_profiles": []map[string]any{{
			"name":            "std",
			"upgrade_allowed": true,
			"ebook": map[string]any{
				"formats": []string{"EPUB", "CBZ"}, "preferred": "EPUB",
			},
			"audiobook": map[string]any{
				"formats": []string{"M4B", "MP3"}, "preferred": "M4B",
				"min_bitrate": 64,
			},
		}, {
			"name": "comics",
			"ebook": map[string]any{
				"formats": []string{"CBZ"}, "preferred": "CBZ",
			},
			"audiobook": map[string]any{
				"formats": []string{"M4B"}, "preferred": "M4B",
			},
		}},
		"book_quality_default_profiles": map[string]any{
			"novel": "std", "bd": "comics", "comic": "comics", "manga": "comics",
		},
	}
}

func newFixture() *fixture {
	GinkgoHelper()
	f := &fixture{ctx: context.Background(), dir: GinkgoT().TempDir()}
	cfg := bookConfig()
	cfg["library"] = map[string]any{
		"ebook_path":        f.dir + "/ebooks",
		"audiobook_path":    f.dir + "/audio",
		"no_match_cooldown": "6h",
		"max_grab_failures": 3,
		"book_language":     "en",
	}
	cfg["download_clients"] = []map[string]any{{
		"name":        "qbit",
		"client_type": "qbittorrent",
		"host":        "127.0.0.1",
		"port":        8080,
		"auth_method": "password",
		"enabled":     true,
	}}
	configtest.Setup(cfg)

	var err error
	f.client, err = db.Open(f.ctx, ":memory:")
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(func() { f.client.Close() })
	f.store = db.New(f.client)
	f.meta = metamocks.NewMockBookProvider(GinkgoT())
	f.posters = &fakePosters{}
	f.idx = idxmocks.NewMockManager(GinkgoT())
	f.dl = dlmocks.NewMockDownloader(GinkgoT())
	// What a delete owes the clients stays in the store, for a spec to read.
	f.dl.EXPECT().RemoveOwedTorrents(mock.Anything).Return(nil).Maybe()
	f.svc = stopAfterSpec(
		NewService(
			f.store, f.meta, f.posters, f.idx, f.dl, nil, nil,
			syncRemovals{removal.New(f.store, f.dl, nil)},
		),
	)
	return f
}

// rec builds a Hardcover record with an English and a French ebook and an
// English audiobook, each in its own publisher.
func rec(id uint32, title string) *metadata.BookRecord {
	return &metadata.BookRecord{
		HardcoverID: id,
		Title:       title,
		Description: "About " + title,
		ReleaseYear: 2005,
		Kind:        metadata.BookKindNovel,
		CoverURL:    "https://img/b" + itoa(id) + ".jpg",
		Credits: []metadata.BookCredit{{
			AuthorHardcoverID: 10, Name: "Brandon Sanderson",
			ImageURL: "https://img/a10.jpg", Role: metadata.RoleAuthor,
		}},
		OriginalLanguage: "en",
		Editions: []metadata.EditionRecord{
			{
				HardcoverID: id*10 + 1,
				Language:    "en",
				Title:       title,
				Publisher:   "Tor",
				Year:        2005,
				Format:      metadata.FormatEbook,
				Original:    true,
				Popularity:  9,
			},
			{
				HardcoverID: id*10 + 2,
				Language:    "fr",
				Title:       title + " (fr)",
				Publisher:   "Mnemos",
				Year:        2008,
				Format:      metadata.FormatEbook,
				Popularity:  4,
			},
			{
				HardcoverID: id*10 + 3,
				Language:    "en",
				Title:       title,
				Publisher:   "Audible",
				Year:        2006,
				Format:      metadata.FormatAudiobook,
				Original:    true,
				Popularity:  3,
			},
		},
	}
}

func itoa(n uint32) string { return strconv.FormatUint(uint64(n), 10) }

// addBook adds a book through the service the way the API does.
func (f *fixture) addBook(hc uint32, title string, monitor string) *ent.Book {
	GinkgoHelper()
	f.meta.EXPECT().GetBooks(anyCtx, ids(hc)).
		Return([]*metadata.BookRecord{rec(hc, title)}, nil).Once()
	b, err := f.svc.AddBook(f.ctx, AddBookParams{HardcoverID: hc, Monitor: monitor})
	Expect(err).NotTo(HaveOccurred())
	return b
}

func (f *fixture) reloadBook(id uint32) *ent.Book {
	GinkgoHelper()
	b, err := f.store.FindBookByID(f.ctx, id)
	Expect(err).NotTo(HaveOccurred())
	return b
}

func (f *fixture) reloadSeries(id uint32) *ent.BookSeries {
	GinkgoHelper()
	s, err := f.store.FindSeriesByID(f.ctx, id)
	Expect(err).NotTo(HaveOccurred())
	return s
}

// hangUpAtDelete returns a context cancelled as a delete reaches the database.
func (f *fixture) hangUpAtDelete() context.Context {
	GinkgoHelper()
	ctx, cancel := context.WithCancel(f.ctx)
	DeferCleanup(cancel)
	f.svc.db = hangUpStore{Store: f.store, hangUp: cancel}
	return ctx
}

// owedTorrents lists the "client/hash" of the torrents deletes left owed.
func (f *fixture) owedTorrents() []string {
	GinkgoHelper()
	rows, err := f.store.ListTitleTorrentRemovals(f.ctx)
	Expect(err).NotTo(HaveOccurred())
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.Client+"/"+r.Hash)
	}
	return out
}

// syncRemovals runs a removal pass on the caller's goroutine, so a spec sees
// what a delete with files leaves on disk as soon as it returns.
type syncRemovals struct{ *removal.Service }

func (r syncRemovals) Start(ctx context.Context) {
	defer GinkgoRecover()
	Expect(r.Run(ctx)).To(Succeed())
}

// hangUpStore cancels its caller's context as a title delete reaches the
// database: a client hanging up in the middle of one.
type hangUpStore struct {
	db.Store
	hangUp context.CancelFunc
}

func (s hangUpStore) DeleteBook(
	ctx context.Context, id uint32, stat db.FileStat,
) ([]uint32, error) {
	s.hangUp()
	return s.Store.DeleteBook(ctx, id, stat)
}

func (s hangUpStore) DeleteSeries(
	ctx context.Context, id uint32, stat db.FileStat,
) ([]uint32, error) {
	s.hangUp()
	return s.Store.DeleteSeries(ctx, id, stat)
}
