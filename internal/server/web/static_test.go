package web

import (
	"compress/gzip"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"

	g "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	webassets "github.com/datahearth/streamline/web"
)

var _ = g.Describe("static assets", g.Label("unit"), func() {
	var files http.Handler

	g.BeforeEach(func() {
		sub, err := fs.Sub(webassets.Assets, "static")
		Expect(err).ToNot(HaveOccurred())
		files = http.StripPrefix(
			"/static/",
			staticFiles(http.FileServer(http.FS(sub))),
		)
	})

	get := func(target, ifNoneMatch string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		if ifNoneMatch != "" {
			req.Header.Set("If-None-Match", ifNoneMatch)
		}
		rr := httptest.NewRecorder()
		files.ServeHTTP(rr, req)
		return rr
	}

	g.It("links the SPA's stylesheets by their content", func() {
		shell := string(static.spaShell)
		for _, file := range []string{"css/style.css", "dist/spa.min.css"} {
			Expect(static.versions).To(HaveKey(file))
			Expect(shell).To(ContainSubstring(
				`"/static/` + file + "?v=" + static.versions[file] + `"`,
			))
		}
		Expect(
			shell,
		).To(ContainSubstring(`href="/static/fonts/Inter-Regular.woff2"`))
	})

	// A chunk that imports from the entry asks for /static/dist/spa.min.js.
	// Linked under any other URL it is another module to the browser, and the
	// page runs two Svelte runtimes.
	g.It("links the SPA's entry by the URL its chunks import", func() {
		Expect(string(static.spaShell)).To(ContainSubstring(
			`<script type="module" src="/static/dist/spa.min.js"></script>`,
		))
	})

	g.It("links the API docs' bundle by its content", func() {
		Expect(string(static.apiDocs)).To(ContainSubstring(
			`"/static/js/docs.min.js?v=` + static.versions["js/docs.min.js"] + `"`,
		))
	})

	g.It("keeps a versioned file for good", func() {
		v := static.versions["dist/spa.min.css"]
		rr := get("/static/dist/spa.min.css?v="+v, "")

		Expect(rr.Code).To(Equal(http.StatusOK))
		Expect(rr.Header().Get("Cache-Control")).
			To(Equal("public, max-age=31536000, immutable"))
		Expect(rr.Header().Get("ETag")).To(Equal(`"` + v + `"`))
	})

	g.DescribeTable(
		"revalidates any other request",
		func(target string) {
			rr := get(target, "")

			Expect(rr.Code).To(Equal(http.StatusOK))
			Expect(rr.Header().Get("Cache-Control")).To(Equal("no-cache"))
			Expect(rr.Header().Get("ETag")).ToNot(BeEmpty())
		},
		g.Entry("no version", "/static/dist/spa.min.js"),
		g.Entry(
			"an earlier release's version",
			"/static/dist/spa.min.js?v=0123456789abcdef",
		),
		g.Entry("a font", "/static/fonts/Inter-Regular.woff2"),
	)

	// A chunk's name is its content's hash, which is what the SPA's own
	// imports ask for: no `?v=`, and nothing to revalidate.
	g.It("keeps a chunk for good by its name alone", func() {
		chunks, err := fs.Glob(webassets.Assets, "static/dist/chunks/*.js")
		Expect(err).ToNot(HaveOccurred())
		Expect(chunks).ToNot(BeEmpty(), "the SPA build emitted no chunk")

		rr := get("/"+chunks[0], "")

		Expect(rr.Code).To(Equal(http.StatusOK))
		Expect(rr.Header().Get("Cache-Control")).
			To(Equal("public, max-age=31536000, immutable"))
	})

	g.It(
		"runs a worker under a policy that compiles WebAssembly and closes the rest",
		func() {
			workers, err := fs.Glob(webassets.Assets, "static/dist/workers/*.js")
			Expect(err).ToNot(HaveOccurred())
			Expect(workers).ToNot(BeEmpty(), "the SPA build emitted no worker")

			rr := get("/"+workers[0], "")

			Expect(rr.Code).To(Equal(http.StatusOK))
			Expect(rr.Header().Get("Content-Security-Policy")).
				To(Equal("default-src 'none'; script-src 'wasm-unsafe-eval'"))
			Expect(rr.Header().Get("Cache-Control")).
				To(Equal("public, max-age=31536000, immutable"))
		},
	)

	g.It("leaves every other asset under the app's policy", func() {
		chunks, err := fs.Glob(webassets.Assets, "static/dist/chunks/*.js")
		Expect(err).ToNot(HaveOccurred())
		for _, target := range []string{"/" + chunks[0], "/static/dist/spa.min.js"} {
			Expect(get(target, "").Header()).
				ToNot(HaveKey("Content-Security-Policy"), target)
		}
	})

	// go:embed skips a file named with a leading "_" unless told otherwise,
	// and the root layout's chunk is one: without it no page renders.
	g.It("embeds every file the SPA build wrote", func() {
		built := os.DirFS("../../../web/static")
		var missing []string
		err := fs.WalkDir(
			built,
			"dist",
			func(p string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return err
				}
				if _, ok := static.versions[p]; !ok {
					missing = append(missing, p)
				}
				return nil
			},
		)
		Expect(err).ToNot(HaveOccurred())
		Expect(missing).To(BeEmpty())
	})

	g.Describe("compression", func() {
		getGzip := func(target, ifNoneMatch string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodGet, target, nil)
			req.Header.Set("Accept-Encoding", "gzip, deflate, br")
			if ifNoneMatch != "" {
				req.Header.Set("If-None-Match", ifNoneMatch)
			}
			rr := httptest.NewRecorder()
			files.ServeHTTP(rr, req)
			return rr
		}

		g.It("gzips a script too, under its own type", func() {
			rr := getGzip("/static/dist/spa.min.js", "")

			Expect(rr.Header().Get("Content-Encoding")).To(Equal("gzip"))
			Expect(rr.Header().Get("Content-Type")).To(HavePrefix("text/javascript"))
		})

		g.It("gzips a stylesheet for a client that takes it", func() {
			raw, err := webassets.Assets.ReadFile("static/css/style.css")
			Expect(err).ToNot(HaveOccurred())

			rr := getGzip("/static/css/style.css", "")

			Expect(rr.Code).To(Equal(http.StatusOK))
			Expect(rr.Header().Get("Content-Encoding")).To(Equal("gzip"))
			Expect(rr.Header().Get("Content-Type")).To(HavePrefix("text/css"))
			Expect(rr.Header().Get("Vary")).To(Equal("Accept-Encoding"))
			Expect(rr.Body.Len()).To(BeNumerically("<", len(raw)/2))
			zr, err := gzip.NewReader(rr.Body)
			Expect(err).ToNot(HaveOccurred())
			Expect(io.ReadAll(zr)).To(Equal(raw))
		})

		g.It("validates the gzipped form on its own tag", func() {
			first := getGzip("/static/dist/spa.min.js", "")
			tag := first.Header().Get("ETag")
			Expect(
				tag,
			).To(Equal(`"` + static.versions["dist/spa.min.js"] + `-gzip"`))

			Expect(getGzip("/static/dist/spa.min.js", tag).Code).
				To(Equal(http.StatusNotModified))
		})

		g.It("sends the file as it is to a client that asks for nothing", func() {
			rr := get("/static/dist/spa.min.js", "")

			Expect(rr.Header().Get("Content-Encoding")).To(BeEmpty())
			// A shared cache must not hand this copy to a gzip client.
			Expect(rr.Header().Get("Vary")).To(Equal("Accept-Encoding"))
		})

		g.It("refuses gzip a client rules out", func() {
			req := httptest.NewRequest(
				http.MethodGet,
				"/static/dist/spa.min.js",
				nil,
			)
			req.Header.Set("Accept-Encoding", "br, gzip;q=0")
			rr := httptest.NewRecorder()
			files.ServeHTTP(rr, req)

			Expect(rr.Header().Get("Content-Encoding")).To(BeEmpty())
		})

		g.It("leaves a font alone: it is compressed already", func() {
			rr := getGzip("/static/fonts/Inter-Regular.woff2", "")

			Expect(rr.Code).To(Equal(http.StatusOK))
			Expect(rr.Header().Get("Content-Encoding")).To(BeEmpty())
		})

		g.It("answers a missing file with 404", func() {
			Expect(getGzip("/static/dist/nope.js", "").Code).
				To(Equal(http.StatusNotFound))
		})
	})

	g.It("answers an unchanged file with 304", func() {
		rr := get(
			"/static/dist/spa.min.js",
			`"`+static.versions["dist/spa.min.js"]+`"`,
		)

		Expect(rr.Code).To(Equal(http.StatusNotModified))
	})
})
