package database

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
		raw, err := encodeRouting(Routing{
			SSEKeepAliveIntervalSec:       seconds,
			SSEKeepAlivePrecommit:         true,
			SSEKeepAlivePrecommitDelaySec: 45,
		})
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
		wantDelaySec := 0
		wantDelay := time.Duration(0)
		if wantPrecommit {
			wantDelaySec = 45
			wantDelay = 45 * time.Second
		}
		if decoded.SSEKeepAlivePrecommitDelaySec != wantDelaySec || decoded.SSEKeepAlivePrecommitDelay() != wantDelay {
			t.Fatalf("precommit delay mismatch for %d: got (%d, %v), want (%d, %v)", seconds, decoded.SSEKeepAlivePrecommitDelaySec, decoded.SSEKeepAlivePrecommitDelay(), wantDelaySec, wantDelay)
		}
	}

	// Default (0) precommit delay inherits interval, and explicit delays up to 600s round-trip (including delay < interval).
	for _, tc := range []struct {
		interval int
		delay    int
		want     time.Duration
	}{
		{interval: 15, delay: 0, want: 15 * time.Second},
		{interval: 15, delay: 1, want: 1 * time.Second},
		{interval: 30, delay: 10, want: 10 * time.Second},
		{interval: 15, delay: 45, want: 45 * time.Second},
		{interval: 15, delay: 600, want: 600 * time.Second},
	} {
		raw, err := encodeRouting(Routing{
			SSEKeepAliveIntervalSec:       tc.interval,
			SSEKeepAlivePrecommit:         true,
			SSEKeepAlivePrecommitDelaySec: tc.delay,
		})
		if err != nil {
			t.Fatalf("encodeRouting(%+v) failed: %v", tc, err)
		}
		decoded, err := decodeRouting(raw)
		if err != nil {
			t.Fatalf("decodeRouting(%+v) failed: %v", tc, err)
		}
		if decoded.SSEKeepAlivePrecommitDelaySec != tc.delay || decoded.SSEKeepAlivePrecommitDelay() != tc.want {
			t.Fatalf("delay mismatch for %+v: got (%d, %v), want (%d, %v)", tc, decoded.SSEKeepAlivePrecommitDelaySec, decoded.SSEKeepAlivePrecommitDelay(), tc.delay, tc.want)
		}
	}

	// Disabled precommit omits delay when saved.
	raw, err := encodeRouting(Routing{
		SSEKeepAliveIntervalSec:       15,
		SSEKeepAlivePrecommit:         false,
		SSEKeepAlivePrecommitDelaySec: 45,
	})
	if err != nil {
		t.Fatalf("encodeRouting disabled precommit failed: %v", err)
	}
	if strings.Contains(string(raw), "sse_keepalive_precommit_delay_sec") {
		t.Fatalf("expected delay to be omitted when precommit is disabled: %s", raw)
	}
	decoded, err := decodeRouting(raw)
	if err != nil {
		t.Fatalf("decodeRouting disabled precommit failed: %v", err)
	}
	if decoded.SSEKeepAlivePrecommitDelaySec != 0 || decoded.SSEKeepAlivePrecommitDelay() != 0 {
		t.Fatalf("expected zero precommit delay when disabled, got (%d, %v)", decoded.SSEKeepAlivePrecommitDelaySec, decoded.SSEKeepAlivePrecommitDelay())
	}

	for _, seconds := range []int{-1, 301} {
		if _, err := encodeRouting(Routing{SSEKeepAliveIntervalSec: seconds}); !errors.Is(err, ErrInvalidRequestProfile) {
			t.Fatalf("expected ErrInvalidRequestProfile for interval %d, got %v", seconds, err)
		}
	}
	for _, tc := range []Routing{
		{SSEKeepAliveIntervalSec: 15, SSEKeepAlivePrecommit: true, SSEKeepAlivePrecommitDelaySec: -1},
		{SSEKeepAliveIntervalSec: 15, SSEKeepAlivePrecommit: true, SSEKeepAlivePrecommitDelaySec: 601},
		{SSEKeepAliveIntervalSec: 15, SSEKeepAlivePrecommit: false, SSEKeepAlivePrecommitDelaySec: -1},
		{SSEKeepAliveIntervalSec: 0, SSEKeepAlivePrecommit: false, SSEKeepAlivePrecommitDelaySec: 601},
	} {
		if _, err := encodeRouting(tc); !errors.Is(err, ErrInvalidRequestProfile) {
			t.Fatalf("expected ErrInvalidRequestProfile for %+v, got %v", tc, err)
		}
	}
}

func TestRoutingUpstreamTimeoutsValidation(t *testing.T) {
	for _, tc := range []Routing{
		{},
		{StreamFirstByteTimeoutSec: 1, StreamIdleTimeoutSec: 1, NonStreamTimeoutSec: 1},
		{StreamFirstByteTimeoutSec: 45, StreamIdleTimeoutSec: 90, NonStreamTimeoutSec: 120},
		{StreamFirstByteTimeoutSec: 3600, StreamIdleTimeoutSec: 3600, NonStreamTimeoutSec: 3600},
	} {
		raw, err := encodeRouting(tc)
		if err != nil {
			t.Fatalf("encodeRouting(%+v) failed: %v", tc, err)
		}
		decoded, err := decodeRouting(raw)
		if err != nil {
			t.Fatalf("decodeRouting(%+v) failed: %v", tc, err)
		}
		if decoded.StreamFirstByteTimeoutSec != tc.StreamFirstByteTimeoutSec ||
			decoded.StreamIdleTimeoutSec != tc.StreamIdleTimeoutSec ||
			decoded.NonStreamTimeoutSec != tc.NonStreamTimeoutSec {
			t.Fatalf("round-trip mismatch: got %+v, want %+v", decoded, tc)
		}
		if decoded.StreamFirstByteTimeout() != time.Duration(tc.StreamFirstByteTimeoutSec)*time.Second ||
			decoded.StreamIdleTimeout() != time.Duration(tc.StreamIdleTimeoutSec)*time.Second ||
			decoded.NonStreamTimeout() != time.Duration(tc.NonStreamTimeoutSec)*time.Second {
			t.Fatalf("duration helpers mismatch for %+v", decoded)
		}
	}

	raw, err := encodeRouting(Routing{})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"stream_first_byte_timeout_sec", "stream_idle_timeout_sec", "non_stream_timeout_sec"} {
		if strings.Contains(string(raw), key) {
			t.Fatalf("expected zero %q to be omitted from JSON: %s", key, raw)
		}
	}

	for _, tc := range []Routing{
		{StreamFirstByteTimeoutSec: -1},
		{StreamFirstByteTimeoutSec: 3601},
		{StreamIdleTimeoutSec: -1},
		{StreamIdleTimeoutSec: 3601},
		{NonStreamTimeoutSec: -1},
		{NonStreamTimeoutSec: 3601},
	} {
		if _, err := encodeRouting(tc); !errors.Is(err, ErrInvalidRequestProfile) {
			t.Fatalf("expected ErrInvalidRequestProfile for %+v, got %v", tc, err)
		}
	}
}

func TestRoutingSaveUpstreamErrorTextRoundTripAndEditMark(t *testing.T) {
	rawDefault, err := encodeRouting(Routing{})
	if err != nil {
		t.Fatalf("encodeRouting default failed: %v", err)
	}
	if strings.Contains(string(rawDefault), "save_upstream_error_text") {
		t.Fatalf("expected false save_upstream_error_text to be omitted, got %s", rawDefault)
	}
	rawEnabled, err := encodeRouting(Routing{SaveUpstreamErrorText: true})
	if err != nil {
		t.Fatalf("encodeRouting enabled failed: %v", err)
	}
	decoded, err := decodeRouting(rawEnabled)
	if err != nil {
		t.Fatalf("decodeRouting enabled failed: %v", err)
	}
	if !decoded.SaveUpstreamErrorText {
		t.Fatalf("expected SaveUpstreamErrorText=true after round-trip, got %+v", decoded)
	}

	ctx := t.Context()
	store, err := Open(ctx, Config{SQLitePath: filepath.Join(t.TempDir(), "upstream_err_text.db")}, ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Initialize(ctx, "admin", []byte("password")); err != nil {
		t.Fatal(err)
	}

	profileID, err := store.CreateRequestProfile(ctx, NewRequestProfile{
		AllowNativePassthrough: true,
		TargetSelection: &NewTargetSelection{
			Upstream:   NewTargetRange{AllowMode: TargetAllowAll},
			Credential: NewTargetRange{AllowMode: TargetAllowAll},
		},
		Routing: Routing{SaveUpstreamErrorText: false},
	})
	if err != nil {
		t.Fatal(err)
	}

	prof, marks, err := store.GetRequestProfileForEdit(ctx, profileID)
	if err != nil {
		t.Fatal(err)
	}
	if prof.Routing.SaveUpstreamErrorText {
		t.Fatal("expected SaveUpstreamErrorText=false initially")
	}

	if _, err := store.UpdateRequestProfile(ctx, profileID, RequestProfileEdit{
		Routing: &FieldEdit[Routing]{
			Baseline: marks.Routing,
			Value:    Routing{SaveUpstreamErrorText: true},
		},
	}); err != nil {
		t.Fatalf("UpdateRequestProfile enable failed: %v", err)
	}

	// Reusing the old baseline must fail with ErrEditBaseline.
	if _, err := store.UpdateRequestProfile(ctx, profileID, RequestProfileEdit{
		Routing: &FieldEdit[Routing]{
			Baseline: marks.Routing,
			Value:    Routing{SaveUpstreamErrorText: false},
		},
	}); !errors.Is(err, ErrEditBaseline) {
		t.Fatalf("expected ErrEditBaseline on stale routing mark, got %v", err)
	}

	prof2, marks2, err := store.GetRequestProfileForEdit(ctx, profileID)
	if err != nil {
		t.Fatal(err)
	}
	if !prof2.Routing.SaveUpstreamErrorText {
		t.Fatal("expected SaveUpstreamErrorText=true after update")
	}
	if _, err := store.UpdateRequestProfile(ctx, profileID, RequestProfileEdit{
		Routing: &FieldEdit[Routing]{
			Baseline: marks2.Routing,
			Value:    Routing{SaveUpstreamErrorText: false},
		},
	}); err != nil {
		t.Fatalf("UpdateRequestProfile disable failed: %v", err)
	}
	prof3, err := store.GetRequestProfile(ctx, profileID)
	if err != nil {
		t.Fatal(err)
	}
	if prof3.Routing.SaveUpstreamErrorText {
		t.Fatal("expected SaveUpstreamErrorText=false after disable")
	}
}

func TestRoutingModelListModeValidationAndDefaults(t *testing.T) {
	if got := (Routing{}).EffectiveModelListMode(); got != ModelListModePublicAndPassthrough {
		t.Fatalf("default EffectiveModelListMode = %q, want %q", got, ModelListModePublicAndPassthrough)
	}

	// Empty mode omits model_list_mode in JSON and decodes cleanly with default effective mode.
	rawEmpty, err := encodeRouting(Routing{})
	if err != nil {
		t.Fatalf("encodeRouting empty failed: %v", err)
	}
	if strings.Contains(string(rawEmpty), "model_list_mode") {
		t.Fatalf("expected empty model_list_mode to be omitted from JSON, got %s", rawEmpty)
	}
	decodedEmpty, err := decodeRouting(rawEmpty)
	if err != nil {
		t.Fatalf("decodeRouting empty failed: %v", err)
	}
	if decodedEmpty.ModelListMode != "" || decodedEmpty.EffectiveModelListMode() != ModelListModePublicAndPassthrough {
		t.Fatalf("unexpected decoded empty routing: %+v", decodedEmpty)
	}

	// Legacy JSON without model_list_mode decodes cleanly.
	decodedLegacy, err := decodeRouting([]byte(`{"allow_retries":true}`))
	if err != nil {
		t.Fatalf("decodeRouting legacy failed: %v", err)
	}
	if decodedLegacy.ModelListMode != "" || decodedLegacy.EffectiveModelListMode() != ModelListModePublicAndPassthrough {
		t.Fatalf("unexpected decoded legacy routing: %+v", decodedLegacy)
	}

	// All explicit valid modes round-trip verbatim (explicit default is preserved).
	for _, mode := range []string{
		ModelListModeDisabled,
		ModelListModePublicOnly,
		ModelListModePublicAndPassthrough,
	} {
		t.Run("valid_"+mode, func(t *testing.T) {
			raw, err := encodeRouting(Routing{ModelListMode: mode})
			if err != nil {
				t.Fatalf("encodeRouting(%q) failed: %v", mode, err)
			}
			var obj map[string]any
			if err := json.Unmarshal(raw, &obj); err != nil {
				t.Fatal(err)
			}
			if obj["model_list_mode"] != mode {
				t.Fatalf("encoded model_list_mode = %#v, want %q", obj["model_list_mode"], mode)
			}
			decoded, err := decodeRouting(raw)
			if err != nil {
				t.Fatalf("decodeRouting(%q) failed: %v", mode, err)
			}
			if decoded.ModelListMode != mode || decoded.EffectiveModelListMode() != mode {
				t.Fatalf("round-trip mismatch for %q: got (%q, effective=%q)", mode, decoded.ModelListMode, decoded.EffectiveModelListMode())
			}
		})
	}

	// Invalid modes are rejected by encodeRouting, decodeRouting, and Store.CreateRequestProfile.
	for _, invalid := range []string{"all", "enabled", "public", "DISABLED", "passthrough_only", " "} {
		if _, err := encodeRouting(Routing{ModelListMode: invalid}); !errors.Is(err, ErrInvalidRequestProfile) {
			t.Fatalf("encodeRouting(%q) error = %v, want ErrInvalidRequestProfile", invalid, err)
		}
		if _, err := decodeRouting([]byte(`{"model_list_mode":` + jsonString(t, invalid) + `}`)); !errors.Is(err, ErrUnverifiedDatabase) {
			t.Fatalf("decodeRouting(%q) error = %v, want ErrUnverifiedDatabase", invalid, err)
		}
	}

	ctx := t.Context()
	store, err := Open(ctx, Config{SQLitePath: filepath.Join(t.TempDir(), "model_list_mode.db")}, ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Initialize(ctx, "admin", []byte("password")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateRequestProfile(ctx, NewRequestProfile{
		AllowNativePassthrough: true,
		TargetSelection: &NewTargetSelection{
			Upstream:   NewTargetRange{AllowMode: TargetAllowAll},
			Credential: NewTargetRange{AllowMode: TargetAllowAll},
		},
		Routing: Routing{ModelListMode: "bogus_mode"},
	}); !errors.Is(err, ErrInvalidRequestProfile) {
		t.Fatalf("CreateRequestProfile invalid model_list_mode error = %v, want ErrInvalidRequestProfile", err)
	}
}

func jsonString(t *testing.T, s string) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
