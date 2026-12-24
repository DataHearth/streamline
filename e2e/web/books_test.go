package web

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/go-rod/rod"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/internal/db"
)

// seedSeries writes a series of hydrated volumes straight into the store: the
// suite runs without a Hardcover key, so the add flow cannot reach one.
func seedSeries(hardcoverID uint32, slug string, volumes int) uint32 {
	GinkgoHelper()
	now := time.Now()
	seeds := make([]db.BookSeed, 0, volumes)
	for i := range volumes {
		position := float64(i + 1)
		hc := hardcoverID*100 + uint32(i) + 1
		seeds = append(seeds, db.BookSeed{
			HardcoverID:       hc,
			Title:             fmt.Sprintf("Volume %d", i+1),
			AuthorName:        "Isaac Asimov",
			Kind:              "novel",
			PreferredLanguage: "en",
			SeriesPosition:    &position,
			EbookMonitored:    true,
			RefreshedAt:       &now,
			Editions: []db.EditionSeed{{
				HardcoverID: hc*10 + 1,
				Language:    "en",
				Title:       fmt.Sprintf("Volume %d", i+1),
				Publisher:   "Spectra",
				Format:      "ebook",
				Popularity:  1,
			}},
		})
	}
	s, _, err := app.Store.CreateSeries(context.Background(), db.CreateSeriesParams{
		HardcoverID:     hardcoverID,
		Slug:            slug,
		Title:           "Foundation",
		AuthorName:      "Isaac Asimov",
		Kind:            "novel",
		Monitor:         "all",
		EditionLanguage: "en",
		RefreshedAt:     now,
		Volumes:         seeds,
	})
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(func() {
		Expect(apiDo(
			http.MethodDelete,
			fmt.Sprintf("/api/v1/books/series/%d", s.ID),
			nil,
			nil,
		)).To(Equal(http.StatusNoContent))
	})
	return s.ID
}

var _ = Describe("Book series covers", Label("e2e"), func() {
	It("fans the first three volumes on the shelf card and the series page", func() {
		id := seedSeries(5450, "foundation", 4)

		shelf := newSessionPage("/books")
		card := visibleElement(shelf, fmt.Sprintf(`a[href="/books/series/%d"]`, id))
		Expect(
			card.MustElements("[data-series-cover] [data-cover-sheet]"),
		).To(HaveLen(3))

		page := newSessionPage(fmt.Sprintf("/books/series/%d", id))
		hero := visibleElement(page, "[data-series-cover]")
		Expect(hero.MustElements("[data-cover-sheet]")).To(HaveLen(3))
		link := visibleElement(
			page,
			`a[href="https://hardcover.app/series/foundation"]`,
		)
		Expect(link.MustText()).To(ContainSubstring("5450"))
	})

	It(
		"draws one cover and no Hardcover link for a one-volume series without a slug",
		func() {
			id := seedSeries(39538, "", 1)

			page := newSessionPage(fmt.Sprintf("/books/series/%d", id))
			hero := visibleElement(page, "[data-series-cover]")
			Expect(hero.MustElements("[data-cover-sheet]")).To(HaveLen(1))
			Expect(
				page.MustElements(`a[href^="https://hardcover.app/series/"]`),
			).To(BeEmpty())
		},
	)
})

// bookSearches records the search requests a book page sends, answering them
// itself: the suite has no indexer, and the spec is about which endpoint a
// button calls. Each entry is the path below /books/{id} with its query.
type bookSearches struct {
	mu    sync.Mutex
	calls []string
}

func (b *bookSearches) seen() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.calls...)
}

func (b *bookSearches) stub(page *rod.Page) {
	GinkgoHelper()
	router := page.HijackRequests()
	router.MustAdd("*/api/v1/books/*/search*", func(h *rod.Hijack) {
		u, err := url.Parse(h.Request.URL().String())
		if err != nil {
			h.Response.Fail("Failed")
			return
		}
		call := u.Path[strings.LastIndex(u.Path, "/")+1:]
		if u.RawQuery != "" {
			call += "?" + u.RawQuery
		}
		b.mu.Lock()
		b.calls = append(b.calls, call)
		b.mu.Unlock()
		h.Response.SetHeader("Content-Type", "application/json")
		if strings.HasPrefix(call, "search-now") {
			h.Response.Payload().ResponseCode = http.StatusAccepted
			h.Response.SetBody(`{"queued": 1}`)
			return
		}
		h.Response.SetBody(`[]`)
	})
	go router.Run()
	DeferCleanup(func() { Expect(router.Stop()).To(Succeed()) })
}

var _ = Describe("Book format card searches", Label("e2e"), func() {
	var (
		searches *bookSearches
		page     *rod.Page
	)

	BeforeEach(func() {
		searches = &bookSearches{}
		page = openInLocale(
			"en",
			fmt.Sprintf("/books/%d", seedBook()),
			searches.stub,
		)
	})

	It("opens the releases modal for its own format on Manual search", func() {
		visibleElement(page, "#book-formats .lucide-search").
			MustParent().
			MustClick()

		dialog := visibleElement(page, `[role="dialog"]`)
		Expect(dialog.MustText()).
			To(ContainSubstring("Manual search · Volume 1 · Ebook"))
		Eventually(searches.seen).
			WithTimeout(5 * time.Second).
			WithPolling(50 * time.Millisecond).
			Should(Equal([]string{"search?kind=ebook"}))
		Expect(page.MustElements(`[data-sonner-toast]`)).To(BeEmpty())
	})

	It("runs the automatic search for its own format on Auto search", func() {
		visibleElement(page, "#book-formats .lucide-radar").
			MustParent().
			MustClick()

		visibleElement(page, `#book-formats [data-search="auto"][aria-busy="true"]`)
		Eventually(searches.seen).
			WithTimeout(5 * time.Second).
			WithPolling(50 * time.Millisecond).
			Should(Equal([]string{"search-now?kind=ebook"}))
		Expect(page.MustElements(`[role="dialog"]`)).To(BeEmpty())
	})
})
