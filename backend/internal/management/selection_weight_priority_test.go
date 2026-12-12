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

func TestManagementWeightPriorityAPIs(t *testing.T) {
	store, err := database.Open(t.Context(), database.Config{SQLitePath: filepath.Join(t.TempDir(), "mgmt-wp.db")}, database.ReadWriteCreate)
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
			t.Fatalf("%s %s: got %d (%s), want %d", method, path, res.Code, res.Body.String(), status)
		}
		return res.Body.String()
	}

	// 1. Minimal access carries upstream & credential weight/priority.
	minResp := call(http.MethodPost, "/minimal-access", `{
		"upstream": {
			"runtime_settings": {"weight": 3, "priority": 10},
			"connections": {"responses": {"base_url": "https://min.test", "endpoints": {"v1/generate": "/v1/responses"}}}
		},
		"credential": {
			"material": "sk-min",
			"weight": 4,
			"priority": 8,
			"authentication": {"responses": {"mode": "bearer"}}
		}
	}`, http.StatusCreated)
	var minIDs struct {
		UpstreamID       string `json:"upstream_id"`
		CredentialID     string `json:"credential_id"`
		RequestProfileID string `json:"request_profile_id"`
	}
	if err := json.Unmarshal([]byte(minResp), &minIDs); err != nil {
		t.Fatal(err)
	}

	// Verify upstream readback.
	upResp := call(http.MethodGet, "/upstreams/"+minIDs.UpstreamID, "", http.StatusOK)
	if !strings.Contains(upResp, `"weight":3`) || !strings.Contains(upResp, `"priority":10`) {
		t.Fatalf("expected upstream weight=3 priority=10 in %s", upResp)
	}

	// Verify credential readback & independent marks PATCH.
	credResp := call(http.MethodGet, "/credentials/"+minIDs.CredentialID, "", http.StatusOK)
	var credDetail struct {
		Item struct {
			Weight   int `json:"weight"`
			Priority int `json:"priority"`
		} `json:"item"`
		Marks struct {
			Weight   string `json:"weight"`
			Priority string `json:"priority"`
		} `json:"marks"`
	}
	if err := json.Unmarshal([]byte(credResp), &credDetail); err != nil {
		t.Fatal(err)
	}
	if credDetail.Item.Weight != 4 || credDetail.Item.Priority != 8 {
		t.Fatalf("unexpected credential detail: %+v", credDetail.Item)
	}
	if credDetail.Marks.Weight == "" || credDetail.Marks.Priority == "" {
		t.Fatalf("expected non-empty weight/priority marks: %+v", credDetail.Marks)
	}
	call(http.MethodPatch, "/credentials/"+minIDs.CredentialID, `{
		"weight": {"baseline": "`+credDetail.Marks.Weight+`", "value": 9},
		"priority": {"baseline": "`+credDetail.Marks.Priority+`", "value": 0}
	}`, http.StatusOK)

	// 2. Upstream access group carries credential weight/priority.
	accessResp := call(http.MethodPost, "/upstream-access", `{
		"upstream": {
			"runtime_settings": {"weight": 2, "priority": 5},
			"connections": {"responses": {"base_url": "https://grp.test", "endpoints": {"v1/generate": "/v1/responses"}}}
		},
		"credentials": [{
			"material": "sk-grp",
			"weight": 6,
			"priority": 12,
			"authentication": {"responses": {"mode": "bearer"}}
		}]
	}`, http.StatusCreated)
	var accessIDs struct {
		CredentialIDs []string `json:"credential_ids"`
	}
	if err := json.Unmarshal([]byte(accessResp), &accessIDs); err != nil {
		t.Fatal(err)
	}
	grpCredResp := call(http.MethodGet, "/credentials/"+accessIDs.CredentialIDs[0], "", http.StatusOK)
	if !strings.Contains(grpCredResp, `"weight":6`) || !strings.Contains(grpCredResp, `"priority":12`) {
		t.Fatalf("expected group credential weight=6 priority=12 in %s", grpCredResp)
	}

	// 3. Request profile with credential_priorities.
	profResp := call(http.MethodPost, "/request-profiles", `{
		"allow_native_passthrough": true,
		"target_selection": {
			"upstream": {"allow_mode": "all"},
			"credential": {"allow_mode": "all"}
		},
		"routing": {
			"selection": "priority",
			"upstream_priorities": {"`+minIDs.UpstreamID+`": 0},
			"credential_priorities": {"`+minIDs.CredentialID+`": 15}
		}
	}`, http.StatusCreated)
	var profCreated struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(profResp), &profCreated); err != nil {
		t.Fatal(err)
	}
	profDetail := call(http.MethodGet, "/request-profiles/"+profCreated.ID, "", http.StatusOK)
	if !strings.Contains(profDetail, `"credential_priorities":{"`+minIDs.CredentialID+`":15}`) {
		t.Fatalf("expected credential_priorities in %s", profDetail)
	}

	// 4. A10: Invalid values rejected with 400 invalid_input across upstream, credential, and profile.
	for _, tc := range []struct {
		name, path, body string
	}{
		{"upstream negative weight", "/upstreams", `{"runtime_settings":{"weight":-1},"connections":{"responses":{"base_url":"https://bad.test"}}}`},
		{"upstream weight too large", "/upstreams", `{"runtime_settings":{"weight":1000001},"connections":{"responses":{"base_url":"https://bad.test"}}}`},
		{"upstream negative priority", "/upstreams", `{"runtime_settings":{"priority":-1},"connections":{"responses":{"base_url":"https://bad.test"}}}`},
		{"credential negative weight", "/credentials", `{"upstream_id":"` + minIDs.UpstreamID + `","material":"sk-x","weight":-1}`},
		{"credential weight too large", "/credentials", `{"upstream_id":"` + minIDs.UpstreamID + `","material":"sk-x","weight":1000001}`},
		{"credential negative priority", "/credentials", `{"upstream_id":"` + minIDs.UpstreamID + `","material":"sk-x","priority":-1}`},
		{"profile negative credential priority", "/request-profiles", `{"target_selection":{"upstream":{"allow_mode":"all"},"credential":{"allow_mode":"all"}},"routing":{"selection":"priority","credential_priorities":{"1":-1}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := call(http.MethodPost, tc.path, tc.body, http.StatusBadRequest)
			if !strings.Contains(body, `"invalid_input"`) {
				t.Fatalf("expected invalid_input error, got %s", body)
			}
		})
	}
}
