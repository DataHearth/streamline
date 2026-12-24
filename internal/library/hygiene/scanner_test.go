package hygiene

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/mock"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/db"
	dbmocks "github.com/datahearth/streamline/internal/db/mocks"
	"github.com/datahearth/streamline/internal/metadata"
	metamocks "github.com/datahearth/streamline/internal/metadata/mocks"
	"github.com/datahearth/streamline/internal/testutil/configtest"
)

var _ = Describe("Service.RunOrphanScan", Label("unit", "hygiene"), func() {
	var (
		ctx    context.Context
		tmpDir string
		store  *dbmocks.MockStore
		meta   *metamocks.MockProvider
		svc    *Service
		// owed is the files deleted titles still owe a removal.
		owed []string
	)

	BeforeEach(func() {
		ctx = context.Background()
		tmpDir = GinkgoT().TempDir()
		store = dbmocks.NewMockStore(GinkgoT())
		owed = nil
		store.EXPECT().ListFileRemovalPaths(mock.Anything).
			RunAndReturn(func(context.Context) ([]string, error) {
				return owed, nil
			}).Maybe()
		meta = metamocks.NewMockProvider(GinkgoT())
		configtest.Setup(map[string]any{"library": map[string]any{
			"movie_path":  tmpDir,
			"import_mode": "hardlink",
		}})
		svc = New(
			store,
			meta,
			metamocks.NewMockTVProvider(GinkgoT()))
	})

	placeOrphan := func(rel string) string {
		path := filepath.Join(tmpDir, rel)
		Expect(os.MkdirAll(filepath.Dir(path), 0o755)).To(Succeed())
		// 60 MiB → above library.MinMediaSize (50 MiB).
		Expect(os.WriteFile(path, make([]byte, 60*1024*1024), 0o644)).To(Succeed())
		return path
	}

	expectQueueWriteOnce := func(scanID uint32) {
		store.EXPECT().
			FindOpenImportScanForSource(mock.Anything, mock.Anything).
			Return(nil, &ent.NotFoundError{}).Once()
		store.EXPECT().CreateImportScan(mock.Anything, mock.Anything).
			Return(&ent.ImportScan{ID: scanID}, nil).Once()
		store.EXPECT().UpdateImportScanStatus(
			mock.Anything, scanID, mock.Anything, mock.Anything,
		).Return(nil).Once()
		store.EXPECT().
			BulkCreateImportScanFiles(mock.Anything, scanID, mock.Anything).
			Return(nil).
			Once()
	}

	It(
		"adopts a high-confidence orphan in place into an existing movie row",
		func() {
			path := placeOrphan("Inception.2010.1080p.BluRay.x264-GROUP.mkv")

			store.EXPECT().ListAllMediaFilesWithOwners(mock.Anything).
				Return(nil, nil).Once()
			store.EXPECT().ListPendingImportScanFilePaths(mock.Anything).
				Return(nil, nil).Once()
			meta.EXPECT().SearchMovie(mock.Anything, "Inception", uint16(2010)).
				Return([]metadata.MovieResult{
					{TMDBID: 27205, Title: "Inception", Year: 2010},
				}, nil).Once()
			store.EXPECT().MovieHasMediaFile(mock.Anything, uint32(27205)).
				Return(false, nil).Once()
			store.EXPECT().FindMovieByTMDBID(mock.Anything, uint32(27205)).
				Return(&ent.Movie{ID: 1, Title: "Inception", Year: 2010, TmdbID: 27205}, nil).
				Once()
			store.EXPECT().CreateMediaFile(mock.Anything, mock.MatchedBy(
				func(p db.CreateMediaFileParams) bool {
					return p.MovieID == 1 && p.Path == path && p.Size == 60*1024*1024
				},
			)).Return(&ent.MediaFile{ID: 10, Path: path}, nil).Once()
			store.EXPECT().
				UpdateMovieStatus(mock.Anything, uint32(1), mock.Anything).
				Return(nil).
				Once()

			Expect(svc.RunOrphanScan(ctx)).To(Succeed())
		},
	)

	It("skips the file of a deleted movie awaiting its removal", func() {
		owed = []string{
			placeOrphan("Inception.2010.1080p.BluRay.x264-GROUP.mkv"),
		}
		store.EXPECT().ListAllMediaFilesWithOwners(mock.Anything).
			Return(nil, nil).Once()
		store.EXPECT().ListPendingImportScanFilePaths(mock.Anything).
			Return(nil, nil).Once()
		// No SearchMovie, no rows written.

		Expect(svc.RunOrphanScan(ctx)).To(Succeed())
	})

	It("queues a confirmed orphan for review when no movie row exists yet", func() {
		placeOrphan("Inception.2010.1080p.BluRay.x264-GROUP.mkv")

		store.EXPECT().ListAllMediaFilesWithOwners(mock.Anything).
			Return(nil, nil).Once()
		store.EXPECT().ListPendingImportScanFilePaths(mock.Anything).
			Return(nil, nil).Once()
		meta.EXPECT().SearchMovie(mock.Anything, "Inception", uint16(2010)).
			Return([]metadata.MovieResult{
				{TMDBID: 27205, Title: "Inception", Year: 2010},
			}, nil).Once()
		store.EXPECT().MovieHasMediaFile(mock.Anything, uint32(27205)).
			Return(false, nil).Once()
		store.EXPECT().FindMovieByTMDBID(mock.Anything, uint32(27205)).
			Return(nil, &ent.NotFoundError{}).Once()
		expectQueueWriteOnce(98)

		Expect(svc.RunOrphanScan(ctx)).To(Succeed())
	})

	It("queues an ambiguous orphan into ImportScan instead of importing", func() {
		placeOrphan("Some Movie 2010.1080p.x264.mkv")
		store.EXPECT().
			ListAllMediaFilesWithOwners(mock.Anything).
			Return(nil, nil).
			Once()
		store.EXPECT().
			ListPendingImportScanFilePaths(mock.Anything).
			Return(nil, nil).
			Once()
		meta.EXPECT().SearchMovie(mock.Anything, "Some Movie", uint16(2010)).
			Return([]metadata.MovieResult{
				{TMDBID: 1, Title: "Some Other Movie", Year: 2010},
				{TMDBID: 2, Title: "Some Movie 2", Year: 2010},
			}, nil).Once()
		expectQueueWriteOnce(99)

		Expect(svc.RunOrphanScan(ctx)).To(Succeed())
	})

	It("queues an unmatched orphan", func() {
		placeOrphan("garbled.unknown.file.mkv")
		store.EXPECT().
			ListAllMediaFilesWithOwners(mock.Anything).
			Return(nil, nil).
			Once()
		store.EXPECT().
			ListPendingImportScanFilePaths(mock.Anything).
			Return(nil, nil).
			Once()
		meta.EXPECT().SearchMovie(mock.Anything, mock.Anything, mock.Anything).
			Return(nil, nil).Once()
		expectQueueWriteOnce(100)

		Expect(svc.RunOrphanScan(ctx)).To(Succeed())
	})

	It("skips orphans whose path is already in a pending ImportScanFile", func() {
		p := placeOrphan("Some Movie 2010.1080p.x264.mkv")
		store.EXPECT().
			ListAllMediaFilesWithOwners(mock.Anything).
			Return(nil, nil).
			Once()
		store.EXPECT().ListPendingImportScanFilePaths(mock.Anything).
			Return([]string{p}, nil).Once()
		// No SearchMovie, no queue writes.

		Expect(svc.RunOrphanScan(ctx)).To(Succeed())
	})

	It("scans the root the config holds now", func() {
		configtest.SetupFile(map[string]any{"library": map[string]any{
			"movie_path": filepath.Join(tmpDir, "gone"),
		}})
		// The configured root does not exist: nothing is read.
		Expect(svc.RunOrphanScan(ctx)).To(Succeed())

		// What a path migration does to the root, with no restart.
		_, err := config.UpdateLibrary(
			ctx, config.LibraryPatch{MoviePath: &tmpDir},
		)
		Expect(err).NotTo(HaveOccurred())
		store.EXPECT().ListAllMediaFilesWithOwners(mock.Anything).
			Return(nil, nil).Once()
		store.EXPECT().ListPendingImportScanFilePaths(mock.Anything).
			Return(nil, nil).Once()

		Expect(svc.RunOrphanScan(ctx)).To(Succeed())
	})

	It("queues a pass's orphans under the root it started with", func() {
		configtest.SetupFile(map[string]any{"library": map[string]any{
			"movie_path": tmpDir,
		}})
		placeOrphan("garbled.unknown.file.mkv")
		// The root moves while the pass is running.
		store.EXPECT().ListAllMediaFilesWithOwners(mock.Anything).
			RunAndReturn(func(ctx context.Context) ([]*ent.MediaFile, error) {
				moved := filepath.Join(tmpDir, "elsewhere")
				_, err := config.UpdateLibrary(
					ctx, config.LibraryPatch{MoviePath: &moved},
				)
				return nil, err
			}).Once()
		store.EXPECT().ListPendingImportScanFilePaths(mock.Anything).
			Return(nil, nil).Once()
		meta.EXPECT().SearchMovie(mock.Anything, mock.Anything, mock.Anything).
			Return(nil, nil).Once()
		store.EXPECT().FindOpenImportScanForSource(mock.Anything, tmpDir).
			Return(nil, &ent.NotFoundError{}).Once()
		store.EXPECT().CreateImportScan(mock.Anything, mock.MatchedBy(
			func(p db.CreateImportScanParams) bool { return p.SourcePath == tmpDir },
		)).Return(&ent.ImportScan{ID: 101}, nil).Once()
		store.EXPECT().UpdateImportScanStatus(
			mock.Anything, uint32(101), mock.Anything, mock.Anything,
		).Return(nil).Once()
		store.EXPECT().
			BulkCreateImportScanFiles(mock.Anything, uint32(101), mock.Anything).
			Return(nil).Once()

		Expect(svc.RunOrphanScan(ctx)).To(Succeed())
	})

	It("skips cleanly when the configured library path does not exist", func() {
		configtest.Setup(map[string]any{"library": map[string]any{
			"movie_path": filepath.Join(tmpDir, "does-not-exist"),
		}})
		svc = New(
			store,
			meta,
			metamocks.NewMockTVProvider(GinkgoT()))
		// No store/meta calls expected — early return before any DB I/O.

		Expect(svc.RunOrphanScan(ctx)).To(Succeed())
	})

	It("falls through to queue when adopting a confirmed match fails", func() {
		placeOrphan("Inception.2010.1080p.BluRay.x264-GROUP.mkv")
		store.EXPECT().
			ListAllMediaFilesWithOwners(mock.Anything).
			Return(nil, nil).
			Once()
		store.EXPECT().
			ListPendingImportScanFilePaths(mock.Anything).
			Return(nil, nil).
			Once()
		meta.EXPECT().SearchMovie(mock.Anything, "Inception", uint16(2010)).
			Return([]metadata.MovieResult{{TMDBID: 27205, Title: "Inception", Year: 2010}}, nil).
			Once()
		store.EXPECT().
			MovieHasMediaFile(mock.Anything, uint32(27205)).
			Return(false, nil).
			Once()
		store.EXPECT().FindMovieByTMDBID(mock.Anything, uint32(27205)).
			Return(&ent.Movie{ID: 1, TmdbID: 27205}, nil).Once()
		store.EXPECT().CreateMediaFile(mock.Anything, mock.Anything).
			Return(nil, errors.New("database is locked")).Once()
		expectQueueWriteOnce(101)

		Expect(svc.RunOrphanScan(ctx)).To(Succeed())
	})
})
