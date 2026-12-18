package management

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
)

func TestProfileUpstreamTimeoutsRoundTripAndValidation(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "timeouts.db")}, database.ReadWriteCreate)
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

	createBody := `{
		"display_name": "Timeout Profile",
		"native_passthrough_mode": "any",
		"target_selection": {
			"upstream": {"allow_mode": "all", "allow": [], "exclude": []},
			"credential": {"allow_mode": "all", "allow": [], "exclude": []}
		},
		"routing": {
			"stream_first_byte_timeout_sec": 45,
			"stream_idle_timeout_sec": 90,
			"non_stream_timeout_sec": 120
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
	if detailOut.Item.Routing.StreamFirstByteTimeoutSec != 45 ||
		detailOut.Item.Routing.StreamIdleTimeoutSec != 90 ||
		detailOut.Item.Routing.NonStreamTimeoutSec != 120 {
		t.Fatalf("unexpected saved timeouts: %+v", detailOut.Item.Routing)
	}

	// PATCH valid update
	patchPayload, _ := json.Marshal(map[string]any{
		"routing": map[string]any{
			"baseline": detailOut.Marks["routing"],
			"value": map[string]any{
				"stream_first_byte_timeout_sec": 30,
				"stream_idle_timeout_sec":       0,
				"non_stream_timeout_sec":        3600,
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
	if detailOut2.Item.Routing.StreamFirstByteTimeoutSec != 30 ||
		detailOut2.Item.Routing.StreamIdleTimeoutSec != 0 ||
		detailOut2.Item.Routing.NonStreamTimeoutSec != 3600 {
		t.Fatalf("unexpected patched timeouts: %+v", detailOut2.Item.Routing)
	}

	// PATCH invalid timeout (> 3600) must return 400 invalid_input
	badPayload, _ := json.Marshal(map[string]any{
		"routing": map[string]any{
			"baseline": detailOut2.Marks["routing"],
			"value": map[string]any{
				"stream_first_byte_timeout_sec": 3601,
			},
		},
	})
	bad := adminCall(admin, http.MethodPatch, "/request-profiles/"+createOut.ID, string(badPayload), cookie)
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 invalid_input for timeout 3601, got %d %s", bad.Code, bad.Body)
	}
}
