package web

import (
	"fmt"

	"github.com/go-rod/rod"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/e2e/apptest"
	"github.com/datahearth/streamline/e2e/fakes"
)

var _ = Describe("Shell navigation", Label("e2e"), func() {
	It("renders the app shell for an authenticated admin", func() {
		page := newSessionPage("/")
		sidebar := visibleElement(page, `aside[aria-label="Primary navigation"]`)
		Expect(page.MustElementR("h1", "^Dashboard$").MustText()).
			To(Equal("Dashboard"))
		// The identity block shows the display name when one is set, so assert
		// on the role line — it doesn't move when a profile spec edits the name.
		Expect(sidebar.MustElement(`a[aria-label="Account settings"]`).MustText()).
			To(MatchRegexp(`(?i)admin`))
		// Settings is admin-only, so its presence proves the claims hydrated.
		sidebar.MustElement(`a[href="/settings"]`)
		page.MustElement(`button[aria-label="Sign out"]`)
	})

	It("walks the sidebar through every primary section", func() {
		page := newSessionPage("/")
		page.MustElement(`aside[aria-label="Primary navigation"]`)
		// Operations' routes are each their own top-level row, so every link
		// below is in the DOM from the first render. Torrents and Transcoding
		// are not: each is listed only while its feature is on, and this app
		// has no builtin client and transcoding off — asserted after the walk.
		for _, section := range []struct{ href, heading string }{
			{"/movies", "Movies"},
			{"/series", "Series"},
			{"/activity", "Queue & History"},
			{"/calendar", "Calendar"},
			{"/requests", "Requests"},
			{"/", "Dashboard"},
		} {
			By("navigating to " + section.href)
			// Per-hop budget: six hops each allowing expectPath its own 5s of
			// polling would otherwise overrun the whole-spec deadline, turning a
			// path mismatch into an unhelpful context-deadline error.
			page = page.CancelTimeout().Timeout(pageBudget)
			page.MustElement(fmt.Sprintf(
				`aside[aria-label="Primary navigation"] a[href=%q]`, section.href,
			)).MustClick()
			Expect(page.MustElementR("h1", "^"+section.heading+"$").MustText()).
				To(Equal(section.heading))
			expectPath(page, section.href)
			// The highlight has to follow the route. A nav that derives "current"
			// from a non-reactive source keeps lighting up the page it was left
			// on, so assert exactly one link claims it and that it's this one.
			// Scoped to the visible sidebar: the tablet rail is a second copy of
			// the same nav and marks its own current link.
			current := visibleElements(
				page,
				`aside[aria-label="Primary navigation"] a[aria-current="page"]`,
			)
			Expect(current).To(HaveLen(1))
			Expect(*current[0].MustAttribute("href")).To(Equal(section.href))
		}

		By("leaving out the features that are off")
		// The nav treats both as off until its config queries answer, so an
		// empty match on the first render would prove nothing. After the walk
		// those queries (fired at mount, no retry) have long since settled, and
		// MustElements does not wait, so empty here means hidden.
		for _, href := range []string{"/torrents", "/transcoding"} {
			Expect(page.MustElements(fmt.Sprintf(
				`aside[aria-label="Primary navigation"] a[href=%q]`, href,
			))).To(BeEmpty(), href)
		}
	})

	// The sidebar leaves it out while transcoding is off, so the walk above
	// never opens it.
	It("renders the transcoding page", func() {
		page := newSessionPage("/transcoding")
		page.MustElementR("main", "Disabled in config")
	})

	It("opens settings from the sidebar and lands on general", func() {
		page := newSessionPage("/")
		page.MustElement(
			`aside[aria-label="Primary navigation"] a[href="/settings"]`,
		).MustClick()
		Expect(page.MustElementR("h1", "^General$").MustText()).To(Equal("General"))
		Expect(page.MustElement(`nav[aria-label=Breadcrumb]`).MustText()).
			To(ContainSubstring("Settings"))
		Expect(page.MustElement(`aside[aria-label="Settings sections"]`).MustText()).
			To(ContainSubstring("Quality profiles"))
		expectPath(page, "/settings/general")
	})

	It("opens the account page from the sidebar identity link", func() {
		page := newSessionPage("/")
		page.MustElement(`a[aria-label="Account settings"]`).MustClick()
		Expect(page.MustElementR("h3", "^Profile$").MustText()).To(Equal("Profile"))
		Expect(page.MustElement(`main`).MustText()).
			To(ContainSubstring(apptest.AdminEmail))
		expectPath(page, "/account")
	})

	It("renders the client-side 404 for an unknown path", func() {
		page := newSessionPage("/no-such-page")
		Expect(page.MustElementR("h1", "Off the grid").MustText()).
			To(ContainSubstring("Off the grid"))
		body := page.MustElement(`main`).MustText()
		Expect(body).To(ContainSubstring("/no-such-page"))
		Expect(body).To(ContainSubstring("Back to dashboard"))
	})
})

var _ = Describe("Document title", Label("e2e"), func() {
	title := func(page *rod.Page) func() string {
		return func() string { return page.MustInfo().Title }
	}

	It("names the section, then the settings page, as the route changes", func() {
		page := newSessionPage("/calendar")
		Eventually(title(page)).Should(Equal("Calendar · Streamline"))

		page.MustElement(
			`aside[aria-label="Primary navigation"] a[href="/activity"]`,
		).MustClick()
		Eventually(title(page)).Should(Equal("Queue & History · Streamline"))

		page = newSessionPage("/settings/library")
		Eventually(title(page)).Should(Equal("Settings › Library · Streamline"))
	})

	It("names the record on a detail page", func() {
		id := seedMovie()
		page := newSessionPage(fmt.Sprintf("/movies/%d", id))
		Eventually(title(page)).Should(Equal(fakes.MovieTitle + " · Streamline"))
	})

	It("claims a record's title without re-running its own effect", func() {
		id := seedMovie()
		page := newSessionPage("/")
		// Svelte breaks the loop off by throwing effect_update_depth_exceeded,
		// and the title is right all the same.
		page.MustEvalOnNewDocument(`window.pageErrors = [];
			addEventListener("error", (e) => pageErrors.push(e.message));
			addEventListener("unhandledrejection", (e) => pageErrors.push(String(e.reason)));`)
		pageErrors := func() []string {
			var out []string
			Expect(
				page.MustEval(`() => window.pageErrors`).Unmarshal(&out),
			).To(Succeed())
			return out
		}

		for _, path := range []string{fmt.Sprintf("/movies/%d", id), "/search?q=fake"} {
			By("opening " + path)
			page = page.CancelTimeout().Timeout(pageBudget)
			page.MustNavigate(baseURL + path)
			Eventually(title(page)).Should(HaveSuffix(" · Streamline"))
			Consistently(pageErrors, "1s").Should(BeEmpty())
		}
	})
})
