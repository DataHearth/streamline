package download

import (
	"context"
	"errors"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/mock"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/ent/tvshow"
	"github.com/datahearth/streamline/internal/config"
	dbmocks "github.com/datahearth/streamline/internal/db/mocks"
	"github.com/datahearth/streamline/internal/testutil/configtest"
)

// fakePassClient is a spy Client for RunSelectionPass specs, covering the
// calls Flow A's fakes don't need: GetTorrent, RemoveTorrent and
// ResumeTorrent — a hand-rolled fake instead of download/mocks for the same
// import-cycle reason as stubClient.
type fakePassClient struct {
	stubClient

	torrent       *Torrent
	getTorrentErr error

	listFilesResult []TorrentFile
	listFilesErr    error

	setWantedCalls int
	setWantedHash  string
	setWantedFiles []int
	setWantedErr   error

	resumeCalls int
	resumeHash  string

	removeCalls  int
	removeHash   string
	removeDelete bool
	removeErr    error
}

func (f *fakePassClient) GetTorrent(
	_ context.Context, _ string,
) (*Torrent, error) {
	return f.torrent, f.getTorrentErr
}

func (f *fakePassClient) ListFiles(
	_ context.Context, _ string,
) ([]TorrentFile, error) {
	return f.listFilesResult, f.listFilesErr
}

func (f *fakePassClient) SetWantedFiles(
	_ context.Context, hash string, wanted []int,
) error {
	f.setWantedCalls++
	f.setWantedHash = hash
	f.setWantedFiles = wanted
	return f.setWantedErr
}

func (f *fakePassClient) ResumeTorrent(_ context.Context, hash string) error {
	f.resumeCalls++
	f.resumeHash = hash
	return nil
}

func (f *fakePassClient) RemoveTorrent(
	_ context.Context, hash string, deleteFiles bool,
) error {
	f.removeCalls++
	f.removeHash = hash
	f.removeDelete = deleteFiles
	return f.removeErr
}

// passShow builds a two-episode show (S01E01 id=21, S01E02 id=22) with edges
// threaded all the way from the anchor episode back up to the show — the
// shape ListPendingSelectionRecords' WithEpisode(withEpisodeContext) eager
// load carries, so showForRecord never needs to fall back to
// TVShowForEpisode.
func passShow() *ent.Episode {
	e1 := &ent.Episode{ID: 21, Number: 1}
	e2 := &ent.Episode{ID: 22, Number: 2}
	season := &ent.Season{
		Number: 1,
		Edges:  ent.SeasonEdges{Episodes: []*ent.Episode{e1, e2}},
	}
	show := &ent.TVShow{
		ID:    1,
		Type:  tvshow.TypeStandard,
		Edges: ent.TVShowEdges{Seasons: []*ent.Season{season}},
	}
	season.Edges.TvShow = show
	return &ent.Episode{
		ID:     21,
		Number: 1,
		Edges:  ent.EpisodeEdges{Season: season},
	}
}

var _ = Describe("RunSelectionPass", Label("unit", "downloads"), func() {
	var (
		ctx    context.Context
		store  *dbmocks.MockStore
		client *fakePassClient
		mgr    *download
	)

	const hash = "abc123"

	BeforeEach(func() {
		ctx = context.Background()
		store = dbmocks.NewMockStore(GinkgoT())
		client = &fakePassClient{}
		mgr = New(store, client).(*download)
		configtest.Setup(map[string]any{
			"download_clients": []map[string]any{{
				"name": "embedded", "client_type": "builtin",
				"download_dir": "/downloads", "enabled": true,
			}},
		})
	})

	pendingRecord := func(anchor *ent.Episode, createdAt time.Time) *ent.DownloadRecord {
		return &ent.DownloadRecord{
			ID:                 42,
			TorrentHash:        hash,
			DownloadClientName: "embedded",
			Status:             downloadrecord.StatusDownloading,
			SelectionState:     downloadrecord.SelectionStatePending,
			CreateTime:         createdAt,
			Edges: ent.DownloadRecordEdges{
				AnchorEpisode: anchor,
				Episodes:      linked(21),
			},
		}
	}

	It("metadata not yet available: record untouched, torrent untouched", func() {
		anchor := passShow()
		store.EXPECT().
			ListPendingSelectionRecords(mock.Anything).
			Return([]*ent.DownloadRecord{pendingRecord(anchor, time.Now())}, nil).
			Once()
		client.listFilesResult = nil

		_, err := mgr.RunSelectionPass(ctx)

		Expect(err).NotTo(HaveOccurred())
		Expect(client.resumeCalls).To(Equal(0))
		Expect(client.removeCalls).To(Equal(0))
		Expect(client.setWantedCalls).To(Equal(0))
		// SetDownloadRecordSelection carries no expectation above: calling it
		// would panic the mock.
	})

	It("grace expired: skipped and resumed, torrent kept", func() {
		anchor := passShow()
		rec := pendingRecord(anchor, time.Now().Add(-11*time.Minute))
		store.EXPECT().
			ListPendingSelectionRecords(mock.Anything).
			Return([]*ent.DownloadRecord{rec}, nil).Once()
		client.listFilesResult = nil
		store.EXPECT().
			SetDownloadRecordSelection(
				mock.Anything, uint32(42), downloadrecord.SelectionStateSkipped,
				[]int(nil), int64(0),
			).
			Return(nil).Once()

		_, err := mgr.RunSelectionPass(ctx)

		Expect(err).NotTo(HaveOccurred())
		Expect(client.resumeCalls).To(Equal(1))
		Expect(client.resumeHash).To(Equal(hash))
		Expect(client.removeCalls).To(Equal(0))
	})

	It(
		"ListFiles ErrNotSupported: unsupported and resumed immediately, "+
			"no grace wait",
		func() {
			anchor := passShow()
			rec := pendingRecord(anchor, time.Now())
			store.EXPECT().
				ListPendingSelectionRecords(mock.Anything).
				Return([]*ent.DownloadRecord{rec}, nil).Once()
			client.listFilesErr = ErrNotSupported
			store.EXPECT().
				SetDownloadRecordSelection(
					mock.Anything, uint32(42),
					downloadrecord.SelectionStateUnsupported, []int(nil), int64(0),
				).
				Return(nil).Once()

			_, err := mgr.RunSelectionPass(ctx)

			Expect(err).NotTo(HaveOccurred())
			Expect(client.resumeCalls).To(Equal(1))
			Expect(client.resumeHash).To(Equal(hash))
			Expect(client.setWantedCalls).To(Equal(0))
			Expect(client.removeCalls).To(Equal(0))
		},
	)

	It(
		"ListFiles erroring within grace: record untouched, retried next tick",
		func() {
			anchor := passShow()
			rec := pendingRecord(anchor, time.Now())
			store.EXPECT().
				ListPendingSelectionRecords(mock.Anything).
				Return([]*ent.DownloadRecord{rec}, nil).Once()
			client.listFilesErr = errors.New("connection refused")

			_, err := mgr.RunSelectionPass(ctx)

			// RunSelectionPass swallows the per-record error and continues;
			// this only proves no terminal state was written — the mock
			// would panic on an unexpected SetDownloadRecordSelection call.
			Expect(err).NotTo(HaveOccurred())
			Expect(client.resumeCalls).To(Equal(0))
			Expect(client.removeCalls).To(Equal(0))
		},
	)

	It(
		"ListFiles erroring past grace: gives up exactly like an empty "+
			"listing — skipped and resumed, no torrent removal",
		func() {
			anchor := passShow()
			rec := pendingRecord(anchor, time.Now().Add(-11*time.Minute))
			store.EXPECT().
				ListPendingSelectionRecords(mock.Anything).
				Return([]*ent.DownloadRecord{rec}, nil).Once()
			client.listFilesErr = errors.New("torrent not found: removed hash")
			store.EXPECT().
				SetDownloadRecordSelection(
					mock.Anything, uint32(42), downloadrecord.SelectionStateSkipped,
					[]int(nil), int64(0),
				).
				Return(nil).Once()

			_, err := mgr.RunSelectionPass(ctx)

			Expect(err).NotTo(HaveOccurred())
			Expect(client.resumeCalls).To(Equal(1))
			Expect(client.resumeHash).To(Equal(hash))
			Expect(client.removeCalls).To(Equal(0))
		},
	)

	It("a special named by title: its file selected, the magnet kept", func() {
		special := &ent.Episode{ID: 21, Number: 4, Title: "The Lost Night"}
		season := &ent.Season{
			Number: 0,
			Edges:  ent.SeasonEdges{Episodes: []*ent.Episode{special}},
		}
		season.Edges.TvShow = &ent.TVShow{
			ID: 1, Title: "Show", Type: tvshow.TypeStandard,
			Edges: ent.TVShowEdges{Seasons: []*ent.Season{season}},
		}
		special.Edges.Season = season
		rec := pendingRecord(special, time.Now())
		store.EXPECT().
			ListPendingSelectionRecords(mock.Anything).
			Return([]*ent.DownloadRecord{rec}, nil).Once()
		client.listFilesResult = []TorrentFile{
			{Index: 0, Path: "Show.The.Lost.Night.Trailer.mkv", Size: aboveFloor},
			{Index: 1, Path: "Show.The.Lost.Night.1080p.mkv", Size: aboveFloor},
		}
		store.EXPECT().
			SetDownloadRecordSelection(
				mock.Anything, uint32(42), downloadrecord.SelectionStateApplied,
				[]int{1}, aboveFloor,
			).
			Return(nil).Once()

		_, err := mgr.RunSelectionPass(ctx)

		Expect(err).NotTo(HaveOccurred())
		Expect(client.setWantedFiles).To(Equal([]int{1}))
		Expect(client.removeCalls).To(Equal(0))
	})

	It(
		"zero matches: selection flipped to skipped, record failed with "+
			"SxxExx labels, torrent removed with files, grab_failures bumped",
		func() {
			anchor := passShow()
			rec := pendingRecord(anchor, time.Now())
			// 21 and 22 are real rows on the show and nothing in the release
			// serves either, so the reason has labels to render; 999 has no
			// counterpart and falls back to its id.
			rec.Edges.Episodes = linked(21, 22, 999)
			store.EXPECT().
				ListPendingSelectionRecords(mock.Anything).
				Return([]*ent.DownloadRecord{rec}, nil).Once()
			client.listFilesResult = []TorrentFile{
				{Index: 0, Path: "Other.S05E99.mkv", Size: aboveFloor},
			}
			// selection_state must leave "pending" so the record drops out of
			// the next ListPendingSelectionRecords pass — otherwise a failed
			// record with a now-removed hash re-enters every tick.
			store.EXPECT().
				SetDownloadRecordSelection(
					mock.Anything, uint32(42), downloadrecord.SelectionStateSkipped,
					[]int(nil), int64(0),
				).
				Return(nil).Once()
			// A human reads this in the queue: episode row ids name nothing
			// they can act on.
			store.EXPECT().
				FailDownloadRecord(mock.Anything, uint32(42), mock.MatchedBy(
					func(reason string) bool {
						return strings.HasSuffix(reason, "S01E01, S01E02, 999")
					},
				)).
				Return(nil).Once()
			store.EXPECT().
				IncrementEpisodeGrabFailures(mock.Anything, uint32(21)).
				Return(nil).Once()

			_, err := mgr.RunSelectionPass(ctx)

			Expect(err).NotTo(HaveOccurred())
			Expect(client.removeCalls).To(Equal(1))
			Expect(client.removeHash).To(Equal(hash))
			Expect(client.removeDelete).To(BeTrue())
			Expect(client.resumeCalls).To(Equal(0))
			Expect(client.setWantedCalls).To(Equal(0))
		},
	)

	It(
		"zero matches: RemoveTorrent failing still leaves the record "+
			"terminal — the DB writes already landed",
		func() {
			anchor := passShow()
			rec := pendingRecord(anchor, time.Now())
			rec.Edges.Episodes = linked(999)
			store.EXPECT().
				ListPendingSelectionRecords(mock.Anything).
				Return([]*ent.DownloadRecord{rec}, nil).Once()
			client.listFilesResult = []TorrentFile{
				{Index: 0, Path: "Show.S01E01.mkv", Size: aboveFloor},
				{Index: 1, Path: "Show.S01E02.mkv", Size: aboveFloor},
			}
			client.removeErr = errors.New("client unreachable")
			store.EXPECT().
				SetDownloadRecordSelection(
					mock.Anything, uint32(42), downloadrecord.SelectionStateSkipped,
					[]int(nil), int64(0),
				).
				Return(nil).Once()
			store.EXPECT().
				FailDownloadRecord(mock.Anything, uint32(42), mock.Anything).
				Return(nil).Once()
			store.EXPECT().
				IncrementEpisodeGrabFailures(mock.Anything, uint32(21)).
				Return(nil).Once()

			_, err := mgr.RunSelectionPass(ctx)

			// RunSelectionPass swallows per-record errors (logs and
			// continues), so this only proves the DB calls above — the
			// mock would otherwise panic on an unexpected call — ran before
			// RemoveTorrent's failure was even reached.
			Expect(err).NotTo(HaveOccurred())
			Expect(client.removeCalls).To(Equal(1))
		},
	)

	It(
		"resolved: SetWantedFiles gets the keep-set, record applied, resumed",
		func() {
			anchor := passShow()
			rec := pendingRecord(anchor, time.Now())
			store.EXPECT().
				ListPendingSelectionRecords(mock.Anything).
				Return([]*ent.DownloadRecord{rec}, nil).Once()
			client.listFilesResult = []TorrentFile{
				{Index: 0, Path: "Show.S01E01.mkv", Size: aboveFloor},
				{Index: 1, Path: "Show.S01E02.mkv", Size: aboveFloor},
			}
			store.EXPECT().
				SetDownloadRecordSelection(
					mock.Anything, uint32(42), downloadrecord.SelectionStateApplied,
					[]int{0}, aboveFloor,
				).
				Return(nil).Once()

			_, err := mgr.RunSelectionPass(ctx)

			Expect(err).NotTo(HaveOccurred())
			Expect(client.setWantedCalls).To(Equal(1))
			Expect(client.setWantedHash).To(Equal(hash))
			Expect(client.setWantedFiles).To(Equal([]int{0}))
			Expect(client.resumeCalls).To(Equal(1))
			Expect(client.resumeHash).To(Equal(hash))
			Expect(client.removeCalls).To(Equal(0))
		},
	)

	It("ErrNotSupported: record flips unsupported, still resumed", func() {
		anchor := passShow()
		rec := pendingRecord(anchor, time.Now())
		store.EXPECT().
			ListPendingSelectionRecords(mock.Anything).
			Return([]*ent.DownloadRecord{rec}, nil).Once()
		client.listFilesResult = []TorrentFile{
			{Index: 0, Path: "Show.S01E01.mkv", Size: aboveFloor},
			{Index: 1, Path: "Show.S01E02.mkv", Size: aboveFloor},
		}
		client.setWantedErr = ErrNotSupported
		store.EXPECT().
			SetDownloadRecordSelection(
				mock.Anything, uint32(42),
				downloadrecord.SelectionStateUnsupported, []int(nil), int64(0),
			).
			Return(nil).Once()

		_, err := mgr.RunSelectionPass(ctx)

		Expect(err).NotTo(HaveOccurred())
		Expect(client.setWantedCalls).To(Equal(1))
		Expect(client.resumeCalls).To(Equal(1))
	})

	It(
		"a per-record failure is logged and does not stop the rest of the pass",
		func() {
			anchor1 := passShow()
			anchor2 := passShow()
			badRec := pendingRecord(anchor1, time.Now())
			badRec.ID = 1
			badRec.DownloadClientName = "missing-client"
			goodRec := pendingRecord(anchor2, time.Now())
			goodRec.ID = 2
			store.EXPECT().
				ListPendingSelectionRecords(mock.Anything).
				Return([]*ent.DownloadRecord{badRec, goodRec}, nil).Once()
			client.listFilesResult = []TorrentFile{
				{Index: 0, Path: "Show.S01E01.mkv", Size: aboveFloor},
				{Index: 1, Path: "Show.S01E02.mkv", Size: aboveFloor},
			}
			store.EXPECT().
				SetDownloadRecordSelection(
					mock.Anything, uint32(2), downloadrecord.SelectionStateApplied,
					[]int{0}, aboveFloor,
				).
				Return(nil).Once()

			_, err := mgr.RunSelectionPass(ctx)

			Expect(err).NotTo(HaveOccurred())
			Expect(client.setWantedCalls).To(Equal(1))
			Expect(client.setWantedHash).To(Equal(hash))
		},
	)

	Context("album and pack magnets", func() {
		torrentFiles := func(files []metaFile) []TorrentFile {
			out := make([]TorrentFile, len(files))
			for i, f := range files {
				out[i] = TorrentFile{Index: f.Index, Path: f.Path, Size: f.Size}
			}
			return out
		}

		musicRecord := func(edges ent.DownloadRecordEdges) *ent.DownloadRecord {
			return &ent.DownloadRecord{
				ID:                 42,
				TorrentHash:        hash,
				DownloadClientName: "embedded",
				Status:             downloadrecord.StatusDownloading,
				SelectionState:     downloadrecord.SelectionStatePending,
				ReplaceMode:        downloadrecord.ReplaceModeNone,
				CreateTime:         time.Now(),
				Edges:              edges,
			}
		}

		const packRoot = "Gojira/"

		packFiles := func() []TorrentFile {
			return []TorrentFile{
				{
					Index: 0,
					Path:  packRoot + "2016 - Magma/01 - The Star.flac",
					Size:  10,
				},
				{
					Index: 1,
					Path:  packRoot + "2021 - Fortitude/01 - Born for One Thing.flac",
					Size:  30,
				},
				{
					Index: 2,
					Path:  packRoot + "2021 - Fortitude/02 - Amazonia.flac",
					Size:  40,
				},
				{
					Index: 3,
					Path:  packRoot + "2021 - Fortitude/03 - Another World.flac",
					Size:  35,
				},
				{Index: 4, Path: packRoot + "Scans/front.jpg", Size: 1},
			}
		}

		It(
			"applies an album magnet's keep-set once the client lists its files",
			func() {
				rec := musicRecord(ent.DownloadRecordEdges{Album: &ent.Album{ID: 1}})
				store.EXPECT().
					ListPendingSelectionRecords(mock.Anything).
					Return([]*ent.DownloadRecord{rec}, nil).Once()
				store.EXPECT().
					FindAlbumByID(mock.Anything, uint32(1)).
					Return(fortitude(), nil).Once()
				client.listFilesResult = torrentFiles(fortitudeFiles())
				store.EXPECT().
					SetDownloadRecordSelection(
						mock.Anything, uint32(42), downloadrecord.SelectionStateApplied,
						[]int{1}, int64(40<<20),
					).
					Return(nil).Once()

				_, err := mgr.RunSelectionPass(ctx)

				Expect(err).NotTo(HaveOccurred())
				Expect(client.setWantedHash).To(Equal(hash))
				Expect(client.setWantedFiles).To(Equal([]int{1}))
				Expect(client.resumeCalls).To(Equal(1))
				Expect(client.removeCalls).To(Equal(0))
			},
		)

		It(
			"downloads an album magnet whole when the wanted track has no file by name",
			func() {
				rec := musicRecord(ent.DownloadRecordEdges{Album: &ent.Album{ID: 1}})
				store.EXPECT().
					ListPendingSelectionRecords(mock.Anything).
					Return([]*ent.DownloadRecord{rec}, nil).Once()
				store.EXPECT().
					FindAlbumByID(mock.Anything, uint32(1)).
					Return(fortitude(), nil).Once()
				files := fortitudeFiles()
				files[1].Path = folder + "Track Two.flac"
				client.listFilesResult = torrentFiles(files)
				store.EXPECT().
					SetDownloadRecordSelection(
						mock.Anything, uint32(42), downloadrecord.SelectionStateSkipped,
						[]int(nil), int64(0),
					).
					Return(nil).Once()

				_, err := mgr.RunSelectionPass(ctx)

				Expect(err).NotTo(HaveOccurred())
				Expect(client.setWantedCalls).To(Equal(0))
				Expect(client.resumeCalls).To(Equal(1))
				Expect(client.removeCalls).To(Equal(0))
			},
		)

		It("applies a pack magnet's keep-set over its linked albums", func() {
			rec := musicRecord(ent.DownloadRecordEdges{
				Artist: &ent.Artist{ID: 5},
				Albums: []*ent.Album{{ID: 1}},
			})
			store.EXPECT().
				ListPendingSelectionRecords(mock.Anything).
				Return([]*ent.DownloadRecord{rec}, nil).Once()
			store.EXPECT().
				FindAlbumByID(mock.Anything, uint32(1)).
				Return(fortitude(), nil).Once()
			client.listFilesResult = packFiles()
			store.EXPECT().
				SetDownloadRecordSelection(
					mock.Anything, uint32(42), downloadrecord.SelectionStateApplied,
					[]int{2}, int64(40),
				).
				Return(nil).Once()

			_, err := mgr.RunSelectionPass(ctx)

			Expect(err).NotTo(HaveOccurred())
			Expect(client.setWantedFiles).To(Equal([]int{2}))
			Expect(client.resumeCalls).To(Equal(1))
			Expect(client.removeCalls).To(Equal(0))
		})

		It("drops a pack magnet no folder of which names a linked album", func() {
			rec := musicRecord(ent.DownloadRecordEdges{
				Artist: &ent.Artist{ID: 5},
				Albums: []*ent.Album{{ID: 2}},
			})
			store.EXPECT().
				ListPendingSelectionRecords(mock.Anything).
				Return([]*ent.DownloadRecord{rec}, nil).Once()
			store.EXPECT().
				FindAlbumByID(mock.Anything, uint32(2)).
				Return(
					albumOf(2, "Mobile Infantry", 2000, trackOf(9, 1, 1, "X", true)),
					nil,
				).Once()
			client.listFilesResult = packFiles()
			store.EXPECT().
				SetDownloadRecordSelection(
					mock.Anything, uint32(42), downloadrecord.SelectionStateSkipped,
					[]int(nil), int64(0),
				).
				Return(nil).Once()
			store.EXPECT().
				FailDownloadRecord(
					mock.Anything, uint32(42),
					"no folder of this release matched the albums it was grabbed for",
				).
				Return(nil).Once()

			_, err := mgr.RunSelectionPass(ctx)

			// No IncrementEpisodeGrabFailures or album strike expectation: the
			// mock panics on either.
			Expect(err).NotTo(HaveOccurred())
			Expect(client.removeCalls).To(Equal(1))
			Expect(client.removeHash).To(Equal(hash))
			Expect(client.removeDelete).To(BeTrue())
			Expect(client.setWantedCalls).To(Equal(0))
			Expect(client.resumeCalls).To(Equal(0))
		})
	})
})

var _ = Describe("SelectionGraceDuration", Label("unit", "downloads"), func() {
	It("parses a valid duration", func() {
		configtest.Setup(map[string]any{
			"download": map[string]any{"selection_grace": "20m"},
		})
		Expect(config.Get().Download.SelectionGraceDuration()).
			To(Equal(20 * time.Minute))
	})

	It("falls back to 10 minutes on an unparseable value", func() {
		configtest.Setup(map[string]any{
			"download": map[string]any{"selection_grace": "not-a-duration"},
		})
		Expect(config.Get().Download.SelectionGraceDuration()).
			To(Equal(10 * time.Minute))
	})
})
