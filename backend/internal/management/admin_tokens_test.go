package management

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
	"relay-leaf/backend/internal/logging"
)

func bearerCall(handler http.Handler, method, path, body, authHeader string, cookie *http.Cookie, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "http://127.0.0.1"+Prefix+path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if authHeader != "" {
		req.Header.Set("Authorization", authHeader)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestAdminTokensHTTPScopeMatrixAndRedlines(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "tokens.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Initialize(ctx, "root", []byte("root-password-1")); err != nil {
		t.Fatal(err)
	}

	var logBuf lockedBuffer
	logger := logging.New(logging.Config{Level: slog.LevelDebug, Format: logging.FormatJSON}, &logBuf)

	rt := gateway.NewRuntime(store)
	rt.SetLogger(logger)
	if err := rt.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	admin := New(store, rt)
	admin.SetLogger(logger)

	loginRes := adminCall(admin, http.MethodPost, "/session", `{"username":"root","password":"root-password-1"}`, nil)
	if loginRes.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", loginRes.Code, loginRes.Body)
	}
	session := loginRes.Result().Cookies()[0]

	// Seed config fixtures via password session.
	proxyRes := adminCall(admin, http.MethodPost, "/proxies", `{"display_name":"p1","url":"http://proxy.example:8080","username":"u","password":"proxy-secret-value"}`, session)
	if proxyRes.Code != http.StatusCreated {
		t.Fatalf("create proxy: %d %s", proxyRes.Code, proxyRes.Body)
	}
	var proxyCreated struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(proxyRes.Body.Bytes(), &proxyCreated); err != nil {
		t.Fatal(err)
	}

	minRes := adminCall(admin, http.MethodPost, "/minimal-access", `{
		"upstream":{"connections":{"openai":{"base_url":"https://api.example.com","endpoints":{"v1/responses":"/v1/responses"}}}},
		"credential":{"authentication":{"openai":{"mode":"bearer"}},"material":"sk-upstream-secret-token-1234567890","model_access":{"openai":{"mode":"discovery","models":["gpt-test"]}}}
	}`, session)
	if minRes.Code != http.StatusCreated {
		t.Fatalf("create minimal-access: %d %s", minRes.Code, minRes.Body)
	}
	var minCreated struct {
		UpstreamID   string `json:"upstream_id"`
		CredentialID string `json:"credential_id"`
		ProfileID    string `json:"request_profile_id"`
		KeyID        string `json:"gateway_key_id"`
		Material     string `json:"material"`
	}
	if err := json.Unmarshal(minRes.Body.Bytes(), &minCreated); err != nil {
		t.Fatal(err)
	}

	modelRes := adminCall(admin, http.MethodPost, "/models", `{"request_name":"public-gpt","rules":[{"mode":"exact","pattern":"gpt-test"}]}`, session)
	if modelRes.Code != http.StatusCreated {
		t.Fatalf("create model: %d %s", modelRes.Code, modelRes.Body)
	}
	var modelCreated struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(modelRes.Body.Bytes(), &modelCreated); err != nil {
		t.Fatal(err)
	}

	policyRes := adminCall(admin, http.MethodPost, "/policies", `{"display_name":"noop","source":"def prepare_request(ctx):\n    pass\n"}`, session)
	if policyRes.Code != http.StatusCreated {
		t.Fatalf("create policy: %d %s", policyRes.Code, policyRes.Body)
	}
	var policyCreated struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(policyRes.Body.Bytes(), &policyCreated); err != nil {
		t.Fatal(err)
	}

	// Password session calling GET /admin-tokens/current must receive 403 forbidden.
	if res := adminCall(admin, http.MethodGet, "/admin-tokens/current", "", session); res.Code != http.StatusForbidden {
		t.Fatalf("session GET /admin-tokens/current = %d %s, want 403", res.Code, res.Body)
	}

	// Validation errors on POST /admin-tokens return 400 invalid_input RFC 9457 Problem Details with field.
	for _, tc := range []struct {
		body      string
		wantField string
	}{
		{`{"display_name":"","scopes":["read"]}`, "display_name"},
		{`{"display_name":"t","scopes":[]}`, "scopes"},
		{`{"display_name":"t","scopes":["read","read"]}`, "scopes"},
		{`{"display_name":"t","scopes":["bogus"]}`, "scopes"},
		{`{"display_name":"t","scopes":["read"],"expires_at":"not-a-time"}`, "expires_at"},
		{`{"display_name":"t","scopes":["read"],"expires_at":"2020-01-01T00:00:00Z"}`, "expires_at"},
	} {
		res := adminCall(admin, http.MethodPost, "/admin-tokens", tc.body, session)
		prob := decodeProblemResponse(t, res, http.StatusBadRequest, CodeInvalidInput)
		if prob.Field != tc.wantField {
			t.Fatalf("POST /admin-tokens(%s) = %d %s, want 400 field=%s", tc.body, res.Code, res.Body, tc.wantField)
		}
	}

	createToken := func(name string, scopes []string) (string, string) {
		t.Helper()
		payload, _ := json.Marshal(map[string]any{"display_name": name, "scopes": scopes})
		res := adminCall(admin, http.MethodPost, "/admin-tokens", string(payload), session)
		if res.Code != http.StatusCreated {
			t.Fatalf("create token %s = %d %s", name, res.Code, res.Body)
		}
		var out struct {
			ID    string              `json:"id"`
			Token string              `json:"token"`
			Item  database.AdminToken `json:"item"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(out.Token, database.AdminTokenPrefix) || out.Item.TokenPrefix != out.Token[:12] {
			t.Fatalf("unexpected created token response: %+v", out)
		}
		return out.ID, out.Token
	}

	readID, readRaw := createToken("Read Only", []string{database.AdminTokenScopeRead})
	writeID, writeRaw := createToken("Config Write Only", []string{database.AdminTokenScopeConfigWrite})
	bothID, bothRaw := createToken("Read And Write", []string{database.AdminTokenScopeConfigWrite, database.AdminTokenScopeRead})

	// List tokens via password session must not leak raw tokens.
	listRes := adminCall(admin, http.MethodGet, "/admin-tokens", "", session)
	if listRes.Code != http.StatusOK {
		t.Fatalf("GET /admin-tokens = %d %s", listRes.Code, listRes.Body)
	}
	for _, secret := range []string{readRaw, writeRaw, bothRaw} {
		if strings.Contains(listRes.Body.String(), secret) {
			t.Fatalf("GET /admin-tokens leaked raw token")
		}
	}

	// Unauthenticated GET /status still returns 200 with initialization only (no publication).
	unauthStatus := adminCall(admin, http.MethodGet, "/status", "", nil)
	if unauthStatus.Code != http.StatusOK || !strings.Contains(unauthStatus.Body.String(), `"initialized"`) ||
		strings.Contains(unauthStatus.Body.String(), `"publication"`) {
		t.Fatalf("unauthenticated GET /status = %d %s", unauthStatus.Code, unauthStatus.Body)
	}

	// Self-check GET /admin-tokens/current works for every valid token (case-insensitive scheme) and populates last_used_at.
	selfRes := bearerCall(admin, http.MethodGet, "/admin-tokens/current", "", "bearer "+readRaw, nil, nil)
	if selfRes.Code != http.StatusOK {
		t.Fatalf("GET /admin-tokens/current = %d %s", selfRes.Code, selfRes.Body)
	}
	var selfBody struct {
		Account database.AdminAccount `json:"account"`
		Token   database.AdminToken   `json:"token"`
	}
	if err := json.Unmarshal(selfRes.Body.Bytes(), &selfBody); err != nil {
		t.Fatal(err)
	}
	if selfBody.Account.Username != "root" || !selfBody.Account.Enabled ||
		selfBody.Token.DisplayName != "Read Only" || selfBody.Token.LastUsedAt == nil || selfBody.Token.RevokedAt != nil {
		t.Fatalf("unexpected /admin-tokens/current payload: %+v", selfBody)
	}

	// Expired token via HTTP immediately returns 401 authentication_required.
	shortExp := time.Now().UTC().Add(350 * time.Millisecond).Format(time.RFC3339Nano)
	expCreateRes := adminCall(admin, http.MethodPost, "/admin-tokens", `{"display_name":"Short Lived","scopes":["read"],"expires_at":"`+shortExp+`"}`, session)
	if expCreateRes.Code != http.StatusCreated {
		t.Fatalf("create short-lived token = %d %s", expCreateRes.Code, expCreateRes.Body)
	}
	var expCreated struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(expCreateRes.Body.Bytes(), &expCreated); err != nil {
		t.Fatal(err)
	}
	time.Sleep(450 * time.Millisecond)
	if res := bearerCall(admin, http.MethodGet, "/admin-tokens/current", "", "Bearer "+expCreated.Token, nil, nil); res.Code != http.StatusUnauthorized {
		t.Fatalf("expired token HTTP GET /admin-tokens/current = %d %s, want 401", res.Code, res.Body)
	}

	// Restart simulation: a fresh Server sharing the same store invalidates old cookie
	// sessions while persisted API tokens continue to authenticate.
	restarted := New(store, gateway.NewRuntime(store))
	if res := adminCall(restarted, http.MethodGet, "/upstreams", "", session); res.Code != http.StatusUnauthorized {
		t.Fatalf("restarted server accepted old cookie: %d", res.Code)
	}
	if res := bearerCall(restarted, http.MethodGet, "/admin-tokens/current", "", "Bearer "+readRaw, nil, nil); res.Code != http.StatusOK {
		t.Fatalf("restarted server rejected persisted API token: %d %s", res.Code, res.Body)
	}

	// Strict auth isolation: any Authorization header MUST NOT fall back to Cookie.
	for _, hdr := range []string{"Bearer invalid-token", "Basic dXNlcjpwYXNz", "Bearer " + database.AdminTokenPrefix + strings.Repeat("Z", 43)} {
		for _, path := range []string{"/status", "/upstreams", "/session"} {
			res := bearerCall(admin, http.MethodGet, path, "", hdr, session, nil)
			if res.Code != http.StatusUnauthorized {
				t.Fatalf("invalid Authorization %q with valid cookie on GET %s = %d %s, want 401", hdr, path, res.Code, res.Body)
			}
		}
	}

	// Cross-site Origin / Sec-Fetch-Site: allowed for Bearer, still rejected for Cookie.
	crossHeaders := map[string]string{
		"Origin":         "https://evil.example",
		"Sec-Fetch-Site": "cross-site",
	}
	if res := bearerCall(admin, http.MethodPost, "/upstreams", `{"display_name":"cookie-blocked"}`, "", session, crossHeaders); res.Code != http.StatusForbidden {
		t.Fatalf("cookie cross-site POST /upstreams = %d, want 403", res.Code)
	}
	crossBearerRes := bearerCall(admin, http.MethodPost, "/upstreams", `{"display_name":"bearer-cross-site"}`, "Bearer "+writeRaw, nil, crossHeaders)
	if crossBearerRes.Code != http.StatusCreated {
		t.Fatalf("bearer cross-site POST /upstreams = %d %s, want 201", crossBearerRes.Code, crossBearerRes.Body)
	}

	// Read-only token allowed reads (including read-only previews).
	readAllowed := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/status", ""},
		{http.MethodGet, "/admin-tokens/current", ""},
		{http.MethodGet, "/upstreams", ""},
		{http.MethodGet, "/upstreams/" + minCreated.UpstreamID, ""},
		{http.MethodGet, "/upstreams/" + minCreated.UpstreamID + "/credentials", ""},
		{http.MethodGet, "/credentials", ""},
		{http.MethodGet, "/credentials/" + minCreated.CredentialID, ""},
		{http.MethodGet, "/credentials/" + minCreated.CredentialID + "/qualification", ""},
		{http.MethodGet, "/credentials/" + minCreated.CredentialID + "/catalog-models?native_interface=openai", ""},
		{http.MethodGet, "/credentials/" + minCreated.CredentialID + "/catalog-status?native_interface=openai", ""},
		{http.MethodGet, "/request-profiles", ""},
		{http.MethodGet, "/request-profiles/" + minCreated.ProfileID, ""},
		{http.MethodGet, "/gateway-keys", ""},
		{http.MethodGet, "/gateway-keys/" + minCreated.KeyID, ""},
		{http.MethodGet, "/proxies", ""},
		{http.MethodGet, "/proxies/" + proxyCreated.ID, ""},
		{http.MethodGet, "/models", ""},
		{http.MethodGet, "/models/" + modelCreated.ID, ""},
		{http.MethodGet, "/policies", ""},
		{http.MethodGet, "/policies/" + policyCreated.ID, ""},
		{http.MethodGet, "/catalog", ""},
		{http.MethodGet, "/publication", ""},
		{http.MethodGet, "/runtime/health", ""},
		{http.MethodGet, "/runtime/in-flight", ""},
		{http.MethodGet, "/observations", ""},
		{http.MethodPost, "/upstream-models/filter-preview", `{"native_interface":"openai","model_access":{"mode":"discovery","models":["gpt-test"]},"models":["gpt-test"]}`},
		{http.MethodPost, "/labels/rename-preview", `{"dimension":"upstream","from":"a","to":"b"}`},
	}
	for _, tc := range readAllowed {
		res := bearerCall(admin, tc.method, tc.path, tc.body, "Bearer "+readRaw, nil, nil)
		if res.Code != http.StatusOK {
			t.Fatalf("read token %s %s = %d %s, want 200", tc.method, tc.path, res.Code, res.Body)
		}
	}

	// Read-only token must be denied all config writes.
	readDeniedWrites := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/upstreams", `{}`},
		{http.MethodPatch, "/upstreams/" + minCreated.UpstreamID, `{}`},
		{http.MethodDelete, "/upstreams/" + minCreated.UpstreamID, ""},
		{http.MethodPost, "/credentials", `{}`},
		{http.MethodPost, "/minimal-access", `{}`},
		{http.MethodPost, "/upstream-access", `{}`},
		{http.MethodPost, "/gateway-keys", `{}`},
		{http.MethodPost, "/proxies", `{}`},
		{http.MethodPost, "/models", `{}`},
		{http.MethodPost, "/labels/rename", `{}`},
		{http.MethodPost, "/catalog/refresh", `{}`},
		{http.MethodPost, "/upstream-models/preview", `{}`},
		{http.MethodPost, "/runtime/cooldowns/clear", `{"upstream_id":"` + minCreated.UpstreamID + `"}`},
	}
	for _, tc := range readDeniedWrites {
		res := bearerCall(admin, tc.method, tc.path, tc.body, "Bearer "+readRaw, nil, nil)
		if res.Code != http.StatusForbidden {
			t.Fatalf("read token %s %s = %d %s, want 403", tc.method, tc.path, res.Code, res.Body)
		}
	}

	// Write-only token can write configs & check status/current, but cannot read ordinary lists/details.
	for _, tc := range []struct {
		method string
		path   string
		body   string
		want   int
	}{
		{http.MethodGet, "/status", "", http.StatusOK},
		{http.MethodGet, "/admin-tokens/current", "", http.StatusOK},
		{http.MethodPost, "/credentials", `{"upstream_id":"` + minCreated.UpstreamID + `","material":"sk-write-only-created-1234567890"}`, http.StatusCreated},
		{http.MethodPost, "/runtime/cooldowns/clear", `{"upstream_id":"` + minCreated.UpstreamID + `"}`, http.StatusOK},
		{http.MethodGet, "/upstreams", "", http.StatusForbidden},
		{http.MethodGet, "/credentials", "", http.StatusForbidden},
		{http.MethodGet, "/gateway-keys", "", http.StatusForbidden},
		{http.MethodGet, "/proxies", "", http.StatusForbidden},
		{http.MethodGet, "/policies", "", http.StatusForbidden},
		{http.MethodGet, "/observations", "", http.StatusForbidden},
		{http.MethodPost, "/upstream-models/filter-preview", `{"native_interface":"openai","model_access":{"mode":"discovery","models":[]},"models":[]}`, http.StatusForbidden},
		{http.MethodPost, "/labels/rename-preview", `{"dimension":"upstream","from":"a","to":"b"}`, http.StatusForbidden},
	} {
		res := bearerCall(admin, tc.method, tc.path, tc.body, "Bearer "+writeRaw, nil, nil)
		if res.Code != tc.want {
			t.Fatalf("write-only token %s %s = %d %s, want %d", tc.method, tc.path, res.Code, res.Body, tc.want)
		}
	}

	// Permanent security redlines: ALL tokens (even read + config:write) MUST receive 403 forbidden.
	redlines := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/credentials/" + minCreated.CredentialID + "/secret", ""},
		{http.MethodGet, "/gateway-keys/" + minCreated.KeyID + "/secret", ""},
		{http.MethodGet, "/proxies/" + proxyCreated.ID + "/secret", ""},
		{http.MethodPost, "/policies", `{"display_name":"bad","source":"def prepare_request(ctx):\n    pass\n"}`},
		{http.MethodPatch, "/policies/" + policyCreated.ID, `{}`},
		{http.MethodDelete, "/policies/" + policyCreated.ID, ""},
		{http.MethodGet, "/accounts", ""},
		{http.MethodPost, "/accounts", `{"username":"x","password":"y"}`},
		{http.MethodPost, "/accounts/fake/state", `{"enabled":false}`},
		{http.MethodGet, "/session", ""},
		{http.MethodPost, "/session", `{"username":"root","password":"root-password-1"}`},
		{http.MethodDelete, "/session", ""},
		{http.MethodPost, "/session/password", `{"current_password":"a","new_password":"b"}`},
		{http.MethodGet, "/admin-tokens", ""},
		{http.MethodPost, "/admin-tokens", `{"display_name":"nested","scopes":["read"]}`},
		{http.MethodPost, "/admin-tokens/" + readID + "/revoke", `{}`},
		{http.MethodDelete, "/admin-tokens/" + readID, ""},
		{http.MethodPost, "/observations/clear", `{"scope":"main","until":"2026-01-01T00:00:00Z"}`},
		{http.MethodGet, "/unknown-future-route", ""},
	}
	for _, tok := range []struct {
		name string
		raw  string
	}{
		{"read", readRaw},
		{"config:write", writeRaw},
		{"both", bothRaw},
	} {
		for _, tc := range redlines {
			res := bearerCall(admin, tc.method, tc.path, tc.body, "Bearer "+tok.raw, nil, nil)
			assertProblemContentType(t, res)
			var prob Problem
			if res.Code != http.StatusForbidden || json.Unmarshal(res.Body.Bytes(), &prob) != nil ||
				prob.Type != "about:blank" || prob.Status != http.StatusForbidden || prob.Detail == "" || prob.Code != CodeForbidden {
				t.Fatalf("REDLINE VIOLATION: %s token on %s %s = %d %s, want 403 forbidden", tok.name, tc.method, tc.path, res.Code, res.Body)
			}
		}
	}

	// Revoke via HTTP (idempotent) & Delete via HTTP.
	revokeRes := adminCall(admin, http.MethodPost, "/admin-tokens/"+readID+"/revoke", "", session)
	if revokeRes.Code != http.StatusOK {
		t.Fatalf("revoke token = %d %s", revokeRes.Code, revokeRes.Body)
	}
	revokeAgain := adminCall(admin, http.MethodPost, "/admin-tokens/"+readID+"/revoke", `{}`, session)
	if revokeAgain.Code != http.StatusOK {
		t.Fatalf("idempotent revoke = %d %s", revokeAgain.Code, revokeAgain.Body)
	}
	if res := bearerCall(admin, http.MethodGet, "/admin-tokens/current", "", "Bearer "+readRaw, nil, nil); res.Code != http.StatusUnauthorized {
		t.Fatalf("revoked token still accepted: %d", res.Code)
	}

	delRes := adminCall(admin, http.MethodDelete, "/admin-tokens/"+writeID, "", session)
	if delRes.Code != http.StatusOK {
		t.Fatalf("delete token = %d %s", delRes.Code, delRes.Body)
	}
	if res := bearerCall(admin, http.MethodGet, "/admin-tokens/current", "", "Bearer "+writeRaw, nil, nil); res.Code != http.StatusUnauthorized {
		t.Fatalf("deleted token still accepted: %d", res.Code)
	}
	if res := adminCall(admin, http.MethodDelete, "/admin-tokens/"+writeID, "", session); res.Code != http.StatusNotFound {
		t.Fatalf("delete missing token = %d, want 404", res.Code)
	}

	// Password change: default preserves bothRaw; revoke_tokens:true revokes it.
	pwdKeep := adminCall(admin, http.MethodPost, "/session/password", `{"current_password":"root-password-1","new_password":"root-password-2"}`, session)
	if pwdKeep.Code != http.StatusOK {
		t.Fatalf("change password keep tokens = %d %s", pwdKeep.Code, pwdKeep.Body)
	}
	if res := bearerCall(admin, http.MethodGet, "/admin-tokens/current", "", "Bearer "+bothRaw, nil, nil); res.Code != http.StatusOK {
		t.Fatalf("password change with default revoke_tokens=false revoked token: %d %s", res.Code, res.Body)
	}
	reLogin := adminCall(admin, http.MethodPost, "/session", `{"username":"root","password":"root-password-2"}`, nil)
	if reLogin.Code != http.StatusOK {
		t.Fatalf("re-login = %d", reLogin.Code)
	}
	session2 := reLogin.Result().Cookies()[0]

	pwdRevoke := adminCall(admin, http.MethodPost, "/session/password", `{"current_password":"root-password-2","new_password":"root-password-3","revoke_tokens":true}`, session2)
	if pwdRevoke.Code != http.StatusOK {
		t.Fatalf("change password revoke tokens = %d %s", pwdRevoke.Code, pwdRevoke.Body)
	}
	if res := bearerCall(admin, http.MethodGet, "/admin-tokens/current", "", "Bearer "+bothRaw, nil, nil); res.Code != http.StatusUnauthorized {
		t.Fatalf("password change with revoke_tokens=true did not revoke token: %d", res.Code)
	}

	// Re-login as root, create operator account, issue operator token, disable operator -> revoked, re-enable -> stays revoked!
	reLogin3 := adminCall(admin, http.MethodPost, "/session", `{"username":"root","password":"root-password-3"}`, nil)
	if reLogin3.Code != http.StatusOK {
		t.Fatalf("re-login3 = %d", reLogin3.Code)
	}
	session3 := reLogin3.Result().Cookies()[0]

	opAcctRes := adminCall(admin, http.MethodPost, "/accounts", `{"username":"op2","password":"op2-password-1"}`, session3)
	if opAcctRes.Code != http.StatusCreated {
		t.Fatalf("create op2 = %d %s", opAcctRes.Code, opAcctRes.Body)
	}
	var opAcct struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(opAcctRes.Body.Bytes(), &opAcct); err != nil {
		t.Fatal(err)
	}
	opLogin := adminCall(admin, http.MethodPost, "/session", `{"username":"op2","password":"op2-password-1"}`, nil)
	if opLogin.Code != http.StatusOK {
		t.Fatalf("op2 login = %d", opLogin.Code)
	}
	opSession := opLogin.Result().Cookies()[0]
	opTokRes := adminCall(admin, http.MethodPost, "/admin-tokens", `{"display_name":"Op2 Bot","scopes":["read"]}`, opSession)
	if opTokRes.Code != http.StatusCreated {
		t.Fatalf("op2 create token = %d %s", opTokRes.Code, opTokRes.Body)
	}
	var opTok struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(opTokRes.Body.Bytes(), &opTok); err != nil {
		t.Fatal(err)
	}
	if res := bearerCall(admin, http.MethodGet, "/admin-tokens/current", "", "Bearer "+opTok.Token, nil, nil); res.Code != http.StatusOK {
		t.Fatalf("op2 token should work before disable: %d", res.Code)
	}
	if res := adminCall(admin, http.MethodPost, "/accounts/"+opAcct.ID+"/state", `{"enabled":false}`, session3); res.Code != http.StatusOK {
		t.Fatalf("disable op2 = %d %s", res.Code, res.Body)
	}
	if res := bearerCall(admin, http.MethodGet, "/admin-tokens/current", "", "Bearer "+opTok.Token, nil, nil); res.Code != http.StatusUnauthorized {
		t.Fatalf("op2 token must fail immediately after disable: %d", res.Code)
	}
	if res := adminCall(admin, http.MethodPost, "/accounts/"+opAcct.ID+"/state", `{"enabled":true}`, session3); res.Code != http.StatusOK {
		t.Fatalf("re-enable op2 = %d %s", res.Code, res.Body)
	}
	if res := bearerCall(admin, http.MethodGet, "/admin-tokens/current", "", "Bearer "+opTok.Token, nil, nil); res.Code != http.StatusUnauthorized {
		t.Fatalf("op2 old token resurrected after re-enable: %d", res.Code)
	}

	// Verify log redaction: NO raw token ever leaked, and auth_kind/token_id audit fields exist.
	rawLogs := logBuf.String()
	for _, secret := range []string{readRaw, writeRaw, bothRaw, opTok.Token, expCreated.Token, minCreated.Material} {
		if strings.Contains(rawLogs, secret) {
			t.Fatalf("SECURITY REDLINE VIOLATION: logs leaked secret %q", secret)
		}
	}
	entries := parseJSONLogLines(t, rawLogs)
	foundTokenAudit := false
	for _, entry := range findLogEntries(entries, "management.request.completed") {
		if entry["auth_kind"] == "token" && entry["token_id"] == bothID {
			foundTokenAudit = true
			break
		}
	}
	if !foundTokenAudit {
		t.Fatalf("expected management.request.completed with auth_kind=token and token_id=%s", bothID)
	}
}

func TestCredentialsAndGatewayKeysMaskedIdentifiersHTTP(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "masked.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Initialize(ctx, "root", []byte("root-pass")); err != nil {
		t.Fatal(err)
	}
	rt := gateway.NewRuntime(store)
	if err := rt.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	admin := New(store, rt)
	loginRes := adminCall(admin, http.MethodPost, "/session", `{"username":"root","password":"root-pass"}`, nil)
	if loginRes.Code != http.StatusOK {
		t.Fatalf("login failed: %d", loginRes.Code)
	}
	session := loginRes.Result().Cookies()[0]

	upRes := adminCall(admin, http.MethodPost, "/upstreams", `{"connections":{"openai":{"base_url":"https://api.example.com","endpoints":{"v1/responses":"/v1/responses"}}}}`, session)
	if upRes.Code != http.StatusCreated {
		t.Fatalf("create upstream: %d %s", upRes.Code, upRes.Body)
	}
	var up struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(upRes.Body.Bytes(), &up); err != nil {
		t.Fatal(err)
	}

	shortMat := "short11char"
	longMat := "sk-proj-1234567890abcdefghijklmnop"
	createCred := func(mat string) string {
		t.Helper()
		res := adminCall(admin, http.MethodPost, "/credentials", `{"upstream_id":"`+up.ID+`","material":"`+mat+`","authentication":{"openai":{"mode":"bearer"}}}`, session)
		if res.Code != http.StatusCreated {
			t.Fatalf("create cred: %d %s", res.Code, res.Body)
		}
		var out struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.ID
	}
	shortID := createCred(shortMat)
	longID := createCred(longMat)

	// Check GET /credentials, GET /upstreams/{id}/credentials, and GET /credentials/{id}.
	for _, listPath := range []string{"/credentials", "/upstreams/" + up.ID + "/credentials"} {
		res := adminCall(admin, http.MethodGet, listPath, "", session)
		if res.Code != http.StatusOK {
			t.Fatalf("GET %s = %d %s", listPath, res.Code, res.Body)
		}
		bodyText := res.Body.String()
		if strings.Contains(bodyText, shortMat) || strings.Contains(bodyText, longMat) {
			t.Fatalf("GET %s leaked plaintext material: %s", listPath, bodyText)
		}
		var out struct {
			Items []struct {
				ID                  string `json:"id"`
				MaterialSet         bool   `json:"material_set"`
				MaterialHint        string `json:"material_hint"`
				MaterialFingerprint string `json:"material_fingerprint"`
			} `json:"items"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil || len(out.Items) != 2 {
			t.Fatalf("GET %s decode = %d, %v", listPath, len(out.Items), err)
		}
		for _, item := range out.Items {
			if !item.MaterialSet {
				t.Fatalf("GET %s item %s missing material_set=true", listPath, item.ID)
			}
			switch item.ID {
			case shortID:
				if item.MaterialHint != "" || item.MaterialFingerprint != database.SecretFingerprint(shortMat) {
					t.Fatalf("GET %s short cred identifiers = %+v", listPath, item)
				}
			case longID:
				if item.MaterialHint != database.SecretHint(longMat) || item.MaterialFingerprint != database.SecretFingerprint(longMat) {
					t.Fatalf("GET %s long cred identifiers = %+v", listPath, item)
				}
			default:
				t.Fatalf("unexpected credential id %s", item.ID)
			}
		}
	}

	detailRes := adminCall(admin, http.MethodGet, "/credentials/"+longID, "", session)
	if detailRes.Code != http.StatusOK || strings.Contains(detailRes.Body.String(), longMat) {
		t.Fatalf("GET /credentials/%s = %d %s", longID, detailRes.Code, detailRes.Body)
	}
	var credDetail struct {
		Item struct {
			MaterialSet         bool   `json:"material_set"`
			MaterialHint        string `json:"material_hint"`
			MaterialFingerprint string `json:"material_fingerprint"`
		} `json:"item"`
	}
	if err := json.Unmarshal(detailRes.Body.Bytes(), &credDetail); err != nil ||
		!credDetail.Item.MaterialSet ||
		credDetail.Item.MaterialHint != database.SecretHint(longMat) ||
		credDetail.Item.MaterialFingerprint != database.SecretFingerprint(longMat) {
		t.Fatalf("GET /credentials detail unexpected: %+v (%v)", credDetail, err)
	}

	// Check GET /gateway-keys and GET /gateway-keys/{id}.
	profRes := adminCall(admin, http.MethodPost, "/request-profiles", `{"target_selection":{"upstream":{"allow_mode":"all"},"credential":{"allow_mode":"all"}}}`, session)
	if profRes.Code != http.StatusCreated {
		t.Fatalf("create profile: %d %s", profRes.Code, profRes.Body)
	}
	var prof struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(profRes.Body.Bytes(), &prof); err != nil {
		t.Fatal(err)
	}
	keyRes := adminCall(admin, http.MethodPost, "/gateway-keys", `{"request_profile_id":"`+prof.ID+`"}`, session)
	if keyRes.Code != http.StatusCreated {
		t.Fatalf("create key: %d %s", keyRes.Code, keyRes.Body)
	}
	var keyCreated struct {
		ID       string `json:"id"`
		Material string `json:"material"`
	}
	if err := json.Unmarshal(keyRes.Body.Bytes(), &keyCreated); err != nil || keyCreated.Material == "" {
		t.Fatalf("decode created key: %v", err)
	}
	wantKeyHint := database.SecretHint(keyCreated.Material)

	keysList := adminCall(admin, http.MethodGet, "/gateway-keys", "", session)
	if keysList.Code != http.StatusOK || strings.Contains(keysList.Body.String(), keyCreated.Material) {
		t.Fatalf("GET /gateway-keys = %d %s", keysList.Code, keysList.Body)
	}
	var keysListBody struct {
		Items []struct {
			ID           string `json:"id"`
			MaterialHint string `json:"material_hint"`
		} `json:"items"`
	}
	if err := json.Unmarshal(keysList.Body.Bytes(), &keysListBody); err != nil ||
		len(keysListBody.Items) != 1 || keysListBody.Items[0].MaterialHint != wantKeyHint {
		t.Fatalf("GET /gateway-keys unexpected: %+v (%v)", keysListBody, err)
	}

	keyDetail := adminCall(admin, http.MethodGet, "/gateway-keys/"+keyCreated.ID, "", session)
	if keyDetail.Code != http.StatusOK || strings.Contains(keyDetail.Body.String(), keyCreated.Material) {
		t.Fatalf("GET /gateway-keys/%s = %d %s", keyCreated.ID, keyDetail.Code, keyDetail.Body)
	}
	var keyDetailBody struct {
		Item struct {
			ID           string `json:"id"`
			MaterialHint string `json:"material_hint"`
		} `json:"item"`
	}
	if err := json.Unmarshal(keyDetail.Body.Bytes(), &keyDetailBody); err != nil ||
		keyDetailBody.Item.MaterialHint != wantKeyHint {
		t.Fatalf("GET /gateway-keys detail unexpected: %+v (%v)", keyDetailBody, err)
	}
}
