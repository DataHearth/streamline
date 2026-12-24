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

type Episode struct {
	ent.Schema
}

func (Episode) Mixin() []ent.Mixin {
	return []ent.Mixin{mixins.UintID{}, mixin.Time{}}
}

func (Episode) Fields() []ent.Field {
	return []ent.Field{
		field.Uint16("number"),
		field.String("title").Optional(),
		field.Text("overview").Optional(),
		field.Time("air_date").Optional(),
		field.Bool("monitored").Default(true),
		// monitor_pinned marks a flag set by hand, which the specials
		// catch-up leaves alone; a show toggle or preset clears it.
		field.Bool("monitor_pinned").Default(false),
		field.Uint16("absolute_number").Optional().Default(0),
		field.Uint8("grab_failures").Default(0),
		field.Time("last_search_at").Optional().Nillable(),
		field.Uint32("tvdb_id").Optional().Default(0),
		// credits_fetched_at is when TVDB's episode credits were last read; one
		// read within a month of airing is read again, since guest and crew
		// listings keep filling in after an episode airs.
		field.Time("credits_fetched_at").Optional().Nillable(),
		field.Enum("status").
			Values(
				"wanted",
				"downloading",
				"importing",
				"paused",
				"available",
				"skipped",
			).
			Default("wanted"),
	}
}

func (Episode) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("season", Season.Type).Ref("episodes").Unique().Required(),
		// Every record whose download is for this episode — a season pack links
		// each episode it covers. download_records rather than a new name so
		// that every HasDownloadRecordsWith predicate means the whole set.
		edge.To("download_records", DownloadRecord.Type).
			StorageKey(
				edge.Table("download_record_episodes"),
				edge.Columns("episode_id", "download_record_id"),
			),
		// The records filed under this episode. The column is not named after
		// the edge: renaming it would make a migration drop and re-add it.
		edge.To("anchored_download_records", DownloadRecord.Type).
			StorageKey(edge.Column("episode_download_records")),
		edge.To("media_files", MediaFile.Type).
			Annotations(entsql.OnDelete(entsql.Cascade)),
		edge.To("events", MediaEvent.Type).
			Annotations(entsql.OnDelete(entsql.Cascade)),
		edge.To("credits", Credit.Type).
			Annotations(entsql.OnDelete(entsql.Cascade)),
	}
}

func (Episode) Indexes() []ent.Index {
	// episodes is the largest table in the schema. status is scanned twice per
	// /series/counts and twice per 30s monitor tick
	// (RevertOrphanedDownloadingEpisodes). The columns behind it are the rest
	// of what the dashboard's summary reads of every episode, so that scan
	// stays in the index and off the overviews.
	return []ent.Index{
		index.Edges("season"),
		index.Fields("status", "monitored", "air_date").Edges("season"),
	}
}
