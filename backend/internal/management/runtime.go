package management

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
	"relay-leaf/backend/internal/logging"
	"relay-leaf/backend/internal/observation"
)

func (s *Server) runtimeHealth(req *http.Request) response {
	query := req.URL.Query()
	var q gateway.HealthQuery
	if value := query.Get("upstream_id"); value != "" {
		id, err := parseID(value)
		if err != nil {
			return response{err: errInvalidInput}
		}
		q.UpstreamID = id
	}
	if value := query.Get("credential_id"); value != "" {
		id, err := parseID(value)
		if err != nil {
			return response{err: errInvalidInput}
		}
		q.CredentialID = id
	}
	if value := query.Get("include_buckets"); value != "" {
		switch strings.ToLower(value) {
		case "1", "true":
			q.IncludeBuckets = true
		case "0", "false":
			q.IncludeBuckets = false
		default:
			return response{err: errInvalidInput}
		}
	}
	return readResult(s.runtime.HealthWithQuery(time.Now().UTC(), q), nil)
}

func (s *Server) runtimeInFlight(req *http.Request) response {
	query := req.URL.Query()
	filter := gateway.InFlightQuery{
		WireModel: query.Get("wire_model"),
		Limit:     200,
	}
	if value := query.Get("caller_id"); value != "" {
		id, err := parseID(value)
		if err != nil {
			return response{err: errInvalidInput}
		}
		filter.CallerID = id
	}
	if value := query.Get("upstream_id"); value != "" {
		id, err := parseID(value)
		if err != nil {
			return response{err: errInvalidInput}
		}
		filter.UpstreamID = id
	}
	if value := query.Get("credential_id"); value != "" {
		id, err := parseID(value)
		if err != nil {
			return response{err: errInvalidInput}
		}
		filter.CredentialID = id
	}
	if value := query.Get("limit"); value != "" {
		limit, err := strconv.Atoi(value)
		if err != nil || limit < 1 || limit > 200 {
			return response{err: errInvalidInput}
		}
		filter.Limit = limit
	}
	return readResult(s.runtime.InFlight(time.Now().UTC(), filter), nil)
}

func (s *Server) runtimeInFlightDiagnostics(req *http.Request, id string) response {
	text := req.URL.Query().Get("text")
	if text != "" && text != "true" && text != "false" {
		return response{err: errInvalidInput}
	}
	items, ok := s.runtime.InFlightDiagnostics(id, text == "true")
	if !ok {
		return response{err: errNotFound}
	}
	return readResult(struct {
		Items []observation.Diagnostic `json:"items"`
	}{Items: items}, nil)
}

func (s *Server) clearCooldowns(w http.ResponseWriter, req *http.Request, auth database.AdminAuthorization) response {
	var input struct {
		Scope           string `json:"scope"`
		UpstreamID      string `json:"upstream_id"`
		CredentialID    string `json:"credential_id"`
		NativeInterface string `json:"native_interface"`
		Version         string `json:"version"`
		Operation       string `json:"operation"`
		WireModel       string `json:"wire_model"`
	}
	if err := decode(w, req, &input); err != nil {
		return response{err: err}
	}

	var selector gateway.CooldownClearSelector
	hasUpstream := input.UpstreamID != ""
	hasCred := input.CredentialID != ""
	hasTargetTuple := strings.TrimSpace(input.NativeInterface) != "" ||
		strings.TrimSpace(input.Version) != "" ||
		strings.TrimSpace(input.Operation) != "" ||
		strings.TrimSpace(input.WireModel) != ""
	hasFullTargetTuple := strings.TrimSpace(input.NativeInterface) != "" &&
		strings.TrimSpace(input.Version) != "" &&
		strings.TrimSpace(input.Operation) != "" &&
		strings.TrimSpace(input.WireModel) != ""

	switch {
	case input.Scope == "all" && !hasUpstream && !hasCred && !hasTargetTuple:
		selector.All = true
	case hasUpstream && !hasCred && !hasTargetTuple && (input.Scope == "" || input.Scope == gateway.CooldownScopeUpstream):
		id, err := parseID(input.UpstreamID)
		if err != nil {
			return response{err: errInvalidInput}
		}
		selector.UpstreamID = id
	case !hasUpstream && hasCred && !hasTargetTuple && (input.Scope == "" || input.Scope == gateway.CooldownScopeCredential):
		id, err := parseID(input.CredentialID)
		if err != nil {
			return response{err: errInvalidInput}
		}
		selector.CredentialID = id
	case !hasUpstream && hasCred && hasFullTargetTuple && (input.Scope == "" || input.Scope == gateway.CooldownScopeTarget):
		id, err := parseID(input.CredentialID)
		if err != nil {
			return response{err: errInvalidInput}
		}
		selector = gateway.CooldownClearSelector{
			CredentialID:    id,
			NativeInterface: database.NativeInterface(input.NativeInterface),
			Version:         input.Version,
			Operation:       database.NativeOperation(input.Operation),
			WireModel:       input.WireModel,
		}
	default:
		return response{err: errInvalidInput}
	}

	var cleared int
	err := s.store.DeliverAdmin(req.Context(), auth, func(database.AdminAccount) error {
		cleared = s.runtime.ClearCooldowns(selector)
		return nil
	})
	if err == nil {
		logging.FromContext(req.Context()).Info("management.runtime.cooldowns_cleared",
			"account_id", auth.AccountID,
			"scope", input.Scope,
			"all", selector.All,
			"upstream_id", selector.UpstreamID,
			"credential_id", selector.CredentialID,
			"native_interface", string(selector.NativeInterface),
			"operation", string(selector.Operation),
			"wire_model", selector.WireModel,
			"cleared", cleared,
		)
	}
	return writeResult(http.StatusOK, map[string]any{"cleared": cleared}, err)
}
