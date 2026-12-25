package management

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"relay-leaf/backend/internal/gateway"
)

const (
	previewPath       = "/upstream-models/preview"
	filterPreviewPath = "/upstream-models/filter-preview"
	previewMaterial   = "fixture-catalog-preview-secret"
	rotatedMaterial   = "fixture-rotated-preview-secret"
)

// Use an API token that can configure credentials but cannot read their material.
func catalogPreviewClient(t *testing.T) func(method, path, body string, status int, want ...string) string {
	t.Helper()
	store := newManagementTestStore(t)
	admin := New(store, gateway.NewRuntime(store))
	session := managementTestSession(t, admin)
	created := adminCall(admin, http.MethodPost, "/admin-tokens",
		`{"display_name":"catalog editor","scopes":["read","config:write"]}`, session)
	var editor struct{ Token string }
	if created.Code != http.StatusCreated || json.Unmarshal(created.Body.Bytes(), &editor) != nil || editor.Token == "" {
		t.Fatal("could not create catalog editor token")
	}
	return func(method, path, body string, status int, want ...string) string {
		t.Helper()
		res := bearerCall(admin, method, path, body, "Bearer "+editor.Token, nil, nil)
		reply := res.Body.String()
		if strings.Contains(reply, previewMaterial) || strings.Contains(reply, rotatedMaterial) {
			t.Fatalf("%s %s exposed credential material", method, path)
		}
		if res.Code != status {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, res.Code, status, reply)
		}
		if status == http.StatusConflict {
			problem := decodeProblemResponse(t, res, status, CodeConflict)
			if problem.Details == nil || problem.Details.Reason != "catalog_changed" {
				t.Fatalf("expected a catalog conflict: %s", reply)
			}
		}
		for _, part := range want {
			if !strings.Contains(reply, part) {
				t.Fatalf("%s %s: missing %s in %s", method, path, part, reply)
			}
		}
		return reply
	}
}

func catalogPreviewToken(t *testing.T, body string) string {
	t.Helper()
	var preview struct {
		Token string `json:"preview_token"`
	}
	if err := json.Unmarshal([]byte(body), &preview); err != nil || preview.Token == "" {
		t.Fatalf("missing preview token: %v", err)
	}
	return preview.Token
}

func TestCatalogPreviewEdit(t *testing.T) {
	call := catalogPreviewClient(t)
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/tenant/list" || r.URL.Query().Get("channel") != "draft" ||
			r.Header.Get("OpenAI-Project") != "new-project" || r.Header.Get("Authorization") != "" {
			t.Errorf("unexpected draft request to %s", r.URL)
		}
		switch r.Header.Get("X-Api-Key") {
		case previewMaterial:
			_, _ = io.WriteString(w, `{"data":[{"id":"skip"},{"id":"keep"},{"id":"skip"}]}`)
		case rotatedMaterial:
			_, _ = io.WriteString(w, `{"data":[]}`)
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	t.Cleanup(upstream.Close)

	base := upstream.URL + "/tenant"
	credential := `{"material":"` + previewMaterial + `","authentication":{"openai":{"mode":"bearer"}}}`
	created := call(http.MethodPost, "/upstream-access", `{"upstream":{"default_base_url":"`+base+`","connections":{"openai":{}}},
		"credentials":[`+credential+`,`+credential+`]}`, http.StatusCreated)
	var group struct {
		IDs []string `json:"credential_ids"`
	}
	if err := json.Unmarshal([]byte(created), &group); err != nil || len(group.IDs) != 2 {
		t.Fatalf("missing credential IDs: %s", created)
	}
	path := "/credentials/" + group.IDs[0]
	catalog := path + "/catalog-models?native_interface=openai"
	detail := func(body string) CredentialDetailBody {
		t.Helper()
		var credential CredentialDetailBody
		if err := json.Unmarshal([]byte(body), &credential); err != nil {
			t.Fatal(err)
		}
		return credential
	}
	before := detail(call(http.MethodGet, path, "", http.StatusOK))
	const auth = `{"mode":"header","header_name":"X-Api-Key"}`
	const params = `"catalog_path":"list","catalog_headers":[{"name":"OpenAI-Project","value":"new-project"}],"catalog_query":[{"name":"channel","value":"draft"}]`
	draft := `{"credential_id":"` + group.IDs[0] + `","native_interface":"openai","base_url":"` + base + `","authentication":` + auth + `,` + params

	var proxy struct{ ID string }
	proxyReply := call(http.MethodPost, "/proxies", `{"display_name":"other","url":"`+upstream.URL+`"}`, http.StatusCreated)
	if err := json.Unmarshal([]byte(proxyReply), &proxy); err != nil || proxy.ID == "" {
		t.Fatalf("missing proxy ID: %s", proxyReply)
	}
	call(http.MethodPost, previewPath, strings.Replace(draft, base, upstream.URL, 1)+`}`, http.StatusConflict, `"field":"credential_id"`)
	call(http.MethodPost, previewPath, draft+`,"proxy_id":"`+proxy.ID+`"}`, http.StatusConflict, `"field":"credential_id"`)
	if calls.Load() != 0 {
		t.Fatal("mismatched source triggered an outbound request")
	}
	token := catalogPreviewToken(t, call(http.MethodPost, previewPath, draft+`}`, http.StatusOK, `"models":["keep","skip"]`))
	const access = `{` + params + `,"models":["manual"],"catalog_filter":{"mode":"selected","selected":["keep","missing"]}}`
	filter := `{"native_interface":"openai","model_access":` + access + `,"include_models":true,"preview_token":"` + token + `"`
	for _, extra := range []string{`"models":[]`, `"credential_id":"` + group.IDs[0] + `"`, `"snapshot_id":"stale"`} {
		call(http.MethodPost, filterPreviewPath, filter+`,`+extra+`}`, http.StatusBadRequest)
	}
	call(http.MethodPost, filterPreviewPath, strings.Replace(filter, token, "invalid", 1)+`}`, http.StatusConflict, `"field":"preview_token"`)
	call(http.MethodPost, filterPreviewPath, filter+`}`, http.StatusOK, `"matched_models":["keep"]`, `"effective_models":["keep","manual"]`)

	edit := func(credential CredentialDetailBody) string {
		return fmt.Sprintf(`{"authentication":{"openai":{"baseline":%q,"value":%s}},
			"model_access":{"baseline":%q,"value":{"openai":%s}},"catalog_previews":{"openai":%q}}`,
			credential.Marks.Authentication["openai"], auth, credential.Marks.ModelAccess, access, token)
	}
	// Identical source parameters do not make the two credentials interchangeable.
	sibling := "/credentials/" + group.IDs[1]
	other := detail(call(http.MethodGet, sibling, "", http.StatusOK))
	call(http.MethodPatch, sibling, edit(other), http.StatusConflict, `"field":"catalog_previews.openai"`)
	patch := edit(before)
	call(http.MethodPatch, path, strings.Replace(patch, `"draft"`, `"changed"`, 1), http.StatusConflict, `"field":"catalog_previews.openai"`)
	call(http.MethodGet, catalog, "", http.StatusOK, `"state":"absent"`)
	// The original field baselines must still work after preview and rejected adoption.
	call(http.MethodPatch, path, patch, http.StatusOK)
	call(http.MethodGet, catalog, "", http.StatusOK, `"state":"available"`, `"models":["keep","skip"]`)
	saved := call(http.MethodGet, path, "", http.StatusOK, `"header_name":"X-Api-Key"`, `"models":["manual"]`, `"selected":["keep","missing"]`)
	if strings.Contains(saved, token) {
		t.Fatal("credential detail exposed the preview token")
	}
	if calls.Load() != 1 {
		t.Fatalf("expected one upstream request through save, got %d", calls.Load())
	}

	// A complete empty result can replace a nonempty catalog in the same edit as a key rotation.
	empty := catalogPreviewToken(t, call(http.MethodPost, previewPath, draft+`,"material":"`+rotatedMaterial+`"}`, http.StatusOK, `"models":[]`))
	call(http.MethodPost, filterPreviewPath, strings.Replace(filter, token, empty, 1)+`}`,
		http.StatusOK, `"state":"available"`, `"matched_models":[]`, `"effective_models":["manual"]`)
	current := detail(saved)
	rotate := fmt.Sprintf(`{"material":{"baseline":%q,"value":%q},"model_access":{"baseline":%q,"value":{"openai":%s}},
		"catalog_previews":{"openai":%q}}`, current.Marks.Material, rotatedMaterial, current.Marks.ModelAccess, access, empty)
	call(http.MethodPatch, path, strings.Replace(rotate, rotatedMaterial, "wrong-key", 1), http.StatusConflict)
	call(http.MethodGet, catalog, "", http.StatusOK, `"models":["keep","skip"]`)
	call(http.MethodPatch, path, rotate, http.StatusOK)
	call(http.MethodGet, catalog, "", http.StatusOK, `"state":"available"`, `"models":[]`, `"total":0`)
	if calls.Load() != 2 {
		t.Fatalf("expected one request per preview, got %d", calls.Load())
	}
}

func TestCatalogPreviewCreate(t *testing.T) {
	call := catalogPreviewClient(t)
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer "+previewMaterial {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Header.Get("Anthropic-Version") != "" {
			_, _ = io.WriteString(w, `{"data":[{"id":"claude"}],"has_more":false}`)
		} else {
			_, _ = io.WriteString(w, `{"data":[{"id":"gpt"}]}`)
		}
	}))
	t.Cleanup(upstream.Close)
	call(http.MethodPost, previewPath, `{"base_url":"`+upstream.URL+`","native_interface":"openai","authentication":{"mode":"bearer"}}`,
		http.StatusBadRequest, `"field":"material"`)
	preview := func(native string) string {
		t.Helper()
		body := `{"base_url":"` + upstream.URL + `","native_interface":"` + native + `","authentication":{"mode":"bearer"},"material":"` + previewMaterial + `"}`
		return catalogPreviewToken(t, call(http.MethodPost, previewPath, body, http.StatusOK))
	}
	openai, anthropic := preview("openai"), preview("anthropic")
	const all = `{"catalog_filter":{"mode":"all"}}`
	groupInput := `{"upstream":{"default_base_url":"` + upstream.URL + `","connections":{
		"openai":{"default_authentication":{"mode":"bearer"}},"anthropic":{}}},
		"credentials":[{"material":"other-key"},{"material":"` + previewMaterial + `",
			"authentication":{"openai":{"mode":"inherit"},"anthropic":{"mode":"bearer"}},
			"model_access":{"openai":` + all + `,"anthropic":` + all + `},
			"catalog_previews":{"openai":"` + openai + `","anthropic":"` + anthropic + `"}}]}`
	// An invalid second interface must roll back the entire group, including the first credential.
	call(http.MethodPost, "/upstream-access", strings.Replace(groupInput, anthropic, openai, 1),
		http.StatusConflict, `"field":"credentials.1.catalog_previews.anthropic"`)
	call(http.MethodGet, "/upstreams", "", http.StatusOK, `"items":[]`)
	call(http.MethodGet, "/credentials", "", http.StatusOK, `"items":[]`)
	groupReply := call(http.MethodPost, "/upstream-access", groupInput, http.StatusCreated)
	var group struct {
		Upstream string   `json:"upstream_id"`
		IDs      []string `json:"credential_ids"`
	}
	if err := json.Unmarshal([]byte(groupReply), &group); err != nil || len(group.IDs) != 2 || group.Upstream == "" {
		t.Fatalf("missing group IDs: %s", groupReply)
	}
	path := "/credentials/" + group.IDs[1] + "/catalog-models?native_interface="
	call(http.MethodGet, path+"openai", "", http.StatusOK, `"models":["gpt"]`)
	call(http.MethodGet, path+"anthropic", "", http.StatusOK, `"models":["claude"]`)

	token := preview("openai")
	single := `{"upstream_id":"` + group.Upstream + `","material":"` + previewMaterial + `",
		"authentication":{"openai":{"mode":"inherit"}},"model_access":{"openai":` + all + `},
		"catalog_previews":{"openai":"` + token + `"}}`
	call(http.MethodPost, "/credentials", strings.Replace(single, all, `{}`, 1), http.StatusBadRequest, `"reason":"missing_catalog_filter"`)
	call(http.MethodPost, "/credentials", strings.Replace(single, token, "invalid", 1), http.StatusConflict, `"field":"catalog_previews.openai"`)
	created := call(http.MethodPost, "/credentials", single, http.StatusCreated)
	var credential struct{ ID string }
	if err := json.Unmarshal([]byte(created), &credential); err != nil || credential.ID == "" {
		t.Fatalf("missing credential ID: %s", created)
	}
	call(http.MethodGet, "/credentials/"+credential.ID+"/catalog-models?native_interface=openai", "", http.StatusOK, `"models":["gpt"]`)
	if calls.Load() != 3 {
		t.Fatalf("expected one request per preview, got %d", calls.Load())
	}
}
