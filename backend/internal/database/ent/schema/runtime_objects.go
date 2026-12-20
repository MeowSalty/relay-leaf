package schema

import (
	"encoding/json"
	"time"

	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

type PublicModel struct{ ent.Schema }

func (PublicModel) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Table("relay_public_models")}
}

func (PublicModel) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id").Immutable(),
		field.Text("request_name").Unique(),
		field.Text("display_name").Optional().Nillable(),
		field.Text("catalog_id").Optional().Nillable(),
		field.Bool("follow_catalog").Default(false),
		field.Strings("catalog_members").Optional(),
	}
}

type ModelRule struct{ ent.Schema }

func (ModelRule) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Table("relay_model_rules")}
}

func (ModelRule) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id").Immutable(),
		field.Int64("public_model_id").Immutable(),
		field.Enum("mode").Values("exact", "contains", "regex"),
		field.Text("pattern"),
		field.Bool("ignore_case").Default(false),
		field.Bool("enabled").Default(true),
	}
}

func (ModelRule) Edges() []ent.Edge {
	return []ent.Edge{edge.To("public_model", PublicModel.Type).Field("public_model_id").Unique().Required().Immutable()}
}

func (ModelRule) Indexes() []ent.Index {
	return []ent.Index{index.Fields("public_model_id")}
}

type PolicySource struct{ ent.Schema }

func (PolicySource) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Table("relay_policy_sources")}
}

func (PolicySource) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id").Immutable(),
		field.Text("display_name").Optional().Nillable(),
		field.Text("source").Sensitive(),
	}
}

type ResponseBinding struct{ ent.Schema }

func (ResponseBinding) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Table("relay_response_bindings")}
}

func (ResponseBinding) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id").Immutable(),
		field.Int64("caller_id").Immutable(),
		field.Text("response_id").Immutable().Sensitive(),
		field.Int64("upstream_id").Immutable(),
		field.Int64("credential_id").Immutable(),
		field.Text("source").Immutable(),
		field.Time("expires_at"),
	}
}

func (ResponseBinding) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("caller_id", "response_id", "upstream_id", "credential_id", "source").Unique(),
		index.Fields("expires_at"),
	}
}

type RequestObservation struct{ ent.Schema }

func (RequestObservation) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Table("relay_request_observations")}
}

func (RequestObservation) Fields() []ent.Field {
	return []ent.Field{
		field.Text("id").Immutable(),
		field.Time("started_at").Immutable(),
		field.Int64("caller_id").Optional().Nillable().Immutable(),
		field.Int64("request_profile_id").Optional().Nillable().Immutable(),
		field.Text("operation").Default("").Immutable(),
		field.Text("model").Default("").Immutable(),
		field.Text("reasoning_effort").Default("").Immutable(),
		field.Text("outcome").Default("").Immutable(),
		field.Text("error_code").Default("").Immutable(),
		field.Int("attempt_count").Default(0).Immutable(),
		field.Text("delivery_state").Default("").Immutable(),
		field.Time("last_attempt_started_at").Optional().Nillable().Immutable(),
		field.JSON("facts", json.RawMessage{}).Immutable(),
		field.JSON("diagnostic_text", json.RawMessage{}).Optional(),
	}
}

func (RequestObservation) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("started_at"),
		index.Fields("caller_id", "started_at"),
		index.Fields("model", "started_at"),
		index.Fields("outcome", "started_at"),
		index.Fields("reasoning_effort", "started_at"),
	}
}

type ObservationRetention struct{ ent.Schema }

type DirectorySnapshot struct{ ent.Schema }

func (DirectorySnapshot) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Table("relay_directory_snapshots")}
}

func (DirectorySnapshot) Fields() []ent.Field {
	return []ent.Field{
		field.Text("id").Immutable(),
		field.Time("fetched_at"),
		field.String("content_hash").MinLen(64).MaxLen(64),
	}
}

func (ObservationRetention) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Table("relay_observation_retention")}
}

func (ObservationRetention) Fields() []ent.Field {
	return []ent.Field{
		field.Int("id").Immutable(),
		field.Time("main_until").Default(func() time.Time { return time.Unix(0, 0).UTC() }),
		field.Time("text_until").Default(func() time.Time { return time.Unix(0, 0).UTC() }),
		field.Time("text_formed_until").Default(func() time.Time { return time.Unix(0, 0).UTC() }),
		field.Int("main_seconds").Default(604800),
		field.Int("text_seconds").Default(86400),
		field.Int("max_groups").Default(100000),
		field.Time("rollup_5m_until").Default(func() time.Time { return time.Unix(0, 0).UTC() }),
		field.Time("rollup_1h_until").Default(func() time.Time { return time.Unix(0, 0).UTC() }),
		field.Int("rollup_5m_seconds").Default(172800),
		field.Int("rollup_1h_seconds").Default(7776000),
	}
}

type SystemSettings struct{ ent.Schema }

func (SystemSettings) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Table("relay_system_settings")}
}

func (SystemSettings) Fields() []ent.Field {
	return []ent.Field{
		field.Int("id").Immutable(),
		field.JSON("config", json.RawMessage{}),
	}
}
