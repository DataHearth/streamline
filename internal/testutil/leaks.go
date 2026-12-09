package testutil

import (
	"slices"
	"time"

	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
	"github.com/onsi/gomega/gleak"
)

// stopWait bounds StopBackground: background work that ignores its context
// fails its spec instead of hanging the suite.
const stopWait = 10 * time.Second

// snapshot is the goroutines that ran before the current spec, taken by
// FailOnLeaks.
var snapshot []gleak.Goroutine

// FailOnLeaks snapshots the goroutines running now and fails the spec when a
// goroutine started after the snapshot is still running once the spec has
// torn down. Call it from a suite-level BeforeEach, which runs before every
// BeforeEach of a container, so the snapshot holds nothing the spec built:
//
//	var _ = BeforeEach(func() { testutil.FailOnLeaks() })
//
// The check is a DeferCleanup registered before any other of the spec, so
// Ginkgo runs it after every AfterEach and every other DeferCleanup
// (databases closed, config reset, temporary directories removed, mock
// expectations asserted). A goroutine gets Gomega's default Eventually
// timeout to return. StopBackground checks the same snapshot earlier, right
// after the services stop.
func FailOnLeaks() {
	ginkgo.GinkgoHelper()
	before := gleak.Goroutines()
	snapshot = before
	ginkgo.DeferCleanup(func() {
		ginkgo.GinkgoHelper()
		gomega.Eventually(gleak.Goroutines).
			ShouldNot(gleak.HaveLeaked(before))
	})
}

// StopBackground stops the background work of every service, the last one
// first (a service built later may use one built before it), failing the
// spec when that takes longer than stopWait. Then, in a suite that calls
// FailOnLeaks, it fails the spec when a goroutine the spec started is still
// running. Call it from a suite-level AfterEach: Ginkgo runs it after the
// spec body and every container's AfterEach, and before any DeferCleanup, so
// work that would outlive the spec is caught while it still runs. Teardown
// that closes the work's database or config afterwards would otherwise end
// it within the grace FailOnLeaks gives.
//
// The check does not wait: every goroutine the spec started must have
// returned, except those of the spec's own fixtures, which its DeferCleanups
// stop later and FailOnLeaks checks then: the database/sql connection opener
// of the spec's database and the ones ignoring names, each with its reason at
// the call site. It also skips the goroutine database/sql runs beside each
// transaction and each result set, which returns just after the commit or
// the close it waits for; a leaked caller still shows as its own goroutine.
func StopBackground[S interface{ StopBackground() }](
	services []S,
	ignoring ...any,
) {
	ginkgo.GinkgoHelper()
	stopped := make(chan struct{})
	go func() {
		defer ginkgo.GinkgoRecover()
		defer close(stopped)
		for _, s := range slices.Backward(services) {
			s.StopBackground()
		}
	}()
	gomega.Eventually(stopped, stopWait).Should(gomega.BeClosed())
	if snapshot == nil {
		return
	}
	gomega.Expect(gleak.Goroutines()).NotTo(gleak.HaveLeaked(append(
		[]any{
			snapshot,
			gleak.IgnoringTopFunction("database/sql.(*DB).connectionOpener"),
			gleak.IgnoringCreator("database/sql.(*DB).beginDC"),
			gleak.IgnoringCreator("database/sql.(*Rows).initContextClose"),
		},
		ignoring...,
	)...))
}
