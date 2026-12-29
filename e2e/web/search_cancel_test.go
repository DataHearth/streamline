package web

import (
	"github.com/go-rod/rod"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Library search", Label("e2e"), func() {
	It("cancels the search for a word still being typed", func() {
		page := openInLocale("en", "/search", func(page *rod.Page) {
			// The people search never answers, as on a slow disk.
			page.MustEvalOnNewDocument(`
				window.asked = [];
				window.cancelled = [];
				const real = window.fetch;
				window.fetch = (input, init) => {
					const url = new URL(input.url ?? input, location.href);
					if (url.pathname !== "/api/v1/people") return real(input, init);
					const word = url.searchParams.get("query");
					window.asked.push(word);
					return new Promise((_, reject) => {
						init?.signal?.addEventListener("abort", () => {
							window.cancelled.push(word);
							reject(init.signal.reason);
						});
					});
				};`)
		})
		words := func(list string) func() []string {
			return func() []string {
				var out []string
				Expect(
					page.MustEval("() => window." + list).Unmarshal(&out),
				).To(Succeed())
				return out
			}
		}

		field := visibleElement(page, "input.search-input")
		field.MustInput("al")
		Eventually(words("asked")).Should(Equal([]string{"al"}))
		field.MustInput("p")
		Eventually(words("asked")).Should(Equal([]string{"al", "alp"}))
		Eventually(words("cancelled")).Should(Equal([]string{"al"}))
	})
})
