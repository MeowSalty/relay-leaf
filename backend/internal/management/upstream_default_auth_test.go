package management

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
)

func TestUpstreamDefaultAuthAndCredentialInheritAPI(t *testing.T) {
	testManagementDatabases(t, testUpstreamDefaultAuthAndCredentialInheritAPI)
}

func testUpstreamDefaultAuthAndCredentialInheritAPI(t *testing.T, config database.Config) {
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

	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/v1/models" && req.Header.Get("X-Api-Key") == "Prefix secret-tok" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"data":[{"id":"claude-test"}],"has_more":false}`)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(provider.Close)

	// 1. POST /upstreams rejects inherit as default_authentication with exact field path.
	badUp := call(http.MethodPost, "/upstreams", `{
		"connections":{"openai":{"base_url":"https://openai.test","default_authentication":{"mode":"inherit"}}}
	}`, http.StatusBadRequest)
	if !strings.Contains(badUp, `"code":"invalid_input"`) || !strings.Contains(badUp, `"field":"connections.openai.default_authentication"`) {
		t.Fatalf("unexpected error for inherit default_authentication: %s", badUp)
	}

	// 2. POST /upstream-models/preview rejects inherit.
	badPreview := call(http.MethodPost, "/upstream-models/preview", `{
		"native_interface":"anthropic","base_url":"`+provider.URL+`",
		"authentication":{"mode":"inherit"},"material":"secret-tok"
	}`, http.StatusBadRequest)
	if !strings.Contains(badPreview, `"field":"authentication"`) || !strings.Contains(badPreview, `"reason":"invalid_authentication"`) {
		t.Fatalf("unexpected preview inherit error: %s", badPreview)
	}

	// 3. POST /upstream-access creates upstream with default_authentication + inheriting credentials.
	created := call(http.MethodPost, "/upstream-access", `{
		"upstream":{
			"default_base_url":"`+provider.URL+`",
			"connections":{
				"openai":{"default_authentication":{"mode":"bearer"},"endpoints":{"v1/responses":"/v1/responses"}},
				"anthropic":{"default_authentication":{"mode":"header","header_name":"x-api-key","prefix":"Prefix "},"endpoints":{"v1/messages":"/v1/messages"}}
			}
		},
		"credentials":[
			{"material":"secret-tok","authentication":{"openai":{"mode":"inherit"},"anthropic":{"mode":"inherit"},"gemini":{"mode":"inherit"}}},
			{"material":"bad space","authentication":{"openai":{"mode":"inherit"}}}
		]
	}`, http.StatusCreated)
	var group struct {
		UpstreamID     string                                          `json:"upstream_id"`
		CredentialIDs  []string                                        `json:"credential_ids"`
		Qualifications map[string]database.UpstreamAccessQualification `json:"qualifications"`
	}
	if err := json.Unmarshal([]byte(created), &group); err != nil || len(group.CredentialIDs) != 2 {
		t.Fatalf("decode upstream-access: %v %s", err, created)
	}
	cred1ID, cred2ID := group.CredentialIDs[0], group.CredentialIDs[1]

	// Verify qualification gap reasons on both credentials.
	q2 := group.Qualifications[cred2ID]
	foundInvalidBearer := false
	foundUnboundAnthropic := false
	for _, g := range q2.Gaps {
		if g.Native == database.NativeOpenAI && g.Kind == "authentication" && g.Reason == "invalid_bearer_material" {
			foundInvalidBearer = true
		}
		if g.Native == database.NativeAnthropic && g.Kind == "authentication" && g.Reason == "unbound" {
			foundUnboundAnthropic = true
		}
	}
	if !foundInvalidBearer || !foundUnboundAnthropic {
		t.Fatalf("unexpected cred2 qualification gaps: %+v", q2.Gaps)
	}

	// 4. Verify GET /credentials/{id}, GET /credentials, and GET /upstreams/{id}/credentials include effective_authentication without leaking material.
	checkCredDetail := func(body string) database.UpstreamCredentialEditMarks {
		t.Helper()
		if strings.Contains(body, "secret-tok") {
			t.Fatalf("credential detail leaked material: %s", body)
		}
		var doc struct {
			Item  CredentialItem                       `json:"item"`
			Marks database.UpstreamCredentialEditMarks `json:"marks"`
		}
		if err := json.Unmarshal([]byte(body), &doc); err != nil {
			t.Fatal(err)
		}
		eff := doc.Item.EffectiveAuthentication
		if !eff[database.NativeOpenAI].Inherited || !eff[database.NativeOpenAI].Resolved || eff[database.NativeOpenAI].Mode != database.UpstreamAuthBearer {
			t.Fatalf("unexpected openai effective_authentication: %+v", eff)
		}
		if !eff[database.NativeAnthropic].Inherited || !eff[database.NativeAnthropic].Resolved || eff[database.NativeAnthropic].HeaderName != "x-api-key" || eff[database.NativeAnthropic].Prefix != "Prefix " {
			t.Fatalf("unexpected anthropic effective_authentication: %+v", eff)
		}
		if !eff[database.NativeGemini].Inherited || eff[database.NativeGemini].Resolved || eff[database.NativeGemini].Issue != "missing_upstream_connection" {
			t.Fatalf("unexpected gemini effective_authentication: %+v", eff)
		}
		return doc.Marks
	}
	cred1MarksBefore := checkCredDetail(call(http.MethodGet, "/credentials/"+cred1ID, "", http.StatusOK))

	for _, listPath := range []string{"/credentials", "/upstreams/" + group.UpstreamID + "/credentials"} {
		body := call(http.MethodGet, listPath, "", http.StatusOK)
		if strings.Contains(body, "secret-tok") || strings.Contains(body, "bad space") {
			t.Fatalf("%s leaked material", listPath)
		}
		if !strings.Contains(body, `"effective_authentication"`) || !strings.Contains(body, `"invalid_bearer_material"`) || !strings.Contains(body, `"missing_upstream_connection"`) {
			t.Fatalf("%s missing expected effective_authentication fields: %s", listPath, body)
		}
	}

	// 5. POST /credentials/{id}/refresh-models resolves inherited header auth and succeeds!
	refreshed := call(http.MethodPost, "/credentials/"+cred1ID+"/refresh-models", `{"native_interface":"anthropic"}`, http.StatusOK)
	if !strings.Contains(refreshed, `"claude-test"`) {
		t.Fatalf("refresh-models with inherited auth = %s", refreshed)
	}
	// cred2 refresh-models on openai -> invalid_material on field "material".
	badRefresh := call(http.MethodPost, "/credentials/"+cred2ID+"/refresh-models", `{"native_interface":"openai"}`, http.StatusBadRequest)
	if !strings.Contains(badRefresh, `"field":"material"`) || !strings.Contains(badRefresh, `"reason":"invalid_material"`) {
		t.Fatalf("unexpected invalid_bearer_material refresh error: %s", badRefresh)
	}

	// 6. PATCH /upstreams/{id} clearing openai default_authentication ->
	//    cred1 refresh-models on openai reports field connections.openai.default_authentication, reason missing_authentication;
	//    AND cred1's HMAC marks remain unchanged so PATCH with old baseline succeeds!
	var upDetail struct {
		Item  UpstreamItem               `json:"item"`
		Marks database.UpstreamEditMarks `json:"marks"`
	}
	if err := json.Unmarshal([]byte(call(http.MethodGet, "/upstreams/"+group.UpstreamID, "", http.StatusOK)), &upDetail); err != nil {
		t.Fatal(err)
	}
	if upDetail.Item.Connections[database.NativeOpenAI].DefaultAuthentication == nil ||
		upDetail.Marks.Connections[database.NativeOpenAI].DefaultAuthentication == "" {
		t.Fatalf("upstream detail missing default_authentication or mark: %+v", upDetail)
	}
	patchBody, _ := json.Marshal(database.UpstreamEdit{
		Connections: map[database.NativeInterface]database.UpstreamConnectionEdit{
			database.NativeOpenAI: {
				DefaultAuthentication: &database.FieldEdit[*database.UpstreamAuth]{
					Baseline: upDetail.Marks.Connections[database.NativeOpenAI].DefaultAuthentication,
					Value:    nil,
				},
			},
		},
	})
	call(http.MethodPatch, "/upstreams/"+group.UpstreamID, string(patchBody), http.StatusOK)

	missingDefRefresh := call(http.MethodPost, "/credentials/"+cred1ID+"/refresh-models", `{"native_interface":"openai"}`, http.StatusBadRequest)
	if !strings.Contains(missingDefRefresh, `"field":"connections.openai.default_authentication"`) || !strings.Contains(missingDefRefresh, `"reason":"missing_authentication"`) {
		t.Fatalf("unexpected missing_upstream_default refresh error: %s", missingDefRefresh)
	}

	// Verify cred1 marks unchanged and PATCH cred1 with pre-change baseline works.
	cred1AfterBody := call(http.MethodGet, "/credentials/"+cred1ID, "", http.StatusOK)
	if !strings.Contains(cred1AfterBody, `"issue":"missing_upstream_default"`) {
		t.Fatalf("expected missing_upstream_default in cred1 detail: %s", cred1AfterBody)
	}
	credPatch, _ := json.Marshal(database.UpstreamCredentialEdit{
		Authentication: map[database.NativeInterface]database.FieldEdit[*database.UpstreamAuth]{
			database.NativeOpenAI: {
				Baseline: cred1MarksBefore.Authentication[database.NativeOpenAI],
				Value:    &database.UpstreamAuth{Mode: database.UpstreamAuthBearer},
			},
		},
	})
	call(http.MethodPatch, "/credentials/"+cred1ID, string(credPatch), http.StatusOK)

	// 7. POST /minimal-access with inherited auth (failure when missing default, success when set).
	call(http.MethodPost, "/minimal-access", `{
		"upstream":{"connections":{"openai":{"base_url":"https://openai.test","endpoints":{"v1/responses":"/v1/responses"}}}},
		"credential":{"material":"tok","authentication":{"openai":{"mode":"inherit"}}}
	}`, http.StatusBadRequest)

	minCreated := call(http.MethodPost, "/minimal-access", `{
		"upstream":{"connections":{"openai":{"base_url":"https://openai.test","default_authentication":{"mode":"bearer"},"endpoints":{"v1/responses":"/v1/responses"}}}},
		"credential":{"material":"tok","authentication":{"openai":{"mode":"inherit"}}}
	}`, http.StatusCreated)
	var minIDs struct {
		CredentialID     string `json:"credential_id"`
		RequestProfileID string `json:"request_profile_id"`
	}
	if err := json.Unmarshal([]byte(minCreated), &minIDs); err != nil || minIDs.CredentialID == "" {
		t.Fatalf("decode minimal-access: %v %s", err, minCreated)
	}

	// 8. POST /credentials/{id}/replace supports inherit mode.
	var profileDoc struct {
		Item struct {
			TargetSelection struct {
				Credential struct {
					Allow []struct {
						ID string `json:"id"`
					} `json:"allow"`
				} `json:"credential"`
			} `json:"target_selection"`
		} `json:"item"`
		Marks struct {
			Conditions map[string]struct {
				Objects database.EditMark `json:"objects"`
			} `json:"conditions"`
		} `json:"marks"`
	}
	if err := json.Unmarshal([]byte(call(http.MethodGet, "/request-profiles/"+minIDs.RequestProfileID, "", http.StatusOK)), &profileDoc); err != nil {
		t.Fatal(err)
	}
	condID := profileDoc.Item.TargetSelection.Credential.Allow[0].ID
	var minCredDoc struct {
		Item struct {
			UpstreamID string `json:"upstream_id"`
		} `json:"item"`
	}
	if err := json.Unmarshal([]byte(call(http.MethodGet, "/credentials/"+minIDs.CredentialID, "", http.StatusOK)), &minCredDoc); err != nil {
		t.Fatal(err)
	}
	replaceBody := `{
		"credential":{"upstream_id":"` + minCredDoc.Item.UpstreamID + `","material":"tok-replaced","authentication":{"openai":{"mode":"inherit"}}},
		"references":[{"request_profile_id":"` + minIDs.RequestProfileID + `","condition_id":"` + condID + `","objects_baseline":"` + string(profileDoc.Marks.Conditions[condID].Objects) + `"}]
	}`
	call(http.MethodPost, "/credentials/"+minIDs.CredentialID+"/replace", replaceBody, http.StatusCreated)
}
