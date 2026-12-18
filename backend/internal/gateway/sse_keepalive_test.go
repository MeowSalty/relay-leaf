package gateway

import (
	"bytes"
	"compress/gzip"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"relay-leaf/backend/internal/database"
)

type syncResponseRecorder struct {
	mu       sync.Mutex
	header   http.Header
	body     bytes.Buffer
	flushes  int
	status   int
	writeErr error
}

func newSyncResponseRecorder() *syncResponseRecorder {
	return &syncResponseRecorder{header: make(http.Header)}
}

func (r *syncResponseRecorder) Header() http.Header { return r.header }

func (r *syncResponseRecorder) WriteHeader(status int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.status == 0 {
		r.status = status
	}
}

func (r *syncResponseRecorder) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.writeErr != nil {
		return 0, r.writeErr
	}
	return r.body.Write(p)
}

func (r *syncResponseRecorder) Flush() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.flushes++
}

func (r *syncResponseRecorder) BodyString() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.body.String()
}

func (r *syncResponseRecorder) Flushes() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.flushes
}

func TestSSEBoundaryTracker(t *testing.T) {
	var tracker sseBoundaryTracker
	if !tracker.safe() {
		t.Fatal("expected initial state before first byte to be safe")
	}

	tracker.advance([]byte("data: {\"partial\":"))
	if tracker.safe() {
		t.Fatal("expected mid-line chunk to be unsafe")
	}

	tracker.advance([]byte("1}\n"))
	if tracker.safe() {
		t.Fatal("expected single LF to be unsafe")
	}

	tracker.advance([]byte("\n"))
	if !tracker.safe() {
		t.Fatal("expected double LF across chunks to be safe")
	}

	// Split CRLFCRLF across chunks: ending on trailing CR must stay unsafe.
	tracker.advance([]byte("data: ok\r"))
	if tracker.safe() {
		t.Fatal("expected single CR to be unsafe")
	}
	tracker.advance([]byte("\n\r"))
	if tracker.safe() {
		t.Fatal("expected CRLF+CR with pending LF to be unsafe")
	}
	tracker.advance([]byte("\n"))
	if !tracker.safe() {
		t.Fatal("expected completed CRLFCRLF to be safe")
	}
}

func TestSSEKeepAliveWriterInjectsAtBoundaryAndSkipsMidFrame(t *testing.T) {
	rec := newSyncResponseRecorder()
	writer := startSSEKeepAliveWriter(rec, 25*time.Millisecond)
	defer writer.Close()

	// Idle before first upstream event should inject at least one keep-alive comment.
	time.Sleep(70 * time.Millisecond)
	beforeFirst := rec.BodyString()
	if !strings.Contains(beforeFirst, ": keep-alive\n\n") {
		t.Fatalf("expected keep-alive before first event, got %q", beforeFirst)
	}
	if rec.Flushes() == 0 {
		t.Fatal("expected keep-alive to flush response writer")
	}

	// Mid-frame stall must NOT inject keep-alive.
	if _, err := writer.Write([]byte("data: {\"text\":\"hel")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(70 * time.Millisecond)
	if _, err := writer.Write([]byte("lo\"}\n\n")); err != nil {
		t.Fatal(err)
	}

	got := rec.BodyString()
	if !strings.Contains(got, "data: {\"text\":\"hello\"}\n\n") {
		t.Fatalf("mid-frame keep-alive corrupted SSE event: %q", got)
	}

	// Idle after complete event should inject another keep-alive.
	countBefore := strings.Count(got, ": keep-alive\n\n")
	time.Sleep(70 * time.Millisecond)
	writer.Close()

	afterClose := rec.BodyString()
	if strings.Count(afterClose, ": keep-alive\n\n") <= countBefore {
		t.Fatalf("expected keep-alive after complete event, got %q", afterClose)
	}
	// Ensure no writes happen after Close().
	time.Sleep(50 * time.Millisecond)
	if rec.BodyString() != afterClose {
		t.Fatalf("unexpected write after Close(): %q vs %q", rec.BodyString(), afterClose)
	}
}

func TestNewSSEStreamWriterRespectsEncodingAndSetting(t *testing.T) {
	prev := sseKeepAliveInterval
	sseKeepAliveInterval = func(routing database.Routing) time.Duration {
		if routing.SSEKeepAliveIntervalSec <= 0 {
			return 0
		}
		return 20 * time.Millisecond
	}
	t.Cleanup(func() { sseKeepAliveInterval = prev })

	t.Run("disabled when zero", func(t *testing.T) {
		rec := httptest.NewRecorder()
		w, closeFn := newSSEStreamWriter(rec, http.Header{}, database.Routing{})
		defer closeFn()
		if _, ok := w.(*sseKeepAliveWriter); ok {
			t.Fatal("expected plain flushWriter when keep-alive is disabled")
		}
	})

	t.Run("disabled for gzip", func(t *testing.T) {
		rec := httptest.NewRecorder()
		headers := http.Header{"Content-Encoding": []string{"gzip"}}
		w, closeFn := newSSEStreamWriter(rec, headers, database.Routing{SSEKeepAliveIntervalSec: 15})
		defer closeFn()
		if _, ok := w.(*sseKeepAliveWriter); ok {
			t.Fatal("expected plain flushWriter for gzip-encoded SSE stream")
		}
	})

	t.Run("enabled for identity", func(t *testing.T) {
		rec := newSyncResponseRecorder()
		headers := http.Header{"Content-Encoding": []string{"identity"}}
		w, closeFn := newSSEStreamWriter(rec, headers, database.Routing{SSEKeepAliveIntervalSec: 15})
		defer closeFn()
		if _, ok := w.(*sseKeepAliveWriter); !ok {
			t.Fatal("expected sseKeepAliveWriter for identity-encoded SSE stream")
		}
	})
}

func TestFormatPrecommitSSEError(t *testing.T) {
	t.Run("gemini upstream json error", func(t *testing.T) {
		op := operation{native: database.NativeGemini, endpoint: database.NativeEndpoint{Version: "v1beta", Operation: database.OperationStreamGenerateContent}}
		got := string(formatPrecommitSSEError(op, 429, "upstream_error", "Too Many Requests", []byte(`{"error":{"code":429,"message":"quota exceeded","status":"RESOURCE_EXHAUSTED"}}`)))
		if !strings.HasPrefix(got, "data: {") || !strings.Contains(got, `"quota exceeded"`) || !strings.HasSuffix(got, "\n\n") {
			t.Fatalf("unexpected gemini SSE error frame: %q", got)
		}
	})

	t.Run("anthropic local error", func(t *testing.T) {
		op := operation{native: database.NativeAnthropic, endpoint: database.NativeEndpoint{Version: "v1", Operation: database.OperationMessages}}
		got := string(formatPrecommitSSEError(op, 502, "upstream_failure", "upstream transport failed", nil))
		if !strings.HasPrefix(got, "event: error\ndata: ") || !strings.Contains(got, `"type":"error"`) || !strings.Contains(got, `"upstream_failure"`) {
			t.Fatalf("unexpected anthropic SSE error frame: %q", got)
		}
	})

	t.Run("responses local error", func(t *testing.T) {
		op := operation{native: database.NativeOpenAI, endpoint: database.NativeEndpoint{Version: "v1", Operation: database.OperationResponses}}
		got := string(formatPrecommitSSEError(op, 503, "no_target", "no target", nil))
		if !strings.HasPrefix(got, "event: error\ndata: ") || !strings.Contains(got, `"type":"error"`) || !strings.Contains(got, `"code":"no_target"`) {
			t.Fatalf("unexpected responses SSE error frame: %q", got)
		}
	})

	t.Run("images and audio speech local error", func(t *testing.T) {
		for _, opType := range []database.NativeOperation{database.OperationImagesGenerations, database.OperationAudioSpeech} {
			op := operation{native: database.NativeOpenAI, endpoint: database.NativeEndpoint{Version: "v1", Operation: opType}}
			got := string(formatPrecommitSSEError(op, 503, "no_target", "no target", nil))
			if !strings.HasPrefix(got, "event: error\ndata: ") || !strings.Contains(got, `"type":"error"`) || !strings.Contains(got, `"code":"no_target"`) {
				t.Fatalf("unexpected %s SSE error frame: %q", opType, got)
			}
		}
	})

	t.Run("chat completions error without DONE", func(t *testing.T) {
		op := operation{native: database.NativeOpenAI, endpoint: database.NativeEndpoint{Version: "v1", Operation: database.OperationChatCompletions}}
		got := string(formatPrecommitSSEError(op, 500, "upstream_error", "Internal Server Error", nil))
		if !strings.HasPrefix(got, "data: ") || !strings.Contains(got, `"error"`) || strings.Contains(got, "[DONE]") {
			t.Fatalf("unexpected chat SSE error frame: %q", got)
		}
	})
}

func TestPrecommitSSEEndToEnd(t *testing.T) {
	prev := sseKeepAliveInterval
	sseKeepAliveInterval = func(routing database.Routing) time.Duration {
		if routing.SSEKeepAliveIntervalSec <= 0 {
			return 0
		}
		return 25 * time.Millisecond
	}
	t.Cleanup(func() { sseKeepAliveInterval = prev })

	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "precommit.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Initialize(ctx, "fixture", []byte("fixture password")); err != nil {
		t.Fatal(err)
	}

	var mode atomic.Value
	mode.Store("failover")
	var firstAcceptEncoding atomic.Value

	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		firstAcceptEncoding.Store(req.Header.Get("Accept-Encoding"))
		switch mode.Load().(string) {
		case "failover":
			time.Sleep(65 * time.Millisecond)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"code":503,"message":"overloaded","status":"UNAVAILABLE"}}`))
		case "fast_error":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"code":429,"message":"fast rate limit"}}`))
		case "slow_error":
			time.Sleep(65 * time.Millisecond)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"code":429,"message":"slow rate limit","status":"RESOURCE_EXHAUSTED"}}`))
		case "non_stream":
			time.Sleep(65 * time.Millisecond)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"id":"chatcmpl-1","choices":[]}`))
		}
	}))
	t.Cleanup(first.Close)

	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		time.Sleep(20 * time.Millisecond)
		// Deliberately return gzip-compressed SSE to test decompression fallback.
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Content-Encoding", "gzip")
		w.WriteHeader(http.StatusOK)
		gz := gzip.NewWriter(w)
		_, _ = gz.Write([]byte("data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"hello from backup\"}]}}]}\n\n"))
		_ = gz.Close()
	}))
	t.Cleanup(second.Close)

	createTarget := func(address string) int64 {
		t.Helper()
		ids, _, err := store.CreateMinimalAccess(ctx, database.NewMinimalAccess{
			Upstream: database.UpstreamConfig{Connections: map[database.NativeInterface]database.UpstreamConnection{
				database.NativeGemini: {
					BaseURL: address,
					Endpoints: map[database.NativeEndpoint]string{
						{Version: database.NativeVersionV1Beta, Operation: database.OperationStreamGenerateContent}: "/v1beta/models/{model}:streamGenerateContent",
					},
				},
				database.NativeOpenAI: {
					BaseURL: address,
					Endpoints: map[database.NativeEndpoint]string{
						{Version: database.NativeVersionV1, Operation: database.OperationChatCompletions}: "/v1/chat/completions",
					},
				},
			}},
			Credential: database.NewMinimalAccessCredential{
				Material: "fixture-token",
				Authentication: map[database.NativeInterface]database.UpstreamAuth{
					database.NativeGemini: {Mode: database.UpstreamAuthHeader, HeaderName: "x-goog-api-key"},
					database.NativeOpenAI: {Mode: database.UpstreamAuthBearer},
				},
				ModelAccess: map[database.NativeInterface]database.ModelAccess{
					database.NativeGemini: {Mode: database.ModelAccessDiscovery},
					database.NativeOpenAI: {Mode: database.ModelAccessDiscovery},
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		return ids.UpstreamID
	}

	firstID := createTarget(first.URL)
	secondID := createTarget(second.URL)

	profileID, err := store.CreateRequestProfile(ctx, database.NewRequestProfile{
		NativePassthroughMode: database.NativePassthroughAny,
		TargetSelection: &database.NewTargetSelection{
			Upstream:   database.NewTargetRange{AllowMode: database.TargetAllowAll},
			Credential: database.NewTargetRange{AllowMode: database.TargetAllowAll},
		},
		Routing: database.Routing{
			Selection:               "priority",
			UpstreamPriorities:      map[int64]int{firstID: 100, secondID: 50},
			AllowRetries:            true,
			MaxAttempts:             2,
			FailoverStatuses:        []int{503},
			SSEKeepAliveIntervalSec: 15,
			SSEKeepAlivePrecommit:   true,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, keyMaterial, err := store.CreateGatewayKey(ctx, database.NewGatewayKey{RequestProfileID: profileID})
	if err != nil {
		t.Fatal(err)
	}

	runtime := NewRuntime(store)
	runtime.transport.Proxy = nil
	t.Cleanup(runtime.transport.CloseIdleConnections)
	_ = runtime.Refresh(ctx)

	drainObservation := func() {
		select {
		case <-runtime.observations:
		default:
		}
	}

	t.Run("slow primary fails over to backup after precommit and decompresses gzip", func(t *testing.T) {
		mode.Store("failover")
		drainObservation()
		req := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-4-neon:streamGenerateContent?alt=sse", strings.NewReader(`{"contents":[]}`))
		req.Header.Set("x-goog-api-key", keyMaterial)
		req.Header.Set("Accept-Encoding", "gzip")
		rec := newSyncResponseRecorder()

		runtime.ServeHTTP(rec, req)

		if rec.status != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.status)
		}
		if gotEnc, _ := firstAcceptEncoding.Load().(string); gotEnc != "identity" {
			t.Fatalf("outbound Accept-Encoding = %q, want identity", gotEnc)
		}
		body := rec.BodyString()
		if !strings.Contains(body, ": keep-alive\n\n") {
			t.Fatalf("expected precommit keep-alive comment in body, got %q", body)
		}
		if !strings.Contains(body, "hello from backup") {
			t.Fatalf("expected backup SSE payload after failover, got %q", body)
		}
		obs := <-runtime.observations
		if len(obs.Attempts) != 2 || obs.Attempts[0].Status != 503 || obs.Attempts[1].Status != 200 {
			t.Fatalf("unexpected attempts: %+v", obs.Attempts)
		}
		if obs.Delivery == nil || obs.Delivery.Attempt != 2 || obs.Delivery.State != "committed" {
			t.Fatalf("unexpected delivery: %+v", obs.Delivery)
		}
	})

	t.Run("fast upstream error preserves real HTTP status before precommit", func(t *testing.T) {
		mode.Store("fast_error")
		drainObservation()
		req := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-4-neon:streamGenerateContent?alt=sse", strings.NewReader(`{"contents":[]}`))
		req.Header.Set("x-goog-api-key", keyMaterial)
		rec := newSyncResponseRecorder()

		runtime.ServeHTTP(rec, req)

		if rec.status != http.StatusTooManyRequests {
			t.Fatalf("status = %d, want 429", rec.status)
		}
		if !strings.Contains(rec.BodyString(), "fast rate limit") {
			t.Fatalf("unexpected body: %q", rec.BodyString())
		}
	})

	t.Run("slow non-retryable error after precommit emits protocol SSE error frame", func(t *testing.T) {
		mode.Store("slow_error")
		drainObservation()
		req := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-4-neon:streamGenerateContent?alt=sse", strings.NewReader(`{"contents":[]}`))
		req.Header.Set("x-goog-api-key", keyMaterial)
		rec := newSyncResponseRecorder()

		runtime.ServeHTTP(rec, req)

		if rec.status != http.StatusOK {
			t.Fatalf("status = %d, want 200 (precommitted)", rec.status)
		}
		body := rec.BodyString()
		if !strings.Contains(body, ": keep-alive\n\n") || !strings.Contains(body, `data: {"error":{"code":429,"message":"slow rate limit","status":"RESOURCE_EXHAUSTED"}}`) {
			t.Fatalf("unexpected precommit error body: %q", body)
		}
		obs := <-runtime.observations
		if obs.Delivery != nil && obs.Delivery.State == "committed" {
			t.Fatalf("expected failed precommit error not to be marked committed, got %+v", obs.Delivery)
		}
	})

	t.Run("non-streaming request never triggers precommit SSE", func(t *testing.T) {
		mode.Store("non_stream")
		drainObservation()
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o","stream":false,"messages":[]}`))
		req.Header.Set("Authorization", "Bearer "+keyMaterial)
		rec := newSyncResponseRecorder()

		runtime.ServeHTTP(rec, req)

		if rec.status != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.status)
		}
		body := rec.BodyString()
		if strings.Contains(body, ": keep-alive") || !strings.Contains(body, `"chatcmpl-1"`) {
			t.Fatalf("unexpected non-stream body: %q", body)
		}
	})
}

func TestPrecommitSSECustomDelay(t *testing.T) {
	prevInterval := sseKeepAliveInterval
	prevDelay := sseKeepAlivePrecommitDelay
	sseKeepAliveInterval = func(routing database.Routing) time.Duration {
		if routing.SSEKeepAliveIntervalSec <= 0 {
			return 0
		}
		return 35 * time.Millisecond
	}
	sseKeepAlivePrecommitDelay = func(routing database.Routing) time.Duration {
		if !routing.SSEKeepAlivePrecommitEnabled() {
			return 0
		}
		if routing.SSEKeepAlivePrecommitDelaySec > 0 {
			return 180 * time.Millisecond
		}
		return sseKeepAliveInterval(routing)
	}
	t.Cleanup(func() {
		sseKeepAliveInterval = prevInterval
		sseKeepAlivePrecommitDelay = prevDelay
	})

	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "precommit-delay.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Initialize(ctx, "fixture", []byte("fixture password")); err != nil {
		t.Fatal(err)
	}

	var mode atomic.Value
	mode.Store("medium_error")

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch mode.Load().(string) {
		case "medium_error":
			// Slower than interval (35ms), faster than precommit delay (180ms).
			time.Sleep(75 * time.Millisecond)
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-Upstream-Trace", "err-429")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"code":429,"message":"still before delay"}}`))
		case "medium_stream":
			// Headers arrive between interval (35ms) and precommit delay (180ms),
			// then stream stalls longer than interval so post-commit keepalive fires.
			time.Sleep(75 * time.Millisecond)
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("X-Upstream-Trace", "ok-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("data: {\"part\":1}\n\n"))
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			time.Sleep(90 * time.Millisecond)
			_, _ = w.Write([]byte("data: {\"part\":2}\n\n"))
		case "slow_stream":
			// Exceeds precommit delay (180ms) plus multiple interval ticks (35ms).
			time.Sleep(310 * time.Millisecond)
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("X-Upstream-Trace", "should-not-passthrough")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("data: {\"part\":\"late\"}\n\n"))
		}
	}))
	t.Cleanup(upstream.Close)

	ids, _, err := store.CreateMinimalAccess(ctx, database.NewMinimalAccess{
		Upstream: database.UpstreamConfig{Connections: map[database.NativeInterface]database.UpstreamConnection{
			database.NativeGemini: {
				BaseURL: upstream.URL,
				Endpoints: map[database.NativeEndpoint]string{
					{Version: database.NativeVersionV1Beta, Operation: database.OperationStreamGenerateContent}: "/v1beta/models/{model}:streamGenerateContent",
				},
			},
		}},
		Credential: database.NewMinimalAccessCredential{
			Material: "fixture-token",
			Authentication: map[database.NativeInterface]database.UpstreamAuth{
				database.NativeGemini: {Mode: database.UpstreamAuthHeader, HeaderName: "x-goog-api-key"},
			},
			ModelAccess: map[database.NativeInterface]database.ModelAccess{
				database.NativeGemini: {Mode: database.ModelAccessDiscovery},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	profileID, err := store.CreateRequestProfile(ctx, database.NewRequestProfile{
		NativePassthroughMode: database.NativePassthroughAny,
		TargetSelection: &database.NewTargetSelection{
			Upstream:   database.NewTargetRange{AllowMode: database.TargetAllowAll},
			Credential: database.NewTargetRange{AllowMode: database.TargetAllowAll},
		},
		Routing: database.Routing{
			Selection:                     "priority",
			UpstreamPriorities:            map[int64]int{ids.UpstreamID: 100},
			SSEKeepAliveIntervalSec:       15,
			SSEKeepAlivePrecommit:         true,
			SSEKeepAlivePrecommitDelaySec: 45,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, keyMaterial, err := store.CreateGatewayKey(ctx, database.NewGatewayKey{RequestProfileID: profileID})
	if err != nil {
		t.Fatal(err)
	}

	runtime := NewRuntime(store)
	runtime.transport.Proxy = nil
	t.Cleanup(runtime.transport.CloseIdleConnections)
	_ = runtime.Refresh(ctx)

	newReq := func() *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-4-neon:streamGenerateContent?alt=sse", strings.NewReader(`{"contents":[]}`))
		req.Header.Set("x-goog-api-key", keyMaterial)
		return req
	}

	t.Run("error between interval and precommit delay stays transparent", func(t *testing.T) {
		mode.Store("medium_error")
		rec := newSyncResponseRecorder()
		runtime.ServeHTTP(rec, newReq())

		if rec.status != http.StatusTooManyRequests {
			t.Fatalf("status = %d, want 429", rec.status)
		}
		if got := rec.Header().Get("X-Upstream-Trace"); got != "err-429" {
			t.Fatalf("X-Upstream-Trace = %q, want err-429", got)
		}
		if body := rec.BodyString(); strings.Contains(body, ": keep-alive") || !strings.Contains(body, "still before delay") {
			t.Fatalf("unexpected body: %q", body)
		}
	})

	t.Run("stream between interval and precommit delay keeps headers and uses interval keepalive", func(t *testing.T) {
		mode.Store("medium_stream")
		rec := newSyncResponseRecorder()
		runtime.ServeHTTP(rec, newReq())

		if rec.status != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.status)
		}
		if got := rec.Header().Get("X-Upstream-Trace"); got != "ok-stream" {
			t.Fatalf("X-Upstream-Trace = %q, want ok-stream (no premature precommit)", got)
		}
		body := rec.BodyString()
		if !strings.Contains(body, `data: {"part":1}`) || !strings.Contains(body, `: keep-alive`) || !strings.Contains(body, `data: {"part":2}`) {
			t.Fatalf("expected transparent stream with post-commit keep-alive, got %q", body)
		}
	})

	t.Run("wait beyond precommit delay triggers precommit then ticks at interval", func(t *testing.T) {
		mode.Store("slow_stream")
		rec := newSyncResponseRecorder()
		runtime.ServeHTTP(rec, newReq())

		if rec.status != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.status)
		}
		if got := rec.Header().Get("X-Upstream-Trace"); got != "" {
			t.Fatalf("expected precommit to drop upstream headers, got X-Upstream-Trace=%q", got)
		}
		body := rec.BodyString()
		if count := strings.Count(body, ": keep-alive\n\n"); count < 2 {
			t.Fatalf("expected >= 2 keep-alive frames after delay at shorter interval, got %d in %q", count, body)
		}
		if !strings.Contains(body, `data: {"part":"late"}`) {
			t.Fatalf("expected upstream SSE payload after precommit, got %q", body)
		}
	})
}
