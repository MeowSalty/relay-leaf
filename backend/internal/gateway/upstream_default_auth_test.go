package gateway

import (
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"relay-leaf/backend/internal/database"
)

func TestInheritedAuthForwardingAndUnresolvedIsolation(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "inherit_forward.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Initialize(ctx, "fixture", []byte("fixture password")); err != nil {
		t.Fatal(err)
	}

	var hitCount atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		hitCount.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, req.URL.Path+"|auth="+req.Header.Get("Authorization")+"|xkey="+req.Header.Get("X-Api-Key"))
	}))
	defer provider.Close()

	bearer := database.UpstreamAuth{Mode: database.UpstreamAuthBearer}
	anthropicDefault := database.UpstreamAuth{Mode: database.UpstreamAuthHeader, HeaderName: "x-api-key", Prefix: "Prefix "}
	messagesEp := database.NativeEndpoint{Version: "v1", Operation: database.OperationMessages}
	responsesEp := database.NativeEndpoint{Version: "v1", Operation: database.OperationResponses}

	upID, err := store.CreateUpstream(ctx, database.UpstreamConfig{
		DefaultBaseURL: &provider.URL,
		Connections: map[database.NativeInterface]database.UpstreamConnection{
			database.NativeOpenAI: {
				DefaultAuthentication: &bearer,
				Endpoints:             map[database.NativeEndpoint]string{responsesEp: "/v1/responses"},
			},
			database.NativeAnthropic: {
				DefaultAuthentication: &anthropicDefault,
				Endpoints:             map[database.NativeEndpoint]string{messagesEp: "/v1/messages"},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Credential with whitespace material inheriting BOTH openai (bearer -> invalid) and anthropic (header -> valid).
	spaceCredID, err := store.CreateUpstreamCredential(ctx, database.NewUpstreamCredential{
		UpstreamID: upID,
		Material:   "secret with space",
		Authentication: map[database.NativeInterface]database.UpstreamAuth{
			database.NativeOpenAI:    {Mode: database.UpstreamAuthInherit},
			database.NativeAnthropic: {Mode: database.UpstreamAuthInherit},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	exact := func(ids []int64) database.NewTargetRange {
		return database.NewTargetRange{AllowMode: database.TargetAllowMatching, Allow: []database.TargetConditionInput{
			{ObjectMode: database.TargetObjectIDs, ObjectIDs: ids},
		}}
	}
	profileID, err := store.CreateRequestProfile(ctx, database.NewRequestProfile{
		TargetSelection:        &database.NewTargetSelection{Upstream: exact([]int64{upID}), Credential: exact([]int64{spaceCredID})},
		NativePassthroughMode: database.NativePassthroughAny,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, key, err := store.CreateGatewayKey(ctx, database.NewGatewayKey{RequestProfileID: profileID})
	if err != nil {
		t.Fatal(err)
	}

	runtime := NewRuntime(store)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}

	send := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"model":"wire"}`))
		req.Header.Set("Authorization", "Bearer "+key)
		rec := httptest.NewRecorder()
		runtime.ServeHTTP(rec, req)
		return rec
	}

	// OpenAI inherits bearer with whitespace material -> MUST be excluded and NEVER hit upstream.
	if res := send("/v1/responses"); res.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 for invalid inherited bearer material, got %d %s", res.Code, res.Body)
	}
	if hitCount.Load() != 0 {
		t.Fatalf("unresolved inherited interface contacted upstream %d times", hitCount.Load())
	}

	// Anthropic on the SAME credential inherits custom header -> succeeds!
	if res := send("/v1/messages"); res.Code != http.StatusOK || res.Body.String() != "/v1/messages|auth=|xkey=Prefix secret with space" {
		t.Fatalf("anthropic inherited header failed: %d %s", res.Code, res.Body)
	}

	// Change upstream openai default_authentication to custom header -> openai becomes callable immediately!
	_, marks, err := store.GetUpstreamForEdit(ctx, upID)
	if err != nil {
		t.Fatal(err)
	}
	openaiHeader := database.UpstreamAuth{Mode: database.UpstreamAuthHeader, HeaderName: "X-Api-Key"}
	state, err := runtime.Change(ctx, func() error {
		return store.UpdateUpstream(ctx, upID, database.UpstreamEdit{
			Connections: map[database.NativeInterface]database.UpstreamConnectionEdit{
				database.NativeOpenAI: {
					DefaultAuthentication: &database.FieldEdit[*database.UpstreamAuth]{
						Baseline: marks.Connections[database.NativeOpenAI].DefaultAuthentication,
						Value:    &openaiHeader,
					},
				},
			},
		})
	}, func() []PublicationTarget { return []PublicationTarget{{Kind: "upstream", ID: upID}} })
	if err != nil || state != Applied {
		t.Fatalf("update openai default auth = %s, %v", state, err)
	}
	if res := send("/v1/responses"); res.Code != http.StatusOK || res.Body.String() != "/v1/responses|auth=|xkey=secret with space" {
		t.Fatalf("openai after switching default auth to header = %d %s", res.Code, res.Body)
	}

	// Clear anthropic default_authentication -> anthropic excluded without hitting upstream, openai keeps working!
	_, marks2, err := store.GetUpstreamForEdit(ctx, upID)
	if err != nil {
		t.Fatal(err)
	}
	state, err = runtime.Change(ctx, func() error {
		return store.UpdateUpstream(ctx, upID, database.UpstreamEdit{
			Connections: map[database.NativeInterface]database.UpstreamConnectionEdit{
				database.NativeAnthropic: {
					DefaultAuthentication: &database.FieldEdit[*database.UpstreamAuth]{
						Baseline: marks2.Connections[database.NativeAnthropic].DefaultAuthentication,
						Value:    nil,
					},
				},
			},
		})
	}, func() []PublicationTarget { return []PublicationTarget{{Kind: "upstream", ID: upID}} })
	if err != nil || state != Applied {
		t.Fatalf("clear anthropic default auth = %s, %v", state, err)
	}
	beforeHits := hitCount.Load()
	if res := send("/v1/messages"); res.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 after clearing anthropic default auth, got %d %s", res.Code, res.Body)
	}
	if hitCount.Load() != beforeHits {
		t.Fatal("cleared inherited default auth still reached upstream")
	}
	if res := send("/v1/responses"); res.Code != http.StatusOK {
		t.Fatalf("openai broke when anthropic default auth cleared: %d %s", res.Code, res.Body)
	}
}

func TestDefaultAuthGranularBatchPublicationIsolation(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "default_auth_batch.db")
	store, err := database.Open(ctx, database.Config{SQLitePath: path}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Initialize(ctx, "fixture", []byte("fixture password")); err != nil {
		t.Fatal(err)
	}

	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, _ = io.WriteString(w, req.URL.Path+"|auth="+req.Header.Get("Authorization")+"|xkey="+req.Header.Get("X-Api-Key"))
	}))
	defer provider.Close()

	messagesEp := database.NativeEndpoint{Version: "v1", Operation: database.OperationMessages}
	responsesEp := database.NativeEndpoint{Version: "v1", Operation: database.OperationResponses}
	bearer := database.UpstreamAuth{Mode: database.UpstreamAuthBearer}
	xApiKey := database.UpstreamAuth{Mode: database.UpstreamAuthHeader, HeaderName: "x-api-key"}

	shared, err := store.CreateUpstream(ctx, database.UpstreamConfig{
		DefaultBaseURL: &provider.URL,
		Connections: map[database.NativeInterface]database.UpstreamConnection{
			database.NativeAnthropic: {
				DefaultAuthentication: &xApiKey,
				Endpoints:             map[database.NativeEndpoint]string{messagesEp: "/messages"},
			},
			database.NativeOpenAI: {
				DefaultAuthentication: &bearer,
				Endpoints:             map[database.NativeEndpoint]string{responsesEp: "/responses"},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	other, err := store.CreateUpstream(ctx, database.UpstreamConfig{
		Connections: map[database.NativeInterface]database.UpstreamConnection{
			database.NativeAnthropic: {BaseURL: provider.URL, Endpoints: map[database.NativeEndpoint]string{messagesEp: "/other"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	makeCred := func(up int64, auth map[database.NativeInterface]database.UpstreamAuth) int64 {
		t.Helper()
		id, err := store.CreateUpstreamCredential(ctx, database.NewUpstreamCredential{
			UpstreamID: up, Material: "tok", Authentication: auth,
		})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	credInheritAnthropic := makeCred(shared, map[database.NativeInterface]database.UpstreamAuth{database.NativeAnthropic: {Mode: database.UpstreamAuthInherit}})
	credOverrideOpenAI := makeCred(shared, map[database.NativeInterface]database.UpstreamAuth{database.NativeOpenAI: bearer})
	credOverrideAnthropic := makeCred(shared, map[database.NativeInterface]database.UpstreamAuth{database.NativeAnthropic: {Mode: database.UpstreamAuthHeader, HeaderName: "X-Override"}})
	credOther := makeCred(other, map[database.NativeInterface]database.UpstreamAuth{database.NativeAnthropic: bearer})

	makeProfile := func(upstreams, creds []int64) (int64, string) {
		t.Helper()
		exact := func(ids []int64) database.NewTargetRange {
			return database.NewTargetRange{AllowMode: database.TargetAllowMatching, Allow: []database.TargetConditionInput{
				{ObjectMode: database.TargetObjectIDs, ObjectIDs: ids},
			}}
		}
		id, err := store.CreateRequestProfile(ctx, database.NewRequestProfile{
			TargetSelection:        &database.NewTargetSelection{Upstream: exact(upstreams), Credential: exact(creds)},
			NativePassthroughMode: database.NativePassthroughAny,
		})
		if err != nil {
			t.Fatal(err)
		}
		_, key, err := store.CreateGatewayKey(ctx, database.NewGatewayKey{RequestProfileID: id})
		if err != nil {
			t.Fatal(err)
		}
		return id, key
	}

	inheritProfileID, inheritKey := makeProfile([]int64{shared}, []int64{credInheritAnthropic})
	brokenOpenAIProfileID, openaiKey := makeProfile([]int64{shared, other}, []int64{credOverrideOpenAI, credOther})
	overrideAnthropicProfileID, _ := makeProfile([]int64{shared}, []int64{credOverrideAnthropic})

	runtime := NewRuntime(store)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	_, overridePlanBefore, err := runtime.pin(inheritKey)
	if err != nil || overridePlanBefore == nil {
		t.Fatal(err)
	}
	runtime.mu.Lock()
	overrideRevBefore := runtime.profiles[overrideAnthropicProfileID].revision
	runtime.mu.Unlock()

	call := func(key, ep, want string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, ep, strings.NewReader(`{"model":"wire"}`))
		req.Header.Set("Authorization", "Bearer "+key)
		rec := httptest.NewRecorder()
		runtime.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Body.String() != want {
			t.Fatalf("%s returned %d %s, want %s", ep, rec.Code, rec.Body, want)
		}
	}
	call(inheritKey, "/v1/messages", "/messages|auth=|xkey=tok")
	call(openaiKey, "/v1/responses", "/responses|auth=Bearer tok|xkey=")

	// Corrupt `other` so brokenOpenAIProfileID fails compilation, while NOT inheriting anthropic on `shared`.
	direct, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer direct.Close()
	if _, err := direct.ExecContext(ctx, "UPDATE relay_upstream_connections SET base_url = 'invalid' WHERE upstream_id = ?", other); err != nil {
		t.Fatal(err)
	}

	// Edit `shared` anthropic default auth from x-api-key to bearer.
	// Must publish cleanly to inheritProfileID, NOT be blocked by brokenOpenAIProfileID,
	// and NOT change overrideAnthropicProfileID's revision!
	_, marks, err := store.GetUpstreamForEdit(ctx, shared)
	if err != nil {
		t.Fatal(err)
	}
	state, err := runtime.Change(ctx, func() error {
		return store.UpdateUpstream(ctx, shared, database.UpstreamEdit{
			Connections: map[database.NativeInterface]database.UpstreamConnectionEdit{
				database.NativeAnthropic: {
					DefaultAuthentication: &database.FieldEdit[*database.UpstreamAuth]{
						Baseline: marks.Connections[database.NativeAnthropic].DefaultAuthentication,
						Value:    &bearer,
					},
				},
			},
		})
	}, func() []PublicationTarget { return []PublicationTarget{{Kind: "upstream", ID: shared}} })
	if err != nil || state != Applied {
		t.Fatalf("anthropic default auth edit = %s, %v; want Applied", state, err)
	}
	runtime.mu.Lock()
	inheritFailed := runtime.failed[inheritProfileID]
	brokenFailed := runtime.failed[brokenOpenAIProfileID]
	overrideRevAfter := runtime.profiles[overrideAnthropicProfileID].revision
	runtime.mu.Unlock()
	if inheritFailed || !brokenFailed {
		t.Fatalf("unexpected failed map: inherit=%v broken=%v", inheritFailed, brokenFailed)
	}
	if overrideRevAfter != overrideRevBefore {
		t.Fatalf("overriding anthropic profile revision changed from %s to %s on upstream default auth edit", overrideRevBefore, overrideRevAfter)
	}
	call(inheritKey, "/v1/messages", "/messages|auth=Bearer tok|xkey=")
	call(openaiKey, "/v1/responses", "/responses|auth=Bearer tok|xkey=")
}

func TestDefaultAuthChangeInvalidatesCooldownAndCatalogStatus(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "default_auth_invalidation.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Initialize(ctx, "fixture", []byte("fixture password")); err != nil {
		t.Fatal(err)
	}

	var return429 atomic.Bool
	return429.Store(true)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"data":[{"id":"m1"}],"has_more":false}`)
			return
		}
		if return429.Load() {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"auth":"`+req.Header.Get("Authorization")+`"}`)
	}))
	defer provider.Close()

	xApiKey := database.UpstreamAuth{Mode: database.UpstreamAuthHeader, HeaderName: "x-api-key"}
	bearer := database.UpstreamAuth{Mode: database.UpstreamAuthBearer}
	messagesEp := database.NativeEndpoint{Version: "v1", Operation: database.OperationMessages}

	ids, key, err := store.CreateMinimalAccess(ctx, database.NewMinimalAccess{
		Upstream: database.UpstreamConfig{
			DefaultBaseURL: &provider.URL,
			RuntimeSettings: database.UpstreamRuntime{
				CooldownMilliseconds: 60_000,
				CooldownStatuses:     []int{429},
			},
			Connections: map[database.NativeInterface]database.UpstreamConnection{
				database.NativeAnthropic: {
					DefaultAuthentication: &xApiKey,
					Endpoints:             map[database.NativeEndpoint]string{messagesEp: "/v1/messages"},
				},
			},
		},
		Credential: database.NewMinimalAccessCredential{
			Material:       "tok-1",
			Authentication: map[database.NativeInterface]database.UpstreamAuth{database.NativeAnthropic: {Mode: database.UpstreamAuthInherit}},
			ModelAccess: map[database.NativeInterface]database.ModelAccess{
				database.NativeAnthropic: {
					Mode:          database.ModelAccessDiscovery,
					CatalogFilter: &database.CatalogFilter{Mode: "all"},
				},
			},
		},
		NativePassthroughMode: database.NativePassthroughAny,
	})
	if err != nil {
		t.Fatal(err)
	}

	runtime := NewRuntime(store)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}

	// 1. Refresh catalog -> status becomes "current" and snapshot is saved.
	if _, state, err := runtime.FetchUpstreamCatalog(ctx, ids.UpstreamCredentialID, database.NativeAnthropic, true); err != nil || state != Applied {
		t.Fatalf("fetch catalog = %s, %v", state, err)
	}
	if status := runtime.CredentialCatalogStatus(ids.UpstreamCredentialID, database.NativeAnthropic); status.State != "current" {
		t.Fatalf("catalog status before edit = %+v, want current", status)
	}

	// 2. Trigger 429 cooldown.
	send := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"m1"}`))
		req.Header.Set("Authorization", "Bearer "+key)
		rec := httptest.NewRecorder()
		runtime.ServeHTTP(rec, req)
		return rec
	}
	if res := send(); res.Code != http.StatusTooManyRequests {
		t.Fatalf("first call = %d, want 429", res.Code)
	}
	return429.Store(false)
	// Next call is blocked by active cooldown -> 503.
	if res := send(); res.Code != http.StatusServiceUnavailable {
		t.Fatalf("cooled call = %d, want 503", res.Code)
	}

	// 3. Edit upstream anthropic default_authentication to bearer.
	// Cooldown AND catalog status MUST be invalidated automatically, while saved snapshot remains.
	_, marks, err := store.GetUpstreamForEdit(ctx, ids.UpstreamID)
	if err != nil {
		t.Fatal(err)
	}
	state, err := runtime.Change(ctx, func() error {
		return store.UpdateUpstream(ctx, ids.UpstreamID, database.UpstreamEdit{
			Connections: map[database.NativeInterface]database.UpstreamConnectionEdit{
				database.NativeAnthropic: {
					DefaultAuthentication: &database.FieldEdit[*database.UpstreamAuth]{
						Baseline: marks.Connections[database.NativeAnthropic].DefaultAuthentication,
						Value:    &bearer,
					},
				},
			},
		})
	}, func() []PublicationTarget { return []PublicationTarget{{Kind: "upstream", ID: ids.UpstreamID}} })
	if err != nil || state != Applied {
		t.Fatalf("change default auth = %s, %v", state, err)
	}

	// Cooldown cleared -> call succeeds immediately with new Bearer header!
	if res := send(); res.Code != http.StatusOK || res.Body.String() != `{"auth":"Bearer tok-1"}` {
		t.Fatalf("post-edit call = %d %s, want 200 with Bearer tok-1", res.Code, res.Body)
	}
	// Catalog status invalidated to "unknown", snapshot still preserved.
	if status := runtime.CredentialCatalogStatus(ids.UpstreamCredentialID, database.NativeAnthropic); status.State != "unknown" {
		t.Fatalf("catalog status after default auth edit = %+v, want unknown", status)
	}
	savedModels, err := store.ReadUpstreamCatalogModels(ctx, ids.UpstreamCredentialID, database.NativeAnthropic)
	if err != nil || savedModels.State != "available" || len(savedModels.Models) != 1 || savedModels.Models[0] != "m1" {
		t.Fatalf("saved catalog snapshot after default auth edit = %+v, %v", savedModels, err)
	}
}
