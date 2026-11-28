package web

import (
	"net/http"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// Both pages save a text field on blur, and a blank value means something on
// each (telemetry off, ffmpeg looked up on the PATH), so a field that is only
// focused must send nothing.
var _ = Describe("Settings text fields saved on blur", Label("e2e"), func() {
	It("keeps the OTLP endpoint when its field is focused and left", func() {
		const endpoint = "collector.invalid:4318"
		Expect(apiDo(http.MethodPatch, "/api/v1/config/system",
			map[string]any{"otel_endpoint": endpoint}, nil)).To(Equal(http.StatusOK))
		DeferCleanup(func() {
			apiDo(
				http.MethodPatch,
				"/api/v1/config/system",
				map[string]any{"otel_endpoint": ""},
				nil,
			)
		})

		page := newSessionPage("/settings/general")
		field := page.MustElementX(
			`//span[contains(., "OTLP endpoint")]/ancestor::label[1]//input`,
		)
		Expect(field.MustProperty("value").String()).To(Equal(endpoint))
		field.MustFocus()
		field.MustBlur()

		Consistently(func() string {
			var cfg struct {
				OtelEndpoint string `json:"otel_endpoint"`
			}
			apiDo(http.MethodGet, "/api/v1/config/system", nil, &cfg)
			return cfg.OtelEndpoint
		}).WithTimeout(time.Second).WithPolling(100 * time.Millisecond).Should(Equal(endpoint))
	})

	It("keeps the ffmpeg path when its field is focused and left", func() {
		var before struct {
			Path string `json:"path"`
		}
		Expect(
			apiDo(http.MethodGet, "/api/v1/config/ffmpeg", nil, &before),
		).To(Equal(http.StatusOK))
		const path = "/opt/e2e-ffmpeg"
		Expect(apiDo(http.MethodPatch, "/api/v1/config/ffmpeg",
			map[string]any{"path": path}, nil)).To(Equal(http.StatusOK))
		DeferCleanup(func() {
			apiDo(
				http.MethodPatch,
				"/api/v1/config/ffmpeg",
				map[string]any{"path": before.Path},
				nil,
			)
		})

		page := newSessionPage("/settings/media-probe")
		field := page.MustElement(`input[placeholder="/usr/local/bin"]`)
		Expect(field.MustProperty("value").String()).To(Equal(path))
		field.MustFocus()
		field.MustBlur()

		Consistently(func() string {
			var cfg struct {
				Path string `json:"path"`
			}
			apiDo(http.MethodGet, "/api/v1/config/ffmpeg", nil, &cfg)
			return cfg.Path
		}).WithTimeout(time.Second).WithPolling(100 * time.Millisecond).Should(Equal(path))
	})
})
