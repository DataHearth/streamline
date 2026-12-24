package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/mixin"

	"github.com/datahearth/streamline/ent/schema/mixins"
)

// FileRemoval is a library file whose title was deleted with its files and
// that is still to be deleted from disk. The row is written in the title's
// delete transaction and goes once the file is gone, so a delete that fails,
// or a process that dies before it, is retried instead of forgotten.
type FileRemoval struct {
	ent.Schema
}

func (FileRemoval) Mixin() []ent.Mixin {
	return []ent.Mixin{mixins.UintID{}, mixin.Time{}}
}

func (FileRemoval) Fields() []ent.Field {
	return []ent.Field{
		field.String("path").NotEmpty().Unique(),
		field.Enum("root").
			Values("movies", "series", "music", "ebooks", "audiobooks"),
		// What the file measured when its title was deleted, in bytes and Unix
		// nanoseconds: a file at path that measures anything else is not the
		// one the delete was for. Both are NULL when there was no file then,
		// so whatever sits at path later is kept.
		field.Int64("size").Optional().Nillable(),
		field.Int64("mtime").Optional().Nillable(),
	}
}
