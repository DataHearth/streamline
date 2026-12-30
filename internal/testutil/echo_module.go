package testutil

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// EchoModule returns the path of a build of the echo extension
// (internal/extension/testdata/echo): "echo.wasm", or "echo-full.wasm" which
// asks for more grants. The first call of a suite compiles both.
func EchoModule(name string) string {
	GinkgoHelper()
	dir, err := buildEcho()
	Expect(err).NotTo(HaveOccurred())
	return filepath.Join(dir, name)
}

// `go test ./...` runs several suites at once. The lock makes them build one
// after the other: the first compiles, and go build leaves the files alone for
// the next ones, so none is rewritten while a suite reads it.
var buildEcho = sync.OnceValues(func() (dir string, err error) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return "", errors.New("locate the echo extension")
	}
	dir = filepath.Join(filepath.Dir(file), "../extension/testdata/echo")

	lock, err := os.Open(dir)
	if err != nil {
		return "", err
	}
	// Closing the folder releases the lock, and so does a killed test.
	defer func() { err = errors.Join(err, lock.Close()) }()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return "", fmt.Errorf("lock the echo extension: %w", err)
	}

	for name, ldflags := range map[string]string{
		"echo.wasm":      "",
		"echo-full.wasm": "-X main.extra=1",
	} {
		//nolint:gosec // every argument is a constant of this function
		cmd := exec.Command(
			"go",
			"build",
			"-buildmode=c-shared",
			"-ldflags",
			ldflags,
			"-o",
			name,
			".",
		)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
		if out, err := cmd.CombinedOutput(); err != nil {
			return "", fmt.Errorf("build %s: %w\n%s", name, err, out)
		}
	}
	return dir, nil
})
