package management

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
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
	admin := New(store, gateway.NewRuntime(store))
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
		if req.URL.Path != "/tenant/catalog" || req.Header.Get("Authorization") != "Bearer fixture-token" {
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

	preview := `{"native_interface":"messages","base_url":"` + upstream.URL + `/tenant","catalog_path":"catalog","authentication":{"mode":"bearer"},"material":"fixture-token"}`
	requireText(call(http.MethodPost, "/upstream-models/preview", preview, http.StatusOK), `"models":["first","second"]`)
	requireText(call(http.MethodGet, "/upstreams", "", http.StatusOK), `"items":[]`)
	requireText(call(http.MethodGet, "/publication", "", http.StatusOK), `"items":[]`)

	upstreamInput := `"upstream":{"default_base_url":"` + upstream.URL + `/tenant","connections":{"messages":{"endpoints":{"v1/generate":"/messages","v1/count_tokens":""}},"gemini":{"base_url":"https://gemini.test","endpoints":{"v1beta/generate":"v1beta/models/{model}:generateContent"}}}}`
	bad := `{` + upstreamInput + `,"credential":{"material":"bad material","authentication":{"messages":{"mode":"bearer"}}}}`
	call(http.MethodPost, "/upstream-access", bad, http.StatusBadRequest)
	requireText(call(http.MethodGet, "/upstreams", "", http.StatusOK), `"items":[]`)
	requireText(call(http.MethodGet, "/credentials", "", http.StatusOK), `"items":[]`)

	input := `{` + upstreamInput + `,"credential":{"material":"fixture-token","authentication":{"messages":{"mode":"bearer"}},"model_access":{"messages":{"mode":"range","source":"follow","catalog_path":"catalog"}}}}`
	created := call(http.MethodPost, "/upstream-access", input, http.StatusCreated)
	requireText(created, `"application":"not_applicable"`, `"request_profiles":[]`)
	var ids database.UpstreamAccessIDs
	if err := json.Unmarshal([]byte(created), &ids); err != nil || ids.CredentialID <= 0 || ids.UpstreamID <= 0 {
		t.Fatalf("missing pair IDs: %v", err)
	}
	upstreamPath := "/upstreams/" + strconv.FormatInt(ids.UpstreamID, 10)
	credentialPath := "/credentials/" + strconv.FormatInt(ids.CredentialID, 10)
	requireText(call(http.MethodGet, upstreamPath, "", http.StatusOK), upstream.URL+"/tenant/messages", "https://gemini.test/v1beta/models/{model}:generateContent")
	scope := call(http.MethodGet, upstreamPath+"/credentials", "", http.StatusOK)
	requireText(scope, `"material_set":true`)
	if strings.Contains(scope, "fixture-token") {
		t.Fatal("ordinary credential list returned material")
	}

	catalogPath := credentialPath + "/catalog-models?native_interface=messages"
	requireText(call(http.MethodGet, catalogPath, "", http.StatusOK), `"state":"absent"`, `"models":[]`)
	refreshPath := credentialPath + "/refresh-models"
	const refresh = `{"native_interface":"messages"}`
	changeCatalogMode := func(source string) {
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
					database.NativeMessages: {Mode: database.ModelAccessRange, Source: source, CatalogPath: "catalog"},
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		call(http.MethodPatch, credentialPath, string(edit), http.StatusOK)
	}
	changeCatalogMode("manual")
	if result := call(http.MethodPost, refreshPath, refresh, http.StatusOK); strings.Contains(result, `"result"`) {
		t.Fatalf("read-only listing returned a save result: %s", result)
	}
	requireText(call(http.MethodGet, catalogPath, "", http.StatusOK), `"state":"absent"`)
	changeCatalogMode("follow")
	listState.Store(1)
	call(http.MethodPost, refreshPath, refresh, http.StatusOK)
	requireText(call(http.MethodGet, catalogPath, "", http.StatusOK), `"state":"available"`, `"models":[]`, `"state":"current"`)
	listState.Store(0)
	call(http.MethodPost, refreshPath, refresh, http.StatusOK)
	listState.Store(2)
	call(http.MethodPost, refreshPath, refresh, http.StatusServiceUnavailable)
	requireText(call(http.MethodGet, catalogPath, "", http.StatusOK), `"models":["first","second"]`, `"state":"refresh_failed"`)

	call(http.MethodPost, "/request-profiles", `{"display_name":"dynamic","target_selection":{"upstream":{"allow_mode":"all"},"credential":{"allow_mode":"all"}}}`, http.StatusCreated)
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
		changed.Connections[database.NativeMessages].BaseURL != before.Connections[database.NativeMessages].BaseURL {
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
