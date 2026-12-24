package book

import (
	"context"
	"log/slog"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/library"
	"github.com/datahearth/streamline/internal/library/removal"
	"github.com/datahearth/streamline/internal/mediaserver"
	"github.com/datahearth/streamline/internal/otelx"
)

// bookFiles lists a book's files, each under the root of its slot.
func bookFiles(b *ent.Book) []removal.File {
	out := make([]removal.File, 0, len(b.Edges.MediaFiles))
	for _, f := range b.Edges.MediaFiles {
		out = append(out, removal.Files(db.BookRoot(string(f.BookKind)), f)...)
	}
	return out
}

// refreshLibraries asks the media servers to rescan the folders of paths,
// under whichever slot root holds each; a root none of them lies under is left
// alone.
func (s *Service) refreshLibraries(ctx context.Context, paths []string) {
	lib := config.Get().Library
	for _, root := range []string{lib.EbookPath, lib.AudiobookPath} {
		var under []string
		for _, p := range paths {
			if library.PathUnderRoot(p, root) {
				under = append(under, p)
			}
		}
		if len(under) > 0 {
			mediaserver.RefreshInBackground(
				ctx, s.ms, mediaserver.KindBook, root, under...,
			)
		}
	}
}

// removePosters drops the cached covers and the photos of the people the
// delete left with nothing: SQLite reuses rowids, so a stale cache entry would
// show on the next row with that id.
func (s *Service) removePosters(ctx context.Context, bookIDs, authorIDs []uint32) {
	for _, id := range bookIDs {
		if err := s.posters.Remove(coverKind, id); err != nil {
			slog.WarnContext(ctx, "book poster was not removed",
				"book.id", id, "error", err)
		}
	}
	for _, id := range authorIDs {
		if err := s.posters.Remove(photoKind, id); err != nil {
			slog.WarnContext(ctx, "author poster was not removed",
				"author.id", id, "error", err)
		}
	}
}

// DeleteBook removes a book through the schema's cascades, and its files too
// when asked. A volume is refused: it would come back at the next refresh, so
// it goes with its series.
func (s *Service) DeleteBook(
	ctx context.Context,
	id uint32,
	deleteFiles bool,
) error {
	ctx, span := tracer.Start(ctx, "book.delete",
		trace.WithAttributes(
			attribute.Int("book.id", int(id)),
			attribute.Bool("delete_files", deleteFiles),
		))
	defer span.End()

	row, err := s.GetBook(ctx, id)
	if err != nil {
		return otelx.RecordSpanError(span, err)
	}
	if row.Edges.Series != nil {
		return otelx.RecordSpanError(span, ErrSeriesVolume)
	}
	var stat db.FileStat
	if deleteFiles {
		// From here on the delete goes through whatever becomes of the caller:
		// measuring a long list of files on slow storage outlasts a client.
		ctx = context.WithoutCancel(ctx)
		if stat, err = removal.Identify(ctx, bookFiles(row)); err != nil {
			return otelx.RecordSpanError(span, err)
		}
	}
	orphans, err := s.db.DeleteBook(ctx, id, stat)
	if err != nil {
		return otelx.RecordSpanError(span, err)
	}
	if deleteFiles {
		s.removals.Start(ctx)
	}
	s.removePosters(ctx, []uint32{id}, orphans)
	slog.InfoContext(ctx, "book deleted", "book.id", id)
	return nil
}

// DeleteSeries removes a series with its volumes, their files and records.
func (s *Service) DeleteSeries(
	ctx context.Context,
	id uint32,
	deleteFiles bool,
) error {
	ctx, span := tracer.Start(ctx, "book.delete_series",
		trace.WithAttributes(
			attribute.Int("series.id", int(id)),
			attribute.Bool("delete_files", deleteFiles),
		))
	defer span.End()

	row, err := s.GetSeries(ctx, id)
	if err != nil {
		return otelx.RecordSpanError(span, err)
	}
	volumeIDs := make([]uint32, 0, len(row.Edges.Volumes))
	var files []removal.File
	for _, v := range row.Edges.Volumes {
		volumeIDs = append(volumeIDs, v.ID)
		files = append(files, bookFiles(v)...)
	}
	var stat db.FileStat
	if deleteFiles {
		// From here on the delete goes through whatever becomes of the caller:
		// measuring a long list of files on slow storage outlasts a client.
		ctx = context.WithoutCancel(ctx)
		if stat, err = removal.Identify(ctx, files); err != nil {
			return otelx.RecordSpanError(span, err)
		}
	}
	orphans, err := s.db.DeleteSeries(ctx, id, stat)
	if err != nil {
		return otelx.RecordSpanError(span, err)
	}
	if deleteFiles {
		s.removals.Start(ctx)
	}
	s.removePosters(ctx, volumeIDs, orphans)
	slog.InfoContext(
		ctx,
		"series deleted",
		"series.id",
		id,
		"volumes",
		len(volumeIDs),
	)
	return nil
}
