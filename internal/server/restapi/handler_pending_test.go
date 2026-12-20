package restapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/mock"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/internal/download"
	"github.com/datahearth/streamline/internal/media/book"
	"github.com/datahearth/streamline/internal/media/music"
	"github.com/datahearth/streamline/internal/metadata"
	"github.com/datahearth/streamline/internal/testutil/configtest"
	"github.com/datahearth/streamline/internal/testutil/mediafiletest"
)

var _ = Describe("Handler: Pending", Label("unit", "server", "activity"), func() {
	var app *apiKeyApp

	BeforeEach(func() { app = newAPIKeyApp() })

	Describe("ListPending", func() {
		It("refuses a limit past the documented ceiling", func() {
			resp := app.do(app.req(
				http.MethodGet,
				"/api/v1/activity/pending?limit=101",
				app.adminKey,
				nil,
			))
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusBadRequest))
		})

		It("returns pending items with mapped media", func() {
			app.store.EXPECT().
				ListPendingDownloadRecords(mock.Anything, uint32(50), uint32(0)).
				Return([]*ent.DownloadRecord{
					{
						ID: 1, Title: "The Batman 2022 720p", Quality: "720p",
						FailureReason: `resolution "720p" below minimum "1080p"`,
						Edges: ent.DownloadRecordEdges{
							Movie: &ent.Movie{
								ID: 3, Title: "The Batman", Year: 2022,
							}, // no media files -> has_file false
						},
					},
					{
						ID: 2, Title: "The Batman 2022 2160p", Quality: "2160p",
						FailureReason: "already have a file",
						Edges: ent.DownloadRecordEdges{
							Movie: &ent.Movie{
								ID: 3, Title: "The Batman", Year: 2022,
								Edges: ent.MovieEdges{
									MediaFiles: []*ent.MediaFile{{ID: 9}},
								},
							}, // has a media file -> has_file true
						},
					},
				}, uint32(2), nil).Once()

			resp := app.do(app.req(
				http.MethodGet, "/api/v1/activity/pending", app.adminKey, nil,
			))
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusOK))

			var body PendingList
			Expect(json.NewDecoder(resp.Body).Decode(&body)).To(Succeed())
			Expect(body.Items).To(HaveLen(2))
			Expect(body.Items[0].Id).To(Equal(uint32(1)))
			Expect(body.Items[0].Reason).To(ContainSubstring("below minimum"))
			Expect(body.Items[0].HasFile).To(BeFalse())
			Expect(body.Items[0].Media).NotTo(BeNil())
			Expect(body.Items[0].Media.Type).To(Equal(PendingMediaTypeMovie))
			Expect(body.Items[0].Media.Title).To(Equal("The Batman"))
			Expect(body.Items[1].HasFile).To(BeTrue())
		})
	})

	Describe("IdentifyPending", func() {
		// A pack for a show the library has never heard of: the shape the
		// adoption pass files as a proposal rather than dropping.
		unidentified := func() *ent.DownloadRecord {
			return &ent.DownloadRecord{
				ID:    1,
				Title: "Good.Omens.S03.MULTi.VF2.1080p.WEB.H264-FW",
			}
		}
		goodOmens := func() *ent.TVShow {
			ep := &ent.Episode{ID: 501, Number: 1}
			return &ent.TVShow{
				ID: 40, Title: "Good Omens", TvdbID: 359569,
				Edges: ent.TVShowEdges{Seasons: []*ent.Season{{
					Number: 3,
					Edges:  ent.SeasonEdges{Episodes: []*ent.Episode{ep}},
				}}},
			}
		}
		identify := func(body string) *http.Response {
			GinkgoHelper()
			req := app.req(
				http.MethodPost, "/api/v1/activity/pending/1/identify",
				app.adminKey, strings.NewReader(body),
			)
			req.Header.Set("Content-Type", "application/json")
			return app.do(req)
		}

		It("adds the series then links the proposal to it", func() {
			app.store.EXPECT().
				FindPendingDownloadRecordByID(mock.Anything, uint32(1)).
				Return(unidentified(), nil).Once()
			app.store.EXPECT().
				FindTVShowByTVDBID(mock.Anything, uint32(359569)).
				Return(nil, nil).Once()
			app.tvshows.EXPECT().
				Add(mock.Anything, uint32(359569), "", "").
				Return(&ent.TVShow{ID: 40}, nil).Once()
			app.tvshows.EXPECT().
				Get(mock.Anything, uint32(40)).Return(goodOmens(), nil).Once()
			app.store.EXPECT().
				IdentifyDownloadRecord(
					mock.Anything, uint32(1), uint32(0), uint32(501),
					mock.Anything, mock.Anything, mock.AnythingOfType("string"),
				).Return(nil).Once()

			resp := identify(`{"kind":"series","provider_id":359569}`)
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusNoContent))
		})

		// The show is already tracked — adding it again would collide on the
		// unique tvdb_id, so the existing row is reused.
		It("reuses a series already in the library", func() {
			app.store.EXPECT().
				FindPendingDownloadRecordByID(mock.Anything, uint32(1)).
				Return(unidentified(), nil).Once()
			app.store.EXPECT().
				FindTVShowByTVDBID(mock.Anything, uint32(359569)).
				Return(&ent.TVShow{ID: 40}, nil).Once()
			app.tvshows.EXPECT().
				Get(mock.Anything, uint32(40)).Return(goodOmens(), nil).Once()
			app.store.EXPECT().
				IdentifyDownloadRecord(
					mock.Anything, uint32(1), uint32(0), uint32(501),
					mock.Anything, mock.Anything, mock.AnythingOfType("string"),
				).Return(nil).Once()

			resp := identify(`{"kind":"series","provider_id":359569}`)
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusNoContent))
		})

		It("adds the movie then links the proposal to it", func() {
			app.store.EXPECT().
				FindPendingDownloadRecordByID(mock.Anything, uint32(1)).
				Return(&ent.DownloadRecord{
					ID: 1, Title: "The.Batman.2022.1080p.WEB-GRP",
				}, nil).Once()
			// GetByTMDBID reports "not in the library" as a nil row with a nil
			// error, exactly like FindTVShowByTVDBID. Mocking it as an ent
			// NotFound is what let a nil deref through a green suite once.
			app.movies.EXPECT().
				GetByTMDBID(mock.Anything, uint32(414906)).
				Return(nil, nil).Once()
			app.movies.EXPECT().
				Add(mock.Anything, uint32(414906), "").
				Return(&ent.Movie{ID: 3}, "", nil).Once()
			// A movie proposal links no episodes: IdentifyDownloadRecord
			// replaces the set, so one left over from a previous series
			// identify cannot outlive its episodes.
			app.store.EXPECT().
				IdentifyDownloadRecord(
					mock.Anything, uint32(1), uint32(3), uint32(0),
					[]uint32(nil), downloadrecord.Scope(""),
					mock.AnythingOfType("string"),
				).Return(nil).Once()

			resp := identify(`{"kind":"movie","provider_id":414906}`)
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusNoContent))
		})

		It("adds the book under the slot the release names", func() {
			app.store.EXPECT().
				FindPendingDownloadRecordByID(mock.Anything, uint32(1)).
				Return(&ent.DownloadRecord{
					ID: 1, Title: "George Orwell - 1984.epub",
				}, nil).Once()
			app.store.EXPECT().
				FindBookByHardcoverID(mock.Anything, uint32(1984)).
				Return(nil, nil).Once()
			app.books.EXPECT().
				AddBook(mock.Anything, book.AddBookParams{
					HardcoverID: 1984, Monitor: book.MonitorEbook,
				}).
				Return(&ent.Book{ID: 7}, nil).Once()
			app.store.EXPECT().
				IdentifyBookDownloadRecord(
					mock.Anything, uint32(1), uint32(7),
					downloadrecord.BookKindEbook, mock.AnythingOfType("string"),
				).Return(nil).Once()

			resp := identify(`{"kind":"book","provider_id":1984}`)
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusNoContent))
		})

		It(
			"files an audiobook release under the held book's audiobook slot",
			func() {
				app.store.EXPECT().
					FindPendingDownloadRecordByID(mock.Anything, uint32(1)).
					Return(&ent.DownloadRecord{
						ID: 1, Title: "George Orwell - 1984 (Unabridged) M4B",
					}, nil).Once()
				app.store.EXPECT().
					FindBookByHardcoverID(mock.Anything, uint32(1984)).
					Return(&ent.Book{ID: 7}, nil).Once()
				app.store.EXPECT().
					IdentifyBookDownloadRecord(
						mock.Anything, uint32(1), uint32(7),
						downloadrecord.BookKindAudiobook, mock.AnythingOfType("string"),
					).
					Return(nil).Once()

				resp := identify(`{"kind":"book","provider_id":1984}`)
				defer resp.Body.Close()
				Expect(resp.StatusCode).To(Equal(http.StatusNoContent))
			},
		)

		It(
			"adds the album's artist under the manual policy then links the album",
			func() {
				app.store.EXPECT().
					FindPendingDownloadRecordByID(mock.Anything, uint32(1)).
					Return(&ent.DownloadRecord{
						ID: 1, Title: "Artist - Album (2020) FLAC",
					}, nil).Once()
				app.store.EXPECT().
					FindAlbumByMBID(mock.Anything, "rg-1").
					Return(nil, nil).Once()
				app.metadataMusic.EXPECT().
					GetReleaseGroup(mock.Anything, "rg-1").
					Return(&metadata.ReleaseGroupDetails{ArtistMBID: "ar-1"}, nil).
					Once()
				app.store.EXPECT().
					FindArtistByMBID(mock.Anything, "ar-1").
					Return(nil, nil).Once()
				app.music.EXPECT().
					Add(mock.Anything, music.AddParams{MBID: "ar-1", Monitor: "manual"}).
					Return(&ent.Artist{ID: 5}, nil).Once()
				app.store.EXPECT().
					FindAlbumByMBID(mock.Anything, "rg-1").
					Return(&ent.Album{ID: 9}, nil).Once()
				app.store.EXPECT().
					IdentifyAlbumDownloadRecord(
						mock.Anything, uint32(1), uint32(9), mock.AnythingOfType("string"),
					).
					Return(nil).Once()

				resp := identify(`{"kind":"album","mbid":"rg-1"}`)
				defer resp.Body.Close()
				Expect(resp.StatusCode).To(Equal(http.StatusNoContent))
			},
		)

		It("422s an album without an mbid", func() {
			app.store.EXPECT().
				FindPendingDownloadRecordByID(mock.Anything, uint32(1)).
				Return(unidentified(), nil).Once()

			resp := identify(`{"kind":"album","provider_id":3}`)
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusUnprocessableEntity))
		})

		It("409s when the proposal already carries media", func() {
			app.store.EXPECT().
				FindPendingDownloadRecordByID(mock.Anything, uint32(1)).
				Return(&ent.DownloadRecord{
					ID: 1,
					Edges: ent.DownloadRecordEdges{
						Movie: &ent.Movie{ID: 3},
					},
				}, nil).Once()

			resp := identify(`{"kind":"movie","provider_id":414906}`)
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusConflict))
		})

		// The operator picked a real show, but it has no season 3 — naming the
		// wrong title is the likely cause, so say which season was looked for
		// rather than linking the pack somewhere arbitrary.
		It("422s when the chosen series has no matching episode", func() {
			app.store.EXPECT().
				FindPendingDownloadRecordByID(mock.Anything, uint32(1)).
				Return(unidentified(), nil).Once()
			app.store.EXPECT().
				FindTVShowByTVDBID(mock.Anything, uint32(359569)).
				Return(&ent.TVShow{ID: 40}, nil).Once()
			app.tvshows.EXPECT().
				Get(mock.Anything, uint32(40)).
				Return(&ent.TVShow{ID: 40, Title: "Good Omens"}, nil).Once()

			resp := identify(`{"kind":"series","provider_id":359569}`)
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusUnprocessableEntity))

			var body Error
			Expect(json.NewDecoder(resp.Body).Decode(&body)).To(Succeed())
			Expect(body.Message).To(ContainSubstring("season 3"))
		})

		It("links a special named by title to that special alone", func() {
			show := goodOmens()
			show.Title = "Quiet Hours"
			show.Edges.Seasons = append(show.Edges.Seasons, &ent.Season{
				Number: 0,
				Edges: ent.SeasonEdges{Episodes: []*ent.Episode{
					{ID: 601, Number: 1, Title: "Gag Reel"},
					{ID: 602, Number: 2, Title: "The Lost Scene"},
				}},
			})
			app.store.EXPECT().
				FindPendingDownloadRecordByID(mock.Anything, uint32(1)).
				Return(&ent.DownloadRecord{
					ID:    1,
					Title: "Quiet.Hours.S03.Special.The.Lost.Scene.1080p.WEB-FW",
				}, nil).Once()
			app.store.EXPECT().
				FindTVShowByTVDBID(mock.Anything, uint32(359569)).
				Return(&ent.TVShow{ID: 40}, nil).Once()
			app.tvshows.EXPECT().
				Get(mock.Anything, uint32(40)).Return(show, nil).Once()
			app.store.EXPECT().
				IdentifyDownloadRecord(
					mock.Anything, uint32(1), uint32(0), uint32(602),
					[]uint32{602}, downloadrecord.ScopeEpisode,
					mock.AnythingOfType("string"),
				).Return(nil).Once()

			resp := identify(`{"kind":"series","provider_id":359569}`)
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusNoContent))
		})

		It("422s naming the specials for a special the series cannot place", func() {
			show := goodOmens()
			show.Title = "Quiet Hours"
			app.store.EXPECT().
				FindPendingDownloadRecordByID(mock.Anything, uint32(1)).
				Return(&ent.DownloadRecord{
					ID:    1,
					Title: "Quiet.Hours.S05.Special.The.Lost.Scene.1080p.WEB-FW",
				}, nil).Once()
			app.store.EXPECT().
				FindTVShowByTVDBID(mock.Anything, uint32(359569)).
				Return(&ent.TVShow{ID: 40}, nil).Once()
			app.tvshows.EXPECT().
				Get(mock.Anything, uint32(40)).Return(show, nil).Once()

			resp := identify(`{"kind":"series","provider_id":359569}`)
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusUnprocessableEntity))

			var body Error
			Expect(json.NewDecoder(resp.Body).Decode(&body)).To(Succeed())
			Expect(body.Message).To(Equal(
				"Quiet Hours has no specials and no season 5 to file this release against",
			))
		})

		It("422s naming the specials alone for a special under S00", func() {
			show := goodOmens()
			show.Title = "Quiet Hours"
			app.store.EXPECT().
				FindPendingDownloadRecordByID(mock.Anything, uint32(1)).
				Return(&ent.DownloadRecord{
					ID:    1,
					Title: "Quiet.Hours.S00.Special.The.Lost.Scene.1080p.WEB-FW",
				}, nil).Once()
			app.store.EXPECT().
				FindTVShowByTVDBID(mock.Anything, uint32(359569)).
				Return(&ent.TVShow{ID: 40}, nil).Once()
			app.tvshows.EXPECT().
				Get(mock.Anything, uint32(40)).Return(show, nil).Once()

			resp := identify(`{"kind":"series","provider_id":359569}`)
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusUnprocessableEntity))

			var body Error
			Expect(json.NewDecoder(resp.Body).Decode(&body)).To(Succeed())
			Expect(body.Message).To(Equal(
				"Quiet Hours has no specials to file this release against",
			))
		})

		It("403s for a non-admin", func() {
			app.addMember("m@test.com")
			req := app.req(
				http.MethodPost, "/api/v1/activity/pending/1/identify",
				app.memberKey, strings.NewReader(
					`{"kind":"movie","provider_id":1}`,
				),
			)
			req.Header.Set("Content-Type", "application/json")
			resp := app.do(req)
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusForbidden))
		})
	})

	Describe("PreviewPending", func() {
		BeforeEach(func() {
			configtest.Setup(map[string]any{
				"quality_profiles": []any{
					map[string]any{
						"name": "HD", "min_resolution": "720p",
						"preferred_resolution": "2160p", "upgrade_allowed": true,
						"formats": []any{
							map[string]any{"name": "resolution-1080p", "score": 100},
							map[string]any{"name": "resolution-720p", "score": 50},
						},
					},
				},
				"movie_quality_default_profile":  "HD",
				"series_quality_default_profile": "HD",
			})
		})

		// One season the library half-holds: E01 on disk at 720p, E02 missing.
		// The record anchors on E02 but the torrent carries both, plus an extra
		// that matches nothing — every bucket the row renders.
		show := func() *ent.TVShow {
			e1 := &ent.Episode{
				ID: 101, Number: 1, Title: "Pilot",
				Edges: ent.EpisodeEdges{MediaFiles: []*ent.MediaFile{
					mediafiletest.StoredParse(&ent.MediaFile{
						ID: 7, Path: "/lib/The.Bear.S01E01.720p.WEB.mkv",
						Size: 700 << 20,
					}, "The.Bear.S01E01.720p.WEB.mkv"),
				}},
			}
			e2 := &ent.Episode{ID: 102, Number: 2, Title: "Second"}
			se := &ent.Season{
				Number: 1,
				Edges:  ent.SeasonEdges{Episodes: []*ent.Episode{e1, e2}},
			}
			return &ent.TVShow{
				ID: 5, Title: "The Bear",
				Edges: ent.TVShowEdges{Seasons: []*ent.Season{se}},
			}
		}

		pendingPack := func() *ent.DownloadRecord {
			s := show()
			s.Edges.Seasons[0].Edges.TvShow = s
			ep := s.Edges.Seasons[0].Edges.Episodes[1]
			ep.Edges.Season = s.Edges.Seasons[0]
			return &ent.DownloadRecord{
				ID: 1, TorrentHash: "abc", DownloadClientName: "qbit",
				Edges: ent.DownloadRecordEdges{AnchorEpisode: ep},
			}
		}

		It("counts a file naming the proposal's special by title", func() {
			s := show()
			s.Title = "The Kettle"
			special := &ent.Episode{ID: 90, Number: 4, Title: "Behind the Line"}
			s.Edges.Seasons = append(s.Edges.Seasons, &ent.Season{
				Edges: ent.SeasonEdges{Episodes: []*ent.Episode{special}},
			})
			rec := pendingPack()
			rec.Edges.AnchorEpisode = &ent.Episode{ID: 90, Number: 4}
			rec.Edges.AnchorEpisode.Edges.Season = &ent.Season{
				Edges: ent.SeasonEdges{TvShow: s},
			}
			rec.Edges.Episodes = []*ent.Episode{{ID: 90}}
			app.store.EXPECT().
				FindPendingDownloadRecordByID(mock.Anything, uint32(1)).
				Return(rec, nil).Once()
			app.store.EXPECT().
				FindTVShowByID(mock.Anything, uint32(5)).
				Return(s, nil).Once()
			app.downloads.EXPECT().
				ListTorrentFiles(mock.Anything, "qbit", "abc").
				Return([]download.TorrentFile{
					{
						Path: "Kettle/The.Kettle.Behind.the.Line.1080p.mkv",
						Size: 900 << 20,
					},
				}, nil).Once()

			resp := app.do(app.req(
				http.MethodGet, "/api/v1/activity/pending/1/preview",
				app.adminKey, nil,
			))
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusOK))
			var body PendingPreview
			Expect(json.NewDecoder(resp.Body).Decode(&body)).To(Succeed())
			Expect(body.Unmatched).To(BeZero())
			Expect(body.Imports).To(HaveLen(1))
			Expect(body.Imports[0].Episode).To(BeEquivalentTo(4))
		})

		// A proposal for several specials goes by number, as its import will.
		It(
			"counts a pack of specials by number, whatever title a file carries",
			func() {
				s := show()
				s.Title = "The Kettle"
				specials := []*ent.Episode{
					{ID: 90, Number: 1, Title: "Christmas Special"},
					{ID: 97, Number: 7, Title: "Christmas Special 2012"},
					{ID: 99, Number: 9, Title: "New Year Special"},
				}
				s.Edges.Seasons = append(s.Edges.Seasons, &ent.Season{
					Edges: ent.SeasonEdges{Episodes: specials},
				})
				rec := pendingPack()
				rec.Edges.AnchorEpisode = &ent.Episode{ID: 90, Number: 1}
				rec.Edges.AnchorEpisode.Edges.Season = &ent.Season{
					Edges: ent.SeasonEdges{TvShow: s},
				}
				rec.Edges.Episodes = specials
				app.store.EXPECT().
					FindPendingDownloadRecordByID(mock.Anything, uint32(1)).
					Return(rec, nil).Once()
				app.store.EXPECT().
					FindTVShowByID(mock.Anything, uint32(5)).
					Return(s, nil).Once()
				app.downloads.EXPECT().
					ListTorrentFiles(mock.Anything, "qbit", "abc").
					Return([]download.TorrentFile{
						{
							Path: "Kettle/The.Kettle.S00E07.Christmas.Special.2012.1080p.mkv",
							Size: 900 << 20,
						},
						{
							Path: "Kettle/The.Kettle.S00E09.Christmas.Special.1080p.mkv",
							Size: 900 << 20,
						},
					}, nil).Once()

				resp := app.do(app.req(
					http.MethodGet, "/api/v1/activity/pending/1/preview",
					app.adminKey, nil,
				))
				defer resp.Body.Close()
				Expect(resp.StatusCode).To(Equal(http.StatusOK))
				var body PendingPreview
				Expect(json.NewDecoder(resp.Body).Decode(&body)).To(Succeed())
				Expect(body.Imports).To(HaveLen(2))
				Expect(body.Imports[0].Episode).To(BeEquivalentTo(7))
				Expect(body.Imports[1].Episode).To(BeEquivalentTo(9))
			},
		)

		It("lists an episode whose file is missing from disk as an import", func() {
			s := show()
			s.Edges.Seasons[0].Edges.Episodes[0].Edges.MediaFiles[0].MissingSince = new(
				time.Now(),
			)
			app.store.EXPECT().
				FindPendingDownloadRecordByID(mock.Anything, uint32(1)).
				Return(pendingPack(), nil).Once()
			app.store.EXPECT().
				FindTVShowByID(mock.Anything, uint32(5)).
				Return(s, nil).Once()
			app.downloads.EXPECT().
				ListTorrentFiles(mock.Anything, "qbit", "abc").
				Return([]download.TorrentFile{
					{Path: "Bear/The.Bear.S01E01.1080p.mkv", Size: 900 << 20},
				}, nil).Once()

			resp := app.do(app.req(
				http.MethodGet, "/api/v1/activity/pending/1/preview",
				app.adminKey, nil,
			))
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusOK))

			var body PendingPreview
			Expect(json.NewDecoder(resp.Body).Decode(&body)).To(Succeed())
			Expect(body.Imports).To(HaveLen(1))
			Expect(body.Imports[0].Episode).To(Equal(uint16(1)))
			Expect(body.Upgrades).To(BeEmpty())
			Expect(body.Keeps).To(BeEmpty())
		})

		It("buckets the torrent's files by what an import would do", func() {
			app.store.EXPECT().
				FindPendingDownloadRecordByID(mock.Anything, uint32(1)).
				Return(pendingPack(), nil).Once()
			app.store.EXPECT().
				FindTVShowByID(mock.Anything, uint32(5)).
				Return(show(), nil).Once()
			app.downloads.EXPECT().
				ListTorrentFiles(mock.Anything, "qbit", "abc").
				Return([]download.TorrentFile{
					{Path: "Bear/The.Bear.S01E01.1080p.mkv", Size: 900 << 20},
					{Path: "Bear/The.Bear.S01E02.1080p.mkv", Size: 900 << 20},
					{Path: "Bear/Behind.The.Scenes.1080p.mkv", Size: 900 << 20},
					{Path: "Bear/tiny.mkv", Size: 1 << 10},
					{Path: "Bear/notes.txt", Size: 900 << 20},
				}, nil).Once()

			resp := app.do(app.req(
				http.MethodGet, "/api/v1/activity/pending/1/preview",
				app.adminKey, nil,
			))
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusOK))

			var body PendingPreview
			Expect(json.NewDecoder(resp.Body).Decode(&body)).To(Succeed())
			Expect(body.Imports).To(HaveLen(1))
			Expect(body.Imports[0].Season).To(Equal(uint16(1)))
			Expect(body.Imports[0].Episode).To(Equal(uint16(2)))
			// 1080p beats the 720p on disk under the profile above.
			Expect(body.Upgrades).To(HaveLen(1))
			Expect(body.Upgrades[0].Episode).To(Equal(uint16(1)))
			Expect(body.Keeps).To(BeEmpty())
			Expect(body.Unmatched).To(Equal(1))
		})

		It("never echoes the download client's error to the caller", func() {
			app.store.EXPECT().
				FindPendingDownloadRecordByID(mock.Anything, uint32(1)).
				Return(pendingPack(), nil).Once()
			app.store.EXPECT().
				FindTVShowByID(mock.Anything, uint32(5)).
				Return(show(), nil).Once()
			app.downloads.EXPECT().
				ListTorrentFiles(mock.Anything, "qbit", "abc").
				Return(nil, errors.New(
					`Get "http://10.0.0.5:8081/api/v2/torrents/files": connection refused`,
				)).Once()

			resp := app.do(app.req(
				http.MethodGet, "/api/v1/activity/pending/1/preview",
				app.adminKey, nil,
			))
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusUnprocessableEntity))
			raw, err := io.ReadAll(resp.Body)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(raw)).NotTo(ContainSubstring("10.0.0.5"))
		})

		It("keeps an episode whose file the release does not beat", func() {
			s := show()
			// Same resolution as the incoming files: nothing to gain, so the
			// episode belongs in neither Import nor Upgrade.
			const at1080p = "The.Bear.S01E01.1080p.WEB.mkv"
			f := s.Edges.Seasons[0].Edges.Episodes[0].Edges.MediaFiles[0]
			f.Path = "/lib/" + at1080p
			mediafiletest.StoredParse(f, at1080p)
			app.store.EXPECT().
				FindPendingDownloadRecordByID(mock.Anything, uint32(1)).
				Return(pendingPack(), nil).Once()
			app.store.EXPECT().
				FindTVShowByID(mock.Anything, uint32(5)).Return(s, nil).Once()
			app.downloads.EXPECT().
				ListTorrentFiles(mock.Anything, "qbit", "abc").
				Return([]download.TorrentFile{
					{Path: "Bear/The.Bear.S01E01.1080p.mkv", Size: 900 << 20},
					{Path: "Bear/The.Bear.S01E02.1080p.mkv", Size: 900 << 20},
				}, nil).Once()

			resp := app.do(app.req(
				http.MethodGet, "/api/v1/activity/pending/1/preview",
				app.adminKey, nil,
			))
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusOK))

			var body PendingPreview
			Expect(json.NewDecoder(resp.Body).Decode(&body)).To(Succeed())
			Expect(body.Imports).To(HaveLen(1))
			Expect(body.Upgrades).To(BeEmpty())
			Expect(body.Keeps).To(HaveLen(1))
			Expect(body.Keeps[0].Episode).To(Equal(uint16(1)))
		})

		It("409s on a proposal with no episode", func() {
			app.store.EXPECT().
				FindPendingDownloadRecordByID(mock.Anything, uint32(2)).
				Return(&ent.DownloadRecord{
					ID:    2,
					Edges: ent.DownloadRecordEdges{Movie: &ent.Movie{ID: 3}},
				}, nil).Once()

			resp := app.do(app.req(
				http.MethodGet, "/api/v1/activity/pending/2/preview",
				app.adminKey, nil,
			))
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusConflict))
		})

		It("422s connection_failed when the client cannot be listed", func() {
			app.store.EXPECT().
				FindPendingDownloadRecordByID(mock.Anything, uint32(1)).
				Return(pendingPack(), nil).Once()
			app.store.EXPECT().
				FindTVShowByID(mock.Anything, uint32(5)).
				Return(show(), nil).Once()
			app.downloads.EXPECT().
				ListTorrentFiles(mock.Anything, "qbit", "abc").
				Return(nil, errors.New("dial tcp: connection refused")).Once()

			resp := app.do(app.req(
				http.MethodGet, "/api/v1/activity/pending/1/preview",
				app.adminKey, nil,
			))
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusUnprocessableEntity))

			var body UnprocessableEntity
			Expect(json.NewDecoder(resp.Body).Decode(&body)).To(Succeed())
			Expect(body.Code).To(HaveValue(Equal("connection_failed")))
		})
	})

	Describe("ImportPending", func() {
		It("flips the record to importing and returns 204", func() {
			app.store.EXPECT().
				FindPendingDownloadRecordByID(mock.Anything, uint32(1)).
				Return(&ent.DownloadRecord{
					ID:    1,
					Edges: ent.DownloadRecordEdges{Movie: &ent.Movie{ID: 3}},
				}, nil).Once()
			app.store.EXPECT().
				UpdateDownloadRecordStatus(mock.Anything, uint32(1),
					downloadrecord.StatusImporting).
				Return(nil).Once()

			resp := app.do(app.req(
				http.MethodPost, "/api/v1/activity/pending/1/import",
				app.adminKey, nil,
			))
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusNoContent))
		})

		It("404s when the record is absent", func() {
			app.store.EXPECT().
				FindPendingDownloadRecordByID(mock.Anything, uint32(9)).
				Return(nil, &ent.NotFoundError{}).Once()

			resp := app.do(app.req(
				http.MethodPost, "/api/v1/activity/pending/9/import",
				app.adminKey, nil,
			))
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusNotFound))
		})

		It("403s for a non-admin", func() {
			app.addMember("m@test.com")
			resp := app.do(app.req(
				http.MethodPost, "/api/v1/activity/pending/1/import",
				app.memberKey, nil,
			))
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusForbidden))
		})
	})

	Describe("IgnorePending", func() {
		It("dismisses and removes the torrent when asked", func() {
			app.store.EXPECT().
				FindPendingDownloadRecordByID(mock.Anything, uint32(1)).
				Return(&ent.DownloadRecord{
					ID: 1, TorrentHash: "H", DownloadClientName: "qb",
				}, nil).Once()
			app.store.EXPECT().
				UpdateDownloadRecordStatus(mock.Anything, uint32(1),
					downloadrecord.StatusDismissed).
				Return(nil).Once()
			app.downloads.EXPECT().
				RemoveTorrent(mock.Anything, "qb", "H", false).Return(nil).Once()

			req := app.req(
				http.MethodPost, "/api/v1/activity/pending/1/ignore",
				app.adminKey, strings.NewReader(`{"remove_torrent":true}`),
			)
			req.Header.Set("Content-Type", "application/json")
			resp := app.do(req)
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusNoContent))
		})
	})

	// Forget is the counterpart to Ignore, and the difference is the whole
	// point: dismissing keeps the row, and the adoption sweep skips any hash it
	// already holds a record for, so the torrent never comes back. Deleting the
	// row is what lets the next sweep look at it again.
	Describe("ForgetPending", func() {
		It("deletes the record and asks nothing of the download client", func() {
			app.store.EXPECT().
				DeletePendingDownloadRecord(mock.Anything, uint32(1)).
				Return(true, nil).Once()

			resp := app.do(app.req(
				http.MethodDelete, "/api/v1/activity/pending/1",
				app.adminKey, nil,
			))
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusNoContent))
		})

		It("404s when no pending record matched", func() {
			app.store.EXPECT().
				DeletePendingDownloadRecord(mock.Anything, uint32(9)).
				Return(false, nil).Once()

			resp := app.do(app.req(
				http.MethodDelete, "/api/v1/activity/pending/9",
				app.adminKey, nil,
			))
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusNotFound))
		})
	})

	Describe("ReplacePending", func() {
		// Nothing is deleted here. A handler clearing the file itself would do
		// it before anything had been probed — so a held import would have
		// already destroyed the only copy on disk. Raising replace_mode hands
		// the swap to the importer, which verifies first and, on a pack,
		// decides it per episode.
		It("raises the record to upgrades and flips to importing", func() {
			app.store.EXPECT().
				FindPendingDownloadRecordByID(mock.Anything, uint32(1)).
				Return(&ent.DownloadRecord{
					ID: 1, TorrentHash: "NEW",
					Edges: ent.DownloadRecordEdges{Movie: &ent.Movie{ID: 3}},
				}, nil).Once()
			app.store.EXPECT().
				SetDownloadRecordReplaceMode(mock.Anything, uint32(1),
					downloadrecord.ReplaceModeUpgrades).
				Return(nil).Once()
			app.store.EXPECT().
				UpdateDownloadRecordStatus(mock.Anything, uint32(1),
					downloadrecord.StatusImporting).
				Return(nil).Once()

			req := app.req(
				http.MethodPost, "/api/v1/activity/pending/1/replace",
				app.adminKey, strings.NewReader(`{"remove_old_torrent":false}`),
			)
			req.Header.Set("Content-Type", "application/json")
			resp := app.do(req)
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusNoContent))
		})
	})
})
