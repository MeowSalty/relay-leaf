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
	t.Run("valid configurations normalize cleanly", func(t *testing.T) {
		for _, tc := range []struct {
			name            string
			routing         Routing
			wantMode        string
			wantEffective   string
			wantMaxAttempts int
			wantDelayMs     int
		}{
			{
				name: "default empty",
				routing: Routing{
					AllowRetries:     true,
					FailoverStatuses: []int{429, 503},
				},
				wantMode:      "",
				wantEffective: RetryModeFailoverOnly,
			},
			{
				name: "explicit failover_only clears subfields",
				routing: Routing{
					AllowRetries:           true,
					RetryMode:              RetryModeFailoverOnly,
					SameTargetMaxAttempts:  3,
					SameTargetRetryDelayMs: 500,
				},
				wantMode:      "",
				wantEffective: RetryModeFailoverOnly,
			},
			{
				name: "explicit failover_first boundary min",
				routing: Routing{
					AllowRetries:           true,
					MaxAttempts:            4,
					RetryMode:              RetryModeFailoverFirst,
					SameTargetMaxAttempts:  1,
					SameTargetRetryDelayMs: 0,
				},
				wantMode:        RetryModeFailoverFirst,
				wantEffective:   RetryModeFailoverFirst,
				wantMaxAttempts: 1,
				wantDelayMs:     0,
			},
			{
				name: "explicit same_target_first boundary max",
				routing: Routing{
					AllowRetries:           true,
					MaxAttempts:            32,
					RetryMode:              RetryModeSameTargetFirst,
					SameTargetMaxAttempts:  32,
					SameTargetRetryDelayMs: 30000,
				},
				wantMode:        RetryModeSameTargetFirst,
				wantEffective:   RetryModeSameTargetFirst,
				wantMaxAttempts: 32,
				wantDelayMs:     30000,
			},
			{
				name: "explicit same_target_only with zero per-target limit",
				routing: Routing{
					AllowRetries:           true,
					MaxAttempts:            5,
					RetryMode:              RetryModeSameTargetOnly,
					SameTargetMaxAttempts:  0,
					SameTargetRetryDelayMs: 1200,
				},
				wantMode:        RetryModeSameTargetOnly,
				wantEffective:   RetryModeSameTargetOnly,
				wantMaxAttempts: 0,
				wantDelayMs:     1200,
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
				if decoded.RetryMode != tc.wantMode ||
					decoded.EffectiveRetryMode() != tc.wantEffective ||
					decoded.SameTargetMaxAttempts != tc.wantMaxAttempts ||
					decoded.SameTargetRetryDelayMs != tc.wantDelayMs {
					t.Fatalf("normalized mismatch: got %+v (effective=%q), want mode=%q effective=%q max=%d delay=%d",
						decoded, decoded.EffectiveRetryMode(), tc.wantMode, tc.wantEffective, tc.wantMaxAttempts, tc.wantDelayMs)
				}
				raw2, err := encodeRouting(decoded)
				if err != nil {
					t.Fatalf("re-encode failed: %v", err)
				}
				if string(raw) != string(raw2) {
					t.Fatalf("encodeRouting not idempotent:\nfirst:  %s\nsecond: %s", raw, raw2)
				}
			})
		}
	})

	t.Run("failover_only omits retry_mode and clears subfields", func(t *testing.T) {
		for _, routing := range []Routing{
			{
				AllowRetries:           true,
				SameTargetMaxAttempts:  2,
				SameTargetRetryDelayMs: 500,
			},
			{
				AllowRetries:           true,
				RetryMode:              RetryModeFailoverOnly,
				SameTargetMaxAttempts:  2,
				SameTargetRetryDelayMs: 500,
			},
		} {
			raw, err := encodeRouting(routing)
			if err != nil {
				t.Fatalf("encodeRouting failed: %v", err)
			}
			var obj map[string]any
			if err := json.Unmarshal(raw, &obj); err != nil {
				t.Fatal(err)
			}
			for _, key := range []string{"retry_mode", "same_target_max_attempts", "same_target_retry_delay_ms"} {
				if _, exists := obj[key]; exists {
					t.Fatalf("expected %q to be omitted for failover_only, got %s", key, raw)
				}
			}
		}
	})

	t.Run("failover transport errors deduplicate without mutating input", func(t *testing.T) {
		origTransport := []string{"timeout", "connect", "timeout", "response"}
		origDup := []string{"write", "timeout", "write"}
		raw, err := encodeRouting(Routing{
			AllowRetries:                     true,
			FailoverTransportErrors:          origTransport,
			FailoverDuplicateTransportErrors: origDup,
		})
		if err != nil {
			t.Fatalf("encodeRouting failed: %v", err)
		}
		if len(origTransport) != 4 || origTransport[2] != "timeout" {
			t.Fatalf("input FailoverTransportErrors mutated: %v", origTransport)
		}
		if len(origDup) != 3 || origDup[2] != "write" {
			t.Fatalf("input FailoverDuplicateTransportErrors mutated: %v", origDup)
		}
		decoded, err := decodeRouting(raw)
		if err != nil {
			t.Fatalf("decodeRouting failed: %v", err)
		}
		wantTransport := []string{"timeout", "connect", "response"}
		wantDup := []string{"write", "timeout"}
		if len(decoded.FailoverTransportErrors) != len(wantTransport) || decoded.FailoverTransportErrors[0] != "timeout" || decoded.FailoverTransportErrors[1] != "connect" || decoded.FailoverTransportErrors[2] != "response" {
			t.Fatalf("FailoverTransportErrors = %v, want %v", decoded.FailoverTransportErrors, wantTransport)
		}
		if len(decoded.FailoverDuplicateTransportErrors) != len(wantDup) || decoded.FailoverDuplicateTransportErrors[0] != "write" || decoded.FailoverDuplicateTransportErrors[1] != "timeout" {
			t.Fatalf("FailoverDuplicateTransportErrors = %v, want %v", decoded.FailoverDuplicateTransportErrors, wantDup)
		}
	})

	t.Run("invalid configurations rejected", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			routing Routing
		}{
			{name: "retry_mode invalid", routing: Routing{RetryMode: "always"}},
			{name: "retry_mode uppercase invalid", routing: Routing{RetryMode: "FAILOVER_ONLY"}},
			{name: "retry_mode whitespace invalid", routing: Routing{RetryMode: " "}},
			{name: "same_target_max_attempts negative", routing: Routing{RetryMode: RetryModeSameTargetOnly, SameTargetMaxAttempts: -1}},
			{name: "same_target_max_attempts too large", routing: Routing{RetryMode: RetryModeSameTargetOnly, SameTargetMaxAttempts: 33}},
			{name: "same_target_max_attempts too large even when failover_only", routing: Routing{RetryMode: RetryModeFailoverOnly, SameTargetMaxAttempts: 33}},
			{name: "same_target_max_attempts too large even when default empty", routing: Routing{SameTargetMaxAttempts: 33}},
			{name: "same_target_retry_delay_ms negative", routing: Routing{RetryMode: RetryModeSameTargetFirst, SameTargetRetryDelayMs: -1}},
			{name: "same_target_retry_delay_ms too large", routing: Routing{RetryMode: RetryModeSameTargetFirst, SameTargetRetryDelayMs: 30001}},
			{name: "same_target_retry_delay_ms too large even when failover_only", routing: Routing{RetryMode: RetryModeFailoverOnly, SameTargetRetryDelayMs: 30001}},
			{name: "failover_transport_errors invalid", routing: Routing{FailoverTransportErrors: []string{"dns"}}},
			{name: "failover_duplicate_transport_errors invalid", routing: Routing{FailoverDuplicateTransportErrors: []string{"dns"}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if _, err := encodeRouting(tc.routing); !errors.Is(err, ErrInvalidRequestProfile) {
					t.Fatalf("expected ErrInvalidRequestProfile, got %v", err)
				}
			})
		}
		if _, err := decodeRouting([]byte(`{"retry_mode":"always"}`)); !errors.Is(err, ErrUnverifiedDatabase) {
			t.Fatalf("decodeRouting invalid retry_mode error = %v, want ErrUnverifiedDatabase", err)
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
		NativePassthroughMode: NativePassthroughAny,
		TargetSelection: &NewTargetSelection{
			Upstream:   NewTargetRange{AllowMode: TargetAllowAll},
			Credential: NewTargetRange{AllowMode: TargetAllowAll},
		},
		Routing: Routing{
			AllowRetries:           true,
			RetryMode:              RetryModeSameTargetOnly,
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
		NativePassthroughMode: NativePassthroughAny,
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

	// Omitted optional field model_list_mode decodes cleanly to default behavior.
	decodedOmitted, err := decodeRouting([]byte(`{"allow_retries":true}`))
	if err != nil {
		t.Fatalf("decodeRouting omitted model_list_mode failed: %v", err)
	}
	if decodedOmitted.ModelListMode != "" || decodedOmitted.EffectiveModelListMode() != ModelListModePublicAndPassthrough {
		t.Fatalf("unexpected decoded routing: %+v", decodedOmitted)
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
		NativePassthroughMode: NativePassthroughAny,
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

func intPtr(v int) *int { return &v }

func TestRoutingRetryRulesValidationAndNormalization(t *testing.T) {
	t.Run("valid rules normalize idempotently without mutating input", func(t *testing.T) {
		origStatuses := []int{503, 429, 503, 500}
		origTransport := []string{"timeout", "connect", "timeout", "response"}
		origStream := []string{StreamErrorServerError, StreamErrorRateLimitExceeded, StreamErrorServerError}
		routing := Routing{
			AllowRetries:           true,
			MaxAttempts:            6,
			RetryMode:              RetryModeFailoverFirst,
			SameTargetMaxAttempts:  2,
			SameTargetRetryDelayMs: 500,
			FailoverStreamErrors:   origStream,
			RetryRules: []RetryRule{
				{
					Statuses:               origStatuses,
					TransportErrors:        origTransport,
					StreamErrors:           origStream,
					Mode:                   RetryModeSameTargetFirst,
					SameTargetMaxAttempts:  4,
					SameTargetRetryDelayMs: intPtr(0),
				},
				{
					Statuses: []int{502},
					Mode:     RetryModeFailoverOnly,
				},
				{
					TransportErrors:        []string{"write", "other"},
					Mode:                   RetryModeSameTargetOnly,
					SameTargetRetryDelayMs: intPtr(30000),
				},
				{
					Statuses: []int{408},
					Mode:     RetryModeFailoverFirst,
				},
			},
		}

		raw1, err := encodeRouting(routing)
		if err != nil {
			t.Fatalf("encodeRouting failed: %v", err)
		}
		// Caller's input slices must not have been mutated.
		if origStatuses[0] != 503 || len(origStatuses) != 4 {
			t.Fatalf("input Statuses mutated: %v", origStatuses)
		}
		if len(origTransport) != 4 || origTransport[2] != "timeout" {
			t.Fatalf("input TransportErrors mutated: %v", origTransport)
		}
		if len(origStream) != 3 || origStream[0] != StreamErrorServerError {
			t.Fatalf("input StreamErrors mutated: %v", origStream)
		}

		// Explicit delay_ms: 0 must be present in JSON; omitted nil must not.
		if !strings.Contains(string(raw1), `"same_target_retry_delay_ms":0`) {
			t.Fatalf("expected explicit 0 delay to serialize in JSON, got %s", raw1)
		}

		decoded, err := decodeRouting(raw1)
		if err != nil {
			t.Fatalf("decodeRouting failed: %v", err)
		}
		raw2, err := encodeRouting(decoded)
		if err != nil {
			t.Fatalf("re-encode failed: %v", err)
		}
		if string(raw1) != string(raw2) {
			t.Fatalf("encodeRouting not idempotent:\nfirst:  %s\nsecond: %s", raw1, raw2)
		}

		if len(decoded.RetryRules) != 4 {
			t.Fatalf("decoded rules len = %d, want 4", len(decoded.RetryRules))
		}
		r0 := decoded.RetryRules[0]
		if len(r0.StreamErrors) != 2 || r0.StreamErrors[0] != StreamErrorRateLimitExceeded || r0.StreamErrors[1] != StreamErrorServerError ||
			len(decoded.FailoverStreamErrors) != 2 || !decoded.StreamRetriesEnabled() {
			t.Fatalf("stream error configuration did not round-trip: %+v", decoded)
		}
		if len(r0.Statuses) != 3 || r0.Statuses[0] != 429 || r0.Statuses[1] != 500 || r0.Statuses[2] != 503 {
			t.Fatalf("rule 0 statuses = %v, want [429 500 503]", r0.Statuses)
		}
		if len(r0.TransportErrors) != 3 || r0.TransportErrors[0] != "timeout" || r0.TransportErrors[1] != "connect" || r0.TransportErrors[2] != "response" {
			t.Fatalf("rule 0 transport_errors = %v, want [timeout connect response]", r0.TransportErrors)
		}
		if r0.SameTargetRetryDelayMs == nil || *r0.SameTargetRetryDelayMs != 0 {
			t.Fatalf("rule 0 delay = %v, want *0", r0.SameTargetRetryDelayMs)
		}
		if decoded.RetryRules[3].SameTargetRetryDelayMs != nil {
			t.Fatalf("rule 3 omitted delay = %v, want nil", decoded.RetryRules[3].SameTargetRetryDelayMs)
		}

		// Effective helpers: explicit 0 overrides top-level 500; nil inherits top-level 500.
		if got := decoded.EffectiveSameTargetRetryDelayMs(r0); got != 0 {
			t.Fatalf("EffectiveSameTargetRetryDelayMs(explicit 0) = %d, want 0", got)
		}
		if got := decoded.EffectiveSameTargetRetryDelayMs(decoded.RetryRules[3]); got != 500 {
			t.Fatalf("EffectiveSameTargetRetryDelayMs(nil) = %d, want 500", got)
		}
		if got := decoded.EffectiveSameTargetMaxAttempts(r0); got != 4 {
			t.Fatalf("EffectiveSameTargetMaxAttempts(4, max=6) = %d, want 4", got)
		}
		if got := decoded.EffectiveSameTargetMaxAttempts(decoded.RetryRules[3]); got != 2 {
			t.Fatalf("EffectiveSameTargetMaxAttempts(0, top=2) = %d, want 2", got)
		}
		clamped := Routing{MaxAttempts: 3}
		if got := clamped.EffectiveSameTargetMaxAttempts(RetryRule{SameTargetMaxAttempts: 10}); got != 3 {
			t.Fatalf("EffectiveSameTargetMaxAttempts clamped = %d, want 3", got)
		}
	})

	t.Run("max 16 rules allowed and preserved when failover_only or allow_retries is false", func(t *testing.T) {
		rules := make([]RetryRule, maxRetryRules)
		for i := range rules {
			rules[i] = RetryRule{
				Statuses:               []int{400 + i},
				Mode:                   RetryModeSameTargetOnly,
				SameTargetMaxAttempts:  2,
				SameTargetRetryDelayMs: intPtr(100),
			}
		}
		raw, err := encodeRouting(Routing{
			AllowRetries:           false,
			RetryMode:              RetryModeFailoverOnly,
			SameTargetMaxAttempts:  2,
			SameTargetRetryDelayMs: 500,
			RetryRules:             rules,
		})
		if err != nil {
			t.Fatalf("encodeRouting 16 rules failed: %v", err)
		}
		decoded, err := decodeRouting(raw)
		if err != nil {
			t.Fatalf("decodeRouting 16 rules failed: %v", err)
		}
		if len(decoded.RetryRules) != maxRetryRules {
			t.Fatalf("expected %d rules preserved, got %d", maxRetryRules, len(decoded.RetryRules))
		}
		if decoded.RetryMode != "" || decoded.SameTargetMaxAttempts != 0 || decoded.SameTargetRetryDelayMs != 0 {
			t.Fatalf("expected top-level same-target fields cleared, got %+v", decoded)
		}
		if decoded.RetryRules[0].SameTargetMaxAttempts != 2 || decoded.RetryRules[0].SameTargetRetryDelayMs == nil || *decoded.RetryRules[0].SameTargetRetryDelayMs != 100 {
			t.Fatalf("rule overrides were cleared unexpectedly: %+v", decoded.RetryRules[0])
		}
	})

	t.Run("invalid retry rules rejected", func(t *testing.T) {
		tooMany := make([]RetryRule, maxRetryRules+1)
		for i := range tooMany {
			tooMany[i] = RetryRule{Statuses: []int{429}, Mode: RetryModeFailoverOnly}
		}
		cases := []struct {
			name    string
			routing Routing
		}{
			{name: "17 rules exceeds max", routing: Routing{RetryRules: tooMany}},
			{name: "empty match", routing: Routing{RetryRules: []RetryRule{{Mode: RetryModeFailoverOnly}}}},
			{name: "status below 400", routing: Routing{RetryRules: []RetryRule{{Statuses: []int{399}, Mode: RetryModeFailoverOnly}}}},
			{name: "status above 599", routing: Routing{RetryRules: []RetryRule{{Statuses: []int{600}, Mode: RetryModeFailoverOnly}}}},
			{name: "invalid transport error", routing: Routing{RetryRules: []RetryRule{{TransportErrors: []string{"dns"}, Mode: RetryModeFailoverOnly}}}},
			{name: "empty mode", routing: Routing{RetryRules: []RetryRule{{Statuses: []int{429}}}}},
			{name: "unknown mode", routing: Routing{RetryRules: []RetryRule{{Statuses: []int{429}, Mode: "always"}}}},
			{name: "same_target_max_attempts negative", routing: Routing{RetryRules: []RetryRule{{Statuses: []int{429}, Mode: RetryModeSameTargetOnly, SameTargetMaxAttempts: -1}}}},
			{name: "same_target_max_attempts > 32", routing: Routing{RetryRules: []RetryRule{{Statuses: []int{429}, Mode: RetryModeSameTargetOnly, SameTargetMaxAttempts: 33}}}},
			{name: "same_target_retry_delay_ms negative", routing: Routing{RetryRules: []RetryRule{{Statuses: []int{429}, Mode: RetryModeSameTargetOnly, SameTargetRetryDelayMs: intPtr(-1)}}}},
			{name: "same_target_retry_delay_ms > 30000", routing: Routing{RetryRules: []RetryRule{{Statuses: []int{429}, Mode: RetryModeSameTargetOnly, SameTargetRetryDelayMs: intPtr(30001)}}}},
			{name: "failover_only with max attempts", routing: Routing{RetryRules: []RetryRule{{Statuses: []int{502}, Mode: RetryModeFailoverOnly, SameTargetMaxAttempts: 2}}}},
			{name: "failover_only with non-zero delay", routing: Routing{RetryRules: []RetryRule{{Statuses: []int{502}, Mode: RetryModeFailoverOnly, SameTargetRetryDelayMs: intPtr(100)}}}},
			{name: "failover_only with explicit zero delay", routing: Routing{RetryRules: []RetryRule{{Statuses: []int{502}, Mode: RetryModeFailoverOnly, SameTargetRetryDelayMs: intPtr(0)}}}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if _, err := encodeRouting(tc.routing); !errors.Is(err, ErrInvalidRequestProfile) {
					t.Fatalf("encodeRouting returned %v, want ErrInvalidRequestProfile", err)
				}
			})
		}

		// decodeRouting rejects invalid stored JSON with ErrUnverifiedDatabase.
		badRaw := []byte(`{"retry_rules":[{"statuses":[502],"mode":"failover_only","same_target_retry_delay_ms":0}]}`)
		if _, err := decodeRouting(badRaw); !errors.Is(err, ErrUnverifiedDatabase) {
			t.Fatalf("decodeRouting returned %v, want ErrUnverifiedDatabase", err)
		}
	})

	t.Run("store create and edit mark round-trip", func(t *testing.T) {
		ctx := t.Context()
		store, err := Open(ctx, Config{SQLitePath: filepath.Join(t.TempDir(), "retry_rules.db")}, ReadWriteCreate)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = store.Close() })
		if err := store.Initialize(ctx, "admin", []byte("password")); err != nil {
			t.Fatal(err)
		}
		profileID, err := store.CreateRequestProfile(ctx, NewRequestProfile{
			NativePassthroughMode: NativePassthroughAny,
			TargetSelection: &NewTargetSelection{
				Upstream:   NewTargetRange{AllowMode: TargetAllowAll},
				Credential: NewTargetRange{AllowMode: TargetAllowAll},
			},
			Routing: Routing{
				AllowRetries: true,
				RetryRules: []RetryRule{
					{Statuses: []int{503, 429}, Mode: RetryModeSameTargetOnly, SameTargetRetryDelayMs: intPtr(0)},
				},
			},
		})
		if err != nil {
			t.Fatalf("CreateRequestProfile failed: %v", err)
		}
		prof, marks, err := store.GetRequestProfileForEdit(ctx, profileID)
		if err != nil {
			t.Fatal(err)
		}
		if len(prof.Routing.RetryRules) != 1 || prof.Routing.RetryRules[0].Statuses[0] != 429 ||
			prof.Routing.RetryRules[0].SameTargetRetryDelayMs == nil || *prof.Routing.RetryRules[0].SameTargetRetryDelayMs != 0 {
			t.Fatalf("unexpected stored retry_rules: %+v", prof.Routing.RetryRules)
		}
		if _, err := store.UpdateRequestProfile(ctx, profileID, RequestProfileEdit{
			Routing: &FieldEdit[Routing]{
				Baseline: marks.Routing,
				Value: Routing{
					AllowRetries: true,
					RetryRules: []RetryRule{
						{TransportErrors: []string{"timeout"}, Mode: RetryModeFailoverFirst},
					},
				},
			},
		}); err != nil {
			t.Fatalf("UpdateRequestProfile failed: %v", err)
		}
		updated, err := store.GetRequestProfile(ctx, profileID)
		if err != nil {
			t.Fatal(err)
		}
		if len(updated.Routing.RetryRules) != 1 || updated.Routing.RetryRules[0].Mode != RetryModeFailoverFirst || updated.Routing.RetryRules[0].SameTargetRetryDelayMs != nil {
			t.Fatalf("unexpected updated retry_rules: %+v", updated.Routing.RetryRules)
		}
	})
}

func TestRoutingCapacityWaitValidationAndNormalization(t *testing.T) {
	t.Run("default and reject normalize and omit fields", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			routing Routing
		}{
			{name: "empty default", routing: Routing{}},
			{name: "empty mode clears positive subfields", routing: Routing{CapacityWaitTimeoutMs: 5000, CapacityWaitMaxQueue: 10}},
			{name: "explicit reject clears subfields", routing: Routing{CapacityWaitMode: CapacityWaitModeReject, CapacityWaitTimeoutMs: 5000, CapacityWaitMaxQueue: 10}},
			{name: "explicit reject with zero subfields", routing: Routing{CapacityWaitMode: CapacityWaitModeReject}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				raw, err := encodeRouting(tc.routing)
				if err != nil {
					t.Fatalf("encodeRouting failed: %v", err)
				}
				var obj map[string]any
				if err := json.Unmarshal(raw, &obj); err != nil {
					t.Fatal(err)
				}
				for _, key := range []string{"capacity_wait_mode", "capacity_wait_timeout_ms", "capacity_wait_max_queue"} {
					if _, exists := obj[key]; exists {
						t.Fatalf("expected %q to be omitted for reject mode, got %s", key, raw)
					}
				}
				decoded, err := decodeRouting(raw)
				if err != nil {
					t.Fatalf("decodeRouting failed: %v", err)
				}
				if decoded.CapacityWaitMode != "" || decoded.EffectiveCapacityWaitMode() != CapacityWaitModeReject ||
					decoded.CapacityWaitTimeoutMs != 0 || decoded.CapacityWaitTimeout() != 0 ||
					decoded.CapacityWaitMaxQueue != 0 {
					t.Fatalf("unexpected normalized reject routing: %+v (effective=%q)", decoded, decoded.EffectiveCapacityWaitMode())
				}
			})
		}
	})

	t.Run("valid waiting modes and boundaries round-trip idempotently", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			routing   Routing
			wantMode  string
			wantMs    int
			wantQueue int
		}{
			{
				name: "wait_when_exhausted min boundaries",
				routing: Routing{
					CapacityWaitMode:      CapacityWaitModeWaitWhenExhausted,
					CapacityWaitTimeoutMs: 1,
					CapacityWaitMaxQueue:  1,
				},
				wantMode:  CapacityWaitModeWaitWhenExhausted,
				wantMs:    1,
				wantQueue: 1,
			},
			{
				name: "wait_when_exhausted max boundaries",
				routing: Routing{
					CapacityWaitMode:      CapacityWaitModeWaitWhenExhausted,
					CapacityWaitTimeoutMs: MaxCapacityWaitTimeoutMs,
					CapacityWaitMaxQueue:  MaxCapacityWaitQueue,
				},
				wantMode:  CapacityWaitModeWaitWhenExhausted,
				wantMs:    300000,
				wantQueue: 1000,
			},
			{
				name: "wait_highest_priority typical",
				routing: Routing{
					Selection:             "priority",
					CapacityWaitMode:      CapacityWaitModeWaitHighestPriority,
					CapacityWaitTimeoutMs: 2500,
					CapacityWaitMaxQueue:  32,
				},
				wantMode:  CapacityWaitModeWaitHighestPriority,
				wantMs:    2500,
				wantQueue: 32,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				raw1, err := encodeRouting(tc.routing)
				if err != nil {
					t.Fatalf("encodeRouting failed: %v", err)
				}
				decoded, err := decodeRouting(raw1)
				if err != nil {
					t.Fatalf("decodeRouting failed: %v", err)
				}
				if decoded.CapacityWaitMode != tc.wantMode ||
					decoded.EffectiveCapacityWaitMode() != tc.wantMode ||
					decoded.CapacityWaitTimeoutMs != tc.wantMs ||
					decoded.CapacityWaitTimeout() != time.Duration(tc.wantMs)*time.Millisecond ||
					decoded.CapacityWaitMaxQueue != tc.wantQueue {
					t.Fatalf("round-trip mismatch: got %+v", decoded)
				}
				raw2, err := encodeRouting(decoded)
				if err != nil {
					t.Fatalf("re-encode failed: %v", err)
				}
				if string(raw1) != string(raw2) {
					t.Fatalf("encodeRouting not idempotent:\nfirst:  %s\nsecond: %s", raw1, raw2)
				}
			})
		}
	})

	t.Run("invalid values return FieldInputError wrapping ErrInvalidRequestProfile", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			routing   Routing
			wantField string
		}{
			{
				name:      "unknown mode",
				routing:   Routing{CapacityWaitMode: "always", CapacityWaitTimeoutMs: 1000, CapacityWaitMaxQueue: 10},
				wantField: "routing.capacity_wait_mode",
			},
			{
				name:      "uppercase mode",
				routing:   Routing{CapacityWaitMode: "REJECT"},
				wantField: "routing.capacity_wait_mode",
			},
			{
				name:      "negative timeout with reject",
				routing:   Routing{CapacityWaitMode: CapacityWaitModeReject, CapacityWaitTimeoutMs: -1},
				wantField: "routing.capacity_wait_timeout_ms",
			},
			{
				name:      "timeout over max with reject",
				routing:   Routing{CapacityWaitMode: CapacityWaitModeReject, CapacityWaitTimeoutMs: MaxCapacityWaitTimeoutMs + 1},
				wantField: "routing.capacity_wait_timeout_ms",
			},
			{
				name:      "timeout zero when wait_when_exhausted",
				routing:   Routing{CapacityWaitMode: CapacityWaitModeWaitWhenExhausted, CapacityWaitTimeoutMs: 0, CapacityWaitMaxQueue: 10},
				wantField: "routing.capacity_wait_timeout_ms",
			},
			{
				name:      "timeout over max when wait_highest_priority",
				routing:   Routing{CapacityWaitMode: CapacityWaitModeWaitHighestPriority, CapacityWaitTimeoutMs: MaxCapacityWaitTimeoutMs + 1, CapacityWaitMaxQueue: 10},
				wantField: "routing.capacity_wait_timeout_ms",
			},
			{
				name:      "negative max_queue with reject",
				routing:   Routing{CapacityWaitMode: CapacityWaitModeReject, CapacityWaitMaxQueue: -1},
				wantField: "routing.capacity_wait_max_queue",
			},
			{
				name:      "max_queue over max with reject",
				routing:   Routing{CapacityWaitMode: CapacityWaitModeReject, CapacityWaitMaxQueue: MaxCapacityWaitQueue + 1},
				wantField: "routing.capacity_wait_max_queue",
			},
			{
				name:      "max_queue zero when wait_when_exhausted",
				routing:   Routing{CapacityWaitMode: CapacityWaitModeWaitWhenExhausted, CapacityWaitTimeoutMs: 1000, CapacityWaitMaxQueue: 0},
				wantField: "routing.capacity_wait_max_queue",
			},
			{
				name:      "max_queue over max when wait_highest_priority",
				routing:   Routing{CapacityWaitMode: CapacityWaitModeWaitHighestPriority, CapacityWaitTimeoutMs: 1000, CapacityWaitMaxQueue: MaxCapacityWaitQueue + 1},
				wantField: "routing.capacity_wait_max_queue",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, err := encodeRouting(tc.routing)
				if !errors.Is(err, ErrInvalidRequestProfile) {
					t.Fatalf("error = %v, want ErrInvalidRequestProfile", err)
				}
				var fieldErr *FieldInputError
				if !errors.As(err, &fieldErr) || fieldErr.Field != tc.wantField {
					t.Fatalf("FieldInputError = %#v, want field %q", fieldErr, tc.wantField)
				}
			})
		}

		if _, err := decodeRouting([]byte(`{"capacity_wait_mode":"wait_when_exhausted","capacity_wait_timeout_ms":0,"capacity_wait_max_queue":5}`)); !errors.Is(err, ErrUnverifiedDatabase) {
			t.Fatalf("decodeRouting invalid error = %v, want ErrUnverifiedDatabase", err)
		}
	})
}
