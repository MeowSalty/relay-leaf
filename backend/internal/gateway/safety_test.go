package gateway

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"relay-leaf/backend/internal/database"
	"strings"
	"testing"
	"time"
)

func TestFailedRestrictionKeepsPreviousUnknownGuard(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "restrict.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Initialize(ctx, "fixture", []byte("fixture password")); err != nil {
		t.Fatal(err)
	}
	profileID, err := store.CreateRequestProfile(ctx, database.NewRequestProfile{TargetSelection: &database.NewTargetSelection{}})
	if err != nil {
		t.Fatal(err)
	}
	keyID, material, err := store.CreateGatewayKey(ctx, database.NewGatewayKey{RequestProfileID: profileID})
	if err != nil {
		t.Fatal(err)
	}
	runtime := NewRuntime(store)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	target := database.Restriction{Kind: database.RestrictKey, ID: keyID}
	unknownGuard, finishUnknown := runtime.protectRestriction(target)
	unknownGuard()
	finishUnknown(database.ErrCommitOutcomeUnknown)
	unauthorized := database.WithAdminAuthorization(ctx, database.AdminAuthorization{})
	if _, _, err := runtime.SetRestriction(unauthorized, target, false, false); !errors.Is(err, database.ErrAdminAuthentication) {
		t.Fatalf("unexpected authorization result: %v", err)
	}
	explicitGuard, finishRejected := runtime.protectRestriction(target)
	explicitGuard()
	finishRejected(database.ErrCommitRejected)
	if _, _, err := runtime.pin(material); !errors.Is(err, ErrAuthentication) {
		t.Fatalf("previous unknown restriction no longer protected caller: %v", err)
	}
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runtime.pin(material); err != nil {
		t.Fatalf("current durable permission did not clear the guard: %v", err)
	}
	soleGuard, finishSole := runtime.protectRestriction(target)
	soleGuard()
	finishSole(database.ErrCommitRejected)
	if _, _, err := runtime.pin(material); err != nil {
		t.Fatalf("discarded temporary guard was retained: %v", err)
	}
}

func TestModelEditRechecksFacts(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	op, _ := identifyOperation(req)
	result, modified, err := mapRequestModel(req, op, []byte(`{ "input": 1 }`), "wire")
	if err != nil || !modified {
		t.Fatalf("set missing model: %s, %v", result, err)
	}
	value, present, reliable := jsonMember(result, "model")
	if !present || !reliable || string(value) != `"wire"` {
		t.Fatalf("model was not prepared: %s", result)
	}
	if _, _, err := mapRequestModel(req, op, []byte(`{"model":"a","model":"a"}`), "wire"); err == nil {
		t.Fatal("duplicate model was accepted")
	}
}

func TestDeleteKeyBlocksPinnedAndNewRequests(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "relay.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Initialize(ctx, "fixture", []byte("fixture password")); err != nil {
		t.Fatal(err)
	}
	profileID, err := store.CreateRequestProfile(ctx, database.NewRequestProfile{TargetSelection: &database.NewTargetSelection{}})
	if err != nil {
		t.Fatal(err)
	}
	keyID, material, err := store.CreateGatewayKey(ctx, database.NewGatewayKey{RequestProfileID: profileID})
	if err != nil {
		t.Fatal(err)
	}
	runtime := NewRuntime(store)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	pinned, _, err := runtime.pin(material)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.DeleteTarget(ctx, database.Restriction{Kind: database.RestrictKey, ID: keyID}); err != nil {
		t.Fatal(err)
	}
	// Model a previously active authentication view after a failed refresh.
	runtime.keys[sha256.Sum256([]byte(material))] = pinned
	if _, _, err := runtime.pin(material); err != ErrAuthentication {
		t.Fatalf("deleted key authenticated: %v", err)
	}
	if _, _, err := runtime.begin(ctx, pinned, target{}, operation{}, ""); err != ErrRestricted {
		t.Fatalf("deleted key allowed a new attempt: %v", err)
	}
}

func TestStrongAbortBeforeHeadersReturnsFailure(t *testing.T) {
	started := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		close(started)
		<-req.Context().Done()
	}))
	defer upstream.Close()
	runtime := NewRuntime(nil)
	key := database.ExecutionKey{GatewayKey: database.GatewayKey{ID: 1}}
	selected := target{upstream: database.Upstream{ID: 2}, credential: database.ExecutionCredential{UpstreamCredential: database.UpstreamCredential{ID: 3}}}
	runtime.permissions = map[database.Restriction]permission{
		{Kind: database.RestrictKey, ID: 1}:        {enabled: true},
		{Kind: database.RestrictUpstream, ID: 2}:   {enabled: true},
		{Kind: database.RestrictCredential, ID: 3}: {enabled: true},
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil).WithContext(ctx)
	outbound, err := http.NewRequestWithContext(ctx, http.MethodGet, upstream.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		runtime.send(recorder, req, key, selected, outbound, false, nil, responsePolicy{}, nil, database.Routing{}, nil, continuationContext{}, nil)
		close(done)
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	runtime.mu.Lock()
	for invocation := range runtime.invocations {
		invocation.cancel()
	}
	runtime.mu.Unlock()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if recorder.Code != http.StatusServiceUnavailable || !strings.Contains(recorder.Body.String(), "upstream_aborted") {
		t.Fatalf("status %d body %s", recorder.Code, recorder.Body.String())
	}
}
