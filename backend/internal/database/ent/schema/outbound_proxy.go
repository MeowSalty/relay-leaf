package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
)

type OutboundProxy struct{ ent.Schema }

func (OutboundProxy) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Table("relay_outbound_proxies"),
		entsql.Checks(map[string]string{
			"relay_outbound_proxy_id_positive": "id > 0",
			"relay_outbound_proxy_url_present": "url <> ''",
		}),
	}
}

func (OutboundProxy) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id").Immutable(),
		field.Text("display_name").Optional().Nillable(),
		field.Text("url"),
		field.Text("username").Optional().Nillable(),
		field.Text("password").Optional().Nillable().Sensitive(),
	}
}

func (OutboundProxy) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("upstreams", Upstream.Type).Annotations(entsql.OnDelete(entsql.NoAction)),
	}
}
