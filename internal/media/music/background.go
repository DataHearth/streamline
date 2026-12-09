package music

import (
	"context"
	"sync"
)

// background runs every goroutine the Service starts that outlives its
// caller (the hydration worker, cover resolution, the artist overview and
// photo step, the album tag write, search now) so that stop can cancel them
// and wait for them. A media server refresh (mediaserver.RefreshInBackground)
// is not one of them: it calls only the Refresher, and the Service starts it
// only when it was given one.
type background struct {
	mu      sync.Mutex
	stopped context.Context
	cancel  context.CancelFunc
	closed  bool
	running sync.WaitGroup
}

// start runs fn on its own goroutine with a context derived from ctx that
// stop cancels. After stop it runs nothing.
func (b *background) start(ctx context.Context, fn func(context.Context)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	if b.stopped == nil {
		b.stopped, b.cancel = context.WithCancel(context.Background())
	}
	ctx, cancel := context.WithCancel(ctx)
	unhook := context.AfterFunc(b.stopped, cancel)
	b.running.Go(func() {
		defer cancel()
		defer unhook()
		fn(ctx)
	})
}

// stop cancels every goroutine start ran and waits for them to return. No
// goroutine starts after it.
func (b *background) stop() {
	b.mu.Lock()
	b.closed = true
	cancel := b.cancel
	b.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	b.running.Wait()
}

// StopBackground stops the goroutines background runs (every one but a
// media server refresh) and waits for them to return, so none of them lands
// after the caller's own teardown. The server never calls it: that work
// lives as long as the process.
func (s *Service) StopBackground() {
	s.background.stop()
}
