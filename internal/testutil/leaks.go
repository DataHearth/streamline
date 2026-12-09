package testutil

import (
	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
	"github.com/onsi/gomega/gleak"
)

// FailOnLeaks snapshots the goroutines running now and fails the spec when a
// goroutine started after the snapshot is still running once the spec has
// torn down. Call it from a suite-level BeforeEach, which runs before every
// BeforeEach of a container, so the snapshot holds nothing the spec built:
//
//	var _ = BeforeEach(func() { testutil.FailOnLeaks() })
//
// The check is a DeferCleanup registered before any other of the spec, so
// Ginkgo runs it after every AfterEach (where the media services stop their
// background work) and after every other DeferCleanup (databases closed,
// config reset, temporary directories removed, mock expectations asserted).
// A goroutine gets Gomega's default Eventually timeout to return.
func FailOnLeaks() {
	ginkgo.GinkgoHelper()
	snapshot := gleak.Goroutines()
	ginkgo.DeferCleanup(func() {
		ginkgo.GinkgoHelper()
		gomega.Eventually(gleak.Goroutines).
			ShouldNot(gleak.HaveLeaked(snapshot))
	})
}
