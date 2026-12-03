package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

type GatewayKey struct{ ent.Schema }

func (GatewayKey) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Table("relay_gateway_keys"),
		entsql.Checks(map[string]string{
			"relay_gateway_key_id_positive":     "id > 0",
			"relay_gateway_key_material_length": "length(material) = 43",
			"relay_gateway_key_digest_length":   "length(material_digest) = 32",
		}),
	}
}

func (GatewayKey) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id").Immutable(),
		field.Int64("request_profile_id"),
		field.Text("display_name").Optional().Nillable(),
		field.Text("material").Sensitive(),
		field.Bytes("material_digest").Unique().Sensitive(),
		field.Bool("enabled").Default(true),
		field.Int64("restriction_generation").Default(0),
	}
}

func (GatewayKey) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("request_profile", RequestProfile.Type).Field("request_profile_id").
			Unique().Required().Annotations(entsql.OnDelete(entsql.NoAction)),
	}
}

func (GatewayKey) Indexes() []ent.Index {
	return []ent.Index{index.Fields("request_profile_id")}
}
