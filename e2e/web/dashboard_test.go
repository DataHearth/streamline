package web

import (
	"fmt"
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

	It("holds its four lines while the summary loads and when it fails", func() {
		page := newSessionPage("/settings/general")
		answer := make(chan struct{})
		var down atomic.Bool
		down.Store(true)

		router := page.HijackRequests()
		router.MustAdd("*/api/v1/library/summary", func(h *rod.Hijack) {
			<-answer
			if !down.Load() {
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
			"ledger-movies=loading", "ledger-series=loading",
			"ledger-music=loading", "ledger-books=loading")

		close(answer)
		eventually(page,
			"ledger-movies=error", "ledger-series=error",
			"ledger-music=error", "ledger-books=error")

		down.Store(false)
		visibleElement(page, `[data-testid="ledger-music"] button`).MustClick()
		eventually(page,
			"ledger-movies=ready", "ledger-series=ready",
			"ledger-music=ready", "ledger-books=ready")
	})

	It("reads the figures in one request, and again after a title changes", func() {
		id := seedMovie()
		page := newSessionPage("/settings/general")
		page.MustEvalOnNewDocument(`
			window.__api = [];
			const send = window.fetch;
			window.fetch = (input, init) => {
				window.__api.push(String(input?.url ?? input));
				return send(input, init);
			};
		`)
		requested := func(path string) int {
			GinkgoHelper()
			return page.MustEval(
				`(p) => window.__api.filter((u) => new URL(u, location.origin).pathname === p).length`,
				"/api/v1"+path,
			).Int()
		}
		movies := func() string {
			GinkgoHelper()
			return page.MustElement(`[data-testid="ledger-movies"]`).MustText()
		}

		page.MustNavigate(baseURL + "/")
		eventually(page,
			"ledger-movies=ready", "ledger-series=ready",
			"ledger-music=ready", "ledger-books=ready")
		Expect(movies()).To(MatchRegexp(`(?s)1 movie\b.*\b1\s*movie\b`))
		Expect(requested("/library/summary")).To(Equal(1))
		for _, list := range []string{"/series", "/music/artists", "/books"} {
			Expect(requested(list)).To(BeZero(), list)
		}
		Expect(requested("/movies")).To(Equal(1), "the failed movies")

		// Within the query's stale time, so only the invalidation that
		// follows the write can bring the new figure.
		visibleElement(page, `[data-testid="ledger-movies"] a`).MustClick()
		expectPath(page, "/movies")
		visibleElement(page, fmt.Sprintf(`a[href="/movies/%d"]`, id)).MustClick()
		expectPath(page, fmt.Sprintf("/movies/%d", id))
		visibleElement(
			page,
			`section button[aria-label="Stop monitoring"]`,
		).MustClick()
		expectToast(page, "monitoring")
		visibleElement(page, `a[href="/"]`).MustClick()
		Eventually(func() int { return requested("/library/summary") }).
			WithTimeout(5 * time.Second).
			WithPolling(50 * time.Millisecond).
			Should(Equal(2))
		Eventually(movies).
			WithTimeout(5 * time.Second).
			WithPolling(50 * time.Millisecond).
			ShouldNot(MatchRegexp(`(?s)1 movie\b.*\b1\s*movie\b`))
	})
})
