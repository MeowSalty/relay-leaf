package management

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
	"relay-leaf/backend/internal/logging"
	"relay-leaf/backend/internal/observation"
)

// ObservationsListInput defines query parameters for GET /observations.
type ObservationsListInput struct {
	Since            string `query:"since" doc:"Lower bound timestamp (RFC3339Nano)"`
	Until            string `query:"until" doc:"Upper bound timestamp (RFC3339Nano)"`
	CallerID         string `query:"caller_id" doc:"Filter by gateway key caller ID"`
	RequestProfileID string `query:"request_profile_id" doc:"Filter by request profile ID"`
	Operation        string `query:"operation" doc:"Filter by logical operation"`
	Model            string `query:"model" doc:"Filter by requested model"`
	ReasoningEffort  string `query:"reasoning_effort" doc:"Filter by reasoning effort"`
	Outcome          string `query:"outcome" doc:"Filter by request outcome (ok, failed, canceled)"`
	Limit            string `query:"limit" doc:"Maximum items per page (1..200, default 100)"`
	Cursor           string `query:"cursor" doc:"Pagination cursor from previous response"`
}

// ObservationsListBody is the response body for GET /observations.
type ObservationsListBody struct {
	Items      []RawObservationItem `json:"items"`
	Coverage   ObservationCoverage  `json:"coverage"`
	NextCursor string               `json:"next_cursor,omitempty"`
}

// ObservationsListResponse wraps ObservationsListBody.
type ObservationsListResponse struct {
	Body ObservationsListBody
}

// ObservationStatsInput defines query parameters for GET /observations/stats.
type ObservationStatsInput struct {
	View             string `query:"view" required:"true" enum:"delivery,all" doc:"Aggregation view (delivery or all)"`
	Since            string `query:"since" doc:"Lower bound timestamp (RFC3339Nano)"`
	Until            string `query:"until" doc:"Upper bound timestamp (RFC3339Nano)"`
	CallerID         string `query:"caller_id" doc:"Filter by gateway key caller ID"`
	RequestProfileID string `query:"request_profile_id" doc:"Filter by request profile ID"`
	Operation        string `query:"operation" doc:"Filter by logical operation"`
	Model            string `query:"model" doc:"Filter by requested model"`
	ReasoningEffort  string `query:"reasoning_effort" doc:"Filter by reasoning effort"`
	Outcome          string `query:"outcome" doc:"Filter by request outcome (ok, failed, canceled)"`
	Limit            string `query:"limit" doc:"Optional validated limit (1..200, default 100)"`
}

// ObservationStatsBody is the response body for GET /observations/stats.
type ObservationStatsBody struct {
	Stats    database.ObservationStats `json:"stats"`
	Coverage ObservationCoverage       `json:"coverage"`
}

// ObservationStatsResponse wraps ObservationStatsBody.
type ObservationStatsResponse struct {
	Body ObservationStatsBody
}

// AttemptsListInput defines query parameters for GET /observations/attempts.
type AttemptsListInput struct {
	Since           string `query:"since" doc:"Lower bound timestamp (RFC3339Nano)"`
	Until           string `query:"until" doc:"Upper bound timestamp (RFC3339Nano)"`
	CallerID        string `query:"caller_id" doc:"Filter by gateway key caller ID"`
	UpstreamID      string `query:"upstream_id" doc:"Filter by upstream ID"`
	CredentialID    string `query:"credential_id" doc:"Filter by credential ID"`
	WireModel       string `query:"wire_model" doc:"Filter by upstream wire model"`
	ReasoningEffort string `query:"reasoning_effort" doc:"Filter by reasoning effort"`
	Outcome         string `query:"outcome" doc:"Filter by attempt outcome"`
	Limit           string `query:"limit" doc:"Maximum items per page (1..200, default 100)"`
	Cursor          string `query:"cursor" doc:"Pagination cursor from previous response"`
}

// AttemptsListBody is the response body for GET /observations/attempts.
type AttemptsListBody struct {
	Items      []database.SavedAttempt `json:"items"`
	Coverage   ObservationCoverage     `json:"coverage"`
	NextCursor string                  `json:"next_cursor,omitempty"`
}

// AttemptsListResponse wraps AttemptsListBody.
type AttemptsListResponse struct {
	Body AttemptsListBody
}

// AttemptStatsInput defines query parameters for GET /observations/attempts/stats.
type AttemptStatsInput struct {
	Since           string `query:"since" doc:"Lower bound timestamp (RFC3339Nano)"`
	Until           string `query:"until" doc:"Upper bound timestamp (RFC3339Nano)"`
	CallerID        string `query:"caller_id" doc:"Filter by gateway key caller ID"`
	UpstreamID      string `query:"upstream_id" doc:"Filter by upstream ID"`
	CredentialID    string `query:"credential_id" doc:"Filter by credential ID"`
	WireModel       string `query:"wire_model" doc:"Filter by upstream wire model"`
	ReasoningEffort string `query:"reasoning_effort" doc:"Filter by reasoning effort"`
	Outcome         string `query:"outcome" doc:"Filter by attempt outcome"`
	GroupBy         string `query:"group_by" doc:"Optional breakdown dimension (upstream, credential, wire_model, caller, reasoning_effort)"`
}

// AttemptStatsBody is the response body for GET /observations/attempts/stats.
type AttemptStatsBody struct {
	Stats     database.ObservationStats  `json:"stats"`
	Coverage  ObservationCoverage        `json:"coverage"`
	Breakdown *database.AttemptBreakdown `json:"breakdown,omitempty"`
}

// AttemptStatsResponse wraps AttemptStatsBody.
type AttemptStatsResponse struct {
	Body AttemptStatsBody
}

// ObservationAnalyticsInput defines query parameters for GET /observations/analytics.
type ObservationAnalyticsInput struct {
	Since            string `query:"since" doc:"Lower bound timestamp (RFC3339Nano)"`
	Until            string `query:"until" doc:"Upper bound timestamp (RFC3339Nano)"`
	SeriesStep       string `query:"series_step" doc:"Series bucket step (auto, 5m, 1h, day)"`
	TZOffsetMin      string `query:"tz_offset_min" doc:"Timezone offset in minutes (-720..840)"`
	CallerID         string `query:"caller_id" doc:"Filter by gateway key caller ID"`
	RequestProfileID string `query:"request_profile_id" doc:"Filter by request profile ID"`
	UpstreamID       string `query:"upstream_id" doc:"Filter by upstream ID"`
	CredentialID     string `query:"credential_id" doc:"Filter by credential ID"`
	Model            string `query:"model" doc:"Filter by requested model"`
	Operation        string `query:"operation" doc:"Filter by logical operation"`
	ReasoningEffort  string `query:"reasoning_effort" doc:"Filter by reasoning effort"`
	WireModel        string `query:"wire_model" doc:"Filter by upstream wire model"`
	BreakdownBy      string `query:"breakdown_by" doc:"Breakdown dimension (caller, model, upstream, credential, wire_model, request_profile, operation, reasoning_effort)"`
	TopN             string `query:"top_n" doc:"Maximum breakdown items (1..50)"`
}

// ObservationAnalyticsBody is the response body for GET /observations/analytics.
type ObservationAnalyticsBody struct {
	database.ObservationAnalyticsResult
	Coverage ObservationCoverage `json:"coverage"`
}

// ObservationAnalyticsResponse wraps ObservationAnalyticsBody.
type ObservationAnalyticsResponse struct {
	Body ObservationAnalyticsBody
}

// ObservationDiagnosticsInput defines path and query parameters for GET /observations/{id}/diagnostics.
type ObservationDiagnosticsInput struct {
	ID   string `path:"id" doc:"Observation request ID"`
	Text string `query:"text" doc:"Include retained diagnostic text (true or false)"`
}

// ObservationDiagnosticsBody is the response body for GET /observations/{id}/diagnostics.
type ObservationDiagnosticsBody struct {
	Items    []observation.Diagnostic `json:"items"`
	Coverage ObservationCoverage      `json:"coverage"`
}

// ObservationDiagnosticsResponse wraps ObservationDiagnosticsBody.
type ObservationDiagnosticsResponse struct {
	Body ObservationDiagnosticsBody
}

// ClearObservationsRequest is the request body for POST /observations/clear.
type ClearObservationsRequest struct {
	Scope          string    `json:"scope" enum:"main,text,rollup"`
	Until          time.Time `json:"until"`
	IncludeRollups bool      `json:"include_rollups,omitempty"`
}

// ClearObservationsInput wraps ClearObservationsRequest.
type ClearObservationsInput struct {
	Body ClearObservationsRequest
}

// ClearObservationsBody is the response body for POST /observations/clear.
type ClearObservationsBody struct {
	LogicalComplete  bool            `json:"logical_complete"`
	PhysicalComplete bool            `json:"physical_complete"`
	Result           OperationResult `json:"result"`
}

// ClearObservationsResponse wraps ClearObservationsBody.
type ClearObservationsResponse struct {
	Body ClearObservationsBody
}

func (s *Server) registerObservationRoutes() {
	registerOp(s, huma.Operation{
		OperationID: "listObservations",
		Method:      http.MethodGet,
		Path:        "/observations",
		Summary:     "List persisted request observations",
		Tags:        []string{"Observations"},
	}, routeOption{access: accessTokenRead, protected: true}, s.listObservations)

	registerOp(s, huma.Operation{
		OperationID: "getObservationStats",
		Method:      http.MethodGet,
		Path:        "/observations/stats",
		Summary:     "Aggregate persisted request observation statistics",
		Tags:        []string{"Observations"},
	}, routeOption{access: accessTokenRead, protected: true}, s.getObservationStats)

	registerOp(s, huma.Operation{
		OperationID: "listObservationAttempts",
		Method:      http.MethodGet,
		Path:        "/observations/attempts",
		Summary:     "List persisted upstream attempt observations",
		Tags:        []string{"Observations"},
	}, routeOption{access: accessTokenRead, protected: true}, s.listObservationAttempts)

	registerOp(s, huma.Operation{
		OperationID: "getObservationAttemptStats",
		Method:      http.MethodGet,
		Path:        "/observations/attempts/stats",
		Summary:     "Aggregate persisted attempt observation statistics",
		Tags:        []string{"Observations"},
	}, routeOption{access: accessTokenRead, protected: true}, s.getObservationAttemptStats)

	registerOp(s, huma.Operation{
		OperationID: "getObservationAnalytics",
		Method:      http.MethodGet,
		Path:        "/observations/analytics",
		Summary:     "Query rollup-backed observation analytics",
		Tags:        []string{"Observations"},
	}, routeOption{access: accessTokenRead, protected: true}, s.getObservationAnalytics)

	registerOp(s, huma.Operation{
		OperationID: "getObservationDiagnostics",
		Method:      http.MethodGet,
		Path:        "/observations/{id}/diagnostics",
		Summary:     "Inspect diagnostics for a persisted observation",
		Tags:        []string{"Observations"},
	}, routeOption{access: accessTokenRead, protected: true}, s.getObservationDiagnostics)

	registerOp(s, huma.Operation{
		OperationID: "clearObservations",
		Method:      http.MethodPost,
		Path:        "/observations/clear",
		Summary:     "Advance observation retention cutoff and reclaim stored data",
		Tags:        []string{"Observations"},
	}, routeOption{access: accessSessionOnly}, s.clearObservations)
}

func (s *Server) listObservations(ctx context.Context, input *ObservationsListInput) (*ObservationsListResponse, error) {
	since, err := parseOptionalRFC3339(input.Since)
	if err != nil {
		return nil, err
	}
	until, err := parseOptionalRFC3339(input.Until)
	if err != nil {
		return nil, err
	}
	callerID, err := parseOptionalID(input.CallerID)
	if err != nil {
		return nil, err
	}
	profileID, err := parseOptionalID(input.RequestProfileID)
	if err != nil {
		return nil, err
	}
	limit, err := parseOptionalIntRange(input.Limit, 100, 1, 200)
	if err != nil {
		return nil, err
	}
	filter := database.ObservationQuery{
		Since:            since,
		Until:            until,
		CallerID:         callerID,
		RequestProfileID: profileID,
		Operation:        input.Operation,
		Model:            input.Model,
		ReasoningEffort:  input.ReasoningEffort,
		Outcome:          input.Outcome,
		Limit:            limit,
		Cursor:           input.Cursor,
	}
	rows, nextCursor, err := s.store.ObservationsPage(ctx, filter)
	if err != nil {
		return nil, mapObservationError(err)
	}
	items := make([]RawObservationItem, len(rows))
	for i, row := range rows {
		items[i] = RawObservationItem(row)
	}
	return &ObservationsListResponse{Body: ObservationsListBody{
		Items:      items,
		Coverage:   s.observationCoverage(ctx, filter.Since, filter.Until, false),
		NextCursor: nextCursor,
	}}, nil
}

func (s *Server) getObservationStats(ctx context.Context, input *ObservationStatsInput) (*ObservationStatsResponse, error) {
	if input.View != "delivery" && input.View != "all" {
		return nil, errInvalidInput
	}
	since, err := parseOptionalRFC3339(input.Since)
	if err != nil {
		return nil, err
	}
	until, err := parseOptionalRFC3339(input.Until)
	if err != nil {
		return nil, err
	}
	callerID, err := parseOptionalID(input.CallerID)
	if err != nil {
		return nil, err
	}
	profileID, err := parseOptionalID(input.RequestProfileID)
	if err != nil {
		return nil, err
	}
	limit, err := parseOptionalIntRange(input.Limit, 100, 1, 200)
	if err != nil {
		return nil, err
	}
	filter := database.ObservationQuery{
		Since:            since,
		Until:            until,
		CallerID:         callerID,
		RequestProfileID: profileID,
		Operation:        input.Operation,
		Model:            input.Model,
		ReasoningEffort:  input.ReasoningEffort,
		Outcome:          input.Outcome,
		Limit:            limit,
	}
	stats, err := s.store.RequestObservationStats(ctx, filter, input.View)
	if err != nil {
		return nil, mapObservationError(err)
	}
	return &ObservationStatsResponse{Body: ObservationStatsBody{
		Stats:    stats,
		Coverage: s.observationCoverage(ctx, filter.Since, filter.Until, false),
	}}, nil
}

func (s *Server) listObservationAttempts(ctx context.Context, input *AttemptsListInput) (*AttemptsListResponse, error) {
	since, err := parseOptionalRFC3339(input.Since)
	if err != nil {
		return nil, err
	}
	until, err := parseOptionalRFC3339(input.Until)
	if err != nil {
		return nil, err
	}
	callerID, err := parseOptionalID(input.CallerID)
	if err != nil {
		return nil, err
	}
	upstreamID, err := parseOptionalID(input.UpstreamID)
	if err != nil {
		return nil, err
	}
	credentialID, err := parseOptionalID(input.CredentialID)
	if err != nil {
		return nil, err
	}
	limit, err := parseOptionalIntRange(input.Limit, 100, 1, 200)
	if err != nil {
		return nil, err
	}
	attemptFilter := database.AttemptQuery{
		ObservationQuery: database.ObservationQuery{
			Since:    since,
			Until:    until,
			CallerID: callerID,
			Limit:    limit,
			Cursor:   input.Cursor,
		},
		UpstreamID:      upstreamID,
		CredentialID:    credentialID,
		WireModel:       input.WireModel,
		ReasoningEffort: input.ReasoningEffort,
		Outcome:         input.Outcome,
	}
	items, nextCursor, err := s.store.QueryAttemptsPage(ctx, attemptFilter)
	if err != nil {
		return nil, mapObservationError(err)
	}
	if items == nil {
		items = []database.SavedAttempt{}
	}
	return &AttemptsListResponse{Body: AttemptsListBody{
		Items:      items,
		Coverage:   s.observationCoverage(ctx, since, until, true),
		NextCursor: nextCursor,
	}}, nil
}

func (s *Server) getObservationAttemptStats(ctx context.Context, input *AttemptStatsInput) (*AttemptStatsResponse, error) {
	since, err := parseOptionalRFC3339(input.Since)
	if err != nil {
		return nil, err
	}
	until, err := parseOptionalRFC3339(input.Until)
	if err != nil {
		return nil, err
	}
	callerID, err := parseOptionalID(input.CallerID)
	if err != nil {
		return nil, err
	}
	upstreamID, err := parseOptionalID(input.UpstreamID)
	if err != nil {
		return nil, err
	}
	credentialID, err := parseOptionalID(input.CredentialID)
	if err != nil {
		return nil, err
	}
	switch input.GroupBy {
	case "", "upstream", "credential", "wire_model", "caller", "reasoning_effort":
	default:
		return nil, errInvalidInput
	}
	attemptFilter := database.AttemptQuery{
		ObservationQuery: database.ObservationQuery{
			Since:    since,
			Until:    until,
			CallerID: callerID,
			Limit:    100,
		},
		UpstreamID:      upstreamID,
		CredentialID:    credentialID,
		WireModel:       input.WireModel,
		ReasoningEffort: input.ReasoningEffort,
		Outcome:         input.Outcome,
		GroupBy:         input.GroupBy,
	}
	stats, breakdown, err := s.store.QueryAttemptStats(ctx, attemptFilter)
	if err != nil {
		return nil, mapObservationError(err)
	}
	return &AttemptStatsResponse{Body: AttemptStatsBody{
		Stats:     stats,
		Coverage:  s.observationCoverage(ctx, since, until, true),
		Breakdown: breakdown,
	}}, nil
}

func (s *Server) getObservationAnalytics(ctx context.Context, input *ObservationAnalyticsInput) (*ObservationAnalyticsResponse, error) {
	since, err := parseOptionalRFC3339(input.Since)
	if err != nil {
		return nil, err
	}
	until, err := parseOptionalRFC3339(input.Until)
	if err != nil {
		return nil, err
	}
	tzOffsetMin, err := parseOptionalInt(input.TZOffsetMin)
	if err != nil {
		return nil, err
	}
	callerID, err := parseOptionalID(input.CallerID)
	if err != nil {
		return nil, err
	}
	profileID, err := parseOptionalID(input.RequestProfileID)
	if err != nil {
		return nil, err
	}
	upstreamID, err := parseOptionalID(input.UpstreamID)
	if err != nil {
		return nil, err
	}
	credentialID, err := parseOptionalID(input.CredentialID)
	if err != nil {
		return nil, err
	}
	topN, err := parseOptionalIntRange(input.TopN, 0, 1, 50)
	if err != nil {
		return nil, err
	}
	analyticsFilter := database.ObservationAnalyticsQuery{
		Since:            since,
		Until:            until,
		SeriesStep:       input.SeriesStep,
		TZOffsetMin:      tzOffsetMin,
		CallerID:         callerID,
		RequestProfileID: profileID,
		UpstreamID:       upstreamID,
		CredentialID:     credentialID,
		Model:            input.Model,
		Operation:        input.Operation,
		ReasoningEffort:  input.ReasoningEffort,
		WireModel:        input.WireModel,
		BreakdownBy:      input.BreakdownBy,
		TopN:             topN,
	}
	result, err := s.store.QueryObservationAnalytics(ctx, analyticsFilter)
	if err != nil {
		return nil, mapObservationError(err)
	}
	retainedAfter := result.Retention.Rollup1hRetainedAfter
	if result.Resolution == "5m" {
		retainedAfter = result.Retention.Rollup5mRetainedAfter
	}
	var gaps []gateway.ObservationGap
	if s.runtime != nil {
		gaps = s.runtime.ObservationCoverage(since, until, retainedAfter, false)
	}
	return &ObservationAnalyticsResponse{Body: ObservationAnalyticsBody{
		ObservationAnalyticsResult: result,
		Coverage:                   makeCoverage(gaps),
	}}, nil
}

func (s *Server) getObservationDiagnostics(ctx context.Context, input *ObservationDiagnosticsInput) (*ObservationDiagnosticsResponse, error) {
	includeText, err := parseOptionalStrictBool(input.Text)
	if err != nil {
		return nil, err
	}
	items, err := s.store.ObservationDiagnostics(ctx, input.ID, includeText)
	if err != nil {
		if errors.Is(err, database.ErrObservationNotFound) {
			return nil, errNotFound
		}
		return nil, mapObservationError(err)
	}
	if items == nil {
		items = []observation.Diagnostic{}
	}
	return &ObservationDiagnosticsResponse{Body: ObservationDiagnosticsBody{
		Items:    items,
		Coverage: s.observationCoverage(ctx, time.Time{}, time.Time{}, false),
	}}, nil
}

func (s *Server) clearObservations(ctx context.Context, input *ClearObservationsInput) (*ClearObservationsResponse, error) {
	physical, err := s.store.ClearObservationsWithOptions(ctx, database.ClearObservationsOptions{
		Scope:          input.Body.Scope,
		Until:          input.Body.Until,
		IncludeRollups: input.Body.IncludeRollups,
	})
	if err != nil {
		return nil, mapObservationError(err)
	}
	meta := auditMetaFromContext(ctx)
	level := slog.LevelInfo
	if !physical {
		level = slog.LevelWarn
	}
	logging.FromContext(ctx).Log(ctx, level, "management.observations.cleared",
		"account_id", meta.accountID,
		"scope", input.Body.Scope,
		"include_rollups", input.Body.IncludeRollups,
		"until", input.Body.Until.UTC().Format(time.RFC3339Nano),
		"logical_complete", true,
		"physical_complete", physical,
	)
	return &ClearObservationsResponse{Body: ClearObservationsBody{
		LogicalComplete:  true,
		PhysicalComplete: physical,
		Result:           saved(gateway.NotApplicable),
	}}, nil
}

func mapObservationError(err error) error {
	if errors.Is(err, database.ErrInvalidObservationRange) {
		return errInvalidInput
	}
	return err
}

func (s *Server) observationCoverage(ctx context.Context, since, until time.Time, attempts bool) ObservationCoverage {
	retainedAfter, err := s.store.ObservationRetainedAfter(ctx, time.Now())
	if err != nil {
		logging.FromContext(ctx).Warn("management.observations.coverage_unverified",
			"err", logging.SanitizeError(err),
		)
		return makeCoverage(nil)
	}
	var gaps []gateway.ObservationGap
	if s.runtime != nil {
		gaps = s.runtime.ObservationCoverage(since, until, retainedAfter, attempts)
	}
	return makeCoverage(gaps)
}
