package management

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
	"relay-leaf/backend/internal/logging"
)

func TestSystemSettingsOverviewMaintenanceLogLevelAndTokenRedlines(t *testing.T) {
	ctx := t.Context()
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "system.db")
	catalogDir := filepath.Join(tmpDir, "catalog")
	store, err := database.Open(ctx, database.Config{SQLitePath: dbPath, CatalogDir: catalogDir}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Initialize(ctx, "root", []byte("root-password-123")); err != nil {
		t.Fatal(err)
	}

	var logBuf lockedBuffer
	logger, logCtrl := logging.NewWithController(logging.Config{Level: slog.LevelInfo, Format: logging.FormatJSON}, &logBuf)
	t.Cleanup(logCtrl.Close)

	rt := gateway.NewRuntime(store)
	rt.SetLogger(logger)
	if err := rt.Refresh(ctx); err != nil {
		t.Fatal(err)
	}

	admin := New(store, rt)
	admin.SetLogger(logger)
	admin.SetLogController(logCtrl)
	admin.SetBuildInfo("1.2.3", "abc1234", "2026-12-18T00:00:00Z")
	admin.SetEnvLocks(map[string]string{
		"observation.main_ttl_sec": "RELAY_LEAF_OBSERVATION_TTL",
	})

	// Login via password session.
	loginRes := adminCall(admin, http.MethodPost, "/session", `{"username":"root","password":"root-password-123"}`, nil)
	if loginRes.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", loginRes.Code, loginRes.Body)
	}
	session := loginRes.Result().Cookies()[0]

	// Create 3 API tokens: read-only, config:write-only, and both.
	createToken := func(name string, scopes []string) (string, string) {
		body, _ := json.Marshal(map[string]any{"display_name": name, "scopes": scopes})
		res := adminCall(admin, http.MethodPost, "/admin-tokens", string(body), session)
		if res.Code != http.StatusCreated {
			t.Fatalf("create token %s failed: %d %s", name, res.Code, res.Body)
		}
		var out struct {
			ID    string `json:"id"`
			Token string `json:"token"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.ID, "Bearer " + out.Token
	}
	_, readAuth := createToken("reader", []string{database.AdminTokenScopeRead})
	_, writeAuth := createToken("writer", []string{database.AdminTokenScopeConfigWrite})
	revID, bothAuth := createToken("both", []string{database.AdminTokenScopeRead, database.AdminTokenScopeConfigWrite})

	// 1. Permission matrix & redlines.
	for _, tc := range []struct {
		name   string
		method string
		path   string
		body   string
		auth   string
		want   int
	}{
		{"read token GET /system/settings", http.MethodGet, "/system/settings", "", readAuth, http.StatusOK},
		{"read token GET /system/overview", http.MethodGet, "/system/overview", "", readAuth, http.StatusOK},
		{"read token PATCH /system/settings", http.MethodPatch, "/system/settings", `{}`, readAuth, http.StatusForbidden},
		{"read token POST /system/maintenance/cleanup", http.MethodPost, "/system/maintenance/cleanup", `{"action":"observations_trim"}`, readAuth, http.StatusForbidden},
		{"read token POST /runtime/log-level", http.MethodPost, "/runtime/log-level", `{"level":"debug"}`, readAuth, http.StatusForbidden},

		{"write token GET /system/settings", http.MethodGet, "/system/settings", "", writeAuth, http.StatusForbidden},
		{"write token GET /system/overview", http.MethodGet, "/system/overview", "", writeAuth, http.StatusForbidden},
		{"write token PATCH /system/settings", http.MethodPatch, "/system/settings", `{}`, writeAuth, http.StatusForbidden},
		{"write token POST /system/maintenance/cleanup", http.MethodPost, "/system/maintenance/cleanup", `{"action":"observations_trim"}`, writeAuth, http.StatusForbidden},
		{"write token POST /runtime/log-level", http.MethodPost, "/runtime/log-level", `{"level":"debug"}`, writeAuth, http.StatusForbidden},
		{"write token POST /runtime/cooldowns/clear all", http.MethodPost, "/runtime/cooldowns/clear", `{"scope":"all"}`, writeAuth, http.StatusOK},

		{"both token GET /system/settings", http.MethodGet, "/system/settings", "", bothAuth, http.StatusOK},
		{"both token GET /system/overview", http.MethodGet, "/system/overview", "", bothAuth, http.StatusOK},
		{"both token PATCH /system/settings", http.MethodPatch, "/system/settings", `{}`, bothAuth, http.StatusForbidden},
		{"both token POST /system/maintenance/cleanup", http.MethodPost, "/system/maintenance/cleanup", `{"action":"observations_trim"}`, bothAuth, http.StatusForbidden},
		{"both token POST /runtime/log-level", http.MethodPost, "/runtime/log-level", `{"level":"debug"}`, bothAuth, http.StatusForbidden},
	} {
		rec := bearerCall(admin, tc.method, tc.path, tc.body, tc.auth, nil, nil)
		if rec.Code != tc.want {
			t.Errorf("%s: status = %d, want %d (body=%s)", tc.name, rec.Code, tc.want, rec.Body.String())
		}
	}

	// 2. GET /system/settings via password session.
	getRes := adminCall(admin, http.MethodGet, "/system/settings", "", session)
	if getRes.Code != http.StatusOK {
		t.Fatalf("GET /system/settings: %d %s", getRes.Code, getRes.Body)
	}
	var gotSettings systemSettingsResponse
	if err := json.Unmarshal(getRes.Body.Bytes(), &gotSettings); err != nil {
		t.Fatal(err)
	}
	if gotSettings.EnvLocks["observation.main_ttl_sec"] != "RELAY_LEAF_OBSERVATION_TTL" {
		t.Fatalf("expected env_locks populated, got %+v", gotSettings.EnvLocks)
	}

	// 3. PATCH /system/settings: locked field fails with 400 + reason=env_locked.
	lockedObs := gotSettings.Item.Observation
	lockedObs.MainTTLSec = 3600
	lockedBody, _ := json.Marshal(map[string]any{
		"observation": map[string]any{"baseline": gotSettings.Marks.Observation, "value": lockedObs},
	})
	lockedRes := adminCall(admin, http.MethodPatch, "/system/settings", string(lockedBody), session)
	if lockedRes.Code != http.StatusBadRequest || !strings.Contains(lockedRes.Body.String(), `"env_locked"`) || !strings.Contains(lockedRes.Body.String(), `"observation.main_ttl_sec"`) {
		t.Fatalf("expected 400 env_locked, got %d %s", lockedRes.Code, lockedRes.Body)
	}

	// 4. PATCH /system/settings: stale baseline returns 409 edit_baseline.
	staleBody, _ := json.Marshal(map[string]any{
		"lifetimes": map[string]any{"baseline": "stale-mark", "value": gotSettings.Item.Lifetimes},
	})
	staleRes := adminCall(admin, http.MethodPatch, "/system/settings", string(staleBody), session)
	if staleRes.Code != http.StatusConflict || !strings.Contains(staleRes.Body.String(), `"edit_baseline"`) {
		t.Fatalf("expected 409 edit_baseline, got %d %s", staleRes.Code, staleRes.Body)
	}

	// 5. PATCH /system/settings: valid update including dynamic admin_session_ttl_sec + unlocked sibling observation field.
	unlockedObs := gotSettings.Item.Observation
	unlockedObs.MaxGroups = 12345
	nextLifetimes := gotSettings.Item.Lifetimes
	nextLifetimes.AdminSessionTTLSec = 1800 // 30m
	patchBody, _ := json.Marshal(map[string]any{
		"observation": map[string]any{"baseline": gotSettings.Marks.Observation, "value": unlockedObs},
		"lifetimes":   map[string]any{"baseline": gotSettings.Marks.Lifetimes, "value": nextLifetimes},
	})
	patchRes := adminCall(admin, http.MethodPatch, "/system/settings", string(patchBody), session)
	if patchRes.Code != http.StatusOK {
		t.Fatalf("PATCH /system/settings failed: %d %s", patchRes.Code, patchRes.Body)
	}
	if rt.SystemSettings().Lifetimes.AdminSessionTTLSec != 1800 {
		t.Fatalf("runtime settings not hot-applied: got %d", rt.SystemSettings().Lifetimes.AdminSessionTTLSec)
	}

	// Verify new login picks up the updated 30m admin_session_ttl_sec!
	beforeLogin := time.Now()
	login2 := adminCall(admin, http.MethodPost, "/session", `{"username":"root","password":"root-password-123"}`, nil)
	if login2.Code != http.StatusOK {
		t.Fatalf("second login failed: %d %s", login2.Code, login2.Body)
	}
	var sess2 sessionView
	if err := json.Unmarshal(login2.Body.Bytes(), &sess2); err != nil {
		t.Fatal(err)
	}
	ttlDiff := sess2.Expires.Sub(beforeLogin)
	if ttlDiff < 29*time.Minute || ttlDiff > 31*time.Minute {
		t.Fatalf("expected new login session TTL ~30m, got %v", ttlDiff)
	}

	// 6. POST /runtime/log-level validation & hot switch.
	badLvl := adminCall(admin, http.MethodPost, "/runtime/log-level", `{"level":"trace"}`, session)
	if badLvl.Code != http.StatusBadRequest || !strings.Contains(badLvl.Body.String(), `"level"`) {
		t.Fatalf("expected 400 on invalid level, got %d %s", badLvl.Code, badLvl.Body)
	}
	badDur := adminCall(admin, http.MethodPost, "/runtime/log-level", `{"level":"debug","duration_sec":30}`, session)
	if badDur.Code != http.StatusBadRequest || !strings.Contains(badDur.Body.String(), `"duration_sec"`) {
		t.Fatalf("expected 400 on duration_sec=30, got %d %s", badDur.Code, badDur.Body)
	}
	okLvl := adminCall(admin, http.MethodPost, "/runtime/log-level", `{"level":"debug","duration_sec":60}`, session)
	if okLvl.Code != http.StatusOK {
		t.Fatalf("POST /runtime/log-level failed: %d %s", okLvl.Code, okLvl.Body)
	}
	var lvlOut struct {
		Logging logging.LogStatus `json:"logging"`
	}
	if err := json.Unmarshal(okLvl.Body.Bytes(), &lvlOut); err != nil {
		t.Fatal(err)
	}
	if lvlOut.Logging.CurrentLevel != "debug" || lvlOut.Logging.StartupLevel != "info" || lvlOut.Logging.RevertAt == nil {
		t.Fatalf("unexpected log level response: %+v", lvlOut.Logging)
	}

	// 7. POST /system/maintenance/cleanup: all 5 actions + invalid action.
	// Revoke one token & plant an orphan catalog file first so cleanup deletes >0.
	if res := adminCall(admin, http.MethodPost, "/admin-tokens/"+revID+"/revoke", `{}`, session); res.Code != http.StatusOK {
		t.Fatalf("revoke token failed: %d %s", res.Code, res.Body)
	}
	if err := os.MkdirAll(catalogDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(catalogDir, ".models-dev-orphan.tmp"), []byte("junk"), 0600); err != nil {
		t.Fatal(err)
	}

	if res := adminCall(admin, http.MethodPost, "/system/maintenance/cleanup", `{"action":"unknown"}`, session); res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"action"`) {
		t.Fatalf("expected 400 on unknown maintenance action, got %d %s", res.Code, res.Body)
	}
	for _, tc := range []struct {
		action string
		want   string
	}{
		{"observations_trim", `"completed":true`},
		{"response_bindings", `"deleted":0`},
		{"admin_tokens", `"deleted":1`},
		{"catalog_orphans", `"deleted_files":1`},
		{"sqlite_compact", `"before_bytes":`},
	} {
		res := adminCall(admin, http.MethodPost, "/system/maintenance/cleanup", `{"action":"`+tc.action+`"}`, session)
		if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), tc.want) {
			t.Fatalf("cleanup action %s: status=%d body=%s (want substring %s)", tc.action, res.Code, res.Body, tc.want)
		}
	}

	// 8. POST /runtime/cooldowns/clear rejects mixed scope=all + upstream_id.
	if res := adminCall(admin, http.MethodPost, "/runtime/cooldowns/clear", `{"scope":"all","upstream_id":"1"}`, session); res.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on mixed scope=all + upstream_id, got %d %s", res.Code, res.Body)
	}

	// 9. GET /system/overview via BOTH password session (must not deadlock on s.gate!) and read token.
	for _, name := range []string{"session", "read_token"} {
		var ovResBody string
		if name == "session" {
			res := adminCall(admin, http.MethodGet, "/system/overview", "", session)
			if res.Code != http.StatusOK {
				t.Fatalf("GET /system/overview (%s): %d %s", name, res.Code, res.Body)
			}
			ovResBody = res.Body.String()
		} else {
			res := bearerCall(admin, http.MethodGet, "/system/overview", "", readAuth, nil, nil)
			if res.Code != http.StatusOK {
				t.Fatalf("GET /system/overview (%s): %d %s", name, res.Code, res.Body)
			}
			ovResBody = res.Body.String()
		}
		if strings.Contains(ovResBody, tmpDir) || strings.Contains(ovResBody, "system.db") {
			t.Fatalf("GET /system/overview leaked local path: %s", ovResBody)
		}
		var ov systemOverviewResponse
		if err := json.Unmarshal([]byte(ovResBody), &ov); err != nil {
			t.Fatal(err)
		}
		if ov.Runtime.Version != "1.2.3" || ov.Runtime.Commit != "abc1234" || ov.Runtime.DBEngine != "sqlite" {
			t.Fatalf("unexpected runtime overview: %+v", ov.Runtime)
		}
		if ov.Runtime.Logging.CurrentLevel != "debug" || ov.Runtime.Memory.ActiveSessions < 2 || ov.Runtime.Memory.MaxSessions != maxSessions {
			t.Fatalf("unexpected runtime logging/memory: %+v", ov.Runtime)
		}
		if ov.Maintenance.LastObservationTrimAt == nil || ov.Maintenance.LastResponsesCleanupAt == nil ||
			ov.Maintenance.LastAdminTokenCleanupAt == nil || ov.Maintenance.LastAdminTokenCleanupDeleted != 1 ||
			ov.Maintenance.LastCatalogOrphanCleanupAt == nil || ov.Maintenance.LastCatalogOrphanCleanupDeleted != 1 ||
			ov.Maintenance.LastVacuumAt == nil {
			t.Fatalf("unexpected maintenance overview: %+v", ov.Maintenance)
		}
	}

	// Verify audit logs emitted.
	entries := parseJSONLogLines(t, logBuf.String())
	for _, msg := range []string{"management.system_settings.updated", "management.maintenance.executed", "management.runtime.log_level_changed"} {
		if len(findLogEntries(entries, msg)) == 0 {
			t.Errorf("missing expected audit log %q", msg)
		}
	}
}
