package management

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
	"relay-leaf/backend/internal/logging"
)

var errInvalidInput = errors.New("invalid management input")

func (s *Server) logConfigChange(ctx context.Context, state gateway.ApplyState, err error) {
	logger := logging.FromContext(ctx)
	meta := auditMetaFromContext(ctx)
	attrs := []any{
		"account_id", meta.accountID,
		"method", meta.method,
		"path", meta.path,
	}
	if meta.authKind != "" {
		attrs = append(attrs, "auth_kind", meta.authKind)
	}
	if meta.tokenID != "" {
		attrs = append(attrs, "token_id", meta.tokenID)
	}
	if err != nil {
		if errors.Is(err, database.ErrCommitOutcomeUnknown) {
			logger.Warn("management.config.commit_unknown", attrs...)
		}
		return
	}
	attrs = append(attrs, "apply_state", string(state))
	logger.Info("management.config.changed", attrs...)
}

func (s *Server) dispatch(w http.ResponseWriter, req *http.Request, path string, auth database.AdminAuthorization) response {
	ctx := req.Context()
	switch req.Method + " " + path {
	case "GET /catalog", "POST /catalog/refresh":
		return s.catalog(w, req, path, auth)
	case "GET /session":
		var account database.AdminAccount
		err := s.store.DeliverAdmin(ctx, auth, func(current database.AdminAccount) error {
			account = current
			return nil
		})
		return readResult(sessionView{Account: account, Expires: auth.Expires}, err)
	case "GET /status":
		state, hasProfiles, err := s.store.ConfigurationStatus(ctx)
		if err != nil {
			return response{err: err}
		}
		publication := "unavailable"
		if state == database.Initialized && !hasProfiles {
			publication = "not_configured"
		} else {
			for _, profile := range s.runtime.Publication() {
				if profile.Active {
					publication = "ready"
					break
				}
				publication = "pending"
			}
		}
		return readResult(map[string]string{"initialization": string(state), "publication": publication}, nil)
	case "GET /publication":
		return readResult(map[string]any{"items": s.runtime.Publication()}, nil)
	case "GET /runtime/health":
		return s.runtimeHealth(req)
	case "GET /runtime/in-flight":
		return s.runtimeInFlight(req)
	case "POST /runtime/cooldowns/clear":
		return s.clearCooldowns(w, req, auth)
	case "POST /runtime/log-level":
		return s.setRuntimeLogLevel(w, req, auth)
	case "GET /system/settings":
		return s.getSystemSettings(req)
	case "PATCH /system/settings":
		return s.patchSystemSettings(w, req, auth)
	case "GET /system/overview":
		return s.getSystemOverview(req, auth)
	case "POST /system/maintenance/cleanup":
		return s.runMaintenanceCleanup(w, req, auth)
	case "GET /accounts":
		accounts, err := s.store.AdminAccounts(ctx)
		return readResult(map[string]any{"items": accounts}, err)
	case "POST /accounts":
		var input struct{ Username, Password string }
		if err := decode(w, req, &input); err != nil {
			return response{err: err}
		}
		if !s.takePasswordSlot(ctx) {
			return response{err: ctx.Err()}
		}
		defer s.releasePasswordSlot()
		password := []byte(input.Password)
		defer clear(password)
		id, err := s.store.CreateAdmin(ctx, input.Username, password)
		if err == nil {
			logging.FromContext(ctx).Info("management.account.created",
				"account_id", auth.AccountID,
				"target_account_id", id,
			)
		}
		return writeResult(http.StatusCreated, map[string]any{"id": id, "result": saved("not_applicable")}, err)
	case "POST /session/password":
		var input struct {
			Current      string `json:"current_password"`
			New          string `json:"new_password"`
			RevokeTokens bool   `json:"revoke_tokens"`
		}
		if err := decode(w, req, &input); err != nil {
			return response{err: err}
		}
		if !s.takePasswordSlot(ctx) {
			return response{err: ctx.Err()}
		}
		defer s.releasePasswordSlot()
		current, next := []byte(input.Current), []byte(input.New)
		defer clear(current)
		defer clear(next)
		err := s.store.ChangeAdminPasswordWithOptions(ctx, auth, current, next, input.RevokeTokens)
		if err == nil {
			logging.FromContext(ctx).Info("management.account.password_changed",
				"account_id", auth.AccountID,
				"revoke_tokens", input.RevokeTokens,
			)
		}
		return writeResult(http.StatusOK, map[string]any{"result": saved("not_applicable")}, err)
	case "POST /minimal-access":
		return s.createMinimalAccess(w, req)
	case "POST /upstream-access":
		return s.createUpstreamAccess(w, req)
	case "POST /upstream-models/preview":
		return s.previewUpstreamModels(w, req, auth)
	case "POST /upstream-models/filter-preview":
		return s.previewUpstreamFilter(w, req)
	case "POST /labels/rename-preview", "POST /labels/rename":
		return s.renameLabels(w, req, path == "/labels/rename-preview")
	}
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if len(parts) == 3 && parts[0] == "accounts" && req.Method == http.MethodPost && parts[2] == "state" {
		var input struct {
			Enabled *bool `json:"enabled"`
		}
		if err := decode(w, req, &input); err != nil {
			return response{err: err}
		}
		if input.Enabled == nil {
			return response{err: errInvalidInput}
		}
		err := s.store.SetAdminEnabled(ctx, parts[1], *input.Enabled)
		if err == nil {
			logging.FromContext(ctx).Info("management.account.state_changed",
				"account_id", auth.AccountID,
				"target_account_id", parts[1],
				"enabled", *input.Enabled,
			)
		}
		return writeResult(http.StatusOK, map[string]any{"result": saved("not_applicable")}, err)
	}
	switch parts[0] {
	case "admin-tokens":
		return s.serveAdminTokens(w, req, parts, auth)
	case "upstreams", "credentials", "request-profiles", "gateway-keys":
		return s.serveConfig(w, req, parts)
	case "proxies":
		return s.serveProxies(w, req, parts)
	case "models":
		return s.serveModels(w, req, parts)
	case "policies":
		return s.servePolicies(w, req, parts)
	case "observations":
		return s.serveObservations(w, req, parts)
	case "runtime":
		if req.Method == http.MethodGet && len(parts) == 4 && parts[1] == "in-flight" && parts[2] != "" && parts[3] == "diagnostics" {
			return s.runtimeInFlightDiagnostics(req, parts[2])
		}
		return response{err: errUnknownRoute}
	default:
		return response{err: errUnknownRoute}
	}
}

func (s *Server) edited(ctx context.Context, status int, values map[string]any, edit func() error, targets ...gateway.PublicationTarget) response {
	return s.editedTargets(ctx, status, values, edit, func() []gateway.PublicationTarget {
		for i := range targets {
			if targets[i].ID != 0 || targets[i].Kind == "models" {
				continue
			}
			field := "id"
			if targets[i].Kind == "minimal_access" {
				targets[i].Kind, field = "profile", "request_profile_id"
			}
			if id, ok := values[field].(string); ok {
				targets[i].ID, _ = parseID(id)
			}
		}
		return targets
	})
}

func (s *Server) editedTargets(ctx context.Context, status int, values map[string]any, edit func() error, targets func() []gateway.PublicationTarget) response {
	state, err := s.runtime.Change(ctx, edit, targets)
	s.logConfigChange(ctx, state, err)
	if err != nil {
		return response{err: err}
	}
	if values == nil {
		values = make(map[string]any)
	}
	values["result"] = saved(state)
	result := writeResult(status, values, nil)
	_, result.protected = values["material"]
	return result
}

func parseID(text string) (int64, error) {
	value, err := strconv.ParseInt(text, 10, 64)
	if err != nil || value <= 0 || strconv.FormatInt(value, 10) != text {
		return 0, errInvalidInput
	}
	return value, nil
}

func stringsOfIDs(ids []int64) []string {
	result := make([]string, len(ids))
	for i, id := range ids {
		result[i] = strconv.FormatInt(id, 10)
	}
	return result
}

func (s *Server) setRestriction(w http.ResponseWriter, req *http.Request, kind database.RestrictionKind, id int64) response {
	var input struct {
		Baseline database.EditMark `json:"baseline"`
		Enabled  *bool             `json:"enabled"`
		Abort    bool              `json:"abort"`
	}
	if err := decode(w, req, &input); err != nil {
		return response{err: err}
	}
	if input.Enabled == nil || input.Baseline == "" {
		return response{err: errInvalidInput}
	}
	ctx := req.Context()
	state, restriction, err := s.runtime.SetRestriction(ctx, database.Restriction{Kind: kind, ID: id, Baseline: input.Baseline}, *input.Enabled, input.Abort)
	s.logConfigChange(ctx, state, err)
	return writeResult(http.StatusOK, map[string]any{"result": saved(state), "restriction": restriction}, err)
}

var kinds = map[string]database.RestrictionKind{
	"gateway-keys": database.RestrictKey, "credentials": database.RestrictCredential, "upstreams": database.RestrictUpstream,
}
