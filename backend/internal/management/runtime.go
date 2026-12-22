package management

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
	"relay-leaf/backend/internal/logging"
	"relay-leaf/backend/internal/observation"
)

// PublicationListBody is the response body for GET /publication.
type PublicationListBody struct {
	Items []gateway.Publication `json:"items"`
}

// PublicationListResponse wraps PublicationListBody.
type PublicationListResponse struct {
	Body PublicationListBody
}

// RuntimeHealthInput defines query parameters for GET /runtime/health.
type RuntimeHealthInput struct {
	UpstreamID     string `query:"upstream_id" doc:"Filter health detail by upstream ID"`
	CredentialID   string `query:"credential_id" doc:"Filter health detail by credential ID"`
	IncludeBuckets string `query:"include_buckets" doc:"Include 5m time buckets (1, true, 0, false)"`
}

// RuntimeHealthResponse wraps gateway.RuntimeHealth.
type RuntimeHealthResponse struct {
	Body gateway.RuntimeHealth
}

// RuntimeInFlightInput defines query parameters for GET /runtime/in-flight.
type RuntimeInFlightInput struct {
	CallerID     string `query:"caller_id" doc:"Filter in-flight requests by caller ID"`
	UpstreamID   string `query:"upstream_id" doc:"Filter in-flight requests by upstream ID"`
	CredentialID string `query:"credential_id" doc:"Filter in-flight requests by credential ID"`
	WireModel    string `query:"wire_model" doc:"Filter in-flight requests by upstream wire model"`
	Limit        string `query:"limit" doc:"Maximum in-flight items to return (1..200, default 200)"`
}

// RuntimeInFlightResponse wraps gateway.InFlightSnapshot.
type RuntimeInFlightResponse struct {
	Body gateway.InFlightSnapshot
}

// RuntimeInFlightDiagnosticsInput defines path and query parameters for GET /runtime/in-flight/{id}/diagnostics.
type RuntimeInFlightDiagnosticsInput struct {
	ID   string `path:"id" doc:"In-flight request ID"`
	Text string `query:"text" doc:"Include redacted diagnostic text (true or false)"`
}

// InFlightDiagnosticsBody is the response body for GET /runtime/in-flight/{id}/diagnostics.
type InFlightDiagnosticsBody struct {
	Items []observation.Diagnostic `json:"items"`
}

// InFlightDiagnosticsResponse wraps InFlightDiagnosticsBody.
type InFlightDiagnosticsResponse struct {
	Body InFlightDiagnosticsBody
}

// ClearCooldownsInput wraps ClearCooldownBody.
type ClearCooldownsInput struct {
	Body ClearCooldownBody
}

// ClearCooldownsResponseBody is the response body for POST /runtime/cooldowns/clear.
type ClearCooldownsResponseBody struct {
	Cleared int `json:"cleared"`
}

// ClearCooldownsResponse wraps ClearCooldownsResponseBody.
type ClearCooldownsResponse struct {
	Body ClearCooldownsResponseBody
}

func (s *Server) registerRuntimeRoutes() {
	registerOp(s, huma.Operation{
		OperationID: "listPublications",
		Method:      http.MethodGet,
		Path:        "/publication",
		Summary:     "List active runtime publication state per request profile",
		Tags:        []string{"Runtime"},
	}, routeOption{access: accessTokenRead, protected: true}, s.listPublications)

	registerOp(s, huma.Operation{
		OperationID: "getRuntimeHealth",
		Method:      http.MethodGet,
		Path:        "/runtime/health",
		Summary:     "Inspect current-process runtime health and active cooldowns",
		Tags:        []string{"Runtime"},
	}, routeOption{access: accessTokenRead, protected: true}, s.getRuntimeHealth)

	registerOp(s, huma.Operation{
		OperationID: "listRuntimeInFlight",
		Method:      http.MethodGet,
		Path:        "/runtime/in-flight",
		Summary:     "Inspect currently in-flight gateway requests",
		Tags:        []string{"Runtime"},
	}, routeOption{access: accessTokenRead, protected: true}, s.listRuntimeInFlight)

	registerOp(s, huma.Operation{
		OperationID: "getRuntimeInFlightDiagnostics",
		Method:      http.MethodGet,
		Path:        "/runtime/in-flight/{id}/diagnostics",
		Summary:     "Inspect diagnostics for an in-flight gateway request",
		Tags:        []string{"Runtime"},
	}, routeOption{access: accessTokenRead, protected: true}, s.getRuntimeInFlightDiagnostics)

	registerOp(s, huma.Operation{
		OperationID: "clearRuntimeCooldowns",
		Method:      http.MethodPost,
		Path:        "/runtime/cooldowns/clear",
		Summary:     "Clear active runtime cooldowns or suspensions",
		Tags:        []string{"Runtime"},
	}, routeOption{access: accessTokenConfigWrite}, s.clearRuntimeCooldowns)
}

func (s *Server) listPublications(_ context.Context, _ *struct{}) (*PublicationListResponse, error) {
	items := s.runtime.Publication()
	if items == nil {
		items = []gateway.Publication{}
	}
	return &PublicationListResponse{Body: PublicationListBody{Items: items}}, nil
}

func (s *Server) getRuntimeHealth(_ context.Context, input *RuntimeHealthInput) (*RuntimeHealthResponse, error) {
	upstreamID, err := parseOptionalID(input.UpstreamID)
	if err != nil {
		return nil, errInvalidInput
	}
	credentialID, err := parseOptionalID(input.CredentialID)
	if err != nil {
		return nil, errInvalidInput
	}
	includeBuckets, err := parseOptionalFlexBool(input.IncludeBuckets)
	if err != nil {
		return nil, errInvalidInput
	}
	q := gateway.HealthQuery{
		UpstreamID:     upstreamID,
		CredentialID:   credentialID,
		IncludeBuckets: includeBuckets,
	}
	health := s.runtime.HealthWithQuery(time.Now().UTC(), q)
	if health.Upstreams == nil {
		health.Upstreams = []gateway.UpstreamHealth{}
	}
	if health.Credentials == nil {
		health.Credentials = []gateway.CredentialHealth{}
	}
	if health.Cooldowns == nil {
		health.Cooldowns = []gateway.ActiveCooldown{}
	}
	return &RuntimeHealthResponse{Body: health}, nil
}

func (s *Server) listRuntimeInFlight(_ context.Context, input *RuntimeInFlightInput) (*RuntimeInFlightResponse, error) {
	callerID, err := parseOptionalID(input.CallerID)
	if err != nil {
		return nil, errInvalidInput
	}
	upstreamID, err := parseOptionalID(input.UpstreamID)
	if err != nil {
		return nil, errInvalidInput
	}
	credentialID, err := parseOptionalID(input.CredentialID)
	if err != nil {
		return nil, errInvalidInput
	}
	limit, err := parseOptionalIntRange(input.Limit, 200, 1, 200)
	if err != nil {
		return nil, errInvalidInput
	}
	filter := gateway.InFlightQuery{
		CallerID:     callerID,
		UpstreamID:   upstreamID,
		CredentialID: credentialID,
		WireModel:    input.WireModel,
		Limit:        limit,
	}
	snap := s.runtime.InFlight(time.Now().UTC(), filter)
	if snap.Items == nil {
		snap.Items = []gateway.InFlightRequest{}
	}
	return &RuntimeInFlightResponse{Body: snap}, nil
}

func (s *Server) getRuntimeInFlightDiagnostics(_ context.Context, input *RuntimeInFlightDiagnosticsInput) (*InFlightDiagnosticsResponse, error) {
	includeText, err := parseOptionalStrictBool(input.Text)
	if err != nil {
		return nil, errInvalidInput
	}
	items, ok := s.runtime.InFlightDiagnostics(input.ID, includeText)
	if !ok {
		return nil, errNotFound
	}
	if items == nil {
		items = []observation.Diagnostic{}
	}
	return &InFlightDiagnosticsResponse{Body: InFlightDiagnosticsBody{Items: items}}, nil
}

func (s *Server) clearRuntimeCooldowns(ctx context.Context, input *ClearCooldownsInput) (*ClearCooldownsResponse, error) {
	auth, _ := adminAuthFromContext(ctx)
	body := input.Body

	var selector gateway.CooldownClearSelector
	hasUpstream := body.UpstreamID != ""
	hasCred := body.CredentialID != ""
	hasTargetTuple := strings.TrimSpace(body.NativeInterface) != "" ||
		strings.TrimSpace(body.Version) != "" ||
		strings.TrimSpace(body.Operation) != "" ||
		strings.TrimSpace(body.WireModel) != ""
	hasFullTargetTuple := strings.TrimSpace(body.NativeInterface) != "" &&
		strings.TrimSpace(body.Version) != "" &&
		strings.TrimSpace(body.Operation) != "" &&
		strings.TrimSpace(body.WireModel) != ""

	switch {
	case body.Scope == "all" && !hasUpstream && !hasCred && !hasTargetTuple:
		selector.All = true
	case hasUpstream && !hasCred && !hasTargetTuple && (body.Scope == "" || body.Scope == gateway.CooldownScopeUpstream):
		id, err := parseID(body.UpstreamID)
		if err != nil {
			return nil, errInvalidInput
		}
		selector.UpstreamID = id
	case !hasUpstream && hasCred && !hasTargetTuple && (body.Scope == "" || body.Scope == gateway.CooldownScopeCredential):
		id, err := parseID(body.CredentialID)
		if err != nil {
			return nil, errInvalidInput
		}
		selector.CredentialID = id
	case !hasUpstream && hasCred && hasFullTargetTuple && (body.Scope == "" || body.Scope == gateway.CooldownScopeTarget):
		id, err := parseID(body.CredentialID)
		if err != nil {
			return nil, errInvalidInput
		}
		selector = gateway.CooldownClearSelector{
			CredentialID:    id,
			NativeInterface: database.NativeInterface(body.NativeInterface),
			Version:         body.Version,
			Operation:       database.NativeOperation(body.Operation),
			WireModel:       body.WireModel,
		}
	default:
		return nil, errInvalidInput
	}

	var cleared int
	if err := s.store.DeliverAdmin(ctx, auth, func(database.AdminAccount) error {
		cleared = s.runtime.ClearCooldowns(selector)
		return nil
	}); err != nil {
		return nil, err
	}
	logging.FromContext(ctx).Info("management.runtime.cooldowns_cleared",
		"account_id", auth.AccountID,
		"scope", body.Scope,
		"all", selector.All,
		"upstream_id", selector.UpstreamID,
		"credential_id", selector.CredentialID,
		"native_interface", string(selector.NativeInterface),
		"operation", string(selector.Operation),
		"wire_model", selector.WireModel,
		"cleared", cleared,
	)
	return &ClearCooldownsResponse{Body: ClearCooldownsResponseBody{Cleared: cleared}}, nil
}
