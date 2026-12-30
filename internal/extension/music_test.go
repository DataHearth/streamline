package extension

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"sync"
	"sync/atomic"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/testutil"
	"github.com/datahearth/streamline/internal/testutil/configtest"
)

type fakeMusic struct {
	result  MusicSearchResult
	added   MusicAddResult
	state   MusicStateResult
	err     error
	queries []string
	adds    []MusicAddCall
	states  []MusicStateCall
	mu      sync.Mutex

	// hold, when set, keeps every Search waiting until it is closed.
	hold    chan struct{}
	running atomic.Int32
}

func (f *fakeMusic) Search(
	_ context.Context,
	userID uint32,
	query string,
) (MusicSearchResult, error) {
	f.mu.Lock()
	f.queries = append(f.queries, query)
	f.mu.Unlock()
	if f.hold != nil {
		f.running.Add(1)
		<-f.hold
		f.running.Add(-1)
	}
	return f.result, f.err
}

func (f *fakeMusic) Add(_ context.Context, c MusicAddCall) (MusicAddResult, error) {
	f.mu.Lock()
	f.adds = append(f.adds, c)
	f.mu.Unlock()
	return f.added, f.err
}

func (f *fakeMusic) State(
	_ context.Context,
	c MusicStateCall,
) (MusicStateResult, error) {
	f.mu.Lock()
	f.states = append(f.states, c)
	f.mu.Unlock()
	return f.state, f.err
}

var _ = Describe("music requests service", Label("integration"), func() {
	var (
		ctx   = context.Background()
		cfg   *config.Config
		music *fakeMusic
		mgr   *Manager
	)

	setup := func(impl MusicRequests) {
		corePath := filepath.Join(cfg.DataDir, "core.db")
		client, err := db.Open(ctx, corePath)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { client.Close() })
		mgr = NewManager(cfg.DataDir, corePath, nil, nil, impl)
		DeferCleanup(func() { Expect(mgr.Close(ctx)).To(Succeed()) })
	}

	start := func(wasm string, services ...string) {
		GinkgoHelper()
		src := testutil.EchoModule(wasm)
		cfg.Extensions = []config.ExtensionEntry{{
			Name: "echo", Source: src, Enabled: true,
			Grants: config.ExtensionGrants{
				Mounts:   []string{"/", "/inner"},
				Views:    []string{"books"},
				Services: services,
				Folders:  folderGrantsFor(wasm),
			},
		}}
		Expect(mgr.Reconcile(ctx)).To(Succeed())
		for _, s := range mgr.Statuses() {
			Expect(s.State).To(Equal(StateRunning), s.Reason)
		}
	}

	call := func(path string, body any) Response {
		GinkgoHelper()
		b, err := json.Marshal(body)
		Expect(err).NotTo(HaveOccurred())
		resp, ok, err := mgr.Call(ctx, "echo", Request{
			Method: http.MethodPost, Path: path, Body: b,
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(ok).To(BeTrue())
		return resp
	}

	search := func(query string) Response {
		GinkgoHelper()
		return call("/music/search", MusicSearchCall{UserID: 7, Query: query})
	}

	BeforeEach(func() {
		cfg = configtest.Setup()
		music = &fakeMusic{}
	})

	Context("with the grant", func() {
		BeforeEach(func() {
			setup(music)
			start(
				"echo-full.wasm",
				"serve_file", "ffmpeg", "library_scan", "music_requests",
			)
		})

		It("hands the search and its answer through", func() {
			music.result = MusicSearchResult{
				Artists: []MusicArtistHit{{
					MBID: "a-1", Name: "BADBADNOTGOOD", State: MusicStateNone,
				}},
				Albums: []MusicAlbumHit{}, Tracks: []MusicTrackHit{},
				Failed: []string{"albums"},
			}

			resp := search("  badbadnotgood ")

			Expect(resp.Status).To(Equal(200), string(resp.Body))
			Expect(resp.Body).To(MatchJSON(`{
				"artists": [{"mbid":"a-1","name":"BADBADNOTGOOD","state":"none"}],
				"albums": [], "tracks": [], "failed": ["albums"]
			}`))
			Expect(music.queries).To(Equal([]string{"badbadnotgood"}))
		})

		DescribeTable("refuses a query of the wrong length before searching",
			func(query string) {
				resp := search(query)
				Expect(resp.Status).To(Equal(422))
				Expect(string(resp.Body)).To(HavePrefix("invalid: "))
				Expect(music.queries).To(BeEmpty())
			},
			Entry("one character", " a "),
			Entry("201 characters", string(make([]rune, 201))),
		)

		It("carries the implementation's code onto the answer", func() {
			music.err = &MusicError{
				Code:    MusicCodeLocked,
				Message: "the account is locked",
			}

			resp := search("nirvana")

			Expect(resp.Status).To(Equal(422))
			Expect(string(resp.Body)).To(Equal("locked: the account is locked"))
		})

		It("answers any other error as failed", func() {
			music.err = errors.New("database is locked")

			resp := call("/music/add", MusicAddCall{UserID: 7, Kind: "artist"})

			Expect(resp.Status).To(Equal(422))
			Expect(string(resp.Body)).To(Equal("failed: database is locked"))
		})

		It("hands the ask and its outcome through", func() {
			music.added = MusicAddResult{Outcome: MusicOutcomeRequested}
			in := MusicAddCall{
				UserID: 7, Kind: "album", MBID: "rg-1", ArtistMBID: "a-1",
				ArtistName: "BADBADNOTGOOD", Title: "IV",
			}

			resp := call("/music/add", in)

			Expect(resp.Status).To(Equal(200), string(resp.Body))
			Expect(resp.Body).To(MatchJSON(`{"outcome":"requested"}`))
			Expect(music.adds).To(Equal([]MusicAddCall{in}))
		})

		It("hands the ids and their states through", func() {
			music.state = MusicStateResult{
				Artist: MusicStateLibrary, Album: MusicStateNone,
			}
			in := MusicStateCall{UserID: 7, ArtistMBID: "a-1", AlbumMBID: "rg-1"}

			resp := call("/music/state", in)

			Expect(resp.Status).To(Equal(200), string(resp.Body))
			Expect(resp.Body).To(MatchJSON(`{"artist":"library","album":"none"}`))
			Expect(music.states).To(Equal([]MusicStateCall{in}))
		})

		It("leaves out the state of an id not asked about", func() {
			music.state = MusicStateResult{Album: MusicStateRequested}

			resp := call(
				"/music/state",
				MusicStateCall{UserID: 7, AlbumMBID: "rg-1"},
			)

			Expect(resp.Status).To(Equal(200), string(resp.Body))
			Expect(resp.Body).To(MatchJSON(`{"album":"requested"}`))
		})

		It("carries a music_state refusal onto the answer", func() {
			music.err = &MusicError{Code: MusicCodeInvalid, Message: "no id"}

			resp := call("/music/state", MusicStateCall{UserID: 7})

			Expect(resp.Status).To(Equal(422))
			Expect(string(resp.Body)).To(Equal("invalid: no id"))
		})

		It("runs two searches at once and tells a third the host is busy", func() {
			music.hold = make(chan struct{})
			var wg sync.WaitGroup
			for range MaxMusicSearches {
				wg.Go(func() {
					defer GinkgoRecover()
					Expect(search("nirvana").Status).To(Equal(200))
				})
			}
			Eventually(music.running.Load).Should(BeEquivalentTo(MaxMusicSearches))

			resp := search("nirvana")

			Expect(resp.Status).To(Equal(422))
			Expect(string(resp.Body)).To(HavePrefix("busy: "))
			close(music.hold)
			wg.Wait()
			Expect(search("nirvana").Status).To(Equal(200))
		})
	})

	Context("without the grant", func() {
		BeforeEach(func() {
			setup(music)
			start("echo.wasm", "serve_file")
		})

		It("refuses music_search and searches nothing", func() {
			resp := search("nirvana")
			Expect(resp.Status).To(Equal(422))
			Expect(string(resp.Body)).
				To(Equal("denied: music_requests is not granted to this extension"))
			Expect(music.queries).To(BeEmpty())
		})

		It("refuses music_add and asks for nothing", func() {
			resp := call("/music/add", MusicAddCall{UserID: 7, Kind: "artist"})
			Expect(resp.Status).To(Equal(422))
			Expect(string(resp.Body)).To(HavePrefix("denied: "))
			Expect(music.adds).To(BeEmpty())
		})

		It("refuses music_state and reads nothing", func() {
			resp := call(
				"/music/state",
				MusicStateCall{UserID: 7, ArtistMBID: "a-1"},
			)
			Expect(resp.Status).To(Equal(422))
			Expect(string(resp.Body)).
				To(Equal("denied: music_requests is not granted to this extension"))
			Expect(music.states).To(BeEmpty())
		})
	})

	Context("on a host with no music service", func() {
		BeforeEach(func() {
			setup(nil)
			start(
				"echo-full.wasm",
				"serve_file", "ffmpeg", "library_scan", "music_requests",
			)
		})

		It("answers unavailable", func() {
			resp := search("nirvana")
			Expect(resp.Status).To(Equal(422))
			Expect(string(resp.Body)).To(HavePrefix("unavailable: "))
		})
	})
})
