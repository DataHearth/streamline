package web

import (
	"net/http"
	"sync/atomic"
	"time"

	"github.com/go-rod/rod"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Dashboard library card", Label("e2e"), func() {
	// The four lines and the state each is in, top to bottom.
	ledger := func(page *rod.Page) func() []string {
		return func() []string {
			lines := page.MustElements(`[data-testid^="ledger-"]`)
			out := make([]string, 0, len(lines))
			for _, li := range lines {
				out = append(
					out,
					*li.MustAttribute("data-testid")+"="+*li.MustAttribute("data-state"),
				)
			}
			return out
		}
	}
	eventually := func(page *rod.Page, want ...string) {
		GinkgoHelper()
		Eventually(ledger(page)).
			WithTimeout(8 * time.Second).
			WithPolling(50 * time.Millisecond).
			Should(Equal(want))
	}

	It("keeps a line for a list still loading and for one that failed", func() {
		page := newSessionPage("/settings/general")
		movies := make(chan struct{})
		var musicDown atomic.Bool
		musicDown.Store(true)

		router := page.HijackRequests()
		router.MustAdd("*/api/v1/movies?*", func(h *rod.Hijack) {
			<-movies
			h.MustLoadResponse()
		})
		router.MustAdd("*/api/v1/music/artists?*", func(h *rod.Hijack) {
			if !musicDown.Load() {
				h.MustLoadResponse()
				return
			}
			h.Response.Payload().ResponseCode = http.StatusInternalServerError
			h.Response.SetHeader("Content-Type", "application/json")
			h.Response.SetBody(`{"message": "internal error"}`)
		})
		go router.Run()
		DeferCleanup(func() { Expect(router.Stop()).To(Succeed()) })

		page.MustNavigate(baseURL + "/")
		eventually(page,
			"ledger-movies=loading", "ledger-series=ready",
			"ledger-music=error", "ledger-books=ready")

		close(movies)
		eventually(page,
			"ledger-movies=ready", "ledger-series=ready",
			"ledger-music=error", "ledger-books=ready")

		musicDown.Store(false)
		visibleElement(page, `[data-testid="ledger-music"] button`).MustClick()
		eventually(page,
			"ledger-movies=ready", "ledger-series=ready",
			"ledger-music=ready", "ledger-books=ready")
	})
})
