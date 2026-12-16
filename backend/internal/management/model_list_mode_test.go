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

func TestProfileModelListModeRoundTripAndValidation(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "model_list_mode.db")}, database.ReadWriteCreate)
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

	// 1. Create with invalid model_list_mode -> 400 invalid_input.
	badCreateBody := `{
		"display_name": "Bad Mode Profile",
		"allow_native_passthrough": true,
		"target_selection": {
			"upstream": {"allow_mode": "all", "allow": [], "exclude": []},
			"credential": {"allow_mode": "all", "allow": [], "exclude": []}
		},
		"routing": {
			"model_list_mode": "invalid_mode"
		}
	}`
	badCreate := adminCall(admin, http.MethodPost, "/request-profiles", badCreateBody, cookie)
	if badCreate.Code != http.StatusBadRequest || !strings.Contains(badCreate.Body.String(), `"invalid_input"`) {
		t.Fatalf("expected 400 invalid_input on invalid create, got %d %s", badCreate.Code, badCreate.Body)
	}

	// 2. Create with explicit model_list_mode = public_only.
	createBody := `{
		"display_name": "Model List Mode Profile",
		"allow_native_passthrough": true,
		"target_selection": {
			"upstream": {"allow_mode": "all", "allow": [], "exclude": []},
			"credential": {"allow_mode": "all", "allow": [], "exclude": []}
		},
		"routing": {
			"model_list_mode": "public_only"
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

	// 3. GET detail reads back routing.model_list_mode = "public_only".
	readDetail := func() (database.Routing, map[string]any) {
		t.Helper()
		detail := adminCall(admin, http.MethodGet, "/request-profiles/"+createOut.ID, "", cookie)
		if detail.Code != http.StatusOK {
			t.Fatalf("get profile failed: %d %s", detail.Code, detail.Body)
		}
		var out struct {
			Item struct {
				Routing database.Routing `json:"routing"`
			} `json:"item"`
			Marks map[string]any `json:"marks"`
		}
		if err := json.Unmarshal(detail.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.Item.Routing, out.Marks
	}

	routing1, marks1 := readDetail()
	if routing1.ModelListMode != database.ModelListModePublicOnly {
		t.Fatalf("saved model_list_mode = %q, want %q", routing1.ModelListMode, database.ModelListModePublicOnly)
	}

	// 4. PATCH update to "disabled", then to "public_and_passthrough_models", verifying round-trip each time.
	for _, nextMode := range []string{database.ModelListModeDisabled, database.ModelListModePublicAndPassthrough} {
		patchPayload, _ := json.Marshal(map[string]any{
			"routing": map[string]any{
				"baseline": marks1["routing"],
				"value": map[string]any{
					"model_list_mode": nextMode,
				},
			},
		})
		patched := adminCall(admin, http.MethodPatch, "/request-profiles/"+createOut.ID, string(patchPayload), cookie)
		if patched.Code != http.StatusOK {
			t.Fatalf("patch profile to %q failed: %d %s", nextMode, patched.Code, patched.Body)
		}
		routing1, marks1 = readDetail()
		if routing1.ModelListMode != nextMode {
			t.Fatalf("patched model_list_mode = %q, want %q", routing1.ModelListMode, nextMode)
		}
	}

	// 5. PATCH invalid value must return 400 invalid_input.
	badPatch, _ := json.Marshal(map[string]any{
		"routing": map[string]any{
			"baseline": marks1["routing"],
			"value": map[string]any{
				"model_list_mode": "not_a_real_mode",
			},
		},
	})
	bad := adminCall(admin, http.MethodPatch, "/request-profiles/"+createOut.ID, string(badPatch), cookie)
	if bad.Code != http.StatusBadRequest || !strings.Contains(bad.Body.String(), `"invalid_input"`) {
		t.Fatalf("expected 400 invalid_input for invalid patch, got %d %s", bad.Code, bad.Body)
	}
}
