// Package imagetest pulls the images container specs start, ahead of
// testcontainers, so that a failed pull fails with the registry's own message.
package imagetest

import (
	"context"
	"errors"
	"fmt"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/pkg/authconfig"
	"github.com/moby/moby/client"
	"github.com/testcontainers/testcontainers-go"
)

const (
	pullAttempts = 3
	pullBackoff  = 5 * time.Second
)

// Pull puts image in the local store so that testcontainers.Run or
// GenericContainer finds it and skips its own pull. testcontainers-go v0.45
// drains the pull response without decoding it: a failure the daemon reports
// inside the stream, after it has already answered 200 (a registry refusing a
// blob, say), is dropped, and the create that follows fails with a bare "No
// such image". Wait decodes the stream and returns that failure.
func Pull(ctx context.Context, image string) error {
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

	// Registries rate-limit anonymous pulls from CI (ghcr.io has answered
	// these specs' pulls with 429 TOOMANYREQUESTS), and neither the daemon
	// nor testcontainers retries that. A refusal that says the pin or the
	// credentials are wrong is final.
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
