package database

import (
	"context"

	atlasmigrate "ariga.io/atlas/sql/migrate"
	"ariga.io/atlas/sql/postgres"
	atlas "ariga.io/atlas/sql/schema"
	"ariga.io/atlas/sql/sqlite"
	"entgo.io/ent/dialect"
	entschema "entgo.io/ent/dialect/sql/schema"
	"relay-leaf/backend/internal/database/ent/migrate"
)

// createSchemaTables plans only explicit additions. Existing tables never
// participate in an automatic schema diff.
func createSchemaTables(ctx context.Context, tx transaction) error {
	tables, err := entschema.CopyTables(migrate.Tables)
	if err != nil {
		return dbError("copy schema definitions", err)
	}
	builder, err := entschema.NewMigrate(tx.transactionDriver)
	if err != nil {
		return dbError("prepare schema creation", err)
	}
	realm, err := builder.StateReader(tables...).ReadState(ctx)
	if err != nil {
		return dbError("read ent schema", err)
	}
	var changes []atlas.Change
	for _, namespace := range realm.Schemas {
		for _, table := range namespace.Tables {
			changes = append(changes, &atlas.AddTable{T: table})
		}
	}
	planner, namespace := sqlite.DefaultPlan, "main"
	if tx.Dialect() == dialect.Postgres {
		planner, namespace = postgres.DefaultPlan, "public"
	}
	plan, err := planner.PlanChanges(ctx, "create relay tables", changes, func(options *atlasmigrate.PlanOptions) {
		options.SchemaQualifier = &namespace
	})
	if err != nil {
		return dbError("plan schema creation", err)
	}
	for _, change := range plan.Changes {
		if err := tx.Exec(ctx, change.Cmd, change.Args, nil); err != nil {
			return dbError("create database schema", err)
		}
	}
	return nil
}
