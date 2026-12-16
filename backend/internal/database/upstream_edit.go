package database

import (
	"context"
	"fmt"
	"maps"

	"relay-leaf/backend/internal/database/ent"
	"relay-leaf/backend/internal/database/ent/outboundproxy"
	"relay-leaf/backend/internal/database/ent/policysource"
	"relay-leaf/backend/internal/database/ent/upstream"
	"relay-leaf/backend/internal/database/ent/upstreamconnection"
	"relay-leaf/backend/internal/database/ent/upstreamendpoint"
	"relay-leaf/backend/internal/database/ent/upstreampolicybinding"
)

type UpstreamEditMarks struct {
	Enabled         EditMark                                    `json:"enabled"`
	RuntimeSettings EditMark                                    `json:"runtime_settings"`
	PolicyBindings  EditMark                                    `json:"policy_bindings"`
	DisplayName     EditMark                                    `json:"display_name"`
	Labels          EditMark                                    `json:"labels"`
	DefaultBaseURL  EditMark                                    `json:"default_base_url"`
	ProxyID         EditMark                                    `json:"proxy_id"`
	Connections     map[NativeInterface]UpstreamConnectionMarks `json:"connections"`
}

type UpstreamConnectionMarks struct {
	BaseURL               EditMark                    `json:"base_url"`
	DefaultAuthentication EditMark                    `json:"default_authentication"`
	Endpoints             map[NativeEndpoint]EditMark `json:"endpoints"`
}

type UpstreamEdit struct {
	RuntimeSettings *FieldEdit[UpstreamRuntime]                `json:"runtime_settings"`
	PolicyBindings  *FieldEdit[[]PolicyBinding]                `json:"policy_bindings"`
	DisplayName     *FieldEdit[*string]                        `json:"display_name"`
	Labels          *FieldEdit[[]string]                       `json:"labels"`
	DefaultBaseURL  *FieldEdit[*string]                        `json:"default_base_url"`
	ProxyID         *FieldEdit[*string]                        `json:"proxy_id"`
	Connections     map[NativeInterface]UpstreamConnectionEdit `json:"connections"`
}

// A nil base URL removes the connection. An empty string makes it inherit the
// default address. Removing a connection also requires clearing its default
// authentication and endpoints.
type UpstreamConnectionEdit struct {
	BaseURL               *FieldEdit[*string]                   `json:"base_url"`
	DefaultAuthentication *FieldEdit[*UpstreamAuth]             `json:"default_authentication"`
	Endpoints             map[NativeEndpoint]FieldEdit[*string] `json:"endpoints"`
}

var nativeInterfaces = [...]NativeInterface{NativeOpenAI, NativeAnthropic, NativeGemini}

func upstreamBaseField(native NativeInterface) string {
	return string(native) + "/base_url"
}

func upstreamDefaultAuthField(native NativeInterface) string {
	return string(native) + "/default_authentication"
}

func upstreamEndpointField(native NativeInterface, endpoint NativeEndpoint) string {
	return string(native) + "/" + endpoint.Version + "/" + string(endpoint.Operation)
}

// GetUpstreamForEdit includes marks for configured and currently unset slots.
func (s *Store) GetUpstreamForEdit(ctx context.Context, id int64) (Upstream, UpstreamEditMarks, error) {
	current, err := s.GetUpstream(ctx, id)
	if err != nil {
		return Upstream{}, UpstreamEditMarks{}, err
	}
	marks := UpstreamEditMarks{
		Enabled:         editSigningKey.mark("upstream", id, "enabled", current.Enabled),
		RuntimeSettings: editSigningKey.mark("upstream", id, "runtime_settings", current.RuntimeSettings),
		PolicyBindings:  editSigningKey.mark("upstream", id, "policy_bindings", current.PolicyBindings),
		DisplayName:     editSigningKey.mark("upstream", id, "display_name", current.DisplayName),
		Labels:          editSigningKey.mark("upstream", id, "labels", current.Labels),
		DefaultBaseURL:  editSigningKey.mark("upstream", id, "default_base_url", current.DefaultBaseURL),
		ProxyID:         editSigningKey.mark("upstream", id, "proxy_id", current.ProxyID),
		Connections:     make(map[NativeInterface]UpstreamConnectionMarks, len(nativeInterfaces)),
	}
	for _, native := range nativeInterfaces {
		conn, present := current.Connections[native]
		var defaultAuth *UpstreamAuth
		if present {
			defaultAuth = conn.DefaultAuthentication
		}
		slot := UpstreamConnectionMarks{
			BaseURL:               editSigningKey.mark("upstream", id, upstreamBaseField(native), configuredValue(conn.BaseURL, present)),
			DefaultAuthentication: editSigningKey.mark("upstream", id, upstreamDefaultAuthField(native), defaultAuth),
			Endpoints:             make(map[NativeEndpoint]EditMark),
		}
		for _, endpoint := range supportedEndpoints(native) {
			path, set := conn.Endpoints[endpoint]
			slot.Endpoints[endpoint] = editSigningKey.mark("upstream", id, upstreamEndpointField(native, endpoint), configuredValue(path, set))
		}
		marks.Connections[native] = slot
	}
	return current, marks, nil
}

func (s *Store) UpdateUpstream(ctx context.Context, id int64, edit UpstreamEdit) error {
	tables := []string{upstream.Table, upstreamconnection.Table, upstreamendpoint.Table, upstreampolicybinding.Table, policysource.Table, outboundproxy.Table}
	return s.maintainConfig(ctx, "commit upstream edit", tables, func(tx transaction) error {
		current, err := readUpstream(ctx, tx, id)
		if err != nil {
			return err
		}
		after, err := applyUpstreamEdit(current, edit)
		if err != nil {
			return err
		}
		if err := checkEdit(edit.PolicyBindings, "upstream", id, "policy_bindings", current.PolicyBindings); err != nil {
			return err
		}
		if err := checkEdit(edit.RuntimeSettings, "upstream", id, "runtime_settings", current.RuntimeSettings); err != nil {
			return err
		}
		var newProxyID *int64
		if edit.ProxyID != nil && after.ProxyID != nil {
			proxyID, _, err := ParseOptionalProxyID(after.ProxyID)
			if err != nil {
				return &FieldInputError{
					Field: "proxy_id",
					Err:   fmt.Errorf("%w: invalid outbound proxy id", ErrInvalidUpstream),
				}
			}
			exists, err := tx.OutboundProxy.Query().Where(outboundproxy.IDEQ(proxyID)).Exist(ctx)
			if err != nil {
				return dbError("check outbound proxy", err)
			}
			if !exists {
				return &FieldInputError{
					Field: "proxy_id",
					Err:   fmt.Errorf("%w: outbound proxy does not exist", ErrInvalidUpstream),
				}
			}
			newProxyID = &proxyID
		}
		if edit.PolicyBindings != nil {
			if edit.PolicyBindings.Value == nil {
				return &FieldInputError{Field: "policy_bindings", Err: fmt.Errorf("%w: policy_bindings cannot be null", ErrInvalidPolicy)}
			}
			bindings, err := validatePolicyBindings(ctx, tx, edit.PolicyBindings.Value)
			if err != nil {
				return err
			}
			if err := replaceUpstreamPolicyBindings(ctx, tx, id, bindings); err != nil {
				return err
			}
		}
		if edit.DisplayName != nil || edit.Labels != nil || edit.RuntimeSettings != nil || edit.DefaultBaseURL != nil || edit.ProxyID != nil {
			update := tx.Upstream.UpdateOneID(id)
			if edit.RuntimeSettings != nil || edit.DefaultBaseURL != nil {
				runtime := current.RuntimeSettings
				if edit.RuntimeSettings != nil {
					runtime = edit.RuntimeSettings.Value
				}
				settings, err := encodeUpstreamSettings(storedUpstreamSettings{runtime, after.DefaultBaseURL})
				if err != nil {
					return err
				}
				update.SetRuntimeSettings(settings)
			}
			if edit.DisplayName != nil {
				if after.DisplayName == nil {
					update.ClearDisplayName()
				} else {
					update.SetDisplayName(*after.DisplayName)
				}
			}
			if edit.Labels != nil {
				update.SetLabels(after.Labels)
			}
			if edit.ProxyID != nil {
				if newProxyID == nil {
					update.ClearOutboundProxyID()
				} else {
					update.SetOutboundProxyID(*newProxyID)
				}
			}
			if err := update.Exec(ctx); err != nil {
				return dbError("edit upstream metadata", err)
			}
		}
		for native, change := range edit.Connections {
			conn, present := after.Connections[native]
			if err := writeUpstreamConnectionEdit(ctx, tx, id, native, conn, present, change); err != nil {
				return err
			}
		}
		return nil
	})
}

func applyUpstreamEdit(current Upstream, edit UpstreamEdit) (UpstreamConfig, error) {
	id := current.ID
	if err := checkEdit(edit.DisplayName, "upstream", id, "display_name", current.DisplayName); err != nil {
		return UpstreamConfig{}, err
	}
	if err := checkEdit(edit.Labels, "upstream", id, "labels", current.Labels); err != nil {
		return UpstreamConfig{}, err
	}
	after := current.UpstreamConfig
	if err := checkEdit(edit.DefaultBaseURL, "upstream", id, "default_base_url", current.DefaultBaseURL); err != nil {
		return UpstreamConfig{}, err
	}
	if err := checkEdit(edit.ProxyID, "upstream", id, "proxy_id", current.ProxyID); err != nil {
		return UpstreamConfig{}, err
	}
	if edit.DefaultBaseURL != nil {
		after.DefaultBaseURL = edit.DefaultBaseURL.Value
	}
	if edit.ProxyID != nil {
		after.ProxyID = cloneStringPtr(edit.ProxyID.Value)
	}
	if edit.DisplayName != nil {
		after.DisplayName = edit.DisplayName.Value
	}
	if edit.Labels != nil {
		labels, err := normalizeEditedLabels(edit.Labels.Value, ErrInvalidUpstream)
		if err != nil {
			return UpstreamConfig{}, err
		}
		after.Labels = labels
	}
	after.Connections = maps.Clone(current.Connections)
	if after.Connections == nil {
		after.Connections = make(map[NativeInterface]UpstreamConnection)
	}
	for native, change := range edit.Connections {
		if !supportsNativeInterface(native) {
			return UpstreamConfig{}, fmt.Errorf("%w: unsupported native interface", ErrInvalidUpstream)
		}
		conn, present := current.Connections[native]
		baseURL := configuredValue(conn.BaseURL, present)
		if err := checkEdit(change.BaseURL, "upstream", id, upstreamBaseField(native), baseURL); err != nil {
			return UpstreamConfig{}, err
		}
		if change.BaseURL != nil {
			baseURL = change.BaseURL.Value
		}
		var defaultAuth *UpstreamAuth
		if present {
			defaultAuth = cloneUpstreamAuthPtr(conn.DefaultAuthentication)
		}
		if err := checkEdit(change.DefaultAuthentication, "upstream", id, upstreamDefaultAuthField(native), defaultAuth); err != nil {
			return UpstreamConfig{}, err
		}
		if change.DefaultAuthentication != nil {
			defaultAuth = cloneUpstreamAuthPtr(change.DefaultAuthentication.Value)
		}
		paths := make(map[NativeEndpoint]string, len(conn.Endpoints))
		maps.Copy(paths, conn.Endpoints)
		for endpoint, field := range change.Endpoints {
			if !supportsNativeEndpoint(native, endpoint) {
				return UpstreamConfig{}, fmt.Errorf("%w: unsupported version or operation", ErrInvalidUpstream)
			}
			old, set := conn.Endpoints[endpoint]
			if err := checkEdit(&field, "upstream", id, upstreamEndpointField(native, endpoint), configuredValue(old, set)); err != nil {
				return UpstreamConfig{}, err
			}
			if field.Value == nil || *field.Value == "" {
				delete(paths, endpoint)
			} else {
				paths[endpoint] = *field.Value
			}
		}
		if baseURL == nil {
			if len(paths) != 0 {
				return UpstreamConfig{}, fmt.Errorf("%w: an endpoint requires a configured interface address", ErrInvalidUpstream)
			}
			if defaultAuth != nil {
				return UpstreamConfig{}, &FieldInputError{
					Field: "connections." + string(native) + ".default_authentication",
					Err:   fmt.Errorf("%w: default authentication requires a configured interface address", ErrInvalidUpstream),
				}
			}
			delete(after.Connections, native)
		} else {
			after.Connections[native] = UpstreamConnection{
				BaseURL:               *baseURL,
				DefaultAuthentication: defaultAuth,
				Endpoints:             paths,
			}
		}
	}
	return after, validateUpstream(after)
}

func writeUpstreamConnectionEdit(ctx context.Context, tx transaction, id int64, native NativeInterface,
	after UpstreamConnection, present bool, change UpstreamConnectionEdit,
) error {
	conn, err := tx.UpstreamConnection.Query().Where(upstreamconnection.UpstreamIDEQ(id),
		upstreamconnection.NativeInterfaceEQ(string(native))).Only(ctx)
	switch {
	case ent.IsNotFound(err) && !present:
		return nil
	case ent.IsNotFound(err):
		authMode, authHeader, authPrefix := storedDefaultAuth(after.DefaultAuthentication)
		conn, err = tx.UpstreamConnection.Create().SetUpstreamID(id).SetNativeInterface(string(native)).
			SetBaseURL(after.storedBaseURL()).
			SetDefaultAuthMode(authMode).SetDefaultAuthHeaderName(authHeader).SetDefaultAuthPrefix(authPrefix).
			Save(ctx)
	case err == nil && present && (change.BaseURL != nil || change.DefaultAuthentication != nil):
		update := tx.UpstreamConnection.UpdateOneID(conn.ID)
		if change.BaseURL != nil {
			update.SetBaseURL(after.storedBaseURL())
		}
		if change.DefaultAuthentication != nil {
			authMode, authHeader, authPrefix := storedDefaultAuth(after.DefaultAuthentication)
			update.SetDefaultAuthMode(authMode).SetDefaultAuthHeaderName(authHeader).SetDefaultAuthPrefix(authPrefix)
		}
		err = update.Exec(ctx)
	}
	if err != nil {
		return dbError("edit upstream interface address", err)
	}
	for endpoint, field := range change.Endpoints {
		if err := writeUpstreamEndpointEdit(ctx, tx, conn.ID, endpoint, field.Value); err != nil {
			return err
		}
	}
	if !present {
		if err := tx.UpstreamConnection.DeleteOneID(conn.ID).Exec(ctx); err != nil {
			return dbError("clear upstream interface address", err)
		}
	}
	return nil
}

func writeUpstreamEndpointEdit(ctx context.Context, tx transaction, connID int64, endpoint NativeEndpoint, path *string) error {
	byConnection := upstreamendpoint.ConnectionIDEQ(connID)
	byVersion := upstreamendpoint.NativeVersionEQ(endpoint.Version)
	byOperation := upstreamendpoint.OperationEQ(string(endpoint.Operation))
	if path == nil || *path == "" {
		_, err := tx.UpstreamEndpoint.Delete().Where(byConnection, byVersion, byOperation).Exec(ctx)
		if err != nil {
			return dbError("clear upstream endpoint", err)
		}
		return nil
	}
	n, err := tx.UpstreamEndpoint.Update().Where(byConnection, byVersion, byOperation).SetPath(*path).Save(ctx)
	if err == nil && n == 0 {
		err = tx.UpstreamEndpoint.Create().SetConnectionID(connID).SetNativeVersion(endpoint.Version).
			SetOperation(string(endpoint.Operation)).SetPath(*path).Exec(ctx)
	}
	if err != nil {
		return dbError("edit upstream endpoint", err)
	}
	return nil
}
