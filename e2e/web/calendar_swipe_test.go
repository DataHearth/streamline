package web

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
)

// The touches go through CDP's Input domain, so the browser arbitrates them
// against its own panning as it does a finger. Synthetic PointerEvents skip
// that, and pass on a region the browser cancels every real swipe on.
var _ = Describe("Calendar month swipe", Label("e2e"), func() {
	const month = "/calendar?month=2026-06"

	phone := func(path string, height int) *rod.Page {
		GinkgoHelper()
		page := newSessionPage("/movies")
		points := 5
		Expect(proto.EmulationSetTouchEmulationEnabled{
			Enabled:        true,
			MaxTouchPoints: &points,
		}.Call(page)).To(Succeed())
		page.MustSetViewport(390, height, 1, true)
		page.MustNavigate(baseURL + path)
		visibleElement(page, "h2")
		expectPath(page, path)
		return page
	}

	drag := func(page *rod.Page, x0, y0, x1, y1 float64) {
		GinkgoHelper()
		// The lift sends an empty list: CDP refuses the null a nil slice becomes.
		touch := func(kind proto.InputDispatchTouchEventType, points []*proto.InputTouchPoint) {
			GinkgoHelper()
			Expect(proto.InputDispatchTouchEvent{
				Type: kind, TouchPoints: points,
			}.Call(page)).To(Succeed())
		}
		at := func(x, y float64) []*proto.InputTouchPoint {
			return []*proto.InputTouchPoint{{X: x, Y: y}}
		}
		const steps = 10
		touch(proto.InputDispatchTouchEventTypeTouchStart, at(x0, y0))
		for i := 1.0; i <= steps; i++ {
			touch(
				proto.InputDispatchTouchEventTypeTouchMove,
				at(x0+(x1-x0)*i/steps, y0+(y1-y0)*i/steps),
			)
			time.Sleep(16 * time.Millisecond)
		}
		touch(proto.InputDispatchTouchEventTypeTouchEnd, []*proto.InputTouchPoint{})
	}

	staysOn := func(page *rod.Page, path string) {
		GinkgoHelper()
		Consistently(func() string { return page.MustInfo().URL }, "500ms").
			Should(HaveSuffix(path))
	}

	It("moves to the next month leftwards and the previous one rightwards", func() {
		page := phone(month, 844)
		drag(page, 300, 500, 90, 500)
		expectPath(page, "/calendar?month=2026-07")
		drag(page, 90, 500, 300, 500)
		expectPath(page, month)
	})

	It("answers in the blank below a month with nothing on it", func() {
		page := phone(month, 844)
		drag(page, 90, 720, 300, 720)
		expectPath(page, "/calendar?month=2026-05")
	})

	It("leaves a vertical drag to the page's scroll", func() {
		page := phone(month, 480)
		drag(page, 200, 380, 170, 200)
		Eventually(func() int {
			return page.MustEval(`() => document.querySelector("#main").scrollTop`).
				Int()
		}).Should(BeNumerically(">", 100))
		staysOn(page, month)
	})

	It("ignores the swipe in the upcoming view", func() {
		const upcoming = "/calendar?view=upcoming&month=2026-06"
		page := phone(upcoming, 844)
		drag(page, 300, 500, 90, 500)
		staysOn(page, upcoming)
		drag(page, 90, 500, 300, 500)
		staysOn(page, upcoming)
	})
})
