package web

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"net/http"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"

	webassets "github.com/datahearth/streamline/web"
)

// shellRef is a stylesheet or script a shell links. Fonts stay unversioned:
// the CSS loads them by their bare URL, and a versioned preload would fetch
// each one twice.
//
// So does the SPA's entry, for the same reason with a worse outcome: a chunk
// that imports from it does so by its bare URL, and a browser takes two URLs
// for two modules, so a versioned entry can run a second copy of the Svelte
// runtime beside the first, in which no component can register an effect. It
// revalidates against its ETag on each load instead, and is a few bytes that
// load the first chunk.
var shellRef = regexp.MustCompile(
	`((?:href|src)="/static/((?:css|dist|js)/[^"?]+))"`,
)

// spaEntry is the SPA's entry module, below static/.
const spaEntry = "dist/spa.min.js"

// chunksDir holds the SPA's chunks. The bundler names each after its content,
// so the name alone says the file never changes.
const chunksDir = "dist/chunks/"

// workersDir holds the SPA's web workers, named after their content too.
const workersDir = "dist/workers/"

// workerCSP is the policy a worker runs under in place of the app's: a worker
// takes its policy from its own response, not from the page that starts it.
// 'wasm-unsafe-eval' lets it compile WebAssembly, which script-src 'self'
// refuses, and no policy can name one module by URL or by hash. The page
// keeps the app's policy, and everything else is closed here: a worker is
// handed what it needs by message, and can neither fetch nor import.
const workerCSP = "default-src 'none'; script-src 'wasm-unsafe-eval'"

type staticAssets struct {
	// versions holds each embedded file's content hash, by its path below
	// static/.
	versions map[string]string
	spaShell []byte
	apiDocs  []byte
	// gz holds the gzipped form of the text assets served so far, by path.
	gz sync.Map
}

// compressible reports the assets worth gzipping: the fonts and images are
// compressed formats already.
func compressible(p string) bool {
	switch path.Ext(p) {
	case ".js", ".css", ".json", ".svg", ".wasm":
		return true
	}
	return false
}

// gzipped returns the gzipped form of an embedded asset, compressed on its
// first request and kept: the assets never change while the process runs.
func (a *staticAssets) gzipped(p string) ([]byte, error) {
	if body, ok := a.gz.Load(p); ok {
		return body.([]byte), nil
	}
	raw, err := webassets.Assets.ReadFile("static/" + p)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	if _, err := zw.Write(raw); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	a.gz.Store(p, buf.Bytes())
	return buf.Bytes(), nil
}

var static = loadStatic()

// loadStatic panics on an unreadable file: the assets are embedded, so that is
// a broken build.
func loadStatic() *staticAssets {
	versions := map[string]string{}
	err := fs.WalkDir(
		webassets.Assets,
		"static",
		func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			raw, err := webassets.Assets.ReadFile(p)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(raw)
			versions[strings.TrimPrefix(p, "static/")] = hex.EncodeToString(sum[:8])
			return nil
		},
	)
	if err != nil {
		panic("hash the embedded static assets: " + err.Error())
	}
	versioned := func(shell []byte) []byte {
		return shellRef.ReplaceAllFunc(shell, func(ref []byte) []byte {
			m := shellRef.FindSubmatch(ref)
			v, ok := versions[string(m[2])]
			if !ok || string(m[2]) == spaEntry {
				return ref
			}
			return []byte(string(m[1]) + "?v=" + v + `"`)
		})
	}
	return &staticAssets{
		versions: versions,
		spaShell: versioned(webassets.SPAShell),
		apiDocs:  versioned(webassets.APIDocsShell),
	}
}

// staticFiles serves the embedded assets. The shells link their stylesheets
// and scripts with `?v=` set to the file's hash, and a chunk or a worker carries
// its hash in its name: neither URL ever changes content, so both are cached for good.
// Any other request revalidates against the ETag, so a new release reaches
// the browser on its next load. Scripts, stylesheets and the other text
// assets go out gzipped to a client that takes it.
func staticFiles(files http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		v, ok := static.versions[p]
		if !ok {
			files.ServeHTTP(w, r)
			return
		}
		worker := strings.HasPrefix(p, workersDir)
		if worker {
			w.Header().Set("Content-Security-Policy", workerCSP)
		}
		if r.URL.Query().Get("v") == v || strings.HasPrefix(p, chunksDir) || worker {
			w.Header().
				Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		w.Header().Set("ETag", `"`+v+`"`)
		if !compressible(p) {
			files.ServeHTTP(w, r)
			return
		}
		// The answer depends on the request's Accept-Encoding either way.
		w.Header().Add("Vary", "Accept-Encoding")
		body, err := static.gzipped(p)
		if err != nil || !acceptsGzip(r) {
			files.ServeHTTP(w, r)
			return
		}
		// Another representation, so another validator.
		w.Header().Set("ETag", `"`+v+`-gzip"`)
		w.Header().Set("Content-Encoding", "gzip")
		http.ServeContent(w, r, p, time.Time{}, bytes.NewReader(body))
	})
}

func acceptsGzip(r *http.Request) bool {
	for enc := range strings.SplitSeq(r.Header.Get("Accept-Encoding"), ",") {
		name, params, _ := strings.Cut(strings.TrimSpace(enc), ";")
		if name == "gzip" && strings.TrimSpace(params) != "q=0" {
			return true
		}
	}
	return false
}
