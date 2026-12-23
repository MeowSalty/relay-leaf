package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

type AdminAccount struct{ ent.Schema }

func (AdminAccount) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Table("relay_admin_accounts"),
		entsql.Checks(map[string]string{
			"relay_admin_id_present":      "length(id) > 0",
			"relay_admin_name_present":    "length(username) > 0",
			"relay_admin_enabled_boolean": "enabled IN (TRUE, FALSE)",
		}),
	}
}

func (AdminAccount) Fields() []ent.Field {
	return []ent.Field{
		field.Text("id").Immutable(),
		field.Text("username").Unique(),
		field.Bool("enabled"),
		field.Int64("auth_generation").Default(0),
	}
}

func (AdminAccount) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("credential", AdminCredential.Type).Unique().Annotations(entsql.OnDelete(entsql.NoAction)),
		edge.To("tokens", AdminToken.Type).Annotations(entsql.OnDelete(entsql.NoAction)),
	}
}

type AdminCredential struct{ ent.Schema }

func (AdminCredential) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Table("relay_admin_credentials"),
		entsql.Checks(map[string]string{"relay_admin_password_hash_format": "password_hash LIKE '$argon2id$%'"}),
	}
}

func (AdminCredential) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id").Immutable(),
		field.Text("admin_id").Immutable(),
		field.Text("password_hash").Sensitive(),
	}
}

func (AdminCredential) Edges() []ent.Edge {
	return []ent.Edge{edge.From("admin", AdminAccount.Type).Ref("credential").Field("admin_id").Unique().Required().Immutable()}
}

type Initialization struct{ ent.Schema }

func (Initialization) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Table("relay_initialization"),
		entsql.Checks(map[string]string{
			"relay_initialization_singleton":      "singleton = 1",
			"relay_initialization_schema_version": "schema_version >= 1",
		}),
	}
}

func (Initialization) Fields() []ent.Field {
	incremental := false
	return []ent.Field{
		field.Int("id").StorageKey("singleton").Immutable().SchemaType(map[string]string{dialect.Postgres: "integer"}).
			Annotations(entsql.Annotation{Incremental: &incremental}),
		field.Text("first_admin_id").Immutable(),
		field.Int("schema_version").Default(1).SchemaType(map[string]string{dialect.Postgres: "integer"}),
	}
}

func (Initialization) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("first_admin", AdminAccount.Type).Field("first_admin_id").Unique().Required().Immutable().Annotations(entsql.OnDelete(entsql.NoAction)),
	}
}

type AdminToken struct{ ent.Schema }

func (AdminToken) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Table("relay_admin_tokens"),
		entsql.Checks(map[string]string{
			"relay_admin_token_id_positive":     "id > 0",
			"relay_admin_token_account_present": "length(account_id) > 0",
			"relay_admin_token_name_present":    "length(display_name) > 0",
			"relay_admin_token_prefix_present":  "length(token_prefix) > 0",
			"relay_admin_token_digest_length":   "length(token_digest) = 32",
		}),
	}
}

func (AdminToken) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id").Immutable(),
		field.Text("account_id").Immutable(),
		field.Text("display_name"),
		field.Text("token_prefix").Immutable(),
		field.Bytes("token_digest").Unique().Immutable().Sensitive(),
		field.Strings("scopes"),
		field.Time("created_at").Immutable(),
		field.Time("expires_at").Optional().Nillable(),
		field.Time("last_used_at").Optional().Nillable(),
		field.Time("revoked_at").Optional().Nillable(),
	}
}

func (AdminToken) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("account", AdminAccount.Type).Ref("tokens").Field("account_id").Required().Unique().Immutable().
			Annotations(entsql.OnDelete(entsql.NoAction)),
	}
}

func (AdminToken) Indexes() []ent.Index {
	return []ent.Index{index.Fields("account_id")}
}
