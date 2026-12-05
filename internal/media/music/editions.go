package music

import (
	"context"
	"log/slog"
	"slices"

	"github.com/datahearth/streamline/internal/config"
)

// EditionSettingsChanged reacts to a library.music_editions patch that moved
// either list or the lyrics preference. An album holding files keeps the release it follows: it is
// pinned to it, or the next refresh would ask about each one whose pick moved.
// Every album without files that follows the pick is queued for the
// background worker, which fetches it again under the new rules.
func (s *Service) EditionSettingsChanged(
	ctx context.Context,
	before, after config.MusicEditionsConfig,
) {
	if slices.Equal(before.Formats, after.Formats) &&
		slices.Equal(before.Countries, after.Countries) &&
		lyricsOf(before) == lyricsOf(after) {
		return
	}
	pinned, err := s.db.PinHeldAlbumEditions(ctx)
	if err != nil {
		slog.WarnContext(
			ctx,
			"pinning album editions after an edition preference change failed",
			"error",
			err,
		)
		return
	}
	rows, err := s.db.ListAlbumsFollowingPick(ctx)
	if err != nil {
		slog.WarnContext(
			ctx,
			"listing albums after an edition preference change failed",
			"error",
			err,
		)
		return
	}
	byArtist := map[uint32][]hydrateItem{}
	var order []uint32
	for _, a := range rows {
		if a.Edges.Artist == nil {
			continue
		}
		id := a.Edges.Artist.ID
		if _, seen := byArtist[id]; !seen {
			order = append(order, id)
		}
		byArtist[id] = append(byArtist[id], hydrateItem{
			albumID: a.ID, monitored: a.Monitored, date: a.ReleaseDate,
		})
	}
	for _, id := range order {
		s.enqueueHydration(id, byArtist[id]...)
	}
	slog.InfoContext(ctx, "albums queued after an edition preference change",
		"queued", len(rows), "pinned", pinned)
}

// lyricsOf is the lyrics preference as the pick reads it: empty is uncensored.
func lyricsOf(c config.MusicEditionsConfig) string {
	if c.Lyrics == "" {
		return config.MusicEditionLyricsUncensored
	}
	return c.Lyrics
}
