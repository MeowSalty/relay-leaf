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

type RequestProfile struct{ ent.Schema }

func (RequestProfile) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Table("relay_request_profiles"),
		entsql.Checks(map[string]string{"relay_request_profile_id_positive": "id > 0"}),
	}
}

func (RequestProfile) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id").Immutable(),
		field.Text("display_name").Optional().Nillable(),
		field.Enum("upstream_allow_mode").Values("all", "matching"),
		field.Enum("credential_allow_mode").Values("all", "matching"),
		field.Bool("allow_native_passthrough").Default(false),
		field.JSON("routing", json.RawMessage{}).Optional(),
		field.Int64("policy_id").Optional().Nillable(),
	}
}

func (RequestProfile) Edges() []ent.Edge {
	return []ent.Edge{edge.To("policy", PolicySource.Type).Field("policy_id").Unique().Annotations(entsql.OnDelete(entsql.NoAction))}
}

type RequestProfileCondition struct{ ent.Schema }

func (RequestProfileCondition) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Table("relay_request_profile_conditions"),
		entsql.Checks(map[string]string{
			"relay_request_profile_condition_id_positive": "id > 0",
			"relay_request_profile_condition_has_filter":  "object_mode <> 'none' OR label_mode <> 'none'",
			"relay_request_profile_condition_has_owner":   "object_mode <> 'by_upstream' OR dimension = 'credential'",
		}),
	}
}

func (RequestProfileCondition) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id").Immutable(),
		field.Int64("request_profile_id").Immutable(),
		field.Enum("dimension").Values("upstream", "credential").Immutable(),
		field.Enum("effect").Values("allow", "exclude").Immutable(),
		field.Enum("object_mode").Values("none", "ids", "by_upstream"),
		field.Enum("label_mode").Values("none", "all", "any"),
		field.Strings("labels"),
	}
}

func (RequestProfileCondition) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("request_profile", RequestProfile.Type).Field("request_profile_id").
			Unique().Required().Immutable().Annotations(entsql.OnDelete(entsql.NoAction)),
	}
}

func (RequestProfileCondition) Indexes() []ent.Index {
	return []ent.Index{index.Fields("request_profile_id")}
}

type RequestProfileConditionObject struct{ ent.Schema }

func (RequestProfileConditionObject) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Table("relay_request_profile_condition_objects"),
		entsql.Checks(map[string]string{
			"relay_request_profile_condition_object_has_target": "((upstream_id IS NULL) <> (credential_id IS NULL))",
		}),
	}
}

func (RequestProfileConditionObject) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id").Immutable(),
		field.Int64("condition_id").Immutable(),
		field.Int64("upstream_id").Optional().Nillable().Immutable(),
		field.Int64("credential_id").Optional().Nillable().Immutable(),
	}
}

func (RequestProfileConditionObject) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("condition", RequestProfileCondition.Type).Field("condition_id").
			Unique().Required().Immutable().Annotations(entsql.OnDelete(entsql.NoAction)),
		edge.To("upstream", Upstream.Type).Field("upstream_id").
			Unique().Immutable().Annotations(entsql.OnDelete(entsql.NoAction)),
		edge.To("credential", UpstreamCredential.Type).Field("credential_id").
			Unique().Immutable().Annotations(entsql.OnDelete(entsql.NoAction)),
	}
}

func (RequestProfileConditionObject) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("condition_id", "upstream_id").Unique(),
		index.Fields("condition_id", "credential_id").Unique(),
		index.Fields("upstream_id"),
		index.Fields("credential_id"),
	}
}
