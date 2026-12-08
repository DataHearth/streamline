package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"entgo.io/ent/schema/mixin"

	"github.com/datahearth/streamline/ent/schema/mixins"
)

type MediaEvent struct{ ent.Schema }

func (MediaEvent) Mixin() []ent.Mixin {
	return []ent.Mixin{mixins.UintID{}, mixin.Time{}}
}

func (MediaEvent) Fields() []ent.Field {
	return []ent.Field{
		field.Enum("type").
			Values(
				"grabbed",
				"download_completed",
				"download_failed",
				"download_cancelled",
				"grab_widened",
				"imported",
				"import_failed",
				"import_held_for_review",
				"drift_detected",
				"drift_confirmed",
				"drift_reverted",
				"drift_recovered",
				"searched",
				"added",
				"file_renamed",
				"file_removed",
				"reidentified",
				"metadata_refreshed",
				"monitoring_changed",
				"request_approved",
				"transcode_completed",
				"transcode_failed",
				"transcode_rejected",
			),
		field.JSON("payload", map[string]any{}).Optional(),
	}
}

// Edges: exactly one owner is set. Movie and episode carry the per-file
// lifecycle (grab, import, drift, transcode, rename); tv_show carries what
// belongs to the series as a whole rather than to any one episode — a search
// issued at series or season scope, and the show-level actions (added,
// reidentified, metadata_refreshed, monitoring_changed). Music and books
// follow the same split one level up: album and book carry their own
// lifecycle (an album is the unit a grab and an import cover, never a track),
// artist what belongs to no single album — a discography pack, the artist
// being added — and book_series the series-level actions. The owner is
// optional rather than required because the seven are alternatives — the
// invariant is enforced by events.Record, which refuses a row without one.
func (MediaEvent) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("movie", Movie.Type).Ref("events").Unique(),
		edge.From("episode", Episode.Type).Ref("events").Unique(),
		edge.From("tv_show", TVShow.Type).Ref("events").Unique(),
		edge.From("artist", Artist.Type).Ref("events").Unique(),
		edge.From("album", Album.Type).Ref("events").Unique(),
		edge.From("book", Book.Type).Ref("events").Unique(),
		edge.From("book_series", BookSeries.Type).Ref("events").Unique(),
	}
}

func (MediaEvent) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("create_time"),
		index.Fields("type", "create_time"),
		// The owner alone: ent puts fields before edges, so adding create_time
		// here would lead on it, and such an index cannot seek to one owner.
		// Partial: exactly one owner is set per row, and ANALYZE counts the
		// NULLs as one value, so a full index reads as matching most of the
		// table (all of it while no row has that owner yet) and the planner
		// walks create_time instead.
		index.Edges("movie").
			Annotations(entsql.IndexWhere("movie_events IS NOT NULL")),
		index.Edges("episode").
			Annotations(entsql.IndexWhere("episode_events IS NOT NULL")),
		index.Edges("tv_show").
			Annotations(entsql.IndexWhere("tv_show_events IS NOT NULL")),
		index.Edges("artist").
			Annotations(entsql.IndexWhere("artist_events IS NOT NULL")),
		index.Edges("album").
			Annotations(entsql.IndexWhere("album_events IS NOT NULL")),
		index.Edges("book").
			Annotations(entsql.IndexWhere("book_events IS NOT NULL")),
		index.Edges("book_series").
			Annotations(entsql.IndexWhere("book_series_events IS NOT NULL")),
	}
}
