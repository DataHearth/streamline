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

	all := func(state string) []string {
		return []string{
			"ledger-movies=" + state, "ledger-series=" + state,
			"ledger-music=" + state, "ledger-books=" + state,
		}
	}

	// stubSummary has the summary fail while down is set, and holds every
	// answer until the spec takes one off held: its arrival there is the
	// request, closing what it carries lets the answer go.
	stubSummary := func(page *rod.Page) (down *atomic.Bool, held chan chan struct{}) {
		GinkgoHelper()
		down = &atomic.Bool{}
		down.Store(true)
		held = make(chan chan struct{}, 16)
		router := page.HijackRequests()
		router.MustAdd("*/api/v1/library/summary", func(h *rod.Hijack) {
			release := make(chan struct{})
			held <- release
			<-release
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
		return down, held
	}
	request := func(held chan chan struct{}) chan struct{} {
		GinkgoHelper()
		var release chan struct{}
		Eventually(held).WithTimeout(5 * time.Second).Should(Receive(&release))
		return release
	}

	It("holds its four lines while the summary loads and when it fails", func() {
		page := newSessionPage("/settings/general")
		down, held := stubSummary(page)

		page.MustNavigate(baseURL + "/")
		first := request(held)
		eventually(page, all("loading")...)

		close(first)
		// The client asks once more before it calls the query failed.
		close(request(held))
		eventually(page, all("error")...)

		down.Store(false)
		visibleElement(page, `[data-testid="ledger-music"] button`).MustClick()
		pressed := request(held)
		eventually(page, all("loading")...)
		close(pressed)
		eventually(page, all("ready")...)
	})

	It(
		"asks again by itself after a failure, without moving the error lines",
		func() {
			page := newSessionPage("/settings/general")
			// The page's 15 s intervals run when the spec says so.
			page.MustEvalOnNewDocument(`
			const every = window.setInterval, stop = window.clearInterval;
			const due = new Map();
			let next = 1e9;
			window.setInterval = (fn, ms, ...args) => {
				if (ms !== 15000) return every(fn, ms, ...args);
				due.set(++next, () => fn(...args));
				return next;
			};
			window.clearInterval = (id) => { if (!due.delete(id)) stop(id); };
			window.__elapse = () => { for (const fn of [...due.values()]) fn(); };
		`)
			down, held := stubSummary(page)

			page.MustNavigate(baseURL + "/")
			close(request(held))
			close(request(held))
			eventually(page, all("error")...)

			page.MustEval(`() => {
			window.__moved = [];
			const card = document.querySelector('[data-testid="ledger-movies"]').parentElement;
			new MutationObserver((l) => window.__moved.push(...l.map((r) => r.type + " " + r.target.nodeName)))
				.observe(card, { subtree: true, childList: true, attributes: true, characterData: true });
		}`)
			moved := func() []string {
				GinkgoHelper()
				var out []string
				Expect(
					page.MustEval(`() => window.__moved`).Unmarshal(&out),
				).To(Succeed())
				return out
			}

			By("failing an automatic attempt")
			page.MustEval(`() => window.__elapse()`)
			attempt := request(held)
			Consistently(ledger(page)).
				WithTimeout(300 * time.Millisecond).
				WithPolling(50 * time.Millisecond).
				Should(Equal(all("error")))
			close(attempt)
			close(request(held))

			By("answering the next one")
			// The interval is set again once the attempt has failed.
			var answered chan struct{}
			Eventually(func() bool {
				page.MustEval(`() => window.__elapse()`)
				select {
				case answered = <-held:
					return true
				case <-time.After(50 * time.Millisecond):
					return false
				}
			}).WithTimeout(5 * time.Second).WithPolling(50 * time.Millisecond).Should(BeTrue())
			Expect(moved()).To(BeEmpty())
			down.Store(false)
			close(answered)
			eventually(page, all("ready")...)

			By("leaving the summary alone once it is read")
			page.MustEval(`() => window.__elapse()`)
			Consistently(held).
				WithTimeout(500 * time.Millisecond).
				WithPolling(50 * time.Millisecond).
				ShouldNot(Receive())
		},
	)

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
		eventually(page, all("ready")...)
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
