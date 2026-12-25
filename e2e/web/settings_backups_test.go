package web

import (
	"net/http"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Settings backups", Label("e2e"), func() {
	type backup struct {
		Name string `json:"name"`
	}
	stored := func() []backup {
		GinkgoHelper()
		var list struct {
			Items []backup `json:"items"`
		}
		Expect(apiDo(http.MethodGet, "/api/v1/backups", nil, &list)).
			To(Equal(http.StatusOK))
		return list.Items
	}

	AfterEach(func() {
		for _, b := range stored() {
			apiDo(http.MethodDelete, "/api/v1/backups/"+b.Name, nil, nil)
		}
	})

	It("makes a backup, downloads it and deletes it", func() {
		page := newSessionPage("/settings/backups")
		page.MustElementR("p", "No backup yet")
		page.MustElementR("button", "Back up now").MustClick()
		expectToast(page, "Backup made")
		row := page.MustElementR("tbody tr", "Manual")
		Expect(stored()).To(HaveLen(1))

		wait := page.Browser().Timeout(pageBudget).MustWaitDownload()
		row.MustElementR("button", "Download").MustClick()
		Expect(string(wait()[:15])).To(Equal("SQLite format 3"))
		expectToast(page, "Download started")

		buttons := row.MustElements("button")
		buttons[len(buttons)-1].MustClick()
		page.MustElementR(`[role="menuitem"]`, "Delete").MustClick()
		dialog := page.MustElement(`[role="dialog"]`)
		Expect(dialog.MustText()).To(ContainSubstring("Delete this backup?"))
		Expect(stored()).To(HaveLen(1), "nothing goes before the confirmation")
		dialog.MustElementR("button", "^Delete$").MustClick()
		expectToast(page, "Backup deleted")
		page.MustElementR("p", "No backup yet")
		Expect(stored()).To(BeEmpty())
	})

	It("says so when the backup to download is gone", func() {
		Expect(apiDo(http.MethodPost, "/api/v1/backups", nil, nil)).
			To(Equal(http.StatusAccepted))
		Eventually(stored).WithTimeout(10 * time.Second).Should(HaveLen(1))
		page := newSessionPage("/settings/backups")
		row := page.MustElementR("tbody tr", "Manual")
		Expect(apiDo(http.MethodDelete,
			"/api/v1/backups/"+stored()[0].Name, nil, nil)).
			To(Equal(http.StatusNoContent))
		row.MustElementR("button", "Download").MustClick()
		expectToast(page, "no longer there")
	})

	It("gives the restore command with the backup's own name", func() {
		Expect(apiDo(http.MethodPost, "/api/v1/backups", nil, nil)).
			To(Equal(http.StatusAccepted))
		Eventually(stored).WithTimeout(10 * time.Second).Should(HaveLen(1))
		page := newSessionPage("/settings/backups")
		page.MustElementR("button", "See the steps").MustClick()
		Eventually(func() string {
			return strings.TrimSpace(
				page.MustElement(`[role="dialog"] code`).MustText(),
			)
		}).Should(HaveSuffix("restore " + stored()[0].Name))
	})
})
