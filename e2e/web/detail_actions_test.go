package web

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/go-rod/rod"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// heroActions are the visible buttons of a detail hero's action row, each named
// by its accessible name, with its vertical centre, how far the row overflows
// and the labels the row cuts short.
type heroActions struct {
	Names    []string  `json:"names"`
	Centres  []float64 `json:"centres"`
	Overflow float64   `json:"overflow"`
	Clipped  []string  `json:"clipped"`
}

func readHeroActions(page *rod.Page, titleID string) heroActions {
	GinkgoHelper()
	hero := page.MustElement(fmt.Sprintf(`section[aria-labelledby="%s"]`, titleID))
	return readRow(hero.MustElement("fieldset"))
}

func readRow(row *rod.Element) heroActions {
	GinkgoHelper()
	var got heroActions
	Expect(row.MustEval(`() => {
		const shown = [...this.querySelectorAll("button")].filter((b) => b.offsetWidth > 0);
		const box = this.getBoundingClientRect();
		return {
			names: shown.map((b) => b.getAttribute("aria-label") || b.innerText.trim()),
			centres: shown.map((b) => {
				const r = b.getBoundingClientRect();
				return r.top + r.height / 2;
			}),
			overflow: Math.max(...shown.map((b) => b.getBoundingClientRect().right)) - box.right,
			clipped: [...this.querySelectorAll("span.truncate")]
				.filter((l) => l.scrollWidth > l.clientWidth)
				.map((l) => l.innerText),
		};
	}`).Unmarshal(&got)).To(Succeed())
	return got
}

// expectOneLine checks the row from md up: the narrowest layout, a tablet, the
// narrowest one with the full sidebar, a desktop, and the widths where the row
// reaches the 480, 560 and 720px its labels need.
func expectOneLine(page *rod.Page, titleID string) {
	GinkgoHelper()
	for _, width := range []int{768, 820, 860, 940, 1024, 1112, 1192, 1352, 1440} {
		page.MustSetViewport(width, 900, 1, false)
		page.MustEval(`() => document.fonts.ready.then(() => true)`)
		var got heroActions
		Eventually(func(g Gomega) {
			got = readHeroActions(page, titleID)
			g.Expect(got.Names).NotTo(BeEmpty())
			for _, c := range got.Centres {
				g.Expect(c).
					To(BeNumerically("~", got.Centres[0], 1), "%dpx: %+v", width, got)
			}
			g.Expect(got.Overflow).
				To(BeNumerically("<=", 0.5), "%dpx: %+v", width, got)
			g.Expect(got.Clipped).To(BeEmpty(), "%dpx: %+v", width, got)
		}).WithTimeout(2 * time.Second).WithPolling(100 * time.Millisecond).Should(Succeed())
	}
}

// expectBookLines checks the book page's row: the monitoring controls, then
// every action on one line, the menu included. 1014 and 1240 are the two widths
// where the row reaches the 640px its labels need.
func expectBookLines(page *rod.Page) {
	GinkgoHelper()
	for _, width := range []int{768, 820, 1014, 1024, 1240, 1440} {
		page.MustSetViewport(width, 900, 1, false)
		page.MustEval(`() => document.fonts.ready.then(() => true)`)
		Eventually(func(g Gomega) {
			got := readRow(page.MustElement(`section[aria-labelledby="book-title"]`).
				MustElement(".lucide-radar").
				MustParent().MustParent().MustParent())
			g.Expect(got.Names).To(HaveLen(6), "%dpx: %+v", width, got)
			for i, c := range got.Centres {
				first := got.Centres[0]
				if i >= 2 {
					first = got.Centres[2]
				}
				g.Expect(c).To(BeNumerically("~", first, 1), "%dpx: %+v", width, got)
			}
			g.Expect(got.Overflow).
				To(BeNumerically("<=", 0.5), "%dpx: %+v", width, got)
			g.Expect(got.Clipped).To(BeEmpty(), "%dpx: %+v", width, got)
		}).WithTimeout(2 * time.Second).WithPolling(100 * time.Millisecond).Should(Succeed())
	}
}

// seedBook adds a one-volume series and returns its volume's book id.
func seedBook() uint32 {
	GinkgoHelper()
	var series struct {
		Volumes []struct {
			ID uint32 `json:"id"`
		} `json:"volumes"`
	}
	Expect(apiDo(
		http.MethodGet,
		fmt.Sprintf("/api/v1/books/series/%d", seedSeries(5450, "foundation", 1)),
		nil,
		&series,
	)).To(Equal(http.StatusOK))
	Expect(series.Volumes).To(HaveLen(1))
	return series.Volumes[0].ID
}

func openInLocale(locale, path string, setup func(*rod.Page)) *rod.Page {
	GinkgoHelper()
	page := newSessionPage("/")
	page.MustEvalOnNewDocument(fmt.Sprintf(
		`localStorage.setItem("PARAGLIDE_LOCALE", %q)`, locale))
	setup(page)
	page.MustNavigate(baseURL + path)
	return page
}

// The suite has no series provider, so the detail response is the page's only
// source for the show. It misses more episodes than most, for the count its
// automatic search carries.
func stubSeries(page *rod.Page) { stubSeriesWith(page, nil, 0) }

// stubSeriesWith is stubSeries with an automatic search to answer and a file on
// the season's first episodes.
func stubSeriesWith(page *rod.Page, search *searchStub, files int) {
	GinkgoHelper()
	episodes := make([]string, 154)
	for i := range episodes {
		state := `"status": "wanted"`
		if i < files {
			state = `"status": "available", "size": 1000000`
		}
		episodes[i] = fmt.Sprintf(
			`{"id": %d, "number": %d, "monitored": true, "air_date": "2007-01-01", %s}`,
			i+1,
			i+1,
			state,
		)
	}
	router := page.HijackRequests()
	if search != nil {
		search.route(router)
	}
	router.MustAdd("*/api/v1/series/1", func(h *rod.Hijack) {
		h.Response.SetHeader("Content-Type", "application/json")
		h.Response.SetBody(`{
			"id": 1, "title": "Stub Show", "year": 2007, "series_status": "ended",
			"type": "standard", "monitored": true, "tvdb_id": 1,
			"total_seasons": 1, "have_episodes": 0, "total_episodes": 154,
			"wanted_episodes": 154, "cast": [], "crew": [],
			"seasons": [{"number": 1, "monitored": true, "total": 154,
				"available": 0, "missing": 154, "episodes": [` + strings.Join(episodes, ",") + `]}]
		}`)
	})
	go router.Run()
	DeferCleanup(func() { Expect(router.Stop()).To(Succeed()) })
}

var _ = Describe("Detail hero actions", Label("e2e"), func() {
	DescribeTable("stay on one line on the movie page",
		func(locale string) {
			id := seedMovie()
			page := openInLocale(
				locale,
				fmt.Sprintf("/movies/%d", id),
				func(*rod.Page) {},
			)
			expectOneLine(page, "movie-title")
		},
		Entry("in English", "en"),
		Entry("in French", "fr"),
	)

	DescribeTable("stay on one line on the series page",
		func(locale string) {
			page := openInLocale(locale, "/series/1", stubSeries)
			expectOneLine(page, "series-title")
		},
		Entry("in English", "en"),
		Entry("in French", "fr"),
	)

	// The running label is the row's longest.
	DescribeTable("stay on one line while the automatic search runs",
		func(locale string) {
			page := openInLocale(locale, "/series/1", func(page *rod.Page) {
				stubSeriesWith(
					page,
					&searchStub{path: "*/api/v1/series/1/search"},
					0,
				)
			})
			visibleElement(page, `[data-search="auto"]`).MustClick()
			visibleElement(page, `[data-search="auto"][aria-busy="true"]`)
			expectOneLine(page, "series-title")
		},
		Entry("in English", "en"),
		Entry("in French", "fr"),
	)

	DescribeTable("keep a season's actions beside its title",
		func(files int, names []string) {
			page := openInLocale(
				"fr",
				"/series/1?tab=episodes",
				func(page *rod.Page) {
					stubSeriesWith(page, nil, files)
				},
			)
			for _, width := range []int{768, 820, 1024, 1440} {
				By(fmt.Sprintf("at %dpx", width))
				page.MustSetViewport(width, 900, 1, false)
				visibleElement(page, "[data-season-row]")
				var row struct {
					Names  []string
					Beside bool
					Fits   bool
				}
				Expect(page.MustEval(`() => {
					const row = document.querySelector("[data-season-row]");
					const box = row.getBoundingClientRect();
					const title = row.querySelector("h2").parentElement.getBoundingClientRect();
					const actions = [...row.lastElementChild.querySelectorAll("button")];
					const boxes = actions.map((b) => b.getBoundingClientRect());
					return {
						Names: actions.map((b) => b.getAttribute("aria-label")),
						Beside: boxes.every((b) =>
							b.left >= title.right && b.top < title.bottom && b.bottom > title.top),
						Fits: boxes.every((b) => b.right <= box.right + 1) &&
							actions.every((b) => b.scrollWidth <= b.clientWidth),
					};
				}`).Unmarshal(&row)).To(Succeed())
				Expect(row.Names).To(Equal(names))
				Expect(row.Beside).To(BeTrue(), "an action left the title's line")
				Expect(row.Fits).To(BeTrue(), "an action overflows")
			}
		},
		Entry("with no file", 0, []string{"Recherche manuelle…"}),
		Entry("with files to delete", 12,
			[]string{"Recherche manuelle…", "Supprimer les fichiers"}),
	)

	// The table lives in a pane beside the seasons, far narrower than the
	// screen, and a file adds a third action to its row.
	DescribeTable("keep an episode's actions inside the table",
		func(locale string, files int) {
			page := openInLocale(
				locale,
				"/series/1?tab=episodes",
				func(page *rod.Page) { stubSeriesWith(page, nil, files) },
			)
			actions := 2
			if files > 0 {
				actions = 3
			}
			for _, width := range []int{768, 820, 1024, 1280, 1440} {
				By(fmt.Sprintf("at %dpx", width))
				page.MustSetViewport(width, 900, 1, false)
				visibleElement(page, "table")
				var table struct {
					Overflow int
					Actions  int
					Reached  int
					Status   bool
				}
				Expect(page.MustEval(`() => {
					const table = [...document.querySelectorAll("table")].find((t) => t.offsetWidth);
					const frame = table.parentElement;
					const row = table.tBodies[0].rows[0];
					row.scrollIntoView({ block: "center" });
					const buttons = [...row.lastElementChild.querySelectorAll("button")];
					return {
						Overflow: frame.scrollWidth - frame.clientWidth,
						Actions: buttons.length,
						Reached: buttons.filter((b) => {
							const r = b.getBoundingClientRect();
							return [r.left + 2, r.right - 2].every((x) =>
								b.contains(document.elementFromPoint(x, r.top + r.height / 2)));
						}).length,
						Status: [...row.querySelectorAll(".pill")].filter((p) => p.offsetWidth).length === 1,
					};
				}`).Unmarshal(&table)).To(Succeed())
				Expect(table.Overflow).To(BeZero(), "the table scrolls sideways")
				Expect(table.Actions).To(Equal(actions))
				Expect(table.Reached).To(Equal(actions), "an action is out of reach")
				Expect(table.Status).To(BeTrue(), "the status shows once")
			}
		},
		Entry("in English, with no file", "en", 0),
		Entry("in English, with files", "en", 12),
		Entry("in French, with no file", "fr", 0),
		Entry("in French, with files", "fr", 12),
	)

	DescribeTable("stay on their line on the book page",
		func(locale string) {
			page := openInLocale(
				locale,
				fmt.Sprintf("/books/%d", seedBook()),
				func(*rod.Page) {},
			)
			expectBookLines(page)
		},
		Entry("in English", "en"),
		Entry("in French", "fr"),
	)

	It("come in one order: monitor, play, both searches, menu", func() {
		id := seedMovie()
		movie := openInLocale(
			"en",
			fmt.Sprintf("/movies/%d", id),
			func(*rod.Page) {},
		)
		series := openInLocale("en", "/series/1", stubSeries)

		m := readHeroActions(movie, "movie-title").Names
		s := readHeroActions(series, "series-title").Names
		Expect(m).To(HaveLen(5))
		Expect(s).To(HaveLen(6))
		Expect(m[0]).To(ContainSubstring("onitor"))
		Expect(m[1:4]).To(Equal(
			[]string{"Play on", "Auto search", "Manual search…"}))
		// The series bookmark carries its presets chevron beside it.
		Expect(s[0]).To(ContainSubstring("onitor"))
		Expect(s[2:5]).To(Equal(
			[]string{"Play on", "Auto search · 154 wanted", "Manual search…"}))
		Expect(m[4]).To(Equal(s[5]))
	})
})
