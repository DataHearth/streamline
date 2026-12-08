// Package buildinfo holds the build-time identity of the running binary.
// Values default to the empty string; goreleaser populates them via ldflags
// (see .goreleaser.yaml). Code that needs to surface the version (CLI
// --version, settings page, error reports) reads from here so the same
// strings appear everywhere.
package buildinfo

// Injected by goreleaser via:
//
//	-ldflags "-X 'github.com/datahearth/streamline/internal/buildinfo.Version=...'"
var (
	Version = ""
	Commit  = ""
	Date    = ""
)

// ID names the build: its version and the commit it was cut from, since an
// edge image keeps one version across commits. The placeholders a build
// writes when it knows neither (the Dockerfile's dev and none, nix's commit)
// name nothing, so a nix build is known by its version alone, and a binary
// that names no version (go build, go run, a Dockerfile build without its
// arguments) has no identity to compare and returns "".
func ID() string {
	version, commit := known(Version), known(Commit)
	switch {
	case version == "":
		return ""
	case commit == "":
		return version
	}
	return version + "+" + commit
}

func known(s string) string {
	switch s {
	case "dev", "none", "nix", "unknown":
		return ""
	}
	return s
}
