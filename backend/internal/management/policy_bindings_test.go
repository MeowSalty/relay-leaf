package management

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
)

func TestManagementPolicyBindings(t *testing.T) {
	testManagementDatabases(t, testManagementPolicyBindings)
}

func testManagementPolicyBindings(t *testing.T, config database.Config) {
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

	createPolicy := func(name string) string {
		t.Helper()
		res := adminCall(admin, http.MethodPost, "/policies", fmt.Sprintf(`{"display_name":%q,"source":"def prepare_request(ctx):\n    return None\n"}`, name), cookie)
		if res.Code != http.StatusCreated {
			t.Fatalf("create policy %s: %d %s", name, res.Code, res.Body)
		}
		var out struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.ID
	}

	p1 := createPolicy("P1")
	p2 := createPolicy("P2")
	var extraPolicies []string
	for i := 0; i < 7; i++ {
		extraPolicies = append(extraPolicies, createPolicy(fmt.Sprintf("Extra-%d", i+1)))
	}

	// 1. /upstream-access with policy_bindings roundtrip & rollback
	badAccessBody := fmt.Sprintf(`{
		"upstream":{"display_name":"Up1","connections":{"anthropic":{"base_url":"https://api.test","endpoints":{"v1/messages":"/messages"}}},"policy_bindings":[{"policy_id":%q,"enabled":true,"recovery_memory":false}]},
		"credentials":[
			{"display_name":"C1","material":"m1","authentication":{"anthropic":{"mode":"bearer"}},"policy_bindings":[{"policy_id":%q,"enabled":true,"recovery_memory":false}]},
			{"display_name":"C2","material":"m2","authentication":{"anthropic":{"mode":"bearer"}},"policy_bindings":[{"policy_id":%q,"enabled":true,"recovery_memory":false},{"policy_id":%q,"enabled":false,"recovery_memory":false}]}
		]
	}`, p1, p1, p1, p1)
	res := adminCall(admin, http.MethodPost, "/upstream-access", badAccessBody, cookie)
	if res.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on duplicate policy in credentials.1, got %d %s", res.Code, res.Body)
	}
	var errResp struct {
		Error struct {
			Code  string `json:"code"`
			Field string `json:"field"`
		} `json:"error"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &errResp); err != nil || errResp.Error.Code != "invalid_input" || errResp.Error.Field != "credentials.1.policy_bindings.1.policy_id" {
		t.Fatalf("unexpected error payload: %s", res.Body)
	}
	// Verify rollback
	if listRes := adminCall(admin, http.MethodGet, "/upstreams", "", cookie); !strings.Contains(listRes.Body.String(), `"items":[]`) {
		t.Fatalf("expected rollback with empty upstreams, got %s", listRes.Body)
	}

	// Valid /upstream-access
	goodAccessBody := fmt.Sprintf(`{
		"upstream":{"display_name":"Up1","connections":{"anthropic":{"base_url":"https://api.test","endpoints":{"v1/messages":"/messages"}}},"policy_bindings":[{"policy_id":%q,"enabled":true,"recovery_memory":true},{"policy_id":%q,"enabled":false,"recovery_memory":true}]},
		"credentials":[
			{"display_name":"C1","material":"m1","authentication":{"anthropic":{"mode":"bearer"}},"policy_bindings":[{"policy_id":%q,"enabled":true,"recovery_memory":false}]},
			{"display_name":"C2","material":"m2","authentication":{"anthropic":{"mode":"bearer"}}}
		]
	}`, p1, p2, p1)
	res = adminCall(admin, http.MethodPost, "/upstream-access", goodAccessBody, cookie)
	if res.Code != http.StatusCreated {
		t.Fatalf("create upstream-access: %d %s", res.Code, res.Body)
	}
	var accessOut struct {
		UpstreamID    string   `json:"upstream_id"`
		CredentialIDs []string `json:"credential_ids"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &accessOut); err != nil || len(accessOut.CredentialIDs) != 2 {
		t.Fatalf("decode upstream-access: %v %s", err, res.Body)
	}

	// Verify omitted policy_bindings on C2 reads back as [] (not null)
	c2Res := adminCall(admin, http.MethodGet, "/credentials/"+accessOut.CredentialIDs[1], "", cookie)
	if c2Res.Code != http.StatusOK || !strings.Contains(c2Res.Body.String(), `"policy_bindings":[]`) {
		t.Fatalf("expected non-null empty policy_bindings on C2, got %d %s", c2Res.Code, c2Res.Body)
	}

	// 2. Create request profile matching Up1 & C1 with p1 enabled and p2 disabled
	profBody := fmt.Sprintf(`{
		"display_name":"Prof1",
		"policy_bindings":[{"policy_id":%q,"enabled":true,"recovery_memory":false},{"policy_id":%q,"enabled":false,"recovery_memory":true}],
		"target_selection":{
			"upstream":{"allow_mode":"matching","allow":[{"object_mode":"ids","object_ids":[%q]}]},
			"credential":{"allow_mode":"matching","allow":[{"object_mode":"ids","object_ids":[%q]}]}
		}
	}`, p1, p2, accessOut.UpstreamID, accessOut.CredentialIDs[0])
	profCreate := adminCall(admin, http.MethodPost, "/request-profiles", profBody, cookie)
	if profCreate.Code != http.StatusCreated {
		t.Fatalf("create profile: %d %s", profCreate.Code, profCreate.Body)
	}
	var profOut struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(profCreate.Body.Bytes(), &profOut)

	// 3. GET /policies/{id} returns sorted references with runtime_active
	p1Detail := adminCall(admin, http.MethodGet, "/policies/"+p1, "", cookie)
	if p1Detail.Code != http.StatusOK {
		t.Fatalf("get policy p1: %d %s", p1Detail.Code, p1Detail.Body)
	}
	type refView struct {
		OwnerKind      string `json:"owner_kind"`
		OwnerID        string `json:"owner_id"`
		DisplayName    string `json:"display_name"`
		Position       int    `json:"position"`
		Enabled        bool   `json:"enabled"`
		RecoveryMemory bool   `json:"recovery_memory"`
		RuntimeActive  bool   `json:"runtime_active"`
	}
	var p1Doc struct {
		References []refView `json:"references"`
	}
	if err := json.Unmarshal(p1Detail.Body.Bytes(), &p1Doc); err != nil {
		t.Fatal(err)
	}
	wantP1Refs := []refView{
		{OwnerKind: "credential", OwnerID: accessOut.CredentialIDs[0], DisplayName: "C1", Position: 1, Enabled: true, RecoveryMemory: false, RuntimeActive: true},
		{OwnerKind: "request_profile", OwnerID: profOut.ID, DisplayName: "Prof1", Position: 1, Enabled: true, RecoveryMemory: false, RuntimeActive: true},
		{OwnerKind: "upstream", OwnerID: accessOut.UpstreamID, DisplayName: "Up1", Position: 1, Enabled: true, RecoveryMemory: true, RuntimeActive: true},
	}
	if !reflect.DeepEqual(p1Doc.References, wantP1Refs) {
		t.Fatalf("p1 references = %+v, want %+v", p1Doc.References, wantP1Refs)
	}

	// p2 is bound only as disabled on Prof1 and Up1 => runtime_active must be false, and DELETE must return 409 conflict
	p2Detail := adminCall(admin, http.MethodGet, "/policies/"+p2, "", cookie)
	if p2Detail.Code != http.StatusOK {
		t.Fatalf("get policy p2: %d %s", p2Detail.Code, p2Detail.Body)
	}
	var p2Doc struct {
		References []refView `json:"references"`
	}
	if err := json.Unmarshal(p2Detail.Body.Bytes(), &p2Doc); err != nil {
		t.Fatal(err)
	}
	wantP2Refs := []refView{
		{OwnerKind: "request_profile", OwnerID: profOut.ID, DisplayName: "Prof1", Position: 2, Enabled: false, RecoveryMemory: true, RuntimeActive: false},
		{OwnerKind: "upstream", OwnerID: accessOut.UpstreamID, DisplayName: "Up1", Position: 2, Enabled: false, RecoveryMemory: true, RuntimeActive: false},
	}
	if !reflect.DeepEqual(p2Doc.References, wantP2Refs) {
		t.Fatalf("p2 references = %+v, want %+v", p2Doc.References, wantP2Refs)
	}
	delP2 := adminCall(admin, http.MethodDelete, "/policies/"+p2, "", cookie)
	if delP2.Code != http.StatusConflict {
		t.Fatalf("expected 409 conflict deleting policy with disabled bindings, got %d %s", delP2.Code, delP2.Body)
	}

	// 4. Validation error codes & fields via PATCH /request-profiles/{id}
	profGet := adminCall(admin, http.MethodGet, "/request-profiles/"+profOut.ID, "", cookie)
	var profDetail struct {
		Marks struct {
			PolicyBindings string `json:"policy_bindings"`
			Conditions     map[string]struct {
				Objects string `json:"objects"`
			} `json:"conditions"`
		} `json:"marks"`
		Item struct {
			TargetSelection struct {
				Credential struct {
					Allow []struct {
						ID string `json:"id"`
					} `json:"allow"`
				} `json:"credential"`
			} `json:"target_selection"`
		} `json:"item"`
	}
	_ = json.Unmarshal(profGet.Body.Bytes(), &profDetail)

	// Missing policy_id returns 400 invalid_input (NOT 404) with field
	missingRes := adminCall(admin, http.MethodPatch, "/request-profiles/"+profOut.ID,
		fmt.Sprintf(`{"policy_bindings":{"baseline":%q,"value":[{"policy_id":"99999","enabled":true,"recovery_memory":false}]}}`, profDetail.Marks.PolicyBindings), cookie)
	if missingRes.Code != http.StatusBadRequest || !strings.Contains(missingRes.Body.String(), `"field":"policy_bindings.0.policy_id"`) {
		t.Fatalf("expected 400 with field policy_bindings.0.policy_id, got %d %s", missingRes.Code, missingRes.Body)
	}

	// Over limit (>8) returns 400 with field="policy_bindings"
	var nineItems []string
	for _, id := range append([]string{p1, p2}, extraPolicies...) {
		nineItems = append(nineItems, fmt.Sprintf(`{"policy_id":%q,"enabled":true,"recovery_memory":false}`, id))
	}
	overLimitRes := adminCall(admin, http.MethodPatch, "/request-profiles/"+profOut.ID,
		fmt.Sprintf(`{"policy_bindings":{"baseline":%q,"value":[%s]}}`, profDetail.Marks.PolicyBindings, strings.Join(nineItems, ",")), cookie)
	if overLimitRes.Code != http.StatusBadRequest || !strings.Contains(overLimitRes.Body.String(), `"field":"policy_bindings"`) {
		t.Fatalf("expected 400 with field policy_bindings, got %d %s", overLimitRes.Code, overLimitRes.Body)
	}

	// Null value returns 400 with field="policy_bindings"
	nullRes := adminCall(admin, http.MethodPatch, "/request-profiles/"+profOut.ID,
		fmt.Sprintf(`{"policy_bindings":{"baseline":%q,"value":null}}`, profDetail.Marks.PolicyBindings), cookie)
	if nullRes.Code != http.StatusBadRequest || !strings.Contains(nullRes.Body.String(), `"field":"policy_bindings"`) {
		t.Fatalf("expected 400 for null policy_bindings, got %d %s", nullRes.Code, nullRes.Body)
	}

	// Reorder succeeds, then stale mark returns 409 edit_baseline
	reorderRes := adminCall(admin, http.MethodPatch, "/request-profiles/"+profOut.ID,
		fmt.Sprintf(`{"policy_bindings":{"baseline":%q,"value":[{"policy_id":%q,"enabled":false,"recovery_memory":true},{"policy_id":%q,"enabled":true,"recovery_memory":false}]}}`, profDetail.Marks.PolicyBindings, p2, p1), cookie)
	if reorderRes.Code != http.StatusOK {
		t.Fatalf("reorder profile bindings: %d %s", reorderRes.Code, reorderRes.Body)
	}
	staleRes := adminCall(admin, http.MethodPatch, "/request-profiles/"+profOut.ID,
		fmt.Sprintf(`{"policy_bindings":{"baseline":%q,"value":[]}}`, profDetail.Marks.PolicyBindings), cookie)
	if staleRes.Code != http.StatusConflict || !strings.Contains(staleRes.Body.String(), `"code":"edit_baseline"`) {
		t.Fatalf("expected 409 edit_baseline, got %d %s", staleRes.Code, staleRes.Body)
	}

	// 5. POST /credentials/{id}/replace with policy_bindings & error prefix
	condID := profDetail.Item.TargetSelection.Credential.Allow[0].ID
	objMark := profDetail.Marks.Conditions[condID].Objects
	badReplace := fmt.Sprintf(`{
		"credential":{"upstream_id":%q,"material":"m-rep-bad","authentication":{"anthropic":{"mode":"bearer"}},"policy_bindings":[{"policy_id":"777777","enabled":true,"recovery_memory":false}]},
		"references":[{"request_profile_id":%q,"condition_id":%q,"objects_baseline":%q}]
	}`, accessOut.UpstreamID, profOut.ID, condID, objMark)
	repBadRes := adminCall(admin, http.MethodPost, "/credentials/"+accessOut.CredentialIDs[0]+"/replace", badReplace, cookie)
	if repBadRes.Code != http.StatusBadRequest || !strings.Contains(repBadRes.Body.String(), `"field":"credential.policy_bindings.0.policy_id"`) {
		t.Fatalf("expected 400 with credential.policy_bindings.0.policy_id, got %d %s", repBadRes.Code, repBadRes.Body)
	}

	goodReplace := fmt.Sprintf(`{
		"credential":{"upstream_id":%q,"display_name":"C1-New","material":"m-rep-ok","authentication":{"anthropic":{"mode":"bearer"}},"policy_bindings":[{"policy_id":%q,"enabled":true,"recovery_memory":true}]},
		"references":[{"request_profile_id":%q,"condition_id":%q,"objects_baseline":%q}]
	}`, accessOut.UpstreamID, p2, profOut.ID, condID, objMark)
	repGoodRes := adminCall(admin, http.MethodPost, "/credentials/"+accessOut.CredentialIDs[0]+"/replace", goodReplace, cookie)
	if repGoodRes.Code != http.StatusCreated {
		t.Fatalf("replace credential: %d %s", repGoodRes.Code, repGoodRes.Body)
	}
	var repOut struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(repGoodRes.Body.Bytes(), &repOut)
	repGet := adminCall(admin, http.MethodGet, "/credentials/"+repOut.ID, "", cookie)
	if repGet.Code != http.StatusOK || !strings.Contains(repGet.Body.String(), fmt.Sprintf(`"policy_bindings":[{"policy_id":%q,"enabled":true,"recovery_memory":true}]`, p2)) {
		t.Fatalf("replaced credential policy_bindings mismatch: %s", repGet.Body)
	}

	// 6. POST /minimal-access error field prefix & rollback
	badMin := `{
		"upstream":{"connections":{"anthropic":{"base_url":"https://min.test","endpoints":{"v1/messages":"/messages"}}}},
		"credential":{"material":"m-min","authentication":{"anthropic":{"mode":"bearer"}},"policy_bindings":[{"policy_id":"555555","enabled":true,"recovery_memory":false}]}
	}`
	minBadRes := adminCall(admin, http.MethodPost, "/minimal-access", badMin, cookie)
	if minBadRes.Code != http.StatusBadRequest || !strings.Contains(minBadRes.Body.String(), `"field":"credential.policy_bindings.0.policy_id"`) {
		t.Fatalf("expected 400 with credential.policy_bindings.0.policy_id, got %d %s", minBadRes.Code, minBadRes.Body)
	}
}
