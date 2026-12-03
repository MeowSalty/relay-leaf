package management

import (
	"net/http"
	"strconv"

	"relay-leaf/backend/internal/database"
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
		if err != nil {
			return response{err: err}
		}
		result := map[string]any{"items": snapshot.Find(query.Get("q"), limit)}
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
		return readResult(result, err)
	}
	if path == "/catalog/refresh" && req.Method == http.MethodPost {
		if err := decode(w, req, &struct{}{}); err != nil {
			return response{err: err}
		}
		if err := s.store.DeliverAdmin(ctx, auth, func(database.AdminAccount) error { return nil }); err != nil {
			return response{err: err}
		}
		state, err := s.runtime.RefreshCatalog(ctx)
		return writeResult(http.StatusOK, map[string]any{"result": saved(state)}, err)
	}
	return response{err: errUnknownRoute}
}

func (s *Server) refreshCredentialModels(w http.ResponseWriter, req *http.Request, id int64) response {
	var input struct {
		Native database.NativeInterface `json:"native_interface"`
	}
	if err := decode(w, req, &input); err != nil {
		return response{err: err}
	}
	models, state, err := s.runtime.FetchUpstreamCatalog(req.Context(), id, input.Native)
	return readResult(map[string]any{"models": models, "result": saved(state)}, err)
}
