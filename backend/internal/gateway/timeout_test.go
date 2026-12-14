package gateway

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/observation"
)

func overrideTimeouts(t *testing.T, firstByte, idle, nonStream time.Duration) {
	t.Helper()
	prevFirst := streamFirstByteTimeout
	prevIdle := streamIdleTimeout
	prevNonStream := nonStreamTimeout
	streamFirstByteTimeout = func(routing database.Routing) time.Duration {
		if routing.StreamFirstByteTimeoutSec <= 0 {
			return 0
		}
		return firstByte
	}
	streamIdleTimeout = func(routing database.Routing) time.Duration {
		if routing.StreamIdleTimeoutSec <= 0 {
			return 0
		}
		return idle
	}
	nonStreamTimeout = func(routing database.Routing) time.Duration {
		if routing.NonStreamTimeoutSec <= 0 {
			return 0
		}
		return nonStream
	}
	t.Cleanup(func() {
		streamFirstByteTimeout = prevFirst
		streamIdleTimeout = prevIdle
		nonStreamTimeout = prevNonStream
	})
}

type timeoutFixture struct {
	store    *database.Store
	runtime  *Runtime
	firstID  int64
	secondID int64
}

func newTimeoutFixture(t *testing.T, firstURL, secondURL string, cooldownMs int64, concurrencyLimit int) *timeoutFixture {
	t.Helper()
	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "timeout.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Initialize(ctx, "fixture", []byte("fixture password")); err != nil {
		t.Fatal(err)
	}

	createTarget := func(address string) int64 {
		t.Helper()
		ids, _, err := store.CreateMinimalAccess(ctx, database.NewMinimalAccess{
			Upstream: database.UpstreamConfig{
				RuntimeSettings: database.UpstreamRuntime{
					ConcurrencyLimit:         concurrencyLimit,
					CooldownMilliseconds:     cooldownMs,
					CooldownTransportFailure: cooldownMs > 0,
				},
				Connections: map[database.NativeInterface]database.UpstreamConnection{
					database.NativeChatCompletions: {
						BaseURL: address,
						Endpoints: map[database.NativeEndpoint]string{
							{Version: database.NativeVersionV1, Operation: database.OperationGenerate}: "/v1/chat/completions",
						},
					},
					database.NativeMessages: {
						BaseURL: address,
						Endpoints: map[database.NativeEndpoint]string{
							{Version: database.NativeVersionV1, Operation: database.OperationGenerate}:    "/v1/messages",
							{Version: database.NativeVersionV1, Operation: database.OperationCountTokens}: "/v1/messages/count_tokens",
						},
					},
				},
			},
			Credential: database.NewMinimalAccessCredential{
				Material: "fixture-token",
				Authentication: map[database.NativeInterface]database.UpstreamAuth{
					database.NativeChatCompletions: {Mode: database.UpstreamAuthBearer},
					database.NativeMessages:        {Mode: database.UpstreamAuthHeader, HeaderName: "x-api-key"},
				},
				ModelAccess: map[database.NativeInterface]database.ModelAccess{
					database.NativeChatCompletions: {Mode: database.ModelAccessDiscovery},
					database.NativeMessages:        {Mode: database.ModelAccessDiscovery},
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		return ids.UpstreamID
	}

	f := &timeoutFixture{
		store:   store,
		runtime: NewRuntime(store),
		firstID: createTarget(firstURL),
	}
	if secondURL != "" {
		f.secondID = createTarget(secondURL)
	}
	return f
}

func (f *timeoutFixture) createKeyWithRouting(t *testing.T, routing database.Routing, policyID *string) string {
	t.Helper()
	ctx := t.Context()
	if f.secondID != 0 && routing.Selection == "" {
		routing.Selection = "priority"
		routing.UpstreamPriorities = map[int64]int{f.firstID: 10, f.secondID: 1}
	}
	var bindings []database.PolicyBinding
	if policyID != nil {
		bindings = []database.PolicyBinding{{PolicyID: *policyID, Enabled: true}}
	}
	profileID, err := f.store.CreateRequestProfile(ctx, database.NewRequestProfile{
		AllowNativePassthrough: true,
		PolicyBindings:         bindings,
		TargetSelection: &database.NewTargetSelection{
			Upstream:   database.NewTargetRange{AllowMode: database.TargetAllowAll},
			Credential: database.NewTargetRange{AllowMode: database.TargetAllowAll},
		},
		Routing: routing,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, keyMaterial, err := f.store.CreateGatewayKey(ctx, database.NewGatewayKey{RequestProfileID: profileID})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	return keyMaterial
}

func (f *timeoutFixture) nextObservation(t *testing.T) observation.Request {
	t.Helper()
	select {
	case record := <-f.runtime.observations:
		return record
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for observation record")
		return observation.Request{}
	}
}

func callGateway(t *testing.T, runtime *Runtime, key, path, body string) (*httptest.ResponseRecorder, any) {
	t.Helper()
	return callGatewayWithContext(t, t.Context(), runtime, key, path, body)
}

func callGatewayWithContext(t *testing.T, ctx context.Context, runtime *Runtime, key, path, body string) (rec *httptest.ResponseRecorder, recovered any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	defer func() {
		if r := recover(); r != nil {
			recovered = r
		}
	}()
	runtime.ServeHTTP(rec, req)
	return rec, nil
}

func TestStreamFirstByteTimeoutBeforeHeaders(t *testing.T) {
	overrideTimeouts(t, 60*time.Millisecond, 0, 0)

	var firstCalls, secondCalls atomic.Int32
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		firstCalls.Add(1)
		select {
		case <-req.Context().Done():
		case <-time.After(500 * time.Millisecond):
		}
	}))
	t.Cleanup(first.Close)

	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		secondCalls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "data: {\"id\":\"backup\",\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(second.Close)

	t.Run("no retry returns 504, activates cooldown, releases concurrency", func(t *testing.T) {
		f := newTimeoutFixture(t, first.URL, "", 30_000, 1)
		key := f.createKeyWithRouting(t, database.Routing{
			StreamFirstByteTimeoutSec: 1,
		}, nil)

		rec, panicked := callGateway(t, f.runtime, key, "/v1/chat/completions", `{"model":"gpt-4o","stream":true}`)
		if panicked != nil {
			t.Fatalf("unexpected panic: %v", panicked)
		}
		if rec.Code != http.StatusGatewayTimeout || !strings.Contains(rec.Body.String(), `"upstream_timeout"`) {
			t.Fatalf("got status=%d body=%s, want 504 upstream_timeout", rec.Code, rec.Body.String())
		}
		obs := f.nextObservation(t)
		if len(obs.Attempts) != 1 || obs.Attempts[0].State != "transport_failure" || obs.Attempts[0].TransportError != "timeout" {
			t.Fatalf("unexpected attempt observation: %+v", obs.Attempts)
		}
		health := f.runtime.Health(time.Time{}, 0)
		if len(health.Cooldowns) != 1 || health.Cooldowns[0].Trigger != "transport_failure" {
			t.Fatalf("expected active transport_failure cooldown, got %+v", health.Cooldowns)
		}
		if health.Upstreams[0].InFlight != 0 {
			t.Fatalf("expected concurrency slot released, got in_flight=%d", health.Upstreams[0].InFlight)
		}
	})

	t.Run("failover without duplicate timeout permission stops at 504", func(t *testing.T) {
		firstCalls.Store(0)
		secondCalls.Store(0)
		f := newTimeoutFixture(t, first.URL, second.URL, 0, 0)
		key := f.createKeyWithRouting(t, database.Routing{
			AllowRetries:              true,
			MaxAttempts:               2,
			FailoverTransportErrors:   []string{"timeout"},
			StreamFirstByteTimeoutSec: 1,
		}, nil)

		rec, _ := callGateway(t, f.runtime, key, "/v1/chat/completions", `{"model":"gpt-4o","stream":true}`)
		if rec.Code != http.StatusGatewayTimeout || firstCalls.Load() != 1 || secondCalls.Load() != 0 {
			t.Fatalf("got status=%d first=%d second=%d, want 504 with no duplicate failover", rec.Code, firstCalls.Load(), secondCalls.Load())
		}
		_ = f.nextObservation(t)
	})

	t.Run("failover with duplicate timeout permission switches to backup", func(t *testing.T) {
		firstCalls.Store(0)
		secondCalls.Store(0)
		f := newTimeoutFixture(t, first.URL, second.URL, 30_000, 0)
		key := f.createKeyWithRouting(t, database.Routing{
			AllowRetries:                     true,
			MaxAttempts:                      2,
			FailoverTransportErrors:          []string{"timeout"},
			FailoverDuplicateTransportErrors: []string{"timeout"},
			StreamFirstByteTimeoutSec:        1,
		}, nil)

		rec, panicked := callGateway(t, f.runtime, key, "/v1/chat/completions", `{"model":"gpt-4o","stream":true}`)
		if panicked != nil {
			t.Fatalf("unexpected panic: %v", panicked)
		}
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"backup"`) {
			t.Fatalf("expected backup stream, got status=%d body=%s", rec.Code, rec.Body.String())
		}
		if firstCalls.Load() != 1 || secondCalls.Load() != 1 {
			t.Fatalf("expected first=1 second=1, got first=%d second=%d", firstCalls.Load(), secondCalls.Load())
		}
		obs := f.nextObservation(t)
		if len(obs.Attempts) != 2 || obs.Attempts[0].TransportError != "timeout" || obs.Delivery.State != "committed" || obs.Delivery.Attempt != 2 {
			t.Fatalf("unexpected observation: %+v", obs)
		}
	})
}

func TestStreamFirstByteTimeoutAfter200Headers(t *testing.T) {
	overrideTimeouts(t, 70*time.Millisecond, 0, 0)

	var mode atomic.Value
	mode.Store("hang_after_200")

	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		switch mode.Load().(string) {
		case "hang_after_200":
			w.WriteHeader(http.StatusOK)
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			select {
			case <-req.Context().Done():
			case <-time.After(500 * time.Millisecond):
			}
		case "empty_200":
			w.WriteHeader(http.StatusOK)
		case "gzip_200":
			w.Header().Set("Content-Encoding", "gzip")
			w.WriteHeader(http.StatusOK)
			gz := gzip.NewWriter(w)
			_, _ = io.WriteString(gz, "data: {\"model\":\"gz-model\"}\n\ndata: [DONE]\n\n")
			_ = gz.Close()
		}
	}))
	t.Cleanup(first.Close)

	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "data: {\"id\":\"recovered\"}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(second.Close)

	t.Run("200 headers then silent body fails over cleanly and counts as server_or_transport", func(t *testing.T) {
		mode.Store("hang_after_200")
		f := newTimeoutFixture(t, first.URL, second.URL, 30_000, 0)
		key := f.createKeyWithRouting(t, database.Routing{
			AllowRetries:                     true,
			MaxAttempts:                      2,
			FailoverTransportErrors:          []string{"timeout"},
			FailoverDuplicateTransportErrors: []string{"timeout"},
			StreamFirstByteTimeoutSec:        1,
		}, nil)

		rec, panicked := callGateway(t, f.runtime, key, "/v1/chat/completions", `{"model":"gpt-4o","stream":true}`)
		if panicked != nil {
			t.Fatalf("unexpected panic: %v", panicked)
		}
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"recovered"`) {
			t.Fatalf("expected failover to backup after 200-then-hang, got status=%d body=%s", rec.Code, rec.Body.String())
		}
		obs := f.nextObservation(t)
		if len(obs.Attempts) != 2 {
			t.Fatalf("expected 2 attempts, got %+v", obs.Attempts)
		}
		if obs.Attempts[0].Status != 200 || obs.Attempts[0].State != "transport_failure" || obs.Attempts[0].TransportError != "timeout" {
			t.Fatalf("unexpected first attempt facts: %+v", obs.Attempts[0])
		}
		if got := observation.ClassifyAttemptOutcome(obs.Attempts[0]); got != "server_or_transport" {
			t.Fatalf("expected server_or_transport for 200-then-timeout, got %q", got)
		}
		health := f.runtime.Health(time.Time{}, f.firstID)
		if len(health.Upstreams) != 1 || health.Upstreams[0].Window.Success2xx != 0 || health.Upstreams[0].Window.ServerOrTransport != 1 {
			t.Fatalf("expected first upstream health server_or_transport=1 success_2xx=0, got %+v", health.Upstreams)
		}
		if len(health.Cooldowns) != 1 {
			t.Fatalf("expected first upstream cooled down, got %+v", health.Cooldowns)
		}
	})

	t.Run("200 headers then silent body works with precommit keep-alive failover", func(t *testing.T) {
		prevKeep := sseKeepAliveInterval
		prevPre := sseKeepAlivePrecommitDelay
		sseKeepAliveInterval = func(r database.Routing) time.Duration {
			if r.SSEKeepAliveIntervalSec <= 0 {
				return 0
			}
			return 20 * time.Millisecond
		}
		sseKeepAlivePrecommitDelay = func(r database.Routing) time.Duration {
			if !r.SSEKeepAlivePrecommitEnabled() {
				return 0
			}
			return 20 * time.Millisecond
		}
		t.Cleanup(func() {
			sseKeepAliveInterval = prevKeep
			sseKeepAlivePrecommitDelay = prevPre
		})

		mode.Store("hang_after_200")
		f := newTimeoutFixture(t, first.URL, second.URL, 0, 0)
		key := f.createKeyWithRouting(t, database.Routing{
			AllowRetries:                     true,
			MaxAttempts:                      2,
			FailoverTransportErrors:          []string{"timeout"},
			FailoverDuplicateTransportErrors: []string{"timeout"},
			SSEKeepAliveIntervalSec:          15,
			SSEKeepAlivePrecommit:            true,
			StreamFirstByteTimeoutSec:        1,
		}, nil)

		rec, panicked := callGateway(t, f.runtime, key, "/v1/chat/completions", `{"model":"gpt-4o","stream":true}`)
		if panicked != nil {
			t.Fatalf("unexpected panic: %v", panicked)
		}
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), ": keep-alive\n\n") || !strings.Contains(rec.Body.String(), `"recovered"`) {
			t.Fatalf("expected precommit keep-alive + recovered SSE event, got status=%d body=%q", rec.Code, rec.Body.String())
		}
		_ = f.nextObservation(t)
	})

	t.Run("precommit exhausted on first-byte timeout emits SSE error frame", func(t *testing.T) {
		prevKeep := sseKeepAliveInterval
		prevPre := sseKeepAlivePrecommitDelay
		sseKeepAliveInterval = func(r database.Routing) time.Duration {
			if r.SSEKeepAliveIntervalSec <= 0 {
				return 0
			}
			return 20 * time.Millisecond
		}
		sseKeepAlivePrecommitDelay = func(r database.Routing) time.Duration {
			if !r.SSEKeepAlivePrecommitEnabled() {
				return 0
			}
			return 20 * time.Millisecond
		}
		t.Cleanup(func() {
			sseKeepAliveInterval = prevKeep
			sseKeepAlivePrecommitDelay = prevPre
		})

		mode.Store("hang_after_200")
		f := newTimeoutFixture(t, first.URL, "", 0, 0)
		key := f.createKeyWithRouting(t, database.Routing{
			SSEKeepAliveIntervalSec:   15,
			SSEKeepAlivePrecommit:     true,
			StreamFirstByteTimeoutSec: 1,
		}, nil)

		rec, panicked := callGateway(t, f.runtime, key, "/v1/chat/completions", `{"model":"gpt-4o","stream":true}`)
		if panicked != nil {
			t.Fatalf("unexpected panic: %v", panicked)
		}
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), ": keep-alive\n\n") || !strings.Contains(rec.Body.String(), `"upstream_timeout"`) || strings.Contains(rec.Body.String(), "[DONE]") {
			t.Fatalf("expected precommit SSE timeout error frame, got status=%d body=%q", rec.Code, rec.Body.String())
		}
		_ = f.nextObservation(t)
	})

	t.Run("empty 200 SSE body completes without false timeout", func(t *testing.T) {
		mode.Store("empty_200")
		f := newTimeoutFixture(t, first.URL, "", 0, 0)
		key := f.createKeyWithRouting(t, database.Routing{
			StreamFirstByteTimeoutSec: 1,
		}, nil)

		rec, panicked := callGateway(t, f.runtime, key, "/v1/chat/completions", `{"model":"gpt-4o","stream":true}`)
		if panicked != nil {
			t.Fatalf("unexpected panic: %v", panicked)
		}
		if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
			t.Fatalf("expected empty 200 SSE passthrough, got status=%d body=%q", rec.Code, rec.Body.String())
		}
		obs := f.nextObservation(t)
		if obs.Attempts[0].State != "ended" || obs.Delivery.State != "committed" {
			t.Fatalf("unexpected observation for empty 200: %+v", obs)
		}
	})

	t.Run("gzip 200 SSE body preserves exact compressed bytes with first-byte timeout", func(t *testing.T) {
		mode.Store("gzip_200")
		f := newTimeoutFixture(t, first.URL, "", 0, 0)
		key := f.createKeyWithRouting(t, database.Routing{
			StreamFirstByteTimeoutSec: 1,
		}, nil)

		rec, panicked := callGateway(t, f.runtime, key, "/v1/chat/completions", `{"model":"gpt-4o","stream":true}`)
		if panicked != nil {
			t.Fatalf("unexpected panic: %v", panicked)
		}
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "gzip" {
			t.Fatalf("expected gzip 200 passthrough, got status=%d encoding=%q", rec.Code, rec.Header().Get("Content-Encoding"))
		}
		gz, err := gzip.NewReader(bytes.NewReader(rec.Body.Bytes()))
		if err != nil {
			t.Fatalf("gzip decode failed: %v", err)
		}
		plain, err := io.ReadAll(gz)
		_ = gz.Close()
		if err != nil || !strings.Contains(string(plain), "gz-model") {
			t.Fatalf("unexpected gunzipped body: %q err=%v", string(plain), err)
		}
		_ = f.nextObservation(t)
	})
}

type slowClientWriter struct {
	mu    sync.Mutex
	hdr   http.Header
	buf   bytes.Buffer
	code  int
	delay time.Duration
}

func (w *slowClientWriter) Header() http.Header { return w.hdr }
func (w *slowClientWriter) WriteHeader(code int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.code == 0 {
		w.code = code
	}
}
func (w *slowClientWriter) Write(p []byte) (int, error) {
	time.Sleep(w.delay)
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.code == 0 {
		w.code = http.StatusOK
	}
	return w.buf.Write(p)
}
func (w *slowClientWriter) Flush() {}

func TestStreamIdleTimeoutBehavior(t *testing.T) {
	t.Run("fires despite outbound keep-alive, activates cooldown, releases concurrency, does not retry", func(t *testing.T) {
		overrideTimeouts(t, 0, 75*time.Millisecond, 0)
		prevKeep := sseKeepAliveInterval
		sseKeepAliveInterval = func(r database.Routing) time.Duration {
			if r.SSEKeepAliveIntervalSec <= 0 {
				return 0
			}
			return 20 * time.Millisecond
		}
		t.Cleanup(func() { sseKeepAliveInterval = prevKeep })

		var firstCalls, secondCalls atomic.Int32
		first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			firstCalls.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "data: {\"chunk\":1}\n\n")
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			select {
			case <-req.Context().Done():
			case <-time.After(500 * time.Millisecond):
			}
		}))
		t.Cleanup(first.Close)

		second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			secondCalls.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(second.Close)

		f := newTimeoutFixture(t, first.URL, second.URL, 30_000, 1)
		key := f.createKeyWithRouting(t, database.Routing{
			AllowRetries:                     true,
			MaxAttempts:                      2,
			FailoverTransportErrors:          []string{"timeout"},
			FailoverDuplicateTransportErrors: []string{"timeout"},
			SSEKeepAliveIntervalSec:          15,
			StreamIdleTimeoutSec:             1,
		}, nil)

		rec, panicked := callGateway(t, f.runtime, key, "/v1/chat/completions", `{"model":"gpt-4o","stream":true}`)
		if panicked != http.ErrAbortHandler {
			t.Fatalf("expected http.ErrAbortHandler on mid-stream idle timeout, got %v", panicked)
		}
		if firstCalls.Load() != 1 || secondCalls.Load() != 0 {
			t.Fatalf("committed stream must not retry: first=%d second=%d", firstCalls.Load(), secondCalls.Load())
		}
		if !strings.Contains(rec.Body.String(), ": keep-alive\n\n") {
			t.Fatalf("expected outbound keep-alive frames before idle timeout, got %q", rec.Body.String())
		}
		obs := f.nextObservation(t)
		if len(obs.Attempts) != 1 || obs.Attempts[0].State != "incomplete" || obs.Attempts[0].TransportError != "timeout" || obs.Delivery.State != "partial" {
			t.Fatalf("unexpected observation: %+v", obs)
		}
		health := f.runtime.Health(time.Time{}, f.firstID)
		if len(health.Cooldowns) != 1 || health.Cooldowns[0].Trigger != "transport_failure" {
			t.Fatalf("expected cooldown on stream idle timeout, got %+v", health.Cooldowns)
		}
		if health.Upstreams[0].InFlight != 0 {
			t.Fatalf("expected concurrency released, got in_flight=%d", health.Upstreams[0].InFlight)
		}
	})

	t.Run("slow client write backpressure does not trigger upstream idle timeout", func(t *testing.T) {
		overrideTimeouts(t, 0, 50*time.Millisecond, 0)

		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "data: {\"chunk\":1}\n\n")
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			_, _ = io.WriteString(w, "data: {\"chunk\":2}\n\ndata: [DONE]\n\n")
		}))
		t.Cleanup(upstream.Close)

		f := newTimeoutFixture(t, upstream.URL, "", 30_000, 0)
		key := f.createKeyWithRouting(t, database.Routing{
			StreamIdleTimeoutSec: 1,
		}, nil)

		slowWriter := &slowClientWriter{hdr: make(http.Header), delay: 90 * time.Millisecond}
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o","stream":true}`))
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		f.runtime.ServeHTTP(slowWriter, req)

		if slowWriter.code != http.StatusOK || !strings.Contains(slowWriter.buf.String(), "[DONE]") {
			t.Fatalf("expected full delivery despite slow client write, got code=%d body=%q", slowWriter.code, slowWriter.buf.String())
		}
		obs := f.nextObservation(t)
		if obs.Attempts[0].State != "ended" || obs.Attempts[0].TransportError != "" || obs.Delivery.State != "committed" {
			t.Fatalf("unexpected observation: %+v", obs)
		}
		if len(f.runtime.Health(time.Time{}, 0).Cooldowns) != 0 {
			t.Fatal("slow client write must not trigger upstream cooldown")
		}
	})

	t.Run("normal long stream exceeding single idle window succeeds when chunks arrive regularly", func(t *testing.T) {
		overrideTimeouts(t, 0, 80*time.Millisecond, 0)

		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			flusher, _ := w.(http.Flusher)
			for i := 1; i <= 4; i++ {
				time.Sleep(30 * time.Millisecond)
				_, _ = io.WriteString(w, "data: {\"chunk\":1}\n\n")
				if flusher != nil {
					flusher.Flush()
				}
			}
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		}))
		t.Cleanup(upstream.Close)

		f := newTimeoutFixture(t, upstream.URL, "", 30_000, 0)
		key := f.createKeyWithRouting(t, database.Routing{
			StreamIdleTimeoutSec: 1,
		}, nil)

		rec, panicked := callGateway(t, f.runtime, key, "/v1/chat/completions", `{"model":"gpt-4o","stream":true}`)
		if panicked != nil {
			t.Fatalf("unexpected panic: %v", panicked)
		}
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "[DONE]") {
			t.Fatalf("expected full long stream, got status=%d body=%q", rec.Code, rec.Body.String())
		}
		obs := f.nextObservation(t)
		if obs.Attempts[0].State != "ended" || obs.Delivery.State != "committed" {
			t.Fatalf("unexpected observation: %+v", obs)
		}
	})
}

func TestNonStreamTimeoutBehavior(t *testing.T) {
	t.Run("before headers fails over when permitted and returns 504 otherwise", func(t *testing.T) {
		overrideTimeouts(t, 0, 0, 60*time.Millisecond)

		first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			select {
			case <-req.Context().Done():
			case <-time.After(500 * time.Millisecond):
			}
		}))
		t.Cleanup(first.Close)

		second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"id":"ok-backup","choices":[]}`)
		}))
		t.Cleanup(second.Close)

		f := newTimeoutFixture(t, first.URL, second.URL, 30_000, 0)
		keyNoRetry := f.createKeyWithRouting(t, database.Routing{NonStreamTimeoutSec: 1}, nil)
		rec, panicked := callGateway(t, f.runtime, keyNoRetry, "/v1/chat/completions", `{"model":"gpt-4o"}`)
		if panicked != nil || rec.Code != http.StatusGatewayTimeout || !strings.Contains(rec.Body.String(), `"upstream_timeout"`) {
			t.Fatalf("expected 504 upstream_timeout, got panic=%v status=%d body=%s", panicked, rec.Code, rec.Body.String())
		}
		_ = f.nextObservation(t)
		f.runtime.ClearCooldowns(CooldownClearSelector{UpstreamID: f.firstID})

		keyFailover := f.createKeyWithRouting(t, database.Routing{
			AllowRetries:                     true,
			MaxAttempts:                      2,
			FailoverTransportErrors:          []string{"timeout"},
			FailoverDuplicateTransportErrors: []string{"timeout"},
			NonStreamTimeoutSec:              1,
		}, nil)
		rec, panicked = callGateway(t, f.runtime, keyFailover, "/v1/chat/completions", `{"model":"gpt-4o"}`)
		if panicked != nil || rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok-backup"`) {
			t.Fatalf("expected failover success, got panic=%v status=%d body=%s", panicked, rec.Code, rec.Body.String())
		}
		obs := f.nextObservation(t)
		if len(obs.Attempts) != 2 || obs.Attempts[0].TransportError != "timeout" || obs.Delivery.Attempt != 2 {
			t.Fatalf("unexpected observation: %+v", obs)
		}
	})

	t.Run("mid-body non-stream timeout aborts delivery, activates cooldown, does not retry", func(t *testing.T) {
		overrideTimeouts(t, 0, 0, 70*time.Millisecond)

		var secondCalls atomic.Int32
		first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"partial":`)
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			select {
			case <-req.Context().Done():
			case <-time.After(500 * time.Millisecond):
			}
		}))
		t.Cleanup(first.Close)

		second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			secondCalls.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(second.Close)

		f := newTimeoutFixture(t, first.URL, second.URL, 30_000, 1)
		key := f.createKeyWithRouting(t, database.Routing{
			AllowRetries:                     true,
			MaxAttempts:                      2,
			FailoverTransportErrors:          []string{"timeout"},
			FailoverDuplicateTransportErrors: []string{"timeout"},
			NonStreamTimeoutSec:              1,
		}, nil)

		_, panicked := callGateway(t, f.runtime, key, "/v1/messages/count_tokens", `{"model":"claude-sonnet"}`)
		if panicked != http.ErrAbortHandler {
			t.Fatalf("expected http.ErrAbortHandler on committed non-stream body timeout, got %v", panicked)
		}
		if secondCalls.Load() != 0 {
			t.Fatalf("committed non-stream response must not retry, got secondCalls=%d", secondCalls.Load())
		}
		obs := f.nextObservation(t)
		if len(obs.Attempts) != 1 || obs.Attempts[0].State != "incomplete" || obs.Attempts[0].TransportError != "timeout" || obs.Delivery.State != "partial" {
			t.Fatalf("unexpected observation: %+v", obs)
		}
		health := f.runtime.Health(time.Time{}, f.firstID)
		if len(health.Cooldowns) != 1 || health.Upstreams[0].InFlight != 0 {
			t.Fatalf("expected cooldown and released concurrency, got cooldowns=%+v upstreams=%+v", health.Cooldowns, health.Upstreams)
		}
	})

	t.Run("stream and non-stream timeouts remain isolated by request mode", func(t *testing.T) {
		overrideTimeouts(t, 40*time.Millisecond, 40*time.Millisecond, 40*time.Millisecond)

		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			time.Sleep(85 * time.Millisecond)
			if strings.Contains(req.URL.Path, "chat") {
				var body map[string]any
				_ = json.NewDecoder(req.Body).Decode(&body)
				if body["stream"] == true {
					w.Header().Set("Content-Type", "text/event-stream")
					w.WriteHeader(http.StatusOK)
					_, _ = io.WriteString(w, "data: {\"ok\":true}\n\ndata: [DONE]\n\n")
					return
				}
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"ok":true}`)
		}))
		t.Cleanup(upstream.Close)

		f := newTimeoutFixture(t, upstream.URL, "", 0, 0)
		// Only stream timeout configured -> non-stream request must NOT time out.
		keyStreamOnly := f.createKeyWithRouting(t, database.Routing{StreamFirstByteTimeoutSec: 1}, nil)
		rec, _ := callGateway(t, f.runtime, keyStreamOnly, "/v1/chat/completions", `{"model":"gpt-4o","stream":false}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("stream timeout must not affect non-stream request, got %d %s", rec.Code, rec.Body.String())
		}
		_ = f.nextObservation(t)

		// Only non-stream timeout configured -> streaming request must NOT time out.
		keyNonStreamOnly := f.createKeyWithRouting(t, database.Routing{NonStreamTimeoutSec: 1}, nil)
		rec, _ = callGateway(t, f.runtime, keyNonStreamOnly, "/v1/chat/completions", `{"model":"gpt-4o","stream":true}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("non-stream timeout must not affect streaming request, got %d %s", rec.Code, rec.Body.String())
		}
		_ = f.nextObservation(t)
	})
}

func TestTimeoutClientCancelPrecedenceAndPolicyAttemptResult(t *testing.T) {
	t.Run("client cancel is never masked as timeout or cooled down", func(t *testing.T) {
		overrideTimeouts(t, 0, 0, 300*time.Millisecond)

		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			select {
			case <-req.Context().Done():
			case <-time.After(time.Second):
			}
		}))
		t.Cleanup(upstream.Close)

		f := newTimeoutFixture(t, upstream.URL, "", 30_000, 0)
		key := f.createKeyWithRouting(t, database.Routing{
			AllowRetries:                     true,
			MaxAttempts:                      3,
			FailoverTransportErrors:          []string{"timeout"},
			FailoverDuplicateTransportErrors: []string{"timeout"},
			NonStreamTimeoutSec:              1,
		}, nil)

		clientCtx, cancel := context.WithTimeout(t.Context(), 40*time.Millisecond)
		defer cancel()
		_, panicked := callGatewayWithContext(t, clientCtx, f.runtime, key, "/v1/chat/completions", `{"model":"gpt-4o"}`)
		if panicked != nil {
			t.Fatalf("unexpected panic: %v", panicked)
		}
		obs := f.nextObservation(t)
		if len(obs.Attempts) != 1 || !obs.Attempts[0].Canceled {
			t.Fatalf("expected single canceled attempt, got %+v", obs.Attempts)
		}
		if len(f.runtime.Health(time.Time{}, 0).Cooldowns) != 0 {
			t.Fatalf("client cancel must not trigger cooldown: %+v", f.runtime.Health(time.Time{}, 0).Cooldowns)
		}
	})

	t.Run("Starlark attempt_result receives timeout fact with live parent context and drives reselect", func(t *testing.T) {
		overrideTimeouts(t, 60*time.Millisecond, 0, 0)

		first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			select {
			case <-req.Context().Done():
			case <-time.After(500 * time.Millisecond):
			}
		}))
		t.Cleanup(first.Close)

		second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "data: {\"via\":\"policy-reselect\"}\n\ndata: [DONE]\n\n")
		}))
		t.Cleanup(second.Close)

		f := newTimeoutFixture(t, first.URL, second.URL, 0, 0)
		policyID, err := f.store.CreatePolicy(t.Context(), database.PolicyInput{
			Source: `
def attempt_result(ctx):
    if ctx.facts.get("attempt_state") == "transport_failure" and ctx.facts.get("transport_error") == "timeout":
        return {"continue": {"action": "reselect"}}
    return {}
`,
		})
		if err != nil {
			t.Fatal(err)
		}
		idStr := formatInt64(policyID)
		key := f.createKeyWithRouting(t, database.Routing{
			AllowRetries:              true,
			AllowPossibleDuplicate:    true,
			MaxAttempts:               2,
			StreamFirstByteTimeoutSec: 1,
		}, &idStr)

		rec, panicked := callGateway(t, f.runtime, key, "/v1/chat/completions", `{"model":"gpt-4o","stream":true}`)
		if panicked != nil {
			t.Fatalf("unexpected panic: %v", panicked)
		}
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"policy-reselect"`) {
			t.Fatalf("expected Starlark policy reselect on timeout, got status=%d body=%s", rec.Code, rec.Body.String())
		}
		obs := f.nextObservation(t)
		if len(obs.Attempts) != 2 || obs.Attempts[0].TransportError != "timeout" || obs.Delivery.Attempt != 2 {
			t.Fatalf("unexpected observation: %+v", obs)
		}
	})
}

func formatInt64(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}
