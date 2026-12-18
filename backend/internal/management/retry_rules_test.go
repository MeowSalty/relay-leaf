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

	// POST valid retry_rules (with same_target_retry=false, unsorted duplicate statuses, explicit 0 delay & omitted delay)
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
			"same_target_retry": false,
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
	if len(rules) != 2 {
		t.Fatalf("expected 2 retry_rules, got %+v", rules)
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
						"statuses":                   []int{429},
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
