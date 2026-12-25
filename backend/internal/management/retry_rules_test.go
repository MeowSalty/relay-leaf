package management

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
)

func TestProfileRetryRulesRoundTripAndValidation(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "retry_rules.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Initialize(ctx, "admin", []byte("fixture-password")); err != nil {
		t.Fatal(err)
	}
	runtime := gateway.NewRuntime(store)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	admin := New(store, runtime)

	login := adminCall(admin, http.MethodPost, "/session", `{"username":"admin","password":"fixture-password"}`, nil)
	if login.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", login.Code, login.Body)
	}
	cookie := login.Result().Cookies()[0]

	// POST invalid retry_rules -> 400 invalid_input
	for _, tc := range []struct {
		name    string
		routing string
	}{
		{
			name:    "failover_only with explicit zero delay",
			routing: `{"allow_retries":true,"retry_rules":[{"statuses":[502],"mode":"failover_only","same_target_retry_delay_ms":0}]}`,
		},
		{
			name:    "empty matcher",
			routing: `{"allow_retries":true,"retry_rules":[{"mode":"same_target_only"}]}`,
		},
		{
			name:    "invalid status 200",
			routing: `{"allow_retries":true,"retry_rules":[{"statuses":[200],"mode":"same_target_only"}]}`,
		},
		{
			name:    "invalid mode",
			routing: `{"allow_retries":true,"retry_rules":[{"statuses":[429],"mode":"bogus"}]}`,
		},
		{
			name:    "unknown default stream error",
			routing: `{"allow_retries":true,"failover_stream_errors":["custom_error"]}`,
		},
		{
			name:    "unknown rule stream error",
			routing: `{"allow_retries":true,"retry_rules":[{"stream_errors":["invalid_prompt"],"mode":"failover_only"}]}`,
		},
	} {
		t.Run("post_invalid_"+tc.name, func(t *testing.T) {
			body := `{
				"native_passthrough_mode": "any",
				"target_selection": {
					"upstream": {"allow_mode": "all", "allow": [], "exclude": []},
					"credential": {"allow_mode": "all", "allow": [], "exclude": []}
				},
				"routing": ` + tc.routing + `
			}`
			res := adminCall(admin, http.MethodPost, "/request-profiles", body, cookie)
			if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"invalid_input"`) {
				t.Fatalf("expected 400 invalid_input, got %d %s", res.Code, res.Body)
			}
		})
	}

	// POST valid retry_rules (with failover_only default, unsorted duplicate statuses, explicit 0 delay & omitted delay)
	createBody := `{
		"display_name": "Retry Rules Profile",
		"native_passthrough_mode": "any",
		"target_selection": {
			"upstream": {"allow_mode": "all", "allow": [], "exclude": []},
			"credential": {"allow_mode": "all", "allow": [], "exclude": []}
		},
		"routing": {
			"allow_retries": true,
			"max_attempts": 5,
			"retry_mode": "failover_only",
			"failover_stream_errors": ["server_error", "rate_limit_exceeded", "server_error"],
			"retry_rules": [
				{
					"statuses": [503, 429, 503],
					"mode": "same_target_first",
					"same_target_max_attempts": 2,
					"same_target_retry_delay_ms": 0
				},
				{
					"transport_errors": ["timeout", "connect", "timeout"],
					"mode": "failover_only"
				},
				{
					"stream_errors": ["server_error", "server_error"],
					"mode": "failover_only"
				}
			]
		}
	}`
	created := adminCall(admin, http.MethodPost, "/request-profiles", createBody, cookie)
	if created.Code != http.StatusCreated {
		t.Fatalf("create profile failed: %d %s", created.Code, created.Body)
	}
	var createOut struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &createOut); err != nil || createOut.ID == "" {
		t.Fatalf("decode created id failed: %v %s", err, created.Body)
	}

	// GET verifies normalized round-trip
	detail := adminCall(admin, http.MethodGet, "/request-profiles/"+createOut.ID, "", cookie)
	if detail.Code != http.StatusOK {
		t.Fatalf("get profile failed: %d %s", detail.Code, detail.Body)
	}
	var detailOut struct {
		Item struct {
			Routing database.Routing `json:"routing"`
		} `json:"item"`
		Marks map[string]any `json:"marks"`
	}
	if err := json.Unmarshal(detail.Body.Bytes(), &detailOut); err != nil {
		t.Fatal(err)
	}
	rules := detailOut.Item.Routing.RetryRules
	if len(rules) != 3 {
		t.Fatalf("expected 3 retry_rules, got %+v", rules)
	}
	if len(detailOut.Item.Routing.FailoverStreamErrors) != 2 || detailOut.Item.Routing.FailoverStreamErrors[0] != database.StreamErrorRateLimitExceeded ||
		len(rules[2].StreamErrors) != 1 || rules[2].StreamErrors[0] != database.StreamErrorServerError {
		t.Fatalf("unexpected stream error configuration: %+v", detailOut.Item.Routing)
	}
	if len(rules[0].Statuses) != 2 || rules[0].Statuses[0] != 429 || rules[0].Statuses[1] != 503 ||
		rules[0].Mode != database.RetryModeSameTargetFirst || rules[0].SameTargetMaxAttempts != 2 ||
		rules[0].SameTargetRetryDelayMs == nil || *rules[0].SameTargetRetryDelayMs != 0 {
		t.Fatalf("unexpected rule 0: %+v", rules[0])
	}
	if len(rules[1].TransportErrors) != 2 || rules[1].TransportErrors[0] != "timeout" || rules[1].TransportErrors[1] != "connect" ||
		rules[1].Mode != database.RetryModeFailoverOnly || rules[1].SameTargetRetryDelayMs != nil {
		t.Fatalf("unexpected rule 1: %+v", rules[1])
	}

	// PATCH valid update
	patchPayload, _ := json.Marshal(map[string]any{
		"routing": map[string]any{
			"baseline": detailOut.Marks["routing"],
			"value": map[string]any{
				"allow_retries": true,
				"retry_rules": []map[string]any{
					{
						"stream_errors":              []string{database.StreamErrorRateLimitExceeded},
						"mode":                       "same_target_only",
						"same_target_max_attempts":   3,
						"same_target_retry_delay_ms": 2500,
					},
				},
			},
		},
	})
	patched := adminCall(admin, http.MethodPatch, "/request-profiles/"+createOut.ID, string(patchPayload), cookie)
	if patched.Code != http.StatusOK {
		t.Fatalf("patch profile failed: %d %s", patched.Code, patched.Body)
	}

	detail2 := adminCall(admin, http.MethodGet, "/request-profiles/"+createOut.ID, "", cookie)
	if detail2.Code != http.StatusOK {
		t.Fatalf("get patched profile failed: %d %s", detail2.Code, detail2.Body)
	}
	var detailOut2 struct {
		Item struct {
			Routing database.Routing `json:"routing"`
		} `json:"item"`
		Marks map[string]any `json:"marks"`
	}
	if err := json.Unmarshal(detail2.Body.Bytes(), &detailOut2); err != nil {
		t.Fatal(err)
	}
	if len(detailOut2.Item.Routing.RetryRules) != 1 ||
		len(detailOut2.Item.Routing.RetryRules[0].StreamErrors) != 1 || detailOut2.Item.Routing.RetryRules[0].StreamErrors[0] != database.StreamErrorRateLimitExceeded ||
		detailOut2.Item.Routing.RetryRules[0].Mode != database.RetryModeSameTargetOnly ||
		detailOut2.Item.Routing.RetryRules[0].SameTargetRetryDelayMs == nil ||
		*detailOut2.Item.Routing.RetryRules[0].SameTargetRetryDelayMs != 2500 {
		t.Fatalf("unexpected patched retry_rules: %+v", detailOut2.Item.Routing.RetryRules)
	}

	// PATCH invalid retry_rules (> 30000ms) -> 400 invalid_input
	badPatch, _ := json.Marshal(map[string]any{
		"routing": map[string]any{
			"baseline": detailOut2.Marks["routing"],
			"value": map[string]any{
				"allow_retries": true,
				"retry_rules": []map[string]any{
					{
						"statuses":                   []int{429},
						"mode":                       "same_target_only",
						"same_target_retry_delay_ms": 30001,
					},
				},
			},
		},
	})
	bad := adminCall(admin, http.MethodPatch, "/request-profiles/"+createOut.ID, string(badPatch), cookie)
	if bad.Code != http.StatusBadRequest || !strings.Contains(bad.Body.String(), `"invalid_input"`) {
		t.Fatalf("expected 400 invalid_input on bad patch, got %d %s", bad.Code, bad.Body)
	}
}

func TestProfileDefaultRetryModeRoundTripAndValidation(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "retry_mode.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Initialize(ctx, "admin", []byte("fixture-password")); err != nil {
		t.Fatal(err)
	}
	runtime := gateway.NewRuntime(store)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	admin := New(store, runtime)

	login := adminCall(admin, http.MethodPost, "/session", `{"username":"admin","password":"fixture-password"}`, nil)
	if login.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", login.Code, login.Body)
	}
	cookie := login.Result().Cookies()[0]

	// POST invalid retry_mode -> 400 invalid_input
	badCreate := adminCall(admin, http.MethodPost, "/request-profiles", `{
		"native_passthrough_mode": "any",
		"target_selection": {
			"upstream": {"allow_mode": "all", "allow": [], "exclude": []},
			"credential": {"allow_mode": "all", "allow": [], "exclude": []}
		},
		"routing": {
			"allow_retries": true,
			"retry_mode": "invalid_mode"
		}
	}`, cookie)
	if badCreate.Code != http.StatusBadRequest || !strings.Contains(badCreate.Body.String(), `"invalid_input"`) {
		t.Fatalf("expected 400 invalid_input for invalid retry_mode, got %d %s", badCreate.Code, badCreate.Body)
	}

	// POST with retry_mode: "same_target_only"
	created := adminCall(admin, http.MethodPost, "/request-profiles", `{
		"display_name": "Default Retry Mode Profile",
		"native_passthrough_mode": "any",
		"target_selection": {
			"upstream": {"allow_mode": "all", "allow": [], "exclude": []},
			"credential": {"allow_mode": "all", "allow": [], "exclude": []}
		},
		"routing": {
			"allow_retries": true,
			"max_attempts": 5,
			"failover_statuses": [429, 503],
			"failover_transport_errors": ["connect", "timeout", "connect"],
			"retry_mode": "same_target_only",
			"same_target_max_attempts": 3,
			"same_target_retry_delay_ms": 1500
		}
	}`, cookie)
	if created.Code != http.StatusCreated {
		t.Fatalf("create profile failed: %d %s", created.Code, created.Body)
	}
	var createOut struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &createOut); err != nil || createOut.ID == "" {
		t.Fatalf("decode created id failed: %v %s", err, created.Body)
	}

	detail := adminCall(admin, http.MethodGet, "/request-profiles/"+createOut.ID, "", cookie)
	if detail.Code != http.StatusOK {
		t.Fatalf("get profile failed: %d %s", detail.Code, detail.Body)
	}
	var detailOut struct {
		Item struct {
			Routing database.Routing `json:"routing"`
		} `json:"item"`
		Marks map[string]any `json:"marks"`
	}
	if err := json.Unmarshal(detail.Body.Bytes(), &detailOut); err != nil {
		t.Fatal(err)
	}
	r := detailOut.Item.Routing
	if r.RetryMode != database.RetryModeSameTargetOnly ||
		r.SameTargetMaxAttempts != 3 || r.SameTargetRetryDelayMs != 1500 ||
		len(r.FailoverTransportErrors) != 2 || r.FailoverTransportErrors[0] != "connect" || r.FailoverTransportErrors[1] != "timeout" {
		t.Fatalf("unexpected created routing: %+v", r)
	}

	// PATCH to same_target_first with updated limits
	nextPatch, _ := json.Marshal(map[string]any{
		"routing": map[string]any{
			"baseline": detailOut.Marks["routing"],
			"value": map[string]any{
				"allow_retries":              true,
				"max_attempts":               5,
				"failover_statuses":          []int{429, 503},
				"retry_mode":                 "same_target_first",
				"same_target_max_attempts":   2,
				"same_target_retry_delay_ms": 500,
			},
		},
	})
	patchedMode := adminCall(admin, http.MethodPatch, "/request-profiles/"+createOut.ID, string(nextPatch), cookie)
	if patchedMode.Code != http.StatusOK {
		t.Fatalf("retry_mode patch failed: %d %s", patchedMode.Code, patchedMode.Body)
	}

	detail2 := adminCall(admin, http.MethodGet, "/request-profiles/"+createOut.ID, "", cookie)
	if detail2.Code != http.StatusOK {
		t.Fatalf("get profile after retry_mode patch failed: %d %s", detail2.Code, detail2.Body)
	}
	var detailOut2 struct {
		Item struct {
			Routing database.Routing `json:"routing"`
		} `json:"item"`
		Marks map[string]any `json:"marks"`
	}
	if err := json.Unmarshal(detail2.Body.Bytes(), &detailOut2); err != nil {
		t.Fatal(err)
	}
	r2 := detailOut2.Item.Routing
	if r2.RetryMode != database.RetryModeSameTargetFirst ||
		r2.SameTargetMaxAttempts != 2 || r2.SameTargetRetryDelayMs != 500 {
		t.Fatalf("unexpected updated routing: %+v", r2)
	}

	// PATCH to failover_only clears subfields and omits retry_mode
	failoverPatch, _ := json.Marshal(map[string]any{
		"routing": map[string]any{
			"baseline": detailOut2.Marks["routing"],
			"value": map[string]any{
				"allow_retries":              true,
				"retry_mode":                 "failover_only",
				"same_target_max_attempts":   2,
				"same_target_retry_delay_ms": 500,
			},
		},
	})
	patchedFailover := adminCall(admin, http.MethodPatch, "/request-profiles/"+createOut.ID, string(failoverPatch), cookie)
	if patchedFailover.Code != http.StatusOK {
		t.Fatalf("failover_only patch failed: %d %s", patchedFailover.Code, patchedFailover.Body)
	}
	detail3 := adminCall(admin, http.MethodGet, "/request-profiles/"+createOut.ID, "", cookie)
	if detail3.Code != http.StatusOK {
		t.Fatalf("get profile after failover_only patch failed: %d %s", detail3.Code, detail3.Body)
	}
	var detailOut3 struct {
		Item struct {
			Routing database.Routing `json:"routing"`
		} `json:"item"`
	}
	if err := json.Unmarshal(detail3.Body.Bytes(), &detailOut3); err != nil {
		t.Fatal(err)
	}
	r3 := detailOut3.Item.Routing
	if r3.RetryMode != "" || r3.EffectiveRetryMode() != database.RetryModeFailoverOnly ||
		r3.SameTargetMaxAttempts != 0 || r3.SameTargetRetryDelayMs != 0 {
		t.Fatalf("unexpected failover_only routing: %+v", r3)
	}
}
