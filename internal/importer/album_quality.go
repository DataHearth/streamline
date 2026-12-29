package importer

import (
	"context"
	"log/slog"
	"path/filepath"
	"strings"

	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/library"
	"github.com/datahearth/streamline/internal/library/albumimport"
	"github.com/datahearth/streamline/internal/quality"
)

// assessAlbumFile classifies one source file: measured when ffprobe is
// available and answers, otherwise read off the extension (a lossless one is
// lossless, never hi-res) or, for a lossy file, off what the grabbed release's
// name claimed.
func (w *Worker) assessAlbumFile(
	ctx context.Context,
	path string,
	claim library.ParsedMusicRelease,
) albumimport.Quality {
	if config.Get().FFmpeg.Enabled && w.probe != nil && w.probe.Available() {
		info, err := w.probe.ProbeAudio(ctx, path)
		if err == nil {
			facts := library.AudioFactsFromProbe(info)
			t, ok := quality.AudioTierOf(facts)
			return albumimport.Quality{
				Tier: t, Known: ok, Probed: true,
				BitDepth: facts.BitDepth, SampleRateHz: facts.SampleRateHz,
			}
		}
		slog.WarnContext(ctx, "album import: probe failed, tier not verified",
			"file", filepath.Base(path), "error", err)
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".flac":
		return albumimport.Quality{Tier: quality.TierLossless, Known: true}
	}
	if claim.TierKnown && !claim.Facts.Lossless {
		return albumimport.Quality{Tier: claim.Tier, Known: true}
	}
	return albumimport.Quality{}
}
