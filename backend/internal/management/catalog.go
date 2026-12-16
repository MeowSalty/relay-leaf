package management

import (
	"errors"
	"net/http"
	"strconv"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
	"relay-leaf/backend/internal/logging"
)

func (s *Server) catalog(w http.ResponseWriter, req *http.Request, path string, auth database.AdminAuthorization) response {
	ctx := req.Context()
	if path == "/catalog" && req.Method == http.MethodGet {
		query := req.URL.Query()
		limit := 30
		if count := query.Get("limit"); count != "" {
			value, err := strconv.Atoi(count)
			if err != nil || value < 1 || value > 100 {
				return response{err: errInvalidInput}
			}
			limit = value
		}
		snapshot, err := s.store.Catalog(ctx)
		if err != nil && !errors.Is(err, database.ErrCatalogUnavailable) {
			return response{err: err}
		}
		result := map[string]any{"items": snapshot.Find(query.Get("q"), limit)}
		if err != nil {
			result["unavailable"] = true
		}
		if base := query.Get("base_id"); base != "" {
			members, found := snapshot.Members(base)
			candidates, err := s.store.CatalogCandidates(ctx, members)
			if err != nil {
				return response{err: err}
			}
			result["base_found"] = found
			result["candidates"] = candidates
		}
		if !snapshot.FetchedAt.IsZero() {
			result["fetched_at"] = snapshot.FetchedAt
		}
		return readResult(result, nil)
	}
	if path == "/catalog/refresh" && req.Method == http.MethodPost {
		if err := decode(w, req, &struct{}{}); err != nil {
			return response{err: err}
		}
		if err := s.store.DeliverAdmin(ctx, auth, func(database.AdminAccount) error { return nil }); err != nil {
			return response{err: err}
		}
		state, err := s.runtime.RefreshCatalog(ctx)
		if err == nil {
			logging.FromContext(ctx).Info("management.catalog.refreshed",
				"account_id", auth.AccountID,
				"method", req.Method,
				"path", req.URL.Path,
				"apply_state", string(state),
			)
		} else if errors.Is(err, database.ErrCommitOutcomeUnknown) {
			logging.FromContext(ctx).Warn("management.config.commit_unknown",
				"account_id", auth.AccountID,
				"method", req.Method,
				"path", req.URL.Path,
			)
		}
		return writeResult(http.StatusOK, map[string]any{"result": saved(state)}, err)
	}
	return response{err: errUnknownRoute}
}

func (s *Server) refreshCredentialModels(w http.ResponseWriter, req *http.Request, id int64) response {
	var input struct {
		Native database.NativeInterface `json:"native_interface"`
		Adopt  bool                     `json:"adopt_catalog"`
	}
	if err := decode(w, req, &input); err != nil {
		return response{err: err}
	}
	ctx := req.Context()
	models, state, err := s.runtime.FetchUpstreamCatalog(ctx, id, input.Native, input.Adopt)
	meta := auditMetaFromContext(ctx)
	if err == nil {
		logging.FromContext(ctx).Info("management.catalog.refreshed",
			"account_id", meta.accountID,
			"credential_id", id,
			"native_interface", string(input.Native),
			"adopt_catalog", input.Adopt,
			"apply_state", string(state),
		)
	} else if errors.Is(err, database.ErrCommitOutcomeUnknown) {
		logging.FromContext(ctx).Warn("management.config.commit_unknown",
			"account_id", meta.accountID,
			"method", meta.method,
			"path", meta.path,
		)
	}
	if state == gateway.NotApplicable {
		return readResult(map[string]any{"models": models}, err)
	}
	return readResult(map[string]any{"models": models, "result": saved(state)}, err)
}

func (s *Server) previewUpstreamModels(w http.ResponseWriter, req *http.Request, auth database.AdminAuthorization) response {
	var input database.UpstreamCatalogPreview
	if err := decode(w, req, &input); err != nil {
		return response{err: err}
	}
	ctx := req.Context()
	if err := s.store.DeliverAdmin(ctx, auth, func(database.AdminAccount) error { return nil }); err != nil {
		return response{err: err}
	}
	models, err := s.runtime.PreviewUpstreamModels(ctx, input)
	return readResult(map[string]any{"models": models}, err)
}

func (s *Server) previewUpstreamFilter(w http.ResponseWriter, req *http.Request) response {
	var input struct {
		Native        database.NativeInterface `json:"native_interface"`
		Access        database.ModelAccess     `json:"model_access"`
		CredentialID  string                   `json:"credential_id"`
		SnapshotID    string                   `json:"snapshot_id"`
		Models        []string                 `json:"models"`
		IncludeModels bool                     `json:"include_models"`
	}
	if err := decode(w, req, &input); err != nil {
		return response{err: err}
	}
	if (input.CredentialID == "" && input.SnapshotID != "") || (input.CredentialID != "" && input.Models != nil) {
		return response{err: errInvalidInput}
	}
	snapshot := input.Models
	if input.CredentialID != "" {
		id, err := parseID(input.CredentialID)
		if err != nil {
			return response{err: err}
		}
		stored, err := s.store.ReadUpstreamCatalogModels(req.Context(), id, input.Native)
		if err != nil {
			return response{err: err}
		}
		if input.SnapshotID != "" && input.SnapshotID != stored.SnapshotID {
			return response{err: database.ErrCatalogChanged}
		}
		if stored.State == "available" {
			snapshot = stored.Models
		}
	}
	result, err := database.PreviewCatalogFilter(input.Native, input.Access, snapshot, input.IncludeModels)
	return readResult(result, err)
}

func (s *Server) credentialCatalogModels(req *http.Request, id int64) response {
	native := database.NativeInterface(req.URL.Query().Get("native_interface"))
	models, err := s.store.ReadUpstreamCatalogModels(req.Context(), id, native)
	if err != nil {
		return response{err: err}
	}
	value := struct {
		database.UpstreamCatalogModels
		Refresh gateway.CatalogStatus `json:"refresh"`
	}{models, s.runtime.CredentialCatalogStatus(id, native)}
	return readResult(value, nil)
}
