package restapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"time"

	"github.com/go-chi/chi/v5"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/mock"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/album"
	entbook "github.com/datahearth/streamline/ent/book"
	"github.com/datahearth/streamline/ent/bookseries"
	"github.com/datahearth/streamline/ent/episode"
	entmovie "github.com/datahearth/streamline/ent/movie"
	"github.com/datahearth/streamline/internal/auth"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/download"
	downloadmocks "github.com/datahearth/streamline/internal/download/mocks"
	"github.com/datahearth/streamline/internal/media/book"
	"github.com/datahearth/streamline/internal/media/movie"
	"github.com/datahearth/streamline/internal/media/music"
	"github.com/datahearth/streamline/internal/media/tvshow"
)

// The summary and the four lists over one database, every answer read off the
// API as a request_only member gets it.
var _ = Describe("Library summary", Label("integration", "server"), func() {
	var (
		ctx    context.Context
		client *ent.Client
		srv    *httptest.Server

		past   = time.Now().AddDate(-1, 0, 0)
		future = time.Now().AddDate(1, 0, 0)
		nextID uint32
	)

	// id numbers the provider ids, which only have to differ.
	id := func() uint32 {
		nextID++
		return nextID
	}

	BeforeEach(func() {
		ctx = context.Background()
		var err error
		client, err = db.Open(ctx, ":memory:")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { Expect(client.Close()).To(Succeed()) })
		store := db.New(client)

		dl := downloadmocks.NewMockDownloader(GinkgoT())
		dl.EXPECT().
			Queue(mock.Anything).
			Return(download.QueueSnapshot{}, nil).
			Maybe()

		r := chi.NewRouter()
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				next.ServeHTTP(w, r.WithContext(auth.ContextWithClaims(
					r.Context(),
					&auth.Claims{UserID: 1, Role: roleRequestOnly},
				)))
			})
		})
		Mount(r, New(Deps{
			Store:     store,
			Downloads: dl,
			Movies:    movie.NewService(store, nil, nil, dl, nil, nil),
			TVShows:   tvshow.NewService(store, nil, nil, dl, nil, nil),
			Music: music.NewService(
				store, nil, nil, nil, nil, dl, nil, nil, nil, nil, nil, nil, nil,
			),
			Books: book.NewService(store, nil, nil, nil, dl, nil, nil, nil),
		}))
		srv = httptest.NewServer(r)
		DeferCleanup(srv.Close)
	})

	get := func(path string, out any) {
		GinkgoHelper()
		resp, err := http.Get(srv.URL + "/api/v1" + path)
		Expect(err).NotTo(HaveOccurred())
		defer resp.Body.Close()
		Expect(resp.StatusCode).To(Equal(http.StatusOK), path)
		Expect(json.NewDecoder(resp.Body).Decode(out)).To(Succeed())
	}

	seedMovies := func() {
		for _, m := range []struct {
			status    entmovie.Status
			monitored bool
		}{
			{entmovie.StatusAvailable, true},
			{entmovie.StatusAvailable, false},
			{entmovie.StatusWanted, true},
			{entmovie.StatusWanted, false},
			{entmovie.StatusDownloading, true},
			{entmovie.StatusImporting, true},
			{entmovie.StatusFailed, true},
		} {
			client.Movie.Create().SetTitle("M").SetOriginalTitle("M").SetYear(2020).
				SetTmdbID(id()).SetStatus(m.status).SetMonitored(m.monitored).
				ExecX(ctx)
		}
	}

	type ep struct {
		status    episode.Status
		monitored bool
		file      bool
		air       *time.Time
	}
	seedShow := func(monitored bool, seasons map[uint16][]ep) {
		show := client.TVShow.Create().SetTitle("S").SetYear(2020).
			SetTvdbID(id()).SetMonitored(monitored).SaveX(ctx)
		for number, eps := range seasons {
			se := client.Season.Create().SetNumber(number).SetTvShow(show).SaveX(ctx)
			for i, e := range eps {
				row := client.Episode.Create().
					SetNumber(uint16(i + 1)).
					SetSeason(se).
					SetStatus(e.status).
					SetMonitored(e.monitored).
					SetNillableAirDate(e.air).
					SaveX(ctx)
				if e.file {
					client.MediaFile.Create().SetEpisode(row).SetSize(1).
						SetPath(fmt.Sprintf("/tv/%d.mkv", row.ID)).ExecX(ctx)
				}
			}
		}
	}
	seedSeries := func() {
		seedShow(true, map[uint16][]ep{
			0: { // specials
				{episode.StatusDownloading, true, false, &past},
				{episode.StatusAvailable, true, true, &past},
				{episode.StatusWanted, true, false, &past},
			},
			1: {
				{episode.StatusAvailable, true, true, &past},
				{episode.StatusAvailable, false, true, &past},
				{episode.StatusWanted, true, false, &past},
				{episode.StatusWanted, false, false, &past},
				{episode.StatusWanted, true, false, nil},
				{episode.StatusWanted, true, false, &future},
				{episode.StatusDownloading, true, false, &past},
				{episode.StatusImporting, false, false, &past},
			},
		})
		seedShow(false, map[uint16][]ep{1: {
			{episode.StatusAvailable, true, true, &past},
			{episode.StatusWanted, true, false, &past},
			{episode.StatusDownloading, true, false, &past},
		}})
	}

	seedMusic := func() {
		artist := func(name string) *ent.Artist {
			return client.Artist.Create().SetName(name).SetMbid(name).SaveX(ctx)
		}
		owner, guest, other := artist("Owner"), artist("Guest"), artist("Other")
		add := func(status album.Status, monitored bool, out *time.Time) *ent.AlbumCreate {
			return client.Album.Create().SetTitle("A").SetMbid(fmt.Sprint(id())).
				SetArtist(owner).SetStatus(status).SetMonitored(monitored).
				SetNillableReleaseDate(out)
		}
		add(album.StatusWanted, true, &past).ExecX(ctx)
		add(album.StatusWanted, true, nil).ExecX(ctx)
		add(album.StatusWanted, true, &future).ExecX(ctx)
		add(album.StatusWanted, false, &past).ExecX(ctx)
		add(album.StatusAvailable, false, &past).ExecX(ctx)
		// Grabbed before its date: on its way, not upcoming.
		add(album.StatusDownloading, true, &future).ExecX(ctx)
		add(album.StatusPaused, true, &past).ExecX(ctx)
		add(album.StatusDownloading, false, &past).ExecX(ctx)
		add(album.StatusFailed, true, &past).ExecX(ctx)
		add(album.StatusAvailable, true, &past).AddCoArtists(guest, other).ExecX(ctx)
		add(album.StatusWanted, true, &past).AddCoArtists(guest).ExecX(ctx)
	}

	seedBooks := func() {
		add := func(status entbook.EbookStatus, monitored bool, out *time.Time) *ent.BookCreate {
			return client.Book.Create().SetTitle("B").SetHardcoverID(id()).
				SetEbookStatus(status).SetEbookMonitored(monitored).
				SetNillableReleaseDate(out)
		}
		add(entbook.EbookStatusAvailable, true, &past).ExecX(ctx)
		add(entbook.EbookStatusWanted, true, &past).ExecX(ctx)
		add(entbook.EbookStatusWanted, true, &future).ExecX(ctx)
		add(entbook.EbookStatusSkipped, false, &past).
			SetAudiobookMonitored(true).
			SetAudiobookStatus(entbook.AudiobookStatusDownloading).ExecX(ctx)

		series := func(m bookseries.Monitor) *ent.BookSeries {
			return client.BookSeries.Create().SetTitle("BS").SetHardcoverID(id()).
				SetMonitor(m).SaveX(ctx)
		}
		now := time.Now()
		landing := series(bookseries.MonitorAll)
		add(entbook.EbookStatusDownloading, true, &past).
			SetSeries(landing).SetLastRefreshedAt(now).ExecX(ctx)
		add(entbook.EbookStatusWanted, true, &past).
			SetSeries(landing).SetLastRefreshedAt(now).ExecX(ctx)
		add(entbook.EbookStatusWanted, true, &past).
			SetSeries(series(bookseries.MonitorAll)).
			SetLastRefreshedAt(now).ExecX(ctx)
		add(entbook.EbookStatusWanted, true, &past).
			SetSeries(series(bookseries.MonitorNone)).
			SetLastRefreshedAt(now).ExecX(ctx)
		// A stub volume is never searched, so its series wants nothing yet.
		add(entbook.EbookStatusWanted, true, &past).
			SetSeries(series(bookseries.MonitorAll)).ExecX(ctx)
	}

	It("answers zeros for an empty library", func() {
		var got LibrarySummary
		get("/library/summary", &got)
		Expect(got).To(Equal(LibrarySummary{}))
	})

	It("counts what the four lists report", func() {
		seedMovies()
		seedSeries()
		seedMusic()
		seedBooks()

		var got LibrarySummary
		get("/library/summary", &got)
		Expect(got).To(Equal(LibrarySummary{
			Movies: MovieSummary{Total: 7, Available: 2, Downloading: 2, Wanted: 1},
			Series: SeriesSummary{
				Shows: 2, Total: 7, Available: 3, Downloading: 4, Wanted: 2,
			},
			Music: MusicSummary{
				Artists: 3, Total: 8, Available: 2, Downloading: 2, Wanted: 3,
			},
			Books: BookSummary{
				Books:       4,
				Series:      4,
				Total:       8,
				Available:   4,
				Downloading: 2,
				Wanted:      2,
			},
		}))

		var listed LibrarySummary

		var movies PaginatedMovies
		get("/movies?limit=100", &movies)
		for _, m := range movies.Items {
			listed.Movies.Total++
			switch {
			case m.Status == "available":
				listed.Movies.Available++
			case m.Status == "downloading", m.Status == "importing":
				listed.Movies.Downloading++
			case m.Status == "wanted" && m.Monitored:
				listed.Movies.Wanted++
			}
		}

		var shows PaginatedTVShows
		get("/series?limit=100", &shows)
		n := func(v *uint32) uint32 {
			if v == nil {
				return 0
			}
			return *v
		}
		for _, s := range shows.Items {
			listed.Series.Shows++
			listed.Series.Total += n(s.TotalEpisodes)
			listed.Series.Available += n(s.HaveEpisodes)
			listed.Series.Downloading += n(
				s.DownloadingEpisodes,
			) + n(
				s.ImportingEpisodes,
			)
			if s.Monitored {
				listed.Series.Wanted += n(s.WantedEpisodes)
			}
		}

		var artists PaginatedMusicArtists
		get("/music/artists?limit=100", &artists)
		seen := map[uint32]bool{}
		for _, a := range artists.Items {
			listed.Music.Artists++
			for _, r := range a.Albums {
				// A shared release is in every one of its artists' lists.
				if seen[r.Id] {
					continue
				}
				seen[r.Id] = true
				if r.Status == "upcoming" ||
					(!r.Monitored && r.Status != "available") {
					continue
				}
				listed.Music.Total++
				switch r.Status {
				case "available":
					listed.Music.Available++
				case "downloading", "paused":
					listed.Music.Downloading++
				case "wanted":
					listed.Music.Wanted++
				}
			}
		}

		var shelf PaginatedShelf
		get("/books?limit=100", &shelf)
		for _, i := range shelf.Items {
			listed.Books.Total++
			if i.Type == "series" {
				listed.Books.Series++
			} else {
				listed.Books.Books++
			}
			switch i.Status {
			case "available":
				listed.Books.Available++
			case "downloading":
				listed.Books.Downloading++
			case "wanted":
				listed.Books.Wanted++
			}
		}

		Expect(got).To(Equal(listed))
	})
})
