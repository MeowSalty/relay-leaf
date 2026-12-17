package database

import (
	"encoding/json"
	"fmt"
	"net/http"
	"relay-leaf/backend/internal/sessionkey"
	"time"
)

const (
	RetryOrderFailoverFirst           = "failover_first"
	RetryOrderSameTargetFirst         = "same_target_first"
	ModelListModeDisabled             = "disabled"
	ModelListModePublicOnly           = "public_only"
	ModelListModePublicAndPassthrough = "public_and_passthrough_models"
	maxUpstreamTimeoutSec             = 3600
)

// Routing contains optional policy decisions attached to a request profile.
type Routing struct {
	SoftAffinity                     bool                `json:"soft_affinity,omitempty"`
	DynamicTiering                   bool                `json:"dynamic_tiering,omitempty"`
	SessionSources                   []sessionkey.Source `json:"session_sources,omitempty"`
	SavePolicyErrorText              bool                `json:"save_policy_error_text,omitempty"`
	SaveUpstreamErrorText            bool                `json:"save_upstream_error_text,omitempty"`
	Selection                        string              `json:"selection,omitempty"`
	UpstreamWeights                  map[int64]int       `json:"upstream_weights,omitempty"`
	UpstreamPriorities               map[int64]int       `json:"upstream_priorities,omitempty"`
	CredentialWeights                map[int64]int       `json:"credential_weights,omitempty"`
	CredentialPriorities             map[int64]int       `json:"credential_priorities,omitempty"`
	TrackResponses                   bool                `json:"track_responses,omitempty"`
	SessionHeader                    string              `json:"session_header,omitempty"`
	AllowModelIndependent            bool                `json:"allow_model_independent,omitempty"`
	MaxAttempts                      int                 `json:"max_attempts,omitempty"`
	AllowRetries                     bool                `json:"allow_retries,omitempty"`
	AllowPossibleDuplicate           bool                `json:"allow_possible_duplicate,omitempty"`
	FailoverStatuses                 []int               `json:"failover_statuses,omitempty"`
	FailoverTransportFailure         bool                `json:"failover_transport_failure,omitempty"`
	FailoverTransportErrors          []string            `json:"failover_transport_errors,omitempty"`
	FailoverDuplicateTransportErrors []string            `json:"failover_duplicate_transport_errors,omitempty"`
	SameTargetRetry                  bool                `json:"same_target_retry,omitempty"`
	RetryOrder                       string              `json:"retry_order,omitempty"`
	SameTargetMaxAttempts            int                 `json:"same_target_max_attempts,omitempty"`
	SameTargetRetryDelayMs           int                 `json:"same_target_retry_delay_ms,omitempty"`
	SSEKeepAliveIntervalSec          int                 `json:"sse_keepalive_interval_sec,omitempty"`
	SSEKeepAlivePrecommit            bool                `json:"sse_keepalive_precommit,omitempty"`
	SSEKeepAlivePrecommitDelaySec    int                 `json:"sse_keepalive_precommit_delay_sec,omitempty"`
	StreamFirstByteTimeoutSec        int                 `json:"stream_first_byte_timeout_sec,omitempty"`
	StreamIdleTimeoutSec             int                 `json:"stream_idle_timeout_sec,omitempty"`
	NonStreamTimeoutSec              int                 `json:"non_stream_timeout_sec,omitempty"`
	ModelListMode                    string              `json:"model_list_mode,omitempty"`
}

func (routing Routing) EffectiveModelListMode() string {
	if routing.ModelListMode == "" {
		return ModelListModePublicAndPassthrough
	}
	return routing.ModelListMode
}

func (routing Routing) StreamFirstByteTimeout() time.Duration {
	if routing.StreamFirstByteTimeoutSec <= 0 {
		return 0
	}
	return time.Duration(routing.StreamFirstByteTimeoutSec) * time.Second
}

func (routing Routing) StreamIdleTimeout() time.Duration {
	if routing.StreamIdleTimeoutSec <= 0 {
		return 0
	}
	return time.Duration(routing.StreamIdleTimeoutSec) * time.Second
}

func (routing Routing) NonStreamTimeout() time.Duration {
	if routing.NonStreamTimeoutSec <= 0 {
		return 0
	}
	return time.Duration(routing.NonStreamTimeoutSec) * time.Second
}

func (routing Routing) SSEKeepAliveInterval() time.Duration {
	if routing.SSEKeepAliveIntervalSec <= 0 {
		return 0
	}
	return time.Duration(routing.SSEKeepAliveIntervalSec) * time.Second
}

func (routing Routing) SSEKeepAlivePrecommitEnabled() bool {
	return routing.SSEKeepAliveIntervalSec > 0 && routing.SSEKeepAlivePrecommit
}

func (routing Routing) SSEKeepAlivePrecommitDelay() time.Duration {
	if !routing.SSEKeepAlivePrecommitEnabled() {
		return 0
	}
	if routing.SSEKeepAlivePrecommitDelaySec > 0 {
		return time.Duration(routing.SSEKeepAlivePrecommitDelaySec) * time.Second
	}
	return routing.SSEKeepAliveInterval()
}

func (routing Routing) AttemptLimit() int {
	if routing.MaxAttempts == 0 {
		return 3
	}
	return routing.MaxAttempts
}

func (routing Routing) PerTargetAttemptLimit() int {
	if routing.SameTargetMaxAttempts <= 0 {
		return routing.AttemptLimit()
	}
	return min(routing.SameTargetMaxAttempts, routing.AttemptLimit())
}

func encodeRouting(routing Routing) (json.RawMessage, error) {
	if err := sessionkey.Validate(routing.SessionSources); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidRequestProfile, err)
	}
	if routing.MaxAttempts < 0 || routing.MaxAttempts > 32 {
		return nil, fmt.Errorf("%w: invalid total attempt limit", ErrInvalidRequestProfile)
	}
	for _, status := range routing.FailoverStatuses {
		if status < 400 || status > 599 {
			return nil, fmt.Errorf("%w: invalid failover status", ErrInvalidRequestProfile)
		}
	}
	for _, categories := range [][]string{routing.FailoverTransportErrors, routing.FailoverDuplicateTransportErrors} {
		for _, category := range categories {
			switch category {
			case "connect", "write", "timeout", "response", "other":
			default:
				return nil, fmt.Errorf("%w: invalid transport failure category", ErrInvalidRequestProfile)
			}
		}
	}
	if routing.RetryOrder != "" && routing.RetryOrder != RetryOrderFailoverFirst && routing.RetryOrder != RetryOrderSameTargetFirst {
		return nil, fmt.Errorf("%w: invalid retry order", ErrInvalidRequestProfile)
	}
	if routing.SameTargetMaxAttempts < 0 || routing.SameTargetMaxAttempts > 32 {
		return nil, fmt.Errorf("%w: invalid per-target attempt limit", ErrInvalidRequestProfile)
	}
	if routing.SameTargetRetryDelayMs < 0 || routing.SameTargetRetryDelayMs > 30000 {
		return nil, fmt.Errorf("%w: invalid same-target retry delay", ErrInvalidRequestProfile)
	}
	if routing.SSEKeepAliveIntervalSec < 0 || routing.SSEKeepAliveIntervalSec > 300 {
		return nil, fmt.Errorf("%w: invalid SSE keepalive interval", ErrInvalidRequestProfile)
	}
	if routing.SSEKeepAlivePrecommitDelaySec < 0 || routing.SSEKeepAlivePrecommitDelaySec > 600 {
		return nil, fmt.Errorf("%w: invalid SSE keepalive precommit delay", ErrInvalidRequestProfile)
	}
	if routing.StreamFirstByteTimeoutSec < 0 || routing.StreamFirstByteTimeoutSec > maxUpstreamTimeoutSec {
		return nil, fmt.Errorf("%w: invalid stream first byte timeout", ErrInvalidRequestProfile)
	}
	if routing.StreamIdleTimeoutSec < 0 || routing.StreamIdleTimeoutSec > maxUpstreamTimeoutSec {
		return nil, fmt.Errorf("%w: invalid stream idle timeout", ErrInvalidRequestProfile)
	}
	if routing.NonStreamTimeoutSec < 0 || routing.NonStreamTimeoutSec > maxUpstreamTimeoutSec {
		return nil, fmt.Errorf("%w: invalid non-stream timeout", ErrInvalidRequestProfile)
	}
	switch routing.ModelListMode {
	case "", ModelListModeDisabled, ModelListModePublicOnly, ModelListModePublicAndPassthrough:
	default:
		return nil, fmt.Errorf("%w: invalid model list mode", ErrInvalidRequestProfile)
	}
	if routing.SSEKeepAliveIntervalSec == 0 {
		routing.SSEKeepAlivePrecommit = false
	}
	if !routing.SSEKeepAlivePrecommit {
		routing.SSEKeepAlivePrecommitDelaySec = 0
	}
	if !routing.SameTargetRetry {
		routing.RetryOrder = ""
		routing.SameTargetMaxAttempts = 0
		routing.SameTargetRetryDelayMs = 0
	}
	if routing.Selection != "" && routing.Selection != "weighted" && routing.Selection != "priority" {
		return nil, fmt.Errorf("%w: unknown selection policy", ErrInvalidRequestProfile)
	}
	for _, weights := range []map[int64]int{routing.UpstreamWeights, routing.CredentialWeights} {
		for id, weight := range weights {
			if id <= 0 || !validSelectionWeight(weight) {
				return nil, fmt.Errorf("%w: invalid selection weight", ErrInvalidRequestProfile)
			}
		}
	}
	for id, value := range routing.UpstreamPriorities {
		if id <= 0 || !validSelectionPriority(value) {
			return nil, fmt.Errorf("%w: invalid upstream priority", ErrInvalidRequestProfile)
		}
	}
	for id, value := range routing.CredentialPriorities {
		if id <= 0 || !validSelectionPriority(value) {
			return nil, fmt.Errorf("%w: invalid credential priority", ErrInvalidRequestProfile)
		}
	}
	if routing.SessionHeader != "" {
		canonical := http.CanonicalHeaderKey(routing.SessionHeader)
		if !validAuthHeaderName(canonical) || canonical == "Authorization" || canonical == "Cookie" || canonical == "X-Api-Key" || canonical == "X-Goog-Api-Key" {
			return nil, fmt.Errorf("%w: invalid customer session header", ErrInvalidRequestProfile)
		}
		routing.SessionHeader = canonical
	}
	return json.Marshal(routing)
}

func decodeRouting(encoded []byte) (Routing, error) {
	if encoded == nil {
		return Routing{}, nil
	}
	var routing Routing
	if err := json.Unmarshal(encoded, &routing); err != nil {
		return Routing{}, ErrUnverifiedDatabase
	}
	if _, err := encodeRouting(routing); err != nil {
		return Routing{}, ErrUnverifiedDatabase
	}
	return routing, nil
}

func validSelectionWeight(weight int) bool { return weight >= 1 && weight <= 1_000_000 }

func validDefaultWeight(weight int) bool { return weight == 0 || validSelectionWeight(weight) }

func validSelectionPriority(priority int) bool { return priority >= 0 }
