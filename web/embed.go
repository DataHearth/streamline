package web

import "embed"

// Assets holds everything served under /static/. static/dist is embedded with
// all: because a directory pattern leaves out the files named with a leading
// "_" or ".", and the bundler names a chunk after its source:
// routes/_module.svelte and routes/[id].svelte both give one.
//
//go:embed static/css/style.css
//go:embed static/css/docs.min.css
//go:embed static/js/docs.min.js
//go:embed all:static/dist
//go:embed static/fonts
//go:embed static/images
//go:embed static/manifest.json
var Assets embed.FS

//go:embed app/index.html
var SPAShell []byte

//go:embed api_docs.html
var APIDocsShell []byte
