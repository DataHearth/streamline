package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"entgo.io/ent/schema/mixin"

	"github.com/datahearth/streamline/ent/schema/mixins"
)

// TitleTorrentRemoval is a torrent whose title was deleted with its files and
// that its download client still has to be asked to remove with its data. The
// row is written in the title's delete transaction and goes once the client
// has let the torrent go, or once another title turns out to need it.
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
	}
}

func (TitleTorrentRemoval) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("client", "hash").Unique(),
	}
}
