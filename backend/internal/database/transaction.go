package database

import (
	"context"
	"database/sql"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"relay-leaf/backend/internal/database/ent"
)

// The outer Store transaction owns commit and rollback. ent may use a nested
// transaction for parts of a mutation, which must reuse the same connection.
type transactionDriver struct {
	dialect.Driver
	dialect.ExecQuerier
}

type transaction struct {
	*ent.Client
	transactionDriver
}

func (d transactionDriver) Exec(ctx context.Context, query string, args, result any) error {
	return d.ExecQuerier.Exec(ctx, query, args, result)
}

func (d transactionDriver) Query(ctx context.Context, query string, args, result any) error {
	return d.ExecQuerier.Query(ctx, query, args, result)
}

func (d transactionDriver) Tx(context.Context) (dialect.Tx, error) {
	return dialect.NopTx(d), nil
}

func (s *Store) transact(ctx context.Context, opts sql.TxOptions, commit string, action func(transaction) error) error {
	if !opts.ReadOnly && s.readOnly {
		return ErrDatabaseReadOnly
	}
	if s.driver.Dialect() == dialect.Postgres && opts.Isolation == sql.LevelDefault {
		// Schema checks after acquiring the transaction lock must see the
		// preceding lock holder's commit, regardless of session defaults.
		opts.Isolation = sql.LevelReadCommitted
	}
	tx, err := s.driver.BeginTx(ctx, (*entsql.TxOptions)(&opts))
	if err != nil {
		return dbError("open database transaction", err)
	}
	defer tx.Rollback()
	driver := transactionDriver{Driver: s.driver, ExecQuerier: tx}
	namespace := ""
	if driver.Dialect() == dialect.Postgres {
		namespace = "public"
		if err := tx.Exec(ctx, "SET LOCAL search_path = pg_catalog", []any{}, nil); err != nil {
			return dbError("set database transaction search path", err)
		}
		if !opts.ReadOnly {
			if err := tx.Exec(ctx, "SET LOCAL synchronous_commit = on", []any{}, nil); err != nil {
				return dbError("enable durable database commit", err)
			}
		}
		if err := tx.Exec(ctx, "SELECT pg_catalog.pg_advisory_xact_lock(1818583398, 1)", []any{}, nil); err != nil {
			return dbError("lock database schema state", err)
		}
	}
	client := ent.NewClient(ent.Driver(driver), ent.AlternateSchema(ent.SchemaConfig{
		AdminAccount: namespace, AdminCredential: namespace, AdminToken: namespace, Initialization: namespace,
		OutboundProxy: namespace,
		Upstream: namespace, UpstreamConnection: namespace, UpstreamEndpoint: namespace, UpstreamPolicyBinding: namespace,
		UpstreamCredential: namespace, UpstreamCredentialAuth: namespace, UpstreamCredentialPolicyBinding: namespace,
		RequestProfile: namespace, RequestProfileCondition: namespace, RequestProfileConditionObject: namespace, RequestProfilePolicyBinding: namespace,
		GatewayKey:  namespace,
		PublicModel: namespace, ModelRule: namespace, PolicySource: namespace,
		ResponseBinding: namespace, RequestObservation: namespace, AttemptObservation: namespace,
		ObservationRetention: namespace, ObservationRequestRollup: namespace,
		ObservationAttemptRollup: namespace, ObservationErrorRollup: namespace,
		DirectorySnapshot: namespace, SystemSettings: namespace,
	}))
	current := transaction{Client: client, transactionDriver: driver}
	if auth, ok := ctx.Value(adminAuthorizationKey{}).(AdminAuthorization); ok {
		if _, err := verifyAdmin(ctx, current, auth); err != nil {
			return err
		}
	}
	if err := action(current); err != nil {
		return err
	}
	if !opts.ReadOnly {
		if err := tx.Commit(); err != nil {
			return commitError(commit, err)
		}
	}
	return nil
}
