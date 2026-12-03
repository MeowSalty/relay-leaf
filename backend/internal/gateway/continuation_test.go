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
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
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
				database.NativeMessages: {BaseURL: address, Endpoints: map[database.NativeEndpoint]string{{Version: "v1", Operation: database.OperationGenerate}: "/messages"}},
			}},
			Credential: database.NewMinimalAccessCredential{Material: "fixture-token",
				Authentication: map[database.NativeInterface]database.UpstreamAuth{database.NativeMessages: {Mode: database.UpstreamAuthBearer}},
				ModelAccess:    map[database.NativeInterface]database.ModelAccess{database.NativeMessages: {Mode: database.ModelAccessUnrestricted}},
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
		statusPermissions       []int
		transportPermissions    []string
		maxAttempts, wantStatus int
		wantBackup              int32
	}{
		{name: "known unsent dial", dialFailure: true, maxAttempts: 2, wantStatus: 200, wantBackup: 1},
		{name: "transport unknown without permission", disconnect: true, maxAttempts: 2, wantStatus: 502},
		{name: "transport unknown with permission", disconnect: true, transportPermissions: []string{"response"}, maxAttempts: 2, wantStatus: 200, wantBackup: 1},
		{name: "different status permission", statusPermissions: []int{429}, maxAttempts: 2, wantStatus: 503},
		{name: "status repeat authorized", statusPermissions: []int{503}, maxAttempts: 2, wantStatus: 200, wantBackup: 1},
		{name: "first consumes whole budget", statusPermissions: []int{503}, maxAttempts: 1, wantStatus: 503},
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
				AllowNativePassthrough: true,
				TargetSelection: &database.NewTargetSelection{
					Upstream:   database.NewTargetRange{AllowMode: database.TargetAllowAll},
					Credential: database.NewTargetRange{AllowMode: database.TargetAllowAll},
				},
				Routing: database.Routing{
					MaxAttempts: scenario.maxAttempts, AllowRetries: true, AllowUnchangedReplay: true,
					Selection: "priority", UpstreamPriorities: map[int64]int{primary: 2, secondID: 1},
					FailoverStatuses: []int{503}, FailoverDuplicateStatuses: scenario.statusPermissions,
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
		Upstream: database.UpstreamConfig{PolicyID: &policyName, RuntimeSettings: database.UpstreamRuntime{
			ConcurrencyLimit: 1, CooldownMilliseconds: 10, CooldownStatuses: []int{503},
		}, Connections: map[database.NativeInterface]database.UpstreamConnection{
			database.NativeMessages: {BaseURL: upstream.URL, Endpoints: map[database.NativeEndpoint]string{{Version: "v1", Operation: database.OperationGenerate}: "/messages"}},
		}},
		Credential: database.NewMinimalAccessCredential{Material: "fixture token",
			Authentication: map[database.NativeInterface]database.UpstreamAuth{database.NativeMessages: {Mode: database.UpstreamAuthHeader, HeaderName: "X-Api-Key"}},
			ModelAccess:    map[database.NativeInterface]database.ModelAccess{database.NativeMessages: {Mode: database.ModelAccessUnrestricted}},
		}, AllowNativePassthrough: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, marks, err := store.GetRequestProfileForEdit(ctx, ids.RequestProfileID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateRequestProfile(ctx, ids.RequestProfileID, database.RequestProfileEdit{Routing: &database.FieldEdit[database.Routing]{Baseline: marks.Routing,
		Value: database.Routing{AllowRetries: true, AllowPossibleDuplicate: true, AllowUnchangedReplay: true}}}); err != nil {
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
