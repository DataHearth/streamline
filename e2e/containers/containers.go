// Package containers starts real external services in Docker for the
// container-labeled e2e specs. A started container is reaped by
// testcontainers' ryuk when the process exits rather than torn down per spec,
// which keeps lazy sync.Once startup scope-free under Ginkgo; only a failed
// start is terminated eagerly, since ryuk can be disabled.
package containers

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/pkg/authconfig"
	"github.com/moby/moby/client"
	. "github.com/onsi/ginkgo/v2"
	"github.com/testcontainers/testcontainers-go"
)

const (
	enableEnv = "STREAMLINE_E2E_CONTAINERS"

	logTailLines = 20
	logTailGrace = 10 * time.Second

	pullAttempts = 3
	pullBackoff  = 5 * time.Second
)

// Require skips the calling spec unless container runs are explicitly
// enabled AND a Docker daemon is reachable. STREAMLINE_E2E_CONTAINERS is set
// by `task test:e2e:containers`; the env gate keeps a bare `task test` (no
// label filter) from silently launching containers on dev machines.
func Require() {
	GinkgoHelper()
	if os.Getenv(enableEnv) == "" {
		Skip("container specs disabled — run via task test:e2e:containers")
	}
	provider, err := testcontainers.NewDockerProvider()
	if err != nil {
		Skip("no Docker daemon reachable: " + err.Error())
	}
	// Building the provider falls back to an env-derived client without ever
	// touching the socket, so it succeeds against a dead daemon. Health is the
	// call that proves the socket answers; it closes the provider either way.
	if err := provider.Health(context.Background()); err != nil {
		Skip("no Docker daemon reachable: " + err.Error())
	}
}

// logTail renders a container's last lines for an error message. It tolerates
// a nil container — a start can fail before one exists — and a ctx already
// past its deadline, which is the state a pull or readiness timeout leaves
// behind and precisely when the logs are worth reading.
func logTail(ctx context.Context, c *testcontainers.DockerContainer) string {
	if c == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), logTailGrace)
	defer cancel()

	rc, err := c.Logs(ctx)
	if err != nil {
		return "\ncontainer logs unavailable: " + err.Error()
	}
	defer rc.Close()

	raw, err := io.ReadAll(rc)
	if err != nil && len(raw) == 0 {
		return "\ncontainer logs unreadable: " + err.Error()
	}
	lines := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
	if len(lines) > logTailLines {
		lines = lines[len(lines)-logTailLines:]
	}
	return "\n" + strings.Join(lines, "\n")
}

// pullImage puts image in the local store so that testcontainers.Run finds it
// and skips its own pull. testcontainers-go v0.45 drains the pull response
// without decoding it: a failure the daemon reports inside the stream, after
// it has already answered 200 (a registry refusing a blob, say), is dropped,
// and the create that follows fails with a bare "No such image". Wait decodes
// the stream and returns that failure.
func pullImage(ctx context.Context, image string) error {
	cli, err := testcontainers.NewDockerClientWithOpts(ctx)
	if err != nil {
		return err
	}
	defer cli.Close()

	_, err = cli.ImageInspect(ctx, image)
	if err == nil {
		return nil
	}
	if !cerrdefs.IsNotFound(err) {
		return err
	}

	var opts client.ImagePullOptions
	// The same credentials testcontainers would send; none is the usual case
	// (CI pulls these public images anonymously).
	if _, auth, err := testcontainers.DockerImageAuth(ctx, image); err == nil {
		if opts.RegistryAuth, err = authconfig.Encode(auth); err != nil {
			return err
		}
	}

	// ghcr.io answers a share of CI's anonymous pulls with 429
	// TOOMANYREQUESTS, which neither the daemon nor testcontainers retries.
	// A refusal that says the pin or the credentials are wrong is final.
	var errs []error
	for attempt := 1; ; attempt++ {
		err := pullOnce(ctx, cli, image, opts)
		if err == nil {
			return nil
		}
		errs = append(errs, fmt.Errorf("attempt %d: %w", attempt, err))
		if attempt == pullAttempts || finalPullError(err) {
			return fmt.Errorf("pull %s: %w", image, errors.Join(errs...))
		}
		select {
		case <-ctx.Done():
			errs = append(errs, ctx.Err())
			return fmt.Errorf("pull %s: %w", image, errors.Join(errs...))
		case <-time.After(time.Duration(attempt) * pullBackoff):
		}
	}
}

func pullOnce(
	ctx context.Context,
	cli *testcontainers.DockerClient,
	image string,
	opts client.ImagePullOptions,
) error {
	resp, err := cli.ImagePull(ctx, image, opts)
	if err != nil {
		return err
	}
	defer resp.Close()
	return resp.Wait(ctx)
}

func finalPullError(err error) bool {
	return cerrdefs.IsNotFound(err) ||
		cerrdefs.IsUnauthorized(err) ||
		cerrdefs.IsPermissionDenied(err) ||
		cerrdefs.IsInvalidArgument(err) ||
		errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded)
}
