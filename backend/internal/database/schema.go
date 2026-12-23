package database

import (
	"context"
	"errors"
	"strings"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"relay-leaf/backend/internal/database/ent/migrate"
)

const CurrentSchemaVersion = 1

var ErrIncompatibleSchema = errors.New("incompatible database schema: preserve this database and verify the relay-leaf version, or initialize a separate empty database")

// inspectSchema returns true only for a verified empty database. Existing
// application tables must match the column sets in the current ent Schema.
func inspectSchema(ctx context.Context, tx transaction) (bool, error) {
	// The names come from the generated schema and are quoted as SQL string
	// literals. In SQLite this also excludes the internal sqlite_schema row.
	tableNames := make([]string, 0, len(migrate.Tables))
	for _, table := range migrate.Tables {
		tableNames = append(tableNames, "'"+strings.ReplaceAll(table.Name, "'", "''")+"'")
	}
	names := strings.Join(tableNames, ", ")
	query := `SELECT t.name, c.name
		FROM pragma_table_list AS t JOIN pragma_table_xinfo(t.name, 'main') AS c
		WHERE t."schema" = 'main' AND t.type = 'table' AND t.name IN (` + names + ")"
	if tx.Dialect() == dialect.Postgres {
		query = `SELECT t.relname, c.attname
			FROM pg_catalog.pg_class AS t
			JOIN pg_catalog.pg_attribute AS c ON c.attrelid = t.oid
			WHERE t.relnamespace = 'public'::pg_catalog.regnamespace AND t.relkind = 'r'
			  AND c.attnum > 0 AND NOT c.attisdropped AND t.relname IN (` + names + ")"
	}
	var rows entsql.Rows
	if err := tx.Query(ctx, query, []any{}, &rows); err != nil {
		return false, dbError("inspect database tables", err)
	}
	defer rows.Close()
	actual := make(map[string]map[string]struct{})
	for rows.Next() {
		var table, column string
		if err := rows.Scan(&table, &column); err != nil {
			return false, dbError("inspect database table columns", err)
		}
		if actual[table] == nil {
			actual[table] = make(map[string]struct{})
		}
		actual[table][column] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return false, dbError("inspect database table columns", err)
	}
	if err := rows.Close(); err != nil {
		return false, dbError("finish database structure inspection", err)
	}

	if len(actual) == 0 {
		return inspectEmptySchema(ctx, tx)
	}
	for _, table := range migrate.Tables {
		columns := actual[table.Name]
		if len(columns) != len(table.Columns) {
			return false, ErrIncompatibleSchema
		}
		for _, column := range table.Columns {
			if _, exists := columns[column.Name]; !exists {
				return false, ErrIncompatibleSchema
			}
		}
	}
	return false, nil
}

func inspectEmptySchema(ctx context.Context, tx transaction) (bool, error) {
	var rows entsql.Rows
	if err := tx.Query(ctx, schemaObjectsQuery(tx.Dialect()), []any{}, &rows); err != nil {
		return false, dbError("inspect empty database", err)
	}
	defer rows.Close()
	count, err := entsql.ScanInt(&rows)
	if err != nil {
		return false, dbError("inspect empty database", err)
	}
	if count != 0 {
		return false, ErrIncompatibleSchema
	}
	return true, nil
}

func schemaPrefix(engine string) string {
	if engine == dialect.Postgres {
		return "public."
	}
	return "main."
}

func schemaObjectsQuery(engine string) string {
	if engine == dialect.Postgres {
		return `SELECT
			(SELECT count(*) FROM pg_catalog.pg_namespace
			 WHERE nspname !~ '^pg_' AND nspname NOT IN ('public', 'information_schema')) +
			(SELECT count(*) FROM pg_catalog.pg_class WHERE relnamespace = 'public'::pg_catalog.regnamespace) +
			(SELECT count(*) FROM pg_catalog.pg_proc WHERE pronamespace = 'public'::pg_catalog.regnamespace) +
			(SELECT count(*) FROM pg_catalog.pg_type WHERE typnamespace = 'public'::pg_catalog.regnamespace) +
			(SELECT count(*) FROM pg_catalog.pg_extension WHERE extname <> 'plpgsql') +
			(SELECT count(*) FROM pg_catalog.pg_event_trigger) +
			(SELECT count(*) FROM pg_catalog.pg_publication) +
			(SELECT count(*) FROM pg_catalog.pg_foreign_server)`
	}
	return `SELECT
		(SELECT count(*) FROM main.sqlite_schema) +
		(SELECT count(*) FROM pragma_application_id WHERE application_id <> 0) +
		(SELECT count(*) FROM pragma_user_version WHERE user_version <> 0)`
}
