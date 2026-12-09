package music

import (
	"context"
	"log/slog"
	"os"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/library"
	"github.com/datahearth/streamline/internal/metadata"
	"github.com/datahearth/streamline/internal/observability"
	"github.com/datahearth/streamline/internal/otelx"
)

// fillDetailsInBackground runs the overview and photo steps off the caller's
// goroutine and never reports failure: neither may fail an add or a refresh.
func (s *Service) fillDetailsInBackground(
	ctx context.Context,
	artistID uint32,
	force bool,
) {
	bg := trace.ContextWithSpanContext(
		context.WithoutCancel(ctx),
		trace.SpanContext{},
	)
	s.background.Start(bg, func(bg context.Context) {
		defer observability.RecoverPanic(bg, "music.artist_details", nil)
		s.fillDetails(bg, artistID, force)
	})
}

func (s *Service) hasPhoto(artistID uint32) bool {
	st, err := os.Stat(s.posters.Path(artistKind, artistID))
	return err == nil && st.Size() > 0
}

// fillDetails fetches the artist's Wikipedia overview in every locale and
// its photo, once when the artist is added and again on every refresh
// (force). A refresh that finds nothing keeps what is stored.
func (s *Service) fillDetails(ctx context.Context, artistID uint32, force bool) {
	ctx, span := tracer.Start(ctx, "music.fill_artist_details",
		trace.WithAttributes(attribute.Int64("artist.id", int64(artistID))))
	defer span.End()

	a, err := s.db.FindArtistRow(ctx, artistID)
	if err != nil {
		if !ent.IsNotFound(err) {
			otelx.RecordSpanError(span, err)
			slog.WarnContext(ctx, "artist details: lookup failed",
				"artist.id", artistID, "error", err)
		}
		return
	}

	var params db.ArtistDetailsParams
	if s.overviews != nil && a.WikidataID != "" &&
		(a.DetailsFetchedAt == nil || force) {
		got, err := s.overviews.Overviews(ctx, a.WikidataID, overviewLangs)
		if err != nil {
			otelx.RecordSpanError(span, err)
			slog.WarnContext(ctx, "artist overview not fetched",
				"artist.id", artistID, "error", err)
		}
		if o, ok := got["en"]; ok {
			params.Overview, params.OverviewSource = o.Text, o.SourceURL
		}
		if o, ok := got["fr"]; ok {
			params.OverviewFR, params.OverviewSourceFR = o.Text, o.SourceURL
		}
	}

	if s.photos != nil && (force || !s.hasPhoto(artistID)) {
		if url := s.photoURL(ctx, a); url != "" {
			if err := s.posters.Fetch(ctx, artistKind, artistID, url); err != nil {
				otelx.RecordSpanError(span, err)
				slog.WarnContext(ctx, "artist photo not fetched",
					"artist.id", artistID, "error", err)
			}
		}
	}

	if err := s.db.SetArtistDetails(ctx, artistID, params, time.Now()); err != nil {
		otelx.RecordSpanError(span, err)
		slog.WarnContext(ctx, "artist details not stored",
			"artist.id", artistID, "error", err)
	}
}

// photoURL finds the artist's picture. MusicBrainz's own Deezer link is taken
// unless another MusicBrainz artist links the same page: Deezer files
// namesakes under one page, and MusicBrainz links the grunge Nirvana and the
// 60s UK band to the same one, whose picture is the grunge band's. With no
// link, the name is searched, accepted only when exactly one hit folds equal
// to it; the first hit never wins. Whatever that leaves unsettled falls back
// to the image MusicBrainz links for this artist, a Wikimedia Commons file,
// and otherwise to no photo. The MusicBrainz calls run at ctx's priority: a
// person's refresh must not wait out a 503 hold, which keeps prefetch and
// background calls refused for as long as MusicBrainz sheds load.
func (s *Service) photoURL(ctx context.Context, a *ent.Artist) string {
	if a.DeezerID != 0 {
		shared := false
		if s.links != nil {
			var err error
			if shared, err = s.links.DeezerArtistShared(
				ctx,
				a.DeezerID,
			); err != nil {
				slog.WarnContext(ctx, "deezer link check failed",
					"artist.id", a.ID, "error", err)
				return ""
			}
		}
		if !shared {
			hit, err := s.photos.ArtistByID(ctx, a.DeezerID)
			if err != nil {
				slog.WarnContext(ctx, "deezer artist lookup failed",
					"artist.id", a.ID, "error", err)
				return ""
			}
			if hit != nil {
				if hit.PictureURL != "" {
					return hit.PictureURL
				}
			}
		}
		return s.linkedImage(ctx, a)
	}
	hits, err := s.photos.SearchArtists(ctx, a.Name)
	if err != nil {
		slog.WarnContext(ctx, "deezer artist search failed",
			"artist.id", a.ID, "error", err)
		return ""
	}
	var match *metadata.DeezerArtist
	for i := range hits {
		if !library.TitleMatchesStrict(hits[i].Name, a.Name) {
			continue
		}
		if match != nil {
			return s.linkedImage(ctx, a)
		}
		match = &hits[i]
	}
	if match == nil {
		return s.linkedImage(ctx, a)
	}
	return match.PictureURL
}

// linkedImage is the Commons image MusicBrainz links for the artist, "" when
// it links none or cannot be asked.
func (s *Service) linkedImage(ctx context.Context, a *ent.Artist) string {
	if s.links == nil || a.Mbid == "" {
		return ""
	}
	art, err := s.links.ArtistArt(ctx, a.Mbid)
	if err != nil {
		slog.WarnContext(ctx, "musicbrainz artist links not read",
			"artist.id", a.ID, "error", err)
		return ""
	}
	return art.ImageURL
}
