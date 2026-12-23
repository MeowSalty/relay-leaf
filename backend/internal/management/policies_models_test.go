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

func TestPoliciesSummaryAndPublicModelDelete(t *testing.T) {
	testManagementDatabases(t, testPoliciesSummaryAndPublicModelDelete)
}

func testPoliciesSummaryAndPublicModelDelete(t *testing.T, config database.Config) {
	t.Helper()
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
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	admin := New(store, runtime)

	var lastUpstreamModel atomic.Value
	var upstreamCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		upstreamCalls.Add(1)
		body, _ := io.ReadAll(req.Body)
		var payload struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(body, &payload)
		lastUpstreamModel.Store(payload.Model)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"model":"`+payload.Model+`","usage":{"output_tokens":1}}`)
	}))
	t.Cleanup(upstream.Close)

	login := adminCall(admin, http.MethodPost, "/session", `{"username":"keeper","password":"fixture-password"}`, nil)
	if login.Code != http.StatusOK {
		t.Fatalf("login returned %d: %s", login.Code, login.Body)
	}
	cookie := login.Result().Cookies()[0]

	// 1. Policies list: line_count, reference counts, no source in list, full source in detail
	createPolicy := func(body string) string {
		t.Helper()
		res := adminCall(admin, http.MethodPost, "/policies", body, cookie)
		if res.Code != http.StatusCreated {
			t.Fatalf("create policy returned %d: %s", res.Code, res.Body)
		}
		var out struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil || out.ID == "" {
			t.Fatalf("decode policy id: %v %s", err, res.Body)
		}
		return out.ID
	}

	oneLinePolicyID := createPolicy(`{"display_name":"One Line Policy","source":"def prepare_request(ctx): return None"}`)
	twoLinePolicyID := createPolicy(`{"source":"def response_headers(ctx):\n    return None\n"}`)
	multiLineSource := "def prepare_request(ctx):\r\n    # line 2\n    return None\n"
	multiBody, _ := json.Marshal(map[string]any{
		"display_name": "Hook Policy",
		"source":       multiLineSource,
	})
	hookPolicyID := createPolicy(string(multiBody))

	type policySummaryView struct {
		ID                  string  `json:"id"`
		DisplayName         *string `json:"display_name"`
		LineCount           int     `json:"line_count"`
		UpstreamCount       int     `json:"upstream_count"`
		CredentialCount     int     `json:"credential_count"`
		RequestProfileCount int     `json:"request_profile_count"`
	}

	readPolicies := func() map[string]policySummaryView {
		t.Helper()
		res := adminCall(admin, http.MethodGet, "/policies", "", cookie)
		if res.Code != http.StatusOK {
			t.Fatalf("list policies returned %d: %s", res.Code, res.Body)
		}
		var raw struct {
			Items []map[string]json.RawMessage `json:"items"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &raw); err != nil {
			t.Fatalf("decode raw policies: %v", err)
		}
		for _, item := range raw.Items {
			if _, hasSource := item["source"]; hasSource {
				t.Fatalf("GET /policies item must not include source field: %s", res.Body)
			}
		}
		var parsed struct {
			Items []policySummaryView `json:"items"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &parsed); err != nil {
			t.Fatalf("decode policy summaries: %v", err)
		}
		byID := make(map[string]policySummaryView, len(parsed.Items))
		for _, item := range parsed.Items {
			byID[item.ID] = item
		}
		return byID
	}

	initialPolicies := readPolicies()
	if len(initialPolicies) != 3 {
		t.Fatalf("expected 3 policies, got %d", len(initialPolicies))
	}
	if got := initialPolicies[oneLinePolicyID]; got.LineCount != 1 || got.DisplayName == nil || *got.DisplayName != "One Line Policy" || got.UpstreamCount != 0 || got.CredentialCount != 0 || got.RequestProfileCount != 0 {
		t.Fatalf("unexpected one-line policy summary: %+v", got)
	}
	if got := initialPolicies[twoLinePolicyID]; got.LineCount != 2 || got.DisplayName != nil || got.UpstreamCount != 0 || got.CredentialCount != 0 || got.RequestProfileCount != 0 {
		t.Fatalf("unexpected two-line policy summary: %+v", got)
	}
	if got := initialPolicies[hookPolicyID]; got.LineCount != 3 || got.DisplayName == nil || *got.DisplayName != "Hook Policy" || got.UpstreamCount != 0 || got.CredentialCount != 0 || got.RequestProfileCount != 0 {
		t.Fatalf("unexpected multi-line policy summary: %+v", got)
	}

	detailRes := adminCall(admin, http.MethodGet, "/policies/"+hookPolicyID, "", cookie)
	if detailRes.Code != http.StatusOK {
		t.Fatalf("get policy detail returned %d: %s", detailRes.Code, detailRes.Body)
	}
	var detailBody struct {
		Item struct {
			ID          string  `json:"id"`
			DisplayName *string `json:"display_name"`
			Source      string  `json:"source"`
		} `json:"item"`
		Marks map[string]string `json:"marks"`
	}
	if err := json.Unmarshal(detailRes.Body.Bytes(), &detailBody); err != nil {
		t.Fatalf("decode policy detail: %v", err)
	}
	if detailBody.Item.Source != multiLineSource || detailBody.Marks["source"] == "" || detailBody.Marks["display_name"] == "" {
		t.Fatalf("GET /policies/{id} must preserve full source and marks: %+v", detailBody)
	}

	// Create minimal access with native_passthrough_mode="disabled" so data plane requires public model mapping
	accessCreated := adminCall(admin, http.MethodPost, "/minimal-access", `{
		"upstream":{
			"policy_bindings":[{"policy_id":"`+hookPolicyID+`","enabled":true,"recovery_memory":false}],
			"connections":{"anthropic":{"base_url":"`+upstream.URL+`/vendor","endpoints":{"v1/messages":"/messages"}}}
		},
		"credential":{
			"policy_bindings":[{"policy_id":"`+hookPolicyID+`","enabled":true,"recovery_memory":false}],
			"authentication":{"anthropic":{"mode":"bearer"}},
			"material":"upstream-secret",
			"model_access":{"anthropic":{"models":["wire-v1","wire-v2"]}}
		},
		"native_passthrough_mode":"disabled"
	}`, cookie)
	if accessCreated.Code != http.StatusCreated {
		t.Fatalf("minimal access returned %d: %s", accessCreated.Code, accessCreated.Body)
	}
	var accessIDs struct {
		UpstreamID       string `json:"upstream_id"`
		CredentialID     string `json:"credential_id"`
		RequestProfileID string `json:"request_profile_id"`
		GatewayKeyID     string `json:"gateway_key_id"`
		Material         string `json:"material"`
	}
	if err := json.Unmarshal(accessCreated.Body.Bytes(), &accessIDs); err != nil {
		t.Fatalf("decode minimal access: %v", err)
	}

	// Add a second credential bound to hookPolicyID and bind request profile to hookPolicyID
	extraCredRes := adminCall(admin, http.MethodPost, "/credentials", `{
		"upstream_id":"`+accessIDs.UpstreamID+`",
		"policy_bindings":[{"policy_id":"`+hookPolicyID+`","enabled":true,"recovery_memory":false}],
		"material":"upstream-secret-2",
		"authentication":{"anthropic":{"mode":"bearer"}}
	}`, cookie)
	if extraCredRes.Code != http.StatusCreated {
		t.Fatalf("create second credential returned %d: %s", extraCredRes.Code, extraCredRes.Body)
	}
	var extraCred struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(extraCredRes.Body.Bytes(), &extraCred); err != nil {
		t.Fatalf("decode extra credential: %v", err)
	}

	readPolicyMark := func(resourcePath string) string {
		t.Helper()
		res := adminCall(admin, http.MethodGet, resourcePath, "", cookie)
		if res.Code != http.StatusOK {
			t.Fatalf("get %s returned %d: %s", resourcePath, res.Code, res.Body)
		}
		var doc struct {
			Marks struct {
				PolicyBindings string `json:"policy_bindings"`
			} `json:"marks"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &doc); err != nil || doc.Marks.PolicyBindings == "" {
			t.Fatalf("decode policy_bindings mark for %s: %v %s", resourcePath, err, res.Body)
		}
		return doc.Marks.PolicyBindings
	}

	profileMark := readPolicyMark("/request-profiles/" + accessIDs.RequestProfileID)
	attachProfile := adminCall(admin, http.MethodPatch, "/request-profiles/"+accessIDs.RequestProfileID,
		`{"policy_bindings":{"baseline":"`+profileMark+`","value":[{"policy_id":"`+hookPolicyID+`","enabled":true,"recovery_memory":false}]}}`, cookie)
	if attachProfile.Code != http.StatusOK {
		t.Fatalf("attach policy to profile returned %d: %s", attachProfile.Code, attachProfile.Body)
	}

	boundPolicies := readPolicies()
	if got := boundPolicies[hookPolicyID]; got.UpstreamCount != 1 || got.CredentialCount != 2 || got.RequestProfileCount != 1 {
		t.Fatalf("expected counts (1, 2, 1) after binding, got %+v", got)
	}
	if got := boundPolicies[oneLinePolicyID]; got.UpstreamCount != 0 || got.CredentialCount != 0 || got.RequestProfileCount != 0 {
		t.Fatalf("unreferenced policy counts should stay 0, got %+v", got)
	}

	// Unbind upstream, extra credential, and request profile; verify counts decrement accurately
	upstreamMark := readPolicyMark("/upstreams/" + accessIDs.UpstreamID)
	detachUpstream := adminCall(admin, http.MethodPatch, "/upstreams/"+accessIDs.UpstreamID,
		`{"policy_bindings":{"baseline":"`+upstreamMark+`","value":[]}}`, cookie)
	if detachUpstream.Code != http.StatusOK {
		t.Fatalf("detach policy from upstream returned %d: %s", detachUpstream.Code, detachUpstream.Body)
	}

	extraCredMark := readPolicyMark("/credentials/" + extraCred.ID)
	detachExtraCred := adminCall(admin, http.MethodPatch, "/credentials/"+extraCred.ID,
		`{"policy_bindings":{"baseline":"`+extraCredMark+`","value":[]}}`, cookie)
	if detachExtraCred.Code != http.StatusOK {
		t.Fatalf("detach policy from second credential returned %d: %s", detachExtraCred.Code, detachExtraCred.Body)
	}

	afterPartialUnbind := readPolicies()
	if got := afterPartialUnbind[hookPolicyID]; got.UpstreamCount != 0 || got.CredentialCount != 1 || got.RequestProfileCount != 1 {
		t.Fatalf("expected counts (0, 1, 1) after partial unbind, got %+v", got)
	}

	credMark := readPolicyMark("/credentials/" + accessIDs.CredentialID)
	detachCred := adminCall(admin, http.MethodPatch, "/credentials/"+accessIDs.CredentialID,
		`{"policy_bindings":{"baseline":"`+credMark+`","value":[]}}`, cookie)
	if detachCred.Code != http.StatusOK {
		t.Fatalf("detach policy from primary credential returned %d: %s", detachCred.Code, detachCred.Body)
	}

	profileMark2 := readPolicyMark("/request-profiles/" + accessIDs.RequestProfileID)
	detachProfile := adminCall(admin, http.MethodPatch, "/request-profiles/"+accessIDs.RequestProfileID,
		`{"policy_bindings":{"baseline":"`+profileMark2+`","value":[]}}`, cookie)
	if detachProfile.Code != http.StatusOK {
		t.Fatalf("detach policy from profile returned %d: %s", detachProfile.Code, detachProfile.Body)
	}

	afterFullUnbind := readPolicies()
	if got := afterFullUnbind[hookPolicyID]; got.UpstreamCount != 0 || got.CredentialCount != 0 || got.RequestProfileCount != 0 {
		t.Fatalf("expected counts (0, 0, 0) after full unbind, got %+v", got)
	}

	// 2. Public model DELETE /models/{id}: mapping, deletion, 404 verification, request_name reuse & republication
	createModelRes := adminCall(admin, http.MethodPost, "/models", `{
		"request_name":"shared-public",
		"display_name":"Shared Public v1",
		"rules":[
			{"mode":"exact","pattern":"wire-v1","ignore_case":false,"enabled":true},
			{"mode":"exact","pattern":"wire-disabled","ignore_case":false,"enabled":false}
		]
	}`, cookie)
	if createModelRes.Code != http.StatusCreated {
		t.Fatalf("create public model returned %d: %s", createModelRes.Code, createModelRes.Body)
	}
	var createdModel struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(createModelRes.Body.Bytes(), &createdModel); err != nil || createdModel.ID == "" {
		t.Fatalf("decode model id: %v %s", err, createModelRes.Body)
	}

	callDataPlane := func(modelName string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"`+modelName+`","max_tokens":16}`))
		req.Header.Set("X-Api-Key", accessIDs.Material)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		runtime.ServeHTTP(rec, req)
		return rec
	}

	firstForward := callDataPlane("shared-public")
	if firstForward.Code != http.StatusOK {
		t.Fatalf("expected 200 for mapped public model, got %d: %s", firstForward.Code, firstForward.Body)
	}
	if got, _ := lastUpstreamModel.Load().(string); got != "wire-v1" {
		t.Fatalf("expected upstream model wire-v1, got %q", got)
	}
	callsBeforeDelete := upstreamCalls.Load()

	deleteRes := adminCall(admin, http.MethodDelete, "/models/"+createdModel.ID, "", cookie)
	if deleteRes.Code != http.StatusOK {
		t.Fatalf("delete public model returned %d: %s", deleteRes.Code, deleteRes.Body)
	}
	var deleteBody struct {
		Result struct {
			Persistence string             `json:"persistence"`
			Application gateway.ApplyState `json:"application"`
		} `json:"result"`
	}
	if err := json.Unmarshal(deleteRes.Body.Bytes(), &deleteBody); err != nil {
		t.Fatalf("decode delete response: %v", err)
	}
	if deleteBody.Result.Persistence != "saved" || deleteBody.Result.Application != gateway.Applied {
		t.Fatalf("unexpected delete operation result: %s", deleteRes.Body)
	}

	getDeleted := adminCall(admin, http.MethodGet, "/models/"+createdModel.ID, "", cookie)
	if getDeleted.Code != http.StatusNotFound {
		t.Fatalf("GET deleted model expected 404, got %d: %s", getDeleted.Code, getDeleted.Body)
	}

	deleteAgain := adminCall(admin, http.MethodDelete, "/models/"+createdModel.ID, "", cookie)
	if deleteAgain.Code != http.StatusNotFound {
		t.Fatalf("second DELETE on deleted model expected 404, got %d: %s", deleteAgain.Code, deleteAgain.Body)
	}

	afterDeleteForward := callDataPlane("shared-public")
	if afterDeleteForward.Code == http.StatusOK || upstreamCalls.Load() != callsBeforeDelete {
		t.Fatalf("deleted public model should no longer route (status=%d, calls=%d->%d): %s",
			afterDeleteForward.Code, callsBeforeDelete, upstreamCalls.Load(), afterDeleteForward.Body)
	}

	// Re-create public model with identical request_name mapped to wire-v2
	recreateRes := adminCall(admin, http.MethodPost, "/models", `{
		"request_name":"shared-public",
		"display_name":"Shared Public v2",
		"rules":[
			{"mode":"exact","pattern":"wire-v2","ignore_case":false,"enabled":true}
		]
	}`, cookie)
	if recreateRes.Code != http.StatusCreated {
		t.Fatalf("recreate public model with freed request_name returned %d: %s", recreateRes.Code, recreateRes.Body)
	}

	secondForward := callDataPlane("shared-public")
	if secondForward.Code != http.StatusOK {
		t.Fatalf("expected 200 after recreating public model, got %d: %s", secondForward.Code, secondForward.Body)
	}
	if got, _ := lastUpstreamModel.Load().(string); got != "wire-v2" {
		t.Fatalf("expected republished upstream model wire-v2, got %q", got)
	}
}
