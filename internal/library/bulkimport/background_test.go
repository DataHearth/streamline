package bulkimport

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/mock"

	"github.com/datahearth/streamline/ent"
	entimportscan "github.com/datahearth/streamline/ent/importscan"
	"github.com/datahearth/streamline/internal/db"
	dbmocks "github.com/datahearth/streamline/internal/db/mocks"
	"github.com/datahearth/streamline/internal/testutil"
	"github.com/datahearth/streamline/internal/testutil/configtest"
)

// backgrounds is every bulk import, book, movie, series and music service the
// running spec built.
var backgrounds []interface{ StopBackground() }

// Every AfterEach runs before every DeferCleanup, so a service's background
// work stops, and the spec is checked for goroutines still running, while its
// database, config, directories and mocks still stand.
var _ = AfterEach(func() {
	services := backgrounds
	backgrounds = nil
	testutil.StopBackground(services)
})

// stopAfterSpec stops the service's background work when the spec ends.
func stopAfterSpec[S interface{ StopBackground() }](s S) S {
	backgrounds = append(backgrounds, s)
	return s
}

var _ = Describe("StopBackground", Label("unit", "bulkimport"), func() {
	var (
		ctx      context.Context
		store    *dbmocks.MockStore
		svc      *Service
		entered  chan struct{}
		release  chan struct{}
		freed    sync.Once
		returned atomic.Bool
	)

	BeforeEach(func() {
		ctx = context.Background()
		store = dbmocks.NewMockStore(GinkgoT())
		svc = stopAfterSpec(NewService(
			store, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
		))
		entered = make(chan struct{})
		release = make(chan struct{})
		freed = sync.Once{}
		returned.Store(false)
	})

	free := func() { freed.Do(func() { close(release) }) }

	// Frees a call a failed spec left held, before the suite-level AfterEach
	// waits for it.
	AfterEach(free)

	// block answers a store call by holding it until its context ends and
	// the spec frees it.
	block := func(ctx context.Context) error {
		close(entered)
		<-ctx.Done()
		<-release
		returned.Store(true)
		return ctx.Err()
	}

	// stopsIt checks that StopBackground cancels the call block holds and
	// returns only once that call has.
	stopsIt := func() {
		GinkgoHelper()
		Eventually(entered).Should(BeClosed())
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			defer GinkgoRecover()
			svc.StopBackground()
		}()
		Consistently(stopped, 50*time.Millisecond).ShouldNot(BeClosed())
		free()
		Eventually(stopped).Should(BeClosed())
		Expect(returned.Load()).To(BeTrue())
	}

	It("stops a scan", func() {
		root := GinkgoT().TempDir()
		configtest.Setup(map[string]any{"library": map[string]any{
			"movie_path": root,
		}})
		store.EXPECT().CountActiveImportScans(mock.Anything).Return(0, nil).Once()
		store.EXPECT().CreateImportScan(mock.Anything, mock.Anything).
			Return(&ent.ImportScan{
				ID: 1, SourcePath: root, Mode: entimportscan.ModeInPlace,
				Status: entimportscan.StatusRunning,
			}, nil).Once()
		store.EXPECT().MovieTMDBIndex(mock.Anything).Return(nil, nil).Maybe()
		store.EXPECT().
			UpdateImportScanStatus(mock.Anything, uint32(1), mock.Anything, mock.Anything).
			RunAndReturn(func(
				ctx context.Context, _ uint32, _ entimportscan.Status,
				_ db.UpdateScanStatusOpts,
			) error {
				return block(ctx)
			}).Once()
		store.EXPECT().
			UpdateImportScanStatus(mock.Anything, uint32(1), mock.Anything, mock.Anything).
			Return(nil).Maybe()

		_, err := svc.StartScan(
			ctx,
			StartScanParams{SourcePath: root, Mode: entimportscan.ModeInPlace},
		)
		Expect(err).NotTo(HaveOccurred())

		stopsIt()
	})

	It("stops a commit", func() {
		store.EXPECT().FindImportScan(mock.Anything, uint32(3)).
			Return(&ent.ImportScan{
				ID: 3, Kind: entimportscan.KindMovie,
				Status: entimportscan.StatusAwaitingReview,
				Mode:   entimportscan.ModeInPlace,
			}, nil).Once()
		store.EXPECT().
			UpdateImportScanStatus(mock.Anything, uint32(3), entimportscan.StatusCommitting, mock.Anything).
			Return(nil).Once()
		store.EXPECT().ListImportScanFilesForCommit(mock.Anything, uint32(3)).
			RunAndReturn(func(
				ctx context.Context, _ uint32,
			) ([]*ent.ImportScanFile, error) {
				return nil, block(ctx)
			}).Once()
		store.EXPECT().
			UpdateImportScanStatus(mock.Anything, uint32(3), entimportscan.StatusFailed, mock.Anything).
			Return(nil).Maybe()

		Expect(svc.Commit(ctx, 3)).To(Succeed())

		stopsIt()
	})

	It("fails a scan asked for after the stop", func() {
		root := GinkgoT().TempDir()
		configtest.Setup(map[string]any{"library": map[string]any{
			"movie_path": root,
		}})
		store.EXPECT().CountActiveImportScans(mock.Anything).Return(0, nil).Once()
		store.EXPECT().CreateImportScan(mock.Anything, mock.Anything).
			Return(&ent.ImportScan{
				ID: 1, SourcePath: root, Mode: entimportscan.ModeInPlace,
				Status: entimportscan.StatusRunning,
			}, nil).Once()
		store.EXPECT().
			UpdateImportScanStatus(mock.Anything, uint32(1), entimportscan.StatusFailed, mock.Anything).
			Return(nil).Once()
		svc.StopBackground()

		_, err := svc.StartScan(
			ctx,
			StartScanParams{SourcePath: root, Mode: entimportscan.ModeInPlace},
		)

		Expect(err).To(MatchError(ErrStopped))
	})

	It("fails a commit asked for after the stop", func() {
		store.EXPECT().FindImportScan(mock.Anything, uint32(3)).
			Return(&ent.ImportScan{
				ID: 3, Kind: entimportscan.KindMovie,
				Status: entimportscan.StatusAwaitingReview,
				Mode:   entimportscan.ModeInPlace,
			}, nil).Once()
		store.EXPECT().
			UpdateImportScanStatus(mock.Anything, uint32(3), entimportscan.StatusCommitting, mock.Anything).
			Return(nil).Once()
		store.EXPECT().
			UpdateImportScanStatus(mock.Anything, uint32(3), entimportscan.StatusFailed, mock.Anything).
			Return(nil).Once()
		svc.StopBackground()

		Expect(svc.Commit(ctx, 3)).To(MatchError(ErrStopped))
	})
})
