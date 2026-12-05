package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"github.com/google/uuid"
)

// RecapLanguageVariants holds the schema definition for the RecapLanguageVariants entity.
type RecapLanguageVariants struct {
	ent.Schema
}

// Fields of the RecapLanguageVariants.
func (RecapLanguageVariants) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}).Default(uuid.New).Unique().Immutable(),
		field.String("token").Unique().Immutable(),
		field.Int64("chat_id"),
		field.String("default_language"),
		field.Bytes("variants_gzip"),
		field.Int64("created_at").DefaultFunc(func() int64 { return time.Now().UnixMilli() }),
	}
}

// Indexes of the RecapLanguageVariants.
func (RecapLanguageVariants) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("chat_id"),
	}
}

// Edges of the RecapLanguageVariants.
func (RecapLanguageVariants) Edges() []ent.Edge {
	return nil
}
