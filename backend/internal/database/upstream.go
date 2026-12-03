package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	entsql "entgo.io/ent/dialect/sql"
	entupstream "relay-leaf/backend/internal/database/ent/upstream"
	"relay-leaf/backend/internal/database/ent/upstreamconnection"
	"relay-leaf/backend/internal/database/ent/upstreamendpoint"
)

var (
	ErrDatabaseUninitialized = errors.New("database is uninitialized")
	ErrInvalidUpstream       = errors.New("invalid upstream configuration")
	ErrUpstreamNotFound      = errors.New("upstream does not exist")
)

// UpstreamConfig contains the editable data for an independently managed upstream.
// A nil DisplayName leaves the name unset. Missing interfaces and endpoints
// express missing configuration.
type UpstreamConfig struct {
	RuntimeSettings UpstreamRuntime                        `json:"runtime_settings"`
	PolicyID        *string                                `json:"policy_id"`
	DisplayName     *string                                `json:"display_name"`
	Labels          []string                               `json:"labels"`
	Connections     map[NativeInterface]UpstreamConnection `json:"connections"`
}

type UpstreamConnection struct {
	BaseURL   string                    `json:"base_url"`
	Endpoints map[NativeEndpoint]string `json:"endpoints"`
}

type Upstream struct {
	ID         int64 `json:"id,string"`
	Enabled    bool  `json:"enabled"`
	Generation int64 `json:"-"`
	UpstreamConfig
}

// CreateUpstream saves the root and each configured operation in one transaction.
func (s *Store) CreateUpstream(ctx context.Context, input UpstreamConfig) (int64, error) {
	if err := validateUpstream(input); err != nil {
		return 0, err
	}
	var id int64
	err := s.transact(ctx, sql.TxOptions{}, "commit upstream creation", func(tx transaction) error {
		state, err := readInitializationState(ctx, tx)
		if err != nil {
			return err
		}
		if state == Uninitialized {
			return ErrDatabaseUninitialized
		}

		id, err = createUpstream(ctx, tx, input)
		return err
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

// createUpstream requires validated configuration and an initialized schema.
func createUpstream(ctx context.Context, tx transaction, input UpstreamConfig) (int64, error) {
	labels, err := normalizeTargetLabels(input.Labels)
	if err != nil {
		return 0, fmt.Errorf("%w: invalid labels", ErrInvalidUpstream)
	}
	policyID, err := checkedPolicyID(ctx, tx, input.PolicyID)
	if err != nil {
		return 0, err
	}
	settings, err := encodeUpstreamRuntime(input.RuntimeSettings)
	if err != nil {
		return 0, err
	}
	builder := tx.Upstream.Create().SetNillableDisplayName(input.DisplayName).SetNillablePolicyID(policyID).SetRuntimeSettings(settings)
	if len(labels) > 0 {
		builder.SetLabels(labels)
	}
	root, err := builder.Save(ctx)
	if err != nil {
		return 0, dbError("insert upstream", err)
	}
	for native, conn := range input.Connections {
		row, err := tx.UpstreamConnection.Create().SetUpstreamID(root.ID).
			SetNativeInterface(string(native)).SetBaseURL(conn.BaseURL).Save(ctx)
		if err != nil {
			return 0, dbError("insert upstream connection", err)
		}
		for endpoint, path := range conn.Endpoints {
			if err := tx.UpstreamEndpoint.Create().SetConnectionID(row.ID).
				SetNativeVersion(endpoint.Version).SetOperation(string(endpoint.Operation)).SetPath(path).Exec(ctx); err != nil {
				return 0, dbError("insert upstream endpoint", err)
			}
		}
	}
	return root.ID, nil
}

// GetUpstream loads the root, connections and endpoints from the same snapshot.
func (s *Store) GetUpstream(ctx context.Context, id int64) (Upstream, error) {
	var result Upstream
	err := s.readConfig(ctx, func(tx transaction) error {
		var err error
		result, err = readUpstream(ctx, tx, id)
		return err
	})
	return result, err
}

func readUpstream(ctx context.Context, tx transaction, id int64) (Upstream, error) {
	var result Upstream
	err := func() error {
		var rows []struct {
			DisplayName     *string `sql:"display_name"`
			Labels          []byte  `sql:"labels"`
			Enabled         bool    `sql:"enabled"`
			Generation      int64   `sql:"restriction_generation"`
			PolicyID        *int64  `sql:"policy_id"`
			RuntimeSettings []byte  `sql:"runtime_settings"`
			NativeInterface *string `sql:"native_interface"`
			BaseURL         *string `sql:"base_url"`
			Version         *string `sql:"native_version"`
			Operation       *string `sql:"operation"`
			Path            *string `sql:"path"`
		}
		err := tx.Upstream.Query().Where(entupstream.IDEQ(id)).Modify(func(root *entsql.Selector) {
			// Read the entire aggregate from a single statement snapshot.
			namespace := strings.TrimSuffix(schemaPrefix(tx.Dialect()), ".")
			conn := entsql.Table(upstreamconnection.Table).Schema(namespace)
			endpoint := entsql.Table(upstreamendpoint.Table).Schema(namespace)
			root.LeftJoin(conn).On(conn.C(upstreamconnection.FieldUpstreamID), root.C(entupstream.FieldID)).
				LeftJoin(endpoint).On(endpoint.C(upstreamendpoint.FieldConnectionID), conn.C(upstreamconnection.FieldID)).
				Select(root.C(entupstream.FieldDisplayName), root.C(entupstream.FieldLabels), root.C(entupstream.FieldEnabled),
					root.C(entupstream.FieldRestrictionGeneration), root.C(entupstream.FieldPolicyID), root.C(entupstream.FieldRuntimeSettings), conn.C(upstreamconnection.FieldNativeInterface),
					conn.C(upstreamconnection.FieldBaseURL), endpoint.C(upstreamendpoint.FieldNativeVersion),
					endpoint.C(upstreamendpoint.FieldOperation), endpoint.C(upstreamendpoint.FieldPath))
		}).Scan(ctx, &rows)
		if err != nil {
			return dbError("read upstream configuration", err)
		}
		if len(rows) == 0 {
			return ErrUpstreamNotFound
		}
		labels, err := decodeTargetLabels(rows[0].Labels)
		if err != nil {
			return err
		}
		settings, err := decodeUpstreamRuntime(rows[0].RuntimeSettings)
		if err != nil {
			return err
		}
		result = Upstream{ID: id, Enabled: rows[0].Enabled, Generation: rows[0].Generation, UpstreamConfig: UpstreamConfig{
			RuntimeSettings: settings,
			PolicyID:        stringID(rows[0].PolicyID),
			DisplayName:     rows[0].DisplayName,
			Labels:          labels,
		}}
		for _, row := range rows {
			if (row.NativeInterface == nil) != (row.BaseURL == nil) ||
				(row.Version == nil) != (row.Operation == nil) ||
				(row.Version == nil) != (row.Path == nil) ||
				(row.NativeInterface == nil && row.Version != nil) {
				return ErrUnverifiedDatabase
			}
			if row.NativeInterface == nil {
				continue
			}
			if result.Connections == nil {
				result.Connections = make(map[NativeInterface]UpstreamConnection)
			}
			native := NativeInterface(*row.NativeInterface)
			conn := result.Connections[native]
			conn.BaseURL = *row.BaseURL
			if row.Version != nil {
				if conn.Endpoints == nil {
					conn.Endpoints = make(map[NativeEndpoint]string)
				}
				key := NativeEndpoint{Version: *row.Version, Operation: NativeOperation(*row.Operation)}
				conn.Endpoints[key] = *row.Path
			}
			result.Connections[native] = conn
		}
		if err := validateUpstream(result.UpstreamConfig); err != nil {
			return fmt.Errorf("%w: stored upstream configuration is invalid", ErrUnverifiedDatabase)
		}
		return nil
	}()
	if err != nil {
		return Upstream{}, err
	}
	return result, nil
}
