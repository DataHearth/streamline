// Package background runs the goroutines a media service starts that outlive
// their caller (cover and poster fetches, hydration workers, search now, a
// series send) so that the service can cancel them and wait for them. The
// server never stops them: that work lives as long as the process. Specs stop
// them before they tear down the database, config and mocks the work uses.
package background

import (
	"context"
	"sync"
)

// Group tracks the goroutines Start runs. The zero value is ready to use.
type Group struct {
	mu      sync.Mutex
	stopped context.Context
	cancel  context.CancelFunc
	closed  bool
	running sync.WaitGroup
}

// Start runs fn on its own goroutine with a context derived from ctx that
// Stop cancels, and reports whether it did: after Stop it runs nothing and
// returns false, so a caller that marked itself busy for fn clears the mark.
// fn recovers its own panics, with the policy of its caller.
func (g *Group) Start(ctx context.Context, fn func(context.Context)) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return false
	}
	if g.stopped == nil {
		g.stopped, g.cancel = context.WithCancel(context.Background())
	}
	ctx, cancel := context.WithCancel(ctx)
	unhook := context.AfterFunc(g.stopped, cancel)
	g.running.Go(func() {
		defer cancel()
		defer unhook()
		fn(ctx)
	})
	return true
}

// Stop cancels every goroutine Start ran and waits for them to return. No
// goroutine starts after it.
func (g *Group) Stop() {
	g.mu.Lock()
	g.closed = true
	cancel := g.cancel
	g.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	g.running.Wait()
}
