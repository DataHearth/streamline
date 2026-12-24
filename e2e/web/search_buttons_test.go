package web

import (
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/go-rod/rod"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// searchStub answers a title's automatic search with a 202 and its history with
// one old search, joined by `events` once the search was asked for. The suite
// has no indexer, and the spec is about how the page reads what a pass left.
type searchStub struct {
	// The search endpoint, as a hijack pattern.
	path string
	// JSON objects, newest first, with ids above oldSearchID.
	events string

	mu    sync.Mutex
	calls int
}

const oldSearchID = 10

func (s *searchStub) asked() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

func (s *searchStub) install(page *rod.Page) {
	GinkgoHelper()
	router := page.HijackRequests()
	s.route(router)
	go router.Run()
	DeferCleanup(func() { Expect(router.Stop()).To(Succeed()) })
}

// route adds the stub to a router the caller runs: a page takes only one, since
// each continues the requests it does not know past the others.
func (s *searchStub) route(router *rod.HijackRouter) {
	router.MustAdd(s.path, func(h *rod.Hijack) {
		s.mu.Lock()
		s.calls++
		s.mu.Unlock()
		h.Response.SetHeader("Content-Type", "application/json")
		h.Response.Payload().ResponseCode = http.StatusAccepted
		h.Response.SetBody(`{}`)
	})
	router.MustAdd("*/api/v1/activity?*type=searched*", func(h *rod.Hijack) {
		events := fmt.Sprintf(
			`{"id": %d, "type": "searched", "created_at": "2026-01-01T00:00:00Z",
			  "payload": {"outcome": "no_match", "results": 99}}`, oldSearchID)
		if s.asked() > 0 && s.events != "" {
			events = s.events + "," + events
		}
		h.Response.SetHeader("Content-Type", "application/json")
		h.Response.SetBody(`{"events": [` + events + `], "next_cursor": null}`)
	})
}

func searchedEvent(id int, payload string) string {
	return fmt.Sprintf(
		`{"id": %d, "type": "searched", "created_at": "2026-01-02T00:00:00Z", "payload": %s}`,
		id,
		payload,
	)
}

var _ = Describe("Automatic search", Label("e2e"), func() {
	open := func(events string) (*rod.Page, *searchStub) {
		GinkgoHelper()
		id := seedMovie()
		stub := &searchStub{
			path:   fmt.Sprintf("*/api/v1/movies/%d/search-now", id),
			events: events,
		}
		page := openInLocale("en", fmt.Sprintf("/movies/%d", id), stub.install)
		return page, stub
	}
	run := func(page *rod.Page) {
		GinkgoHelper()
		visibleElement(page, `[data-search="auto"]`).MustClick()
		visibleElement(page, `[data-search="auto"][aria-busy="true"]`)
	}

	DescribeTable("says what a pass that grabbed nothing came to",
		func(payload, kind, text string) {
			page, stub := open(searchedEvent(11, payload))
			Expect(page.MustElements("[data-search-outcome]")).To(BeEmpty())

			run(page)

			line := visibleElement(
				page,
				fmt.Sprintf(`[data-search-outcome="%s"]`, kind),
			)
			Expect(line.MustText()).To(ContainSubstring(text))
			Expect(stub.asked()).To(Equal(1))
			Expect(page.MustElements(`[data-search="auto"][aria-busy="true"]`)).
				To(BeEmpty())
			Expect(page.MustElements(`[data-sonner-toast]`)).To(BeEmpty())
		},
		Entry("releases turned down",
			`{"outcome": "no_match", "results": 12}`,
			"none", "12 releases found, none is suitable."),
		Entry("one release turned down",
			`{"outcome": "no_match", "results": 1}`,
			"none", "1 release found, but it is not suitable."),
		Entry("no release at all",
			`{"outcome": "no_match", "results": 0}`,
			"none", "No releases found across enabled indexers."),
		Entry("no indexer answered",
			`{"outcome": "search_failed", "results": 0}`,
			"failed", "No indexer answered."),
		Entry("a failure that is not the indexers'",
			`{"outcome": "blocklist_failed", "results": 0}`,
			"failed", "The search failed."),
		Entry("a refused download",
			`{"outcome": "grab_failed", "results": 3}`,
			"refused", "its download did not start"),
	)

	It("announces a grab in a toast, with the release", func() {
		page, _ := open(
			searchedEvent(12, `{"outcome": "grabbed", "results": 3}`) +
				`, {"id": 11, "type": "grabbed", "created_at": "2026-01-02T00:00:00Z",
				   "payload": {"release_title": "Movie.2020.1080p.WEB-DL"}}`)

		run(page)

		expectToast(page, "Download started")
		Expect(page.MustElement(`[data-sonner-toast]`).MustText()).
			To(ContainSubstring("Movie.2020.1080p.WEB-DL"))
		Expect(page.MustElements("[data-search-outcome]")).To(BeEmpty())
	})

	It("does not take an older search for its own", func() {
		page, _ := open("")

		run(page)

		Consistently(func() int {
			return len(page.MustElements(`[data-search-outcome]`))
		}).WithTimeout(3 * time.Second).WithPolling(200 * time.Millisecond).
			Should(BeZero())
		visibleElement(page, `[data-search="auto"][aria-busy="true"]`)
	})

	It("starts over from the outcome of a failed search", func() {
		page, stub := open(searchedEvent(11, `{"outcome": "search_failed"}`))
		run(page)
		visibleElement(page, `[data-search-outcome="failed"] button`).MustClick()
		Eventually(stub.asked).
			WithTimeout(5 * time.Second).
			WithPolling(50 * time.Millisecond).
			Should(Equal(2))
	})

	It("opens the manual search from the outcome of a fruitless one", func() {
		page, _ := open(searchedEvent(11, `{"outcome": "no_match", "results": 2}`))
		run(page)
		visibleElement(page, `[data-search-outcome="none"] button`).MustClick()
		Expect(visibleElement(page, `[role="dialog"]`).MustText()).
			To(ContainSubstring("Manual search"))
	})

	It("is the phone bar's main button, and is gone from the menu", func() {
		page, _ := open("")
		page.MustSetViewport(390, 844, 2, true)

		bar := visibleElement(
			page,
			`fieldset[aria-label="Movie actions"] [data-search="auto"]`,
		)
		Expect(bar.MustText()).To(ContainSubstring("Auto search"))
		visibleElement(
			page,
			`button[aria-haspopup="menu"][aria-label="More actions"]`,
		).
			MustClick()
		Expect(visibleElement(page, `[role="menu"]`).MustText()).
			NotTo(ContainSubstring("earch"))
	})
})
