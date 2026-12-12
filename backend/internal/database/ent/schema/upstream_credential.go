package schema

import (
	"encoding/json"

	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

type UpstreamCredential struct{ ent.Schema }

func (UpstreamCredential) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Table("relay_upstream_credentials"),
		entsql.Checks(map[string]string{
			"relay_upstream_credential_id_positive":      "id > 0",
			"relay_upstream_credential_material_present": "material <> ''",
		}),
	}
}

func (UpstreamCredential) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id").Immutable(),
		field.Int64("upstream_id").Immutable(),
		field.Text("display_name").Optional().Nillable(),
		field.Strings("labels").Optional(),
		field.Text("material").Sensitive(),
		field.Bool("enabled").Default(true),
		field.Int64("restriction_generation").Default(0),
		field.JSON("model_access", map[string]json.RawMessage{}).Optional(),
		field.Int64("policy_id").Optional().Nillable(),
		field.Bool("recovery_memory").Default(false),
		field.Int("concurrency_limit").Default(0),
		field.Int("weight").Default(0),
		field.Int("priority").Default(0),
		field.JSON("model_snapshot", map[string][]string{}).Optional(),
	}
}

func (UpstreamCredential) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("upstream", Upstream.Type).Field("upstream_id").Unique().Required().Immutable().
			Annotations(entsql.OnDelete(entsql.NoAction)),
		edge.To("policy", PolicySource.Type).Field("policy_id").Unique().Annotations(entsql.OnDelete(entsql.NoAction)),
	}
}

func (UpstreamCredential) Indexes() []ent.Index {
	return []ent.Index{index.Fields("upstream_id")}
}

type UpstreamCredentialAuth struct{ ent.Schema }

func (UpstreamCredentialAuth) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Table("relay_upstream_credential_auth"),
		entsql.Checks(map[string]string{
			"relay_upstream_credential_auth_fields": "((mode = 'bearer' AND header_name = '' AND prefix = '') OR " +
				"(mode = 'header' AND header_name <> ''))",
		}),
	}
}

func (UpstreamCredentialAuth) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id").Immutable(),
		field.Int64("credential_id").Immutable(),
		field.Text("native_interface").Immutable(),
		field.Enum("mode").Values("bearer", "header"),
		field.Text("header_name"),
		field.Text("prefix"),
	}
}

func (UpstreamCredentialAuth) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("credential", UpstreamCredential.Type).Field("credential_id").Unique().Required().Immutable().
			Annotations(entsql.OnDelete(entsql.NoAction)),
	}
}

func (UpstreamCredentialAuth) Indexes() []ent.Index {
	return []ent.Index{index.Fields("credential_id", "native_interface").Unique()}
}
