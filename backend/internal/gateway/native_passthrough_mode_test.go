package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/policy"
)

func TestNativePassthroughCredentialModelsRouting(t *testing.T) {
	ctx := context.Background()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "passthrough_routing.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Initialize(ctx, "admin", []byte("fixture-password")); err != nil {
		t.Fatal(err)
	}

	var hitsA, hitsX atomic.Int32
	var lastModelA, lastModelX atomic.Value
	upstreamA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		hitsA.Add(1)
		raw, _ := io.ReadAll(req.Body)
		var payload map[string]any
		_ = json.Unmarshal(raw, &payload)
		if m, ok := payload["model"].(string); ok {
			lastModelA.Store(m)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"upstream":"A"}`)
	}))
	defer upstreamA.Close()

	upstreamX := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		hitsX.Add(1)
		raw, _ := io.ReadAll(req.Body)
		var payload map[string]any
		_ = json.Unmarshal(raw, &payload)
		if m, ok := payload["model"].(string); ok {
			lastModelX.Store(m)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"upstream":"X"}`)
	}))
	defer upstreamX.Close()

	makeUpstreamAndCred := func(baseURL string, models []string) (int64, int64) {
		t.Helper()
		upID, err := store.CreateUpstream(ctx, database.UpstreamConfig{
			Connections: map[database.NativeInterface]database.UpstreamConnection{
				database.NativeOpenAI: {
					BaseURL:   baseURL,
					Endpoints: map[database.NativeEndpoint]string{{Version: "v1", Operation: database.OperationChatCompletions}: "/chat/completions"},
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		credID, err := store.CreateUpstreamCredential(ctx, database.NewUpstreamCredential{
			UpstreamID:     upID,
			Material:       "secret-" + baseURL,
			Authentication: map[database.NativeInterface]database.UpstreamAuth{database.NativeOpenAI: {Mode: database.UpstreamAuthBearer}},
			ModelAccess:    map[database.NativeInterface]database.ModelAccess{database.NativeOpenAI: {Mode: database.ModelAccessDiscovery, Models: models}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return upID, credID
	}

	// Upstream A cred has ["B", "C", "shared-m", "zero-hit-pub"], Upstream X cred has ["X1", "shared-m"].
	makeUpstreamAndCred(upstreamA.URL, []string{"B", "C", "shared-m", "zero-hit-pub"})
	makeUpstreamAndCred(upstreamX.URL, []string{"X1", "shared-m"})

	// Registered public model "B" -> exact "B".
	if _, err := store.CreatePublicModel(ctx, database.NewPublicModel{
		RequestName: "B",
		Rules:       []database.NewModelRule{{ModelMatch: database.ModelMatch{Mode: "exact", Pattern: "B"}, Enabled: new(true)}},
	}); err != nil {
		t.Fatal(err)
	}
	// Registered public model "zero-hit-pub" -> rule matches "does-not-exist" (zero hits even though cred A contains "zero-hit-pub"!).
	if _, err := store.CreatePublicModel(ctx, database.NewPublicModel{
		RequestName: "zero-hit-pub",
		Rules:       []database.NewModelRule{{ModelMatch: database.ModelMatch{Mode: "exact", Pattern: "does-not-exist"}, Enabled: new(true)}},
	}); err != nil {
		t.Fatal(err)
	}

	// Profile uses credential_models and NO multi-candidate selection policy.
	profileID, err := store.CreateRequestProfile(ctx, database.NewRequestProfile{
		NativePassthroughMode: database.NativePassthroughCredentialModels,
		TargetSelection: &database.NewTargetSelection{
			Upstream:   database.NewTargetRange{AllowMode: database.TargetAllowAll},
			Credential: database.NewTargetRange{AllowMode: database.TargetAllowAll},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, secret, err := store.CreateGatewayKey(ctx, database.NewGatewayKey{RequestProfileID: profileID})
	if err != nil {
		t.Fatal(err)
	}

	runtime := NewRuntime(store)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}

	callModel := func(model string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":`+strconv.Quote(model)+`}`))
		req.Header.Set("Authorization", "Bearer "+secret)
		rec := httptest.NewRecorder()
		runtime.ServeHTTP(rec, req)
		return rec
	}

	// 1. Registered public model "B" routes via public mapping to Upstream A.
	res := callModel("B")
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"A"`) || hitsA.Load() != 1 || hitsX.Load() != 0 {
		t.Fatalf("model B: status=%d body=%s hitsA=%d hitsX=%d", res.Code, res.Body.String(), hitsA.Load(), hitsX.Load())
	}

	// 2. Registered public model with zero hits NEVER falls back to passthrough even if credential contains the literal ID.
	res = callModel("zero-hit-pub")
	if res.Code != http.StatusServiceUnavailable || !strings.Contains(res.Body.String(), `"no_target"`) || hitsA.Load() != 1 || hitsX.Load() != 0 {
		t.Fatalf("zero-hit-pub: status=%d body=%s hitsA=%d hitsX=%d", res.Code, res.Body.String(), hitsA.Load(), hitsX.Load())
	}

	// 3. Unregistered model "C" routes ONLY to Upstream A (never hits X, succeeds without a multi-candidate selection policy).
	res = callModel("C")
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"A"`) || lastModelA.Load() != "C" || hitsA.Load() != 2 || hitsX.Load() != 0 {
		t.Fatalf("model C: status=%d body=%s lastA=%v hitsA=%d hitsX=%d", res.Code, res.Body.String(), lastModelA.Load(), hitsA.Load(), hitsX.Load())
	}

	// 4. Unregistered model "X1" routes ONLY to Upstream X.
	res = callModel("X1")
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"X"`) || lastModelX.Load() != "X1" || hitsA.Load() != 2 || hitsX.Load() != 1 {
		t.Fatalf("model X1: status=%d body=%s lastX=%v hitsA=%d hitsX=%d", res.Code, res.Body.String(), lastModelX.Load(), hitsA.Load(), hitsX.Load())
	}

	// 5. Case-sensitive exact comparison: "c" does not match "C" -> 503 no_target.
	res = callModel("c")
	if res.Code != http.StatusServiceUnavailable || !strings.Contains(res.Body.String(), `"no_target"`) {
		t.Fatalf("model c (case mismatch): status=%d body=%s", res.Code, res.Body.String())
	}

	// 6. Model "D" in neither credential -> 503 no_target.
	res = callModel("D")
	if res.Code != http.StatusServiceUnavailable || !strings.Contains(res.Body.String(), `"no_target"`) {
		t.Fatalf("model D: status=%d body=%s", res.Code, res.Body.String())
	}

	// 7. Shared model "shared-m" enters both targets -> requires selection policy (503 selection_unavailable).
	res = callModel("shared-m")
	if res.Code != http.StatusServiceUnavailable || !strings.Contains(res.Body.String(), `"selection_unavailable"`) {
		t.Fatalf("shared-m without selection policy: status=%d body=%s", res.Code, res.Body.String())
	}

	// 8. Updating profile mode from credential_models -> disabled -> any updates runtime live (samePlan detects change).
	_, marks, err := store.GetRequestProfileForEdit(ctx, profileID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateRequestProfile(ctx, profileID, database.RequestProfileEdit{
		NativePassthroughMode: &database.FieldEdit[database.NativePassthroughMode]{Baseline: marks.NativePassthroughMode, Value: database.NativePassthroughDisabled},
	}); err != nil {
		t.Fatal(err)
	}
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	res = callModel("C")
	if res.Code != http.StatusServiceUnavailable || !strings.Contains(res.Body.String(), `"no_target"`) {
		t.Fatalf("model C after switching to disabled: status=%d body=%s", res.Code, res.Body.String())
	}
	// Public model "B" still works under disabled.
	res = callModel("B")
	if res.Code != http.StatusOK {
		t.Fatalf("model B under disabled: status=%d body=%s", res.Code, res.Body.String())
	}

	// Switch to "any" + priority selection -> even "D" (not in any credential) succeeds!
	_, marks, err = store.GetRequestProfileForEdit(ctx, profileID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateRequestProfile(ctx, profileID, database.RequestProfileEdit{
		NativePassthroughMode: &database.FieldEdit[database.NativePassthroughMode]{Baseline: marks.NativePassthroughMode, Value: database.NativePassthroughAny},
		Routing:               &database.FieldEdit[database.Routing]{Baseline: marks.Routing, Value: database.Routing{Selection: "weighted"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	res = callModel("D")
	if res.Code != http.StatusOK {
		t.Fatalf("model D after switching to any: status=%d body=%s", res.Code, res.Body.String())
	}
	// Registered public model "zero-hit-pub" STILL returns 503 no_target under "any"!
	res = callModel("zero-hit-pub")
	if res.Code != http.StatusServiceUnavailable || !strings.Contains(res.Body.String(), `"no_target"`) {
		t.Fatalf("zero-hit-pub under any: status=%d body=%s", res.Code, res.Body.String())
	}
}

func TestNativePassthroughCredentialModelsSelectionAndFailover(t *testing.T) {
	ctx := context.Background()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "passthrough_selection.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Initialize(ctx, "admin", []byte("fixture-password")); err != nil {
		t.Fatal(err)
	}

	var hitsA, hitsB, hitsC atomic.Int32
	var failA atomic.Bool
	serverA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		hitsA.Add(1)
		if failA.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = io.WriteString(w, `{"target":"A"}`)
	}))
	defer serverA.Close()
	serverB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		hitsB.Add(1)
		_, _ = io.WriteString(w, `{"target":"B"}`)
	}))
	defer serverB.Close()
	serverC := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		hitsC.Add(1)
		_, _ = io.WriteString(w, `{"target":"C"}`)
	}))
	defer serverC.Close()

	addTarget := func(url string, priority int, models []string) int64 {
		t.Helper()
		upID, err := store.CreateUpstream(ctx, database.UpstreamConfig{
			RuntimeSettings: database.UpstreamRuntime{Priority: priority, Weight: 100},
			Connections: map[database.NativeInterface]database.UpstreamConnection{
				database.NativeOpenAI: {
					BaseURL:   url,
					Endpoints: map[database.NativeEndpoint]string{{Version: "v1", Operation: database.OperationChatCompletions}: "/chat/completions"},
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.CreateUpstreamCredential(ctx, database.NewUpstreamCredential{
			UpstreamID:     upID,
			Material:       "mat-" + url,
			Authentication: map[database.NativeInterface]database.UpstreamAuth{database.NativeOpenAI: {Mode: database.UpstreamAuthBearer}},
			ModelAccess:    map[database.NativeInterface]database.ModelAccess{database.NativeOpenAI: {Mode: database.ModelAccessDiscovery, Models: models}},
		}); err != nil {
			t.Fatal(err)
		}
		return upID
	}

	// Upstream C has the HIGHEST priority (30) but does NOT list "shared-m".
	// Upstream A has priority 20 and lists "shared-m".
	// Upstream B has priority 10 and lists "shared-m".
	addTarget(serverA.URL, 20, []string{"shared-m"})
	addTarget(serverB.URL, 10, []string{"shared-m"})
	addTarget(serverC.URL, 30, []string{"other-only"})

	priorityProfileID, err := store.CreateRequestProfile(ctx, database.NewRequestProfile{
		NativePassthroughMode: database.NativePassthroughCredentialModels,
		TargetSelection: &database.NewTargetSelection{
			Upstream:   database.NewTargetRange{AllowMode: database.TargetAllowAll},
			Credential: database.NewTargetRange{AllowMode: database.TargetAllowAll},
		},
		Routing: database.Routing{
			Selection:              "priority",
			AllowRetries:           true,
			AllowPossibleDuplicate: true,
			FailoverStatuses:       []int{http.StatusServiceUnavailable},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, priorityKey, err := store.CreateGatewayKey(ctx, database.NewGatewayKey{RequestProfileID: priorityProfileID})
	if err != nil {
		t.Fatal(err)
	}

	weightedProfileID, err := store.CreateRequestProfile(ctx, database.NewRequestProfile{
		NativePassthroughMode: database.NativePassthroughCredentialModels,
		TargetSelection: &database.NewTargetSelection{
			Upstream:   database.NewTargetRange{AllowMode: database.TargetAllowAll},
			Credential: database.NewTargetRange{AllowMode: database.TargetAllowAll},
		},
		Routing: database.Routing{
			Selection: "weighted",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, weightedKey, err := store.CreateGatewayKey(ctx, database.NewGatewayKey{RequestProfileID: weightedProfileID})
	if err != nil {
		t.Fatal(err)
	}

	runtime := NewRuntime(store)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}

	send := func(key string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"shared-m"}`))
		req.Header.Set("Authorization", "Bearer "+key)
		rec := httptest.NewRecorder()
		runtime.ServeHTTP(rec, req)
		return rec
	}

	// 1. Priority picks A (ignoring higher-priority C which lacks "shared-m").
	res := send(priorityKey)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"A"`) || hitsC.Load() != 0 {
		t.Fatalf("priority pick: status=%d body=%s hitsC=%d", res.Code, res.Body.String(), hitsC.Load())
	}

	// 2. When A fails with 503, failover moves to B (never hits C).
	failA.Store(true)
	res = send(priorityKey)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"B"`) || hitsC.Load() != 0 {
		t.Fatalf("priority failover: status=%d body=%s hitsA=%d hitsB=%d hitsC=%d", res.Code, res.Body.String(), hitsA.Load(), hitsB.Load(), hitsC.Load())
	}

	// 3. Weighted selection distributes across A and B and never hits C.
	failA.Store(false)
	hitsA.Store(0)
	hitsB.Store(0)
	for range 12 {
		res = send(weightedKey)
		if res.Code != http.StatusOK {
			t.Fatalf("weighted status=%d body=%s", res.Code, res.Body.String())
		}
	}
	if hitsC.Load() != 0 || hitsA.Load()+hitsB.Load() != 12 {
		t.Fatalf("weighted hits: A=%d B=%d C=%d", hitsA.Load(), hitsB.Load(), hitsC.Load())
	}
}

func TestNativePassthroughCredentialModelsTargetPolicyRewrite(t *testing.T) {
	var calls atomic.Int32
	var failFirst atomic.Bool
	var lastWire atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		raw, _ := io.ReadAll(req.Body)
		lastWire.Store(inspectModel(req, operation{native: database.NativeAnthropic}, raw).value)
		if calls.Add(1) == 1 && failFirst.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	defer upstream.Close()

	ep := database.NativeEndpoint{Version: "v1", Operation: database.OperationMessages}
	routing := database.Routing{AllowRetries: true, AllowPossibleDuplicate: true}
	runtime, active, selected := closureRuntime(database.NativeAnthropic, ep, upstream.URL, "/messages", routing)
	// Credential adopted models are ["initial", "mine"] in closureRuntime.
	active.passthroughMode = database.NativePassthroughCredentialModels

	// 1. Target policy rewrites "initial" -> "mine" (in credential list) -> allowed.
	selected.policies = []*policy.Program{closurePolicy(t, `def prepare_request(ctx):
    return {"model":"mine"}
`)}
	active.targets[0] = selected
	rec := httptest.NewRecorder()
	runtime.ServeHTTP(rec, closureRequest("/v1/messages", strings.NewReader(`{"model":"initial"}`)))
	if rec.Code != http.StatusOK || lastWire.Load() != "mine" || calls.Load() != 1 {
		t.Fatalf("allowed rewrite under credential_models: status=%d body=%s wire=%v calls=%d", rec.Code, rec.Body.String(), lastWire.Load(), calls.Load())
	}

	// 2. RetrySame with allowed rewrite ("initial" -> "mine") succeeds on retry.
	calls.Store(0)
	failFirst.Store(true)
	selected.policies = []*policy.Program{closurePolicy(t, `def prepare_request(ctx):
    return {"model":"mine"}
def attempt_result(ctx):
    if ctx.facts["status"] == 503:
        return {"continue":{"action":"retry_same"}}
`)}
	active.targets[0] = selected
	rec = httptest.NewRecorder()
	runtime.ServeHTTP(rec, closureRequest("/v1/messages", strings.NewReader(`{"model":"initial"}`)))
	if rec.Code != http.StatusOK || calls.Load() != 2 || lastWire.Load() != "mine" {
		t.Fatalf("retry_same rewrite under credential_models: status=%d body=%s calls=%d wire=%v", rec.Code, rec.Body.String(), calls.Load(), lastWire.Load())
	}

	// 3. Target policy rewrites "initial" -> "outside-list" (NOT in credential list) -> 400 policy_failure, upstream not called.
	calls.Store(0)
	failFirst.Store(false)
	selected.policies = []*policy.Program{closurePolicy(t, `def prepare_request(ctx):
    return {"model":"outside-list"}
`)}
	active.targets[0] = selected
	rec = httptest.NewRecorder()
	runtime.ServeHTTP(rec, closureRequest("/v1/messages", strings.NewReader(`{"model":"initial"}`)))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"policy_failure"`) || calls.Load() != 0 {
		t.Fatalf("disallowed rewrite under credential_models: status=%d body=%s calls=%d", rec.Code, rec.Body.String(), calls.Load())
	}

	// 4. Same rewrite to "outside-list" IS allowed under "any".
	active.passthroughMode = database.NativePassthroughAny
	rec = httptest.NewRecorder()
	runtime.ServeHTTP(rec, closureRequest("/v1/messages", strings.NewReader(`{"model":"initial"}`)))
	if rec.Code != http.StatusOK || lastWire.Load() != "outside-list" || calls.Load() != 1 {
		t.Fatalf("rewrite under any: status=%d body=%s wire=%v calls=%d", rec.Code, rec.Body.String(), lastWire.Load(), calls.Load())
	}
}

func TestNativePassthroughModesModelsEndpointAlignment(t *testing.T) {
	ctx := context.Background()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "passthrough_models_list.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Initialize(ctx, "admin", []byte("fixture-password")); err != nil {
		t.Fatal(err)
	}

	upID, err := store.CreateUpstream(ctx, database.UpstreamConfig{
		Connections: map[database.NativeInterface]database.UpstreamConnection{
			database.NativeOpenAI: {
				BaseURL:   "https://example.invalid/v1",
				Endpoints: map[database.NativeEndpoint]string{{Version: "v1", Operation: database.OperationChatCompletions}: "/chat/completions"},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateUpstreamCredential(ctx, database.NewUpstreamCredential{
		UpstreamID:     upID,
		Material:       "secret",
		Authentication: map[database.NativeInterface]database.UpstreamAuth{database.NativeOpenAI: {Mode: database.UpstreamAuthBearer}},
		ModelAccess: map[database.NativeInterface]database.ModelAccess{
			database.NativeOpenAI: {Mode: database.ModelAccessDiscovery, Models: []string{"wire-a", "cred-only-1", "cred-only-2", "shadow"}},
		},
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := store.CreatePublicModel(ctx, database.NewPublicModel{
		RequestName: "pub-a",
		Rules:       []database.NewModelRule{{ModelMatch: database.ModelMatch{Mode: "exact", Pattern: "wire-a"}, Enabled: new(true)}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreatePublicModel(ctx, database.NewPublicModel{
		RequestName: "shadow",
		Rules:       []database.NewModelRule{{ModelMatch: database.ModelMatch{Mode: "exact", Pattern: "never-matches"}, Enabled: new(true)}},
	}); err != nil {
		t.Fatal(err)
	}

	keyFor := func(mode database.NativePassthroughMode) string {
		t.Helper()
		profileID, err := store.CreateRequestProfile(ctx, database.NewRequestProfile{
			NativePassthroughMode: mode,
			TargetSelection: &database.NewTargetSelection{
				Upstream:   database.NewTargetRange{AllowMode: database.TargetAllowAll},
				Credential: database.NewTargetRange{AllowMode: database.TargetAllowAll},
			},
			Routing: database.Routing{ModelListMode: database.ModelListModePublicAndPassthrough},
		})
		if err != nil {
			t.Fatal(err)
		}
		_, secret, err := store.CreateGatewayKey(ctx, database.NewGatewayKey{RequestProfileID: profileID})
		if err != nil {
			t.Fatal(err)
		}
		return secret
	}

	keys := map[database.NativePassthroughMode]string{
		database.NativePassthroughDisabled:         keyFor(database.NativePassthroughDisabled),
		database.NativePassthroughCredentialModels: keyFor(database.NativePassthroughCredentialModels),
		database.NativePassthroughAny:              keyFor(database.NativePassthroughAny),
	}

	runtime := NewRuntime(store)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}

	get := func(key, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+key)
		rec := httptest.NewRecorder()
		runtime.ServeHTTP(rec, req)
		return rec
	}
	listIDs := func(key string) []string {
		rec := get(key, "/v1/models")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /v1/models status=%d body=%s", rec.Code, rec.Body.String())
		}
		var out openAIModelList
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		ids := make([]string, len(out.Data))
		for i, item := range out.Data {
			ids[i] = item.ID
		}
		return ids
	}

	// disabled -> only accessible public models.
	if got := listIDs(keys[database.NativePassthroughDisabled]); !slices.Equal(got, []string{"pub-a"}) {
		t.Fatalf("disabled list = %v, want [pub-a]", got)
	}
	if rec := get(keys[database.NativePassthroughDisabled], "/v1/models/pub-a"); rec.Code != http.StatusOK {
		t.Fatalf("disabled GET /v1/models/pub-a status=%d", rec.Code)
	}
	if rec := get(keys[database.NativePassthroughDisabled], "/v1/models/cred-only-1"); rec.Code != http.StatusNotFound {
		t.Fatalf("disabled GET /v1/models/cred-only-1 status=%d, want 404", rec.Code)
	}

	// credential_models and any -> merge adopted credential models excluding registered public model names ("shadow").
	wantMerged := []string{"cred-only-1", "cred-only-2", "pub-a", "wire-a"}
	for _, mode := range []database.NativePassthroughMode{database.NativePassthroughCredentialModels, database.NativePassthroughAny} {
		if got := listIDs(keys[mode]); !slices.Equal(got, wantMerged) {
			t.Fatalf("%s list = %v, want %v", mode, got, wantMerged)
		}
		if rec := get(keys[mode], "/v1/models/cred-only-1"); rec.Code != http.StatusOK {
			t.Fatalf("%s GET /v1/models/cred-only-1 status=%d", mode, rec.Code)
		}
		if rec := get(keys[mode], "/v1/models/shadow"); rec.Code != http.StatusNotFound {
			t.Fatalf("%s GET /v1/models/shadow status=%d, want 404", mode, rec.Code)
		}
	}
}

func TestAllowModelIndependentDecoupledFromPassthroughMode(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer upstream.Close()

	ep := database.NativeEndpoint{Version: "v1", Operation: database.OperationChatCompletions}

	// 1. AllowModelIndependent=true works across ALL three native_passthrough_mode values (including disabled!).
	for _, mode := range []database.NativePassthroughMode{
		database.NativePassthroughDisabled,
		database.NativePassthroughCredentialModels,
		database.NativePassthroughAny,
	} {
		calls.Store(0)
		runtime, active, _ := closureRuntime(database.NativeOpenAI, ep, upstream.URL, "/chat/completions", database.Routing{AllowModelIndependent: true})
		active.passthroughMode = mode
		rec := httptest.NewRecorder()
		runtime.ServeHTTP(rec, closureRequest("/v1/chat/completions", strings.NewReader(`{}`)))
		if rec.Code != http.StatusOK || calls.Load() != 1 {
			t.Fatalf("AllowModelIndependent=true mode=%s: status=%d body=%s calls=%d", mode, rec.Code, rec.Body.String(), calls.Load())
		}
	}

	// 2. AllowModelIndependent=false rejects missing model with 400 model_unavailable even under any/credential_models.
	for _, mode := range []database.NativePassthroughMode{
		database.NativePassthroughDisabled,
		database.NativePassthroughCredentialModels,
		database.NativePassthroughAny,
	} {
		calls.Store(0)
		runtime, active, _ := closureRuntime(database.NativeOpenAI, ep, upstream.URL, "/chat/completions", database.Routing{AllowModelIndependent: false})
		active.passthroughMode = mode
		rec := httptest.NewRecorder()
		runtime.ServeHTTP(rec, closureRequest("/v1/chat/completions", strings.NewReader(`{}`)))
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"model_unavailable"`) || calls.Load() != 0 {
			t.Fatalf("AllowModelIndependent=false mode=%s: status=%d body=%s calls=%d", mode, rec.Code, rec.Body.String(), calls.Load())
		}
	}

	// 3. Target policy rewriting "" -> non-empty model under AllowModelIndependent=true:
	//    - disabled: rejected with 400 policy_failure
	//    - credential_models: allowed for "mine" (in list), rejected for "outside" (not in list)
	runtime, active, selected := closureRuntime(database.NativeOpenAI, ep, upstream.URL, "/chat/completions", database.Routing{AllowModelIndependent: true})
	selected.policies = []*policy.Program{closurePolicy(t, `def prepare_request(ctx):
    return {"model":"mine"}
`)}
	active.targets[0] = selected

	active.passthroughMode = database.NativePassthroughDisabled
	calls.Store(0)
	rec := httptest.NewRecorder()
	runtime.ServeHTTP(rec, closureRequest("/v1/chat/completions", strings.NewReader(`{}`)))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"policy_failure"`) || calls.Load() != 0 {
		t.Fatalf("rewrite '' -> mine under disabled: status=%d body=%s calls=%d", rec.Code, rec.Body.String(), calls.Load())
	}

	active.passthroughMode = database.NativePassthroughCredentialModels
	calls.Store(0)
	rec = httptest.NewRecorder()
	runtime.ServeHTTP(rec, closureRequest("/v1/chat/completions", strings.NewReader(`{}`)))
	if rec.Code != http.StatusOK || calls.Load() != 1 {
		t.Fatalf("rewrite '' -> mine under credential_models: status=%d body=%s calls=%d", rec.Code, rec.Body.String(), calls.Load())
	}

	selected.policies = []*policy.Program{closurePolicy(t, `def prepare_request(ctx):
    return {"model":"outside"}
`)}
	active.targets[0] = selected
	calls.Store(0)
	rec = httptest.NewRecorder()
	runtime.ServeHTTP(rec, closureRequest("/v1/chat/completions", strings.NewReader(`{}`)))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"policy_failure"`) || calls.Load() != 0 {
		t.Fatalf("rewrite '' -> outside under credential_models: status=%d body=%s calls=%d", rec.Code, rec.Body.String(), calls.Load())
	}

	// 4. Target policy removing model ("initial" -> "") via body rewrite:
	//    - OpenAI with AllowModelIndependent=true: allowed
	//    - OpenAI with AllowModelIndependent=false: rejected with 400 policy_failure (outside eligible range)
	//    - Gemini with AllowModelIndependent=true: rejected with 400 policy_failure
	selected.policies = []*policy.Program{closurePolicy(t, `def prepare_request(ctx):
    return {"body":{"json":{}}}
`)}
	active.targets[0] = selected
	active.routing.AllowModelIndependent = true
	calls.Store(0)
	rec = httptest.NewRecorder()
	runtime.ServeHTTP(rec, closureRequest("/v1/chat/completions", strings.NewReader(`{"model":"initial"}`)))
	if rec.Code != http.StatusOK || calls.Load() != 1 {
		t.Fatalf("OpenAI rewrite initial -> '' with AllowModelIndependent=true: status=%d body=%s calls=%d", rec.Code, rec.Body.String(), calls.Load())
	}

	active.routing.AllowModelIndependent = false
	calls.Store(0)
	rec = httptest.NewRecorder()
	runtime.ServeHTTP(rec, closureRequest("/v1/chat/completions", strings.NewReader(`{"model":"initial"}`)))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"policy_failure"`) || !strings.Contains(rec.Body.String(), "outside the eligible range") || calls.Load() != 0 {
		t.Fatalf("OpenAI rewrite initial -> '' with AllowModelIndependent=false: status=%d body=%s calls=%d", rec.Code, rec.Body.String(), calls.Load())
	}

	gemEp := database.NativeEndpoint{Version: "v1beta", Operation: database.OperationGenerate}
	gemRuntime, gemActive, gemSelected := closureRuntime(database.NativeGemini, gemEp, upstream.URL, "/models/{model}:generateContent", database.Routing{AllowModelIndependent: true})
	gemActive.passthroughMode = database.NativePassthroughCredentialModels
	gemSelected.policies = []*policy.Program{closurePolicy(t, `def prepare_request(ctx):
    return {"model":""}
`)}
	gemActive.targets[0] = gemSelected
	calls.Store(0)
	gemReq := httptest.NewRequest(http.MethodPost, "/v1beta/models/initial:generateContent", strings.NewReader(`{}`))
	gemReq.Header.Set("X-Goog-Api-Key", closureKey)
	rec = httptest.NewRecorder()
	gemRuntime.ServeHTTP(rec, gemReq)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"policy_failure"`) || calls.Load() != 0 {
		t.Fatalf("Gemini rewrite initial -> '' must be rejected: status=%d body=%s calls=%d", rec.Code, rec.Body.String(), calls.Load())
	}
}
