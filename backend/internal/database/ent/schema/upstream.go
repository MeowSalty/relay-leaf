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

type Upstream struct{ ent.Schema }

func (Upstream) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Table("relay_upstreams"),
		entsql.Checks(map[string]string{
			"relay_upstream_id_positive":           "id > 0",
			"relay_upstream_default_base_nonempty": "default_base_url IS NULL OR default_base_url <> ''",
		}),
	}
}

func (Upstream) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id").Immutable(),
		field.Text("display_name").Optional().Nillable(),
		field.Strings("labels").Optional(),
		field.Bool("enabled").Default(true),
		field.Int64("restriction_generation").Default(0),
		field.Text("default_base_url").Optional().Nillable(),
		field.JSON("runtime_settings", json.RawMessage{}).Optional(),
		field.Int64("outbound_proxy_id").Optional().Nillable(),
	}
}

func (Upstream) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("connections", UpstreamConnection.Type).Annotations(entsql.OnDelete(entsql.NoAction)),
		edge.From("outbound_proxy", OutboundProxy.Type).Ref("upstreams").Field("outbound_proxy_id").Unique(),
	}
}

func (Upstream) Indexes() []ent.Index {
	return []ent.Index{index.Fields("outbound_proxy_id")}
}

type UpstreamConnection struct{ ent.Schema }

func (UpstreamConnection) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Table("relay_upstream_connections"),
		entsql.Checks(map[string]string{
			"relay_upstream_default_auth_fields": "((default_auth_mode = '' AND default_auth_header_name = '' AND default_auth_prefix = '') OR " +
				"(default_auth_mode = 'bearer' AND default_auth_header_name = '' AND default_auth_prefix = '') OR " +
				"(default_auth_mode = 'header' AND default_auth_header_name <> ''))",
		}),
	}
}

func (UpstreamConnection) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id").Immutable(),
		field.Int64("upstream_id").Immutable(),
		field.Text("native_interface").Immutable(),
		field.Text("base_url").Default(""),
		field.Text("default_auth_mode").Default(""),
		field.Text("default_auth_header_name").Default(""),
		field.Text("default_auth_prefix").Default(""),
	}
}

func (UpstreamConnection) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("upstream", Upstream.Type).Ref("connections").Field("upstream_id").Unique().Required().Immutable(),
		edge.To("endpoints", UpstreamEndpoint.Type).Annotations(entsql.OnDelete(entsql.NoAction)),
	}
}

func (UpstreamConnection) Indexes() []ent.Index {
	return []ent.Index{index.Fields("upstream_id", "native_interface").Unique()}
}

type UpstreamEndpoint struct{ ent.Schema }

func (UpstreamEndpoint) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Table("relay_upstream_endpoints"),
		entsql.Checks(map[string]string{"relay_upstream_path_present": "path <> ''"}),
	}
}

func (UpstreamEndpoint) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id").Immutable(),
		field.Int64("connection_id").Immutable(),
		field.Text("native_version").Immutable(),
		field.Text("operation").Immutable(),
		field.Text("path"),
	}
}

func (UpstreamEndpoint) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("connection", UpstreamConnection.Type).Ref("endpoints").Field("connection_id").Unique().Required().Immutable(),
	}
}

func (UpstreamEndpoint) Indexes() []ent.Index {
	return []ent.Index{index.Fields("connection_id", "native_version", "operation").Unique()}
}
