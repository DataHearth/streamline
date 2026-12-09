package music

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/datahearth/streamline/internal/db"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/internal/library"
	"github.com/datahearth/streamline/internal/library/audiotags"
	"github.com/datahearth/streamline/internal/metadata"
	"github.com/datahearth/streamline/internal/observability"
	"github.com/datahearth/streamline/internal/otelx"
)

const (
	coverKind = "albums"

	coverSourceEmbedded     = "embedded"
	coverSourceFolder       = "folder"
	coverSourceDeezerUPC    = "deezer_upc"
	coverSourceDeezerSearch = "deezer_search"
	coverSourceCAA          = "caa"
	coverSourceNone         = "none"
)

var (
	meter = otel.Meter("github.com/datahearth/streamline/internal/media/music")

	coverResolutions = otelx.Must(meter.Int64Counter(
		"streamline.music.cover_resolutions",
		metric.WithDescription("Album cover resolutions by the source that won"),
	))
)

var (
	folderCoverNames = []string{"cover", "folder", "front"}
	folderCoverExts  = []string{".jpg", ".jpeg", ".png"}
)

// CoverResolver is what the adoption and import paths call once an album's
// files are on disk, so they do not depend on the whole service.
type CoverResolver interface {
	// ResolveCoversInBackground resolves each album's cover off the caller's
	// goroutine and never reports failure: a missing cover must not fail the
	// add, adopt or import that triggered it.
	ResolveCoversInBackground(ctx context.Context, albumIDs ...uint32)
}

var _ CoverResolver = (*Service)(nil)

func (s *Service) ResolveCoversInBackground(
	ctx context.Context,
	albumIDs ...uint32,
) {
	if len(albumIDs) == 0 {
		return
	}
	s.background.Start(context.WithoutCancel(ctx), func(bg context.Context) {
		defer observability.RecoverPanic(bg, "music.resolve_covers", nil)
		for _, id := range albumIDs {
			a, err := s.db.FindAlbumByID(bg, id)
			if err != nil {
				slog.WarnContext(bg, "album cover lookup failed",
					"album.id", id, "error", err)
				continue
			}
			s.resolveCover(bg, a)
		}
	})
}

// hasCover reports whether a poster is already cached for the album.
func (s *Service) hasCover(albumID uint32) bool {
	st, err := os.Stat(s.posters.Path(coverKind, albumID))
	return err == nil && st.Size() > 0
}

// refreshCoversInBackground is ResolveCoversInBackground for a metadata
// refresh: the remote sources are asked again even when a cover is cached,
// so a corrected upstream cover reaches the album.
func (s *Service) refreshCoversInBackground(
	ctx context.Context,
	albumIDs ...uint32,
) {
	if len(albumIDs) == 0 {
		return
	}
	s.background.Start(context.WithoutCancel(ctx), func(bg context.Context) {
		defer observability.RecoverPanic(bg, "music.refresh_covers", nil)
		for _, id := range albumIDs {
			a, err := s.db.FindAlbumByID(bg, id)
			if err != nil {
				slog.WarnContext(bg, "album cover lookup failed",
					"album.id", id, "error", err)
				continue
			}
			s.coverFrom(bg, a, true)
		}
	})
}

// resolveCover stores the album's cover from the first source that yields an
// image: a picture embedded in one of its files, a cover file beside them,
// Deezer by barcode, Deezer by search, then the Cover Art Archive. The local
// sources run even when a cover is cached, since the album's own artwork
// outranks a downloaded one; the remote ones only when none is. It takes the
// album with its artist, tracks and their media files loaded.
func (s *Service) resolveCover(ctx context.Context, a *ent.Album) {
	s.coverFrom(ctx, a, false)
}

// coverFrom is resolveCover; fresh asks the remote sources even over a
// cached cover, which stays when none of them yields one.
func (s *Service) coverFrom(ctx context.Context, a *ent.Album, fresh bool) {
	ctx, span := tracer.Start(ctx, "music.resolve_cover",
		trace.WithAttributes(attribute.Int64("album.id", int64(a.ID))))
	defer span.End()

	before := s.coverHash(a.ID)
	defer func() {
		// A new cover changes what the tag writer embeds and leaves beside
		// the files; under managed the album is queued, and the hash settles
		// a resolve that stored the same bytes again without a write.
		if after := s.coverHash(a.ID); after != "" && after != before {
			s.tagsChanged(ctx, a.ID)
		}
	}()

	var errs []error
	source := s.localCover(ctx, a, &errs)
	if source == "" && !fresh && s.hasCover(a.ID) {
		span.SetAttributes(attribute.String("cover.source", "cached"))
		if len(errs) > 0 {
			err := otelx.RecordSpanError(span, errors.Join(errs...))
			slog.WarnContext(ctx, "album cover kept, local sources failed",
				"album.id", a.ID, "error", err)
		}
		return
	}
	if source == "" {
		source = s.remoteCover(ctx, a, &errs)
	}
	span.SetAttributes(attribute.String("cover.source", source))
	coverResolutions.Add(ctx, 1, metric.WithAttributes(
		attribute.String("source", source)))
	if source == coverSourceNone && len(errs) > 0 {
		err := otelx.RecordSpanError(span, errors.Join(errs...))
		slog.WarnContext(ctx, "album cover not resolved",
			"album.id", a.ID, "error", err)
	}
}

func (s *Service) localCover(
	ctx context.Context,
	a *ent.Album,
	errs *[]error,
) string {
	files := make([]*ent.MediaFile, 0, len(a.Edges.Tracks))
	for _, t := range a.Edges.Tracks {
		files = append(files, db.PresentFiles(t.Edges.MediaFiles)...)
	}
	if len(files) == 0 {
		return ""
	}

	for _, mf := range files {
		data, mime, err := audiotags.Picture(mf.Path)
		if err != nil {
			*errs = append(*errs, err)
			continue
		}
		if data == nil || (mime != "" && !strings.HasPrefix(mime, "image/")) {
			continue
		}
		if mf.TagsArtHash != "" && audiotags.ArtHash(data) == mf.TagsArtHash {
			// The copy the tag writer embedded, not the album's own art: a
			// downscaled cache would otherwise replace the cache, again on
			// every resolve.
			continue
		}
		if err := s.posters.Put(
			ctx,
			coverKind,
			a.ID,
			bytes.NewReader(data),
		); err != nil {
			*errs = append(*errs, err)
			continue
		}
		return coverSourceEmbedded
	}

	cover, err := folderCover(a, filepath.Dir(files[0].Path))
	if err != nil {
		*errs = append(*errs, err)
		return ""
	}
	if cover == "" {
		return ""
	}
	if err := s.putFile(ctx, a.ID, cover); err != nil {
		*errs = append(*errs, err)
		return ""
	}
	return coverSourceFolder
}

func (s *Service) putFile(ctx context.Context, albumID uint32, path string) error {
	//nolint:gosec // path is a cover file found beside the album's own media
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return s.posters.Put(ctx, coverKind, albumID, f)
}

// coverHash identifies the cached cover, empty when there is none.
func (s *Service) coverHash(albumID uint32) string {
	data, err := os.ReadFile(s.posters.Path(coverKind, albumID))
	if err != nil || len(data) == 0 {
		return ""
	}
	return audiotags.ArtHash(data)
}

// ownSidecar reports the cover file the tag writer left beside the album's
// files: the cache's own copy, never a source of it.
func ownSidecar(a *ent.Album, path string) bool {
	if a.ArtSidecarHash == "" {
		return false
	}
	//nolint:gosec // path is a cover file found beside the album's own media
	data, err := os.ReadFile(path)
	return err == nil && audiotags.ArtHash(data) == a.ArtSidecarHash
}

// folderCover finds cover|folder|front.jpg|jpeg|png in dir, any case, in that
// order of preference, "" when there is none. The tag writer's own cover
// file is passed over: one someone added beside it is the album's art.
func folderCover(a *ent.Album, dir string) (string, error) {
	found, err := findImages(dir, folderCoverNames)
	if err != nil {
		return "", err
	}
	for _, f := range found {
		if !ownSidecar(a, f) {
			return f, nil
		}
	}
	return "", nil
}

func (s *Service) remoteCover(
	ctx context.Context,
	a *ent.Album,
	errs *[]error,
) string {
	fetch := func(src, source string) string {
		if err := s.posters.Fetch(ctx, coverKind, a.ID, src); err != nil {
			*errs = append(*errs, err)
			return ""
		}
		return source
	}

	if s.covers != nil && a.Barcode != "" {
		src, err := s.covers.CoverByUPC(ctx, a.Barcode)
		if err != nil {
			*errs = append(*errs, err)
		} else if src != "" {
			if got := fetch(src, coverSourceDeezerUPC); got != "" {
				return got
			}
		}
	}

	if artist := a.Edges.Artist; s.covers != nil && artist != nil {
		hit, err := s.covers.SearchCover(ctx, artist.Name, a.Title)
		if err != nil {
			*errs = append(*errs, err)
		} else if hit != nil && library.TitleMatchesStrict(hit.ArtistName, artist.Name) {
			if got := fetch(hit.CoverURL, coverSourceDeezerSearch); got != "" {
				return got
			}
		}
	}

	if src := metadata.CoverArtURL(a.Mbid); src != "" {
		if got := fetch(src, coverSourceCAA); got != "" {
			return got
		}
	}
	return coverSourceNone
}
