package management

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/logging"
)

func (s *Server) serveObservations(w http.ResponseWriter, req *http.Request, path []string) response {
	if req.Method == http.MethodGet {
		query := req.URL.Query()
		filter := database.ObservationQuery{Limit: 100}
		var err error
		if value := query.Get("since"); value != "" {
			filter.Since, err = time.Parse(time.RFC3339Nano, value)
			if err != nil {
				return response{err: errInvalidInput}
			}
		}
		if value := query.Get("until"); value != "" {
			filter.Until, err = time.Parse(time.RFC3339Nano, value)
			if err != nil {
				return response{err: errInvalidInput}
			}
		}
		if value := query.Get("caller_id"); value != "" {
			filter.CallerID, err = parseID(value)
			if err != nil {
				return response{err: err}
			}
		}
		if value := query.Get("limit"); value != "" {
			filter.Limit, err = strconv.Atoi(value)
			if err != nil {
				return response{err: errInvalidInput}
			}
		}
		ctx := req.Context()
		if len(path) == 1 {
			filter.Model = query.Get("model")
			filter.ReasoningEffort = query.Get("reasoning_effort")
			filter.Outcome = query.Get("outcome")
			filter.Cursor = query.Get("cursor")
			rows, nextCursor, err := s.store.ObservationsPage(ctx, filter)
			payload := map[string]any{"items": rows, "coverage": s.observationCoverage(ctx, filter, false)}
			if nextCursor != "" {
				payload["next_cursor"] = nextCursor
			}
			return observationRead(payload, err)
		}
		if len(path) == 2 && path[1] == "stats" {
			view := query.Get("view")
			if view != "delivery" && view != "all" {
				return response{err: errInvalidInput}
			}
			filter.Model = query.Get("model")
			filter.ReasoningEffort = query.Get("reasoning_effort")
			filter.Outcome = query.Get("outcome")
			stats, err := s.store.RequestObservationStats(ctx, filter, view)
			return observationRead(map[string]any{"stats": stats, "coverage": s.observationCoverage(ctx, filter, len(path) > 1 && path[1] == "attempts")}, err)
		}
		if path[1] == "attempts" && (len(path) == 2 || (len(path) == 3 && path[2] == "stats")) {
			attemptFilter := database.AttemptQuery{
				ObservationQuery: filter,
				WireModel:        query.Get("wire_model"),
				ReasoningEffort:  query.Get("reasoning_effort"),
				Outcome:          query.Get("outcome"),
			}
			if value := query.Get("upstream_id"); value != "" {
				attemptFilter.UpstreamID, err = parseID(value)
				if err != nil {
					return response{err: err}
				}
			}
			if value := query.Get("credential_id"); value != "" {
				attemptFilter.CredentialID, err = parseID(value)
				if err != nil {
					return response{err: err}
				}
			}
			if len(path) == 3 {
				groupBy := query.Get("group_by")
				switch groupBy {
				case "", "upstream", "credential", "wire_model", "caller", "reasoning_effort":
					attemptFilter.GroupBy = groupBy
				default:
					return response{err: errInvalidInput}
				}
				stats, breakdown, err := s.store.QueryAttemptStats(ctx, attemptFilter)
				payload := map[string]any{
					"stats":    stats,
					"coverage": s.observationCoverage(ctx, filter, true),
				}
				if breakdown != nil {
					payload["breakdown"] = breakdown
				}
				return observationRead(payload, err)
			}
			attemptFilter.Cursor = query.Get("cursor")
			items, nextCursor, err := s.store.QueryAttemptsPage(ctx, attemptFilter)
			payload := map[string]any{"items": items, "coverage": s.observationCoverage(ctx, filter, true)}
			if nextCursor != "" {
				payload["next_cursor"] = nextCursor
			}
			return observationRead(payload, err)
		}
		if len(path) == 3 && path[2] == "diagnostics" {
			text := query.Get("text")
			if text != "" && text != "true" && text != "false" {
				return response{err: errInvalidInput}
			}
			items, err := s.store.ObservationDiagnostics(ctx, path[1], text == "true")
			if errors.Is(err, database.ErrObservationNotFound) {
				return response{err: errUnknownRoute}
			}
			return observationRead(map[string]any{"items": items, "coverage": s.observationCoverage(ctx, filter, len(path) > 1 && path[1] == "attempts")}, err)
		}
	}
	if len(path) == 2 && path[1] == "clear" && req.Method == http.MethodPost {
		var input struct {
			Scope string    `json:"scope"`
			Until time.Time `json:"until"`
		}
		if err := decode(w, req, &input); err != nil {
			return response{err: err}
		}
		ctx := req.Context()
		physical, err := s.store.ClearObservations(ctx, input.Scope, input.Until)
		if errors.Is(err, database.ErrInvalidObservationRange) {
			return response{err: errInvalidInput}
		}
		if err == nil {
			meta := auditMetaFromContext(ctx)
			level := slog.LevelInfo
			if !physical {
				level = slog.LevelWarn
			}
			logging.FromContext(ctx).Log(ctx, level, "management.observations.cleared",
				"account_id", meta.accountID,
				"scope", input.Scope,
				"until", input.Until.UTC().Format(time.RFC3339Nano),
				"logical_complete", true,
				"physical_complete", physical,
			)
		}
		return writeResult(http.StatusOK, map[string]any{"logical_complete": err == nil, "physical_complete": physical,
			"result": saved("not_applicable")}, err)
	}
	return response{err: errUnknownRoute}
}

func observationRead(value any, err error) response {
	if errors.Is(err, database.ErrInvalidObservationRange) {
		return response{err: errInvalidInput}
	}
	return readResult(value, err)
}

func (s *Server) observationCoverage(ctx context.Context, filter database.ObservationQuery, attempts bool) any {
	retainedAfter, err := s.store.ObservationRetainedAfter(ctx, time.Now())
	if err != nil {
		logging.FromContext(ctx).Warn("management.observations.coverage_unverified",
			"err", logging.SanitizeError(err),
		)
		return "unverified"
	}
	gaps := s.runtime.ObservationCoverage(filter.Since, filter.Until, retainedAfter, attempts)
	if len(gaps) == 0 {
		return "unverified"
	}
	return map[string]any{"state": "unverified", "known_gaps": gaps, "scope": "global"}
}
