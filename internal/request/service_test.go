package request_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/datahearth/streamline/ent"
	entartist "github.com/datahearth/streamline/ent/artist"
	entrequest "github.com/datahearth/streamline/ent/request"
	"github.com/datahearth/streamline/ent/user"
	"github.com/datahearth/streamline/internal/db"
	dbmocks "github.com/datahearth/streamline/internal/db/mocks"
	"github.com/datahearth/streamline/internal/library"
	"github.com/datahearth/streamline/internal/media/book"
	"github.com/datahearth/streamline/internal/metadata"
	metadatamocks "github.com/datahearth/streamline/internal/metadata/mocks"
	"github.com/datahearth/streamline/internal/request"
	reqmocks "github.com/datahearth/streamline/internal/request/mocks"
	"github.com/datahearth/streamline/internal/role"
	"github.com/datahearth/streamline/internal/testutil/configtest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/mock"
)

// barrierStore holds every insert until both callers have cleared the
// duplicate pre-check, reproducing the interleaving the unique index has to
// catch instead of leaving it to the scheduler.
type barrierStore struct {
	db.Store
	gate *sync.WaitGroup
}

func (s barrierStore) CreateRequest(
	ctx context.Context,
	p db.CreateRequestParams,
) (*ent.Request, error) {
	s.gate.Done()
	s.gate.Wait()
	return s.Store.CreateRequest(ctx, p)
}

const artistUUID = "5b11f4ce-a62d-471e-81fc-a69a8278c7da"

var _ = Describe("Request service", Label("unit", "request"), func() {
	var (
		ctx      context.Context
		storeMk  *dbmocks.MockStore_Expecter
		movieMk  *reqmocks.MockMovieAdder_Expecter
		showMk   *reqmocks.MockShowAdder_Expecter
		artistMk *reqmocks.MockArtistAdder_Expecter
		albumMk  *reqmocks.MockAlbumMonitor_Expecter
		bookMk   *reqmocks.MockBookAdder_Expecter
		metaMk   *metadatamocks.MockMusicProvider_Expecter
		svc      *request.Service
	)

	BeforeEach(func() {
		ctx = context.Background()
		configtest.Setup(map[string]any{
			"quality_profiles": []map[string]any{{
				"name":                 "hd",
				"preferred_resolution": "1080p",
				"min_resolution":       "720p",
			}},
			"movie_quality_default_profile":  "hd",
			"series_quality_default_profile": "hd",
			"music_quality_profiles": []map[string]any{{
				"name": "Lossless", "tiers": []string{"lossless"},
				"preferred": "lossless",
			}},
			"music_quality_default_profile": "Lossless",
			"book_quality_profiles": []map[string]any{
				{
					"name": "Retail",
					"ebook": map[string]any{
						"formats":   []string{"EPUB"},
						"preferred": "EPUB",
					},
					"audiobook": map[string]any{
						"formats":   []string{"M4B"},
						"preferred": "M4B",
					},
				},
			},
			"book_quality_default_profiles": map[string]any{
				"novel": "Retail",
				"bd":    "Retail",
				"comic": "Retail",
				"manga": "Retail",
			},
		})
		store := dbmocks.NewMockStore(GinkgoT())
		storeMk = store.EXPECT()
		movies := reqmocks.NewMockMovieAdder(GinkgoT())
		movieMk = movies.EXPECT()
		shows := reqmocks.NewMockShowAdder(GinkgoT())
		showMk = shows.EXPECT()
		artists := reqmocks.NewMockArtistAdder(GinkgoT())
		artistMk = artists.EXPECT()
		albums := reqmocks.NewMockAlbumMonitor(GinkgoT())
		albumMk = albums.EXPECT()
		books := reqmocks.NewMockBookAdder(GinkgoT())
		bookMk = books.EXPECT()
		meta := metadatamocks.NewMockMusicProvider(GinkgoT())
		metaMk = meta.EXPECT()
		svc = request.NewService(store, movies, shows, artists, albums, books, meta)
	})

	Describe("Create", func() {
		It("creates a movie request when none active and not in library", func() {
			storeMk.FindActiveRequest(mock.Anything, "movie", uint32(5)).
				Return(nil, nil).Once()
			movieMk.GetByTMDBID(mock.Anything, uint32(5)).
				Return(nil, errors.New("not found")).Once()
			storeMk.CreateRequest(mock.Anything, mock.MatchedBy(func(p db.CreateRequestParams) bool {
				return p.MediaType == "movie" && p.MediaID == 5 && p.RequesterID == 9
			})).
				Return(&ent.Request{Status: entrequest.StatusPending, ID: 1}, nil).
				Once()

			r, err := svc.Create(
				ctx,
				request.CreateParams{
					MediaType:      "movie",
					MediaID:        5,
					Title:          "Flick",
					RequesterID:    9,
					QualityProfile: "",
				},
			)
			Expect(err).NotTo(HaveOccurred())
			Expect(r.ID).To(Equal(uint32(1)))
		})

		It("records the requester's preferred quality profile", func() {
			storeMk.FindActiveRequest(mock.Anything, "movie", uint32(5)).
				Return(nil, nil).Once()
			movieMk.GetByTMDBID(mock.Anything, uint32(5)).
				Return(nil, errors.New("not found")).Once()
			storeMk.CreateRequest(mock.Anything, mock.MatchedBy(func(p db.CreateRequestParams) bool {
				return p.QualityProfile == "Remux"
			})).
				Return(&ent.Request{Status: entrequest.StatusPending, ID: 1}, nil).
				Once()

			_, err := svc.Create(
				ctx,
				request.CreateParams{
					MediaType:      "movie",
					MediaID:        5,
					Title:          "Flick",
					RequesterID:    9,
					QualityProfile: "Remux",
				},
			)
			Expect(err).NotTo(HaveOccurred())
		})

		It("rejects duplicates when an active request exists", func() {
			storeMk.FindActiveRequest(mock.Anything, "movie", uint32(5)).
				Return(&ent.Request{Status: entrequest.StatusPending, ID: 7}, nil).
				Once()

			_, err := svc.Create(
				ctx,
				request.CreateParams{
					MediaType:      "movie",
					MediaID:        5,
					Title:          "Flick",
					RequesterID:    9,
					QualityProfile: "",
				},
			)
			Expect(err).To(MatchError(request.ErrDuplicate))
		})

		It("rejects when the movie is already in the library", func() {
			storeMk.FindActiveRequest(mock.Anything, "movie", uint32(5)).
				Return(nil, nil).Once()
			movieMk.GetByTMDBID(mock.Anything, uint32(5)).
				Return(&ent.Movie{ID: 3}, nil).Once()

			_, err := svc.Create(
				ctx,
				request.CreateParams{
					MediaType:      "movie",
					MediaID:        5,
					Title:          "Flick",
					RequesterID:    9,
					QualityProfile: "",
				},
			)
			Expect(err).To(MatchError(request.ErrDuplicate))
		})

		It("maps a unique-index violation to request.ErrDuplicate", func() {
			storeMk.FindActiveRequest(mock.Anything, "movie", uint32(5)).
				Return(nil, nil).Once()
			movieMk.GetByTMDBID(mock.Anything, uint32(5)).
				Return(nil, errors.New("not found")).Once()
			storeMk.CreateRequest(mock.Anything, mock.Anything).
				Return(nil, &ent.ConstraintError{}).Once()

			_, err := svc.Create(
				ctx,
				request.CreateParams{
					MediaType:      "movie",
					MediaID:        5,
					Title:          "Flick",
					RequesterID:    9,
					QualityProfile: "",
				},
			)
			Expect(err).To(MatchError(request.ErrDuplicate))
		})

		It("rejects when the show is already in the library", func() {
			storeMk.FindActiveRequest(mock.Anything, "tvshow", uint32(8)).
				Return(nil, nil).Once()
			storeMk.FindTVShowByTVDBID(mock.Anything, uint32(8)).
				Return(&ent.TVShow{ID: 2}, nil).Once()

			_, err := svc.Create(
				ctx,
				request.CreateParams{
					MediaType:      "tvshow",
					MediaID:        8,
					Title:          "Show",
					RequesterID:    9,
					QualityProfile: "",
				},
			)
			Expect(err).To(MatchError(request.ErrDuplicate))
		})
	})

	Describe("Create music requests", func() {
		const artistMBID = "artist-1"

		It("persists an artist request keyed by MBID", func() {
			storeMk.FindActiveRequestByMBID(mock.Anything, "artist", artistMBID).
				Return(nil, nil).Once()
			storeMk.FindArtistByMBID(mock.Anything, artistMBID).
				Return(nil, nil).Once()
			storeMk.CreateRequest(mock.Anything, mock.MatchedBy(func(p db.CreateRequestParams) bool {
				return p.MediaType == "artist" && p.MediaMBID == artistMBID &&
					p.MediaID == 0
			})).
				Return(&ent.Request{Status: entrequest.StatusPending, ID: 1}, nil).
				Once()

			r, err := svc.Create(ctx, request.CreateParams{
				MediaType:   "artist",
				MediaMBID:   artistMBID,
				Title:       "A",
				RequesterID: 9,
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(r.ID).To(Equal(uint32(1)))
		})

		It("rejects a duplicate active artist request", func() {
			storeMk.FindActiveRequestByMBID(mock.Anything, "artist", artistMBID).
				Return(&ent.Request{Status: entrequest.StatusPending, ID: 7}, nil).
				Once()

			_, err := svc.Create(ctx, request.CreateParams{
				MediaType:   "artist",
				MediaMBID:   artistMBID,
				Title:       "A",
				RequesterID: 9,
			})
			Expect(err).To(MatchError(request.ErrDuplicate))
		})

		It("rejects an artist the library holds with the policy all", func() {
			storeMk.FindActiveRequestByMBID(mock.Anything, "artist", artistMBID).
				Return(nil, nil).Once()
			storeMk.FindArtistByMBID(mock.Anything, artistMBID).
				Return(&ent.Artist{ID: 2, Monitor: entartist.MonitorAll}, nil).Once()

			_, err := svc.Create(ctx, request.CreateParams{
				MediaType:   "artist",
				MediaMBID:   artistMBID,
				Title:       "A",
				RequesterID: 9,
			})
			Expect(err).To(MatchError(request.ErrDuplicate))
		})

		It("accepts an artist the library holds with another policy", func() {
			storeMk.FindActiveRequestByMBID(mock.Anything, "artist", artistMBID).
				Return(nil, nil).Once()
			storeMk.FindArtistByMBID(mock.Anything, artistMBID).
				Return(&ent.Artist{ID: 2, Monitor: entartist.MonitorManual}, nil).
				Once()
			storeMk.CreateRequest(mock.Anything, mock.Anything).
				Return(&ent.Request{Status: entrequest.StatusPending, ID: 3}, nil).
				Once()

			r, err := svc.Create(ctx, request.CreateParams{
				MediaType: "artist", MediaMBID: artistMBID, Title: "A",
				RequesterID: 9,
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(r.ID).To(Equal(uint32(3)))
		})

		It("reuses an approved request for an artist not held with all", func() {
			storeMk.FindActiveRequestByMBID(mock.Anything, "artist", artistMBID).
				Return(&ent.Request{Status: entrequest.StatusAvailable, ID: 7}, nil).
				Once()
			storeMk.FindArtistByMBID(mock.Anything, artistMBID).
				Return(&ent.Artist{ID: 2, Monitor: entartist.MonitorManual}, nil).
				Once()
			storeMk.RenewRequest(mock.Anything, uint32(7), mock.MatchedBy(func(p db.CreateRequestParams) bool {
				return p.RequesterID == 9 && p.Title == "A"
			})).
				Return(&ent.Request{Status: entrequest.StatusPending, ID: 7}, nil).
				Once()

			r, err := svc.Create(ctx, request.CreateParams{
				MediaType: "artist", MediaMBID: artistMBID, Title: "A",
				RequesterID: 9,
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(r.ID).To(Equal(uint32(7)))
		})

		It("rejects an approved request for an artist held with all", func() {
			storeMk.FindActiveRequestByMBID(mock.Anything, "artist", artistMBID).
				Return(&ent.Request{Status: entrequest.StatusApproved, ID: 7}, nil).
				Once()
			storeMk.FindArtistByMBID(mock.Anything, artistMBID).
				Return(&ent.Artist{ID: 2, Monitor: entartist.MonitorAll}, nil).Once()

			_, err := svc.Create(ctx, request.CreateParams{
				MediaType: "artist", MediaMBID: artistMBID, Title: "A",
				RequesterID: 9,
			})
			Expect(err).To(MatchError(request.ErrDuplicate))
		})

		It(
			"maps a unique-index violation on an artist to request.ErrDuplicate",
			func() {
				storeMk.FindActiveRequestByMBID(mock.Anything, "artist", artistMBID).
					Return(nil, nil).Once()
				storeMk.FindArtistByMBID(mock.Anything, artistMBID).
					Return(nil, nil).Once()
				storeMk.CreateRequest(mock.Anything, mock.Anything).
					Return(nil, &ent.ConstraintError{}).Once()

				_, err := svc.Create(ctx, request.CreateParams{
					MediaType:   "artist",
					MediaMBID:   artistMBID,
					Title:       "A",
					RequesterID: 9,
				})
				Expect(err).To(MatchError(request.ErrDuplicate))
			},
		)

		DescribeTable("rejects an invalid identity or type before any store call",
			func(p request.CreateParams) {
				_, err := svc.Create(ctx, p)
				Expect(err).To(MatchError(request.ErrInvalidRequest))
			},
			Entry("artist without an mbid",
				request.CreateParams{MediaType: "artist", Title: "A"}),
			Entry(
				"artist with a media_id",
				request.CreateParams{
					MediaType: "artist",
					MediaMBID: "x",
					MediaID:   3,
				},
			),
			Entry("movie without a media_id",
				request.CreateParams{MediaType: "movie", Title: "M"}),
			Entry(
				"tvshow with an mbid",
				request.CreateParams{
					MediaType: "tvshow",
					MediaID:   3,
					MediaMBID: "x",
				},
			),
			Entry("book without a media_id",
				request.CreateParams{MediaType: "book", Title: "B"}),
			Entry("book with an mbid",
				request.CreateParams{MediaType: "book", MediaID: 3, MediaMBID: "x"}),
			Entry("book_series without a media_id",
				request.CreateParams{MediaType: "book_series", Title: "S"}),
			Entry("album without hints",
				request.CreateParams{MediaType: "album", MediaMBID: "x"}),
			Entry("album with a media_id", request.CreateParams{
				MediaType: "album", MediaMBID: "x", MediaID: 3,
				ArtistMBID: artistUUID, ArtistName: "Nirvana",
			}),
			Entry("album with an artist_mbid that is not a UUID",
				request.CreateParams{
					MediaType: "album", MediaMBID: "x",
					ArtistMBID: "artist-1", ArtistName: "Nirvana",
				}),
			Entry("album with an empty artist name", request.CreateParams{
				MediaType: "album", MediaMBID: "x", ArtistMBID: artistUUID,
			}),
			Entry("album with an over-long artist name", request.CreateParams{
				MediaType: "album", MediaMBID: "x", ArtistMBID: artistUUID,
				ArtistName: strings.Repeat("n", 201),
			}),
			Entry("artist hints on a movie", request.CreateParams{
				MediaType: "movie", MediaID: 3, ArtistName: "Nirvana",
			}),
			Entry("the removed author type",
				request.CreateParams{MediaType: "author", MediaID: 3}),
		)
	})

	Describe("Approve music requests", func() {
		const artistMBID = "artist-1"
		artistReq := &ent.Request{
			Status:    entrequest.StatusPending,
			ID:        1,
			MediaType: "artist",
			MediaMbid: artistMBID,
		}

		It("adds the artist monitored all, then approves", func() {
			storeMk.GetRequest(mock.Anything, uint32(1)).
				Return(artistReq, nil).Twice()
			artistMk.AddArtist(mock.Anything, artistMBID, "all", "Lossless").
				Return(nil).Once()
			storeMk.ApproveRequest(mock.Anything, uint32(1), uint32(9)).
				Return(nil).Once()

			_, err := svc.Approve(ctx, 1, 9, "Lossless")
			Expect(err).NotTo(HaveOccurred())
		})

		It("passes an empty profile through as the family default", func() {
			storeMk.GetRequest(mock.Anything, uint32(1)).
				Return(artistReq, nil).Twice()
			artistMk.AddArtist(mock.Anything, artistMBID, "all", "").
				Return(nil).Once()
			storeMk.ApproveRequest(mock.Anything, uint32(1), uint32(9)).
				Return(nil).Once()

			_, err := svc.Approve(ctx, 1, 9, "")
			Expect(err).NotTo(HaveOccurred())
		})

		It("marks the request available when the artist is already all", func() {
			storeMk.GetRequest(mock.Anything, uint32(1)).
				Return(artistReq, nil).Twice()
			artistMk.AddArtist(mock.Anything, mock.Anything, mock.Anything, mock.Anything).
				Return(fmt.Errorf("%w: mbid", request.ErrAlreadyInLibrary)).
				Once()
			artistMk.MonitorAll(mock.Anything, artistMBID).Return(false, nil).Once()
			storeMk.ApproveRequest(mock.Anything, uint32(1), uint32(9)).
				Return(nil).Once()
			storeMk.MarkRequestAvailable(mock.Anything, uint32(1)).
				Return(nil).Once()

			_, err := svc.Approve(ctx, 1, 9, "")
			Expect(err).NotTo(HaveOccurred())
		})

		It("moves a held artist to all and leaves the request approved", func() {
			storeMk.GetRequest(mock.Anything, uint32(1)).
				Return(artistReq, nil).Twice()
			artistMk.AddArtist(mock.Anything, artistMBID, "all", "").
				Return(fmt.Errorf("%w: mbid", request.ErrAlreadyInLibrary)).
				Once()
			artistMk.MonitorAll(mock.Anything, artistMBID).Return(true, nil).Once()
			storeMk.ApproveRequest(mock.Anything, uint32(1), uint32(9)).
				Return(nil).Once()

			_, err := svc.Approve(ctx, 1, 9, "")
			Expect(err).NotTo(HaveOccurred())
		})

		It("does not approve when a held artist cannot move to all", func() {
			storeMk.GetRequest(mock.Anything, uint32(1)).
				Return(artistReq, nil).Once()
			artistMk.AddArtist(mock.Anything, artistMBID, "all", "").
				Return(fmt.Errorf("%w: mbid", request.ErrAlreadyInLibrary)).
				Once()
			artistMk.MonitorAll(mock.Anything, artistMBID).
				Return(false, errors.New("database is locked")).Once()

			_, err := svc.Approve(ctx, 1, 9, "")
			Expect(err).To(MatchError(ContainSubstring("database is locked")))
		})

		It("does not approve when the artist add fails", func() {
			storeMk.GetRequest(mock.Anything, uint32(1)).
				Return(artistReq, nil).Once()
			artistMk.AddArtist(mock.Anything, mock.Anything, mock.Anything, mock.Anything).
				Return(errors.New("musicbrainz down")).
				Once()

			_, err := svc.Approve(ctx, 1, 9, "")
			Expect(err).To(MatchError(ContainSubstring("approve: add artist")))
		})

		It("refuses a profile from another family before adding anything", func() {
			storeMk.GetRequest(mock.Anything, uint32(1)).
				Return(artistReq, nil).Once()

			_, err := svc.Approve(ctx, 1, 9, "Retail")
			Expect(err).To(MatchError(request.ErrUnknownProfile))
		})
	})

	Describe("Create album requests", func() {
		const rgMBID = "rg-1"
		params := request.CreateParams{
			MediaType: "album", MediaMBID: rgMBID, Title: "Nevermind",
			ArtistMBID: artistUUID, ArtistName: "Nirvana", RequesterID: 9,
		}

		It("persists the hints and the requester's wording", func() {
			storeMk.FindActiveRequestByMBID(mock.Anything, "album", rgMBID).
				Return(nil, nil).Once()
			storeMk.IsAlbumMonitoredByMBID(mock.Anything, rgMBID).
				Return(false, nil).Once()
			storeMk.CreateRequest(mock.Anything, mock.MatchedBy(func(p db.CreateRequestParams) bool {
				return p.MediaType == "album" && p.MediaMBID == rgMBID &&
					p.ArtistMBID == artistUUID && p.ArtistName == "Nirvana" &&
					p.RequestedAs == "Nirvana"
			})).
				Return(&ent.Request{Status: entrequest.StatusPending, ID: 2}, nil).
				Once()

			_, err := svc.Create(ctx, params)
			Expect(err).NotTo(HaveOccurred())
		})

		It("rejects an album already monitored in the library", func() {
			storeMk.FindActiveRequestByMBID(mock.Anything, "album", rgMBID).
				Return(nil, nil).Once()
			storeMk.IsAlbumMonitoredByMBID(mock.Anything, rgMBID).
				Return(true, nil).Once()

			_, err := svc.Create(ctx, params)
			Expect(err).To(MatchError(request.ErrDuplicate))
		})

		It("lets an album that exists unmonitored be requested", func() {
			storeMk.FindActiveRequestByMBID(mock.Anything, "album", rgMBID).
				Return(nil, nil).Once()
			storeMk.IsAlbumMonitoredByMBID(mock.Anything, rgMBID).
				Return(false, nil).Once()
			storeMk.CreateRequest(mock.Anything, mock.Anything).
				Return(&ent.Request{Status: entrequest.StatusPending, ID: 2}, nil).
				Once()

			_, err := svc.Create(ctx, params)
			Expect(err).NotTo(HaveOccurred())
		})

		It("renews an approved request for an album no longer monitored", func() {
			storeMk.FindActiveRequestByMBID(mock.Anything, "album", rgMBID).
				Return(&ent.Request{Status: entrequest.StatusApproved, ID: 7}, nil).
				Once()
			storeMk.IsAlbumMonitoredByMBID(mock.Anything, rgMBID).
				Return(false, nil).Once()
			storeMk.RenewRequest(mock.Anything, uint32(7), mock.MatchedBy(func(p db.CreateRequestParams) bool {
				return p.RequesterID == 9 && p.Title == "Nevermind"
			})).
				Return(&ent.Request{Status: entrequest.StatusPending, ID: 7}, nil).
				Once()

			r, err := svc.Create(ctx, params)
			Expect(err).NotTo(HaveOccurred())
			Expect(r.ID).To(Equal(uint32(7)))
		})

		It("rejects an approved request for an album still monitored", func() {
			storeMk.FindActiveRequestByMBID(mock.Anything, "album", rgMBID).
				Return(&ent.Request{Status: entrequest.StatusApproved, ID: 7}, nil).
				Once()
			storeMk.IsAlbumMonitoredByMBID(mock.Anything, rgMBID).
				Return(true, nil).Once()

			_, err := svc.Create(ctx, params)
			Expect(err).To(MatchError(request.ErrDuplicate))
		})

		It("rejects an active request for the same release group", func() {
			storeMk.FindActiveRequestByMBID(mock.Anything, "album", rgMBID).
				Return(&ent.Request{Status: entrequest.StatusPending, ID: 7}, nil).
				Once()

			_, err := svc.Create(ctx, params)
			Expect(err).To(MatchError(request.ErrDuplicate))
		})
	})

	Describe("Approve album requests", func() {
		const (
			rgMBID     = "rg-1"
			artistMBID = "artist-1"
		)
		albumReq := &ent.Request{
			Status: entrequest.StatusPending,
			ID:     2, MediaType: "album", MediaMbid: rgMBID,
			ArtistMbid: "liar-mbid", ArtistName: "Liar",
		}
		verified := &metadata.ReleaseGroupDetails{
			ArtistMBID: artistMBID, ArtistName: "Nirvana",
		}

		It(
			"adds a missing artist with manual monitoring and keeps only the verified pair",
			func() {
				storeMk.GetRequest(mock.Anything, uint32(2)).
					Return(albumReq, nil).
					Twice()
				metaMk.GetReleaseGroup(mock.Anything, rgMBID).
					Return(verified, nil).
					Once()
				storeMk.FindArtistByMBID(mock.Anything, artistMBID).
					Return(nil, nil).
					Once()
				artistMk.AddArtist(mock.Anything, artistMBID, "manual", "Lossless").
					Return(nil).Once()
				albumMk.MonitorAlbum(mock.Anything, artistMBID, rgMBID).
					Return(false, nil).Once()
				storeMk.ApproveAlbumRequest(
					mock.Anything, uint32(2), uint32(9), artistMBID, "Nirvana",
				).Return(nil).Once()

				_, err := svc.Approve(ctx, 2, 9, "Lossless")
				Expect(err).NotTo(HaveOccurred())
			},
		)

		It("refuses a release group credited to Various Artists", func() {
			storeMk.GetRequest(mock.Anything, uint32(2)).Return(albumReq, nil).Once()
			metaMk.GetReleaseGroup(mock.Anything, rgMBID).
				Return(&metadata.ReleaseGroupDetails{
					ArtistMBID: library.VariousArtistsMBID,
					ArtistName: "Various Artists",
				}, nil).Once()

			_, err := svc.Approve(ctx, 2, 9, "")
			Expect(err).To(MatchError(request.ErrAlbumNotFound))
		})

		It("ignores the reviewer's profile for an artist already held", func() {
			storeMk.GetRequest(mock.Anything, uint32(2)).
				Return(albumReq, nil).
				Twice()
			metaMk.GetReleaseGroup(mock.Anything, rgMBID).
				Return(verified, nil).
				Once()
			storeMk.FindArtistByMBID(mock.Anything, artistMBID).
				Return(&ent.Artist{ID: 4}, nil).Once()
			albumMk.MonitorAlbum(mock.Anything, artistMBID, rgMBID).
				Return(false, nil).Once()
			storeMk.ApproveAlbumRequest(
				mock.Anything, uint32(2), uint32(9), artistMBID, "Nirvana",
			).Return(nil).Once()

			_, err := svc.Approve(ctx, 2, 9, "Lossless")
			Expect(err).NotTo(HaveOccurred())
		})

		It(
			"marks the request available when the album is already monitored with files",
			func() {
				storeMk.GetRequest(mock.Anything, uint32(2)).
					Return(albumReq, nil).
					Twice()
				metaMk.GetReleaseGroup(mock.Anything, rgMBID).
					Return(verified, nil).
					Once()
				storeMk.FindArtistByMBID(mock.Anything, artistMBID).
					Return(&ent.Artist{ID: 4}, nil).Once()
				albumMk.MonitorAlbum(mock.Anything, artistMBID, rgMBID).
					Return(true, nil).Once()
				storeMk.ApproveAlbumRequest(
					mock.Anything, uint32(2), uint32(9), artistMBID, "Nirvana",
				).Return(nil).Once()
				storeMk.MarkRequestAvailable(mock.Anything, uint32(2)).
					Return(nil).
					Once()

				_, err := svc.Approve(ctx, 2, 9, "")
				Expect(err).NotTo(HaveOccurred())
			},
		)

		It("leaves the request pending when the album is not on the artist", func() {
			storeMk.GetRequest(mock.Anything, uint32(2)).Return(albumReq, nil).Once()
			metaMk.GetReleaseGroup(mock.Anything, rgMBID).
				Return(verified, nil).
				Once()
			storeMk.FindArtistByMBID(mock.Anything, artistMBID).
				Return(&ent.Artist{ID: 4}, nil).Once()
			albumMk.MonitorAlbum(mock.Anything, artistMBID, rgMBID).
				Return(false, fmt.Errorf("%w: %s", request.ErrAlbumNotFound, rgMBID)).
				Once()

			_, err := svc.Approve(ctx, 2, 9, "")
			Expect(err).To(MatchError(request.ErrAlbumNotFound))
		})

		It(
			"answers album not found for a release group MusicBrainz does not know",
			func() {
				storeMk.GetRequest(mock.Anything, uint32(2)).
					Return(albumReq, nil).
					Once()
				metaMk.GetReleaseGroup(mock.Anything, rgMBID).
					Return(nil, metadata.ErrNotFound).Once()

				_, err := svc.Approve(ctx, 2, 9, "")
				Expect(err).To(MatchError(request.ErrAlbumNotFound))
			},
		)

		It("refuses a profile from another family before any lookup", func() {
			storeMk.GetRequest(mock.Anything, uint32(2)).Return(albumReq, nil).Once()

			_, err := svc.Approve(ctx, 2, 9, "Retail")
			Expect(err).To(MatchError(request.ErrUnknownProfile))
		})
	})

	Describe("Create track requests", func() {
		const (
			recMBID = "rec-1"
			rgUUID  = "8f0e2b51-1c3f-4b2e-9f7a-3d5c2a1b0e94"
		)
		params := request.CreateParams{
			MediaType: "track", MediaMBID: recMBID, Title: "Lithium",
			AlbumMBID: rgUUID, ArtistMBID: artistUUID, ArtistName: "Nirvana",
			RequesterID: 9,
		}

		It("persists the album and the artist hints", func() {
			storeMk.FindActiveRequestByMBID(mock.Anything, "track", recMBID).
				Return(nil, nil).Once()
			storeMk.IsTrackWantedOrHeldByMBID(mock.Anything, recMBID).
				Return(false, nil).Once()
			storeMk.CreateRequest(mock.Anything, mock.MatchedBy(func(p db.CreateRequestParams) bool {
				return p.MediaType == "track" && p.MediaMBID == recMBID &&
					p.AlbumMBID == rgUUID && p.ArtistMBID == artistUUID &&
					p.ArtistName == "Nirvana" && p.RequestedAs == "Nirvana"
			})).
				Return(&ent.Request{Status: entrequest.StatusPending, ID: 3}, nil).
				Once()

			_, err := svc.Create(ctx, params)
			Expect(err).NotTo(HaveOccurred())
		})

		It("renews an approved request with the album of the new ask", func() {
			storeMk.FindActiveRequestByMBID(mock.Anything, "track", recMBID).
				Return(&ent.Request{
					Status: entrequest.StatusApproved, ID: 7, AlbumMbid: "rg-old",
				}, nil).Once()
			storeMk.IsTrackWantedOrHeldByMBID(mock.Anything, recMBID).
				Return(false, nil).Once()
			storeMk.RenewRequest(mock.Anything, uint32(7), mock.MatchedBy(func(p db.CreateRequestParams) bool {
				return p.RequesterID == 9 && p.AlbumMBID == rgUUID &&
					p.ArtistMBID == artistUUID && p.RequestedAs == "Nirvana"
			})).
				Return(&ent.Request{Status: entrequest.StatusPending, ID: 7}, nil).
				Once()

			r, err := svc.Create(ctx, params)
			Expect(err).NotTo(HaveOccurred())
			Expect(r.ID).To(Equal(uint32(7)))
		})

		It("rejects a track already wanted or holding a file", func() {
			storeMk.FindActiveRequestByMBID(mock.Anything, "track", recMBID).
				Return(nil, nil).Once()
			storeMk.IsTrackWantedOrHeldByMBID(mock.Anything, recMBID).
				Return(true, nil).Once()

			_, err := svc.Create(ctx, params)
			Expect(err).To(MatchError(request.ErrDuplicate))
		})

		It("needs the release group of the track's album", func() {
			p := params
			p.AlbumMBID = ""
			_, err := svc.Create(ctx, p)
			Expect(err).To(MatchError(request.ErrInvalidRequest))
		})

		It("refuses an album_mbid on any other type", func() {
			_, err := svc.Create(ctx, request.CreateParams{
				MediaType: "album", MediaMBID: "rg-1", Title: "Nevermind",
				AlbumMBID: rgUUID, ArtistMBID: artistUUID, ArtistName: "Nirvana",
				RequesterID: 9,
			})
			Expect(err).To(MatchError(request.ErrInvalidRequest))
		})
	})

	Describe("Approve track requests", func() {
		const (
			recMBID    = "rec-1"
			rgMBID     = "rg-1"
			artistMBID = "artist-1"
		)
		trackReq := &ent.Request{
			Status: entrequest.StatusPending,
			ID:     3, MediaType: "track", MediaMbid: recMBID, AlbumMbid: rgMBID,
			ArtistMbid: "liar-mbid", ArtistName: "Liar",
		}
		verified := &metadata.ReleaseGroupDetails{
			ArtistMBID: artistMBID, ArtistName: "Nirvana",
		}

		It("adds a missing artist as manual and monitors the one track", func() {
			storeMk.GetRequest(mock.Anything, uint32(3)).
				Return(trackReq, nil).
				Twice()
			metaMk.GetReleaseGroup(mock.Anything, rgMBID).
				Return(verified, nil).
				Once()
			storeMk.FindArtistByMBID(mock.Anything, artistMBID).
				Return(nil, nil).
				Once()
			artistMk.AddArtist(mock.Anything, artistMBID, "manual", "Lossless").
				Return(nil).Once()
			albumMk.MonitorTrack(mock.Anything, artistMBID, rgMBID, recMBID).
				Return(false, nil).Once()
			storeMk.ApproveAlbumRequest(
				mock.Anything, uint32(3), uint32(9), artistMBID, "Nirvana",
			).Return(nil).Once()

			_, err := svc.Approve(ctx, 3, 9, "Lossless")
			Expect(err).NotTo(HaveOccurred())
		})

		It(
			"marks the request available when the track already has its file",
			func() {
				storeMk.GetRequest(mock.Anything, uint32(3)).
					Return(trackReq, nil).
					Twice()
				metaMk.GetReleaseGroup(mock.Anything, rgMBID).
					Return(verified, nil).
					Once()
				storeMk.FindArtistByMBID(mock.Anything, artistMBID).
					Return(&ent.Artist{ID: 4}, nil).Once()
				albumMk.MonitorTrack(mock.Anything, artistMBID, rgMBID, recMBID).
					Return(true, nil).Once()
				storeMk.ApproveAlbumRequest(
					mock.Anything, uint32(3), uint32(9), artistMBID, "Nirvana",
				).Return(nil).Once()
				storeMk.MarkRequestAvailable(mock.Anything, uint32(3)).
					Return(nil).
					Once()

				_, err := svc.Approve(ctx, 3, 9, "")
				Expect(err).NotTo(HaveOccurred())
			},
		)

		It(
			"leaves the request pending when the edition lacks the recording",
			func() {
				storeMk.GetRequest(mock.Anything, uint32(3)).
					Return(trackReq, nil).
					Once()
				metaMk.GetReleaseGroup(mock.Anything, rgMBID).
					Return(verified, nil).
					Once()
				storeMk.FindArtistByMBID(mock.Anything, artistMBID).
					Return(&ent.Artist{ID: 4}, nil).Once()
				albumMk.MonitorTrack(mock.Anything, artistMBID, rgMBID, recMBID).
					Return(false, fmt.Errorf("%w: %s", request.ErrTrackNotFound, recMBID)).
					Once()

				_, err := svc.Approve(ctx, 3, 9, "")
				Expect(err).To(MatchError(request.ErrTrackNotFound))
			},
		)

		It("refuses a video profile before any lookup", func() {
			storeMk.GetRequest(mock.Anything, uint32(3)).Return(trackReq, nil).Once()

			_, err := svc.Approve(ctx, 3, 9, "hd")
			Expect(err).To(MatchError(request.ErrUnknownProfile))
		})
	})

	Describe("Create book requests", func() {
		It("persists a book request", func() {
			storeMk.FindActiveRequest(mock.Anything, "book", uint32(40)).
				Return(nil, nil).Once()
			bookMk.HasBook(mock.Anything, uint32(40)).Return(false, nil).Once()
			storeMk.CreateRequest(mock.Anything, mock.MatchedBy(func(p db.CreateRequestParams) bool {
				return p.MediaType == "book" && p.MediaID == 40
			})).
				Return(&ent.Request{Status: entrequest.StatusPending, ID: 3}, nil).
				Once()

			_, err := svc.Create(ctx, request.CreateParams{
				MediaType: "book", MediaID: 40, Title: "B", RequesterID: 9,
			})
			Expect(err).NotTo(HaveOccurred())
		})

		It("persists a series request in its own id space", func() {
			storeMk.FindActiveRequest(mock.Anything, "book_series", uint32(40)).
				Return(nil, nil).Once()
			bookMk.HasSeries(mock.Anything, uint32(40)).Return(false, nil).Once()
			storeMk.CreateRequest(mock.Anything, mock.MatchedBy(func(p db.CreateRequestParams) bool {
				return p.MediaType == "book_series" && p.MediaID == 40
			})).
				Return(&ent.Request{Status: entrequest.StatusPending, ID: 4}, nil).
				Once()

			_, err := svc.Create(ctx, request.CreateParams{
				MediaType: "book_series", MediaID: 40, Title: "S", RequesterID: 9,
			})
			Expect(err).NotTo(HaveOccurred())
		})

		It("rejects a duplicate active book request", func() {
			storeMk.FindActiveRequest(mock.Anything, "book", uint32(40)).
				Return(&ent.Request{Status: entrequest.StatusPending, ID: 7}, nil).
				Once()

			_, err := svc.Create(ctx, request.CreateParams{
				MediaType: "book", MediaID: 40, Title: "B", RequesterID: 9,
			})
			Expect(err).To(MatchError(request.ErrDuplicate))
		})

		It("rejects a book already in the library", func() {
			storeMk.FindActiveRequest(mock.Anything, "book", uint32(40)).
				Return(nil, nil).Once()
			bookMk.HasBook(mock.Anything, uint32(40)).Return(true, nil).Once()

			_, err := svc.Create(ctx, request.CreateParams{
				MediaType: "book", MediaID: 40, Title: "B", RequesterID: 9,
			})
			Expect(err).To(MatchError(request.ErrDuplicate))
		})

		It("rejects a series already in the library", func() {
			storeMk.FindActiveRequest(mock.Anything, "book_series", uint32(40)).
				Return(nil, nil).Once()
			bookMk.HasSeries(mock.Anything, uint32(40)).Return(true, nil).Once()

			_, err := svc.Create(ctx, request.CreateParams{
				MediaType: "book_series", MediaID: 40, Title: "S", RequesterID: 9,
			})
			Expect(err).To(MatchError(request.ErrDuplicate))
		})
	})

	Describe("Approve book requests", func() {
		bookReq := &ent.Request{
			Status:    entrequest.StatusPending,
			ID:        5,
			MediaType: "book",
			MediaID:   40,
		}
		seriesReq := &ent.Request{
			Status:    entrequest.StatusPending,
			ID:        6,
			MediaType: "book_series",
			MediaID:   50,
		}

		It("adds the book monitored both with the reviewer's profile", func() {
			storeMk.GetRequest(mock.Anything, uint32(5)).Return(bookReq, nil).Twice()
			bookMk.AddBook(mock.Anything, uint32(40), "both", "Retail").
				Return(nil).Once()
			storeMk.ApproveRequest(mock.Anything, uint32(5), uint32(9)).
				Return(nil).Once()

			_, err := svc.Approve(ctx, 5, 9, "Retail")
			Expect(err).NotTo(HaveOccurred())
		})

		It("adds the series monitored all", func() {
			storeMk.GetRequest(mock.Anything, uint32(6)).
				Return(seriesReq, nil).
				Twice()
			bookMk.AddSeries(mock.Anything, uint32(50), "all", "").
				Return(nil).Once()
			storeMk.ApproveRequest(mock.Anything, uint32(6), uint32(9)).
				Return(nil).Once()

			_, err := svc.Approve(ctx, 6, 9, "")
			Expect(err).NotTo(HaveOccurred())
		})

		It("marks the request available when the book is already there", func() {
			storeMk.GetRequest(mock.Anything, uint32(5)).Return(bookReq, nil).Twice()
			bookMk.AddBook(mock.Anything, mock.Anything, mock.Anything, mock.Anything).
				Return(fmt.Errorf("%w: id", request.ErrAlreadyInLibrary)).
				Once()
			storeMk.ApproveRequest(mock.Anything, uint32(5), uint32(9)).
				Return(nil).Once()
			storeMk.MarkRequestAvailable(mock.Anything, uint32(5)).
				Return(nil).Once()

			_, err := svc.Approve(ctx, 5, 9, "")
			Expect(err).NotTo(HaveOccurred())
		})

		It("does not approve when hardcover is not configured", func() {
			storeMk.GetRequest(mock.Anything, uint32(5)).Return(bookReq, nil).Once()
			bookMk.AddBook(mock.Anything, mock.Anything, mock.Anything, mock.Anything).
				Return(book.ErrNotConfigured).
				Once()

			_, err := svc.Approve(ctx, 5, 9, "")
			Expect(err).To(MatchError(book.ErrNotConfigured))
		})

		It("refuses a music profile on a book before adding anything", func() {
			storeMk.GetRequest(mock.Anything, uint32(5)).Return(bookReq, nil).Once()

			_, err := svc.Approve(ctx, 5, 9, "Lossless")
			Expect(err).To(MatchError(request.ErrUnknownProfile))
		})

		It("refuses a profile the series family does not hold", func() {
			storeMk.GetRequest(mock.Anything, uint32(6)).
				Return(seriesReq, nil).
				Once()

			_, err := svc.Approve(ctx, 6, 9, "ghost")
			Expect(err).To(MatchError(request.ErrUnknownProfile))
		})
	})

	Describe("Create against a real store", func() {
		It("lets only one of two concurrent creates through", func() {
			client, err := db.Open(ctx, ":memory:")
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(func() { Expect(client.Close()).To(Succeed()) })
			store := db.New(client)
			u, err := store.CreateUser(ctx, db.CreateUserParams{
				Email:      "u@x.io",
				Role:       role.Seed(user.RoleMember),
				AuthMethod: user.AuthMethodLocal,
			})
			Expect(err).NotTo(HaveOccurred())

			movies := reqmocks.NewMockMovieAdder(GinkgoT())
			movies.EXPECT().GetByTMDBID(mock.Anything, uint32(5)).
				Return(nil, errors.New("not found")).Twice()
			gate := &sync.WaitGroup{}
			gate.Add(2)
			svc := request.NewService(
				barrierStore{Store: store, gate: gate},
				movies,
				reqmocks.NewMockShowAdder(GinkgoT()),
				reqmocks.NewMockArtistAdder(GinkgoT()),
				reqmocks.NewMockAlbumMonitor(GinkgoT()),
				reqmocks.NewMockBookAdder(GinkgoT()),
				metadatamocks.NewMockMusicProvider(GinkgoT()),
			)

			errs := make([]error, 2)
			var wg sync.WaitGroup
			for i := range errs {
				wg.Go(func() {
					_, errs[i] = svc.Create(
						ctx,
						request.CreateParams{
							MediaType:   "movie",
							MediaID:     5,
							Title:       "Flick",
							RequesterID: u.ID,
						},
					)
				})
			}
			wg.Wait()

			Expect(errs).To(ConsistOf(BeNil(), MatchError(request.ErrDuplicate)))
			rows, total, err := store.ListRequests(ctx, db.ListRequestsParams{})
			Expect(err).NotTo(HaveOccurred())
			Expect(total).To(Equal(1))
			Expect(rows).To(HaveLen(1))
		})
	})

	Describe("Approve", func() {
		It("adds the movie then marks the request approved", func() {
			storeMk.GetRequest(mock.Anything, uint32(1)).
				Return(&ent.Request{Status: entrequest.StatusPending, ID: 1, MediaType: "movie", MediaID: 5}, nil).
				Twice()
			movieMk.Add(mock.Anything, uint32(5), "hd").
				Return(&ent.Movie{ID: 3}, "", nil).Once()
			storeMk.ApproveRequest(mock.Anything, uint32(1), uint32(9)).
				Return(nil).Once()

			r, err := svc.Approve(ctx, 1, 9, "hd")
			Expect(err).NotTo(HaveOccurred())
			Expect(r.ID).To(Equal(uint32(1)))
		})

		It("adds the show for tvshow requests", func() {
			storeMk.GetRequest(mock.Anything, uint32(2)).
				Return(&ent.Request{Status: entrequest.StatusPending, ID: 2, MediaType: "tvshow", MediaID: 8}, nil).
				Twice()
			showMk.Add(mock.Anything, uint32(8), "", "").
				Return(&ent.TVShow{ID: 4}, nil).Once()
			storeMk.ApproveRequest(mock.Anything, uint32(2), uint32(9)).
				Return(nil).Once()

			_, err := svc.Approve(ctx, 2, 9, "")
			Expect(err).NotTo(HaveOccurred())
		})

		It("does not approve when the add fails", func() {
			storeMk.GetRequest(mock.Anything, uint32(1)).
				Return(&ent.Request{Status: entrequest.StatusPending, ID: 1, MediaType: "movie", MediaID: 5}, nil).
				Once()
			movieMk.Add(mock.Anything, uint32(5), "").
				Return(nil, "", errors.New("tmdb down")).Once()
			movieMk.GetByTMDBID(mock.Anything, uint32(5)).
				Return(nil, &ent.NotFoundError{}).Once()

			_, err := svc.Approve(ctx, 1, 9, "")
			Expect(err).To(HaveOccurred())
		})

		// Someone added the title by hand since it was requested: the add
		// refuses a duplicate, which is no reason to fail the approval.
		It("approves a movie that is already in the library", func() {
			storeMk.GetRequest(mock.Anything, uint32(1)).
				Return(&ent.Request{
					ID: 1, MediaType: "movie", MediaID: 5,
					Status: entrequest.StatusPending,
				}, nil).Twice()
			movieMk.Add(mock.Anything, uint32(5), "").
				Return(nil, "", errors.New("movie already exists: tmdb_id 5")).Once()
			movieMk.GetByTMDBID(mock.Anything, uint32(5)).
				Return(&ent.Movie{ID: 3, Status: "wanted"}, nil).Once()
			storeMk.ApproveRequest(mock.Anything, uint32(1), uint32(9)).
				Return(nil).Once()

			_, err := svc.Approve(ctx, 1, 9, "")
			Expect(err).NotTo(HaveOccurred())
		})

		It("approves a series that is already in the library", func() {
			storeMk.GetRequest(mock.Anything, uint32(2)).
				Return(&ent.Request{
					ID: 2, MediaType: "tvshow", MediaID: 8,
					Status: entrequest.StatusPending,
				}, nil).Twice()
			showMk.Add(mock.Anything, uint32(8), "", "").
				Return(nil, &ent.ConstraintError{}).Once()
			storeMk.ApproveRequest(mock.Anything, uint32(2), uint32(9)).
				Return(nil).Once()

			_, err := svc.Approve(ctx, 2, 9, "")
			Expect(err).NotTo(HaveOccurred())
		})

		It("refuses a profile outside the video family before adding", func() {
			storeMk.GetRequest(mock.Anything, uint32(1)).
				Return(&ent.Request{Status: entrequest.StatusPending, ID: 1, MediaType: "movie", MediaID: 5}, nil).
				Once()

			_, err := svc.Approve(ctx, 1, 9, "Lossless")
			Expect(err).To(MatchError(request.ErrUnknownProfile))
		})

		It(
			"maps NotFound to request.ErrRequestNotFound without calling TMDB",
			func() {
				storeMk.GetRequest(mock.Anything, uint32(99)).
					Return(nil, &ent.NotFoundError{}).Once()

				_, err := svc.Approve(ctx, 99, 9, "")
				Expect(err).To(MatchError(request.ErrRequestNotFound))
				Expect(err).To(MatchError(ContainSubstring("request 99")))
			},
		)
	})

	Describe("Deny", func() {
		It("sets denied with a reason", func() {
			storeMk.GetRequest(mock.Anything, uint32(1)).
				Return(&ent.Request{ID: 1, Status: entrequest.StatusPending}, nil).
				Twice()
			storeMk.DenyRequest(mock.Anything, uint32(1), uint32(9), "low quality").
				Return(nil).Once()

			_, err := svc.Deny(ctx, 1, 9, "low quality")
			Expect(err).NotTo(HaveOccurred())
		})

		It("maps NotFound to request.ErrRequestNotFound", func() {
			storeMk.GetRequest(mock.Anything, uint32(99)).
				Return(nil, &ent.NotFoundError{}).Once()

			_, err := svc.Deny(ctx, 99, 9, "reason")
			Expect(err).To(MatchError(request.ErrRequestNotFound))
			Expect(err).To(MatchError(ContainSubstring("request 99")))
		})
	})

	Describe("Reopen", func() {
		It("reopens a denied request", func() {
			storeMk.GetRequest(mock.Anything, uint32(1)).
				Return(&ent.Request{ID: 1, Status: entrequest.StatusDenied}, nil).
				Twice()
			storeMk.ReopenRequest(mock.Anything, uint32(1)).
				Return(nil).Once()

			_, err := svc.Reopen(ctx, 1)
			Expect(err).NotTo(HaveOccurred())
		})

		It("maps NotFound to request.ErrRequestNotFound", func() {
			storeMk.GetRequest(mock.Anything, uint32(99)).
				Return(nil, &ent.NotFoundError{}).Once()

			_, err := svc.Reopen(ctx, 99)
			Expect(err).To(MatchError(request.ErrRequestNotFound))
			Expect(err).To(MatchError(ContainSubstring("request 99")))
		})

		// One open request per title: a second one filed since the denial
		// makes the reopen collide with it.
		It("refuses while another request for the title is open", func() {
			storeMk.GetRequest(mock.Anything, uint32(1)).
				Return(&ent.Request{ID: 1, Status: entrequest.StatusDenied}, nil).
				Once()
			storeMk.ReopenRequest(mock.Anything, uint32(1)).
				Return(&ent.ConstraintError{}).Once()

			_, err := svc.Reopen(ctx, 1)
			Expect(err).To(MatchError(request.ErrWrongState))
		})
	})

	// Nothing is added, written or asked of a provider for any of these.
	DescribeTable("a transition the request's status does not allow",
		func(status entrequest.Status, act func() error) {
			storeMk.GetRequest(mock.Anything, uint32(1)).
				Return(&ent.Request{ID: 1, MediaType: "movie", Status: status}, nil).
				Once()

			Expect(act()).To(MatchError(request.ErrWrongState))
		},
		Entry("approving an approved request, the double click",
			entrequest.StatusApproved, func() error {
				_, err := svc.Approve(ctx, 1, 9, "")
				return err
			}),
		Entry("denying a request that is already available",
			entrequest.StatusAvailable, func() error {
				_, err := svc.Deny(ctx, 1, 9, "changed my mind")
				return err
			}),
		Entry("reopening an approved request",
			entrequest.StatusApproved, func() error {
				_, err := svc.Reopen(ctx, 1)
				return err
			}),
	)

	Describe("List", func() {
		It("passes params through to the store", func() {
			storeMk.ListRequests(mock.Anything, mock.MatchedBy(func(p db.ListRequestsParams) bool {
				return p.RequesterID == 9
			})).
				Return([]*ent.Request{{ID: 1}}, 1, nil).
				Once()

			rows, total, err := svc.List(ctx, db.ListRequestsParams{RequesterID: 9})
			Expect(err).NotTo(HaveOccurred())
			Expect(total).To(Equal(1))
			Expect(rows).To(HaveLen(1))
		})
	})
})
