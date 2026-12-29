package mcpserver

import (
	"context"
	"errors"
	"sync/atomic"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("each", Label("unit", "mcp"), func() {
	ctx := context.Background()

	It("runs every one, a few at a time", func() {
		var running, most, done atomic.Int32
		Expect(each(ctx, 50, func(context.Context, int) error {
			most.Store(max(most.Load(), running.Add(1)))
			defer running.Add(-1)
			done.Add(1)
			return nil
		})).To(Succeed())
		Expect(done.Load()).To(Equal(int32(50)))
		Expect(most.Load()).To(BeNumerically("<=", parallelCalls))
	})

	It("stops at the first error, and gives it", func() {
		broken := errors.New("broken")
		var done atomic.Int32
		Expect(each(ctx, 1000, func(ctx context.Context, i int) error {
			done.Add(1)
			if i == 0 {
				return broken
			}
			<-ctx.Done()
			return nil
		})).To(MatchError(broken))
		Expect(done.Load()).To(BeNumerically("<=", parallelCalls))
	})

	It("turns a panic into an error", func() {
		Expect(each(ctx, 3, func(context.Context, int) error {
			panic("a call that panics")
		})).To(MatchError(errPanicked))
	})

	It("has nothing to do for none", func() {
		Expect(each(ctx, 0, nil)).To(Succeed())
	})
})
