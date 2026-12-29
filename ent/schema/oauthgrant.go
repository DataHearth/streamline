package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"entgo.io/ent/schema/mixin"

	"github.com/datahearth/streamline/ent/schema/mixins"
)

// OAuthGrant is one app a user connected to /mcp: what they allowed it and the
// one pair of tokens it holds.
type OAuthGrant struct {
	ent.Schema
}

func (OAuthGrant) Mixin() []ent.Mixin {
	return []ent.Mixin{mixins.UintID{}, mixin.Time{}}
}

func (OAuthGrant) Fields() []ent.Field {
	return []ent.Field{
		// client_id is the URL of the client's metadata document, and
		// client_host its host: the only part of a client's identity that was
		// verified. client_name is what the document calls itself.
		field.String("client_id").NotEmpty(),
		field.String("client_name"),
		field.String("client_host").NotEmpty(),
		field.Enum("scope").Values("read", "full"),
		field.String("access_token_hash").NotEmpty().Sensitive(),
		field.Time("access_expires_at"),
		field.String("refresh_token_hash").NotEmpty().Sensitive(),
		// The part every refresh token of the grant shares, from the consent on.
		// A token carrying it that is not the current one was retired, however
		// many rotations ago: presented again, it means a copy is in use.
		field.String("refresh_family_hash").NotEmpty().Sensitive(),
		// The refresh token retired by the last rotation, at rotated_at.
		field.String("previous_refresh_hash").Optional().Sensitive(),
		field.Time("rotated_at").Optional().Nillable(),
		field.Time("refresh_expires_at"),
		field.Time("last_used_at").Optional().Nillable(),
	}
}

func (OAuthGrant) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("owner", User.Type).Ref("oauth_grants").Unique().Required(),
	}
}

func (OAuthGrant) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("access_token_hash").Unique(),
		index.Fields("refresh_token_hash").Unique(),
		index.Fields("refresh_family_hash").Unique(),
		index.Fields("client_id").Edges("owner").Unique(),
		// Listing a user's apps and deleting a user both look rows up by owner,
		// which the index above cannot serve with client_id first.
		index.Edges("owner"),
		// The purge job deletes by expiry.
		index.Fields("refresh_expires_at"),
	}
}
