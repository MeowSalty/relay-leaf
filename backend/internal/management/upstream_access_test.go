package management

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
)

func TestDailyUpstreamAccess(t *testing.T) {
	testManagementDatabases(t, testDailyUpstreamAccess)
}

func testDailyUpstreamAccess(t *testing.T, config database.Config) {
	store, err := database.Open(t.Context(), config, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Initialize(t.Context(), "keeper", []byte("fixture-password")); err != nil {
		t.Fatal(err)
	}
	runtime := gateway.NewRuntime(store)
	admin := New(store, runtime)
	login := adminCall(admin, http.MethodPost, "/session", `{"username":"keeper","password":"fixture-password"}`, nil)
	if login.Code != http.StatusOK {
		t.Fatalf("login: %d %s", login.Code, login.Body)
	}
	cookie := login.Result().Cookies()[0]
	call := func(method, path, body string, status int) string {
		t.Helper()
		res := adminCall(admin, method, path, body, cookie)
		if res.Code != status {
			t.Fatalf("%s %s: %d %s", method, path, res.Code, res.Body)
		}
		return res.Body.String()
	}
	requireText := func(body string, fragments ...string) {
		t.Helper()
		for _, fragment := range fragments {
			if !strings.Contains(body, fragment) {
				t.Errorf("missing %q in %s", fragment, body)
			}
		}
	}

	var listState atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/tenant/messages" && req.Method == http.MethodPost && req.Header.Get("Authorization") == "Bearer fixture-token" {
			if req.Header.Get("Anthropic-Workspace-Id") != "" || req.URL.Query().Has("channel") {
				t.Error("catalog parameters leaked into a model call")
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.Copy(w, req.Body)
			return
		}
		if req.URL.Path != "/tenant/catalog" || req.Header.Get("Authorization") != "Bearer fixture-token" ||
			req.Header.Get("Anthropic-Workspace-Id") != "workspace-a" || req.Header.Get("Anthropic-Version") != "2023-06-01" ||
			req.URL.Query().Get("channel") != "A+B & 东/西#1" || len(req.URL.Query()["channel"]) != 1 {
			t.Errorf("catalog request: %s %s", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch listState.Load() {
		case 1:
			_, _ = io.WriteString(w, `{"data":[],"has_more":false}`)
		case 2:
			_, _ = io.WriteString(w, `{"data":[{"id":"ignored"}],"has_more":true,"last_id":"incorrect"}`)
		default:
			if req.URL.Query().Get("after_id") == "first" {
				_, _ = io.WriteString(w, `{"data":[{"id":"second"}],"has_more":false}`)
			} else {
				_, _ = io.WriteString(w, `{"data":[{"id":"first"}],"has_more":true,"last_id":"first"}`)
			}
		}
	}))
	t.Cleanup(upstream.Close)

	const params = `"catalog_headers":[{"name":"anthropic-workspace-id","value":"workspace-a"}],"catalog_query":[{"name":"channel","value":"A+B & 东/西#1"}]`
	preview := `{"native_interface":"anthropic","base_url":"` + upstream.URL + `/tenant","catalog_path":"catalog",` + params + `,"authentication":{"mode":"bearer"},"material":"fixture-token"}`
	requireText(call(http.MethodPost, "/upstream-models/preview", preview, http.StatusOK), `"models":["first","second"]`)
	requireText(call(http.MethodGet, "/upstreams", "", http.StatusOK), `"items":[]`)
	requireText(call(http.MethodGet, "/publication", "", http.StatusOK), `"items":[]`)

	upstreamInput := `"upstream":{"default_base_url":"` + upstream.URL + `/tenant","connections":{"anthropic":{"endpoints":{"v1/messages":"/messages","v1/count_tokens":""}},"gemini":{"base_url":"https://gemini.test","endpoints":{"v1beta/generate":"v1beta/models/{model}:generateContent"}}}}`
	primary := `{"material":"fixture-token","authentication":{"anthropic":{"mode":"bearer"}},"model_access":{"anthropic":{"catalog_path":"catalog",` + params + `}}}`
	invalid := strings.Replace(primary, "anthropic-workspace-id", "Authorization", 1)
	requireText(call(http.MethodPost, "/upstream-access", `{`+upstreamInput+`,"credentials":[`+primary+`,`+invalid+`]}`, http.StatusBadRequest),
		`"field":"credentials.1.model_access.anthropic.catalog_headers.0.name"`, `"reason":"invalid_catalog_header"`)
	bad := `{` + upstreamInput + `,"credentials":[` + primary + `,{"material":"bad material","authentication":{"anthropic":{"mode":"bearer"}}}]}`
	requireText(call(http.MethodPost, "/upstream-access", bad, http.StatusBadRequest), `"field":"credentials.1"`)
	requireText(call(http.MethodGet, "/upstreams", "", http.StatusOK), `"items":[]`)
	requireText(call(http.MethodGet, "/credentials", "", http.StatusOK), `"items":[]`)

	requireText(call(http.MethodPost, "/upstream-access", `{"upstream":{},"credentials":[]}`, http.StatusCreated),
		`"credential_ids":[]`, `"qualifications":{}`, `"application":"not_applicable"`)
	input := `{` + upstreamInput + `,"credentials":[` + primary + `,{"material":"secondary-token","display_name":"Secondary"}]}`
	created := call(http.MethodPost, "/upstream-access", input, http.StatusCreated)
	requireText(created, `"application":"not_applicable"`, `"request_profiles":[]`)
	var ids struct {
		UpstreamID    string   `json:"upstream_id"`
		CredentialIDs []string `json:"credential_ids"`
	}
	if err := json.Unmarshal([]byte(created), &ids); err != nil || len(ids.CredentialIDs) != 2 || ids.CredentialIDs[0] == ids.CredentialIDs[1] || ids.UpstreamID == "" {
		t.Fatalf("missing group IDs: %v", err)
	}
	upstreamPath := "/upstreams/" + ids.UpstreamID
	credentialPath := "/credentials/" + ids.CredentialIDs[0]
	requireText(call(http.MethodGet, upstreamPath, "", http.StatusOK), upstream.URL+"/tenant/messages", "https://gemini.test/v1beta/models/{model}:generateContent")
	scope := call(http.MethodGet, upstreamPath+"/credentials", "", http.StatusOK)
	requireText(scope, `"catalog_headers":[{"name":"anthropic-workspace-id","value":"workspace-a"}]`, `"catalog_query":[{"name":"channel"`)
	requireText(scope, `"material_set":true`, `"id":"`+ids.CredentialIDs[1]+`"`, `"display_name":"Secondary"`)
	if strings.Contains(scope, "fixture-token") {
		t.Fatal("ordinary credential list returned material")
	}

	catalogPath := credentialPath + "/catalog-models?native_interface=anthropic"
	requireText(call(http.MethodGet, catalogPath, "", http.StatusOK), `"state":"absent"`, `"models":[]`)
	refreshPath := credentialPath + "/refresh-models"
	const fetch = `{"native_interface":"anthropic"}`
	const refresh = `{"native_interface":"anthropic","adopt_catalog":true}`
	editAccess := func(access database.ModelAccess, status int) database.EditMark {
		t.Helper()
		var detail struct {
			Marks database.UpstreamCredentialEditMarks
		}
		if err := json.Unmarshal([]byte(call(http.MethodGet, credentialPath, "", http.StatusOK)), &detail); err != nil {
			t.Fatal(err)
		}
		edit, err := json.Marshal(database.UpstreamCredentialEdit{
			ModelAccess: &database.FieldEdit[map[database.NativeInterface]database.ModelAccess]{
				Baseline: detail.Marks.ModelAccess,
				Value: map[database.NativeInterface]database.ModelAccess{
					database.NativeAnthropic: access,
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		call(http.MethodPatch, credentialPath, string(edit), status)
		return detail.Marks.ModelAccess
	}
	access := database.ModelAccess{
		CatalogPath:    "catalog",
		CatalogHeaders: []database.CatalogParameter{{Name: "anthropic-workspace-id", Value: "workspace-a"}},
		CatalogQuery:   []database.CatalogParameter{{Name: "channel", Value: "A+B & 东/西#1"}},
	}
	editAccess(access, http.StatusOK)
	if result := call(http.MethodPost, refreshPath, fetch, http.StatusOK); strings.Contains(result, `"result"`) {
		t.Fatalf("read-only listing returned a save result: %s", result)
	}
	requireText(call(http.MethodGet, catalogPath, "", http.StatusOK), `"state":"absent"`)
	access.AutoUpdate = true
	access.Models = []string{"outside"}
	access.CatalogFilter = &database.CatalogFilter{Mode: "selected", Selected: []string{"second"}}
	editAccess(access, http.StatusOK)
	previewFilter := func(source string, status int) string {
		t.Helper()
		value, err := json.Marshal(access)
		if err != nil {
			t.Fatal(err)
		}
		return call(http.MethodPost, "/upstream-models/filter-preview", `{"native_interface":"anthropic","include_models":true,"model_access":`+string(value)+source+`}`, status)
	}
	storedSource := `,"credential_id":"` + ids.CredentialIDs[0] + `"`
	if result := previewFilter(storedSource, http.StatusOK); strings.TrimSpace(result) != `{"state":"absent"}` {
		t.Fatalf("absent preview: %s", result)
	}
	requireText(previewFilter(`,"models":[]`, http.StatusOK), `"matched_total":0`, `"matched_models":[]`, `"effective_models":["outside"]`)

	var profile, key struct{ ID, Material string }
	profileResult := call(http.MethodPost, "/request-profiles", `{"display_name":"dynamic","target_selection":{"upstream":{"allow_mode":"all"},"credential":{"allow_mode":"all"}},"native_passthrough_mode":"any"}`, http.StatusCreated)
	if err := json.Unmarshal([]byte(profileResult), &profile); err != nil || profile.ID == "" {
		t.Fatalf("missing profile ID: %v", err)
	}
	keyResult := call(http.MethodPost, "/gateway-keys", `{"request_profile_id":"`+profile.ID+`"}`, http.StatusCreated)
	if err := json.Unmarshal([]byte(keyResult), &key); err != nil || key.Material == "" {
		t.Fatalf("missing gateway key: %v", err)
	}
	callModel := func(model string, status int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"`+model+`"}`))
		req.Header.Set("X-Api-Key", key.Material)
		req.Header.Set("Content-Type", "application/json")
		result := httptest.NewRecorder()
		runtime.ServeHTTP(result, req)
		if result.Code != status {
			t.Fatalf("call model %s: %d %s", model, result.Code, result.Body)
		}
	}
	callModel("outside", http.StatusOK)
	callModel("second", http.StatusOK)
	call(http.MethodPost, "/models", `{"request_name":"public-second","rules":[{"mode":"exact","pattern":"second","enabled":true}]}`, http.StatusCreated)
	call(http.MethodPost, "/models", `{"request_name":"public-first","rules":[{"mode":"exact","pattern":"first","enabled":true}]}`, http.StatusCreated)
	callModel("public-second", http.StatusServiceUnavailable)

	listState.Store(1)
	call(http.MethodPost, refreshPath, refresh, http.StatusOK)
	completeEmpty := call(http.MethodGet, catalogPath, "", http.StatusOK)
	requireText(completeEmpty, `"state":"available"`, `"models":[]`, `"total":0`, `"state":"current"`)
	var emptySnapshot database.UpstreamCatalogModels
	if err := json.Unmarshal([]byte(completeEmpty), &emptySnapshot); err != nil || emptySnapshot.SnapshotID == "" {
		t.Fatalf("empty snapshot ID: %v", err)
	}
	requireText(previewFilter(storedSource+`,"snapshot_id":"`+emptySnapshot.SnapshotID+`"`, http.StatusOK), `"matched_total":0`, `"effective_total":1`)
	listState.Store(0)
	call(http.MethodPost, refreshPath, refresh, http.StatusOK)
	previewFilter(storedSource+`,"snapshot_id":"`+emptySnapshot.SnapshotID+`"`, http.StatusConflict)
	requireText(previewFilter(storedSource, http.StatusOK), `"matched_models":["second"]`, `"effective_models":["outside","second"]`)
	callModel("first", http.StatusOK)
	callModel("public-first", http.StatusServiceUnavailable)
	callModel("public-second", http.StatusOK)
	access.AutoUpdate = false
	editAccess(access, http.StatusOK)
	callModel("public-second", http.StatusOK)
	badAccess := access
	badAccess.CatalogFilter = &database.CatalogFilter{Mode: "regex", Include: "["}
	beforeBad := editAccess(badAccess, http.StatusBadRequest)
	var afterBad struct {
		Marks database.UpstreamCredentialEditMarks
	}
	if err := json.Unmarshal([]byte(call(http.MethodGet, credentialPath, "", http.StatusOK)), &afterBad); err != nil || afterBad.Marks.ModelAccess != beforeBad {
		t.Fatalf("invalid expression changed the saved access mark: %v", err)
	}
	callModel("public-second", http.StatusOK)
	callModel("public-first", http.StatusServiceUnavailable)
	listState.Store(2)
	requireText(call(http.MethodPost, refreshPath, refresh, http.StatusBadGateway), `"code":"catalog_fetch_failed"`, `"kind":"invalid_response"`)
	requireText(call(http.MethodGet, catalogPath, "", http.StatusOK), `"models":["first","second"]`, `"state":"refresh_failed"`)
	callModel("public-second", http.StatusOK)

	requireText(call(http.MethodGet, credentialPath+"/qualification", "", http.StatusOK), `"display_name":"dynamic"`)
	requireText(call(http.MethodPost, "/upstream-access", input, http.StatusCreated), `"application":"applied"`, `"display_name":"dynamic"`)

	readMarks := func() database.UpstreamEditMarks {
		t.Helper()
		var result struct{ Marks database.UpstreamEditMarks }
		if err := json.Unmarshal([]byte(call(http.MethodGet, upstreamPath, "", http.StatusOK)), &result); err != nil {
			t.Fatal(err)
		}
		return result.Marks
	}
	edit := func(value database.UpstreamEdit, status int) {
		t.Helper()
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		call(http.MethodPatch, upstreamPath, string(encoded), status)
	}
	before := readMarks()
	edit(database.UpstreamEdit{DefaultBaseURL: &database.FieldEdit[*string]{Baseline: before.DefaultBaseURL}}, http.StatusBadRequest)
	defaultB := upstream.URL + "/next"
	edit(database.UpstreamEdit{DefaultBaseURL: &database.FieldEdit[*string]{Baseline: before.DefaultBaseURL, Value: &defaultB}}, http.StatusOK)
	requireText(call(http.MethodGet, upstreamPath, "", http.StatusOK), upstream.URL+"/next/messages", "https://gemini.test/v1beta/models/{model}:generateContent")
	changed := readMarks()
	if changed.DefaultBaseURL == before.DefaultBaseURL || changed.RuntimeSettings != before.RuntimeSettings ||
		changed.Connections[database.NativeAnthropic].BaseURL != before.Connections[database.NativeAnthropic].BaseURL {
		t.Fatal("derived address changed logical field baselines")
	}
	defaultA := upstream.URL + "/tenant"
	edit(database.UpstreamEdit{DefaultBaseURL: &database.FieldEdit[*string]{Baseline: changed.DefaultBaseURL, Value: &defaultA},
		RuntimeSettings: &database.FieldEdit[database.UpstreamRuntime]{Baseline: before.RuntimeSettings, Value: database.UpstreamRuntime{ConcurrencyLimit: 2}}}, http.StatusOK)
	if readMarks().DefaultBaseURL != before.DefaultBaseURL {
		t.Fatal("restoring default address did not restore its content mark")
	}
	inherit := ""
	edit(database.UpstreamEdit{Connections: map[database.NativeInterface]database.UpstreamConnectionEdit{
		database.NativeGemini: {BaseURL: &database.FieldEdit[*string]{Baseline: before.Connections[database.NativeGemini].BaseURL, Value: &inherit}},
	}}, http.StatusOK)
	requireText(call(http.MethodGet, upstreamPath, "", http.StatusOK), upstream.URL+"/tenant/v1beta/models/{model}:generateContent", `"concurrency_limit":2`)
}
