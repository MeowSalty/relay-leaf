package management

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
)

func TestRuntimeHealthCooldownClearAndGroupedAttemptStats(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "relay.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Initialize(ctx, "keeper", []byte("keeper-password")); err != nil {
		t.Fatal(err)
	}
	runtime := gateway.NewRuntime(store)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	worker, stopWorker := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() { defer close(stopped); runtime.Observe(worker) }()
	t.Cleanup(func() { stopWorker(); <-stopped })

	admin := New(store, runtime)

	var mode atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch mode.Load() {
		case 0:
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: message_start\ndata: {\"message\":{\"model\":\"wire\",\"usage\":{\"input_tokens\":5,\"output_tokens\":0}}}\n\n")
			_, _ = io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
		case 1:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"model":"wire","usage":{"input_tokens":3,"output_tokens":2}}`)
		default:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error":"rate_limited"}`)
		}
	}))
	t.Cleanup(upstream.Close)

	login := adminCall(admin, http.MethodPost, "/session", `{"username":"keeper","password":"keeper-password"}`, nil)
	if login.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", login.Code, login.Body)
	}
	cookie := login.Result().Cookies()[0]

	created := adminCall(admin, http.MethodPost, "/minimal-access", `{
"upstream":{"connections":{"anthropic":{"base_url":"`+upstream.URL+`/vendor","endpoints":{"v1/messages":"/messages"}}},"runtime_settings":{"cooldown_ms":60000,"cooldown_statuses":[429]}},
"credential":{"authentication":{"anthropic":{"mode":"bearer"}},"material":"secret","model_access":{"anthropic":{"models":["wire"]}}},
"native_passthrough_mode":"any"}`, cookie)
	if created.Code != http.StatusCreated {
		t.Fatalf("minimal-access failed: %d %s", created.Code, created.Body)
	}
	var cfg struct {
		UpstreamID   string `json:"upstream_id"`
		CredentialID string `json:"credential_id"`
		KeyID        string `json:"gateway_key_id"`
		Material     string `json:"material"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &cfg); err != nil {
		t.Fatal(err)
	}

	callGateway := func(wantStatus int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"wire"}`))
		req.Header.Set("x-api-key", cfg.Material)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		runtime.ServeHTTP(rec, req)
		if rec.Code != wantStatus {
			t.Fatalf("gateway status = %d, want %d: %s", rec.Code, wantStatus, rec.Body)
		}
	}

	// 1. SSE success
	mode.Store(0)
	callGateway(http.StatusOK)
	// 2. Non-stream success
	mode.Store(1)
	callGateway(http.StatusOK)
	// 3. 429 triggers passive cooldown
	mode.Store(2)
	callGateway(http.StatusTooManyRequests)

	// Invalid upstream_id query param -> 400.
	if bad := adminCall(admin, http.MethodGet, "/runtime/health?upstream_id=abc", "", cookie); bad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid upstream_id, got %d: %s", bad.Code, bad.Body)
	}

	// GET /runtime/health?upstream_id=...
	healthResp := adminCall(admin, http.MethodGet, "/runtime/health?upstream_id="+cfg.UpstreamID, "", cookie)
	if healthResp.Code != http.StatusOK {
		t.Fatalf("runtime health failed: %d %s", healthResp.Code, healthResp.Body)
	}
	var health gateway.RuntimeHealth
	if err := json.Unmarshal(healthResp.Body.Bytes(), &health); err != nil {
		t.Fatal(err)
	}
	if health.Scope != "current_process" || health.WindowSeconds != 3600 || health.BucketSeconds != 300 {
		t.Fatalf("unexpected health header: %+v", health)
	}
	if len(health.Upstreams) != 1 || len(health.Upstreams[0].Buckets) != 12 {
		t.Fatalf("expected 1 upstream with 12 buckets, got %+v", health.Upstreams)
	}
	if health.Upstreams[0].Window.Total != 3 || health.Upstreams[0].Window.Success2xx != 2 || health.Upstreams[0].Window.RateLimited429 != 1 {
		t.Fatalf("unexpected upstream window: %+v", health.Upstreams[0].Window)
	}
	if len(health.Cooldowns) != 1 || health.Cooldowns[0].Trigger != "status_429" || health.Cooldowns[0].TriggerStatus != 429 {
		t.Fatalf("unexpected cooldowns: %+v", health.Cooldowns)
	}

	// Invalid clear payloads -> 400.
	if bad := adminCall(admin, http.MethodPost, "/runtime/cooldowns/clear", `{}`, cookie); bad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty clear body, got %d", bad.Code)
	}
	if bad := adminCall(admin, http.MethodPost, "/runtime/cooldowns/clear", `{"upstream_id":"`+cfg.UpstreamID+`","credential_id":"`+cfg.CredentialID+`"}`, cookie); bad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for mixed clear body, got %d", bad.Code)
	}

	// Exact clear -> cleared: 1, repeat -> cleared: 0.
	exactBody := `{"scope":"target","credential_id":"` + cfg.CredentialID + `","native_interface":"anthropic","version":"v1","operation":"messages","wire_model":"wire"}`
	clearedResp := adminCall(admin, http.MethodPost, "/runtime/cooldowns/clear", exactBody, cookie)
	if clearedResp.Code != http.StatusOK || !strings.Contains(clearedResp.Body.String(), `"cleared":1`) {
		t.Fatalf("exact clear failed: %d %s", clearedResp.Code, clearedResp.Body)
	}
	clearedAgain := adminCall(admin, http.MethodPost, "/runtime/cooldowns/clear", exactBody, cookie)
	if clearedAgain.Code != http.StatusOK || !strings.Contains(clearedAgain.Body.String(), `"cleared":0`) {
		t.Fatalf("idempotent clear failed: %d %s", clearedAgain.Code, clearedAgain.Body)
	}

	// Trigger cooldown again, then test upstream-wide clear and revoked-session protection.
	mode.Store(2)
	callGateway(http.StatusTooManyRequests)

	// Create a second admin, log in, then disable it so its session is revoked in DB.
	createSecond := adminCall(admin, http.MethodPost, "/accounts", `{"username":"temp","password":"temp-password"}`, cookie)
	if createSecond.Code != http.StatusCreated {
		t.Fatalf("create second admin failed: %d %s", createSecond.Code, createSecond.Body)
	}
	var second struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(createSecond.Body.Bytes(), &second)
	secondLogin := adminCall(admin, http.MethodPost, "/session", `{"username":"temp","password":"temp-password"}`, nil)
	if secondLogin.Code != http.StatusOK {
		t.Fatalf("second login failed: %d", secondLogin.Code)
	}
	secondCookie := secondLogin.Result().Cookies()[0]
	disableSecond := adminCall(admin, http.MethodPost, "/accounts/"+second.ID+"/state", `{"enabled":false}`, cookie)
	if disableSecond.Code != http.StatusOK {
		t.Fatalf("disable second admin failed: %d %s", disableSecond.Code, disableSecond.Body)
	}
	revokedClear := adminCall(admin, http.MethodPost, "/runtime/cooldowns/clear", `{"scope":"upstream","upstream_id":"`+cfg.UpstreamID+`"}`, secondCookie)
	if revokedClear.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for revoked admin session, got %d: %s", revokedClear.Code, revokedClear.Body)
	}
	// Cooldown must still be active after revoked attempt!
	stillCooling := adminCall(admin, http.MethodPost, "/runtime/cooldowns/clear", `{"scope":"upstream","upstream_id":"`+cfg.UpstreamID+`"}`, cookie)
	if stillCooling.Code != http.StatusOK || !strings.Contains(stillCooling.Body.String(), `"cleared":1`) {
		t.Fatalf("expected active admin to clear 1 cooldown, got %d: %s", stillCooling.Code, stillCooling.Body)
	}

	// Wait for observation worker to persist the 4 attempts.
	deadline := time.Now().Add(5 * time.Second)
	for {
		statsResp := adminCall(admin, http.MethodGet, "/observations/attempts/stats?group_by=upstream", "", cookie)
		if statsResp.Code != http.StatusOK {
			t.Fatalf("attempt stats failed: %d %s", statsResp.Code, statsResp.Body)
		}
		var payload struct {
			Stats struct {
				Count    int `json:"count"`
				Outcomes struct {
					Total          int `json:"total"`
					Success2xx     int `json:"success_2xx"`
					RateLimited429 int `json:"rate_limited_429"`
				} `json:"outcomes"`
				Latency struct {
					TTFBSamples     int    `json:"ttfb_samples"`
					TTFTSamples     int    `json:"ttft_samples"`
					DurationSamples int    `json:"duration_samples"`
					TTFBP50Ms       *int64 `json:"ttfb_p50_ms"`
					TTFTP50Ms       *int64 `json:"ttft_p50_ms"`
				} `json:"latency"`
			} `json:"stats"`
			Breakdown struct {
				GroupBy string `json:"group_by"`
				Items   []struct {
					Key   string `json:"key"`
					Count int    `json:"count"`
				} `json:"items"`
			} `json:"breakdown"`
		}
		if err := json.Unmarshal(statsResp.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Stats.Count == 4 {
			if payload.Stats.Outcomes.Success2xx != 2 || payload.Stats.Outcomes.RateLimited429 != 2 {
				t.Fatalf("unexpected outcomes: %+v", payload.Stats.Outcomes)
			}
			if payload.Stats.Latency.TTFBSamples != 4 || payload.Stats.Latency.TTFTSamples != 1 || payload.Stats.Latency.DurationSamples != 4 {
				t.Fatalf("unexpected latency samples: %+v", payload.Stats.Latency)
			}
			if payload.Breakdown.GroupBy != "upstream" || len(payload.Breakdown.Items) != 1 || payload.Breakdown.Items[0].Key != cfg.UpstreamID || payload.Breakdown.Items[0].Count != 4 {
				t.Fatalf("unexpected breakdown: %+v", payload.Breakdown)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for 4 observations, last count=%d body=%s", payload.Stats.Count, statsResp.Body)
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Verify invalid group_by -> 400.
	if bad := adminCall(admin, http.MethodGet, "/observations/attempts/stats?group_by=unknown", "", cookie); bad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid group_by, got %d: %s", bad.Code, bad.Body)
	}
}

func TestRuntimeInFlightEndpointLifecycle(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "relay.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Initialize(ctx, "keeper", []byte("keeper-password")); err != nil {
		t.Fatal(err)
	}
	runtime := gateway.NewRuntime(store)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	admin := New(store, runtime)

	entered := make(chan struct{})
	sendHeaders := make(chan struct{})
	finishStream := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		close(entered)
		<-sendHeaders
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "event: message_start\ndata: {\"message\":{\"model\":\"wire\",\"usage\":{\"input_tokens\":4,\"output_tokens\":0}}}\n\n")
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		<-finishStream
		_, _ = io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	}))
	t.Cleanup(upstream.Close)

	gw := httptest.NewServer(runtime)
	t.Cleanup(gw.Close)

	login := adminCall(admin, http.MethodPost, "/session", `{"username":"keeper","password":"keeper-password"}`, nil)
	if login.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", login.Code, login.Body)
	}
	cookie := login.Result().Cookies()[0]

	created := adminCall(admin, http.MethodPost, "/minimal-access", `{
"upstream":{"connections":{"anthropic":{"base_url":"`+upstream.URL+`/vendor","endpoints":{"v1/messages":"/messages"}}}},
"credential":{"authentication":{"anthropic":{"mode":"bearer"}},"material":"secret","model_access":{"anthropic":{"models":["wire"]}}},
"native_passthrough_mode":"any"}`, cookie)
	if created.Code != http.StatusCreated {
		t.Fatalf("minimal-access failed: %d %s", created.Code, created.Body)
	}
	var cfg struct {
		UpstreamID   string `json:"upstream_id"`
		CredentialID string `json:"credential_id"`
		KeyID        string `json:"gateway_key_id"`
		Material     string `json:"material"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &cfg); err != nil {
		t.Fatal(err)
	}

	// Invalid query parameters -> 400.
	for _, path := range []string{
		"/runtime/in-flight?caller_id=abc",
		"/runtime/in-flight?upstream_id=abc",
		"/runtime/in-flight?credential_id=abc",
		"/runtime/in-flight?limit=0",
		"/runtime/in-flight?limit=201",
	} {
		if bad := adminCall(admin, http.MethodGet, path, "", cookie); bad.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for %s, got %d: %s", path, bad.Code, bad.Body)
		}
	}

	// Start a live streaming request against the gateway.
	done := make(chan error, 1)
	go func() {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, gw.URL+"/v1/messages", strings.NewReader(`{"model":"wire"}`))
		if err != nil {
			done <- err
			return
		}
		req.Header.Set("x-api-key", cfg.Material)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			done <- err
			return
		}
		defer func() { _ = resp.Body.Close() }()
		_, err = io.Copy(io.Discard, resp.Body)
		done <- err
	}()

	<-entered

	// Phase 1: waiting for upstream response headers.
	resp1 := adminCall(admin, http.MethodGet, "/runtime/in-flight?upstream_id="+cfg.UpstreamID+"&wire_model=wire", "", cookie)
	if resp1.Code != http.StatusOK {
		t.Fatalf("in-flight failed: %d %s", resp1.Code, resp1.Body)
	}
	var snap1 gateway.InFlightSnapshot
	if err := json.Unmarshal(resp1.Body.Bytes(), &snap1); err != nil {
		t.Fatal(err)
	}
	if snap1.Scope != "current_process" || snap1.Total != 1 || len(snap1.Items) != 1 {
		t.Fatalf("unexpected phase-1 snapshot: %+v", snap1)
	}
	item1 := snap1.Items[0]
	if item1.Stage != "attempt" || item1.Model != "wire" || item1.CurrentAttempt == nil || item1.CurrentAttempt.Phase != "waiting_response" {
		t.Fatalf("unexpected phase-1 item: %+v", item1)
	}

	// Mismatched wire_model filter returns empty.
	miss := adminCall(admin, http.MethodGet, "/runtime/in-flight?wire_model=other", "", cookie)
	if miss.Code != http.StatusOK || !strings.Contains(miss.Body.String(), `"total":0`) {
		t.Fatalf("expected empty filtered snapshot, got %d %s", miss.Code, miss.Body)
	}

	// Phase 2: release headers & first SSE event, wait until phase == streaming with TTFB and TTFT populated.
	close(sendHeaders)
	deadline := time.Now().Add(3 * time.Second)
	for {
		resp2 := adminCall(admin, http.MethodGet, "/runtime/in-flight?caller_id="+cfg.KeyID, "", cookie)
		if resp2.Code != http.StatusOK {
			t.Fatalf("in-flight phase-2 failed: %d %s", resp2.Code, resp2.Body)
		}
		var snap2 gateway.InFlightSnapshot
		if err := json.Unmarshal(resp2.Body.Bytes(), &snap2); err != nil {
			t.Fatal(err)
		}
		if len(snap2.Items) == 1 && snap2.Items[0].CurrentAttempt != nil &&
			snap2.Items[0].CurrentAttempt.Phase == "streaming" &&
			snap2.Items[0].CurrentAttempt.TTFBMs != nil &&
			snap2.Items[0].CurrentAttempt.TTFTMs != nil {
			if snap2.Items[0].Stage != "delivery" || snap2.Items[0].CurrentAttempt.Status != 200 || snap2.Items[0].CurrentAttempt.ResponseMode != "sse" {
				t.Fatalf("unexpected phase-2 item: %+v", snap2.Items[0])
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for streaming phase, last=%s", resp2.Body)
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Phase 3: finish stream and confirm in-flight clears to 0.
	close(finishStream)
	if err := <-done; err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for {
		resp3 := adminCall(admin, http.MethodGet, "/runtime/in-flight", "", cookie)
		var snap3 gateway.InFlightSnapshot
		if err := json.Unmarshal(resp3.Body.Bytes(), &snap3); err != nil {
			t.Fatal(err)
		}
		if snap3.Total == 0 && len(snap3.Items) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for in-flight to clear, last=%+v", snap3)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func TestRuntimeCooldownsClearScopesAndAutoSuspend(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "relay.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Initialize(ctx, "keeper", []byte("keeper-password")); err != nil {
		t.Fatal(err)
	}
	runtime := gateway.NewRuntime(store)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	admin := New(store, runtime)

	var mode atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch mode.Load() {
		case 0:
			// Streaming response with >= 16 output tokens so GET /runtime/health exposes short_window.tokens_per_sec.
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "event: message_start\ndata: {\"message\":{\"model\":\"wire\",\"usage\":{\"input_tokens\":5,\"output_tokens\":0}}}\n\n")
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			time.Sleep(30 * time.Millisecond)
			_, _ = io.WriteString(w, "event: message_delta\ndata: {\"usage\":{\"output_tokens\":32}}\n\n")
			_, _ = io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
		case 1:
			// 429 -> target cooldown
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error":"rate_limited"}`)
		case 2:
			// 401 -> credential-scoped suspend
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":"invalid_api_key"}`)
		}
	}))
	t.Cleanup(upstream.Close)

	login := adminCall(admin, http.MethodPost, "/session", `{"username":"keeper","password":"keeper-password"}`, nil)
	if login.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", login.Code, login.Body)
	}
	cookie := login.Result().Cookies()[0]

	created := adminCall(admin, http.MethodPost, "/minimal-access", `{
"upstream":{"connections":{"anthropic":{"base_url":"`+upstream.URL+`/vendor","endpoints":{"v1/messages":"/messages"}}},"runtime_settings":{"cooldown_ms":60000,"cooldown_statuses":[429]}},
"credential":{"authentication":{"anthropic":{"mode":"bearer"}},"material":"secret","model_access":{"anthropic":{"models":["wire","wire2"]}}},
"native_passthrough_mode":"any"}`, cookie)
	if created.Code != http.StatusCreated {
		t.Fatalf("minimal-access failed: %d %s", created.Code, created.Body)
	}
	var cfg struct {
		UpstreamID   string `json:"upstream_id"`
		CredentialID string `json:"credential_id"`
		Material     string `json:"material"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &cfg); err != nil {
		t.Fatal(err)
	}

	callGateway := func(model string, wantStatus int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"`+model+`","stream":true}`))
		req.Header.Set("x-api-key", cfg.Material)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		runtime.ServeHTTP(rec, req)
		if rec.Code != wantStatus {
			t.Fatalf("gateway(%s) status = %d, want %d: %s", model, rec.Code, wantStatus, rec.Body)
		}
	}

	// 1. Real SSE call populates short_window.tokens_per_sec in GET /runtime/health.
	mode.Store(0)
	callGateway("wire", http.StatusOK)
	healthResp := adminCall(admin, http.MethodGet, "/runtime/health?upstream_id="+cfg.UpstreamID, "", cookie)
	if healthResp.Code != http.StatusOK {
		t.Fatalf("runtime health failed: %d %s", healthResp.Code, healthResp.Body)
	}
	var health gateway.RuntimeHealth
	if err := json.Unmarshal(healthResp.Body.Bytes(), &health); err != nil {
		t.Fatal(err)
	}
	if len(health.Upstreams) != 1 || health.Upstreams[0].ShortWindow == nil || health.Upstreams[0].ShortWindow.TokensPerSec == nil || *health.Upstreams[0].ShortWindow.TokensPerSec <= 0 {
		t.Fatalf("expected short_window.tokens_per_sec > 0 in GET /runtime/health, got %+v", health.Upstreams)
	}
	if len(health.Credentials) != 1 || health.Credentials[0].ShortWindow == nil || health.Credentials[0].ShortWindow.TokensPerSec == nil || *health.Credentials[0].ShortWindow.TokensPerSec <= 0 {
		t.Fatalf("expected credential short_window.tokens_per_sec > 0, got %+v", health.Credentials)
	}

	// 2. Scope mismatch / missing scope / invalid scope payloads must return 400.
	invalidPayloads := []string{
		`{"upstream_id":"` + cfg.UpstreamID + `"}`,
		`{"credential_id":"` + cfg.CredentialID + `"}`,
		`{"credential_id":"` + cfg.CredentialID + `","native_interface":"anthropic","version":"v1","operation":"messages","wire_model":"wire"}`,
		`{"scope":"invalid","upstream_id":"` + cfg.UpstreamID + `"}`,
		`{"scope":"credential","upstream_id":"` + cfg.UpstreamID + `"}`,
		`{"scope":"upstream","credential_id":"` + cfg.CredentialID + `"}`,
		`{"scope":"target","credential_id":"` + cfg.CredentialID + `"}`,
		`{"scope":"credential","credential_id":"` + cfg.CredentialID + `","native_interface":"anthropic","version":"v1","operation":"messages","wire_model":"wire"}`,
		`{"credential_id":"` + cfg.CredentialID + `","native_interface":"anthropic","version":"v1"}`,
	}
	for _, body := range invalidPayloads {
		if bad := adminCall(admin, http.MethodPost, "/runtime/cooldowns/clear", body, cookie); bad.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for payload %s, got %d: %s", body, bad.Code, bad.Body)
		}
	}

	// 3. Trigger target cooldown (429 on wire) then explicit scope:"target" clear.
	mode.Store(1)
	callGateway("wire", http.StatusTooManyRequests)
	clearTarget := adminCall(admin, http.MethodPost, "/runtime/cooldowns/clear",
		`{"scope":"target","credential_id":"`+cfg.CredentialID+`","native_interface":"anthropic","version":"v1","operation":"messages","wire_model":"wire"}`, cookie)
	if clearTarget.Code != http.StatusOK || !strings.Contains(clearTarget.Body.String(), `"cleared":1`) {
		t.Fatalf("explicit scope=target clear failed: %d %s", clearTarget.Code, clearTarget.Body)
	}

	// 4. Trigger target cooldown (429 on wire) + credential suspend (401 on wire2), then clear by explicit scope:"credential".
	mode.Store(1)
	callGateway("wire", http.StatusTooManyRequests)
	mode.Store(2)
	callGateway("wire2", http.StatusUnauthorized)

	clearCred := adminCall(admin, http.MethodPost, "/runtime/cooldowns/clear",
		`{"scope":"credential","credential_id":"`+cfg.CredentialID+`"}`, cookie)
	if clearCred.Code != http.StatusOK || !strings.Contains(clearCred.Body.String(), `"cleared":2`) {
		t.Fatalf("explicit scope=credential clear failed: %d %s", clearCred.Code, clearCred.Body)
	}
	// Idempotent repeat with explicit scope:"credential".
	clearCredAgain := adminCall(admin, http.MethodPost, "/runtime/cooldowns/clear",
		`{"scope":"credential","credential_id":"`+cfg.CredentialID+`"}`, cookie)
	if clearCredAgain.Code != http.StatusOK || !strings.Contains(clearCredAgain.Body.String(), `"cleared":0`) {
		t.Fatalf("idempotent credential clear failed: %d %s", clearCredAgain.Code, clearCredAgain.Body)
	}

	// 5. Trigger credential suspend again and clear with explicit scope:"upstream".
	mode.Store(2)
	callGateway("wire", http.StatusUnauthorized)
	clearUpstream := adminCall(admin, http.MethodPost, "/runtime/cooldowns/clear",
		`{"scope":"upstream","upstream_id":"`+cfg.UpstreamID+`"}`, cookie)
	if clearUpstream.Code != http.StatusOK || !strings.Contains(clearUpstream.Body.String(), `"cleared":1`) {
		t.Fatalf("explicit scope=upstream clear failed: %d %s", clearUpstream.Code, clearUpstream.Body)
	}

	// Confirm gateway traffic succeeds again after clearing suspend.
	mode.Store(0)
	callGateway("wire", http.StatusOK)
}

func TestRuntimeHealthQueryParamsWaitingAndEnhancedFields(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "relay.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Initialize(ctx, "keeper", []byte("keeper-password")); err != nil {
		t.Fatal(err)
	}
	runtime := gateway.NewRuntime(store)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	admin := New(store, runtime)

	var mode atomic.Int32
	holdEntered := make(chan struct{})
	holdRelease := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch mode.Load() {
		case 0:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"model":"wire","usage":{"input_tokens":3,"output_tokens":2}}`)
		case 1:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error":{"type":"rate_limit_error","message":"slow down"}}`)
		case 2:
			select {
			case holdEntered <- struct{}{}:
			default:
			}
			<-holdRelease
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"model":"wire","usage":{"input_tokens":2,"output_tokens":2}}`)
		}
	}))
	t.Cleanup(upstream.Close)

	gw := httptest.NewServer(runtime)
	t.Cleanup(gw.Close)

	login := adminCall(admin, http.MethodPost, "/session", `{"username":"keeper","password":"keeper-password"}`, nil)
	if login.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", login.Code, login.Body)
	}
	cookie := login.Result().Cookies()[0]

	// Create upstream with concurrency_limit=1 and two credentials, plus a profile enabling capacity waiting.
	created := adminCall(admin, http.MethodPost, "/minimal-access", `{
"upstream":{"connections":{"anthropic":{"base_url":"`+upstream.URL+`/vendor","endpoints":{"v1/messages":"/messages"}}},"runtime_settings":{"concurrency_limit":1,"cooldown_ms":60000,"cooldown_statuses":[429]}},
"credential":{"authentication":{"anthropic":{"mode":"bearer"}},"material":"secret-1","model_access":{"anthropic":{"models":["wire"]}}},
"native_passthrough_mode":"any"}`, cookie)
	if created.Code != http.StatusCreated {
		t.Fatalf("minimal-access failed: %d %s", created.Code, created.Body)
	}
	var cfg struct {
		UpstreamID       string `json:"upstream_id"`
		CredentialID     string `json:"credential_id"`
		RequestProfileID string `json:"request_profile_id"`
		Material         string `json:"material"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &cfg); err != nil {
		t.Fatal(err)
	}

	// Enable capacity_wait_mode on the request profile.
	profDetail := adminCall(admin, http.MethodGet, "/request-profiles/"+cfg.RequestProfileID, "", cookie)
	if profDetail.Code != http.StatusOK {
		t.Fatalf("get request profile failed: %d %s", profDetail.Code, profDetail.Body)
	}
	var profResp struct {
		Marks struct {
			Routing string `json:"routing"`
		} `json:"marks"`
	}
	if err := json.Unmarshal(profDetail.Body.Bytes(), &profResp); err != nil {
		t.Fatal(err)
	}
	patchProf := adminCall(admin, http.MethodPatch, "/request-profiles/"+cfg.RequestProfileID, `{
"routing":{"baseline":`+strconvQuote(profResp.Marks.Routing)+`,"value":{"capacity_wait_mode":"wait_when_exhausted","capacity_wait_timeout_ms":10000,"capacity_wait_max_queue":10}}}`, cookie)
	if patchProf.Code != http.StatusOK {
		t.Fatalf("patch request profile failed: %d %s", patchProf.Code, patchProf.Body)
	}

	// Invalid query parameters must return 400 invalid_input (include_buckets is strict "true"/"false").
	for _, path := range []string{
		"/runtime/health?upstream_id=0",
		"/runtime/health?credential_id=abc",
		"/runtime/health?credential_id=0",
		"/runtime/health?credential_id=-5",
		"/runtime/health?include_buckets=yes",
		"/runtime/health?include_buckets=2",
		"/runtime/health?include_buckets=t",
		"/runtime/health?include_buckets=1",
		"/runtime/health?include_buckets=0",
		"/runtime/health?include_buckets=TRUE",
		"/runtime/health?include_buckets=False",
	} {
		if bad := adminCall(admin, http.MethodGet, path, "", cookie); bad.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for %s, got %d: %s", path, bad.Code, bad.Body)
		}
	}

	// Send one success and one 429 failure.
	callGateway := func(wantStatus int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"wire"}`))
		req.Header.Set("x-api-key", cfg.Material)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		runtime.ServeHTTP(rec, req)
		if rec.Code != wantStatus {
			t.Fatalf("gateway status = %d, want %d: %s", rec.Code, wantStatus, rec.Body)
		}
	}
	mode.Store(0)
	callGateway(http.StatusOK)
	mode.Store(1)
	callGateway(http.StatusTooManyRequests)

	// Verify strict include_buckets=true vs false / empty.
	{
		path := "/runtime/health?include_buckets=true"
		resp := adminCall(admin, http.MethodGet, path, "", cookie)
		if resp.Code != http.StatusOK {
			t.Fatalf("%s failed: %d %s", path, resp.Code, resp.Body)
		}
		var h gateway.RuntimeHealth
		if err := json.Unmarshal(resp.Body.Bytes(), &h); err != nil {
			t.Fatal(err)
		}
		if len(h.Upstreams) != 1 || len(h.Upstreams[0].Buckets) != 12 || len(h.Credentials) != 1 || len(h.Credentials[0].Buckets) != 12 {
			t.Fatalf("%s expected 12 buckets on upstream and cred, got up=%+v cred=%+v", path, h.Upstreams, h.Credentials)
		}
		if len(h.Upstreams[0].ShortWindowTargets) != 0 || len(h.Credentials[0].ShortWindowTargets) != 0 {
			t.Fatalf("%s should omit short_window_targets without id filter", path)
		}
	}
	for _, path := range []string{"/runtime/health?include_buckets=false", "/runtime/health?include_buckets="} {
		resp := adminCall(admin, http.MethodGet, path, "", cookie)
		if resp.Code != http.StatusOK {
			t.Fatalf("%s failed: %d %s", path, resp.Code, resp.Body)
		}
		var h gateway.RuntimeHealth
		if err := json.Unmarshal(resp.Body.Bytes(), &h); err != nil {
			t.Fatal(err)
		}
		if len(h.Upstreams) != 1 || len(h.Upstreams[0].Buckets) != 0 || len(h.Credentials) != 1 || len(h.Credentials[0].Buckets) != 0 {
			t.Fatalf("%s expected no buckets, got up=%+v cred=%+v", path, h.Upstreams, h.Credentials)
		}
	}

	// Verify credential_id filter returns buckets, short_window_targets, last_call_at, last_success_at, last_failure.
	credResp := adminCall(admin, http.MethodGet, "/runtime/health?credential_id="+cfg.CredentialID, "", cookie)
	if credResp.Code != http.StatusOK {
		t.Fatalf("credential_id health failed: %d %s", credResp.Code, credResp.Body)
	}
	var credHealth gateway.RuntimeHealth
	if err := json.Unmarshal(credResp.Body.Bytes(), &credHealth); err != nil {
		t.Fatal(err)
	}
	if len(credHealth.Upstreams) != 1 || len(credHealth.Upstreams[0].Buckets) != 0 || len(credHealth.Credentials) != 1 {
		t.Fatalf("unexpected credential_id response: %+v", credHealth)
	}
	ch := credHealth.Credentials[0]
	if len(ch.Buckets) != 12 || len(ch.ShortWindowTargets) != 1 {
		t.Fatalf("expected 12 buckets and 1 short_window_target on cred, got buckets=%d targets=%+v", len(ch.Buckets), ch.ShortWindowTargets)
	}
	if ch.LastCallAt == nil || ch.LastSuccessAt == nil || ch.LastFailure == nil {
		t.Fatalf("expected last_call_at/last_success_at/last_failure populated, got %+v", ch)
	}
	if ch.LastFailure.Outcome != "rate_limited_429" || ch.LastFailure.Status != 429 || ch.LastFailure.NativeInterface != "anthropic" || ch.LastFailure.WireModel != "wire" {
		t.Fatalf("unexpected cred last_failure: %+v", ch.LastFailure)
	}
	if len(credHealth.Cooldowns) != 1 || credHealth.Cooldowns[0].Trigger != "status_429" {
		t.Fatalf("expected 1 cooldown for credential, got %+v", credHealth.Cooldowns)
	}

	// Clear cooldown, then verify live waiting_capacity_total & waiting_capacity during concurrency queueing.
	clearResp := adminCall(admin, http.MethodPost, "/runtime/cooldowns/clear", `{"scope":"all"}`, cookie)
	if clearResp.Code != http.StatusOK {
		t.Fatalf("clear cooldowns failed: %d %s", clearResp.Code, clearResp.Body)
	}

	mode.Store(2)
	doLive := func() chan error {
		done := make(chan error, 1)
		go func() {
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, gw.URL+"/v1/messages", strings.NewReader(`{"model":"wire"}`))
			if err != nil {
				done <- err
				return
			}
			req.Header.Set("x-api-key", cfg.Material)
			req.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				done <- err
				return
			}
			defer func() { _ = resp.Body.Close() }()
			_, err = io.Copy(io.Discard, resp.Body)
			done <- err
		}()
		return done
	}

	req1Done := doLive()
	<-holdEntered
	req2Done := doLive()

	deadline := time.Now().Add(3 * time.Second)
	for {
		resp := adminCall(admin, http.MethodGet, "/runtime/health", "", cookie)
		if resp.Code != http.StatusOK {
			t.Fatalf("health during wait failed: %d %s", resp.Code, resp.Body)
		}
		var h gateway.RuntimeHealth
		if err := json.Unmarshal(resp.Body.Bytes(), &h); err != nil {
			t.Fatal(err)
		}
		if h.WaitingCapacityTotal == 1 && len(h.Upstreams) == 1 && h.Upstreams[0].WaitingCapacity == 1 &&
			len(h.Credentials) == 1 && h.Credentials[0].WaitingCapacity == 1 {
			break
		}
		if time.Now().After(deadline) {
			close(holdRelease)
			t.Fatalf("timed out waiting for waiting_capacity=1, last=%+v", h)
		}
		time.Sleep(15 * time.Millisecond)
	}

	close(holdRelease)
	if err := <-req1Done; err != nil {
		t.Fatalf("req1 failed: %v", err)
	}
	if err := <-req2Done; err != nil {
		t.Fatalf("req2 failed: %v", err)
	}

	after := adminCall(admin, http.MethodGet, "/runtime/health", "", cookie)
	var afterHealth gateway.RuntimeHealth
	if err := json.Unmarshal(after.Body.Bytes(), &afterHealth); err != nil {
		t.Fatal(err)
	}
	if afterHealth.WaitingCapacityTotal != 0 || afterHealth.Upstreams[0].WaitingCapacity != 0 || afterHealth.Credentials[0].WaitingCapacity != 0 {
		t.Fatalf("expected waiting_capacity reset to 0 after completion, got %+v", afterHealth)
	}
}

func strconvQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
