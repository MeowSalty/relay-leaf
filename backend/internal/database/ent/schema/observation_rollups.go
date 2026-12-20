package schema

import (
	"encoding/json"

	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

type AttemptObservation struct{ ent.Schema }

func (AttemptObservation) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Table("relay_attempt_observations")}
}

func (AttemptObservation) Fields() []ent.Field {
	return []ent.Field{
		field.Text("id").Immutable(),
		field.Text("request_id").Immutable(),
		field.Time("request_started_at").Immutable(),
		field.Int("ordinal").Immutable(),
		field.Time("started_at").Optional().Nillable().Immutable(),
		field.Int64("caller_id").Optional().Nillable().Immutable(),
		field.Int64("upstream_id").Optional().Nillable().Immutable(),
		field.Int64("credential_id").Optional().Nillable().Immutable(),
		field.Text("wire_model").Default("").Immutable(),
		field.Text("reasoning_effort").Default("").Immutable(),
		field.Text("outcome").Default("").Immutable(),
		field.Text("response_mode").Default("").Immutable(),
		field.Int64("ttfb_ms").Optional().Nillable().Immutable(),
		field.Int64("ttft_ms").Optional().Nillable().Immutable(),
		field.Int64("duration_ms").Optional().Nillable().Immutable(),
		field.Text("semantics").Default("").Immutable(),
		field.JSON("usage_json", json.RawMessage{}).Optional().Immutable(),
		field.JSON("attempt_json", json.RawMessage{}).Immutable(),
	}
}

func (AttemptObservation) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("request_id"),
		index.Fields("request_started_at"),
		index.Fields("started_at", "request_id", "ordinal"),
		index.Fields("upstream_id", "started_at"),
		index.Fields("credential_id", "started_at"),
		index.Fields("wire_model", "started_at"),
		index.Fields("caller_id", "started_at"),
	}
}

type ObservationRequestRollup struct{ ent.Schema }

func (ObservationRequestRollup) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Table("relay_observation_request_rollups")}
}

func (ObservationRequestRollup) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id").Immutable(),
		field.Text("granularity"),
		field.Time("bucket_start"),
		field.Int64("caller_id").Default(0),
		field.Int64("request_profile_id").Default(0),
		field.Text("model").Default(""),
		field.Text("operation").Default(""),
		field.Text("reasoning_effort").Default(""),
		field.Text("semantics").Default(""),
		field.Int64("request_count").Default(0),
		field.Int64("ok_count").Default(0),
		field.Int64("failed_count").Default(0),
		field.Int64("canceled_count").Default(0),
		field.Int64("first_try_ok_count").Default(0),
		field.Int64("retried_request_count").Default(0),
		field.Int64("retry_recovered_count").Default(0),
		field.Int64("total_attempts").Default(0),
		field.Int64("unclassified_count").Default(0),
		field.JSON("usage_json", json.RawMessage{}).Optional(),
		field.JSON("duration_hist", json.RawMessage{}).Optional(),
	}
}

func (ObservationRequestRollup) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("granularity", "bucket_start", "caller_id", "request_profile_id", "model", "operation", "reasoning_effort", "semantics").
			Unique().StorageKey("idx_obs_req_rollup_key"),
		index.Fields("granularity", "bucket_start").StorageKey("idx_obs_req_rollup_bucket"),
	}
}

type ObservationAttemptRollup struct{ ent.Schema }

func (ObservationAttemptRollup) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Table("relay_observation_attempt_rollups")}
}

func (ObservationAttemptRollup) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id").Immutable(),
		field.Text("granularity"),
		field.Time("bucket_start"),
		field.Int64("upstream_id").Default(0),
		field.Int64("credential_id").Default(0),
		field.Text("wire_model").Default(""),
		field.Int64("caller_id").Default(0),
		field.Text("reasoning_effort").Default(""),
		field.Text("semantics").Default(""),
		field.Int64("attempt_count").Default(0),
		field.Int64("success_2xx").Default(0),
		field.Int64("rate_limited_429").Default(0),
		field.Int64("client_4xx").Default(0),
		field.Int64("server_or_transport").Default(0),
		field.Int64("canceled").Default(0),
		field.Int64("unclassified_count").Default(0),
		field.Int64("stream_output_tokens").Default(0),
		field.Int64("stream_gen_ms").Default(0),
		field.JSON("usage_json", json.RawMessage{}).Optional(),
		field.JSON("ttfb_hist", json.RawMessage{}).Optional(),
		field.JSON("ttft_hist", json.RawMessage{}).Optional(),
		field.JSON("duration_hist", json.RawMessage{}).Optional(),
	}
}

func (ObservationAttemptRollup) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("granularity", "bucket_start", "upstream_id", "credential_id", "wire_model", "caller_id", "reasoning_effort", "semantics").
			Unique().StorageKey("idx_obs_attempt_rollup_key"),
		index.Fields("granularity", "bucket_start").StorageKey("idx_obs_attempt_rollup_bucket"),
	}
}

type ObservationErrorRollup struct{ ent.Schema }

func (ObservationErrorRollup) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Table("relay_observation_error_rollups")}
}

func (ObservationErrorRollup) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id").Immutable(),
		field.Text("granularity"),
		field.Time("bucket_start"),
		field.Text("kind"),
		field.Text("code"),
		field.Int64("upstream_id").Default(0),
		field.Text("model").Default(""),
		field.Int64("count").Default(0),
	}
}

func (ObservationErrorRollup) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("granularity", "bucket_start", "kind", "code", "upstream_id", "model").
			Unique().StorageKey("idx_obs_error_rollup_key"),
		index.Fields("granularity", "bucket_start").StorageKey("idx_obs_error_rollup_bucket"),
	}
}
