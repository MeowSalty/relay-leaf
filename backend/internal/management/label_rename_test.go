package management

import (
	"encoding/json"
	"net/http"
	"testing"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
)

func TestLabelRenamePreviewIncludesRequestProfileID(t *testing.T) {
	testManagementDatabases(t, testLabelRenamePreviewIncludesRequestProfileID)
}

func testLabelRenamePreviewIncludesRequestProfileID(t *testing.T, config database.Config) {
	ctx := t.Context()
	store, err := database.Open(ctx, config, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Initialize(ctx, "keeper", []byte("fixture-password")); err != nil {
		t.Fatal(err)
	}
	runtime := gateway.NewRuntime(store)
	admin := New(store, runtime)

	login := adminCall(admin, http.MethodPost, "/session", `{"username":"keeper","password":"fixture-password"}`, nil)
	if login.Code != http.StatusOK {
		t.Fatalf("login: %d %s", login.Code, login.Body)
	}
	cookie := login.Result().Cookies()[0]

	created := adminCall(admin, http.MethodPost, "/upstream-access", `{
		"upstream":{"display_name":"Primary Upstream","labels":["legacy","occupied"],"default_base_url":"https://api.example.com","connections":{"chat_completions":{"endpoints":{"v1/generate":"/v1/chat/completions"}}}},
		"credentials":[{"display_name":"Primary Credential","labels":["legacy"],"material":"secret-token","authentication":{"chat_completions":{"mode":"bearer"}}}]
	}`, cookie)
	if created.Code != http.StatusCreated {
		t.Fatalf("create upstream access: %d %s", created.Code, created.Body)
	}

	profileCreated := adminCall(admin, http.MethodPost, "/request-profiles", `{
		"display_name":"Production Profile",
		"allow_native_passthrough":true,
		"target_selection":{
			"upstream":{"allow_mode":"matching","allow":[{"object_mode":"none","object_ids":[],"labels":{"mode":"any","values":["legacy"]}}],"exclude":[]},
			"credential":{"allow_mode":"matching","allow":[{"object_mode":"none","object_ids":[],"labels":{"mode":"all","values":["legacy"]}}],"exclude":[]}
		}
	}`, cookie)
	if profileCreated.Code != http.StatusCreated {
		t.Fatalf("create request profile: %d %s", profileCreated.Code, profileCreated.Body)
	}
	var profileOut struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(profileCreated.Body.Bytes(), &profileOut); err != nil || profileOut.ID == "" {
		t.Fatalf("decode profile id: %v %s", err, profileCreated.Body)
	}

	conflict := adminCall(admin, http.MethodPost, "/labels/rename-preview", `{"dimension":"both","from":"legacy","to":"occupied"}`, cookie)
	if conflict.Code != http.StatusConflict {
		t.Fatalf("expected 409 conflict when target label is in use, got %d: %s", conflict.Code, conflict.Body)
	}

	previewRes := adminCall(admin, http.MethodPost, "/labels/rename-preview", `{"dimension":"both","from":"legacy","to":"modern"}`, cookie)
	if previewRes.Code != http.StatusOK {
		t.Fatalf("rename preview: %d %s", previewRes.Code, previewRes.Body)
	}
	var preview struct {
		ScopeBaseline string `json:"scope_baseline"`
		Locations     []struct {
			Dimension        string `json:"dimension"`
			ID               string `json:"id"`
			Condition        bool   `json:"condition"`
			RequestProfileID string `json:"request_profile_id"`
		} `json:"locations"`
	}
	if err := json.Unmarshal(previewRes.Body.Bytes(), &preview); err != nil {
		t.Fatalf("decode preview: %v", err)
	}
	if len(preview.Locations) != 4 {
		t.Fatalf("expected 4 locations, got %d: %+v", len(preview.Locations), preview.Locations)
	}
	conditionCount := 0
	for _, loc := range preview.Locations {
		if loc.Condition {
			conditionCount++
			if loc.RequestProfileID != profileOut.ID {
				t.Fatalf("condition location missing or wrong request_profile_id: got %q want %q", loc.RequestProfileID, profileOut.ID)
			}
		} else if loc.RequestProfileID != "" {
			t.Fatalf("non-condition location should omit request_profile_id: %+v", loc)
		}
	}
	if conditionCount != 2 {
		t.Fatalf("expected 2 condition locations, got %d", conditionCount)
	}

	renameRes := adminCall(admin, http.MethodPost, "/labels/rename", `{"dimension":"both","from":"legacy","to":"modern","scope_baseline":"`+preview.ScopeBaseline+`"}`, cookie)
	if renameRes.Code != http.StatusOK {
		t.Fatalf("rename commit: %d %s", renameRes.Code, renameRes.Body)
	}
}
