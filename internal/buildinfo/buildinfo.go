// Package buildinfo holds the build-time identity of the running binary.
// Values default to the empty string; goreleaser populates them via ldflags
// (see .goreleaser.yaml). Code that needs to surface the version (CLI
// --version, settings page, error reports) reads from here so the same
// strings appear everywhere.
package buildinfo

import (
	"strings"
	"unicode"
)

// Injected by goreleaser via:
//
//	-ldflags "-X 'github.com/datahearth/streamline/internal/buildinfo.Version=...'"
var (
	Version = ""
	Commit  = ""
	Date    = ""
)

// ID names the build: its version and the commit it was cut from, since an
// edge image keeps one version across commits. It is spelled the same by every
// build of one commit: goreleaser writes the version without its "v" and a
// short commit, an image the tag as pushed (the VAAPI image's with its -vaapi
// suffix) and the full commit, so a "v" before a digit and the suffix are
// dropped and the commit is cut to commitLen lowercase characters. The
// placeholders a build writes when it knows neither (the Dockerfile's dev and
// none, nix's commit outside a git checkout) name nothing, so such a nix build
// is known by its version alone, and a binary that names no version (go build,
// go run, a Dockerfile build without its arguments) has no identity to compare
// and returns "".
func ID() string {
	version := strings.TrimSuffix(known(Version), vaapiSuffix)
	if len(version) > 1 && version[0] == 'v' && unicode.IsDigit(rune(version[1])) {
		version = version[1:]
	}
	commit := strings.ToLower(known(Commit))
	if len(commit) > commitLen {
		commit = commit[:commitLen]
	}
	switch {
	case version == "":
		return ""
	case commit == "":
		return version
	}
	return version + "+" + commit
}

// commitLen is git's shortest abbreviation, which goreleaser's ShortCommit
// never goes below.
const commitLen = 7

// vaapiSuffix ends the version of the VAAPI image, which is the default
// image's build with another runtime.
const vaapiSuffix = "-vaapi"

func known(s string) string {
	switch s {
	case "dev", "none", "nix":
		return ""
	}
	return s
}
