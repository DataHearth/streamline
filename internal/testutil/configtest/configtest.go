// Package configtest provides config-singleton setup helpers for tests. Kept
// separate from internal/testutil to avoid an import cycle: testutil is
// imported by config's own internal test suite, but this helper depends on
// internal/config.
package configtest

import (
	"bytes"
	"os"
	"path/filepath"

	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/providers/confmap"
	"github.com/knadh/koanf/v2"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/testutil"
)

// Setup seeds the process-wide config singleton with defaults plus any
// caller-supplied overrides, registers a DeferCleanup to reset the singleton,
// and returns the resulting *config.Config.
//
// The data_dir key is automatically pointed at a Ginkgo-managed temp
// directory because config validation requires it to exist on disk.
// Overrides merge on top of defaults + the tmp data_dir — they use the same
// nested map shape as the YAML config file.
//
// Intended for use in BeforeEach or BeforeSuite:
//
//	BeforeEach(func() { configtest.Setup(map[string]any{
//	    "auth": map[string]any{
//	        "session_secret": "test-session-secret",
//	        "session_ttl":    "1h",
//	    },
//	}) })
func Setup(overrides ...map[string]any) *config.Config {
	GinkgoHelper()
	// The loader reads STREAMLINE_* over the overrides; a spec's config is
	// only the spec's when the session's own variables are out of the way.
	DeferCleanup(testutil.IsolateEnv())
	raw := marshalOverrides(GinkgoT().TempDir(), overrides)
	Expect(config.LoadReader(bytes.NewReader(raw))).To(Succeed())
	DeferCleanup(config.ResetForTest)
	return config.Get()
}

// SetupFile mirrors Setup but writes a YAML file to a temp dir and calls
// config.Load(path), so config.Update has a backing file to write back to.
// Required whenever anything under test can reach config.Update — a single
// mutating endpoint anywhere in a wired-app suite is enough, since Update
// returns ErrNoPath without a file. Setup suffices for read-only tests.
func SetupFile(overrides ...map[string]any) *config.Config {
	GinkgoHelper()
	DeferCleanup(testutil.IsolateEnv())
	dir := GinkgoT().TempDir()
	raw := marshalOverrides(dir, overrides)
	path := filepath.Join(dir, "config.yaml")
	Expect(os.WriteFile(path, raw, 0o644)).To(Succeed())
	_, err := config.Load(path)
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(config.ResetForTest)
	return config.Get()
}

func marshalOverrides(tmpDir string, overrides []map[string]any) []byte {
	GinkgoHelper()
	downloadDir := filepath.Join(tmpDir, "downloads")
	Expect(os.MkdirAll(downloadDir, 0o755)).To(Succeed())
	// The library roots default to /media/*, which a wired app creates at
	// boot — keep that inside the Ginkgo temp dir instead of the real FS.
	base := map[string]any{
		"data_dir": tmpDir,
		"library": map[string]any{
			"download_path": downloadDir,
			"movie_path":    filepath.Join(tmpDir, "movies"),
			"series_path":   filepath.Join(tmpDir, "series"),
		},
		// The free-space check asks the host's real disk. Under the default
		// reserve of 10 GB a spec that grabs or uploads a few bytes passes or
		// fails with how full the machine running it is; a spec about the
		// reserve sets one.
		"download": map[string]any{"space_reserve_gb": 0},
	}
	k := koanf.New(".")
	Expect(k.Load(confmap.Provider(base, "."), nil)).To(Succeed())
	for _, o := range overrides {
		Expect(k.Load(confmap.Provider(o, "."), nil)).To(Succeed())
	}
	raw, err := k.Marshal(yaml.Parser())
	Expect(err).NotTo(HaveOccurred())
	return raw
}
