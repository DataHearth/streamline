package web

import (
	"encoding/json"
	"maps"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/input"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// The pill and its panel report what /system/info measured
// (lib/system-health.svelte.ts). The answer is stubbed: a full disk or a
// missing volume cannot be asked of the machine running the suite.
var _ = Describe("System health", Label("e2e"), func() {
	const action = "health-action"

	// disk is a DiskUsage whose free space tells two volumes apart.
	disk := func(kind string, pct int, freeBytes int64) map[string]any {
		return map[string]any{
			"kind": kind, "pct": pct, "free_bytes": freeBytes,
			"used": "46.6 GiB", "total": "50.0 GiB", "free": "3.4 GiB",
		}
	}
	// answer is a /system/info with nothing wrong, https included, under over.
	answer := func(over map[string]any) map[string]any {
		info := map[string]any{
			"public_url": "https://media.example.org",
			"https_warn": false,
			"auth_mode":  "local",
			"data_dir":   "/data",
			"db_path":    "/data/streamline.db",
			"version":    "dev",
			"go_version": "go",
			"go_os_arch": "linux/amd64",
			"data_usage": disk("ok", 10, 1<<40),
			"db_usage":   disk("ok", 10, 1<<40),
		}
		maps.Copy(info, over)
		return info
	}
	everything := answer(map[string]any{
		"public_url":          "http://192.168.1.20:8080",
		"https_warn":          true,
		"ffmpeg_warn":         true,
		"hardcover_auth_warn": true,
		"data_usage":          disk("err", 93, 3<<30),
		"db_usage":            disk("err", 93, 3<<30+4096),
		"library_offline": []map[string]any{{
			"root": "series", "path": "/mnt/media/series",
			"tracked": 12, "reason": "path_missing",
		}},
	})

	// open serves info as every /system/info answer of a page at width.
	open := func(width int, info map[string]any) *rod.Page {
		GinkgoHelper()
		body, err := json.Marshal(info)
		Expect(err).NotTo(HaveOccurred())
		page := newSessionPage("/")
		router := page.HijackRequests()
		router.MustAdd("*/api/v1/system/info", func(h *rod.Hijack) {
			h.Response.SetHeader("Content-Type", "application/json")
			h.Response.SetBody(body)
		})
		go router.Run()
		DeferCleanup(func() { Expect(router.Stop()).To(Succeed()) })
		page.MustSetViewport(width, 900, 1, width < 768)
		page.MustNavigate(baseURL + "/")
		return page
	}
	// pill is the state class and the accessible name.
	pill := func(page *rod.Page) func() [2]string {
		return func() [2]string {
			res := page.MustEval(`() => {
				const pill = document.querySelector(".health-pill");
				if (!pill) return ["", ""];
				const cls = [...pill.classList].find((c) => c.startsWith("health-") && c !== "health-pill");
				return [cls ?? "", pill.getAttribute("aria-label") ?? ""];
			}`).Arr()
			return [2]string{res[0].Str(), res[1].Str()}
		}
	}
	eventually := func(f any) AsyncAssertion {
		return Eventually(f).
			WithTimeout(5 * time.Second).
			WithPolling(50 * time.Millisecond)
	}
	// texts is the trimmed text of every match, in document order.
	texts := func(page *rod.Page, selector string) func() []string {
		return func() []string {
			found := page.MustEval(`(s) => [...document.querySelectorAll(s)]
				.map((e) => e.textContent.trim())`, selector).Arr()
			out := make([]string, 0, len(found))
			for _, v := range found {
				out = append(out, v.Str())
			}
			return out
		}
	}
	const dialog = `[role=dialog][aria-label="System status"]`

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

		By("the request still under way")
		eventually(pill(page)).Should(Equal(
			[2]string{"health-unknown", "System status: Unknown"},
		))
		page.MustElement(".health-pill").MustClick()
		eventually(texts(page, dialog)).Should(ConsistOf(
			ContainSubstring("Checking system status…"),
		))

		By("the request failed")
		close(release)
		eventually(texts(page, dialog)).Should(ConsistOf(And(
			ContainSubstring("System status could not be read"),
			ContainSubstring("Last tried at"),
		)))
		Expect(pill(page)()[0]).To(Equal("health-unknown"))

		By("checking again from the panel")
		failing.Store(false)
		page.MustElementR(dialog+" button", "Check again").MustClick()
		eventually(func() string { return pill(page)()[0] }).Should(
			BeElementOf("health-ok", "health-attention", action),
		)
		eventually(
			texts(page, dialog),
		).Should(ConsistOf(ContainSubstring("Checked just now")))
	})

	It(
		"lists every cause, the most serious first, each with its settings page",
		func() {
			page := open(1440, everything)
			eventually(pill(page)).Should(Equal(
				[2]string{action, "System status: Action required · 4 causes"},
			))
			Expect(
				page.MustElement(".health-pill").
					MustProperty("textContent").
					String(),
			).
				To(MatchRegexp(`Action required\s*· 4`))

			page.MustElement(".health-pill").MustClick()
			eventually(texts(page, dialog+" h3")).Should(Equal(
				[]string{"Action required", "Needs attention", "Good to know"},
			))
			Expect(texts(page, dialog+" li p:first-child")()).To(Equal([]string{
				"The data disk is 93% full",
				"The series library is offline",
				"ffprobe was not found",
				"Hardcover rejects the API key",
				"Public address without HTTPS",
			}))
			Expect(texts(page, dialog+" li a")()).To(Equal([]string{
				"Settings › General",
				"Settings › Library",
				"Settings › Media probe",
				"Settings › Metadata",
				"Settings › General",
			}))

			By("following a link closes the panel")
			page.MustElement(dialog + ` a[href="/settings/library"]`).MustClick()
			expectPath(page, "/settings/library")
			eventually(texts(page, dialog)).Should(BeEmpty())
		},
	)

	It("gives the database its own line on another volume", func() {
		page := open(
			1440,
			answer(map[string]any{"db_usage": disk("warn", 75, 12<<30)}),
		)
		eventually(pill(page)).Should(Equal(
			[2]string{
				"health-attention",
				"System status: Needs attention · 1 cause",
			},
		))
		page.MustElement(".health-pill").MustClick()
		eventually(texts(page, dialog+" li p:first-child")).Should(Equal(
			[]string{"The database disk is 75% full"},
		))
	})

	It("stays green without HTTPS, which the panel mentions", func() {
		page := open(1440, answer(map[string]any{
			"public_url": "http://192.168.1.20:8080", "https_warn": true,
		}))
		eventually(
			pill(page),
		).Should(Equal([2]string{"health-ok", "System status: Healthy"}))
		page.MustElement(".health-pill").MustClick()
		eventually(texts(page, dialog+" h3")).Should(Equal([]string{"Good to know"}))
	})

	It("opens and closes from the keyboard, giving the focus back", func() {
		page := open(1440, answer(nil))
		eventually(
			pill(page),
		).Should(Equal([2]string{"health-ok", "System status: Healthy"}))
		focused := func() string {
			return page.MustEval(`() => document.activeElement.getAttribute("aria-label") ?? ""`).
				Str()
		}

		page.MustElement(".health-pill").MustFocus()
		page.Keyboard.MustType(input.Enter)
		eventually(focused).Should(Equal("System status"))
		Expect(
			texts(page, dialog)(),
		).To(ConsistOf(And(
			ContainSubstring("Nothing to report"),
			ContainSubstring("No problem detected."),
		)))

		page.Keyboard.MustType(input.Escape)
		eventually(texts(page, dialog)).Should(BeEmpty())
		Expect(focused()).To(Equal("System status: Healthy"))
	})

	It("shows on a phone as a dot on More and a line in its menu", func() {
		page := open(390, everything)
		more := page.MustElement(
			`button[aria-label="More destinations, system status: Action required · 4 causes"]`,
		)
		Expect(more.MustHas(".health-dot")).To(BeTrue())
		more.MustClick()
		page.MustElementR("[role=dialog] button", `System status\s*Action required · 4 causes`).
			MustClick()
		eventually(texts(page, dialog+" h3")).Should(HaveLen(3))
		eventually(texts(page, "[role=dialog]")).Should(HaveLen(1))
		Expect(
			page.MustEval(`() => document.activeElement.textContent.trim()`).Str(),
		).
			To(Equal("System status"))
	})
})
