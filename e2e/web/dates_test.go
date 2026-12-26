package web

import (
	"fmt"
	"time"

	"github.com/go-rod/rod"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Relative dates", Label("e2e"), func() {
	// The first minute of yesterday and the last one of the day before: elapsed
	// hours rounded to days get the first wrong from noon on and the second wrong
	// until noon, so the spec tells the two ways apart at any time of day.
	DescribeTable("name the day on the calendar",
		func(locale, yesterday, dayBefore string) {
			midnight := func(days int) time.Time {
				y, m, d := time.Now().Date()
				return time.Date(y, m, d+days, 0, 0, 0, 0, time.Local)
			}
			first := midnight(-1).Add(time.Minute).UTC().Format(time.RFC3339)
			last := midnight(-1).Add(-time.Minute).UTC().Format(time.RFC3339)
			// Two types: a run of one type folds into a single row.
			event := func(id int, kind, at string) string {
				return fmt.Sprintf(
					`{"id": %d, "type": %q, "created_at": %q, "payload": {}}`,
					id, kind, at)
			}

			page := openInLocale(
				locale,
				fmt.Sprintf("/movies/%d?tab=history", seedMovie()),
				func(page *rod.Page) {
					router := page.HijackRequests()
					router.MustAdd("*/api/v1/activity?*", func(h *rod.Hijack) {
						h.Response.SetHeader("Content-Type", "application/json")
						h.Response.SetBody(
							`{"events": [` + event(2, "grabbed", first) + `,` +
								event(1, "added", last) + `], "next_cursor": null}`,
						)
					})
					go router.Run()
					DeferCleanup(func() { Expect(router.Stop()).To(Succeed()) })
				},
			)

			text := func(at string) string {
				return visibleElement(
					page, fmt.Sprintf(`time[datetime=%q]`, at)).MustText()
			}
			Expect(text(first)).To(Equal(yesterday))
			Expect(text(last)).To(Equal(dayBefore))
		},
		Entry("in English", "en", "yesterday", "2 days ago"),
		Entry("in French", "fr", "hier", "avant-hier"),
	)
})
