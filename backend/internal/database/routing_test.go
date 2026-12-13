package database

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
)

func TestRoutingSameTargetValidationAndNormalization(t *testing.T) {
	t.Run("valid configurations", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			routing Routing
		}{
			{
				name: "default empty",
				routing: Routing{
					AllowRetries:     true,
					FailoverStatuses: []int{429, 503},
				},
			},
			{
				name: "same target enabled boundary min",
				routing: Routing{
					AllowRetries:           true,
					MaxAttempts:            4,
					SameTargetRetry:        true,
					RetryOrder:             RetryOrderFailoverFirst,
					SameTargetMaxAttempts:  1,
					SameTargetRetryDelayMs: 0,
				},
			},
			{
				name: "same target enabled boundary max",
				routing: Routing{
					AllowRetries:           true,
					MaxAttempts:            32,
					SameTargetRetry:        true,
					RetryOrder:             RetryOrderSameTargetFirst,
					SameTargetMaxAttempts:  32,
					SameTargetRetryDelayMs: 30000,
				},
			},
			{
				name: "same target enabled empty order and zero per-target limit",
				routing: Routing{
					AllowRetries:           true,
					SameTargetRetry:        true,
					SameTargetMaxAttempts:  0,
					SameTargetRetryDelayMs: 1000,
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				raw, err := encodeRouting(tc.routing)
				if err != nil {
					t.Fatalf("encodeRouting failed: %v", err)
				}
				decoded, err := decodeRouting(raw)
				if err != nil {
					t.Fatalf("decodeRouting failed: %v", err)
				}
				if decoded.SameTargetRetry != tc.routing.SameTargetRetry ||
					decoded.RetryOrder != tc.routing.RetryOrder ||
					decoded.SameTargetMaxAttempts != tc.routing.SameTargetMaxAttempts ||
					decoded.SameTargetRetryDelayMs != tc.routing.SameTargetRetryDelayMs {
					t.Fatalf("round-trip mismatch: got %+v, want %+v", decoded, tc.routing)
				}
			})
		}
	})

	t.Run("disabled same_target_retry clears subfields", func(t *testing.T) {
		raw, err := encodeRouting(Routing{
			AllowRetries:           true,
			SameTargetRetry:        false,
			RetryOrder:             RetryOrderSameTargetFirst,
			SameTargetMaxAttempts:  2,
			SameTargetRetryDelayMs: 500,
		})
		if err != nil {
			t.Fatalf("encodeRouting failed: %v", err)
		}
		var obj map[string]any
		if err := json.Unmarshal(raw, &obj); err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"retry_order", "same_target_max_attempts", "same_target_retry_delay_ms"} {
			if _, exists := obj[key]; exists {
				t.Fatalf("expected %q to be omitted when same_target_retry=false, got %s", key, raw)
			}
		}
	})

	t.Run("invalid configurations rejected", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			routing Routing
		}{
			{name: "same_target_max_attempts negative", routing: Routing{SameTargetRetry: true, SameTargetMaxAttempts: -1}},
			{name: "same_target_max_attempts too large", routing: Routing{SameTargetRetry: true, SameTargetMaxAttempts: 33}},
			{name: "same_target_max_attempts too large even when disabled", routing: Routing{SameTargetRetry: false, SameTargetMaxAttempts: 33}},
			{name: "same_target_retry_delay_ms negative", routing: Routing{SameTargetRetry: true, SameTargetRetryDelayMs: -1}},
			{name: "same_target_retry_delay_ms too large", routing: Routing{SameTargetRetry: true, SameTargetRetryDelayMs: 30001}},
			{name: "retry_order invalid", routing: Routing{SameTargetRetry: true, RetryOrder: "invalid"}},
			{name: "retry_order invalid even when disabled", routing: Routing{SameTargetRetry: false, RetryOrder: "invalid"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if _, err := encodeRouting(tc.routing); !errors.Is(err, ErrInvalidRequestProfile) {
					t.Fatalf("expected ErrInvalidRequestProfile, got %v", err)
				}
			})
		}
	})
}

func TestRoutingPerTargetAttemptLimit(t *testing.T) {
	if got := (Routing{}).PerTargetAttemptLimit(); got != 3 {
		t.Fatalf("default PerTargetAttemptLimit = %d, want 3", got)
	}
	if got := (Routing{MaxAttempts: 5}).PerTargetAttemptLimit(); got != 5 {
		t.Fatalf("unset SameTargetMaxAttempts = %d, want 5", got)
	}
	if got := (Routing{MaxAttempts: 5, SameTargetMaxAttempts: 2}).PerTargetAttemptLimit(); got != 2 {
		t.Fatalf("capped SameTargetMaxAttempts = %d, want 2", got)
	}
	if got := (Routing{MaxAttempts: 2, SameTargetMaxAttempts: 5}).PerTargetAttemptLimit(); got != 2 {
		t.Fatalf("clamped to MaxAttempts = %d, want 2", got)
	}
}

func TestDecodeRoutingIgnoresLegacyFields(t *testing.T) {
	legacy := []byte(`{
		"allow_retries": true,
		"max_attempts": 4,
		"allow_unchanged_replay": true,
		"failover_statuses": [429, 503],
		"failover_duplicate_statuses": [429]
	}`)
	routing, err := decodeRouting(legacy)
	if err != nil {
		t.Fatalf("decodeRouting failed on legacy JSON: %v", err)
	}
	if !routing.AllowRetries || routing.MaxAttempts != 4 || len(routing.FailoverStatuses) != 2 {
		t.Fatalf("unexpected decoded routing: %+v", routing)
	}
}

func TestCreateRequestProfileRejectsInvalidSameTargetRouting(t *testing.T) {
	ctx := t.Context()
	store, err := Open(ctx, Config{SQLitePath: filepath.Join(t.TempDir(), "routing.db")}, ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Initialize(ctx, "admin", []byte("password")); err != nil {
		t.Fatal(err)
	}
	_, err = store.CreateRequestProfile(ctx, NewRequestProfile{
		AllowNativePassthrough: true,
		TargetSelection: &NewTargetSelection{
			Upstream:   NewTargetRange{AllowMode: TargetAllowAll},
			Credential: NewTargetRange{AllowMode: TargetAllowAll},
		},
		Routing: Routing{
			AllowRetries:           true,
			SameTargetRetry:        true,
			SameTargetRetryDelayMs: 30001,
		},
	})
	if !errors.Is(err, ErrInvalidRequestProfile) {
		t.Fatalf("expected ErrInvalidRequestProfile, got %v", err)
	}
}

func TestRoutingSSEKeepAliveValidation(t *testing.T) {
	for _, seconds := range []int{0, 1, 15, 300} {
		raw, err := encodeRouting(Routing{SSEKeepAliveIntervalSec: seconds, SSEKeepAlivePrecommit: true})
		if err != nil {
			t.Fatalf("encodeRouting(%d) failed: %v", seconds, err)
		}
		decoded, err := decodeRouting(raw)
		if err != nil {
			t.Fatalf("decodeRouting(%d) failed: %v", seconds, err)
		}
		if decoded.SSEKeepAliveIntervalSec != seconds {
			t.Fatalf("round-trip mismatch: got %d, want %d", decoded.SSEKeepAliveIntervalSec, seconds)
		}
		wantPrecommit := seconds > 0
		if decoded.SSEKeepAlivePrecommit != wantPrecommit || decoded.SSEKeepAlivePrecommitEnabled() != wantPrecommit {
			t.Fatalf("precommit mismatch for %d: got %v, want %v", seconds, decoded.SSEKeepAlivePrecommit, wantPrecommit)
		}
	}
	for _, seconds := range []int{-1, 301} {
		if _, err := encodeRouting(Routing{SSEKeepAliveIntervalSec: seconds}); !errors.Is(err, ErrInvalidRequestProfile) {
			t.Fatalf("expected ErrInvalidRequestProfile for %d, got %v", seconds, err)
		}
	}
}
