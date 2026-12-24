package web

import (
	"context"
	"net/url"
	"strconv"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/input"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/e2e/fakes"
	"github.com/datahearth/streamline/internal/config"
)

// recordWatchers keeps the page's live CloseWatchers, so a spec can ask the
// topmost one to close as Android's Back does.
const recordWatchers = `(() => {
	const Native = window.CloseWatcher;
	const live = (window.liveWatchers = []);
	window.CloseWatcher = class extends Native {
		constructor() { super(); live.push(this); }
		destroy() { live.splice(live.indexOf(this) >>> 0, 1); super.destroy(); }
	};
})()`

var _ = Describe("Settings download clients", Label("e2e"), func() {
	const (
		name    = "Folder check"
		title   = "Connected, but Streamline won't find new downloads"
		savedTo = "/mnt/user/appdata/binhex-qbittorrentvpn/downloads/complete/" +
			"private-trackers/streamline_automatic_grabs_2026"
	)
	// stillThere is long enough for a layer closing by mistake to be gone.
	const stillThere = 500 * time.Millisecond
	var downloads string

	// register saves a client for a fake that puts its downloads in savePath.
	register := func(savePath string) {
		GinkgoHelper()
		downloads = GinkgoT().TempDir()
		qb := fakes.NewQBittorrent()
		qb.SavePath = savePath
		u, err := url.Parse(qb.URL)
		Expect(err).NotTo(HaveOccurred())
		port, err := strconv.ParseUint(u.Port(), 10, 16)
		Expect(err).NotTo(HaveOccurred())
		previous := config.Get().Library.DownloadPath
		Expect(config.Update(context.Background(), func(c *config.Config) error {
			c.Library.DownloadPath = downloads
			c.DownloadClients = append(c.DownloadClients, config.DownloadClientEntry{
				Name: name, ClientType: "qbittorrent", AuthMethod: "password",
				Host: u.Hostname(), Port: uint16(port),
				Username: fakes.QBUsername, Password: fakes.QBPassword,
			})
			return nil
		})).To(Succeed())
		DeferCleanup(func() {
			Expect(config.DeleteDownloadClient(context.Background(), name)).
				To(Succeed())
			Expect(config.Update(context.Background(), func(c *config.Config) error {
				c.Library.DownloadPath = previous
				return nil
			})).To(Succeed())
		})
	}
	open := func(width int) *rod.Page {
		GinkgoHelper()
		page := newSessionPage("/")
		page.MustSetViewport(width, 844, 1, width < 768)
		page.MustEvalOnNewDocument(recordWatchers)
		page.MustNavigate(baseURL + "/settings/download-clients")
		page.MustElement(`button[aria-label="Edit ` + name + `"]`)
		return page
	}
	testInList := func(page *rod.Page) {
		button := page.MustElementR("button", "^Test connection$")
		// Clear of the phone's bottom navigation, which would cover it.
		button.MustEval(`() => this.scrollIntoView({block: "center"})`)
		button.MustClick()
	}
	testInForm := func(page *rod.Page) {
		page.MustElement(`button[aria-label="Edit ` + name + `"]`).MustClick()
		page.MustElement("#download-client-form")
		page.MustElementR("[role=dialog] button", "Test connection").MustClick()
	}
	expectPaths := func(el *rod.Element) {
		GinkgoHelper()
		Expect(el.MustText()).To(And(
			ContainSubstring("Manual torrent management"),
			ContainSubstring(savedTo),
			ContainSubstring("no mapping applies"),
			ContainSubstring(downloads),
		))
	}
	hasForm := func(page *rod.Page) func() bool {
		return func() bool { return page.MustHas("#download-client-form") }
	}
	const sheet = `[role=dialog][aria-label="` + title + `"]`
	hasSheet := func(page *rod.Page) func() bool {
		return func() bool { return page.MustHas(sheet) }
	}

	It("warns under the form's test on a desktop", func() {
		register(savedTo)
		page := open(1440)
		testInForm(page)
		expectPaths(page.MustElementR("[role=dialog] [role=status]", title))
		page.MustElementR("[role=dialog] span", "Check the folder")
		Expect(hasSheet(page)()).To(BeFalse())
	})

	It("opens the form on the warning from the list on a desktop", func() {
		register(savedTo)
		page := open(1440)
		testInList(page)
		page.MustElementR("span", "/^check folder$/i")
		expectToast(page, title)
		page.MustElementR("[data-sonner-toast] button", "^Details$").MustClick()
		page.MustElement("#download-client-form")
		expectPaths(page.MustElementR("[role=dialog] [role=status]", title))
	})

	It("says nothing when the downloads land where Streamline looks", func() {
		register("")
		page := open(1440)
		testInList(page)
		expectToast(page, "Connection succeeded")
		page.MustElementR("span", "/^connection ok$/i")
	})

	It("keeps the full warning in the form on a tablet", func() {
		register(savedTo)
		page := open(820)
		testInForm(page)
		expectPaths(page.MustElementR("[role=dialog] [role=status]", title))
	})

	It("shows one line in a phone's form, and the rest in a sheet", func() {
		register(savedTo)
		page := open(390)
		testInForm(page)
		line := page.MustElementR("button", "Connected, check the folder")
		Expect(line.MustShape().Box().Height).To(BeNumerically(">=", 44))
		Expect(hasSheet(page)()).To(BeFalse())

		line.MustClick()
		expectPaths(page.MustElement(sheet))
		Expect(page.MustEval(`(s) => {
			const el = document.querySelector(s);
			return [...el.querySelectorAll("*")]
				.every((n) => n.getBoundingClientRect().right <= innerWidth);
		}`, sheet).Bool()).To(BeTrue(), "a path runs past the sheet")

		By("closing only the sheet on Escape")
		page.Keyboard.MustType(input.Escape)
		Eventually(hasSheet(page)).Should(BeFalse())
		Consistently(hasForm(page)).WithTimeout(stillThere).Should(BeTrue())

		By("closing only the sheet on Back")
		page.MustElementR("button", "Connected, check the folder").MustClick()
		page.MustElement(sheet)
		page.MustEval(`() => window.liveWatchers.at(-1).requestClose()`)
		Eventually(hasSheet(page)).Should(BeFalse())
		Consistently(hasForm(page)).WithTimeout(stillThere).Should(BeTrue())

		By("closing the form on the next Escape")
		page.Keyboard.MustType(input.Escape)
		Eventually(hasForm(page)).Should(BeFalse())
	})

	It("opens the sheet over a phone's list, not the form", func() {
		register(savedTo)
		page := open(390)
		testInList(page)
		expectToast(page, title)
		page.MustElementR("[data-sonner-toast] button", "^Details$").MustClick()
		expectPaths(page.MustElement(sheet))
		Expect(hasForm(page)()).To(BeFalse())
	})
})
