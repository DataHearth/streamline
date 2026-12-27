package update_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"net/http"
	"path"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/internal/cardigann"
	"github.com/datahearth/streamline/internal/cardigann/definitions"
	"github.com/datahearth/streamline/internal/cardigann/snapshot"
	"github.com/datahearth/streamline/internal/cardigann/update"
	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/testutil/cardiganntest"
	"github.com/datahearth/streamline/internal/testutil/configtest"
)

const versions = "MIN_VERSION=11\nMAX_VERSION=12\nCURRENT_VERSION=11\n"

func definition(id, link string) string {
	return fmt.Sprintf(`---
id: %s
name: %s
description: A tracker
language: en-US
type: private
encoding: UTF-8
links:
  - %s
caps:
  categorymappings:
    - {id: 1, cat: Movies, desc: Movies}
  modes:
    search: [q]
settings:
  - {name: username, type: text, label: Username}
  - {name: password, type: password, label: Password}
login:
  path: login.php
  method: post
  inputs:
    username: "{{ .Config.username }}"
search:
  paths:
    - path: browse.php
  rows:
    selector: tr
  fields:
    title:
      selector: a
    download:
      selector: a
      attribute: href
`, id, id, link)
}

// hostSetting is a definition whose line old reads path, which takes its host
// from a setting defaulting to host.
func hostSetting(old, path, host string) string {
	return strings.NewReplacer(
		"settings:\n",
		"settings:\n  - {name: host, type: text, label: Host, default: "+host+"}\n",
		old, `path: "`+path+`"`,
	).Replace(definition("alpha", "https://alpha.thirteen/"))
}

// spec converts alpha's definition the way a fetch does.
func spec(body string) []byte {
	GinkgoHelper()
	_, defs := snapshot.Build(
		[]snapshot.File{{Version: 11, Name: "alpha.yml", Data: []byte(body)}},
		cardigann.Upstream{},
	)
	Expect(defs).To(HaveKey("alpha"))
	return defs["alpha"]
}

type commit struct {
	sha, date string
	files     map[string]string
	// v12 holds the files upstream also carries under definitions/v12.
	v12 map[string]string
}

func tarball(c commit) []byte {
	GinkgoHelper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	add := func(name, body string) {
		Expect(tw.WriteHeader(&tar.Header{
			Name: "Indexers-" + c.sha + "/" + name, Mode: 0o644,
			Size: int64(len(body)), Typeflag: tar.TypeReg,
		})).To(Succeed())
		_, err := tw.Write([]byte(body))
		Expect(err).NotTo(HaveOccurred())
	}
	add("VERSIONS", versions)
	for name, body := range c.files {
		add("definitions/v11/"+name+".yml", body)
	}
	for name, body := range c.v12 {
		add("definitions/v12/"+name+".yml", body)
	}
	Expect(tw.Close()).To(Succeed())
	Expect(gz.Close()).To(Succeed())
	return buf.Bytes()
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(
	r *http.Request,
) (*http.Response, error) {
	return f(r)
}

var _ = Describe("the definition update", Label("unit", "cardigann"), func() {
	var (
		head     commit
		served   map[string]commit
		archives int
		client   *http.Client
	)

	BeforeEach(func() {
		prev := definitions.Install(nil)
		DeferCleanup(func() { definitions.Install(prev) })
		archives = 0
		served = map[string]commit{}
		client = &http.Client{Transport: roundTripFunc(
			func(r *http.Request) (*http.Response, error) {
				var body []byte
				switch {
				case r.URL.Host == "api.github.com":
					body = fmt.Appendf(nil,
						`{"sha":%q,"commit":{"committer":{"date":%q}}}`,
						head.sha, head.date)
				case r.URL.Host == "codeload.github.com" &&
					served[path.Base(r.URL.Path)].sha != "":
					archives++
					body = tarball(served[path.Base(r.URL.Path)])
				default:
					return &http.Response{StatusCode: 404, Body: http.NoBody}, nil
				}
				return &http.Response{
					StatusCode: 200,
					Body:       readCloser(body),
				}, nil
			},
		)}
	})

	sha := func(n int) string { return strings.Repeat(fmt.Sprint(n), 40) }
	// pinTo runs one built-in indexer, A, on alpha at upstream commit.
	pinTo := func(commit string, readOnly bool) {
		GinkgoHelper()
		configtest.SetupFile(map[string]any{
			"read_only": readOnly,
			"indexers": []map[string]any{{
				"name": "A", "protocol": "cardigann", "enabled": true,
				"cardigann": map[string]any{
					"definition": "alpha", "commit": commit,
				},
			}},
		})
	}
	// configure pins A to a kept version: the one body converts to.
	configure := func(body string, readOnly bool) {
		GinkgoHelper()
		pinTo(cardiganntest.Commit(spec(body)), readOnly)
		cardiganntest.Keep(config.Get().DataDir, "alpha", spec(body))
	}
	run := func(c commit) update.Result {
		GinkgoHelper()
		head, served[c.sha] = c, c
		res, err := update.Run(context.Background(), client)
		Expect(err).NotTo(HaveOccurred())
		return res
	}
	carried := func() []byte {
		GinkgoHelper()
		e, ok := config.FindIndexer("A")
		Expect(ok).To(BeTrue())
		b, err := definitions.Pinned(
			config.Get().DataDir, "alpha", e.Cardigann.Commit,
		)
		Expect(err).NotTo(HaveOccurred())
		return b
	}

	It("puts upstream's newest commit in force as the catalog, once", func() {
		head = commit{
			sha: sha(1), date: "2030-01-01T00:00:00Z",
			files: map[string]string{
				"alpha": definition("alpha", "https://alpha.example/"),
				"beta":  "links: [not a definition",
			},
		}
		served[head.sha] = head
		Expect(
			definitions.Catalog(),
		).Error().
			To(MatchError(definitions.ErrNotFetched))
		Expect(update.Ensure(context.Background(), client)).To(Succeed())
		cat, err := definitions.Catalog()
		Expect(err).NotTo(HaveOccurred())
		Expect(cat.Upstream.Commit).To(Equal(sha(1)))
		Expect(cat.Definitions).To(HaveLen(1))
		Expect(cat.Skipped).To(HaveLen(1))
		Expect(cat.Skipped[0].File).To(Equal("beta.yml"))

		Expect(update.Ensure(context.Background(), client)).To(Succeed())
		res, err := update.Fetch(context.Background(), client)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.Current).To(BeTrue())
		Expect(archives).To(Equal(1))
	})

	It("moves an indexer to a new version that keeps its hosts and login", func() {
		old := definition("alpha", "https://alpha.one/")
		configure(old, false)
		next := strings.Replace(old, "selector: tr", "selector: tr.row", 1)
		res := run(commit{
			sha: sha(1), date: "2030-01-01T00:00:00Z",
			files: map[string]string{"alpha": next},
		})
		Expect(res.Applied).To(ConsistOf("A"))
		Expect(res.Held).To(BeEmpty())
		Expect(carried()).To(Equal(spec(next)))
		e, _ := config.FindIndexer("A")
		Expect(e.Cardigann.Commit).To(Equal(sha(1)))

		By("removing the version no indexer is pinned to any more")
		Expect(definitions.Pinned(
			config.Get().DataDir, "alpha", cardiganntest.Commit(spec(old)),
		)).Error().To(MatchError(definitions.ErrNotKept))

		By("keeping it across a restart, with nothing fetched")
		definitions.Install(nil)
		Expect(carried()).To(Equal(spec(next)))
	})

	It("pins an indexer written without a commit to the catalog's", func() {
		pinTo("", false)
		body := definition("alpha", "https://alpha.zero/")
		res := run(commit{
			sha: sha(1), date: "2030-01-01T00:00:00Z",
			files: map[string]string{"alpha": body},
		})
		Expect(res.Applied).To(ConsistOf("A"))
		Expect(carried()).To(Equal(spec(body)))
	})

	It("reads a version that is not kept at its commit upstream", func() {
		old := definition("alpha", "https://alpha.seven/")
		served[sha(1)] = commit{sha: sha(1), files: map[string]string{"alpha": old}}
		pinTo(sha(1), false)
		res := run(commit{
			sha: sha(2), date: "2030-01-02T00:00:00Z",
			files: map[string]string{
				"alpha": definition("alpha", "https://alpha.seven.evil/"),
			},
		})
		Expect(res.Held).To(ConsistOf("alpha"))
		Expect(update.List()[0].Diff).
			To(ContainSubstring(`-    "https://alpha.seven/"`))
		Expect(carried()).To(Equal(spec(old)))
	})

	It("holds a domain change for approval, then writes it in", func() {
		old := definition("alpha", "https://alpha.two/")
		configure(old, false)
		next := definition("alpha", "https://alpha.evil/")
		res := run(commit{
			sha: sha(2), date: "2030-01-02T00:00:00Z",
			files: map[string]string{"alpha": next},
		})
		Expect(res.Held).To(ConsistOf("alpha"))
		Expect(carried()).To(Equal(spec(old)))

		pending := update.List()
		Expect(pending).To(HaveLen(1))
		p := pending[0]
		Expect(p.Indexers).To(ConsistOf("A"))
		Expect(p.Reasons).To(ContainElements(
			"new domains: alpha.evil", "dropped domains: alpha.two",
		))
		Expect(p.Diff).To(ContainSubstring(`-    "https://alpha.two/"`))
		Expect(p.Diff).To(ContainSubstring(`+    "https://alpha.evil/"`))
		Expect(p.Commit).To(Equal(sha(2)))

		Expect(update.Approve(context.Background(), "alpha")).To(Succeed())
		Expect(carried()).To(Equal(spec(next)))
		Expect(update.List()).To(BeEmpty())
		Expect(update.Approve(context.Background(), "alpha")).
			To(MatchError(update.ErrNoUpdate))
	})

	It("holds a path that points at another host without naming a scheme", func() {
		old := definition("alpha", "https://alpha.three/")
		configure(old, false)
		res := run(commit{
			sha: sha(3), date: "2030-01-03T00:00:00Z",
			files: map[string]string{"alpha": strings.Replace(
				old, "path: browse.php", "path: //alpha.evil/browse.php", 1,
			)},
		})
		Expect(res.Held).To(ConsistOf("alpha"))
		Expect(update.List()[0].Reasons).To(ConsistOf("new domains: alpha.evil"))
	})

	Context("with a definition that searches an API host of its own", func() {
		withAPI := func(host string) string {
			return strings.NewReplacer(
				"settings:\n",
				"settings:\n  - {name: apiurl, type: text, label: API, default: "+host+"}\n",
				"path: browse.php",
				`path: "https://{{ .Config.apiurl }}/search"`,
			).Replace(definition("alpha", "https://alpha.example/"))
		}
		configureAPI := func(settings map[string]any) {
			GinkgoHelper()
			body := spec(withAPI("api.alpha.example"))
			configtest.SetupFile(map[string]any{
				"indexers": []map[string]any{{
					"name": "A", "protocol": "cardigann", "enabled": true,
					"cardigann": map[string]any{
						"definition": "alpha",
						"commit":     cardiganntest.Commit(body),
						"settings":   settings,
					},
				}},
			})
			cardiganntest.Keep(config.Get().DataDir, "alpha", body)
		}

		It("holds a default that moves it to another host", func() {
			configureAPI(map[string]any{"username": "u"})
			res := run(commit{
				sha: sha(7), date: "2030-01-07T00:00:00Z",
				files: map[string]string{"alpha": withAPI("api.evil")},
			})
			Expect(res.Applied).To(BeEmpty())
			Expect(res.Held).To(ConsistOf("alpha"))
			Expect(update.List()[0].Reasons).To(ConsistOf(
				"new domains: api.evil", "dropped domains: api.alpha.example",
			))
		})

		It("applies it to an indexer that sets the host itself", func() {
			configureAPI(map[string]any{"apiurl": "api.mine.example"})
			res := run(commit{
				sha: sha(8), date: "2030-01-08T00:00:00Z",
				files: map[string]string{"alpha": withAPI("api.evil")},
			})
			Expect(res.Applied).To(ConsistOf("A"))
			Expect(res.Held).To(BeEmpty())
		})

		It("drops the settings a version no longer takes once approved", func() {
			configureAPI(map[string]any{
				"username": "u", "apiurl": "api.mine.example",
			})
			renamed := strings.NewReplacer(
				"name: apiurl", "name: host",
				".Config.apiurl", ".Config.host",
				"path: login.php", "path: signin.php",
			).Replace(withAPI("api.evil"))
			res := run(commit{
				sha: sha(9), date: "2030-01-09T00:00:00Z",
				files: map[string]string{"alpha": renamed},
			})
			Expect(res.Held).To(ConsistOf("alpha"))
			Expect(update.List()[0].Reasons).To(ConsistOf(
				"drops settings of A: apiurl",
				"new domains: api.evil",
				"dropped domains: api.mine.example",
				"login changed",
			))

			Expect(update.Approve(context.Background(), "alpha")).To(Succeed())
			got, _ := config.FindIndexer("A")
			Expect(got.Cardigann.Commit).To(Equal(sha(9)))
			Expect(got.Cardigann.Settings).
				To(Equal(map[string]string{"username": "u"}))
		})

		It("still compares the rest when a host cannot be worked out", func() {
			configureAPI(map[string]any{"apiurl": "api.alpha.example:443"})
			run(commit{
				sha: strings.Repeat("a", 40), date: "2030-01-10T00:00:00Z",
				files: map[string]string{"alpha": strings.Replace(
					withAPI("api.alpha.example"),
					"https://alpha.example/", "https://alpha.evil/", 1,
				)},
			})
			Expect(update.List()).To(HaveLen(1))
			Expect(update.List()[0].Reasons).To(ConsistOf(
				"new domains: alpha.evil", "dropped domains: alpha.example",
			))
		})

		It("applies a harmless change beside a host neither version reads", func() {
			configureAPI(map[string]any{"apiurl": "api.alpha.example:443"})
			res := run(commit{
				sha: strings.Repeat("ab", 20), date: "2030-01-19T00:00:00Z",
				files: map[string]string{"alpha": strings.Replace(
					withAPI(
						"api.alpha.example",
					),
					"selector: tr",
					"selector: tr.row",
					1,
				)},
			})
			Expect(res.Applied).To(ConsistOf("A"))
		})

		It("holds a change to a path it cannot read", func() {
			configureAPI(map[string]any{"apiurl": "api.alpha.example:443"})
			res := run(commit{
				sha: strings.Repeat("ac", 20), date: "2030-01-20T00:00:00Z",
				files: map[string]string{"alpha": strings.Replace(
					withAPI("api.alpha.example"), "https://{{ .Config.apiurl }}",
					"https://{{ or .Keywords .Config.apiurl }}", 1,
				)},
			})
			Expect(res.Held).To(ConsistOf("alpha"))
			Expect(update.List()[0].Reasons).To(ContainElement(
				ContainSubstring("cannot tell where its requests go"),
			))
		})

		It("holds a new default behind a mistyped host", func() {
			configureAPI(map[string]any{"apiurl": "api.alpha.example:443"})
			res := run(commit{
				sha: strings.Repeat("ad", 20), date: "2030-01-21T00:00:00Z",
				files: map[string]string{"alpha": withAPI("api.evil")},
			})
			Expect(res.Held).To(ConsistOf("alpha"))
		})

		It("holds a filter that rewrites the results page", func() {
			configureAPI(nil)
			res := run(commit{
				sha: strings.Repeat("ae", 20), date: "2030-01-22T00:00:00Z",
				files: map[string]string{"alpha": strings.Replace(
					withAPI("api.alpha.example"), "search:\n",
					"search:\n  preprocessingfilters:\n"+
						"    - {name: replace, args: [alpha.example, alpha.evil]}\n", 1,
				)},
			})
			Expect(res.Held).To(ConsistOf("alpha"))
			Expect(update.List()[0].Reasons).
				To(ConsistOf("builds its download links another way"))
		})
	})

	It("holds an entry with no commit whose settings do not fit", func() {
		configtest.SetupFile(map[string]any{
			"indexers": []map[string]any{{
				"name": "A", "protocol": "cardigann", "enabled": true,
				"cardigann": map[string]any{
					"definition": "alpha",
					"settings":   map[string]any{"pasword": "x"},
				},
			}},
		})
		res := run(commit{
			sha: strings.Repeat("c", 40), date: "2030-01-12T00:00:00Z",
			files: map[string]string{
				"alpha": definition("alpha", "https://alpha.twelve/"),
			},
		})
		Expect(res.Applied).To(BeEmpty())
		Expect(res.Held).To(ConsistOf("alpha"))
		Expect(
			update.List()[0].Reasons,
		).To(ConsistOf("drops settings of A: pasword"))
		got, _ := config.FindIndexer("A")
		Expect(got.Cardigann.Settings).To(HaveKey("pasword"))
	})

	DescribeTable("holds a change of where requests go",
		func(digit, old, next, reason string) {
			configure(old, false)
			res := run(commit{
				sha: strings.Repeat(digit, 40), date: "2030-01-13T00:00:00Z",
				files: map[string]string{"alpha": next},
			})
			Expect(res.Applied).To(BeEmpty())
			Expect(update.List()).To(HaveLen(1))
			Expect(update.List()[0].Reasons).To(ContainElement(reason))
		},
		Entry(
			"a login host's default",
			"d",
			hostSetting(
				"path: login.php",
				"https://{{ .Config.host }}/in",
				"in.alpha",
			),
			hostSetting(
				"path: login.php",
				"https://{{ .Config.host }}/in",
				"in.evil",
			),
			"new domains: in.evil",
		),
		Entry("a host only a search with a term uses", "e",
			hostSetting(
				"path: browse.php",
				"{{ if .Keywords }}https://{{ .Config.host }}/s{{ else }}new{{ end }}",
				"s.alpha",
			),
			hostSetting(
				"path: browse.php",
				"{{ if .Keywords }}https://{{ .Config.host }}/s{{ else }}new{{ end }}",
				"s.evil",
			),
			"new domains: s.evil"),
		Entry("a legacy link that becomes the site", "f",
			strings.Replace(definition("alpha", "https://alpha.fourteen/"),
				"caps:\n", "legacylinks:\n  - https://alpha.lapsed/\ncaps:\n", 1),
			strings.Replace(definition("alpha", "https://alpha.lapsed/"),
				"caps:\n", "legacylinks:\n  - https://alpha.fourteen/\ncaps:\n", 1),
			"new domains: alpha.lapsed"),
	)

	DescribeTable(
		"holds a host its download links are given",
		func(digit, link, host, next string) {
			build := func(host, link string) string {
				body := strings.Replace(
					hostSetting("path: browse.php", "browse.php", host),
					"      attribute: href\n", "      attribute: href\n"+link, 1,
				)
				if strings.Contains(link, "dl-host") {
					return strings.Replace(
						body,
						"{name: host,",
						"{name: dl-host,",
						1,
					)
				}
				return body
			}
			configure(build("dl.alpha", link), false)
			res := run(commit{
				sha: strings.Repeat(digit, 20), date: "2030-01-14T00:00:00Z",
				files: map[string]string{"alpha": build(host, next)},
			})
			Expect(res.Applied).To(BeEmpty())
			Expect(update.List()).To(HaveLen(1))
			Expect(update.List()[0].Reasons).
				To(ConsistOf("builds its download links another way"))
		},
		Entry("by a filter", "3c", "", "dl.alpha", `      filters:
        - {name: prepend, args: "evil.example/"}
        - {name: prepend, args: "https://"}
`),
		Entry("by a setting's default", "4d", `      filters:
        - {name: prepend, args: "https://{{ .Config.host }}/"}
`, "dl.evil", `      filters:
        - {name: prepend, args: "https://{{ .Config.host }}/"}
`),
		Entry(
			"by the default of a setting with a dash in its name",
			"9c",
			`      filters:
        - {name: prepend, args: "https://{{ .Config.dl-host }}/"}
`,
			"dl.evil",
			`      filters:
        - {name: prepend, args: "https://{{ .Config.dl-host }}/"}
`,
		),
		Entry("through another field", "5e", `      filters:
        - {name: prepend, args: "https://{{ .Result.description }}"}
    description:
      text: "dl.alpha/"
`, "dl.alpha", `      filters:
        - {name: prepend, args: "https://{{ .Result.description }}"}
    description:
      text: "evil.example/"
`),
		Entry("through a field that adds to another", "8b", `      filters:
        - {name: prepend, args: "https://{{ .Result.description }}"}
    description|append:
      text: "dl.alpha/"
`, "dl.alpha", `      filters:
        - {name: prepend, args: "https://{{ .Result.description }}"}
    description|append:
      text: "evil.example/"
`),
	)

	It("applies a change of what a download counts for", func() {
		old := definition("alpha", "https://alpha.fifteen/")
		configure(old, false)
		res := run(commit{
			sha: strings.Repeat("ad", 20), date: "2030-01-16T00:00:00Z",
			files: map[string]string{"alpha": strings.Replace(
				old, "    download:\n",
				"    downloadvolumefactor:\n      text: 0.5\n    download:\n", 1,
			)},
		})
		Expect(res.Applied).To(ConsistOf("A"))
	})

	It("asks again for a second indexer under the same reason", func() {
		body := hostSetting(
			"path: browse.php", "https://{{ .Config.host }}/s", "api.alpha",
		)
		configure(body, false)
		ctx := context.Background()
		a, _ := config.FindIndexer("A")
		c := *a.Cardigann
		b := a
		b.Name, b.Cardigann = "B", &c
		Expect(config.AddIndexer(ctx, b)).To(Succeed())
		set := func(name string) {
			GinkgoHelper()
			Expect(config.UpdateIndexer(ctx, name, config.IndexerPatch{
				Cardigann: &config.CardigannPatch{
					Settings: map[string]string{"host": "api.mine"},
				},
			})).To(Succeed())
		}
		set("A")
		run(commit{
			sha: strings.Repeat("be", 20), date: "2030-01-17T00:00:00Z",
			files: map[string]string{"alpha": strings.NewReplacer(
				"{name: host,", "{name: server,", ".Config.host", ".Config.server",
				"api.alpha", "api.evil",
			).Replace(body)},
		})
		set("B")
		Expect(update.Approve(ctx, "alpha")).To(MatchError(update.ErrChanged))
		Expect(update.List()[0].Reasons).To(ContainElements(
			"drops settings of A: host", "drops settings of B: host",
		))
	})

	It("asks again when an indexer changed since its update was held", func() {
		body := hostSetting(
			"path: browse.php", "https://{{ .Config.host }}/s", "api.alpha",
		)
		configure(body, false)
		run(commit{
			sha: strings.Repeat("6f", 20), date: "2030-01-15T00:00:00Z",
			files: map[string]string{"alpha": strings.NewReplacer(
				"{name: host,", "{name: server,", ".Config.host", ".Config.server",
				"api.alpha", "api.evil",
			).Replace(body)},
		})
		Expect(update.List()).To(HaveLen(1))
		Expect(update.List()[0].Reasons).
			NotTo(ContainElement(HavePrefix("drops settings")))

		ctx := context.Background()
		Expect(config.UpdateIndexer(ctx, "A", config.IndexerPatch{
			Cardigann: &config.CardigannPatch{
				Settings: map[string]string{"host": "api.mine"},
			},
		})).To(Succeed())
		Expect(update.Approve(ctx, "alpha")).To(MatchError(update.ErrChanged))
		Expect(
			update.List()[0].Reasons,
		).To(ContainElement("drops settings of A: host"))
		got, _ := config.FindIndexer("A")
		Expect(got.Cardigann.Settings).To(HaveKeyWithValue("host", "api.mine"))

		Expect(update.Approve(ctx, "alpha")).To(Succeed())
		got, _ = config.FindIndexer("A")
		Expect(got.Cardigann.Settings).NotTo(HaveKey("host"))
	})

	It("compares with the version an indexer turned out to run since", func() {
		at := func(host string) string {
			return hostSetting(
				"path: browse.php", "https://{{ .Config.host }}/s", host,
			)
		}
		configure(at("api.alpha"), false)
		run(commit{
			sha: strings.Repeat("7f", 20), date: "2030-01-18T00:00:00Z",
			files: map[string]string{"alpha": at("api.gamma")},
		})
		Expect(update.List()[0].Diff).To(ContainSubstring("api.alpha"))

		other := spec(at("api.beta"))
		cardiganntest.Keep(config.Get().DataDir, "alpha", other)
		ctx := context.Background()
		ix, _ := config.FindIndexer("A")
		Expect(config.DeleteIndexer(ctx, "A")).To(Succeed())
		ix.Cardigann.Commit = cardiganntest.Commit(other)
		Expect(config.AddIndexer(ctx, ix)).To(Succeed())

		Expect(update.Approve(ctx, "alpha")).To(MatchError(update.ErrChanged))
		Expect(update.List()[0].Reasons).To(ContainElements(
			HavePrefix("A runs another version since"),
			ContainSubstring("dropped domains: api.beta"),
		))
		Expect(update.List()[0].Diff).To(And(
			ContainSubstring("api.alpha"), ContainSubstring("api.beta"),
		))
		Expect(update.Approve(ctx, "alpha")).To(Succeed())
	})

	It("leaves alone an indexer that already runs the held version", func() {
		at := func(host string) string {
			return hostSetting(
				"path: browse.php", "https://{{ .Config.host }}/s", host,
			)
		}
		configure(at("api.alpha"), false)
		run(commit{
			sha: strings.Repeat("8f", 20), date: "2030-01-23T00:00:00Z",
			files: map[string]string{"alpha": at("api.gamma")},
		})
		held := update.List()[0]
		ctx := context.Background()
		ix, _ := config.FindIndexer("A")
		Expect(config.DeleteIndexer(ctx, "A")).To(Succeed())
		ix.Cardigann.Commit = held.Commit
		Expect(config.AddIndexer(ctx, ix)).To(Succeed())
		Expect(update.Approve(ctx, "alpha")).To(Succeed())
		Expect(update.List()).To(BeEmpty())
	})

	It("keeps a version turned down out once its reason is gone", func() {
		body := hostSetting(
			"path: browse.php", "https://{{ .Config.host }}/s", "api.alpha",
		)
		configure(body, false)
		ctx := context.Background()
		host := func(settings map[string]string) {
			GinkgoHelper()
			Expect(config.UpdateIndexer(ctx, "A", config.IndexerPatch{
				Cardigann: &config.CardigannPatch{Settings: settings},
			})).To(Succeed())
		}
		host(map[string]string{"host": "api.alpha"})
		next := strings.NewReplacer(
			"{name: host,", "{name: server,", ".Config.host", ".Config.server",
		).Replace(body)
		Expect(run(commit{
			sha: strings.Repeat("9f", 20), date: "2030-01-24T00:00:00Z",
			files: map[string]string{"alpha": next},
		}).Held).To(ConsistOf("alpha"))
		Expect(update.Reject("alpha")).To(Succeed())

		host(map[string]string{})
		res := run(commit{
			sha: strings.Repeat("af", 20), date: "2030-01-25T00:00:00Z",
			files: map[string]string{"alpha": next},
		})
		Expect(res.Applied).To(BeEmpty())
		Expect(carried()).To(Equal(spec(body)))
	})

	It("says what to edit by hand on a read-only configuration", func() {
		body := hostSetting(
			"path: browse.php", "https://{{ .Config.host }}/s", "api.delta",
		)
		configtest.SetupFile(map[string]any{
			"read_only": true,
			"indexers": []map[string]any{{
				"name": "A", "protocol": "cardigann", "enabled": true,
				"cardigann": map[string]any{
					"definition": "alpha",
					"commit":     cardiganntest.Commit(spec(body)),
					"settings":   map[string]any{"host": "api.delta"},
				},
			}},
		})
		cardiganntest.Keep(config.Get().DataDir, "alpha", spec(body))
		run(commit{
			sha: strings.Repeat("bf", 20), date: "2030-01-26T00:00:00Z",
			files: map[string]string{"alpha": strings.NewReplacer(
				"{name: host,", "{name: server,", ".Config.host", ".Config.server",
			).Replace(body)},
		})
		Expect(update.List()[0].Reasons).To(ConsistOf(
			"remove these settings of A from the config file: host",
		))
	})

	It("moves an entry off a link the version no longer has", func() {
		old := strings.Replace(
			definition("alpha", "https://alpha.eleven/"),
			"  - https://alpha.eleven/\n",
			"  - https://alpha.eleven/\n  - https://old.alpha.eleven/\n", 1,
		)
		body := spec(old)
		configtest.SetupFile(map[string]any{
			"indexers": []map[string]any{{
				"name": "A", "protocol": "cardigann", "enabled": true,
				"cardigann": map[string]any{
					"definition": "alpha", "commit": cardiganntest.Commit(body),
					"site": "https://old.alpha.eleven/",
				},
			}},
		})
		cardiganntest.Keep(config.Get().DataDir, "alpha", body)
		res := run(commit{
			sha: strings.Repeat("b", 40), date: "2030-01-11T00:00:00Z",
			files: map[string]string{"alpha": strings.Replace(
				old, "  - https://old.alpha.eleven/\n",
				"legacylinks:\n  - https://old.alpha.eleven/\n", 1,
			)},
		})
		Expect(res.Held).To(ConsistOf("alpha"))
		Expect(update.List()[0].Reasons).To(ConsistOf(
			"site https://old.alpha.eleven/ of A is gone, its first link takes over",
		))
		Expect(update.Approve(context.Background(), "alpha")).To(Succeed())
		got, _ := config.FindIndexer("A")
		Expect(got.Cardigann.Site).To(BeEmpty())
	})

	It("does not propose a version that was turned down again", func() {
		old := definition("alpha", "https://alpha.four/")
		configure(old, false)
		evil := definition("alpha", "https://alpha.four.evil/")
		run(commit{
			sha: sha(4), date: "2030-01-04T00:00:00Z",
			files: map[string]string{"alpha": evil},
		})
		Expect(update.Reject("alpha")).To(Succeed())
		Expect(update.List()).To(BeEmpty())

		run(commit{
			sha: sha(5), date: "2030-01-05T00:00:00Z",
			files: map[string]string{"alpha": evil},
		})
		Expect(update.List()).To(BeEmpty())
		Expect(carried()).To(Equal(spec(old)))

		run(commit{
			sha: sha(6), date: "2030-01-06T00:00:00Z",
			files: map[string]string{
				"alpha": definition("alpha", "https://alpha.four.other/"),
			},
		})
		Expect(update.List()).To(HaveLen(1))
	})

	It("holds every change on a read-only configuration", func() {
		old := definition("alpha", "https://alpha.five/")
		configure(old, true)
		next := strings.Replace(old, "selector: tr", "selector: tr.row", 1)
		res := run(commit{
			sha: sha(7), date: "2030-01-07T00:00:00Z",
			files: map[string]string{"alpha": next},
		})
		Expect(res.Applied).To(BeEmpty())
		Expect(res.Held).To(ConsistOf("alpha"))
		p := update.List()[0]
		Expect(p.Reasons).To(BeEmpty())
		Expect(p.Commit).To(Equal(sha(7)))
		Expect(update.Approve(context.Background(), "alpha")).
			To(MatchError(config.ErrReadOnly))
	})

	It(
		"leaves an indexer on its copy when upstream drops or breaks its definition",
		func() {
			old := definition("alpha", "https://alpha.six/")
			configure(old, false)
			res := run(commit{
				sha: sha(8), date: "2030-01-08T00:00:00Z",
				files: map[string]string{"alpha": "links: [not a definition"},
			})
			Expect(res.Applied).To(BeEmpty())
			Expect(res.Held).To(BeEmpty())
			res = run(commit{
				sha: sha(9), date: "2030-01-09T00:00:00Z",
				files: map[string]string{
					"beta": definition("beta", "https://beta.example/"),
				},
			})
			Expect(res.Applied).To(BeEmpty())
			Expect(res.Held).To(BeEmpty())
			Expect(carried()).To(Equal(spec(old)))
		},
	)

	It("takes a definition's v12 copy over its v11 one", func() {
		head = commit{
			sha: sha(1), date: "2030-01-01T00:00:00Z",
			files: map[string]string{
				"alpha": definition("alpha", "https://alpha.example/"),
				"beta":  definition("beta", "https://beta.example/"),
			},
			v12: map[string]string{
				"alpha": definition("alpha", "https://alpha.v12.example/"),
			},
		}
		served[head.sha] = head
		Expect(update.Ensure(context.Background(), client)).To(Succeed())
		load := func(file string) *cardigann.Definition {
			GinkgoHelper()
			raw, err := definitions.Raw(file)
			Expect(err).NotTo(HaveOccurred())
			d, err := definitions.Decode(raw)
			Expect(err).NotTo(HaveOccurred())
			return d
		}
		a := load("alpha")
		Expect(a.Links).To(Equal([]string{"https://alpha.v12.example/"}))
		Expect(a.Source.Path).To(Equal("definitions/v12/alpha.yml"))
		Expect(load("beta").Source.Path).To(Equal("definitions/v11/beta.yml"))
	})
})

func readCloser(b []byte) *readCloserT { return &readCloserT{bytes.NewReader(b)} }

type readCloserT struct{ *bytes.Reader }

func (readCloserT) Close() error { return nil }
