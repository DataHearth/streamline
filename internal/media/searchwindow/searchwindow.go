// Package searchwindow holds the throttles shared by the backlog searches of
// the music and book verticals. It mirrors the unexported window logic in
// internal/rss/missing.go so those packages need not import rss.
package searchwindow

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/download"
	"github.com/datahearth/streamline/internal/indexer"
	"github.com/datahearth/streamline/internal/scheduler"
)

// Window holds the library knobs that gate which rows a search pass may
// touch. Read fresh at the start of every pass: config is hot-editable.
type Window struct {
	MaxGrabFailures  uint8
	NotSearchedSince time.Time
}

// Current returns the window for this pass. A manual run waives both
// throttles: a cap no counter reaches and a cutoff every past search predates.
func Current(ctx context.Context) (Window, error) {
	if scheduler.Manual(ctx) {
		return Window{
			MaxGrabFailures:  math.MaxUint8,
			NotSearchedSince: time.Now(),
		}, nil
	}
	c := config.Get()
	cooldown, err := time.ParseDuration(c.Library.NoMatchCooldown)
	if err != nil {
		return Window{}, fmt.Errorf("parse library.no_match_cooldown: %w", err)
	}
	return Window{
		MaxGrabFailures:  c.Library.MaxGrabFailures,
		NotSearchedSince: time.Now().Add(-cooldown),
	}, nil
}

// ReleaseBlameless reports whether a failed grab says nothing against the
// release: the indexer or the download client did not answer, or answered
// that it cannot take anything right now (credentials refused, an unexpected
// or malformed answer, the engine at its torrent cap, a full disk), or the
// title is already downloading or its torrent already in the client.
//
// grab_failures is a strike count against a *release choice*, and nothing
// resets it but a successful grab — so counting one of these retires the item
// permanently after max_grab_failures (3 by default) unlucky ticks. A flaky
// Prowlarr or a mistyped client password would do exactly that to a library:
// titles with clean, accepted releases stop being searched at all, since the
// eligibility query gates on the same counter, leaving no symptom beyond a row
// that sits "wanted" forever. Anything not named here is a strike, so a
// release whose link is dead or whose torrent cannot be read is given up on.
func ReleaseBlameless(err error) bool {
	for _, blameless := range []error{
		download.ErrUnreachable,
		download.ErrUnauthorized,
		download.ErrUnexpectedStatus,
		download.ErrBadResponse,
		download.ErrClientFull,
		download.ErrNoSpace,
		download.ErrAlreadyDownloading,
		download.ErrTorrentAlreadyExists,
		indexer.ErrUnreachable,
	} {
		if errors.Is(err, blameless) {
			return true
		}
	}
	return false
}
