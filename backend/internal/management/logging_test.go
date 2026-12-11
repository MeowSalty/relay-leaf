package management

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"relay-leaf/backend/internal/adminweb"
	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
	"relay-leaf/backend/internal/logging"
)

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func parseJSONLogLines(t *testing.T, raw string) []map[string]any {
	t.Helper()
	var entries []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("invalid JSON log line %q: %v", line, err)
		}
		entries = append(entries, entry)
	}
	return entries
}

func findLogEntries(entries []map[string]any, msg string) []map[string]any {
	var matched []map[string]any
	for _, entry := range entries {
		if entry["msg"] == msg {
			matched = append(matched, entry)
		}
	}
	return matched
}

func TestManagementStructuredLoggingAndRedaction(t *testing.T) {
	const (
		adminUsername        = "keeper-admin"
		adminPassword        = "admin-top-secret-password-991"
		failedUsername       = "secret-typed-in-username-box"
		failedPassword       = "wrong-super-secret-pass"
		secondAdminPassword  = "second-admin-pass-882"
		rotatedAdminPassword = "new-admin-pass-773"
		upstreamMaterial1    = "cred-secret-material-xyz"
		upstreamMaterial2    = "access-cred-secret-456"
		querySecret          = "query-secret-never-log-123"
	)

	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "relay.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Initialize(ctx, adminUsername, []byte(adminPassword)); err != nil {
		t.Fatal(err)
	}

	var logBuf lockedBuffer
	logger := logging.New(logging.Config{Level: slog.LevelDebug, Format: logging.FormatJSON}, &logBuf)

	runtime := gateway.NewRuntime(store)
	runtime.SetLogger(logger)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}

	admin := New(store, runtime)
	admin.SetLogger(logger)

	// 1. Cross-origin rejection (403)
	crossOriginReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1"+Prefix+"/session?leak="+querySecret, strings.NewReader(`{"username":"`+adminUsername+`","password":"`+adminPassword+`"}`))
	crossOriginReq.Header.Set("Content-Type", "application/json")
	crossOriginReq.Header.Set("Origin", "https://evil.example")
	crossOriginRes := httptest.NewRecorder()
	admin.ServeHTTP(crossOriginRes, crossOriginReq)
	if crossOriginRes.Code != http.StatusForbidden {
		t.Fatalf("cross-origin status = %d, want 403", crossOriginRes.Code)
	}

	// 2. Failed login (401) - must NOT log password or failed username (OQ-3)
	badLogin := adminCall(admin, http.MethodPost, "/session?leak="+querySecret, `{"username":"`+failedUsername+`","password":"`+failedPassword+`"}`, nil)
	if badLogin.Code != http.StatusUnauthorized {
		t.Fatalf("bad login status = %d, want 401", badLogin.Code)
	}

	// 3. Successful login (200)
	goodLogin := adminCall(admin, http.MethodPost, "/session", `{"username":"`+adminUsername+`","password":"`+adminPassword+`"}`, nil)
	if goodLogin.Code != http.StatusOK {
		t.Fatalf("good login status = %d: %s", goodLogin.Code, goodLogin.Body)
	}
	cookies := goodLogin.Result().Cookies()
	if len(cookies) == 0 || cookies[0].Value == "" {
		t.Fatal("expected session cookie on login")
	}
	session := cookies[0]
	var loginView struct {
		Account struct {
			ID string `json:"id"`
		} `json:"account"`
	}
	if err := json.Unmarshal(goodLogin.Body.Bytes(), &loginView); err != nil || loginView.Account.ID == "" {
		t.Fatalf("unmarshal login response: %v", err)
	}
	accountID := loginView.Account.ID

	// 4. Create minimal access (generates Gateway Key + saves upstream credential material)
	minimalRes := adminCall(admin, http.MethodPost, "/minimal-access?leak="+querySecret, `{
"upstream":{"connections":{"messages":{"base_url":"https://api.example.com/v1","endpoints":{"v1/generate":"/messages"}}}},
"credential":{"authentication":{"messages":{"mode":"bearer"}},"material":"`+upstreamMaterial1+`","model_access":{"messages":{"mode":"discovery","models":["claude-test"]}}},
"allow_native_passthrough":true}`, session)
	if minimalRes.Code != http.StatusCreated {
		t.Fatalf("minimal-access status = %d: %s", minimalRes.Code, minimalRes.Body)
	}
	var minimalBody struct {
		CredentialID string `json:"credential_id"`
		GatewayKeyID string `json:"gateway_key_id"`
		Material     string `json:"material"`
	}
	if err := json.Unmarshal(minimalRes.Body.Bytes(), &minimalBody); err != nil || minimalBody.Material == "" {
		t.Fatalf("minimal-access decode: %v", err)
	}
	gatewayKeyMaterial := minimalBody.Material

	// Exercise explicit secret-read endpoints to ensure secret materials never leak to logs
	for _, secretPath := range []string{"/credentials/" + minimalBody.CredentialID + "/secret", "/gateway-keys/" + minimalBody.GatewayKeyID + "/secret"} {
		secRes := adminCall(admin, http.MethodGet, secretPath, "", session)
		if secRes.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d", secretPath, secRes.Code)
		}
	}

	// Verify preset request_id from upstream middleware is preserved
	presetReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+Prefix+"/status", nil)
	presetReq.AddCookie(session)
	presetReq = presetReq.WithContext(logging.WithRequestID(presetReq.Context(), "preset-req-id-42"))
	presetRes := httptest.NewRecorder()
	admin.ServeHTTP(presetRes, presetReq)
	if presetRes.Code != http.StatusOK {
		t.Fatalf("preset request status = %d", presetRes.Code)
	}

	// 5. Create upstream via POST /upstream-access
	upstreamRes := adminCall(admin, http.MethodPost, "/upstream-access", `{
"upstream":{"default_base_url":"https://upstream2.example.com","connections":{"responses":{"endpoints":{"v1/generate":"/v1/responses"}}}},
"credentials":[{"material":"`+upstreamMaterial2+`","authentication":{"responses":{"mode":"bearer"}}}]}`, session)
	if upstreamRes.Code != http.StatusCreated {
		t.Fatalf("upstream-access status = %d: %s", upstreamRes.Code, upstreamRes.Body)
	}

	// 6. Account creation & state change
	createAcctRes := adminCall(admin, http.MethodPost, "/accounts", `{"username":"operator2","password":"`+secondAdminPassword+`"}`, session)
	if createAcctRes.Code != http.StatusCreated {
		t.Fatalf("create account status = %d: %s", createAcctRes.Code, createAcctRes.Body)
	}
	var createdAcct struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(createAcctRes.Body.Bytes(), &createdAcct); err != nil || createdAcct.ID == "" {
		t.Fatalf("decode created account: %v", err)
	}
	disableAcctRes := adminCall(admin, http.MethodPost, "/accounts/"+createdAcct.ID+"/state", `{"enabled":false}`, session)
	if disableAcctRes.Code != http.StatusOK {
		t.Fatalf("disable account status = %d: %s", disableAcctRes.Code, disableAcctRes.Body)
	}

	// 7. Clear observations
	until := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano)
	clearRes := adminCall(admin, http.MethodPost, "/observations/clear", `{"scope":"main","until":"`+until+`"}`, session)
	if clearRes.Code != http.StatusOK {
		t.Fatalf("observations clear status = %d: %s", clearRes.Code, clearRes.Body)
	}

	// 8. Change password (rotates auth generation); old session hits DeliverAdmin revocation at response boundary
	pwdRes := adminCall(admin, http.MethodPost, "/session/password", `{"current_password":"`+adminPassword+`","new_password":"`+rotatedAdminPassword+`"}`, session)
	if pwdRes.Code != http.StatusOK {
		t.Fatalf("change password status = %d: %s", pwdRes.Code, pwdRes.Body)
	}
	revokedRes := adminCall(admin, http.MethodGet, "/publication", "", session)
	if revokedRes.Code != http.StatusUnauthorized {
		t.Fatalf("revoked session status = %d, want 401", revokedRes.Code)
	}
	reLogin := adminCall(admin, http.MethodPost, "/session", `{"username":"`+adminUsername+`","password":"`+rotatedAdminPassword+`"}`, nil)
	if reLogin.Code != http.StatusOK {
		t.Fatalf("re-login status = %d: %s", reLogin.Code, reLogin.Body)
	}
	session2 := reLogin.Result().Cookies()[0]

	// 9. Logout (204)
	logoutRes := adminCall(admin, http.MethodDelete, "/session", "", session2)
	if logoutRes.Code != http.StatusNoContent {
		t.Fatalf("logout status = %d, want 204", logoutRes.Code)
	}

	// 10. Re-login, then close DB store to trigger an unmapped 503 internal error
	loginBeforeClose := adminCall(admin, http.MethodPost, "/session", `{"username":"`+adminUsername+`","password":"`+rotatedAdminPassword+`"}`, nil)
	if loginBeforeClose.Code != http.StatusOK {
		t.Fatalf("login before close status = %d", loginBeforeClose.Code)
	}
	session3 := loginBeforeClose.Result().Cookies()[0]
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	internalErrRes := adminCall(admin, http.MethodGet, "/status?leak="+querySecret, "", session3)
	if internalErrRes.Code != http.StatusServiceUnavailable {
		t.Fatalf("closed store status = %d, want 503: %s", internalErrRes.Code, internalErrRes.Body)
	}

	// 11. Exercise adminweb.Handler() with context logger
	adminWebHandler := logging.HTTPMiddleware(logger, "adminweb", adminweb.Handler())
	webReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/admin/?leak="+querySecret, nil)
	webRes := httptest.NewRecorder()
	adminWebHandler.ServeHTTP(webRes, webReq)
	if webRes.Code != http.StatusServiceUnavailable && webRes.Code != http.StatusOK {
		t.Fatalf("unexpected adminweb status = %d", webRes.Code)
	}

	rawLogs := logBuf.String()
	for _, forbidden := range []string{
		adminPassword,
		failedUsername,
		failedPassword,
		secondAdminPassword,
		rotatedAdminPassword,
		session.Value,
		session2.Value,
		session3.Value,
		gatewayKeyMaterial,
		upstreamMaterial1,
		upstreamMaterial2,
		querySecret,
	} {
		if forbidden != "" && strings.Contains(rawLogs, forbidden) {
			t.Fatalf("SECURITY REDLINE VIOLATION: log output leaked sensitive value %q\nLogs:\n%s", forbidden, rawLogs)
		}
	}

	entries := parseJSONLogLines(t, rawLogs)

	requireEvent := func(msg, wantLevel string) []map[string]any {
		t.Helper()
		matched := findLogEntries(entries, msg)
		if len(matched) == 0 {
			t.Fatalf("missing expected log event %q in logs:\n%s", msg, rawLogs)
		}
		for _, e := range matched {
			if reqID, _ := e["request_id"].(string); reqID == "" {
				t.Fatalf("event %q missing non-empty request_id: %+v", msg, e)
			}
		}
		if wantLevel != "" && matched[0]["level"] != wantLevel {
			t.Fatalf("event %q level = %v, want %s (%+v)", msg, matched[0]["level"], wantLevel, matched[0])
		}
		return matched
	}

	originEntries := requireEvent("management.auth.origin_rejected", "WARN")
	if originEntries[0]["path"] != Prefix+"/session" {
		t.Fatalf("origin_rejected path = %v, want %s/session", originEntries[0]["path"], Prefix)
	}

	loginFailed := requireEvent("management.auth.login_failed", "WARN")
	if loginFailed[0]["reason"] != "invalid_credentials" {
		t.Fatalf("login_failed reason = %v, want invalid_credentials", loginFailed[0]["reason"])
	}
	if _, hasUsername := loginFailed[0]["username"]; hasUsername {
		t.Fatalf("login_failed must not include username attribute: %+v", loginFailed[0])
	}

	loginOK := requireEvent("management.auth.login_succeeded", "INFO")
	if loginOK[0]["account_id"] != accountID {
		t.Fatalf("login_succeeded account_id = %v, want %s", loginOK[0]["account_id"], accountID)
	}

	logoutEntries := requireEvent("management.auth.logout", "INFO")
	if logoutEntries[0]["account_id"] != accountID {
		t.Fatalf("logout account_id = %v, want %s", logoutEntries[0]["account_id"], accountID)
	}

	configChanged := requireEvent("management.config.changed", "INFO")
	foundUpstreamAccess := false
	for _, entry := range configChanged {
		if entry["path"] == Prefix+"/upstream-access" && entry["account_id"] == accountID {
			foundUpstreamAccess = true
		}
	}
	if !foundUpstreamAccess {
		t.Fatalf("expected management.config.changed for %s/upstream-access, got %+v", Prefix, configChanged)
	}

	acctCreated := requireEvent("management.account.created", "INFO")
	if acctCreated[0]["account_id"] != accountID || acctCreated[0]["target_account_id"] != createdAcct.ID {
		t.Fatalf("unexpected account.created fields: %+v", acctCreated[0])
	}
	requireEvent("management.account.state_changed", "INFO")
	requireEvent("management.account.password_changed", "INFO")

	revoked := requireEvent("management.auth.revoked_at_delivery", "WARN")
	if revoked[0]["account_id"] != accountID || revoked[0]["path"] != Prefix+"/publication" {
		t.Fatalf("unexpected revoked_at_delivery fields: %+v", revoked[0])
	}

	foundPresetID := false
	for _, entry := range findLogEntries(entries, "management.request.completed") {
		if entry["request_id"] == "preset-req-id-42" {
			foundPresetID = true
		}
	}
	if !foundPresetID {
		t.Fatalf("expected preset request_id to be preserved in management.request.completed")
	}

	cleared := requireEvent("management.observations.cleared", "INFO")
	if cleared[0]["scope"] != "main" || cleared[0]["logical_complete"] != true || cleared[0]["physical_complete"] != true {
		t.Fatalf("unexpected observations.cleared fields: %+v", cleared[0])
	}

	internalErrs := requireEvent("management.internal_error", "ERROR")
	if errText, _ := internalErrs[0]["err"].(string); errText == "" {
		t.Fatalf("management.internal_error missing underlying err: %+v", internalErrs[0])
	}
	if internalErrs[0]["path"] != Prefix+"/status" {
		t.Fatalf("management.internal_error path = %v, want %s/status", internalErrs[0]["path"], Prefix)
	}

	// Verify 503 request summary shares the exact same request_id and ERROR level
	completed := requireEvent("management.request.completed", "")
	found503Summary := false
	for _, entry := range completed {
		if entry["request_id"] == internalErrs[0]["request_id"] {
			found503Summary = true
			if entry["level"] != "ERROR" || entry["status"] != float64(http.StatusServiceUnavailable) || entry["error_code"] != "unavailable" {
				t.Fatalf("unexpected 503 request.completed entry: %+v", entry)
			}
		}
	}
	if !found503Summary {
		t.Fatalf("missing matching management.request.completed for 503 request_id=%v", internalErrs[0]["request_id"])
	}

	if webRes.Code == http.StatusServiceUnavailable {
		webUnavailable := requireEvent("adminweb.assets_unavailable", "WARN")
		if webUnavailable[0]["path"] != "/admin/" {
			t.Fatalf("adminweb.assets_unavailable path = %v, want /admin/", webUnavailable[0]["path"])
		}
	} else {
		requireEvent("adminweb.request.served", "DEBUG")
	}
}

func TestManagementSessionCapacityLogging(t *testing.T) {
	store := newManagementTestStore(t)
	var logBuf lockedBuffer
	logger := logging.New(logging.Config{Level: slog.LevelDebug, Format: logging.FormatJSON}, &logBuf)

	admin := New(store, gateway.NewRuntime(store))
	admin.SetLogger(logger)

	expires := time.Now().Add(time.Hour)
	admin.gate.Lock()
	for i := range maxSessions {
		admin.sessions["tok-"+strings.Repeat("x", 4)+string(rune('a'+(i%26)))+strings.Repeat("0", i%7)+string(rune(i))] = database.AdminAuthorization{
			AccountID: "acct-dummy",
			Expires:   expires,
		}
	}
	for len(admin.sessions) < maxSessions {
		admin.sessions[time.Now().Format(time.RFC3339Nano)+string(rune(len(admin.sessions)))] = database.AdminAuthorization{
			AccountID: "acct-dummy",
			Expires:   expires,
		}
	}
	admin.gate.Unlock()

	res := adminCall(admin, http.MethodPost, "/session", `{"username":"fixture","password":"fixture-password"}`, nil)
	if res.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when session table full, got %d: %s", res.Code, res.Body)
	}
	if strings.Contains(logBuf.String(), "fixture-password") {
		t.Fatal("password leaked on session capacity failure")
	}
	entries := parseJSONLogLines(t, logBuf.String())
	capEntries := findLogEntries(entries, "management.auth.session_capacity_exceeded")
	if len(capEntries) != 1 || capEntries[0]["level"] != "WARN" {
		t.Fatalf("expected 1 WARN management.auth.session_capacity_exceeded, got %+v", capEntries)
	}
	if len(findLogEntries(entries, "management.internal_error")) != 0 {
		t.Fatalf("known session capacity guard should not emit management.internal_error")
	}
}
