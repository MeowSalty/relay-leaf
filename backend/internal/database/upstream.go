package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"

	entsql "entgo.io/ent/dialect/sql"
	"relay-leaf/backend/internal/database/ent/outboundproxy"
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
	PolicyBindings  []PolicyBinding                        `json:"policy_bindings"`
	DisplayName     *string                                `json:"display_name"`
	Labels          []string                               `json:"labels"`
	DefaultBaseURL  *string                                `json:"default_base_url"`
	ProxyID         *string                                `json:"proxy_id"`
	Connections     map[NativeInterface]UpstreamConnection `json:"connections"`
}

func (config UpstreamConfig) OutboundProxyID() (int64, bool, error) {
	return ParseOptionalProxyID(config.ProxyID)
}

// This sentinel fits existing databases' nonempty address constraint and
// cannot be confused with a previously valid explicit HTTP(S) address.
const inheritedBaseURL = "inherit"

func (connection UpstreamConnection) storedBaseURL() string {
	if connection.BaseURL == "" {
		return inheritedBaseURL
	}
	return connection.BaseURL
}

// EffectiveConnection resolves the address using the same upstream config
// snapshot as the connection and its endpoints.
func (config UpstreamConfig) EffectiveConnection(native NativeInterface) (UpstreamConnection, bool) {
	connection, configured := config.Connections[native]
	if configured && connection.BaseURL == "" && config.DefaultBaseURL != nil {
		connection.BaseURL = *config.DefaultBaseURL
	}
	return connection, configured
}

// ExecutionView fixes the effective addresses for one runtime snapshot.
func (upstream Upstream) ExecutionView() Upstream {
	upstream.Connections = maps.Clone(upstream.Connections)
	for native := range upstream.Connections {
		connection, _ := upstream.EffectiveConnection(native)
		upstream.Connections[native] = connection
	}
	upstream.DefaultBaseURL = nil
	return upstream
}

type UpstreamConnection struct {
	BaseURL               string                    `json:"base_url"`
	DefaultAuthentication *UpstreamAuth             `json:"default_authentication,omitempty"`
	Endpoints             map[NativeEndpoint]string `json:"endpoints"`
}

func storedDefaultAuth(auth *UpstreamAuth) (mode, headerName, prefix string) {
	if auth == nil {
		return "", "", ""
	}
	return string(auth.Mode), auth.HeaderName, auth.Prefix
}

func cloneUpstreamAuthPtr(auth *UpstreamAuth) *UpstreamAuth {
	if auth == nil {
		return nil
	}
	copied := *auth
	return &copied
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
	bindings, err := validatePolicyBindings(ctx, tx, input.PolicyBindings)
	if err != nil {
		return 0, err
	}
	proxyID, hasProxy, err := ParseOptionalProxyID(input.ProxyID)
	if err != nil {
		return 0, &FieldInputError{
			Field: "proxy_id",
			Err:   fmt.Errorf("%w: invalid outbound proxy id", ErrInvalidUpstream),
		}
	}
	if hasProxy {
		exists, err := tx.OutboundProxy.Query().Where(outboundproxy.IDEQ(proxyID)).Exist(ctx)
		if err != nil {
			return 0, dbError("check outbound proxy", err)
		}
		if !exists {
			return 0, &FieldInputError{
				Field: "proxy_id",
				Err:   fmt.Errorf("%w: outbound proxy does not exist", ErrInvalidUpstream),
			}
		}
	}
	settings, err := encodeUpstreamSettings(storedUpstreamSettings{input.RuntimeSettings, input.DefaultBaseURL})
	if err != nil {
		return 0, err
	}
	builder := tx.Upstream.Create().SetNillableDisplayName(input.DisplayName).SetRuntimeSettings(settings)
	if hasProxy {
		builder.SetOutboundProxyID(proxyID)
	}
	if len(labels) > 0 {
		builder.SetLabels(labels)
	}
	root, err := builder.Save(ctx)
	if err != nil {
		return 0, dbError("insert upstream", err)
	}
	if err := replaceUpstreamPolicyBindings(ctx, tx, root.ID, bindings); err != nil {
		return 0, err
	}
	for native, conn := range input.Connections {
		authMode, authHeader, authPrefix := storedDefaultAuth(conn.DefaultAuthentication)
		row, err := tx.UpstreamConnection.Create().SetUpstreamID(root.ID).
			SetNativeInterface(string(native)).SetBaseURL(conn.storedBaseURL()).
			SetDefaultAuthMode(authMode).SetDefaultAuthHeaderName(authHeader).SetDefaultAuthPrefix(authPrefix).Save(ctx)
		if err != nil {
			return 0, dbError("insert upstream connection", err)
		}
		for endpoint, path := range conn.Endpoints {
			if path == "" {
				continue
			}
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
			DisplayName           *string `sql:"display_name"`
			Labels                []byte  `sql:"labels"`
			Enabled               bool    `sql:"enabled"`
			Generation            int64   `sql:"restriction_generation"`
			RuntimeSettings       []byte  `sql:"runtime_settings"`
			OutboundProxyID       *int64  `sql:"outbound_proxy_id"`
			NativeInterface       *string `sql:"native_interface"`
			BaseURL               *string `sql:"base_url"`
			DefaultAuthMode       *string `sql:"default_auth_mode"`
			DefaultAuthHeaderName *string `sql:"default_auth_header_name"`
			DefaultAuthPrefix     *string `sql:"default_auth_prefix"`
			Version               *string `sql:"native_version"`
			Operation             *string `sql:"operation"`
			Path                  *string `sql:"path"`
		}
		err := tx.Upstream.Query().Where(entupstream.IDEQ(id)).Modify(func(root *entsql.Selector) {
			// Read the entire aggregate from a single statement snapshot.
			namespace := strings.TrimSuffix(schemaPrefix(tx.Dialect()), ".")
			conn := entsql.Table(upstreamconnection.Table).Schema(namespace)
			endpoint := entsql.Table(upstreamendpoint.Table).Schema(namespace)
			root.LeftJoin(conn).On(conn.C(upstreamconnection.FieldUpstreamID), root.C(entupstream.FieldID)).
				LeftJoin(endpoint).On(endpoint.C(upstreamendpoint.FieldConnectionID), conn.C(upstreamconnection.FieldID)).
				Select(root.C(entupstream.FieldDisplayName), root.C(entupstream.FieldLabels), root.C(entupstream.FieldEnabled),
					root.C(entupstream.FieldRestrictionGeneration), root.C(entupstream.FieldRuntimeSettings), root.C(entupstream.FieldOutboundProxyID),
					conn.C(upstreamconnection.FieldNativeInterface), conn.C(upstreamconnection.FieldBaseURL),
					conn.C(upstreamconnection.FieldDefaultAuthMode), conn.C(upstreamconnection.FieldDefaultAuthHeaderName), conn.C(upstreamconnection.FieldDefaultAuthPrefix),
					endpoint.C(upstreamendpoint.FieldNativeVersion), endpoint.C(upstreamendpoint.FieldOperation), endpoint.C(upstreamendpoint.FieldPath))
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
		settings, err := decodeUpstreamSettings(rows[0].RuntimeSettings)
		if err != nil {
			return err
		}
		bindings, err := readUpstreamPolicyBindings(ctx, tx, id)
		if err != nil {
			return err
		}
		var proxyID *string
		if rows[0].OutboundProxyID != nil {
			if *rows[0].OutboundProxyID <= 0 {
				return fmt.Errorf("%w: stored upstream outbound proxy ID is invalid", ErrUnverifiedDatabase)
			}
			formatted := strconv.FormatInt(*rows[0].OutboundProxyID, 10)
			proxyID = &formatted
		}
		result = Upstream{ID: id, Enabled: rows[0].Enabled, Generation: rows[0].Generation, UpstreamConfig: UpstreamConfig{
			RuntimeSettings: settings.UpstreamRuntime,
			DefaultBaseURL:  settings.DefaultBaseURL,
			ProxyID:         proxyID,
			PolicyBindings:  bindings,
			DisplayName:     rows[0].DisplayName,
			Labels:          labels,
		}}
		for _, row := range rows {
			if (row.NativeInterface == nil) != (row.BaseURL == nil) ||
				(row.NativeInterface == nil) != (row.DefaultAuthMode == nil) ||
				(row.NativeInterface == nil) != (row.DefaultAuthHeaderName == nil) ||
				(row.NativeInterface == nil) != (row.DefaultAuthPrefix == nil) ||
				(row.Version == nil) != (row.Operation == nil) ||
				(row.Version == nil) != (row.Path == nil) ||
				(row.Path != nil && *row.Path == "") ||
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
			if conn.BaseURL == inheritedBaseURL {
				conn.BaseURL = ""
			}
			if *row.DefaultAuthMode != "" || *row.DefaultAuthHeaderName != "" || *row.DefaultAuthPrefix != "" {
				auth := UpstreamAuth{
					Mode:       UpstreamAuthMode(*row.DefaultAuthMode),
					HeaderName: *row.DefaultAuthHeaderName,
					Prefix:     *row.DefaultAuthPrefix,
				}
				conn.DefaultAuthentication = &auth
			} else {
				conn.DefaultAuthentication = nil
			}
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
