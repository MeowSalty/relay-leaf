package management

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"relay-leaf/backend/internal/catalog"
	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
	"relay-leaf/backend/internal/logging"
)

// CatalogQueryInput holds query parameters for GET /catalog.
type CatalogQueryInput struct {
	Q      string `query:"q" doc:"Optional case-insensitive substring filter on model ID or display name"`
	Limit  string `query:"limit" doc:"Maximum number of catalog entries to return (1-100, default 30)"`
	BaseID string `query:"base_id" doc:"Optional canonical base model ID to resolve candidate wire IDs"`
}

// CatalogBody is the response body for GET /catalog.
type CatalogBody struct {
	Items       []catalog.Entry              `json:"items"`
	Unavailable bool                         `json:"unavailable,omitempty"`
	BaseFound   *bool                        `json:"base_found,omitempty"`
	Candidates  *[]database.CatalogCandidate `json:"candidates,omitempty"`
	FetchedAt   *time.Time                   `json:"fetched_at,omitempty"`
}

// CatalogResponse is the Huma response for GET /catalog.
type CatalogResponse struct {
	Body CatalogBody
}

// UpstreamModelsPreviewInput is the Huma input for POST /upstream-models/preview.
type UpstreamModelsPreviewInput struct {
	Body database.UpstreamCatalogPreview
}

// UpstreamModelsPreviewBody is the response body for POST /upstream-models/preview.
type UpstreamModelsPreviewBody struct {
	Models       []string `json:"models"`
	PreviewToken string   `json:"preview_token"`
}

// UpstreamModelsPreviewResponse is the Huma response for POST /upstream-models/preview.
type UpstreamModelsPreviewResponse struct {
	Body UpstreamModelsPreviewBody
}

// UpstreamFilterPreviewRequest is the request body for POST /upstream-models/filter-preview.
type UpstreamFilterPreviewRequest struct {
	Native        database.NativeInterface `json:"native_interface"`
	Access        database.ModelAccess     `json:"model_access"`
	CredentialID  string                   `json:"credential_id,omitempty"`
	SnapshotID    string                   `json:"snapshot_id,omitempty"`
	PreviewToken  string                   `json:"preview_token,omitempty"`
	Models        []string                 `json:"models,omitempty"`
	IncludeModels bool                     `json:"include_models,omitempty"`
}

// UpstreamFilterPreviewInput is the Huma input for POST /upstream-models/filter-preview.
type UpstreamFilterPreviewInput struct {
	Body UpstreamFilterPreviewRequest
}

// UpstreamFilterPreviewResponse is the Huma response for POST /upstream-models/filter-preview.
type UpstreamFilterPreviewResponse struct {
	Body database.CatalogFilterPreview
}

// CredentialCatalogQueryInput holds path and query parameters for
// GET /credentials/{id}/catalog-models and GET /credentials/{id}/catalog-status.
type CredentialCatalogQueryInput struct {
	ID              string `path:"id"`
	NativeInterface string `query:"native_interface" required:"true" enum:"openai,anthropic,gemini" doc:"Native upstream interface (openai, anthropic, or gemini)"`
}

// CredentialCatalogModelsBody is the response body for GET /credentials/{id}/catalog-models.
type CredentialCatalogModelsBody struct {
	database.UpstreamCatalogModels
	Refresh gateway.CatalogStatus `json:"refresh"`
}

// CredentialCatalogModelsResponse is the Huma response for GET /credentials/{id}/catalog-models.
type CredentialCatalogModelsResponse struct {
	Body CredentialCatalogModelsBody
}

// CredentialCatalogStatusResponse is the Huma response for GET /credentials/{id}/catalog-status.
type CredentialCatalogStatusResponse struct {
	Body gateway.CatalogStatus
}

// RefreshCredentialModelsRequest is the request body for POST /credentials/{id}/refresh-models.
type RefreshCredentialModelsRequest struct {
	Native database.NativeInterface `json:"native_interface"`
	Adopt  bool                     `json:"adopt_catalog,omitempty"`
}

// RefreshCredentialModelsInput is the Huma input for POST /credentials/{id}/refresh-models.
type RefreshCredentialModelsInput struct {
	ID   string `path:"id"`
	Body RefreshCredentialModelsRequest
}

// RefreshCredentialModelsBody is the response body for POST /credentials/{id}/refresh-models.
type RefreshCredentialModelsBody struct {
	Models []string         `json:"models"`
	Result *OperationResult `json:"result,omitempty"`
}

// RefreshCredentialModelsResponse is the Huma response for POST /credentials/{id}/refresh-models.
type RefreshCredentialModelsResponse struct {
	Body RefreshCredentialModelsBody
}

func (s *Server) registerCatalogRoutes() {
	registerOp(s, huma.Operation{
		OperationID: "getCatalog",
		Method:      http.MethodGet,
		Path:        "/catalog",
		Summary:     "Search the local Models.dev catalog and inspect base model candidates",
		Tags:        []string{"Catalog"},
	}, routeOption{access: accessTokenRead, protected: true}, s.getCatalog)

	registerNoBodyOp(s, huma.Operation{
		OperationID: "refreshCatalog",
		Method:      http.MethodPost,
		Path:        "/catalog/refresh",
		Summary:     "Download and publish the latest Models.dev catalog",
		Tags:        []string{"Catalog"},
	}, routeOption{access: accessTokenConfigWrite}, s.refreshCatalog)

	registerOp(s, huma.Operation{
		OperationID: "previewUpstreamModels",
		Method:      http.MethodPost,
		Path:        "/upstream-models/preview",
		Summary:     "Preview models using draft parameters and optionally the saved credential material",
		Tags:        []string{"Catalog"},
	}, routeOption{access: accessTokenConfigWrite, protected: true}, s.previewUpstreamModels)

	registerOp(s, huma.Operation{
		OperationID: "previewUpstreamFilter",
		Method:      http.MethodPost,
		Path:        "/upstream-models/filter-preview",
		Summary:     "Preview effective models produced by a model access filter",
		Tags:        []string{"Catalog"},
	}, routeOption{access: accessTokenRead, protected: true}, s.previewUpstreamFilter)

	registerOp(s, huma.Operation{
		OperationID: "getCredentialCatalogModels",
		Method:      http.MethodGet,
		Path:        "/credentials/{id}/catalog-models",
		Summary:     "Read cached upstream catalog models and refresh status for a credential",
		Tags:        []string{"Catalog"},
	}, routeOption{access: accessTokenRead, protected: true}, s.getCredentialCatalogModels)

	registerOp(s, huma.Operation{
		OperationID: "getCredentialCatalogStatus",
		Method:      http.MethodGet,
		Path:        "/credentials/{id}/catalog-status",
		Summary:     "Read runtime catalog refresh status for a credential",
		Tags:        []string{"Catalog"},
	}, routeOption{access: accessTokenRead, protected: true}, s.getCredentialCatalogStatus)

	registerOp(s, huma.Operation{
		OperationID: "refreshCredentialModels",
		Method:      http.MethodPost,
		Path:        "/credentials/{id}/refresh-models",
		Summary:     "Fetch and optionally adopt upstream catalog models for a credential",
		Tags:        []string{"Catalog"},
	}, routeOption{access: accessTokenConfigWrite, protected: true}, s.refreshCredentialModels)
}

func (s *Server) getCatalog(ctx context.Context, input *CatalogQueryInput) (*CatalogResponse, error) {
	limit, err := parseOptionalIntRange(input.Limit, 30, 1, 100)
	if err != nil {
		return nil, err
	}
	snapshot, err := s.store.Catalog(ctx)
	if err != nil && !errors.Is(err, database.ErrCatalogUnavailable) {
		return nil, err
	}
	items := snapshot.Find(input.Q, limit)
	if items == nil {
		items = []catalog.Entry{}
	}
	body := CatalogBody{
		Items:       items,
		Unavailable: err != nil,
	}
	if input.BaseID != "" {
		members, found := snapshot.Members(input.BaseID)
		candidates, err := s.store.CatalogCandidates(ctx, members)
		if err != nil {
			return nil, err
		}
		if candidates == nil {
			candidates = []database.CatalogCandidate{}
		}
		body.BaseFound = &found
		body.Candidates = &candidates
	}
	if !snapshot.FetchedAt.IsZero() {
		fetchedAt := snapshot.FetchedAt
		body.FetchedAt = &fetchedAt
	}
	return &CatalogResponse{Body: body}, nil
}

func (s *Server) refreshCatalog(ctx context.Context, _ *struct{}) (*ResultResponse, error) {
	auth, _ := adminAuthFromContext(ctx)
	if err := s.store.DeliverAdmin(ctx, auth, func(database.AdminAccount) error { return nil }); err != nil {
		return nil, err
	}
	state, err := s.runtime.RefreshCatalog(ctx)
	meta := auditMetaFromContext(ctx)
	if err == nil {
		logging.FromContext(ctx).Info("management.catalog.refreshed",
			"account_id", auth.AccountID,
			"method", meta.method,
			"path", meta.path,
			"apply_state", string(state),
		)
	} else if errors.Is(err, database.ErrCommitOutcomeUnknown) {
		logging.FromContext(ctx).Warn("management.config.commit_unknown",
			"account_id", auth.AccountID,
			"method", meta.method,
			"path", meta.path,
		)
	}
	if err != nil {
		return nil, err
	}
	return &ResultResponse{Body: ResultBody{Result: saved(state)}}, nil
}

func (s *Server) previewUpstreamModels(ctx context.Context, input *UpstreamModelsPreviewInput) (*UpstreamModelsPreviewResponse, error) {
	auth, _ := adminAuthFromContext(ctx)
	if err := s.store.DeliverAdmin(ctx, auth, func(database.AdminAccount) error { return nil }); err != nil {
		return nil, err
	}
	models, token, err := s.runtime.PreviewUpstreamCatalog(ctx, input.Body)
	if err != nil {
		return nil, err
	}
	return &UpstreamModelsPreviewResponse{Body: UpstreamModelsPreviewBody{Models: models, PreviewToken: token}}, nil
}

func (s *Server) previewUpstreamFilter(ctx context.Context, input *UpstreamFilterPreviewInput) (*UpstreamFilterPreviewResponse, error) {
	body := input.Body
	if (body.CredentialID == "" && body.SnapshotID != "") || (body.CredentialID != "" && body.Models != nil) ||
		(body.PreviewToken != "" && (body.CredentialID != "" || body.Models != nil)) {
		return nil, errInvalidInput
	}
	snapshot := body.Models
	if body.PreviewToken != "" {
		var err error
		snapshot, err = s.store.CatalogPreviewModels(ctx, body.Native, body.PreviewToken)
		if err != nil {
			return nil, err
		}
	}
	if body.CredentialID != "" {
		id, err := parseID(body.CredentialID)
		if err != nil {
			return nil, err
		}
		stored, err := s.store.ReadUpstreamCatalogModels(ctx, id, body.Native)
		if err != nil {
			return nil, err
		}
		if body.SnapshotID != "" && body.SnapshotID != stored.SnapshotID {
			return nil, database.ErrCatalogChanged
		}
		if stored.State == "available" {
			snapshot = stored.Models
		}
	}
	result, err := database.PreviewCatalogFilter(body.Native, body.Access, snapshot, body.IncludeModels)
	if err != nil {
		return nil, err
	}
	return &UpstreamFilterPreviewResponse{Body: result}, nil
}

func (s *Server) getCredentialCatalogModels(ctx context.Context, input *CredentialCatalogQueryInput) (*CredentialCatalogModelsResponse, error) {
	id, err := parseID(input.ID)
	if err != nil {
		return nil, err
	}
	native := database.NativeInterface(input.NativeInterface)
	// Read progress first. A concurrent completion may then return a newer
	// snapshot, but never a stale snapshot tagged with the completed refresh.
	refresh := s.runtime.CredentialCatalogStatus(id, native)
	models, err := s.store.ReadUpstreamCatalogModels(ctx, id, native)
	if err != nil {
		return nil, err
	}
	if models.Models == nil {
		models.Models = []string{}
	}
	return &CredentialCatalogModelsResponse{Body: CredentialCatalogModelsBody{
		UpstreamCatalogModels: models,
		Refresh:               refresh,
	}}, nil
}

func (s *Server) getCredentialCatalogStatus(ctx context.Context, input *CredentialCatalogQueryInput) (*CredentialCatalogStatusResponse, error) {
	id, err := parseID(input.ID)
	if err != nil {
		return nil, err
	}
	native := database.NativeInterface(input.NativeInterface)
	if _, err := s.store.GetUpstreamCredential(ctx, id); err != nil {
		return nil, err
	}
	return &CredentialCatalogStatusResponse{Body: s.runtime.CredentialCatalogStatus(id, native)}, nil
}

func (s *Server) refreshCredentialModels(ctx context.Context, input *RefreshCredentialModelsInput) (*RefreshCredentialModelsResponse, error) {
	id, err := parseID(input.ID)
	if err != nil {
		return nil, err
	}
	models, state, err := s.runtime.FetchUpstreamCatalog(ctx, id, input.Body.Native, input.Body.Adopt)
	meta := auditMetaFromContext(ctx)
	if err == nil {
		logging.FromContext(ctx).Info("management.catalog.refreshed",
			"account_id", meta.accountID,
			"credential_id", id,
			"native_interface", string(input.Body.Native),
			"adopt_catalog", input.Body.Adopt,
			"apply_state", string(state),
		)
	} else if errors.Is(err, database.ErrCommitOutcomeUnknown) {
		logging.FromContext(ctx).Warn("management.config.commit_unknown",
			"account_id", meta.accountID,
			"method", meta.method,
			"path", meta.path,
		)
	}
	if err != nil {
		return nil, err
	}
	if models == nil {
		models = []string{}
	}
	body := RefreshCredentialModelsBody{Models: models}
	if state != gateway.NotApplicable {
		res := saved(state)
		body.Result = &res
	}
	return &RefreshCredentialModelsResponse{Body: body}, nil
}
