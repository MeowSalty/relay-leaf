package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
	"relay-leaf/backend/internal/logging"
	"relay-leaf/backend/internal/management"
	"relay-leaf/backend/internal/observation"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestServeInvalidLogConfig(t *testing.T) {
	cfg := database.Config{SQLitePath: filepath.Join(t.TempDir(), "test.db")}
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"serve", "--listen", "127.0.0.1:0", "--log-level", "verbose"}, cfg, nil, &stdout, &stderr)
	if code != 2 {
		t.Fatalf("invalid --log-level exit = %d, want 2; stderr = %q", code, stderr.String())
	}
	if stdout.Len() != 0 {
		t.Fatalf("unexpected stdout: %q", stdout.String())
	}

	t.Setenv("RELAY_LEAF_LOG_FORMAT", "xml")
	stdout.Reset()
	stderr.Reset()
	code = run(context.Background(), []string{"serve", "--listen", "127.0.0.1:0"}, cfg, nil, &stdout, &stderr)
	if code != 2 {
		t.Fatalf("invalid RELAY_LEAF_LOG_FORMAT exit = %d, want 2; stderr = %q", code, stderr.String())
	}
}

func TestServeJSONLifecycleAndAdminSilence(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "serve.db")
	cfg := database.Config{SQLitePath: dbPath}
	t.Setenv("RELAY_LEAF_LOG_LEVEL", "debug")
	t.Setenv("RELAY_LEAF_LOG_FORMAT", "json")

	// Admin CLI remains silent even when RELAY_LEAF_LOG_LEVEL=debug.
	var adminOut, adminErr bytes.Buffer
	read := func() ([]byte, error) { return []byte("test password"), nil }
	if code := run(context.Background(), []string{"admin", "init", "--username", "admin"}, cfg, read, &adminOut, &adminErr); code != 0 || adminOut.String() != "initialized\n" || adminErr.Len() != 0 {
		t.Fatalf("admin init = %d, stdout = %q, stderr = %q", code, adminOut.String(), adminErr.String())
	}

	ctx, cancel := context.WithCancel(context.Background())
	var stdout, stderr syncBuffer
	done := make(chan int, 1)
	go func() {
		done <- run(ctx, []string{"serve", "--listen", "127.0.0.1:0"}, cfg, nil, &stdout, &stderr)
	}()

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(stdout.String(), "Listening on ") {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !strings.Contains(stdout.String(), "Listening on ") {
		cancel()
		<-done
		t.Fatalf("serve did not emit Listening on; stdout=%q stderr=%q", stdout.String(), stderr.String())
	}
	cancel()
	code := <-done
	if code != 0 {
		t.Fatalf("serve exit = %d, stderr = %q", code, stderr.String())
	}
	if strings.Contains(stdout.String(), `"level"`) {
		t.Fatalf("stdout polluted with JSON logs: %q", stdout.String())
	}

	lines := strings.Split(strings.TrimSpace(stderr.String()), "\n")
	seen := make(map[string]bool)
	for _, line := range lines {
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("stderr line is not valid JSON: %q (%v)", line, err)
		}
		if msg, ok := entry["msg"].(string); ok {
			seen[msg] = true
		}
	}
	for _, want := range []string{
		"server.starting",
		"server.db_opened",
		"server.initial_refresh_completed",
		"server.started",
		"server.shutdown_starting",
		"server.stopped",
	} {
		if !seen[want] {
			t.Errorf("missing lifecycle event %q in stderr:\n%s", want, stderr.String())
		}
	}
}

func TestServerHandlerDataPlaneDispatch(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "dispatch.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Initialize(ctx, "admin", []byte("dispatch-test-password")); err != nil {
		t.Fatal(err)
	}

	var logBuf syncBuffer
	logger := logging.New(logging.Config{Level: slog.LevelInfo, Format: logging.FormatJSON}, &logBuf)

	runtime := gateway.NewRuntime(store)
	runtime.SetLogger(logger)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}

	obsCtx, stopObs := context.WithCancel(ctx)
	obsDone := make(chan struct{})
	go func() {
		defer close(obsDone)
		runtime.Observe(obsCtx)
	}()
	t.Cleanup(func() {
		stopObs()
		<-obsDone
	})

	mgmt := management.New(store, runtime)
	mgmt.SetLogger(logger)
	handler := newServerHandler(logger, mgmt, runtime)

	parseLogs := func() []map[string]any {
		t.Helper()
		raw := strings.TrimSpace(logBuf.String())
		if raw == "" {
			return nil
		}
		lines := strings.Split(raw, "\n")
		entries := make([]map[string]any, 0, len(lines))
		for _, line := range lines {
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

	filterLogs := func(entries []map[string]any, msg string) []map[string]any {
		var matched []map[string]any
		for _, entry := range entries {
			if entry["msg"] == msg {
				matched = append(matched, entry)
			}
		}
		return matched
	}

	// 1. Non-data-plane paths must return plain 404 without entering gateway logging or observation persistence.
	nonDataPlane := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/"},
		{http.MethodGet, "/favicon.ico"},
		{http.MethodGet, "/robots.txt"},
		{http.MethodGet, "/.well-known/appspecific/com.chrome.devtools.json"},
		{http.MethodGet, "/.env"},
		{http.MethodPost, "/wp-login.php"},
		{http.MethodGet, "/vendor/phpunit"},
	}
	for _, tc := range nonDataPlane {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s %s: status = %d, want 404 (body=%q)", tc.method, tc.path, rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "operation_not_supported") || json.Valid(rec.Body.Bytes()) {
			t.Fatalf("%s %s: expected plain HTTP 404, got content-type=%q body=%q", tc.method, tc.path, rec.Header().Get("Content-Type"), rec.Body.String())
		}
	}

	if got := filterLogs(parseLogs(), "gateway.request.completed"); len(got) != 0 {
		t.Fatalf("expected 0 gateway.request.completed logs for non-data-plane paths, got %d:\n%s", len(got), logBuf.String())
	}
	saved, err := store.Observations(ctx, database.ObservationQuery{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if len(saved) != 0 {
		t.Fatalf("expected 0 saved observations for non-data-plane paths, got %d", len(saved))
	}

	// 2. Data-plane paths with unsupported operations/versions must still reach gateway.Runtime and observation storage.
	unsupportedDataPlane := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/v1/files"},
		{http.MethodPost, "/v1/audio/transcriptions"},
		{http.MethodPost, "/v1alpha/models/gemini-2.5-flash:generateContent"},
		{http.MethodPost, "/v2/chat/completions"},
	}
	for _, tc := range unsupportedDataPlane {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s %s: status = %d, want 404 (body=%q)", tc.method, tc.path, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), `"operation_not_supported"`) {
			t.Fatalf("%s %s: body = %q, want operation_not_supported", tc.method, tc.path, rec.Body.String())
		}
	}

	gatewayLogs := filterLogs(parseLogs(), "gateway.request.completed")
	if len(gatewayLogs) != len(unsupportedDataPlane) {
		t.Fatalf("gateway.request.completed count = %d, want %d:\n%s", len(gatewayLogs), len(unsupportedDataPlane), logBuf.String())
	}
	for i, entry := range gatewayLogs {
		if entry["component"] != "gateway" || entry["stage"] != "operation" || entry["error_code"] != "operation_not_supported" {
			t.Fatalf("gateway log[%d] = %v, want component=gateway stage=operation error_code=operation_not_supported", i, entry)
		}
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		saved, err = store.Observations(ctx, database.ObservationQuery{Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		if len(saved) >= len(unsupportedDataPlane) || !time.Now().Before(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(saved) != len(unsupportedDataPlane) {
		t.Fatalf("saved observations count = %d, want %d", len(saved), len(unsupportedDataPlane))
	}
	for i, raw := range saved {
		var record observation.Request
		if err := json.Unmarshal(raw, &record); err != nil {
			t.Fatalf("saved observation[%d] unmarshal: %v", i, err)
		}
		if record.Stage != "operation" {
			t.Fatalf("saved observation[%d].stage = %q, want %q", i, record.Stage, "operation")
		}
	}

	// 3. Management API route remains intact and attributed to management.
	statusReq := httptest.NewRequest(http.MethodGet, "/api/admin/v1/status", nil)
	statusRec := httptest.NewRecorder()
	handler.ServeHTTP(statusRec, statusReq)
	if statusRec.Code != http.StatusOK {
		t.Fatalf("GET /api/admin/v1/status: status = %d, want 200 (body=%q)", statusRec.Code, statusRec.Body.String())
	}
	if !strings.Contains(statusRec.Body.String(), `"initialized"`) {
		t.Fatalf("GET /api/admin/v1/status: body = %q, want initialized", statusRec.Body.String())
	}
	entries := parseLogs()
	mgmtLogs := filterLogs(entries, "management.request.completed")
	if len(mgmtLogs) != 1 {
		t.Fatalf("management.request.completed count = %d, want 1:\n%s", len(mgmtLogs), logBuf.String())
	}
	if mgmtLogs[0]["component"] != "management" || mgmtLogs[0]["path"] != "/api/admin/v1/status" || mgmtLogs[0]["status"] != float64(http.StatusOK) {
		t.Fatalf("unexpected management log entry: %v", mgmtLogs[0])
	}
	if got := filterLogs(entries, "gateway.request.completed"); len(got) != len(unsupportedDataPlane) {
		t.Fatalf("gateway.request.completed count after management call = %d, want %d", len(got), len(unsupportedDataPlane))
	}
}

func TestParseEnvObservationRetentionLocksAndPartialOverrides(t *testing.T) {
	t.Setenv("RELAY_LEAF_OBSERVATION_TTL", "")
	t.Setenv("RELAY_LEAF_DIAGNOSTIC_TTL", "")
	t.Setenv("RELAY_LEAF_OBSERVATION_MAX_GROUPS", "")
	t.Setenv("RELAY_LEAF_ROLLUP_5M_TTL", "")
	t.Setenv("RELAY_LEAF_ROLLUP_1H_TTL", "")

	env, locks, err := parseEnvObservationRetention()
	if err != nil {
		t.Fatalf("empty env unexpected error: %v", err)
	}
	if !env.IsEmpty() || len(locks) != 0 {
		t.Fatalf("expected empty env and no locks for empty vars, got env=%+v locks=%+v", env, locks)
	}

	t.Setenv("RELAY_LEAF_OBSERVATION_TTL", "2h")
	t.Setenv("RELAY_LEAF_OBSERVATION_MAX_GROUPS", "5000")
	t.Setenv("RELAY_LEAF_ROLLUP_5M_TTL", "24h")
	t.Setenv("RELAY_LEAF_ROLLUP_1H_TTL", "720h")
	env, locks, err = parseEnvObservationRetention()
	if err != nil {
		t.Fatalf("valid partial env unexpected error: %v", err)
	}
	if env.MainTTLSec == nil || *env.MainTTLSec != 7200 || env.DiagnosticTTLSec != nil || env.MaxGroups == nil || *env.MaxGroups != 5000 ||
		env.Rollup5mTTLSec == nil || *env.Rollup5mTTLSec != 86400 || env.Rollup1hTTLSec == nil || *env.Rollup1hTTLSec != 2592000 {
		t.Fatalf("unexpected parsed env retention: %+v", env)
	}
	if locks["observation.main_ttl_sec"] != "RELAY_LEAF_OBSERVATION_TTL" ||
		locks["observation.max_groups"] != "RELAY_LEAF_OBSERVATION_MAX_GROUPS" ||
		locks["observation.rollup_5m_ttl_sec"] != "RELAY_LEAF_ROLLUP_5M_TTL" ||
		locks["observation.rollup_1h_ttl_sec"] != "RELAY_LEAF_ROLLUP_1H_TTL" ||
		locks["observation.diagnostic_ttl_sec"] != "" {
		t.Fatalf("unexpected env locks: %+v", locks)
	}

	t.Setenv("RELAY_LEAF_ROLLUP_5M_TTL", "30m")
	if _, _, err := parseEnvObservationRetention(); err == nil {
		t.Fatal("expected error for out-of-range RELAY_LEAF_ROLLUP_5M_TTL (<1h)")
	}
	t.Setenv("RELAY_LEAF_ROLLUP_5M_TTL", "24h")
	t.Setenv("RELAY_LEAF_ROLLUP_1H_TTL", "12h")
	if _, _, err := parseEnvObservationRetention(); err == nil {
		t.Fatal("expected error for out-of-range RELAY_LEAF_ROLLUP_1H_TTL (<24h)")
	}
	t.Setenv("RELAY_LEAF_ROLLUP_1H_TTL", "720h")

	t.Setenv("RELAY_LEAF_OBSERVATION_TTL", "bad-duration")
	if _, _, err := parseEnvObservationRetention(); err == nil {
		t.Fatal("expected error for invalid RELAY_LEAF_OBSERVATION_TTL")
	}
}
