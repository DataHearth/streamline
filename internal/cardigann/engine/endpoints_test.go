package engine

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/internal/cardigann"
	"github.com/datahearth/streamline/internal/testutil/cardiganntest"
)

var _ = Describe("Endpoints", Label("unit", "cardigann"), func() {
	hosts := func(def *cardigann.Definition, settings map[string]string) []string {
		GinkgoHelper()
		urls, err := Endpoints(def, "", settings)
		Expect(err).NotTo(HaveOccurred())
		out := make([]string, len(urls))
		for i, u := range urls {
			out[i] = u.Scheme + "://" + u.Host
		}
		return out
	}
	searching := func(paths ...string) *cardigann.Definition {
		api := cardigann.Str("api.example")
		def := &cardigann.Definition{
			ID: "x", Links: []string{"https://site.example/"},
			Settings: []cardigann.Setting{
				{Name: "apiurl", Type: "text", Default: &api},
			},
		}
		for _, p := range paths {
			def.Search.Paths = append(
				def.Search.Paths, cardigann.SearchPath{Path: p},
			)
		}
		return def
	}

	It("names the site and the API an upstream definition searches", func() {
		def := cardiganntest.Definition("yts")
		Expect(hosts(def, nil)).To(Equal(
			[]string{"https://yts.gg", "https://movies-api.accel.li"}))
		Expect(hosts(def, map[string]string{"apiurl": "api.example"})).To(Equal(
			[]string{"https://yts.gg", "https://api.example"}))
		Expect(hosts(def, map[string]string{"apiurl": "yts.gg"})).To(Equal(
			[]string{"https://yts.gg"}))
	})

	DescribeTable("reads the host of each search path",
		func(path string, want ...string) {
			Expect(hosts(searching(path), nil)).
				To(Equal(append([]string{"https://site.example"}, want...)))
		},
		Entry("a relative path stays on the site", "browse.php?q={{ .Keywords }}"),
		Entry("a host from a setting",
			"https://{{ .Config.apiurl }}/search", "https://api.example"),
		Entry(
			"a host named only when a keyword is searched",
			"{{ if .Keywords }}https://{{ .Config.apiurl }}/s{{ else }}browse{{ end }}",
			"https://api.example",
		),
		Entry("another port of the site", "https://site.example:8443/api",
			"https://site.example:8443"),
	)

	It("keeps the site when a path or a setting does not read", func() {
		def := searching("https://{{ .Config.apiurl }}/s", "https://{{ nope }}/s")
		Expect(hosts(def, nil)).To(Equal(
			[]string{"https://site.example", "https://api.example"}))
		Expect(hosts(def, map[string]string{"unknown": "1"})).To(Equal(
			[]string{"https://site.example"}))
	})
})
