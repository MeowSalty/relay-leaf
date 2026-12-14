package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

type RequestProfilePolicyBinding struct{ ent.Schema }

func (RequestProfilePolicyBinding) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Table("relay_request_profile_policy_bindings"),
		entsql.Checks(map[string]string{
			"relay_request_profile_policy_binding_ordinal_nonnegative": "ordinal >= 0",
		}),
	}
}

func (RequestProfilePolicyBinding) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id").Immutable(),
		field.Int64("request_profile_id").Immutable(),
		field.Int("ordinal"),
		field.Int64("policy_id"),
		field.Bool("enabled").Default(true),
		field.Bool("recovery_memory").Default(false),
	}
}

func (RequestProfilePolicyBinding) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("request_profile", RequestProfile.Type).Field("request_profile_id").
			Unique().Required().Immutable().Annotations(entsql.OnDelete(entsql.NoAction)),
		edge.To("policy", PolicySource.Type).Field("policy_id").
			Unique().Required().Annotations(entsql.OnDelete(entsql.NoAction)),
	}
}

func (RequestProfilePolicyBinding) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("request_profile_id", "ordinal").Unique(),
		index.Fields("request_profile_id", "policy_id").Unique(),
		index.Fields("policy_id"),
	}
}

type UpstreamPolicyBinding struct{ ent.Schema }

func (UpstreamPolicyBinding) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Table("relay_upstream_policy_bindings"),
		entsql.Checks(map[string]string{
			"relay_upstream_policy_binding_ordinal_nonnegative": "ordinal >= 0",
		}),
	}
}

func (UpstreamPolicyBinding) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id").Immutable(),
		field.Int64("upstream_id").Immutable(),
		field.Int("ordinal"),
		field.Int64("policy_id"),
		field.Bool("enabled").Default(true),
		field.Bool("recovery_memory").Default(false),
	}
}

func (UpstreamPolicyBinding) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("upstream", Upstream.Type).Field("upstream_id").
			Unique().Required().Immutable().Annotations(entsql.OnDelete(entsql.NoAction)),
		edge.To("policy", PolicySource.Type).Field("policy_id").
			Unique().Required().Annotations(entsql.OnDelete(entsql.NoAction)),
	}
}

func (UpstreamPolicyBinding) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("upstream_id", "ordinal").Unique(),
		index.Fields("upstream_id", "policy_id").Unique(),
		index.Fields("policy_id"),
	}
}

type UpstreamCredentialPolicyBinding struct{ ent.Schema }

func (UpstreamCredentialPolicyBinding) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Table("relay_upstream_credential_policy_bindings"),
		entsql.Checks(map[string]string{
			"relay_upstream_credential_policy_binding_ordinal_nonnegative": "ordinal >= 0",
		}),
	}
}

func (UpstreamCredentialPolicyBinding) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id").Immutable(),
		field.Int64("upstream_credential_id").Immutable(),
		field.Int("ordinal"),
		field.Int64("policy_id"),
		field.Bool("enabled").Default(true),
		field.Bool("recovery_memory").Default(false),
	}
}

func (UpstreamCredentialPolicyBinding) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("upstream_credential", UpstreamCredential.Type).Field("upstream_credential_id").
			Unique().Required().Immutable().Annotations(entsql.OnDelete(entsql.NoAction)),
		edge.To("policy", PolicySource.Type).Field("policy_id").
			Unique().Required().Annotations(entsql.OnDelete(entsql.NoAction)),
	}
}

func (UpstreamCredentialPolicyBinding) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("upstream_credential_id", "ordinal").Unique(),
		index.Fields("upstream_credential_id", "policy_id").Unique(),
		index.Fields("policy_id"),
	}
}
