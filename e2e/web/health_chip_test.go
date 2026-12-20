package web

import (
	"net/http"
	"sync/atomic"
	"time"

	"github.com/go-rod/rod"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// The chip reports what /system/info measured, so with no answer from it there
// is nothing to report: neither a read still under way nor a failed one may
// show as healthy.
var _ = Describe("Top bar health chip", Label("e2e"), func() {
	It("reads unknown until /system/info answers, and its real state after", func() {
		page := newSessionPage("/")
		release := make(chan struct{})
		var failing atomic.Bool
		failing.Store(true)
		router := page.HijackRequests()
		router.MustAdd("*/api/v1/system/info", func(h *rod.Hijack) {
			if !failing.Load() {
				h.MustLoadResponse()
				return
			}
			<-release
			h.Response.Payload().ResponseCode = http.StatusInternalServerError
			h.Response.SetHeader("Content-Type", "application/json")
			h.Response.SetBody(`{"message": "stubbed failure"}`)
		})
		go router.Run()
		DeferCleanup(func() { Expect(router.Stop()).To(Succeed()) })
		page.MustNavigate(baseURL + "/")

		chip := func() (state [2]string) {
			res := page.MustEval(`() => {
				const pill = document.querySelector(".health-pill");
				if (!pill) return ["", ""];
				const cls = [...pill.classList].find((c) => c.startsWith("health-") && c !== "health-pill");
				return [cls ?? "", pill.getAttribute("title") ?? ""];
			}`).Arr()
			return [2]string{res[0].Str(), res[1].Str()}
		}
		eventually := func() AsyncAssertion {
			return Eventually(chip).
				WithTimeout(5 * time.Second).
				WithPolling(50 * time.Millisecond)
		}

		By("the request still under way")
		eventually().Should(Equal([2]string{"health-unknown", "Checking system status…"}))

		By("the request failed")
		close(release)
		eventually().Should(Equal(
			[2]string{"health-unknown", "System status could not be read"},
		))

		By("a later fetch answering")
		failing.Store(false)
		// TanStack Query refetches an errored query when the page becomes
		// visible again, which is the event it listens for.
		page.MustEval(`() => window.dispatchEvent(new Event("visibilitychange"))`)
		eventually().Should(WithTransform(
			func(s [2]string) string { return s[0] },
			BeElementOf("health-healthy", "health-degraded", "health-down"),
		))
	})
})
