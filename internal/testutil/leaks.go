package testutil

import (
	"slices"
	"strings"
	"time"

	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
	"github.com/onsi/gomega/gcustom"
	"github.com/onsi/gomega/gleak"
)

// stopWait bounds StopBackground: background work that ignores its context
// fails its spec instead of hanging the suite.
const stopWait = 10 * time.Second

// stopGrace is how long a goroutine with no call under way gets to be gone
// once the services stop. Under -race at GOMAXPROCS 4 and 8, the goroutines a
// stop leaves exiting were gone within 14 ms in 80000 stops.
const stopGrace = 100 * time.Millisecond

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
// The check runs in two steps. The first does not wait: a goroutine still in
// a call of its own fails the spec at once. A grace would hide what this step looks
// for: work left running mostly ends with the call it is in, milliseconds
// later. A goroutine with no call under way is left to the second step,
// which gives it stopGrace to be gone: Stop returns once the work it waits
// for has returned, while the goroutine that ran it may still be exiting.
//
// Both steps skip the spec's own fixtures, which its DeferCleanups stop
// later and FailOnLeaks checks then: the database/sql connection opener of
// the spec's database and the ones ignoring names, each with its reason at
// the call site. They also skip the goroutine database/sql runs beside each
// transaction and each result set, which returns just after the commit or
// the close it waits for; a leaked caller still shows as its own goroutine.
func StopBackground[S interface{ StopBackground() }](
	services []S,
	ignoring ...any,
) {
	ginkgo.GinkgoHelper()
	stopped := make(chan struct{})
	go func() {
		// Closed last, so that once it is closed this goroutine is only
		// returning and the leak check below gives it the grace.
		defer close(stopped)
		defer ginkgo.GinkgoRecover()
		for _, s := range slices.Backward(services) {
			s.StopBackground()
		}
	}()
	gomega.Eventually(stopped, stopWait).Should(gomega.BeClosed())
	if snapshot == nil {
		return
	}
	ignores := append(
		[]any{
			snapshot,
			gleak.IgnoringTopFunction("database/sql.(*DB).connectionOpener"),
			gleak.IgnoringCreator("database/sql.(*DB).beginDC"),
			gleak.IgnoringCreator("database/sql.(*Rows).initContextClose"),
		},
		ignoring...,
	)
	gomega.Expect(gleak.Goroutines()).
		NotTo(gleak.HaveLeaked(append(slices.Clone(ignores), noCallUnderWay)...))
	gomega.Eventually(gleak.Goroutines).
		WithTimeout(stopGrace).
		WithPolling(10 * time.Millisecond).
		ShouldNot(gleak.HaveLeaked(ignores...))
}

// noCallUnderWay matches a goroutine running no call of its own: its stack
// holds at most one function outside the runtime, sync and context packages,
// so it is past its work and unwinding (a WaitGroup.Go wrapper after Done,
// the goroutine context.AfterFunc starts on cancel) or not at its work yet.
var noCallUnderWay = gcustom.MakeMatcher(func(g gleak.Goroutine) (bool, error) {
	return ownFrames(g.Backtrace) <= 1, nil
})

// ownFrames counts the functions of a goroutine's backtrace outside the
// runtime, sync and context packages.
func ownFrames(backtrace string) int {
	n := 0
	for line := range strings.Lines(backtrace) {
		if strings.HasPrefix(line, "\t") || strings.HasPrefix(line, "created by ") {
			continue
		}
		fn, _, _ := strings.Cut(strings.TrimSpace(line), "(")
		if fn == "" {
			continue
		}
		pkg := fn
		if i := strings.LastIndex(fn, "/"); i >= 0 {
			if j := strings.Index(fn[i:], "."); j >= 0 {
				pkg = fn[:i+j]
			}
		} else if before, _, ok := strings.Cut(fn, "."); ok {
			pkg = before
		}
		switch {
		case pkg == "runtime", pkg == "sync", pkg == "context",
			strings.HasPrefix(pkg, "runtime/"), strings.HasPrefix(pkg, "sync/"),
			strings.HasPrefix(pkg, "internal/"):
			continue
		}
		n++
	}
	return n
}
