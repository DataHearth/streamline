package background

import (
	"context"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type key struct{}

var _ = Describe("Group", Label("unit"), func() {
	It("cancels what it started and waits for it to return", func() {
		var g Group
		var ended atomic.Bool
		entered, release := make(chan struct{}), make(chan struct{})
		g.Start(context.Background(), func(ctx context.Context) {
			close(entered)
			<-ctx.Done()
			<-release
			ended.Store(true)
		})
		Eventually(entered).Should(BeClosed())

		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			defer GinkgoRecover()
			g.Stop()
		}()
		Consistently(stopped, 50*time.Millisecond).ShouldNot(BeClosed())
		close(release)
		Eventually(stopped).Should(BeClosed())
		Expect(ended.Load()).To(BeTrue())
	})

	It("starts nothing after Stop", func() {
		var g Group
		g.Stop()
		var ran atomic.Bool
		started := g.Start(
			context.Background(),
			func(context.Context) { ran.Store(true) },
		)
		g.Stop()
		Expect(started).To(BeFalse())
		Expect(ran.Load()).To(BeFalse())
	})

	It("reports the work it started", func() {
		var g Group
		DeferCleanup(g.Stop)
		ran := make(chan struct{})
		Expect(g.Start(
			context.Background(),
			func(context.Context) { close(ran) },
		)).To(BeTrue())
		Eventually(ran).Should(BeClosed())
	})

	It("waits for work started from work it runs", func() {
		var g Group
		var inner atomic.Bool
		entered, release := make(chan struct{}), make(chan struct{})
		g.Start(context.Background(), func(ctx context.Context) {
			g.Start(context.Background(), func(ctx context.Context) {
				<-ctx.Done()
				<-release
				inner.Store(true)
			})
			close(entered)
			<-ctx.Done()
		})
		Eventually(entered).Should(BeClosed())

		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			defer GinkgoRecover()
			g.Stop()
		}()
		Consistently(stopped, 50*time.Millisecond).ShouldNot(BeClosed())
		close(release)
		Eventually(stopped).Should(BeClosed())
		Expect(inner.Load()).To(BeTrue())
	})

	It("keeps the values of the caller's context", func() {
		var g Group
		DeferCleanup(g.Stop)
		got := make(chan context.Context, 1)
		parent := context.WithValue(context.Background(), key{}, "v")
		g.Start(parent, func(ctx context.Context) { got <- ctx })

		var ctx context.Context
		Eventually(got).Should(Receive(&ctx))
		Expect(ctx.Value(key{})).To(Equal("v"))
	})

	It("ends the work's context when the caller's ends", func() {
		var g Group
		DeferCleanup(g.Stop)
		parent, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		g.Start(parent, func(ctx context.Context) {
			<-ctx.Done()
			close(done)
		})
		Consistently(done, 20*time.Millisecond).ShouldNot(BeClosed())
		cancel()
		Eventually(done).Should(BeClosed())
	})

	It("returns at once when nothing was started, and twice in a row", func() {
		var g Group
		g.Stop()
		g.Stop()
	})
})
