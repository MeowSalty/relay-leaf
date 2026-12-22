package management

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
)

func TestNativePassthroughModeManagementAPI(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "passthrough_api.db")}, database.ReadWriteCreate)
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

	readProfile := func(id string) (database.NativePassthroughMode, map[string]any) {
		t.Helper()
		res := adminCall(admin, http.MethodGet, "/request-profiles/"+id, "", cookie)
		if res.Code != http.StatusOK {
			t.Fatalf("GET /request-profiles/%s status=%d body=%s", id, res.Code, res.Body)
		}
		var out struct {
			Item struct {
				NativePassthroughMode database.NativePassthroughMode `json:"native_passthrough_mode"`
			} `json:"item"`
			Marks map[string]any `json:"marks"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.Item.NativePassthroughMode, out.Marks
	}

	assertFieldInvalid := func(res *httptest.ResponseRecorder, label string) {
		t.Helper()
		if res.Code != http.StatusBadRequest {
			t.Fatalf("%s: status=%d, want 400; body=%s", label, res.Code, res.Body.String())
		}
		assertProblemContentType(t, res)
		var out Problem
		if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s: decode problem body: %v (%s)", label, err, res.Body.String())
		}
		if out.Type != "about:blank" || out.Title == "" || out.Status != http.StatusBadRequest || out.Detail == "" ||
			out.Code != CodeInvalidInput || out.Field != "native_passthrough_mode" {
			t.Fatalf("%s: problem = %+v, want code=invalid_input field=native_passthrough_mode", label, out)
		}
	}

	// 1. POST /request-profiles omitting native_passthrough_mode defaults to "disabled".
	createDefault := adminCall(admin, http.MethodPost, "/request-profiles", `{
		"display_name": "Default Passthrough",
		"target_selection": {
			"upstream": {"allow_mode": "all", "allow": [], "exclude": []},
			"credential": {"allow_mode": "all", "allow": [], "exclude": []}
		}
	}`, cookie)
	if createDefault.Code != http.StatusCreated {
		t.Fatalf("POST default profile failed: %d %s", createDefault.Code, createDefault.Body)
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(createDefault.Body.Bytes(), &created); err != nil || created.ID == "" {
		t.Fatalf("decode created id: %v %s", err, createDefault.Body)
	}
	mode, marks := readProfile(created.ID)
	if mode != database.NativePassthroughDisabled {
		t.Fatalf("default mode = %q, want %q", mode, database.NativePassthroughDisabled)
	}
	if marks["native_passthrough_mode"] == "" || marks["native_passthrough_mode"] == nil {
		t.Fatalf("missing native_passthrough_mode edit mark: %+v", marks)
	}
	if _, hasOld := marks["allow_native_passthrough"]; hasOld {
		t.Fatalf("unexpected legacy mark allow_native_passthrough: %+v", marks)
	}

	// 2. POST /request-profiles round-trips all 3 valid modes.
	for _, want := range []database.NativePassthroughMode{
		database.NativePassthroughDisabled,
		database.NativePassthroughCredentialModels,
		database.NativePassthroughAny,
	} {
		payload, _ := json.Marshal(map[string]any{
			"display_name":            "Mode " + string(want),
			"native_passthrough_mode": want,
			"target_selection": map[string]any{
				"upstream":   map[string]any{"allow_mode": "all", "allow": []any{}, "exclude": []any{}},
				"credential": map[string]any{"allow_mode": "all", "allow": []any{}, "exclude": []any{}},
			},
		})
		res := adminCall(admin, http.MethodPost, "/request-profiles", string(payload), cookie)
		if res.Code != http.StatusCreated {
			t.Fatalf("POST mode %q status=%d body=%s", want, res.Code, res.Body)
		}
		var out struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		got, _ := readProfile(out.ID)
		if got != want {
			t.Fatalf("GET created mode %q = %q", want, got)
		}
	}

	// 3. POST /request-profiles invalid enum -> 400 invalid_input with field=native_passthrough_mode.
	badPost := adminCall(admin, http.MethodPost, "/request-profiles", `{
		"display_name": "Invalid Mode",
		"native_passthrough_mode": "invalid_enum",
		"target_selection": {
			"upstream": {"allow_mode": "all", "allow": [], "exclude": []},
			"credential": {"allow_mode": "all", "allow": [], "exclude": []}
		}
	}`, cookie)
	assertFieldInvalid(badPost, "POST /request-profiles invalid enum")

	// 4. PATCH /request-profiles/{id} transitions across all 3 modes with fresh baseline, then rejects stale baseline.
	staleBaseline := marks["native_passthrough_mode"]
	for _, next := range []database.NativePassthroughMode{
		database.NativePassthroughCredentialModels,
		database.NativePassthroughAny,
		database.NativePassthroughDisabled,
		database.NativePassthroughCredentialModels,
	} {
		patchPayload, _ := json.Marshal(map[string]any{
			"native_passthrough_mode": map[string]any{
				"baseline": marks["native_passthrough_mode"],
				"value":    next,
			},
		})
		patched := adminCall(admin, http.MethodPatch, "/request-profiles/"+created.ID, string(patchPayload), cookie)
		if patched.Code != http.StatusOK {
			t.Fatalf("PATCH -> %q status=%d body=%s", next, patched.Code, patched.Body)
		}
		mode, marks = readProfile(created.ID)
		if mode != next {
			t.Fatalf("after PATCH -> %q got %q", next, mode)
		}
	}

	stalePayload, _ := json.Marshal(map[string]any{
		"native_passthrough_mode": map[string]any{
			"baseline": staleBaseline,
			"value":    database.NativePassthroughAny,
		},
	})
	staleRes := adminCall(admin, http.MethodPatch, "/request-profiles/"+created.ID, string(stalePayload), cookie)
	decodeProblemResponse(t, staleRes, http.StatusConflict, CodeEditBaseline)

	// 5. PATCH /request-profiles/{id} rejects empty string and invalid enum with 400 invalid_input + field.
	for _, invalid := range []string{"", "bogus"} {
		badPatch, _ := json.Marshal(map[string]any{
			"native_passthrough_mode": map[string]any{
				"baseline": marks["native_passthrough_mode"],
				"value":    invalid,
			},
		})
		res := adminCall(admin, http.MethodPatch, "/request-profiles/"+created.ID, string(badPatch), cookie)
		assertFieldInvalid(res, "PATCH /request-profiles invalid="+invalid)
	}

	// 6. POST /minimal-access: default -> disabled, explicit credential_models, invalid -> 400 invalid_input + field.
	minBase := func(extra string) string {
		return `{
			"upstream":{"connections":{"openai":{"base_url":"https://example.invalid/v1","endpoints":{"v1/chat_completions":"/chat/completions"}}}},
			"credential":{"authentication":{"openai":{"mode":"bearer"}},"material":"secret-key"}` + extra + `}`
	}

	minDefault := adminCall(admin, http.MethodPost, "/minimal-access", minBase(""), cookie)
	if minDefault.Code != http.StatusCreated {
		t.Fatalf("POST /minimal-access default status=%d body=%s", minDefault.Code, minDefault.Body)
	}
	var minOut struct {
		RequestProfileID string `json:"request_profile_id"`
	}
	if err := json.Unmarshal(minDefault.Body.Bytes(), &minOut); err != nil {
		t.Fatal(err)
	}
	if got, _ := readProfile(minOut.RequestProfileID); got != database.NativePassthroughDisabled {
		t.Fatalf("minimal-access default mode = %q, want %q", got, database.NativePassthroughDisabled)
	}

	minCred := adminCall(admin, http.MethodPost, "/minimal-access", minBase(`,"native_passthrough_mode":"credential_models"`), cookie)
	if minCred.Code != http.StatusCreated {
		t.Fatalf("POST /minimal-access credential_models status=%d body=%s", minCred.Code, minCred.Body)
	}
	if err := json.Unmarshal(minCred.Body.Bytes(), &minOut); err != nil {
		t.Fatal(err)
	}
	if got, _ := readProfile(minOut.RequestProfileID); got != database.NativePassthroughCredentialModels {
		t.Fatalf("minimal-access credential_models mode = %q, want %q", got, database.NativePassthroughCredentialModels)
	}

	minBad := adminCall(admin, http.MethodPost, "/minimal-access", minBase(`,"native_passthrough_mode":"not_valid"`), cookie)
	assertFieldInvalid(minBad, "POST /minimal-access invalid enum")
}
