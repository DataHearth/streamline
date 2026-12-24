package movie

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/mock"

	mockposters "github.com/datahearth/streamline/internal/posters/mocks"
	"github.com/datahearth/streamline/internal/testutil"
)

// built is every Service the running spec built.
var built []*Service

// Every AfterEach runs before every DeferCleanup, so a service's background
// work stops, and the spec is checked for goroutines still running, while its
// database, config and mocks still stand.
var _ = AfterEach(func() {
	services := built
	built = nil
	testutil.StopBackground(services)
})

// startCounter counts the removals a delete starts.
type startCounter struct{ started int }

func (c *startCounter) Start(context.Context) { c.started++ }

// stopAfterSpec stops the service's background work when the spec ends.
func stopAfterSpec(s *Service) *Service {
	built = append(built, s)
	return s
}

var _ = Describe("StopBackground", Label("unit", "movies"), func() {
	var (
		posters  *mockposters.MockManager
		svc      *Service
		entered  chan struct{}
		release  chan struct{}
		freed    sync.Once
		returned atomic.Bool
	)

	BeforeEach(func() {
		posters = mockposters.NewMockManager(GinkgoT())
		svc = stopAfterSpec(NewService(nil, nil, posters, nil, nil, nil))
		entered = make(chan struct{})
		release = make(chan struct{})
		freed = sync.Once{}
		returned.Store(false)
	})

	free := func() { freed.Do(func() { close(release) }) }

	// Frees a call a failed spec left held, before the suite-level AfterEach
	// waits for it.
	AfterEach(free)

	It("stops the poster fetch", func() {
		posters.EXPECT().
			Follow(mock.Anything, "movies", uint32(7), "https://image.tmdb.org/t/p/w780/p.jpg").
			RunAndReturn(func(ctx context.Context, _ string, _ uint32, _ string) error {
				close(entered)
				<-ctx.Done()
				<-release
				returned.Store(true)
				return ctx.Err()
			}).
			Once()

		svc.fetchPoster(context.Background(), 7, "/p.jpg")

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
	})
})
