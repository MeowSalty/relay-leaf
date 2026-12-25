package gateway

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/policy"
)

const streamRetryCreated = "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"discarded\",\"status\":\"in_progress\",\"output\":[]}}\n\n"
const streamRetryFailed = "event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"id\":\"discarded\",\"status\":\"failed\",\"output\":[],\"error\":{\"code\":\"rate_limit_exceeded\",\"message\":\"try later\"}}}\n\n"
const streamRetryOutput = "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"hello\"}\n\n"
const streamRetryCompleted = "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"delivered\",\"status\":\"completed\",\"output\":[]}}\n\n"

func TestStreamRetryFrameBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, frame, code string
		metadata          bool
	}{
		{name: "metadata", frame: streamRetryCreated, metadata: true},
		{name: "comment", frame: ": keep-alive\r\n\r\n", metadata: true},
		{name: "standard failure", frame: streamRetryFailed, code: "rate_limit_exceeded"},
		{name: "unnamed error", frame: "data: {\"type\":\"error\",\"code\":\"server_error\"}\n\n", code: "server_error"},
		{name: "multiline CRLF", frame: "event: error\r\ndata: {\"type\":\"error\",\r\ndata: \"code\":\"server_error\"}\r\n\r\n", code: "server_error"},
		{name: "output", frame: streamRetryOutput},
		{name: "nonempty metadata output", frame: strings.Replace(streamRetryCreated, `"output":[]`, `"output":[{"content":[{"text":"hello"}]}]`, 1)},
		{name: "nonempty failed output", frame: strings.Replace(streamRetryFailed, `"output":[]`, `"output":[{"text":"hello"}]`, 1)},
		{name: "incomplete", frame: strings.ReplaceAll(streamRetryFailed, "response.failed", "response.incomplete")},
		{name: "mismatched event name", frame: strings.Replace(streamRetryFailed, "event: response.failed", "event: response.completed", 1)},
		{name: "duplicate type", frame: strings.Replace(streamRetryFailed, `"type":"response.failed"`, `"type":"response.completed","type":"response.failed"`, 1)},
		{name: "duplicate response", frame: strings.Replace(streamRetryFailed, `"response":`, `"response":{},"response":`, 1)},
		{name: "duplicate error", frame: strings.Replace(streamRetryFailed, `"error":`, `"error":null,"error":`, 1)},
		{name: "duplicate code", frame: strings.Replace(streamRetryFailed, `"code":"rate_limit_exceeded"`, `"code":"invalid_prompt","code":"rate_limit_exceeded"`, 1)},
		{name: "wrong status", frame: strings.Replace(streamRetryFailed, `"status":"failed"`, `"status":"completed"`, 1)},
		{name: "message alone", frame: "event: error\ndata: {\"type\":\"error\",\"message\":\"server_error rate_limit_exceeded\"}\n\n"},
		{name: "nested nonstandard error", frame: "event: error\ndata: {\"type\":\"error\",\"error\":{\"code\":\"server_error\"}}\n\n"},
		{name: "malformed JSON", frame: "event: error\ndata: {\"type\":\"error\",\"code\":\"server_error\"\n\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, metadata := streamRetryFrame([]byte(tc.frame))
			if code != tc.code || metadata != tc.metadata {
				t.Fatalf("code=%q metadata=%v, want %q %v", code, metadata, tc.code, tc.metadata)
			}
		})
	}
}

func TestStreamRetryWindowReplay(t *testing.T) {
	for _, tc := range []struct {
		name, raw, code string
	}{
		{name: "complete error", raw: streamRetryCreated + streamRetryFailed + streamRetryCompleted, code: "rate_limit_exceeded"},
		{name: "output then error", raw: streamRetryCreated + streamRetryOutput + streamRetryFailed},
		{name: "unknown event then error", raw: "event: provider.extra\ndata: {}\n\n" + streamRetryFailed},
		{name: "unterminated error", raw: strings.TrimSuffix(streamRetryFailed, "\n\n")},
		{name: "partial oversized frame", raw: ": " + strings.Repeat("x", maxStreamRetryBytes) + "\n\n" + streamRetryFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := &http.Response{Body: io.NopCloser(strings.NewReader(tc.raw))}
			window := &streamRetryWindow{codes: []string{"rate_limit_exceeded"}, open: true}
			if err := peekStreamRetry(response, window, time.Second); err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			actual, err := io.ReadAll(response.Body)
			if err != nil || string(actual) != tc.raw || window.code != tc.code {
				t.Fatalf("replay length=%d want=%d code=%q want=%q err=%v", len(actual), len(tc.raw), window.code, tc.code, err)
			}
		})
	}
	for _, initial := range []string{"", streamRetryCreated + "data: {"} {
		t.Run("timeout_after_"+initial, func(t *testing.T) {
			input, producer := io.Pipe()
			defer input.Close()
			defer producer.Close()
			done := make(chan struct{})
			go func() {
				defer close(done)
				_, _ = io.WriteString(producer, initial)
			}()
			response := &http.Response{Body: input}
			window := &streamRetryWindow{codes: []string{"rate_limit_exceeded"}, open: true}
			if err := peekStreamRetry(response, window, 10*time.Millisecond); err != nil || window.code != "" {
				t.Fatalf("timeout err=%v code=%q", err, window.code)
			}
			<-done
			go func() {
				_, _ = io.WriteString(producer, streamRetryFailed)
				_ = producer.Close()
			}()
			actual, err := io.ReadAll(response.Body)
			if err != nil || string(actual) != initial+streamRetryFailed {
				t.Fatalf("timed read lost or repeated bytes: %q %v", actual, err)
			}
			if err := response.Body.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func streamRetryRouting() database.Routing {
	return database.Routing{AllowRetries: true, MaxAttempts: 3, FailoverStreamErrors: []string{"rate_limit_exceeded"},
		RetryMode: database.RetryModeSameTargetOnly, SameTargetRetryDelayMs: 1}
}

func TestBuiltInStreamRetry(t *testing.T) {
	for _, tc := range []struct {
		name, raw, encoding string
		code, terminal      string
		routing             database.Routing
		calls               int32
		native              database.NativeInterface
		alwaysFail          bool
	}{
		{name: "disabled by default", raw: streamRetryCreated + streamRetryFailed, routing: database.Routing{}, calls: 1},
		{name: "HTTP status trigger alone", raw: streamRetryFailed, routing: database.Routing{AllowRetries: true, FailoverStatuses: []int{429}}, calls: 1},
		{name: "same target with explicit code permission", raw: streamRetryCreated + streamRetryFailed, routing: streamRetryRouting(), calls: 2},
		{name: "server error", raw: strings.ReplaceAll(streamRetryFailed, "rate_limit_exceeded", "server_error"), code: "server_error", routing: database.Routing{AllowRetries: true, FailoverStreamErrors: []string{"server_error"}, RetryMode: database.RetryModeSameTargetOnly, SameTargetRetryDelayMs: 1}, calls: 2},
		{name: "standard error event", raw: "event: error\ndata: {\"type\":\"error\",\"code\":\"rate_limit_exceeded\",\"message\":\"try later\"}\n\n", terminal: "error", routing: streamRetryRouting(), calls: 2},
		{name: "repeated errors stop at total limit", raw: streamRetryCreated + streamRetryFailed, routing: streamRetryRouting(), calls: 3, alwaysFail: true},
		{name: "configured but retries disabled", raw: streamRetryFailed, routing: database.Routing{FailoverStreamErrors: []string{"rate_limit_exceeded"}, RetryMode: database.RetryModeSameTargetOnly, SameTargetRetryDelayMs: 1}, calls: 1},
		{name: "stream only rule", raw: streamRetryFailed, routing: database.Routing{AllowRetries: true, RetryRules: []database.RetryRule{{StreamErrors: []string{"rate_limit_exceeded"}, Mode: database.RetryModeSameTargetOnly, SameTargetRetryDelayMs: intPtr(1)}}}, calls: 2},
		{name: "unconfigured code", raw: strings.ReplaceAll(streamRetryFailed, "rate_limit_exceeded", "server_error"), routing: streamRetryRouting(), calls: 1},
		{name: "output then error", raw: streamRetryCreated + streamRetryOutput + streamRetryFailed, routing: streamRetryRouting(), calls: 1},
		{name: "unknown event", raw: "event: custom\ndata: {}\n\n" + streamRetryFailed, routing: streamRetryRouting(), calls: 1},
		{name: "incomplete is not transient", raw: strings.ReplaceAll(streamRetryFailed, "response.failed", "response.incomplete"), routing: streamRetryRouting(), calls: 1},
		{name: "quota is not a retry trigger", raw: strings.ReplaceAll(streamRetryFailed, "rate_limit_exceeded", "insufficient_quota"), routing: streamRetryRouting(), calls: 1},
		{name: "duplicate code", raw: strings.Replace(streamRetryFailed, `"code":"rate_limit_exceeded"`, `"code":"invalid_prompt","code":"rate_limit_exceeded"`, 1), routing: streamRetryRouting(), calls: 1},
		{name: "first consumes whole budget", raw: streamRetryFailed, routing: database.Routing{AllowRetries: true, MaxAttempts: 1, FailoverStreamErrors: []string{"rate_limit_exceeded"}}, calls: 1},
		{name: "no alternate target", raw: streamRetryCreated + streamRetryFailed, routing: database.Routing{AllowRetries: true, FailoverStreamErrors: []string{"rate_limit_exceeded"}}, calls: 1},
		{name: "same target needs positive delay", raw: streamRetryFailed, routing: database.Routing{AllowRetries: true, FailoverStreamErrors: []string{"rate_limit_exceeded"}, RetryMode: database.RetryModeSameTargetOnly}, calls: 1},
		{name: "oversized prefix releases stream", raw: ": " + strings.Repeat("x", maxStreamRetryBytes) + "\n\n" + streamRetryFailed, routing: streamRetryRouting(), calls: 1},
		{name: "compressed stream", raw: streamRetryCreated + streamRetryFailed, encoding: "gzip", routing: streamRetryRouting(), calls: 1},
		{name: "other protocol", raw: streamRetryCreated + streamRetryFailed, routing: streamRetryRouting(), native: database.NativeAnthropic, calls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := tc.raw
			if tc.encoding == "gzip" {
				var compressed bytes.Buffer
				writer := gzip.NewWriter(&compressed)
				_, _ = io.WriteString(writer, raw)
				if err := writer.Close(); err != nil {
					t.Fatal(err)
				}
				raw = compressed.String()
			}
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				if calls.Add(1) == 1 || tc.alwaysFail {
					if tc.encoding != "" {
						w.Header().Set("Content-Encoding", tc.encoding)
					}
					_, _ = io.WriteString(w, raw)
					return
				}
				_, _ = io.WriteString(w, streamRetryCompleted)
			}))
			defer server.Close()
			native, endpoint, path := database.NativeOpenAI, database.OperationResponses, "/v1/responses"
			if tc.native != "" {
				native, endpoint, path = tc.native, database.OperationMessages, "/v1/messages"
			}
			runtime, _, _ := newTestGatewayRuntime(native, database.NativeEndpoint{Version: "v1", Operation: endpoint}, server.URL, path, tc.routing)
			defer runtime.transport.CloseIdleConnections()
			response := httptest.NewRecorder()
			runtime.ServeHTTP(response, newTestRequest(path, strings.NewReader(`{"model":"initial","stream":true}`)))
			want := raw
			if tc.calls == 2 {
				want = streamRetryCompleted
			}
			if response.Code != 200 || calls.Load() != tc.calls || response.Body.String() != want {
				t.Fatalf("status=%d calls=%d want=%d body bytes=%d want=%d", response.Code, calls.Load(), tc.calls, response.Body.Len(), len(want))
			}
			record := drainObservation(t, runtime)
			if len(record.Attempts) != int(tc.calls) || record.Attempts[0].Status != 200 || record.Delivery.Attempt != int(tc.calls) || record.Delivery.State != "committed" {
				t.Fatalf("wrong original HTTP/delivery facts: %+v", record)
			}
			if tc.calls > 1 {
				code, terminal := tc.code, tc.terminal
				if code == "" {
					code = "rate_limit_exceeded"
				}
				if terminal == "" {
					terminal = "failed"
				}
				if record.Attempts[0].Report.Terminal != terminal || record.Attempts[0].UpstreamErrorCode != code {
					t.Fatalf("original failed stream was not observed: %+v", record.Attempts[0])
				}
			}
		})
	}
}

func intPtr(value int) *int { return &value }

func TestStreamRetryDispatchAndGuardrails(t *testing.T) {
	failure := attemptFailure{status: 200, streamError: "rate_limit_exceeded"}
	for _, tc := range []struct {
		name, mode string
		attempts   int
		alternate  bool
		remaining  time.Duration
		suspended  bool
		delay      int
		action     policy.ContinueAction
	}{
		{name: "failover only", mode: database.RetryModeFailoverOnly, alternate: true, action: policy.Reselect},
		{name: "failover first", mode: database.RetryModeFailoverFirst, alternate: true, delay: 10, action: policy.Reselect},
		{name: "failover first falls back", mode: database.RetryModeFailoverFirst, delay: 10, action: policy.RetrySame},
		{name: "same target first", mode: database.RetryModeSameTargetFirst, alternate: true, delay: 10, action: policy.RetrySame},
		{name: "same target only", mode: database.RetryModeSameTargetOnly, alternate: true, delay: 10, action: policy.RetrySame},
		{name: "same target cap", mode: database.RetryModeSameTargetFirst, attempts: 2, alternate: true, delay: 10, action: policy.Reselect},
		{name: "cooling exceeds wait", mode: database.RetryModeSameTargetFirst, alternate: true, remaining: time.Second, delay: 10, action: policy.Reselect},
		{name: "suspended", mode: database.RetryModeSameTargetOnly, suspended: true, delay: 10},
		{name: "zero wait skips same", mode: database.RetryModeSameTargetFirst, alternate: true, action: policy.Reselect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			routing := database.Routing{AllowRetries: true, MaxAttempts: 3, SameTargetMaxAttempts: 2, SameTargetRetryDelayMs: tc.delay,
				RetryRules: []database.RetryRule{{StreamErrors: []string{"rate_limit_exceeded"}, Mode: tc.mode}}}
			next := acceptedContinuation(routing, policy.Result{}, failure, continuationContext{
				currentAttempts: func() int { return max(tc.attempts, 1) }, hasReselectCandidate: func() bool { return tc.alternate },
				currentBlock: func() (time.Duration, bool) { return tc.remaining, tc.suspended },
			})
			if tc.action == "" {
				if next != nil {
					t.Fatalf("unexpected continuation: %+v", next)
				}
			} else if next == nil || next.plan.Action != tc.action {
				t.Fatalf("continuation=%+v want=%s", next, tc.action)
			}
		})
	}
	// A matched rule owns the decision even if its mode cannot continue; the
	// later rule and default must not turn a denied same-target plan into failover.
	routing := database.Routing{AllowRetries: true, FailoverStreamErrors: []string{"rate_limit_exceeded"}, RetryRules: []database.RetryRule{
		{StreamErrors: []string{"rate_limit_exceeded"}, Mode: database.RetryModeSameTargetOnly},
		{StreamErrors: []string{"rate_limit_exceeded"}, Mode: database.RetryModeFailoverOnly},
	}}
	if next := acceptedContinuation(routing, policy.Result{}, failure, continuationContext{hasReselectCandidate: func() bool { return true }}); next != nil {
		t.Fatalf("first matching rule was bypassed: %+v", next)
	}
}

func TestStreamRetryPreservesPolicyDecisions(t *testing.T) {
	for _, tc := range []struct {
		name, source string
		calls        int32
		status       int
	}{
		{name: "header stop", source: `def response_headers(ctx):
    return {"continue":{"action":"stop"}}
`, calls: 1, status: 200},
		{name: "attempt result stop", source: `def attempt_result(ctx):
    return {"continue":{"action":"stop"}}
`, calls: 1, status: 200},
		{name: "frame stop", source: `def response_headers(ctx):
    return {"buffer":{"max_bytes":1024,"allow_passthrough":False}}
def response_frame(ctx):
    return {"continue":{"action":"stop"}}
`, calls: 1, status: 200},
		{name: "original failure survives frame edit", source: `def response_headers(ctx):
    return {"buffer":{"max_bytes":1024,"allow_passthrough":False}}
def response_frame(ctx):
    data, err = ctx.json()
    if err == None and data["type"] == "response.failed":
        return {"body":{"json":{"type":"error","code":"invalid_prompt"}}}
`, calls: 2, status: 200},
		{name: "denied explicit continuation does not fall back", source: `def response_headers(ctx):
    return {"buffer":{"max_bytes":1024,"allow_passthrough":False}}
def response_frame(ctx):
    return {"continue":{"action":"reselect"}}
`, calls: 1, status: 200},
		{name: "frame exception", source: `def response_headers(ctx):
    return {"buffer":{"max_bytes":1024,"allow_passthrough":False}}
def response_frame(ctx):
    fail("do not retry")
`, calls: 1, status: 502},
		{name: "frame conflict", source: `def response_headers(ctx):
    return {"buffer":{"max_bytes":1024,"allow_passthrough":False},"continue":{"action":"retry_same"}}
def response_frame(ctx):
    return {"continue":{"action":"stop"}}
`, calls: 1, status: 502},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				if calls.Add(1) == 1 {
					_, _ = io.WriteString(w, streamRetryFailed)
				} else {
					_, _ = io.WriteString(w, streamRetryCompleted)
				}
			}))
			defer server.Close()
			runtime, active, selected := newTestGatewayRuntime(database.NativeOpenAI, database.NativeEndpoint{Version: "v1", Operation: database.OperationResponses}, server.URL, "/v1/responses", streamRetryRouting())
			defer runtime.transport.CloseIdleConnections()
			selected.policies = []*policy.Program{compileTestPolicy(t, tc.source)}
			active.targets[0] = selected
			response := httptest.NewRecorder()
			runtime.ServeHTTP(response, newTestRequest("/v1/responses", strings.NewReader(`{"model":"initial","stream":true}`)))
			if response.Code != tc.status || calls.Load() != tc.calls {
				t.Fatalf("status=%d calls=%d body=%s", response.Code, calls.Load(), response.Body)
			}
		})
	}
}

func TestStreamRetryStrictReferenceAndFragmentedSSE(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "stream-retry.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Initialize(ctx, "fixture", []byte("fixture password")); err != nil {
		t.Fatal(err)
	}
	var primaryCalls, backupCalls atomic.Int32
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		primaryCalls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		raw := strings.ReplaceAll(streamRetryCreated+streamRetryFailed, "\n", "\r\n")
		for i := 0; i < len(raw); i += 3 {
			_, _ = io.WriteString(w, raw[i:min(i+3, len(raw))])
			_ = http.NewResponseController(w).Flush()
		}
	}))
	defer primary.Close()
	backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		call := backupCalls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		if call > 1 {
			_, _ = io.WriteString(w, streamRetryFailed)
			return
		}
		_, _ = io.WriteString(w, streamRetryCompleted)
	}))
	defer backup.Close()
	createTarget := func(url string) int64 {
		t.Helper()
		ids, _, err := store.CreateMinimalAccess(ctx, database.NewMinimalAccess{
			Upstream: database.UpstreamConfig{Connections: map[database.NativeInterface]database.UpstreamConnection{
				database.NativeOpenAI: {BaseURL: url, Endpoints: map[database.NativeEndpoint]string{{Version: "v1", Operation: database.OperationResponses}: "/v1/responses"}},
			}},
			Credential: database.NewMinimalAccessCredential{Material: "fixture-token", Authentication: map[database.NativeInterface]database.UpstreamAuth{database.NativeOpenAI: {Mode: database.UpstreamAuthBearer}},
				ModelAccess: map[database.NativeInterface]database.ModelAccess{database.NativeOpenAI: {}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return ids.UpstreamID
	}
	primaryID, backupID := createTarget(primary.URL), createTarget(backup.URL)
	profileID, err := store.CreateRequestProfile(ctx, database.NewRequestProfile{NativePassthroughMode: database.NativePassthroughAny,
		TargetSelection: &database.NewTargetSelection{Upstream: database.NewTargetRange{AllowMode: database.TargetAllowAll}, Credential: database.NewTargetRange{AllowMode: database.TargetAllowAll}},
		Routing:         database.Routing{AllowRetries: true, TrackResponses: true, FailoverStreamErrors: []string{"rate_limit_exceeded"}, Selection: "priority", UpstreamPriorities: map[int64]int{primaryID: 2, backupID: 1}},
	})
	if err != nil {
		t.Fatal(err)
	}
	keyID, material, err := store.CreateGatewayKey(ctx, database.NewGatewayKey{RequestProfileID: profileID})
	if err != nil {
		t.Fatal(err)
	}
	runtime := NewRuntime(store)
	defer runtime.transport.CloseIdleConnections()
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"wire","stream":true}`))
	request.Header.Set("Authorization", "Bearer "+material)
	response := httptest.NewRecorder()
	runtime.ServeHTTP(response, request)
	if response.Code != 200 || response.Body.String() != streamRetryCompleted || primaryCalls.Load() != 1 || backupCalls.Load() != 1 {
		t.Fatalf("status=%d primary=%d backup=%d body=%s", response.Code, primaryCalls.Load(), backupCalls.Load(), response.Body)
	}
	if bindings, err := store.ResponseBindings(ctx, keyID, "discarded", time.Now()); err != nil || len(bindings) != 0 {
		t.Fatalf("discarded response ID was bound: %+v %v", bindings, err)
	}
	if bindings, err := store.ResponseBindings(ctx, keyID, "delivered", time.Now()); err != nil || len(bindings) != 1 || bindings[0].UpstreamID != backupID {
		t.Fatalf("delivered response bindings=%+v err=%v", bindings, err)
	}
	record := drainObservation(t, runtime)
	if len(record.Attempts) != 2 || !slices.Equal([]int{record.Attempts[0].Status, record.Attempts[1].Status}, []int{200, 200}) || record.Attempts[0].Report.Terminal != "failed" {
		t.Fatalf("wrong HTTP/stream facts: %+v", record)
	}
	// A pre-existing reference pins the backup; a stream error must not regain
	// the primary candidate just because it has an independent retry rule.
	request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"wire","stream":true,"previous_response_id":"delivered"}`))
	request.Header.Set("Authorization", "Bearer "+material)
	response = httptest.NewRecorder()
	runtime.ServeHTTP(response, request)
	if primaryCalls.Load() != 1 || backupCalls.Load() != 2 || response.Code != 200 || response.Body.String() != streamRetryFailed {
		t.Fatalf("strict reference changed candidates: primary=%d backup=%d status=%d", primaryCalls.Load(), backupCalls.Load(), response.Code)
	}
}

func TestStreamRetryRejectedPlanPreservesTransformedFrames(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, streamRetryCreated+streamRetryFailed+streamRetryOutput)
	}))
	defer server.Close()
	routing := streamRetryRouting()
	routing.SameTargetRetryDelayMs = 30000
	runtime, active, selected := newTestGatewayRuntime(database.NativeOpenAI, database.NativeEndpoint{Version: "v1", Operation: database.OperationResponses}, server.URL, "/v1/responses", routing)
	defer runtime.transport.CloseIdleConnections()
	selected.policies = []*policy.Program{compileTestPolicy(t, `def response_headers(ctx):
    return {"buffer":{"max_bytes":1024,"allow_passthrough":False}}
def response_frame(ctx):
    data, err = ctx.json()
    if err != None:
        return {}
    if data.get("replayed"):
        fail("a transformed frame was evaluated twice")
    if data["type"] == "response.created":
        return {"body":{"drop":True}}
    if data["type"] == "response.failed":
        return {"body":{"json":{"type":"error","code":"rate_limit_exceeded","replayed":True}}}
    return {"body":{"json":{"type":"response.output_text.delta","delta":"tail rewritten"}}}
`)}
	active.targets[0] = selected
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	response := httptest.NewRecorder()
	runtime.ServeHTTP(response, newTestRequest("/v1/responses", strings.NewReader(`{"model":"initial","stream":true}`)).WithContext(ctx))
	if response.Code != 200 || calls.Load() != 1 || strings.Contains(response.Body.String(), "discarded") ||
		strings.Count(response.Body.String(), `"replayed":true`) != 1 || !strings.Contains(response.Body.String(), "tail rewritten") {
		t.Fatalf("rejected plan lost transformations or repeated callbacks: status=%d calls=%d body=%s", response.Code, calls.Load(), response.Body)
	}
	if record := drainObservation(t, runtime); record.Delivery.State != "committed" || len(record.Attempts) != 1 {
		t.Fatalf("rejected plan did not finish current delivery: %+v", record)
	}
}

func TestStreamRetryCancellation(t *testing.T) {
	var calls atomic.Int32
	ready := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, streamRetryCreated)
		_ = http.NewResponseController(w).Flush()
		close(ready)
		<-request.Context().Done()
	}))
	defer server.Close()
	runtime, _, _ := newTestGatewayRuntime(database.NativeOpenAI, database.NativeEndpoint{Version: "v1", Operation: database.OperationResponses}, server.URL, "/v1/responses", streamRetryRouting())
	defer runtime.transport.CloseIdleConnections()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		runtime.ServeHTTP(httptest.NewRecorder(), newTestRequest("/v1/responses", strings.NewReader(`{"model":"initial","stream":true}`)).WithContext(ctx))
	}()
	<-ready
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("cancellation did not release the retained stream")
	}
	if calls.Load() != 1 || drainObservation(t, runtime).Stage != "canceled" {
		t.Fatal("cancellation was retried or misclassified")
	}
	for resource, count := range runtime.occupied {
		if count != 0 {
			t.Fatalf("cancellation retained an attempt permit: %+v count=%d", resource, count)
		}
	}
}
