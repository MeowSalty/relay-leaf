package database

import (
	"encoding/json"
	"fmt"
	"slices"
)

type UpstreamRuntime struct {
	RecoveryMemory           bool  `json:"recovery_memory,omitempty"`
	ConcurrencyLimit         int   `json:"concurrency_limit,omitempty"`
	Weight                   int   `json:"weight,omitempty"`
	Priority                 int   `json:"priority,omitempty"`
	CooldownMilliseconds     int64 `json:"cooldown_ms,omitempty"`
	CooldownStatuses         []int `json:"cooldown_statuses,omitempty"`
	CooldownTransportFailure bool  `json:"cooldown_transport_failure,omitempty"`
}

func (input UpstreamRuntime) Validate() error {
	if !validConcurrencyLimit(input.ConcurrencyLimit) || !validDefaultWeight(input.Weight) || !validSelectionPriority(input.Priority) || input.CooldownMilliseconds < 0 || input.CooldownMilliseconds > 24*60*60*1000 {
		return fmt.Errorf("%w: invalid runtime limit", ErrInvalidUpstream)
	}
	if input.CooldownMilliseconds == 0 && (len(input.CooldownStatuses) != 0 || input.CooldownTransportFailure) {
		return fmt.Errorf("%w: cooldown rule needs a positive duration", ErrInvalidUpstream)
	}
	for _, status := range input.CooldownStatuses {
		if status < 400 || status > 599 {
			return fmt.Errorf("%w: cooldown status must be an error status", ErrInvalidUpstream)
		}
	}
	return nil
}

// The settings column carries both values. The configuration API keeps them
// as independent logical fields, each with its own edit mark.
type storedUpstreamSettings struct {
	UpstreamRuntime
	DefaultBaseURL *string `json:"default_base_url,omitempty"`
}

func encodeUpstreamSettings(input storedUpstreamSettings) (json.RawMessage, error) {
	if err := input.UpstreamRuntime.Validate(); err != nil {
		return nil, err
	}
	input.CooldownStatuses = slices.Clone(input.CooldownStatuses)
	slices.Sort(input.CooldownStatuses)
	input.CooldownStatuses = slices.Compact(input.CooldownStatuses)
	return json.Marshal(input)
}

func decodeUpstreamSettings(raw []byte) (storedUpstreamSettings, error) {
	var input storedUpstreamSettings
	if raw == nil {
		return input, nil
	}
	if err := json.Unmarshal(raw, &input); err != nil || input.Validate() != nil {
		return storedUpstreamSettings{}, ErrUnverifiedDatabase
	}
	return input, nil
}

func validConcurrencyLimit(limit int) bool { return limit >= 0 && limit <= 100000 }
