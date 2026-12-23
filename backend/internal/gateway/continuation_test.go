package gateway

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/observation"
	"relay-leaf/backend/internal/policy"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestBuiltInFailoverUsesSendingFactsAndAttemptLimit(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "failover.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Initialize(ctx, "fixture", []byte("fixture password")); err != nil {
		t.Fatal(err)
	}
	var firstCalls, secondCalls, dials atomic.Int32
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		firstCalls.Add(1)
		if req.Header.Get("X-Test-Disconnect") != "" {
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			_ = conn.Close()
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(first.Close)
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		secondCalls.Add(1)
		_, _ = io.WriteString(w, "backup")
	}))
	t.Cleanup(second.Close)
	createTarget := func(address string) int64 {
		t.Helper()
		ids, _, err := store.CreateMinimalAccess(ctx, database.NewMinimalAccess{
			Upstream: database.UpstreamConfig{Connections: map[database.NativeInterface]database.UpstreamConnection{
				database.NativeAnthropic: {BaseURL: address, Endpoints: map[database.NativeEndpoint]string{{Version: "v1", Operation: database.OperationMessages}: "/messages"}},
			}},
			Credential: database.NewMinimalAccessCredential{Material: "fixture-token",
				Authentication: map[database.NativeInterface]database.UpstreamAuth{database.NativeAnthropic: {Mode: database.UpstreamAuthBearer}},
				ModelAccess:    map[database.NativeInterface]database.ModelAccess{database.NativeAnthropic: {}},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		return ids.UpstreamID
	}
	firstID, secondID := createTarget(first.URL), createTarget(second.URL)
	noDialID := createTarget("http://127.0.0.1:1")
	runtime := NewRuntime(store)
	runtime.transport.Proxy = nil
	runtime.transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if address == "127.0.0.1:1" {
			dials.Add(1)
			return nil, &net.OpError{Op: "dial", Net: network, Err: errors.New("fixture dial failure")}
		}
		return (&net.Dialer{}).DialContext(ctx, network, address)
	}
	t.Cleanup(runtime.transport.CloseIdleConnections)
	for _, scenario := range []struct {
		name                    string
		dialFailure, disconnect bool
		failoverStatuses        []int
		transportPermissions    []string
		maxAttempts, wantStatus int
		wantBackup              int32
	}{
		{name: "known unsent dial", dialFailure: true, failoverStatuses: []int{503}, maxAttempts: 2, wantStatus: 200, wantBackup: 1},
		{name: "transport unknown without permission", disconnect: true, failoverStatuses: []int{503}, maxAttempts: 2, wantStatus: 502},
		{name: "transport unknown with permission", disconnect: true, failoverStatuses: []int{503}, transportPermissions: []string{"response"}, maxAttempts: 2, wantStatus: 200, wantBackup: 1},
		{name: "different failover status", failoverStatuses: []int{429}, maxAttempts: 2, wantStatus: 503},
		{name: "status failover authorized by single list", failoverStatuses: []int{503}, maxAttempts: 2, wantStatus: 200, wantBackup: 1},
		{name: "first consumes whole budget", failoverStatuses: []int{503}, maxAttempts: 1, wantStatus: 503},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			firstCalls.Store(0)
			secondCalls.Store(0)
			dials.Store(0)
			primary := firstID
			if scenario.dialFailure {
				primary = noDialID
			}
			profileID, err := store.CreateRequestProfile(ctx, database.NewRequestProfile{
				NativePassthroughMode: database.NativePassthroughAny,
				TargetSelection: &database.NewTargetSelection{
					Upstream:   database.NewTargetRange{AllowMode: database.TargetAllowAll},
					Credential: database.NewTargetRange{AllowMode: database.TargetAllowAll},
				},
				Routing: database.Routing{
					MaxAttempts: scenario.maxAttempts, AllowRetries: true,
					Selection: "priority", UpstreamPriorities: map[int64]int{primary: 2, secondID: 1},
					FailoverStatuses:        scenario.failoverStatuses,
					FailoverTransportErrors: []string{"connect", "response"}, FailoverDuplicateTransportErrors: scenario.transportPermissions,
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			_, material, err := store.CreateGatewayKey(ctx, database.NewGatewayKey{RequestProfileID: profileID})
			if err != nil {
				t.Fatal(err)
			}
			if err := runtime.Refresh(ctx); err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"wire"}`))
			req.Header.Set("Authorization", "Bearer "+material)
			if scenario.disconnect {
				req.Header.Set("X-Test-Disconnect", "yes")
			}
			response := httptest.NewRecorder()
			runtime.ServeHTTP(response, req)
			if response.Code != scenario.wantStatus || secondCalls.Load() != scenario.wantBackup || firstCalls.Load()+dials.Load() != 1 {
				t.Fatalf("status=%d first calls=%d backup calls=%d failed dials=%d", response.Code, firstCalls.Load(), secondCalls.Load(), dials.Load())
			}
		})
	}
}

func TestExplicitContinuation(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "runtime.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Initialize(ctx, "fixture", []byte("fixture password")); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		n := calls.Add(1)
		body, _ := io.ReadAll(req.Body)
		if !strings.Contains(string(body), `"model":"wire"`) {
			t.Error("missing model")
		}
		if n%2 != 0 {
			w.WriteHeader(503)
			return
		}
		_, _ = io.WriteString(w, `{"model":"wire"}`)
	}))
	defer upstream.Close()
	policyID, err := store.CreatePolicy(ctx, database.PolicyInput{Source: `def response_headers(ctx):
    if ctx.facts["status"] == 503:
        return {"continue": {"action": "retry_same", "delay_ms": 100}}
`})
	if err != nil {
		t.Fatal(err)
	}
	policyName := strconv.FormatInt(policyID, 10)
	ids, material, err := store.CreateMinimalAccess(ctx, database.NewMinimalAccess{
		Upstream: database.UpstreamConfig{PolicyBindings: []database.PolicyBinding{{PolicyID: policyName, Enabled: true}}, RuntimeSettings: database.UpstreamRuntime{
			ConcurrencyLimit: 1, CooldownMilliseconds: 10, CooldownStatuses: []int{503},
		}, Connections: map[database.NativeInterface]database.UpstreamConnection{
			database.NativeAnthropic: {BaseURL: upstream.URL, Endpoints: map[database.NativeEndpoint]string{{Version: "v1", Operation: database.OperationMessages}: "/messages"}},
		}},
		Credential: database.NewMinimalAccessCredential{Material: "fixture token",
			Authentication: map[database.NativeInterface]database.UpstreamAuth{database.NativeAnthropic: {Mode: database.UpstreamAuthHeader, HeaderName: "X-Api-Key"}},
			ModelAccess:    map[database.NativeInterface]database.ModelAccess{database.NativeAnthropic: {}},
		}, NativePassthroughMode: database.NativePassthroughAny,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, marks, err := store.GetRequestProfileForEdit(ctx, ids.RequestProfileID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateRequestProfile(ctx, ids.RequestProfileID, database.RequestProfileEdit{Routing: &database.FieldEdit[database.Routing]{Baseline: marks.Routing,
		Value: database.Routing{AllowRetries: true, AllowPossibleDuplicate: true}}}); err != nil {
		t.Fatal(err)
	}
	runtime := NewRuntime(store)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"wire"}`))
	req.Header.Set("Authorization", "Bearer "+material)
	response := httptest.NewRecorder()
	runtime.ServeHTTP(response, req)
	if response.Code != 200 || calls.Load() != 2 {
		t.Fatalf("continuation returned %d (%s), calls = %d", response.Code, response.Body, calls.Load())
	}
}

func drainObservation(t *testing.T, runtime *Runtime) observation.Request {
	t.Helper()
	select {
	case rec := <-runtime.observations:
		return rec
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for observation record")
		return observation.Request{}
	}
}

func TestSameTargetRetrySingleTargetEnabledAndDisabled(t *testing.T) {
	// Covers enabled (3 attempts, 200) and disabled (1 attempt, 429) same-target retry.
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) <= 2 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer upstream.Close()
	ep := database.NativeEndpoint{Version: "v1", Operation: database.OperationMessages}

	t.Run("enabled retries same target with backoff", func(t *testing.T) {
		calls.Store(0)
		routing := database.Routing{
			AllowRetries:           true,
			MaxAttempts:            3,
			FailoverStatuses:       []int{429},
			RetryMode:              database.RetryModeFailoverFirst,
			SameTargetRetryDelayMs: 15,
		}
		runtime, _, _ := newTestGatewayRuntime(database.NativeAnthropic, ep, upstream.URL, "/messages", routing)
		resp := httptest.NewRecorder()
		runtime.ServeHTTP(resp, newTestRequest("/v1/messages", strings.NewReader(`{"model":"initial"}`)))
		if resp.Code != http.StatusOK || calls.Load() != 3 {
			t.Fatalf("status=%d body=%s calls=%d, want 200 and 3 calls", resp.Code, resp.Body, calls.Load())
		}
		rec := drainObservation(t, runtime)
		if len(rec.Attempts) != 3 {
			t.Fatalf("attempts=%d, want 3", len(rec.Attempts))
		}
		for i, att := range rec.Attempts {
			if att.UpstreamID != rec.Attempts[0].UpstreamID || att.CredentialID != rec.Attempts[0].CredentialID {
				t.Fatalf("attempt %d targeted different candidate: %+v", i, att)
			}
		}
	})

	t.Run("disabled does not retry same target", func(t *testing.T) {
		calls.Store(0)
		routing := database.Routing{
			AllowRetries:           true,
			MaxAttempts:            3,
			FailoverStatuses:       []int{429},
			RetryMode:              database.RetryModeFailoverOnly,
			SameTargetRetryDelayMs: 15,
		}
		runtime, _, _ := newTestGatewayRuntime(database.NativeAnthropic, ep, upstream.URL, "/messages", routing)
		resp := httptest.NewRecorder()
		runtime.ServeHTTP(resp, newTestRequest("/v1/messages", strings.NewReader(`{"model":"initial"}`)))
		if resp.Code != http.StatusTooManyRequests || calls.Load() != 1 {
			t.Fatalf("status=%d body=%s calls=%d, want 429 and 1 call", resp.Code, resp.Body, calls.Load())
		}
		rec := drainObservation(t, runtime)
		if len(rec.Attempts) != 1 {
			t.Fatalf("attempts=%d, want 1", len(rec.Attempts))
		}
	})
}

func TestSameTargetRetryOrderingFailoverFirstAndSameTargetFirst(t *testing.T) {
	// Covers failover_first (A -> B -> B, no jump back to A) and same_target_first (A -> A -> B).
	var mu sync.Mutex
	var order []string
	recordHit := func(name string) {
		mu.Lock()
		order = append(order, name)
		mu.Unlock()
	}

	var bStatus atomic.Int32
	serverA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		recordHit("A")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer serverA.Close()
	serverB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		recordHit("B")
		w.WriteHeader(int(bStatus.Load()))
	}))
	defer serverB.Close()

	ep := database.NativeEndpoint{Version: "v1", Operation: database.OperationMessages}
	setupTwoTargets := func(routing database.Routing) *Runtime {
		runtime, active, targetA := newTestGatewayRuntime(database.NativeAnthropic, ep, serverA.URL, "/messages", routing)
		targetB := targetA
		targetB.upstream.ID = targetA.upstream.ID + 1
		targetB.credential.ID = targetA.credential.ID + 1
		targetB.upstream.Connections = map[database.NativeInterface]database.UpstreamConnection{
			database.NativeAnthropic: {BaseURL: serverB.URL, Endpoints: map[database.NativeEndpoint]string{ep: "/messages"}},
		}
		runtime.permissions[database.Restriction{Kind: database.RestrictUpstream, ID: targetB.upstream.ID}] = permission{enabled: true}
		runtime.permissions[database.Restriction{Kind: database.RestrictCredential, ID: targetB.credential.ID}] = permission{enabled: true}
		active.targets = append(active.targets, targetB)
		active.routing.Selection = "priority"
		active.routing.UpstreamPriorities = map[int64]int{targetA.upstream.ID: 2, targetB.upstream.ID: 1}
		return runtime
	}

	t.Run("failover_first switches then retries current without jumping back", func(t *testing.T) {
		order = nil
		bStatus.Store(http.StatusTooManyRequests)
		runtime := setupTwoTargets(database.Routing{
			AllowRetries:           true,
			MaxAttempts:            4,
			FailoverStatuses:       []int{429},
			RetryMode:              database.RetryModeFailoverFirst,
			SameTargetMaxAttempts:  2,
			SameTargetRetryDelayMs: 10,
		})
		resp := httptest.NewRecorder()
		runtime.ServeHTTP(resp, newTestRequest("/v1/messages", strings.NewReader(`{"model":"initial"}`)))
		wantOrder := []string{"A", "B", "B"}
		if resp.Code != http.StatusTooManyRequests || !slices.Equal(order, wantOrder) {
			t.Fatalf("status=%d order=%v, want 429 and %v", resp.Code, order, wantOrder)
		}
	})

	t.Run("same_target_first retries current up to per-target cap then switches", func(t *testing.T) {
		order = nil
		bStatus.Store(http.StatusOK)
		runtime := setupTwoTargets(database.Routing{
			AllowRetries:           true,
			MaxAttempts:            4,
			FailoverStatuses:       []int{429},
			RetryMode:              database.RetryModeSameTargetFirst,
			SameTargetMaxAttempts:  2,
			SameTargetRetryDelayMs: 10,
		})
		resp := httptest.NewRecorder()
		runtime.ServeHTTP(resp, newTestRequest("/v1/messages", strings.NewReader(`{"model":"initial"}`)))
		wantOrder := []string{"A", "A", "B"}
		if resp.Code != http.StatusOK || !slices.Equal(order, wantOrder) {
			t.Fatalf("status=%d order=%v, want 200 and %v", resp.Code, order, wantOrder)
		}
	})
}

func TestCumulativeRetryWaitCapAndUpstreamDurationExclusion(t *testing.T) {
	// Covers 60s cumulative backoff cap (3x20s accepted, 4th 20s rejected) and exclusion of upstream latency from wait cap.
	ep := database.NativeEndpoint{Version: "v1", Operation: database.OperationMessages}

	t.Run("caps pure backoff at 60s", func(t *testing.T) {
		origWait := waitRetryDelay
		var waits []time.Duration
		waitRetryDelay = func(_ context.Context, ready time.Time) bool {
			waits = append(waits, time.Until(ready))
			return true
		}
		defer func() { waitRetryDelay = origWait }()

		var calls atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		defer upstream.Close()

		routing := database.Routing{
			AllowRetries:           true,
			MaxAttempts:            5,
			FailoverStatuses:       []int{429},
			RetryMode:              database.RetryModeFailoverFirst,
			SameTargetRetryDelayMs: 20000,
		}
		runtime, _, _ := newTestGatewayRuntime(database.NativeAnthropic, ep, upstream.URL, "/messages", routing)
		resp := httptest.NewRecorder()
		runtime.ServeHTTP(resp, newTestRequest("/v1/messages", strings.NewReader(`{"model":"initial"}`)))
		if resp.Code != http.StatusTooManyRequests || calls.Load() != 4 || len(waits) != 3 {
			t.Fatalf("status=%d calls=%d waits=%d, want 429, 4 calls, 3 waits", resp.Code, calls.Load(), len(waits))
		}
	})

	t.Run("upstream latency does not consume backoff budget", func(t *testing.T) {
		var calls atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if calls.Add(1) == 1 {
				// Simulate slow upstream response; must not count toward cumulative backoff budget.
				time.Sleep(40 * time.Millisecond)
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			w.WriteHeader(http.StatusOK)
		}))
		defer upstream.Close()

		routing := database.Routing{
			AllowRetries:           true,
			MaxAttempts:            3,
			FailoverStatuses:       []int{429},
			RetryMode:              database.RetryModeFailoverFirst,
			SameTargetRetryDelayMs: 10,
		}
		runtime, _, _ := newTestGatewayRuntime(database.NativeAnthropic, ep, upstream.URL, "/messages", routing)
		resp := httptest.NewRecorder()
		runtime.ServeHTTP(resp, newTestRequest("/v1/messages", strings.NewReader(`{"model":"initial"}`)))
		if resp.Code != http.StatusOK || calls.Load() != 2 {
			t.Fatalf("status=%d calls=%d, want 200 and 2 calls", resp.Code, calls.Load())
		}
	})
}

func TestSameTargetRetryWithCooldown(t *testing.T) {
	// Covers built-in cooldown pre-check vs explicit Starlark retry_same.
	ep := database.NativeEndpoint{Version: "v1", Operation: database.OperationMessages}

	t.Run("cooldown longer than delay skips wait and passes through original error", func(t *testing.T) {
		var calls atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error":"rate_limited"}`)
		}))
		defer upstream.Close()

		origWait := waitRetryDelay
		var waited atomic.Int32
		waitRetryDelay = func(ctx context.Context, ready time.Time) bool {
			waited.Add(1)
			return origWait(ctx, ready)
		}
		defer func() { waitRetryDelay = origWait }()

		routing := database.Routing{
			AllowRetries:           true,
			MaxAttempts:            3,
			FailoverStatuses:       []int{429},
			RetryMode:              database.RetryModeFailoverFirst,
			SameTargetRetryDelayMs: 25,
		}
		runtime, active, _ := newTestGatewayRuntime(database.NativeAnthropic, ep, upstream.URL, "/messages", routing)
		active.targets[0].upstream.RuntimeSettings = database.UpstreamRuntime{
			CooldownMilliseconds: 5000,
			CooldownStatuses:     []int{429},
		}
		runtime.currentTargets = map[int64]target{active.targets[0].credential.ID: active.targets[0]}
		resp := httptest.NewRecorder()
		runtime.ServeHTTP(resp, newTestRequest("/v1/messages", strings.NewReader(`{"model":"initial"}`)))
		if resp.Code != http.StatusTooManyRequests || !strings.Contains(resp.Body.String(), "rate_limited") || calls.Load() != 1 || waited.Load() != 0 {
			t.Fatalf("status=%d body=%s calls=%d waited=%d, want 429 rate_limited, 1 call, 0 waits", resp.Code, resp.Body, calls.Load(), waited.Load())
		}
	})

	t.Run("same_target_first skips cooled-down target directly to backup candidate", func(t *testing.T) {
		var mu sync.Mutex
		var order []string
		recordHit := func(name string) {
			mu.Lock()
			order = append(order, name)
			mu.Unlock()
		}
		serverA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			recordHit("A")
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		defer serverA.Close()
		serverB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			recordHit("B")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"ok":"B"}`)
		}))
		defer serverB.Close()

		routing := database.Routing{
			AllowRetries:           true,
			MaxAttempts:            3,
			FailoverStatuses:       []int{429},
			RetryMode:              database.RetryModeSameTargetFirst,
			SameTargetMaxAttempts:  2,
			SameTargetRetryDelayMs: 25,
		}
		runtime, active, targetA := newTestGatewayRuntime(database.NativeAnthropic, ep, serverA.URL, "/messages", routing)
		targetA.upstream.RuntimeSettings = database.UpstreamRuntime{
			CooldownMilliseconds: 5000,
			CooldownStatuses:     []int{429},
		}
		active.targets[0] = targetA

		targetB := targetA
		targetB.upstream.ID = targetA.upstream.ID + 1
		targetB.credential.ID = targetA.credential.ID + 1
		targetB.upstream.RuntimeSettings = database.UpstreamRuntime{}
		targetB.upstream.Connections = map[database.NativeInterface]database.UpstreamConnection{
			database.NativeAnthropic: {BaseURL: serverB.URL, Endpoints: map[database.NativeEndpoint]string{ep: "/messages"}},
		}
		runtime.permissions[database.Restriction{Kind: database.RestrictUpstream, ID: targetB.upstream.ID}] = permission{enabled: true}
		runtime.permissions[database.Restriction{Kind: database.RestrictCredential, ID: targetB.credential.ID}] = permission{enabled: true}
		active.targets = append(active.targets, targetB)
		active.routing.Selection = "priority"
		active.routing.UpstreamPriorities = map[int64]int{targetA.upstream.ID: 2, targetB.upstream.ID: 1}
		runtime.currentTargets = map[int64]target{
			targetA.credential.ID: targetA,
			targetB.credential.ID: targetB,
		}

		resp := httptest.NewRecorder()
		runtime.ServeHTTP(resp, newTestRequest("/v1/messages", strings.NewReader(`{"model":"initial"}`)))
		wantOrder := []string{"A", "B"}
		if resp.Code != http.StatusOK || !slices.Equal(order, wantOrder) {
			t.Fatalf("status=%d body=%s order=%v, want 200 and %v", resp.Code, resp.Body, order, wantOrder)
		}
	})

	t.Run("cooldown shorter than delay retries and succeeds", func(t *testing.T) {
		var calls atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if calls.Add(1) == 1 {
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			w.WriteHeader(http.StatusOK)
		}))
		defer upstream.Close()

		routing := database.Routing{
			AllowRetries:           true,
			MaxAttempts:            3,
			FailoverStatuses:       []int{429},
			RetryMode:              database.RetryModeFailoverFirst,
			SameTargetRetryDelayMs: 60,
		}
		runtime, active, _ := newTestGatewayRuntime(database.NativeAnthropic, ep, upstream.URL, "/messages", routing)
		active.targets[0].upstream.RuntimeSettings = database.UpstreamRuntime{
			CooldownMilliseconds: 10,
			CooldownStatuses:     []int{429},
		}
		runtime.currentTargets = map[int64]target{active.targets[0].credential.ID: active.targets[0]}
		resp := httptest.NewRecorder()
		runtime.ServeHTTP(resp, newTestRequest("/v1/messages", strings.NewReader(`{"model":"initial"}`)))
		if resp.Code != http.StatusOK || calls.Load() != 2 {
			t.Fatalf("status=%d body=%s calls=%d, want 200 and 2 calls", resp.Code, resp.Body, calls.Load())
		}
	})

	t.Run("Starlark explicit retry_same with delay shorter than cooldown sleeps and returns 503 continuation_unavailable", func(t *testing.T) {
		var calls atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		defer upstream.Close()

		routing := database.Routing{
			AllowRetries:           true,
			AllowPossibleDuplicate: true,
			MaxAttempts:            3,
		}
		runtime, active, selected := newTestGatewayRuntime(database.NativeAnthropic, ep, upstream.URL, "/messages", routing)
		selected.upstream.RuntimeSettings = database.UpstreamRuntime{
			CooldownMilliseconds: 5000,
			CooldownStatuses:     []int{429},
		}
		selected.policies = []*policy.Program{compileTestPolicy(t, `def response_headers(ctx):
    if ctx.facts["status"] == 429:
        return {"continue": {"action": "retry_same", "delay_ms": 25}}
`)}
		active.targets[0] = selected
		runtime.currentTargets = map[int64]target{selected.credential.ID: selected}

		resp := httptest.NewRecorder()
		runtime.ServeHTTP(resp, newTestRequest("/v1/messages", strings.NewReader(`{"model":"initial"}`)))
		if resp.Code != http.StatusServiceUnavailable || !strings.Contains(resp.Body.String(), "continuation_unavailable") || calls.Load() != 1 {
			t.Fatalf("status=%d body=%s calls=%d, want 503 continuation_unavailable and 1 call", resp.Code, resp.Body, calls.Load())
		}
	})
}

func TestSameTargetRetryCancelsImmediatelyOnClientDisconnect(t *testing.T) {
	// Client disconnect during backoff cancels timer immediately and marks observation stage canceled.
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer upstream.Close()

	ep := database.NativeEndpoint{Version: "v1", Operation: database.OperationMessages}
	routing := database.Routing{
		AllowRetries:           true,
		MaxAttempts:            3,
		FailoverStatuses:       []int{429},
		RetryMode:              database.RetryModeFailoverFirst,
		SameTargetRetryDelayMs: 5000,
	}
	runtime, _, _ := newTestGatewayRuntime(database.NativeAnthropic, ep, upstream.URL, "/messages", routing)
	reqCtx, cancel := context.WithCancel(t.Context())
	req := newTestRequest("/v1/messages", strings.NewReader(`{"model":"initial"}`)).WithContext(reqCtx)

	go func() {
		time.Sleep(40 * time.Millisecond)
		cancel()
	}()

	started := time.Now()
	resp := httptest.NewRecorder()
	runtime.ServeHTTP(resp, req)
	elapsed := time.Since(started)
	if elapsed >= 2*time.Second {
		t.Fatalf("backoff did not cancel promptly, elapsed=%v", elapsed)
	}
	if calls.Load() != 1 {
		t.Fatalf("calls=%d, want 1", calls.Load())
	}
	rec := drainObservation(t, runtime)
	if rec.Stage != "canceled" {
		t.Fatalf("observation stage=%q, want canceled", rec.Stage)
	}
}

type timeoutNetError struct{}

func (timeoutNetError) Error() string   { return "fixture timeout" }
func (timeoutNetError) Timeout() bool   { return true }
func (timeoutNetError) Temporary() bool { return true }

func TestSameTargetRetryBlocksUnauthorizedTransportDuplicate(t *testing.T) {
	// Transport timeout without failover_duplicate_transport_errors must not retry even with same-target retry enabled.
	ep := database.NativeEndpoint{Version: "v1", Operation: database.OperationMessages}
	routing := database.Routing{
		AllowRetries:            true,
		MaxAttempts:             3,
		FailoverTransportErrors: []string{"timeout"},
		RetryMode:               database.RetryModeFailoverFirst,
		SameTargetRetryDelayMs:  10,
	}
	runtime, _, _ := newTestGatewayRuntime(database.NativeAnthropic, ep, "http://127.0.0.1:1", "/messages", routing)
	var calls atomic.Int32
	runtime.transport = &http.Transport{}
	// Inject a transport that reports a timeout after connection/send ambiguity.
	runtime.transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		calls.Add(1)
		return nil, timeoutNetError{}
	}
	resp := httptest.NewRecorder()
	runtime.ServeHTTP(resp, newTestRequest("/v1/messages", strings.NewReader(`{"model":"initial"}`)))
	if resp.Code != http.StatusBadGateway || !strings.Contains(resp.Body.String(), "upstream_failure") || calls.Load() != 1 {
		t.Fatalf("status=%d body=%s calls=%d, want 502 upstream_failure and 1 call", resp.Code, resp.Body, calls.Load())
	}
}

func TestPolicyStopOverridesBuiltInSameTargetRetry(t *testing.T) {
	// Starlark explicit stop overrides built-in 429 same-target retry.
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer upstream.Close()

	ep := database.NativeEndpoint{Version: "v1", Operation: database.OperationMessages}
	routing := database.Routing{
		AllowRetries:           true,
		MaxAttempts:            3,
		FailoverStatuses:       []int{429},
		RetryMode:              database.RetryModeFailoverFirst,
		SameTargetRetryDelayMs: 10,
	}
	runtime, active, selected := newTestGatewayRuntime(database.NativeAnthropic, ep, upstream.URL, "/messages", routing)
	selected.policies = []*policy.Program{compileTestPolicy(t, `def response_headers(ctx):
    if ctx.facts["status"] == 429:
        return {"continue": {"action": "stop"}}
`)}
	active.targets[0] = selected

	resp := httptest.NewRecorder()
	runtime.ServeHTTP(resp, newTestRequest("/v1/messages", strings.NewReader(`{"model":"initial"}`)))
	if resp.Code != http.StatusTooManyRequests || calls.Load() != 1 {
		t.Fatalf("status=%d calls=%d, want 429 and 1 call", resp.Code, calls.Load())
	}
}

func TestStreamPrecommitWindowSupportsBuiltInSameTargetRetry(t *testing.T) {
	// Ensures prepareStream forwards continuationContext so built-in same-target retry works in stream buffer path.
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, "data: {\"error\":\"rate_limited\"}\n\n")
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "data: {\"ok\":true}\n\n")
	}))
	defer upstream.Close()

	ep := database.NativeEndpoint{Version: "v1", Operation: database.OperationMessages}
	routing := database.Routing{
		AllowRetries:           true,
		MaxAttempts:            3,
		FailoverStatuses:       []int{429},
		RetryMode:              database.RetryModeFailoverFirst,
		SameTargetRetryDelayMs: 10,
	}
	runtime, active, selected := newTestGatewayRuntime(database.NativeAnthropic, ep, upstream.URL, "/messages", routing)
	selected.policies = []*policy.Program{compileTestPolicy(t, `def response_headers(ctx):
    return {"buffer": {"max_bytes": 512, "allow_passthrough": False}}
`)}
	active.targets[0] = selected

	resp := httptest.NewRecorder()
	runtime.ServeHTTP(resp, newTestRequest("/v1/messages", strings.NewReader(`{"model":"initial"}`)))
	if resp.Code != http.StatusOK || calls.Load() != 2 || !strings.Contains(resp.Body.String(), `"ok":true`) {
		t.Fatalf("status=%d body=%s calls=%d, want 200 with ok frame and 2 calls", resp.Code, resp.Body, calls.Load())
	}
}

func retryIntPtr(v int) *int { return &v }

func TestRetryRulesDispatchModesOrderingAndOverrides(t *testing.T) {
	ep := database.NativeEndpoint{Version: "v1", Operation: database.OperationMessages}

	setupTwoTargets := func(urlA, urlB string, routing database.Routing) *Runtime {
		runtime, active, targetA := newTestGatewayRuntime(database.NativeAnthropic, ep, urlA, "/messages", routing)
		targetB := targetA
		targetB.upstream.ID = targetA.upstream.ID + 1
		targetB.credential.ID = targetA.credential.ID + 1
		targetB.upstream.Connections = map[database.NativeInterface]database.UpstreamConnection{
			database.NativeAnthropic: {BaseURL: urlB, Endpoints: map[database.NativeEndpoint]string{ep: "/messages"}},
		}
		runtime.permissions[database.Restriction{Kind: database.RestrictUpstream, ID: targetB.upstream.ID}] = permission{enabled: true}
		runtime.permissions[database.Restriction{Kind: database.RestrictCredential, ID: targetB.credential.ID}] = permission{enabled: true}
		active.targets = append(active.targets, targetB)
		active.routing.Selection = "priority"
		active.routing.UpstreamPriorities = map[int64]int{targetA.upstream.ID: 2, targetB.upstream.ID: 1}
		runtime.currentTargets = map[int64]target{
			targetA.credential.ID: targetA,
			targetB.credential.ID: targetB,
		}
		return runtime
	}

	t.Run("same_target_only self-triggers without failover_statuses or default same-target retry and does not failover", func(t *testing.T) {
		var mu sync.Mutex
		var order []string
		serverA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			order = append(order, "A")
			mu.Unlock()
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		defer serverA.Close()
		serverB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			order = append(order, "B")
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		}))
		defer serverB.Close()

		rt := setupTwoTargets(serverA.URL, serverB.URL, database.Routing{
			AllowRetries: true,
			MaxAttempts:  4,
			RetryMode:    database.RetryModeFailoverOnly,
			RetryRules: []database.RetryRule{
				{
					Statuses:               []int{429},
					Mode:                   database.RetryModeSameTargetOnly,
					SameTargetMaxAttempts:  2,
					SameTargetRetryDelayMs: retryIntPtr(5),
				},
			},
		})
		resp := httptest.NewRecorder()
		rt.ServeHTTP(resp, newTestRequest("/v1/messages", strings.NewReader(`{"model":"initial"}`)))
		want := []string{"A", "A"}
		if resp.Code != http.StatusTooManyRequests || !slices.Equal(order, want) {
			t.Fatalf("status=%d order=%v, want 429 and %v", resp.Code, order, want)
		}
	})

	t.Run("failover_only switches without same-target retry even when default retry_mode allows same-target retry", func(t *testing.T) {
		var mu sync.Mutex
		var order []string
		serverA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			order = append(order, "A")
			mu.Unlock()
			w.WriteHeader(http.StatusBadGateway)
		}))
		defer serverA.Close()
		serverB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			order = append(order, "B")
			mu.Unlock()
			w.WriteHeader(http.StatusBadGateway)
		}))
		defer serverB.Close()

		rt := setupTwoTargets(serverA.URL, serverB.URL, database.Routing{
			AllowRetries:           true,
			MaxAttempts:            4,
			RetryMode:              database.RetryModeFailoverFirst,
			SameTargetMaxAttempts:  3,
			SameTargetRetryDelayMs: 5,
			RetryRules: []database.RetryRule{
				{Statuses: []int{502}, Mode: database.RetryModeFailoverOnly},
			},
		})
		resp := httptest.NewRecorder()
		rt.ServeHTTP(resp, newTestRequest("/v1/messages", strings.NewReader(`{"model":"initial"}`)))
		want := []string{"A", "B"}
		if resp.Code != http.StatusBadGateway || !slices.Equal(order, want) {
			t.Fatalf("status=%d order=%v, want 502 and %v", resp.Code, order, want)
		}
	})

	t.Run("same_target_first and failover_first via retry_rules", func(t *testing.T) {
		var mu sync.Mutex
		var order []string
		var bHits atomic.Int32
		serverA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			order = append(order, "A")
			mu.Unlock()
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer serverA.Close()
		serverB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			order = append(order, "B")
			mu.Unlock()
			if bHits.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.WriteHeader(http.StatusOK)
		}))
		defer serverB.Close()

		// same_target_first: A -> A -> B (503) -> B (200)
		rt1 := setupTwoTargets(serverA.URL, serverB.URL, database.Routing{
			AllowRetries: true,
			MaxAttempts:  4,
			RetryRules: []database.RetryRule{
				{
					Statuses:               []int{503},
					Mode:                   database.RetryModeSameTargetFirst,
					SameTargetMaxAttempts:  2,
					SameTargetRetryDelayMs: retryIntPtr(5),
				},
			},
		})
		resp1 := httptest.NewRecorder()
		rt1.ServeHTTP(resp1, newTestRequest("/v1/messages", strings.NewReader(`{"model":"initial"}`)))
		if resp1.Code != http.StatusOK || !slices.Equal(order, []string{"A", "A", "B", "B"}) {
			t.Fatalf("same_target_first: status=%d order=%v, want 200 [A A B B]", resp1.Code, order)
		}

		// failover_first: A -> B (503) -> B (200)
		order = nil
		bHits.Store(0)
		rt2 := setupTwoTargets(serverA.URL, serverB.URL, database.Routing{
			AllowRetries: true,
			MaxAttempts:  4,
			RetryRules: []database.RetryRule{
				{
					Statuses:               []int{503},
					Mode:                   database.RetryModeFailoverFirst,
					SameTargetMaxAttempts:  2,
					SameTargetRetryDelayMs: retryIntPtr(5),
				},
			},
		})
		resp2 := httptest.NewRecorder()
		rt2.ServeHTTP(resp2, newTestRequest("/v1/messages", strings.NewReader(`{"model":"initial"}`)))
		if resp2.Code != http.StatusOK || !slices.Equal(order, []string{"A", "B", "B"}) {
			t.Fatalf("failover_first: status=%d order=%v, want 200 [A B B]", resp2.Code, order)
		}
	})

	t.Run("first-match-wins ordering and multi-attempt dynamic rule switching", func(t *testing.T) {
		var mu sync.Mutex
		var order []string
		var aHits atomic.Int32
		serverA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			order = append(order, "A")
			mu.Unlock()
			if aHits.Add(1) == 1 {
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			w.WriteHeader(http.StatusBadGateway)
		}))
		defer serverA.Close()
		serverB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			order = append(order, "B")
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		}))
		defer serverB.Close()

		// Rule 0 matches 429 (same_target_only), Rule 1 matches 429 & 502 (failover_only).
		// Attempt 1 on A -> 429 -> matches Rule 0 -> retries A.
		// Attempt 2 on A -> 502 -> matches Rule 1 -> switches to B -> 200.
		rt := setupTwoTargets(serverA.URL, serverB.URL, database.Routing{
			AllowRetries: true,
			MaxAttempts:  4,
			RetryRules: []database.RetryRule{
				{
					Statuses:               []int{429},
					Mode:                   database.RetryModeSameTargetOnly,
					SameTargetMaxAttempts:  2,
					SameTargetRetryDelayMs: retryIntPtr(5),
				},
				{
					Statuses: []int{429, 502},
					Mode:     database.RetryModeFailoverOnly,
				},
			},
		})
		resp := httptest.NewRecorder()
		rt.ServeHTTP(resp, newTestRequest("/v1/messages", strings.NewReader(`{"model":"initial"}`)))
		want := []string{"A", "A", "B"}
		if resp.Code != http.StatusOK || !slices.Equal(order, want) {
			t.Fatalf("status=%d order=%v, want 200 and %v", resp.Code, order, want)
		}
	})

	t.Run("transport error rule gated by failover_duplicate_transport_errors without fallthrough", func(t *testing.T) {
		var dials atomic.Int32
		serverB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			t.Error("backup server B must not be called when duplicate transport error is not permitted")
			w.WriteHeader(http.StatusOK)
		}))
		defer serverB.Close()

		// Rule 0 matches timeout (same_target_only), Rule 1 also matches timeout (failover_only).
		// Without failover_duplicate_transport_errors, sent/ambiguous timeout stops immediately (no fallthrough).
		rtBlocked := setupTwoTargets("http://127.0.0.1:1", serverB.URL, database.Routing{
			AllowRetries:            true,
			MaxAttempts:             3,
			FailoverTransportErrors: []string{"timeout"},
			RetryRules: []database.RetryRule{
				{TransportErrors: []string{"timeout"}, Mode: database.RetryModeSameTargetOnly, SameTargetRetryDelayMs: retryIntPtr(5)},
				{TransportErrors: []string{"timeout"}, Mode: database.RetryModeFailoverOnly},
			},
		})
		rtBlocked.transport = &http.Transport{
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				if addr == "127.0.0.1:1" {
					dials.Add(1)
					return nil, timeoutNetError{}
				}
				return (&net.Dialer{}).DialContext(ctx, network, addr)
			},
		}
		resp := httptest.NewRecorder()
		rtBlocked.ServeHTTP(resp, newTestRequest("/v1/messages", strings.NewReader(`{"model":"initial"}`)))
		if resp.Code != http.StatusBadGateway || dials.Load() != 1 {
			t.Fatalf("status=%d dials=%d, want 502 and 1 dial", resp.Code, dials.Load())
		}

		// With failover_duplicate_transport_errors=["timeout"], Rule 0 retries same target and succeeds on 2nd dial.
		dials.Store(0)
		serverA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		defer serverA.Close()
		serverAAddr := strings.TrimPrefix(serverA.URL, "http://")
		rtAllowed := setupTwoTargets(serverA.URL, serverB.URL, database.Routing{
			AllowRetries:                     true,
			MaxAttempts:                      3,
			FailoverDuplicateTransportErrors: []string{"timeout"},
			RetryRules: []database.RetryRule{
				{TransportErrors: []string{"timeout"}, Mode: database.RetryModeSameTargetOnly, SameTargetMaxAttempts: 2, SameTargetRetryDelayMs: retryIntPtr(5)},
			},
		})
		rtAllowed.transport = &http.Transport{
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				if addr == serverAAddr && dials.Add(1) == 1 {
					return nil, timeoutNetError{}
				}
				return (&net.Dialer{}).DialContext(ctx, network, addr)
			},
		}
		resp2 := httptest.NewRecorder()
		rtAllowed.ServeHTTP(resp2, newTestRequest("/v1/messages", strings.NewReader(`{"model":"initial"}`)))
		if resp2.Code != http.StatusOK || dials.Load() != 2 {
			t.Fatalf("permitted duplicate timeout: status=%d dials=%d, want 200 and 2 dials", resp2.Code, dials.Load())
		}
	})

	t.Run("per-rule delay override explicit zero vs nil inheritance", func(t *testing.T) {
		origWait := waitRetryDelay
		var recordedDelays []time.Duration
		waitRetryDelay = func(_ context.Context, ready time.Time) bool {
			recordedDelays = append(recordedDelays, time.Until(ready))
			return true
		}
		defer func() { waitRetryDelay = origWait }()

		var hits atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			switch hits.Add(1) {
			case 1:
				w.WriteHeader(http.StatusTooManyRequests) // Rule 0: explicit delay 0
			case 2:
				w.WriteHeader(http.StatusServiceUnavailable) // Rule 1: nil delay -> inherits 5000ms
			default:
				w.WriteHeader(http.StatusOK)
			}
		}))
		defer upstream.Close()

		routing := database.Routing{
			AllowRetries:           true,
			MaxAttempts:            4,
			RetryMode:              database.RetryModeFailoverFirst,
			SameTargetMaxAttempts:  4,
			SameTargetRetryDelayMs: 5000,
			RetryRules: []database.RetryRule{
				{Statuses: []int{429}, Mode: database.RetryModeSameTargetOnly, SameTargetRetryDelayMs: retryIntPtr(0)},
				{Statuses: []int{503}, Mode: database.RetryModeSameTargetOnly, SameTargetRetryDelayMs: nil},
			},
		}
		rt, _, _ := newTestGatewayRuntime(database.NativeAnthropic, ep, upstream.URL, "/messages", routing)
		resp := httptest.NewRecorder()
		rt.ServeHTTP(resp, newTestRequest("/v1/messages", strings.NewReader(`{"model":"initial"}`)))
		if resp.Code != http.StatusOK || len(recordedDelays) != 2 {
			t.Fatalf("status=%d delays=%v, want 200 and 2 recorded waits", resp.Code, recordedDelays)
		}
		if recordedDelays[0] > 500*time.Millisecond {
			t.Fatalf("explicit 0 delay override waited too long: %v", recordedDelays[0])
		}
		if recordedDelays[1] < 4*time.Second {
			t.Fatalf("nil delay rule did not inherit 5000ms top-level delay: %v", recordedDelays[1])
		}
	})
}

func TestDefaultRetryModeSameTargetOnly(t *testing.T) {
	ep := database.NativeEndpoint{Version: "v1", Operation: database.OperationMessages}

	setupTwoTargets := func(urlA, urlB string, routing database.Routing) (*Runtime, *plan) {
		runtime, active, targetA := newTestGatewayRuntime(database.NativeAnthropic, ep, urlA, "/messages", routing)
		targetB := targetA
		targetB.upstream.ID = targetA.upstream.ID + 1
		targetB.credential.ID = targetA.credential.ID + 1
		targetB.upstream.Connections = map[database.NativeInterface]database.UpstreamConnection{
			database.NativeAnthropic: {BaseURL: urlB, Endpoints: map[database.NativeEndpoint]string{ep: "/messages"}},
		}
		runtime.permissions[database.Restriction{Kind: database.RestrictUpstream, ID: targetB.upstream.ID}] = permission{enabled: true}
		runtime.permissions[database.Restriction{Kind: database.RestrictCredential, ID: targetB.credential.ID}] = permission{enabled: true}
		active.targets = append(active.targets, targetB)
		active.routing.Selection = "priority"
		active.routing.UpstreamPriorities = map[int64]int{targetA.upstream.ID: 2, targetB.upstream.ID: 1}
		runtime.currentTargets = map[int64]target{
			targetA.credential.ID: targetA,
			targetB.credential.ID: targetB,
		}
		return runtime, active
	}

	t.Run("retries same target with fixed interval up to per-target limit and never fails over", func(t *testing.T) {
		origWait := waitRetryDelay
		var recordedDelays []time.Duration
		waitRetryDelay = func(_ context.Context, ready time.Time) bool {
			recordedDelays = append(recordedDelays, time.Until(ready))
			return true
		}
		defer func() { waitRetryDelay = origWait }()

		var mu sync.Mutex
		var order []string
		serverA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			order = append(order, "A")
			mu.Unlock()
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		defer serverA.Close()
		serverB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			order = append(order, "B")
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		}))
		defer serverB.Close()

		rt, _ := setupTwoTargets(serverA.URL, serverB.URL, database.Routing{
			AllowRetries:           true,
			MaxAttempts:            5,
			FailoverStatuses:       []int{429},
			RetryMode:              database.RetryModeSameTargetOnly,
			SameTargetMaxAttempts:  3,
			SameTargetRetryDelayMs: 500,
		})
		resp := httptest.NewRecorder()
		rt.ServeHTTP(resp, newTestRequest("/v1/messages", strings.NewReader(`{"model":"initial"}`)))

		want := []string{"A", "A", "A"}
		if resp.Code != http.StatusTooManyRequests || !slices.Equal(order, want) {
			t.Fatalf("status=%d order=%v, want 429 and %v", resp.Code, order, want)
		}
		if len(recordedDelays) != 2 {
			t.Fatalf("recorded delays len=%d (%v), want 2", len(recordedDelays), recordedDelays)
		}
		for i, d := range recordedDelays {
			if d < 250*time.Millisecond || d > 750*time.Millisecond {
				t.Fatalf("delay[%d] = %v, want fixed interval ~500ms", i, d)
			}
		}
	})

	t.Run("cooldown longer than delay skips retry without failover", func(t *testing.T) {
		origWait := waitRetryDelay
		var waited atomic.Int32
		waitRetryDelay = func(ctx context.Context, ready time.Time) bool {
			waited.Add(1)
			return origWait(ctx, ready)
		}
		defer func() { waitRetryDelay = origWait }()

		var mu sync.Mutex
		var order []string
		serverA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			order = append(order, "A")
			mu.Unlock()
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error":"rate_limited"}`)
		}))
		defer serverA.Close()
		serverB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			order = append(order, "B")
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		}))
		defer serverB.Close()

		rt, active := setupTwoTargets(serverA.URL, serverB.URL, database.Routing{
			AllowRetries:           true,
			MaxAttempts:            4,
			FailoverStatuses:       []int{429},
			RetryMode:              database.RetryModeSameTargetOnly,
			SameTargetMaxAttempts:  3,
			SameTargetRetryDelayMs: 25,
		})
		active.targets[0].upstream.RuntimeSettings = database.UpstreamRuntime{
			CooldownMilliseconds: 5000,
			CooldownStatuses:     []int{429},
		}
		rt.currentTargets[active.targets[0].credential.ID] = active.targets[0]

		resp := httptest.NewRecorder()
		rt.ServeHTTP(resp, newTestRequest("/v1/messages", strings.NewReader(`{"model":"initial"}`)))

		want := []string{"A"}
		if resp.Code != http.StatusTooManyRequests || !strings.Contains(resp.Body.String(), "rate_limited") || !slices.Equal(order, want) || waited.Load() != 0 {
			t.Fatalf("status=%d body=%s order=%v waited=%d, want 429 rate_limited, %v, 0 waits", resp.Code, resp.Body, order, waited.Load(), want)
		}
	})
}
