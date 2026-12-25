package database

import (
	"encoding/json"
	"fmt"
	"relay-leaf/backend/internal/sessionkey"
	"slices"
	"time"
)

const (
	RetryModeFailoverOnly               = "failover_only"
	RetryModeSameTargetOnly             = "same_target_only"
	RetryModeFailoverFirst              = "failover_first"
	RetryModeSameTargetFirst            = "same_target_first"
	ModelListModeDisabled               = "disabled"
	ModelListModePublicOnly             = "public_only"
	ModelListModePublicAndPassthrough   = "public_and_passthrough_models"
	CapacityWaitModeReject              = "reject"
	CapacityWaitModeWaitWhenExhausted   = "wait_when_exhausted"
	CapacityWaitModeWaitHighestPriority = "wait_highest_priority"
	MaxCapacityWaitTimeoutMs            = 300000
	MaxCapacityWaitQueue                = 1000
	maxUpstreamTimeoutSec               = 3600
	maxRetryRules                       = 16
	StreamErrorRateLimitExceeded        = "rate_limit_exceeded"
	StreamErrorServerError              = "server_error"
)

// RetryRule defines a per-error-class retry dispatch rule evaluated in order.
type RetryRule struct {
	Statuses               []int    `json:"statuses,omitempty"`
	TransportErrors        []string `json:"transport_errors,omitempty"`
	StreamErrors           []string `json:"stream_errors,omitempty"`
	Mode                   string   `json:"mode"`
	SameTargetMaxAttempts  int      `json:"same_target_max_attempts,omitempty"`
	SameTargetRetryDelayMs *int     `json:"same_target_retry_delay_ms,omitempty"`
}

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
	AllowModelIndependent            bool                `json:"allow_model_independent,omitempty"`
	MaxAttempts                      int                 `json:"max_attempts,omitempty"`
	AllowRetries                     bool                `json:"allow_retries,omitempty"`
	AllowPossibleDuplicate           bool                `json:"allow_possible_duplicate,omitempty"`
	FailoverStatuses                 []int               `json:"failover_statuses,omitempty"`
	FailoverTransportErrors          []string            `json:"failover_transport_errors,omitempty"`
	FailoverStreamErrors             []string            `json:"failover_stream_errors,omitempty"`
	FailoverDuplicateTransportErrors []string            `json:"failover_duplicate_transport_errors,omitempty"`
	RetryMode                        string              `json:"retry_mode,omitempty"`
	SameTargetMaxAttempts            int                 `json:"same_target_max_attempts,omitempty"`
	SameTargetRetryDelayMs           int                 `json:"same_target_retry_delay_ms,omitempty"`
	RetryRules                       []RetryRule         `json:"retry_rules,omitempty"`
	SSEKeepAliveIntervalSec          int                 `json:"sse_keepalive_interval_sec,omitempty"`
	SSEKeepAlivePrecommit            bool                `json:"sse_keepalive_precommit,omitempty"`
	SSEKeepAlivePrecommitDelaySec    int                 `json:"sse_keepalive_precommit_delay_sec,omitempty"`
	StreamFirstByteTimeoutSec        int                 `json:"stream_first_byte_timeout_sec,omitempty"`
	StreamIdleTimeoutSec             int                 `json:"stream_idle_timeout_sec,omitempty"`
	NonStreamTimeoutSec              int                 `json:"non_stream_timeout_sec,omitempty"`
	ModelListMode                    string              `json:"model_list_mode,omitempty"`
	CapacityWaitMode                 string              `json:"capacity_wait_mode,omitempty"`
	CapacityWaitTimeoutMs            int                 `json:"capacity_wait_timeout_ms,omitempty"`
	CapacityWaitMaxQueue             int                 `json:"capacity_wait_max_queue,omitempty"`
}

func (routing Routing) EffectiveCapacityWaitMode() string {
	if routing.CapacityWaitMode == "" {
		return CapacityWaitModeReject
	}
	return routing.CapacityWaitMode
}

func (routing Routing) CapacityWaitTimeout() time.Duration {
	if routing.CapacityWaitTimeoutMs <= 0 {
		return 0
	}
	return time.Duration(routing.CapacityWaitTimeoutMs) * time.Millisecond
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

func (routing Routing) EffectiveRetryMode() string {
	if routing.RetryMode == "" {
		return RetryModeFailoverOnly
	}
	return routing.RetryMode
}

func (routing Routing) StreamRetriesEnabled() bool {
	if !routing.AllowRetries {
		return false
	}
	if len(routing.FailoverStreamErrors) > 0 {
		return true
	}
	for _, rule := range routing.RetryRules {
		if len(rule.StreamErrors) > 0 {
			return true
		}
	}
	return false
}

func (routing Routing) EffectiveSameTargetMaxAttempts(rule RetryRule) int {
	if rule.SameTargetMaxAttempts > 0 {
		return min(rule.SameTargetMaxAttempts, routing.AttemptLimit())
	}
	return routing.PerTargetAttemptLimit()
}

func (routing Routing) EffectiveSameTargetRetryDelayMs(rule RetryRule) int {
	if rule.SameTargetRetryDelayMs != nil {
		return *rule.SameTargetRetryDelayMs
	}
	return routing.SameTargetRetryDelayMs
}

func validTransportErrorCategory(category string) bool {
	switch category {
	case "connect", "write", "timeout", "response", "other":
		return true
	default:
		return false
	}
}

func normalizeTransportErrorCategories(categories []string) ([]string, error) {
	if len(categories) == 0 {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(categories))
	out := make([]string, 0, len(categories))
	for _, category := range categories {
		if !validTransportErrorCategory(category) {
			return nil, fmt.Errorf("%w: invalid transport failure category", ErrInvalidRequestProfile)
		}
		if _, dup := seen[category]; !dup {
			seen[category] = struct{}{}
			out = append(out, category)
		}
	}
	return out, nil
}

func normalizeRetryRules(rules []RetryRule) ([]RetryRule, error) {
	if len(rules) == 0 {
		return nil, nil
	}
	if len(rules) > maxRetryRules {
		return nil, fmt.Errorf("%w: too many retry rules", ErrInvalidRequestProfile)
	}
	out := make([]RetryRule, len(rules))
	for i, rule := range rules {
		if len(rule.Statuses) == 0 && len(rule.TransportErrors) == 0 && len(rule.StreamErrors) == 0 {
			return nil, fmt.Errorf("%w: retry rule must match at least one status, transport error or stream error", ErrInvalidRequestProfile)
		}
		streamErrors, err := normalizeStreamErrors(rule.StreamErrors)
		if err != nil {
			return nil, err
		}
		var statuses []int
		if len(rule.Statuses) > 0 {
			statuses = slices.Clone(rule.Statuses)
			for _, status := range statuses {
				if status < 400 || status > 599 {
					return nil, fmt.Errorf("%w: invalid retry rule status", ErrInvalidRequestProfile)
				}
			}
			slices.Sort(statuses)
			statuses = slices.Compact(statuses)
		}
		var transportErrors []string
		if len(rule.TransportErrors) > 0 {
			seen := make(map[string]struct{}, len(rule.TransportErrors))
			transportErrors = make([]string, 0, len(rule.TransportErrors))
			for _, category := range rule.TransportErrors {
				if !validTransportErrorCategory(category) {
					return nil, fmt.Errorf("%w: invalid retry rule transport error category", ErrInvalidRequestProfile)
				}
				if _, dup := seen[category]; !dup {
					seen[category] = struct{}{}
					transportErrors = append(transportErrors, category)
				}
			}
		}
		switch rule.Mode {
		case RetryModeFailoverOnly, RetryModeSameTargetOnly, RetryModeFailoverFirst, RetryModeSameTargetFirst:
		default:
			return nil, fmt.Errorf("%w: invalid retry rule mode", ErrInvalidRequestProfile)
		}
		if rule.SameTargetMaxAttempts < 0 || rule.SameTargetMaxAttempts > 32 {
			return nil, fmt.Errorf("%w: invalid retry rule per-target attempt limit", ErrInvalidRequestProfile)
		}
		var delayPtr *int
		if rule.SameTargetRetryDelayMs != nil {
			delay := *rule.SameTargetRetryDelayMs
			if delay < 0 || delay > 30000 {
				return nil, fmt.Errorf("%w: invalid retry rule same-target retry delay", ErrInvalidRequestProfile)
			}
			delayPtr = &delay
		}
		if rule.Mode == RetryModeFailoverOnly && (rule.SameTargetMaxAttempts != 0 || delayPtr != nil) {
			return nil, fmt.Errorf("%w: failover_only retry rule cannot set same-target overrides", ErrInvalidRequestProfile)
		}
		out[i] = RetryRule{
			Statuses:               statuses,
			TransportErrors:        transportErrors,
			StreamErrors:           streamErrors,
			Mode:                   rule.Mode,
			SameTargetMaxAttempts:  rule.SameTargetMaxAttempts,
			SameTargetRetryDelayMs: delayPtr,
		}
	}
	return out, nil
}

func normalizeStreamErrors(codes []string) ([]string, error) {
	if len(codes) == 0 {
		return nil, nil
	}
	normalized := slices.Clone(codes)
	for _, code := range normalized {
		switch code {
		case StreamErrorRateLimitExceeded, StreamErrorServerError:
		default:
			return nil, fmt.Errorf("%w: invalid stream error code", ErrInvalidRequestProfile)
		}
	}
	slices.Sort(normalized)
	return slices.Compact(normalized), nil
}

func normalizeRouting(routing Routing) (Routing, error) {
	if err := sessionkey.Validate(routing.SessionSources); err != nil {
		return Routing{}, fmt.Errorf("%w: %v", ErrInvalidRequestProfile, err)
	}
	if routing.MaxAttempts < 0 || routing.MaxAttempts > 32 {
		return Routing{}, fmt.Errorf("%w: invalid total attempt limit", ErrInvalidRequestProfile)
	}
	for _, status := range routing.FailoverStatuses {
		if status < 400 || status > 599 {
			return Routing{}, fmt.Errorf("%w: invalid failover status", ErrInvalidRequestProfile)
		}
	}
	normalizedTransportErrors, err := normalizeTransportErrorCategories(routing.FailoverTransportErrors)
	if err != nil {
		return Routing{}, err
	}
	routing.FailoverTransportErrors = normalizedTransportErrors
	normalizedStreamErrors, err := normalizeStreamErrors(routing.FailoverStreamErrors)
	if err != nil {
		return Routing{}, err
	}
	routing.FailoverStreamErrors = normalizedStreamErrors
	normalizedDuplicateTransportErrors, err := normalizeTransportErrorCategories(routing.FailoverDuplicateTransportErrors)
	if err != nil {
		return Routing{}, err
	}
	routing.FailoverDuplicateTransportErrors = normalizedDuplicateTransportErrors
	normalizedRules, err := normalizeRetryRules(routing.RetryRules)
	if err != nil {
		return Routing{}, err
	}
	routing.RetryRules = normalizedRules
	switch routing.RetryMode {
	case "", RetryModeFailoverOnly, RetryModeFailoverFirst, RetryModeSameTargetFirst, RetryModeSameTargetOnly:
	default:
		return Routing{}, fmt.Errorf("%w: invalid retry mode", ErrInvalidRequestProfile)
	}
	if routing.SameTargetMaxAttempts < 0 || routing.SameTargetMaxAttempts > 32 {
		return Routing{}, fmt.Errorf("%w: invalid per-target attempt limit", ErrInvalidRequestProfile)
	}
	if routing.SameTargetRetryDelayMs < 0 || routing.SameTargetRetryDelayMs > 30000 {
		return Routing{}, fmt.Errorf("%w: invalid same-target retry delay", ErrInvalidRequestProfile)
	}
	if routing.SSEKeepAliveIntervalSec < 0 || routing.SSEKeepAliveIntervalSec > 300 {
		return Routing{}, fmt.Errorf("%w: invalid SSE keepalive interval", ErrInvalidRequestProfile)
	}
	if routing.SSEKeepAlivePrecommitDelaySec < 0 || routing.SSEKeepAlivePrecommitDelaySec > 600 {
		return Routing{}, fmt.Errorf("%w: invalid SSE keepalive precommit delay", ErrInvalidRequestProfile)
	}
	if routing.StreamFirstByteTimeoutSec < 0 || routing.StreamFirstByteTimeoutSec > maxUpstreamTimeoutSec {
		return Routing{}, fmt.Errorf("%w: invalid stream first byte timeout", ErrInvalidRequestProfile)
	}
	if routing.StreamIdleTimeoutSec < 0 || routing.StreamIdleTimeoutSec > maxUpstreamTimeoutSec {
		return Routing{}, fmt.Errorf("%w: invalid stream idle timeout", ErrInvalidRequestProfile)
	}
	if routing.NonStreamTimeoutSec < 0 || routing.NonStreamTimeoutSec > maxUpstreamTimeoutSec {
		return Routing{}, fmt.Errorf("%w: invalid non-stream timeout", ErrInvalidRequestProfile)
	}
	switch routing.ModelListMode {
	case "", ModelListModeDisabled, ModelListModePublicOnly, ModelListModePublicAndPassthrough:
	default:
		return Routing{}, fmt.Errorf("%w: invalid model list mode", ErrInvalidRequestProfile)
	}
	switch routing.CapacityWaitMode {
	case "", CapacityWaitModeReject, CapacityWaitModeWaitWhenExhausted, CapacityWaitModeWaitHighestPriority:
	default:
		return Routing{}, &FieldInputError{Field: "routing.capacity_wait_mode", Err: fmt.Errorf("%w: invalid capacity wait mode", ErrInvalidRequestProfile)}
	}
	if routing.CapacityWaitTimeoutMs < 0 || routing.CapacityWaitTimeoutMs > MaxCapacityWaitTimeoutMs {
		return Routing{}, &FieldInputError{Field: "routing.capacity_wait_timeout_ms", Err: fmt.Errorf("%w: invalid capacity wait timeout", ErrInvalidRequestProfile)}
	}
	if routing.CapacityWaitMaxQueue < 0 || routing.CapacityWaitMaxQueue > MaxCapacityWaitQueue {
		return Routing{}, &FieldInputError{Field: "routing.capacity_wait_max_queue", Err: fmt.Errorf("%w: invalid capacity wait max queue", ErrInvalidRequestProfile)}
	}
	if routing.EffectiveCapacityWaitMode() == CapacityWaitModeReject {
		routing.CapacityWaitMode = ""
		routing.CapacityWaitTimeoutMs = 0
		routing.CapacityWaitMaxQueue = 0
	} else {
		if routing.CapacityWaitTimeoutMs <= 0 {
			return Routing{}, &FieldInputError{Field: "routing.capacity_wait_timeout_ms", Err: fmt.Errorf("%w: capacity wait timeout must be positive when waiting is enabled", ErrInvalidRequestProfile)}
		}
		if routing.CapacityWaitMaxQueue <= 0 {
			return Routing{}, &FieldInputError{Field: "routing.capacity_wait_max_queue", Err: fmt.Errorf("%w: capacity wait max queue must be positive when waiting is enabled", ErrInvalidRequestProfile)}
		}
	}
	if routing.SSEKeepAliveIntervalSec == 0 {
		routing.SSEKeepAlivePrecommit = false
	}
	if !routing.SSEKeepAlivePrecommit {
		routing.SSEKeepAlivePrecommitDelaySec = 0
	}
	if routing.Selection != "" && routing.Selection != "weighted" && routing.Selection != "priority" {
		return Routing{}, fmt.Errorf("%w: unknown selection policy", ErrInvalidRequestProfile)
	}
	for _, weights := range []map[int64]int{routing.UpstreamWeights, routing.CredentialWeights} {
		for id, weight := range weights {
			if id <= 0 || !validSelectionWeight(weight) {
				return Routing{}, fmt.Errorf("%w: invalid selection weight", ErrInvalidRequestProfile)
			}
		}
	}
	for id, value := range routing.UpstreamPriorities {
		if id <= 0 || !validSelectionPriority(value) {
			return Routing{}, fmt.Errorf("%w: invalid upstream priority", ErrInvalidRequestProfile)
		}
	}
	for id, value := range routing.CredentialPriorities {
		if id <= 0 || !validSelectionPriority(value) {
			return Routing{}, fmt.Errorf("%w: invalid credential priority", ErrInvalidRequestProfile)
		}
	}
	mode := routing.EffectiveRetryMode()
	if mode == RetryModeFailoverOnly {
		routing.RetryMode = ""
		routing.SameTargetMaxAttempts = 0
		routing.SameTargetRetryDelayMs = 0
	} else {
		routing.RetryMode = mode
	}
	return routing, nil
}

func encodeRouting(routing Routing) (json.RawMessage, error) {
	normalized, err := normalizeRouting(routing)
	if err != nil {
		return nil, err
	}
	return json.Marshal(normalized)
}

func decodeRouting(encoded []byte) (Routing, error) {
	if encoded == nil {
		return Routing{}, nil
	}
	var routing Routing
	if err := json.Unmarshal(encoded, &routing); err != nil {
		return Routing{}, ErrUnverifiedDatabase
	}
	normalized, err := normalizeRouting(routing)
	if err != nil {
		return Routing{}, ErrUnverifiedDatabase
	}
	return normalized, nil
}

func validSelectionWeight(weight int) bool { return weight >= 1 && weight <= 1_000_000 }

func validDefaultWeight(weight int) bool { return weight == 0 || validSelectionWeight(weight) }

func validSelectionPriority(priority int) bool { return priority >= 0 }
