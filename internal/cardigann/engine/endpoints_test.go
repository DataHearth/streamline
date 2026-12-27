package engine

import (
	"net/url"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/internal/cardigann"
)

var _ = Describe("Endpoints", Label("unit", "cardigann"), func() {
	setting := func(name, value string) cardigann.Setting {
		v := cardigann.Str(value)
		return cardigann.Setting{Name: name, Type: "text", Default: &v}
	}
	hosts := func(def *cardigann.Definition, settings map[string]string) []string {
		urls, err := Endpoints(def, "", settings)
		Expect(err).NotTo(HaveOccurred())
		out := make([]string, len(urls))
		for i, u := range urls {
			out[i] = u.Host
		}
		return out
	}
	searching := func(path string) *cardigann.Definition {
		return &cardigann.Definition{
			ID: "x", Links: []string{"https://site.example/"},
			Settings: []cardigann.Setting{
				setting("a", "a.example"), setting("b", "b.example"),
				setting("on", "1"), setting("off", ""),
				setting("url", "https://url.example"),
			},
			Search: cardigann.Search{
				Paths: []cardigann.SearchPath{{Path: path}},
			},
		}
	}

	DescribeTable(
		"reads every host a search path can come to",
		func(path string, want ...string) {
			Expect(hosts(searching(path), nil)).
				To(ConsistOf(append([]string{"site.example"}, want...)))
		},
		Entry("a relative path", "browse.php"),
		Entry("a plain one", "https://{{ .Config.a }}/s", "a.example"),
		Entry(
			"behind an else if",
			"{{ if .Query.IMDBID }}x{{ else if .Keywords }}https://{{ .Config.a }}/s"+
				"{{ else }}https://{{ .Config.b }}/s{{ end }}",
			"a.example",
			"b.example",
		),
		Entry(
			"behind a comparison",
			`{{ if eq .Query.Type "movie" }}https://{{ .Config.a }}/s{{ else }}x{{ end }}`,
			"a.example",
		),
		Entry(
			"behind a negated term",
			"https://{{ if not .Keywords }}{{ .Config.a }}{{ else }}{{ .Config.b }}{{ end }}/",
			"a.example",
			"b.example",
		),
		Entry(
			"a setting that chooses it",
			"https://{{ if .Config.off }}{{ .Config.a }}{{ else }}{{ .Config.b }}{{ end }}/",
			"b.example",
		),
		Entry(
			"a search inside a setting's choice",
			"{{ if .Config.on }}{{ if .Keywords }}https://{{ .Config.a }}/{{ else }}x{{ end }}"+
				"{{ else }}https://{{ .Config.b }}/{{ end }}",
			"a.example",
		),
		Entry(
			"on a search the settings rule out",
			"{{ if and .Config.off .Keywords }}https://{{ .Config.a }}/{{ else }}x{{ end }}",
		),
		Entry(
			"on a search the settings allow",
			"{{ if and .Config.on (or .Config.off .Keywords) }}https://{{ .Config.a }}/{{ else }}x{{ end }}",
			"a.example",
		),
		Entry(
			"inside a with on a field",
			"{{ with .Query.Type }}https://{{ $.Config.a }}/{{ . }}{{ else }}x{{ end }}",
			"a.example",
		),
		Entry(
			"inside a with on a setting",
			"{{ with .Config.a }}https://{{ . }}/{{ else }}https://{{ $.Config.b }}/{{ end }}",
			"a.example",
		),
		Entry(
			"inside a with on an empty setting",
			"{{ with .Config.off }}https://{{ . }}/{{ else }}https://{{ $.Config.b }}/{{ end }}",
			"b.example",
		),
		Entry(
			"with a choice after the host",
			"https://{{ .Config.a }}/{{ or .Query.IMDBID .Keywords }}",
			"a.example",
		),
		Entry(
			"with a relative path it cannot take apart",
			`{{ with .Query.Type }}{{ if eq . "movie" }}movies{{ end }}{{ end }}/{{ .Config.a }}`,
		),
		Entry(
			"with a choice in a relative path",
			"search/{{ or .Query.IMDBID .Keywords }}",
		),
		Entry(
			"with a word that is no choice",
			`https://{{ re_replace .Config.a "and" "" }}/`,
			"a.example",
		),
		Entry(
			"whatever its query holds",
			"https://{{ .Config.a }}/?u={{ if .Keywords }}//{{ .Config.b }}/{{ end }}",
			"a.example",
		),
	)

	DescribeTable("refuses a path it cannot take apart",
		func(path string) {
			_, err := Endpoints(searching(path), "", nil)
			Expect(
				err,
			).To(MatchError(ContainSubstring("a choice only a search decides")))
		},
		Entry(
			"a choice inside a with",
			`{{ with .Query.Type }}{{ if eq . "movie" }}https://{{ $.Config.a }}/{{ end }}{{ end }}`,
		),
		Entry("an or in an action",
			"https://{{ or .Keywords .Config.a }}/"),
		Entry("an or for the whole URL",
			"{{ or .Keywords .Config.url }}/s"),
		Entry(
			"an or inside a setting's comparison",
			`https://{{ if eq .Config.on "1" }}{{ or .Keywords .Config.a }}{{ end }}/s`,
		),
		Entry("an or after a scheme a setting completes",
			"http{{ .Config.off }}://{{ or .Keywords .Config.a }}/"),
		Entry("an or inside a with",
			"{{ with .Query.Type }}https://{{ or $.Keywords . }}/{{ end }}"),
		Entry(
			"a with on the release's link",
			"{{ with .DownloadUri.Query.id }}https://{{ $.Config.a }}/{{ . }}{{ else }}x{{ end }}",
		),
		Entry("a with on a comparison",
			`{{ with eq .Query.Type "movie" }}https://{{ $.Config.a }}/{{ end }}`),
	)

	It(
		"gives up on conditions that multiply without building them all",
		func(SpecContext) {
			path := "https://{{ .Config.a }}/"
			for range 6 {
				path = strings.Repeat("{{ if .Keywords }}a{{ else }}b{{ end }}", 8) +
					"{{ if .Keywords }}" + path + "{{ end }}"
			}
			_, err := Endpoints(searching(path), "", nil)
			Expect(err).To(MatchError(ContainSubstring("too many conditions")))
		},
		SpecTimeout(5*time.Second),
	)

	It("reads one domain whichever way its name is written", func() {
		one, err := url.Parse("https://dl.bücher.example/")
		Expect(err).NotTo(HaveOccurred())
		other, err := url.Parse("https://www.xn--bcher-kva.example/")
		Expect(err).NotTo(HaveOccurred())
		Expect(registrable(one)).To(Equal(registrable(other)))
	})

	It("reads the login and download paths too", func() {
		def := searching("browse.php")
		def.Login = &cardigann.Login{
			Method: "post",
			Path:   "https://{{ .Config.a }}/in",
		}
		def.Download = &cardigann.Download{
			Before: &cardigann.Before{
				Path: "https://{{ .Config.b }}/{{ .DownloadUri.Query.id }}",
			},
		}
		Expect(hosts(def, nil)).
			To(ConsistOf("site.example", "a.example", "b.example"))
	})

	It("answers the hosts it can read beside the error of the others", func() {
		def := searching("https://{{ .Config.a }}/s")
		def.Search.Paths = append(def.Search.Paths,
			cardigann.SearchPath{Path: "https://{{ .Config.b }}/s"})
		urls, err := Endpoints(def, "", map[string]string{"a": "a.example "})
		Expect(err).To(MatchError(ContainSubstring("search path 0")))
		Expect(urls).To(HaveLen(2))
		Expect(urls[1].Host).To(Equal("b.example"))
	})
})
