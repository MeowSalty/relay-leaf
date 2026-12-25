package gateway

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/logging"
	"relay-leaf/backend/internal/observation"
	"relay-leaf/backend/internal/sessionkey"
)

type syncLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncLogBuffer) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.Reset()
}

func (b *syncLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *syncLogBuffer) entries(t *testing.T) []map[string]any {
	t.Helper()
	raw := strings.TrimSpace(b.String())
	if raw == "" {
		return nil
	}
	lines := strings.Split(raw, "\n")
	out := make([]map[string]any, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var item map[string]any
		if err := json.Unmarshal([]byte(line), &item); err != nil {
			t.Fatalf("invalid JSON log line %q: %v", line, err)
		}
		out = append(out, item)
	}
	return out
}

func findLogsByMsg(entries []map[string]any, msg string) []map[string]any {
	var matched []map[string]any
	for _, entry := range entries {
		if entry["msg"] == msg {
			matched = append(matched, entry)
		}
	}
	return matched
}

func newJSONTestLogger(level slog.Level) (*slog.Logger, *syncLogBuffer) {
	buf := &syncLogBuffer{}
	logger := logging.New(logging.Config{Level: level, Format: logging.FormatJSON}, buf)
	return logger, buf
}

func openGatewayTestStore(t *testing.T, name string) (*database.Store, string) {
	t.Helper()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), name)
	store, err := database.Open(ctx, database.Config{SQLitePath: path}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Initialize(ctx, "fixture", []byte("fixture-admin-password")); err != nil {
		t.Fatal(err)
	}
	return store, path
}

func TestGatewayLoggingRequestCorrelationRetryAndStreamAbort(t *testing.T) {
	ctx := t.Context()
	store, _ := openGatewayTestStore(t, "correlation.db")

	var streamAbort atomic.Bool
	backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if streamAbort.Load() {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "data: {\"id\":\"m1\"}\n\n")
			_ = http.NewResponseController(w).Flush()
			conn, _, err := http.NewResponseController(w).Hijack()
			if err == nil {
				_ = conn.Close()
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_1","model":"claude-test"}`)
	}))
	t.Cleanup(backup.Close)

	createTarget := func(address string) int64 {
		t.Helper()
		ids, _, err := store.CreateMinimalAccess(ctx, database.NewMinimalAccess{
			Upstream: database.UpstreamConfig{Connections: map[database.NativeInterface]database.UpstreamConnection{
				database.NativeAnthropic: {
					BaseURL:   address,
					Endpoints: map[database.NativeEndpoint]string{{Version: "v1", Operation: database.OperationMessages}: "/messages"},
				},
			}},
			Credential: database.NewMinimalAccessCredential{
				Material:       "upstream-secret-material-alpha",
				Authentication: map[database.NativeInterface]database.UpstreamAuth{database.NativeAnthropic: {Mode: database.UpstreamAuthBearer}},
				ModelAccess:    map[database.NativeInterface]database.ModelAccess{database.NativeAnthropic: {}},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		return ids.UpstreamID
	}

	deadUpstreamID := createTarget("http://127.0.0.1:1")
	liveUpstreamID := createTarget(backup.URL)

	profileID, err := store.CreateRequestProfile(ctx, database.NewRequestProfile{
		NativePassthroughMode: database.NativePassthroughAny,
		TargetSelection: &database.NewTargetSelection{
			Upstream:   database.NewTargetRange{AllowMode: database.TargetAllowAll},
			Credential: database.NewTargetRange{AllowMode: database.TargetAllowAll},
		},
		Routing: database.Routing{
			Selection:                "priority",
			UpstreamPriorities:       map[int64]int{deadUpstreamID: 10, liveUpstreamID: 1},
			AllowRetries:            true,
			MaxAttempts:             2,
			FailoverTransportErrors: []string{"connect"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, keyMaterial, err := store.CreateGatewayKey(ctx, database.NewGatewayKey{RequestProfileID: profileID})
	if err != nil {
		t.Fatal(err)
	}

	logger, buf := newJSONTestLogger(slog.LevelDebug)
	runtime := NewRuntime(store)
	runtime.SetLogger(logger)
	runtime.transport.Proxy = nil
	runtime.transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if address == "127.0.0.1:1" {
			return nil, &net.OpError{Op: "dial", Net: network, Err: errors.New("connection refused")}
		}
		return (&net.Dialer{}).DialContext(ctx, network, address)
	}
	t.Cleanup(runtime.transport.CloseIdleConnections)

	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	buf.Reset()

	// 1. Transport failure + continuation + completion share exact injected request_id and match observation.Request.ID.
	const injectedID = "REQ-CORRELATED-001"
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"claude-test"}`))
	req = req.WithContext(logging.WithRequestID(ctx, injectedID))
	req.Header.Set("Authorization", "Bearer "+keyMaterial)
	rec := httptest.NewRecorder()
	runtime.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}

	var saved observation.Request
	select {
	case saved = <-runtime.observations:
	default:
		t.Fatal("expected queued observation record")
	}
	if saved.ID != injectedID {
		t.Fatalf("observation.Request.ID=%q, want %q", saved.ID, injectedID)
	}

	entries := buf.entries(t)
	transportFailures := findLogsByMsg(entries, "gateway.attempt.transport_failed")
	continuations := findLogsByMsg(entries, "gateway.attempt.continuing")
	completions := findLogsByMsg(entries, "gateway.request.completed")
	if len(transportFailures) != 1 || len(continuations) != 1 || len(completions) != 1 {
		t.Fatalf("unexpected log counts: transport=%d continuing=%d completed=%d logs=%s",
			len(transportFailures), len(continuations), len(completions), buf.String())
	}
	tf := transportFailures[0]
	if tf["request_id"] != injectedID || tf["component"] != "gateway" || tf["failure_class"] != "connect" || tf["err"] == "" {
		t.Fatalf("unexpected transport_failed entry: %#v", tf)
	}
	cont := continuations[0]
	if cont["request_id"] != injectedID || cont["action"] != "reselect" {
		t.Fatalf("unexpected continuing entry: %#v", cont)
	}
	comp := completions[0]
	if comp["request_id"] != injectedID || comp["level"] != "INFO" || comp["attempts"] != float64(2) || comp["delivery_state"] != "committed" {
		t.Fatalf("unexpected completed entry: %#v", comp)
	}

	// 2. 401 unauthorized logs WARN gateway.request.completed and matches generated observation ID.
	buf.Reset()
	unauthReq := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"claude-test"}`))
	unauthRec := httptest.NewRecorder()
	runtime.ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", unauthRec.Code)
	}
	unauthObs := <-runtime.observations
	unauthLogs := findLogsByMsg(buf.entries(t), "gateway.request.completed")
	if len(unauthLogs) != 1 || unauthLogs[0]["level"] != "WARN" || unauthLogs[0]["request_id"] != unauthObs.ID || unauthLogs[0]["auth"] != "rejected" {
		t.Fatalf("unexpected 401 completion log: %#v (obs ID=%q)", unauthLogs, unauthObs.ID)
	}

	// 3. Stream abort after commit logs WARN gateway.delivery.aborted before panic(http.ErrAbortHandler).
	buf.Reset()
	streamAbort.Store(true)
	onlyLiveProfile, err := store.CreateRequestProfile(ctx, database.NewRequestProfile{
		NativePassthroughMode: database.NativePassthroughAny,
		TargetSelection: &database.NewTargetSelection{
			Upstream:   database.NewTargetRange{AllowMode: database.TargetAllowAll},
			Credential: database.NewTargetRange{AllowMode: database.TargetAllowAll},
		},
		Routing: database.Routing{
			Selection:          "priority",
			UpstreamPriorities: map[int64]int{liveUpstreamID: 10, deadUpstreamID: 1},
			MaxAttempts:        1,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, streamKey, err := store.CreateGatewayKey(ctx, database.NewGatewayKey{RequestProfileID: onlyLiveProfile})
	if err != nil {
		t.Fatal(err)
	}
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	buf.Reset()

	streamReq := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"claude-test","stream":true}`))
	streamReq.Header.Set("Authorization", "Bearer "+streamKey)
	streamRec := httptest.NewRecorder()
	var panicked any
	func() {
		defer func() { panicked = recover() }()
		runtime.ServeHTTP(streamRec, streamReq)
	}()
	if panicked != http.ErrAbortHandler {
		t.Fatalf("expected panic(http.ErrAbortHandler), got %v", panicked)
	}
	streamObs := <-runtime.observations
	streamEntries := buf.entries(t)
	aborts := findLogsByMsg(streamEntries, "gateway.delivery.aborted")
	streamDone := findLogsByMsg(streamEntries, "gateway.request.completed")
	if len(aborts) != 1 || aborts[0]["request_id"] != streamObs.ID || aborts[0]["reason"] != "response_aborted" {
		t.Fatalf("unexpected delivery.aborted logs: %#v", aborts)
	}
	if len(streamDone) != 1 || streamDone[0]["request_id"] != streamObs.ID || streamDone[0]["delivery_state"] != "partial" || streamDone[0]["level"] != "WARN" {
		t.Fatalf("unexpected stream request.completed logs: %#v", streamDone)
	}
}

func TestRuntimeRefreshThrottlingRecoveryAndBrokenPolicyLogging(t *testing.T) {
	ctx := t.Context()
	store, dbPath := openGatewayTestStore(t, "runtime.db")

	policyID, err := store.CreatePolicy(ctx, database.PolicyInput{Source: "def prepare_request(ctx):\n    return None\n"})
	if err != nil {
		t.Fatal(err)
	}
	policyRef := strconv.FormatInt(policyID, 10)
	profileID, err := store.CreateRequestProfile(ctx, database.NewRequestProfile{
		PolicyBindings:         []database.PolicyBinding{{PolicyID: policyRef, Enabled: true}},
		NativePassthroughMode: database.NativePassthroughAny,
		TargetSelection: &database.NewTargetSelection{
			Upstream:   database.NewTargetRange{AllowMode: database.TargetAllowAll},
			Credential: database.NewTargetRange{AllowMode: database.TargetAllowAll},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	logger, buf := newJSONTestLogger(slog.LevelDebug)
	runtime := NewRuntime(store)
	runtime.SetLogger(logger)

	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	entries := buf.entries(t)
	if len(findLogsByMsg(entries, "runtime.refresh.applied")) != 1 || len(findLogsByMsg(entries, "runtime.refresh.unchanged")) != 1 {
		t.Fatalf("expected 1 applied and 1 unchanged refresh log, got: %s", buf.String())
	}

	// Simulate 5 consecutive Watch refresh failures followed by recovery.
	buf.Reset()
	closedStore, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "closed.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	_ = closedStore.Close()
	runtime.store = closedStore
	for range 5 {
		runtime.watchRefreshOnce(ctx)
	}
	runtime.store = store
	runtime.watchRefreshOnce(ctx)

	watchEntries := buf.entries(t)
	failedLogs := findLogsByMsg(watchEntries, "runtime.refresh.failed")
	recoveredLogs := findLogsByMsg(watchEntries, "runtime.refresh.recovered")
	if len(failedLogs) != 1 {
		t.Fatalf("expected throttled runtime.refresh.failed count=1 across 5 failures, got %d: %s", len(failedLogs), buf.String())
	}
	if len(recoveredLogs) != 1 || recoveredLogs[0]["suppressed_count"] != float64(4) {
		t.Fatalf("expected runtime.refresh.recovered with suppressed_count=4, got: %#v", recoveredLogs)
	}

	// Corrupt policy source directly in DB and verify compile_failed + profile.prepare_failed without leaking source text.
	buf.Reset()
	const secretBrokenSource = "def prepare_request(ctx):\n    BROKEN_SOURCE_SECRET_TOKEN = ???\n"
	direct, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer direct.Close()
	if _, err := direct.ExecContext(ctx, "UPDATE relay_policy_sources SET source = ? WHERE id = ?", secretBrokenSource, policyID); err != nil {
		t.Fatal(err)
	}
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	rawCorruptLogs := buf.String()
	if strings.Contains(rawCorruptLogs, "BROKEN_SOURCE_SECRET_TOKEN") {
		t.Fatalf("policy source leaked into logs: %s", rawCorruptLogs)
	}
	corruptEntries := buf.entries(t)
	compileFailed := findLogsByMsg(corruptEntries, "runtime.policy.compile_failed")
	prepareFailed := findLogsByMsg(corruptEntries, "runtime.profile.prepare_failed")
	if len(compileFailed) != 1 || compileFailed[0]["policy_id"] != float64(policyID) {
		t.Fatalf("unexpected policy.compile_failed logs: %#v", compileFailed)
	}
	if len(prepareFailed) != 1 || prepareFailed[0]["profile_id"] != float64(profileID) {
		t.Fatalf("unexpected profile.prepare_failed logs: %#v", prepareFailed)
	}
}

func TestAsyncObservationCatalogAndResponsesFallbackLogging(t *testing.T) {
	ctx := t.Context()
	store, _ := openGatewayTestStore(t, "async.db")

	var catalogFailMode atomic.Int32
	catalogFailMode.Store(1) // 1 = HTTP 503, 0 = HTTP 200 valid models
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/models") {
			if catalogFailMode.Load() == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"data":[{"id":"gpt-test"}]}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"resp_strict_1","model":"gpt-test"}`)
	}))
	t.Cleanup(upstream.Close)

	const native = database.NativeOpenAI
	access := database.ModelAccess{
		AutoUpdate:    false,
		CatalogFilter: &database.CatalogFilter{Mode: "all"},
	}
	created, err := store.CreateUpstreamAccessGroup(ctx, database.UpstreamConfig{
		DefaultBaseURL: &upstream.URL,
		Connections: map[database.NativeInterface]database.UpstreamConnection{
			native: {Endpoints: map[database.NativeEndpoint]string{{Version: "v1", Operation: database.OperationResponses}: "/v1/responses"}},
		},
	}, []database.NewUpstreamCredential{{
		Material:       "ASYNC_UPSTREAM_CREDENTIAL_SECRET",
		Authentication: map[database.NativeInterface]database.UpstreamAuth{native: {Mode: database.UpstreamAuthBearer}},
		ModelAccess:    map[database.NativeInterface]database.ModelAccess{native: access},
	}})
	if err != nil {
		t.Fatal(err)
	}
	credID := created.CredentialIDs[0]
	profileID, err := store.CreateRequestProfile(ctx, database.NewRequestProfile{
		NativePassthroughMode: database.NativePassthroughAny,
		TargetSelection: &database.NewTargetSelection{
			Upstream:   database.NewTargetRange{AllowMode: database.TargetAllowAll},
			Credential: database.NewTargetRange{AllowMode: database.TargetAllowAll},
		},
		Routing: database.Routing{TrackResponses: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	keyID, keyMaterial, err := store.CreateGatewayKey(ctx, database.NewGatewayKey{RequestProfileID: profileID})
	if err != nil {
		t.Fatal(err)
	}

	logger, buf := newJSONTestLogger(slog.LevelDebug)
	runtime := NewRuntime(store)
	runtime.SetLogger(logger)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	buf.Reset()

	// 1. Overfill observation queue (>cap) and verify throttled observation.queue_dropped.
	for i := range cap(runtime.observations) + 9 {
		req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/unsupported-%d", i), nil)
		rec := httptest.NewRecorder()
		runtime.ServeHTTP(rec, req)
	}
	dropped := findLogsByMsg(buf.entries(t), "observation.queue_dropped")
	if len(dropped) != 1 {
		t.Fatalf("expected 1 throttled observation.queue_dropped across 9 drops, got %d: %s", len(dropped), buf.String())
	}
	// Drain queue before next sub-check.
	for len(runtime.observations) > 0 {
		<-runtime.observations
	}

	// 2. Enable auto catalog sync -> first fails with HTTP 503 (catalog.sync_failed), then succeeds (catalog.sync_succeeded).
	buf.Reset()
	_, marks, err := store.GetUpstreamCredentialForEdit(ctx, credID)
	if err != nil {
		t.Fatal(err)
	}
	access.AutoUpdate = true
	if _, err := runtime.Change(ctx, func() error {
		return store.UpdateUpstreamCredential(ctx, credID, database.UpstreamCredentialEdit{
			ModelAccess: &database.FieldEdit[map[database.NativeInterface]database.ModelAccess]{
				Baseline: marks.ModelAccess,
				Value:    map[database.NativeInterface]database.ModelAccess{native: access},
			},
		})
	}, func() []PublicationTarget { return []PublicationTarget{{Kind: "credential", ID: credID}} }); err != nil {
		t.Fatal(err)
	}

	sources := runtime.takeCatalogSources(false)
	if len(sources) != 1 {
		t.Fatalf("expected 1 queued catalog source, got %d", len(sources))
	}
	runtime.refreshUpstreamCatalogs(ctx, sources)
	syncFailed := findLogsByMsg(buf.entries(t), "catalog.sync_failed")
	if len(syncFailed) != 1 || syncFailed[0]["source"] != "upstream" ||
		syncFailed[0]["failure_kind"] != "upstream_http_status" || syncFailed[0]["upstream_status"] != float64(503) {
		t.Fatalf("unexpected catalog.sync_failed log: %#v", syncFailed)
	}

	buf.Reset()
	catalogFailMode.Store(0)
	runtime.refreshUpstreamCatalogs(ctx, runtime.takeCatalogSources(true))
	syncOK := findLogsByMsg(buf.entries(t), "catalog.sync_succeeded")
	if len(syncOK) != 1 || syncOK[0]["model_count"] != float64(1) {
		t.Fatalf("unexpected catalog.sync_succeeded log: %#v", syncOK)
	}

	// 3. Establish strict Responses binding, then close DB to verify responses.bindings_fallback & observation.save_failed.
	strictReq := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"gpt-test"}`))
	strictReq.Header.Set("Authorization", "Bearer "+keyMaterial)
	strictRec := httptest.NewRecorder()
	runtime.ServeHTTP(strictRec, strictReq)
	if strictRec.Code != http.StatusOK {
		t.Fatalf("strict response failed: %d %s", strictRec.Code, strictRec.Body.String())
	}

	buf.Reset()
	_ = store.Close()

	// responseBindings should fall back to cached binding and emit WARN responses.bindings_fallback.
	bindings, err := runtime.responseBindings(ctx, keyID, "resp_strict_1")
	if err != nil || len(bindings) != 1 {
		t.Fatalf("expected cached fallback binding, got bindings=%v err=%v", bindings, err)
	}
	fallbacks := findLogsByMsg(buf.entries(t), "responses.bindings_fallback")
	if len(fallbacks) != 1 || fallbacks[0]["caller_id"] != float64(keyID) {
		t.Fatalf("unexpected responses.bindings_fallback logs: %#v", fallbacks)
	}

	// Observe worker attempting to save the queued observation to closed DB emits WARN observation.save_failed.
	buf.Reset()
	observeCtx, cancelObserve := context.WithCancel(ctx)
	observeDone := make(chan struct{})
	go func() {
		defer close(observeDone)
		runtime.Observe(observeCtx)
	}()
	deadline := time.After(3 * time.Second)
	for {
		if len(findLogsByMsg(buf.entries(t), "observation.save_failed")) > 0 {
			break
		}
		select {
		case <-deadline:
			cancelObserve()
			<-observeDone
			t.Fatalf("timed out waiting for observation.save_failed: %s", buf.String())
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancelObserve()
	<-observeDone
	saveFailed := findLogsByMsg(buf.entries(t), "observation.save_failed")
	if len(saveFailed) == 0 || saveFailed[0]["err"] == "" || saveFailed[0]["request_id"] == "" {
		t.Fatalf("unexpected observation.save_failed log: %#v", saveFailed)
	}
}

func TestCooldownAffinityPolicyMemoryStreamAndRedactionRedlines(t *testing.T) {
	ctx := t.Context()
	store, _ := openGatewayTestStore(t, "redlines.db")

	const (
		upstreamSecret   = "UPSTREAM_CREDENTIAL_MATERIAL_SECRET_98765"
		diagnosticSecret = "POLICY_DIAGNOSTIC_TEXT_SECRET_54321"
		sessionSecret    = "CUSTOMER_RAW_SESSION_KEY_SECRET_11111"
		promptSecret     = "REQUEST_BODY_PROMPT_SECRET_22222"
		sseFrameSecret   = "RESPONSE_SSE_FRAME_SECRET_33333"
	)

	var mode atomic.Int32 // 0 = normal JSON 200, 1 = HTTP 503 (trigger cooldown), 2 = large SSE stream (passthrough)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch mode.Load() {
		case 1:
			w.WriteHeader(http.StatusServiceUnavailable)
		case 2:
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprintf(w, "data: {\"text\":%q,\"pad\":%q}\n\n", sseFrameSecret, strings.Repeat("x", 512))
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"candidates":[{"content":{"parts":[{"text":"ok"}]}}]}`)
		}
	}))
	t.Cleanup(upstream.Close)

	policySource := fmt.Sprintf(`def prepare_request(ctx):
    if ctx.headers.get("x-trigger-fail") != None:
        fail(%q)
    if ctx.headers.get("x-trigger-budget") != None:
        x = 0
        for i in range(1000000):
            x += i
    return {"memory": {"action": "write", "scope": "independent", "evidence": "written", "data": {"ok": True}}}

def response_headers(ctx):
    if ctx.facts["operation"] == "stream_generate_content":
        return {"confirm_memory": ctx.pending_memory != None, "buffer": {"max_bytes": 64, "allow_passthrough": True}}
    return {"confirm_memory": ctx.pending_memory != None}

def response_frame(ctx):
    return None
`, diagnosticSecret)

	policyID, err := store.CreatePolicy(ctx, database.PolicyInput{Source: policySource})
	if err != nil {
		t.Fatal(err)
	}
	policyRef := strconv.FormatInt(policyID, 10)

	const native = database.NativeGemini
	created, err := store.CreateUpstreamAccessGroup(ctx, database.UpstreamConfig{
		DefaultBaseURL: &upstream.URL,
		Connections: map[database.NativeInterface]database.UpstreamConnection{
			native: {
				Endpoints: map[database.NativeEndpoint]string{
					{Version: "v1beta", Operation: database.OperationGenerate}:              "/v1beta/models/{model}:generateContent",
					{Version: "v1beta", Operation: database.OperationStreamGenerateContent}: "/v1beta/models/{model}:streamGenerateContent",
				},
			},
		},
		RuntimeSettings: database.UpstreamRuntime{
			CooldownMilliseconds: 60_000,
			CooldownStatuses:     []int{http.StatusServiceUnavailable},
		},
	}, []database.NewUpstreamCredential{{
		Material:       upstreamSecret,
		Authentication: map[database.NativeInterface]database.UpstreamAuth{native: {Mode: database.UpstreamAuthHeader, HeaderName: "X-Goog-Api-Key"}},
		ModelAccess:    map[database.NativeInterface]database.ModelAccess{native: {}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	upstreamID := created.UpstreamID

	profileID, err := store.CreateRequestProfile(ctx, database.NewRequestProfile{
		PolicyBindings:         []database.PolicyBinding{{PolicyID: policyRef, Enabled: true, RecoveryMemory: true}},
		NativePassthroughMode: database.NativePassthroughAny,
		TargetSelection: &database.NewTargetSelection{
			Upstream:   database.NewTargetRange{AllowMode: database.TargetAllowAll},
			Credential: database.NewTargetRange{AllowMode: database.TargetAllowAll},
		},
		Routing: database.Routing{
			SoftAffinity:        true,
			SessionSources:      []sessionkey.Source{{ID: "session", Kind: sessionkey.Header, Name: "X-Session-Key"}},
			SavePolicyErrorText: true,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, gatewayKey, err := store.CreateGatewayKey(ctx, database.NewGatewayKey{RequestProfileID: profileID})
	if err != nil {
		t.Fatal(err)
	}

	logger, buf := newJSONTestLogger(slog.LevelDebug)
	runtime := NewRuntime(store)
	runtime.SetLogger(logger)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	buf.Reset()

	sendGemini := func(stream bool, extraHeaders map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		path := "/v1beta/models/gemini-test:generateContent?key=" + gatewayKey
		if stream {
			path = "/v1beta/models/gemini-test:streamGenerateContent?alt=sse&key=" + gatewayKey
		}
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(fmt.Sprintf(`{"contents":[{"parts":[{"text":%q}]}]}`, promptSecret)))
		req.Header.Set("X-Session-Key", sessionSecret)
		for k, v := range extraHeaders {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		runtime.ServeHTTP(rec, req)
		return rec
	}

	// 1. First request establishes soft affinity and adopts recovery memory.
	if res := sendGemini(false, nil); res.Code != http.StatusOK {
		t.Fatalf("first request failed: %d %s", res.Code, res.Body.String())
	}
	// 2. Second request hits soft affinity (gateway.affinity.selected) and stream buffer passthrough (gateway.stream.passthrough).
	mode.Store(2)
	if res := sendGemini(true, nil); res.Code != http.StatusOK {
		t.Fatalf("stream request failed: %d %s", res.Code, res.Body.String())
	}
	// 3. Policy eval failure (with SavePolicyErrorText=true!) and budget failure.
	if res := sendGemini(false, map[string]string{"X-Trigger-Fail": "1"}); res.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 policy failure, got %d", res.Code)
	}
	if res := sendGemini(false, map[string]string{"X-Trigger-Budget": "1"}); res.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 budget failure, got %d", res.Code)
	}
	// 4. Upstream 503 triggers cooldown (gateway.cooldown.activated).
	mode.Store(1)
	if res := sendGemini(false, nil); res.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 from upstream, got %d", res.Code)
	}

	entries := buf.entries(t)
	if len(findLogsByMsg(entries, "recovery.memory.adopted")) == 0 {
		t.Fatalf("expected recovery.memory.adopted DEBUG log: %s", buf.String())
	}
	if len(findLogsByMsg(entries, "gateway.affinity.selected")) == 0 {
		t.Fatalf("expected gateway.affinity.selected DEBUG log: %s", buf.String())
	}
	if len(findLogsByMsg(entries, "gateway.stream.passthrough")) == 0 {
		t.Fatalf("expected gateway.stream.passthrough DEBUG log: %s", buf.String())
	}
	cooldownLogs := findLogsByMsg(entries, "gateway.cooldown.activated")
	if len(cooldownLogs) != 1 || cooldownLogs[0]["upstream_id"] != float64(upstreamID) || cooldownLogs[0]["trigger_status"] != float64(503) {
		t.Fatalf("unexpected gateway.cooldown.activated logs: %#v", cooldownLogs)
	}
	policyLogs := findLogsByMsg(entries, "gateway.policy.failed")
	if len(policyLogs) != 2 || policyLogs[0]["category"] != "policy_error" || policyLogs[1]["category"] != "budget" ||
		policyLogs[0]["policy_id"] != policyRef {
		t.Fatalf("unexpected gateway.policy.failed logs: %#v", policyLogs)
	}

	// Verify DiagnosticText WAS recorded in observation sink (SavePolicyErrorText=true), proving it ran and was intentionally excluded from slog!
	foundObsDiagnostic := false
	for len(runtime.observations) > 0 {
		obs := <-runtime.observations
		for _, d := range obs.Diagnostics {
			if strings.Contains(d.Text, diagnosticSecret) {
				foundObsDiagnostic = true
			}
		}
	}
	if !foundObsDiagnostic {
		t.Fatal("expected SavePolicyErrorText=true to populate observation diagnostic text")
	}

	// Strict redline check across ALL emitted DEBUG/INFO/WARN/ERROR logs.
	allLogs := buf.String()
	for name, secret := range map[string]string{
		"gateway_key":         gatewayKey,
		"upstream_credential": upstreamSecret,
		"diagnostic_text":     diagnosticSecret,
		"session_key":         sessionSecret,
		"request_body":        promptSecret,
		"sse_frame":           sseFrameSecret,
	} {
		if strings.Contains(allLogs, secret) {
			t.Fatalf("SECURITY REDLINE VIOLATION: %s (%q) leaked in slog output:\n%s", name, secret, allLogs)
		}
	}
}
