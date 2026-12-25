package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"entgo.io/ent/schema/mixin"

	"github.com/datahearth/streamline/ent/schema/mixins"
)

// TitleTorrentRemoval is a torrent its download client still has to be asked to
// remove with its data: one whose title was deleted with its files, or a
// stalled one whose release was refused. The row is written in the transaction
// that decides it and goes once the client has let the torrent go, or once the
// torrent turns out to be needed.
type TitleTorrentRemoval struct {
	ent.Schema
}

func (TitleTorrentRemoval) Mixin() []ent.Mixin {
	return []ent.Mixin{mixins.UintID{}, mixin.Time{}}
}

func (TitleTorrentRemoval) Fields() []ent.Field {
	return []ent.Field{
		field.String("client").NotEmpty(),
		field.String("hash").NotEmpty(),
		// The torrent stalled and its record was refused, its title still in
		// the library: only another record that uses the torrent spares it.
		field.Bool("stalled").Default(false),
		// A person asked for the replacement, so the torrent goes whether or
		// not it carries streamline's mark in its client.
		field.Bool("by_hand").Default(false),
	}
}

func (TitleTorrentRemoval) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("client", "hash").Unique(),
	}
}
