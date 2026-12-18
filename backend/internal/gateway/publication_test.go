package gateway

import (
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"relay-leaf/backend/internal/database"
)

func TestColdStartServesIndependentProfileWithInvalidTarget(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "cold.db")
	store, err := database.Open(ctx, database.Config{SQLitePath: path}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Initialize(ctx, "fixture", []byte("fixture password")); err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, _ = io.WriteString(w, `{"model":"wire"}`)
	}))
	defer upstream.Close()
	createPair := func() (database.MinimalAccessIDs, string) {
		t.Helper()
		ids, material, err := store.CreateMinimalAccess(ctx, database.NewMinimalAccess{
			Upstream: database.UpstreamConfig{Connections: map[database.NativeInterface]database.UpstreamConnection{
				database.NativeAnthropic: {BaseURL: upstream.URL, Endpoints: map[database.NativeEndpoint]string{{Version: "v1", Operation: database.OperationMessages}: "/messages"}},
			}},
			Credential: database.NewMinimalAccessCredential{Material: "fixture-token", Authentication: map[database.NativeInterface]database.UpstreamAuth{
				database.NativeAnthropic: {Mode: database.UpstreamAuthBearer},
			}, ModelAccess: map[database.NativeInterface]database.ModelAccess{database.NativeAnthropic: {Mode: database.ModelAccessDiscovery}}},
			NativePassthroughMode: database.NativePassthroughAny,
		})
		if err != nil {
			t.Fatal(err)
		}
		return ids, material
	}
	goodIDs, goodKey := createPair()
	brokenIDs, brokenKey := createPair()
	prior := NewRuntime(store)
	if err := prior.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	direct, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer direct.Close()
	if _, err := direct.ExecContext(ctx, "UPDATE relay_upstream_connections SET base_url = 'invalid' WHERE upstream_id = ?", brokenIDs.UpstreamID); err != nil {
		t.Fatal(err)
	}
	call := func(runtime *Runtime, key string, want int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"wire"}`))
		req.Header.Set("Authorization", "Bearer "+key)
		result := httptest.NewRecorder()
		runtime.ServeHTTP(result, req)
		if result.Code != want {
			t.Fatalf("status %d want %d: %s", result.Code, want, result.Body)
		}
	}
	cold := NewRuntime(store)
	if err := cold.Refresh(ctx); err != nil {
		t.Fatalf("cold start: %v", err)
	}
	call(cold, goodKey, http.StatusOK)
	call(cold, brokenKey, http.StatusServiceUnavailable)
	changeProfile := func(id int64, routing database.Routing) ApplyState {
		t.Helper()
		_, baseline, err := store.GetRequestProfileForEdit(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		result, err := cold.Change(ctx, func() error {
			_, err := store.UpdateRequestProfile(ctx, id, database.RequestProfileEdit{
				Routing: &database.FieldEdit[database.Routing]{Baseline: baseline.Routing, Value: routing},
			})
			return err
		}, func() []PublicationTarget { return []PublicationTarget{{Kind: "profile", ID: id}} })
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	if state := changeProfile(goodIDs.RequestProfileID, database.Routing{MaxAttempts: 1}); state != Applied {
		t.Fatalf("unrelated profile edit returned %s", state)
	}
	if _, profile, err := cold.pin(goodKey); err != nil || profile.routing.AttemptLimit() != 1 {
		t.Fatal("successful edit did not replace the independent runtime profile")
	}
	if state := changeProfile(brokenIDs.RequestProfileID, database.Routing{MaxAttempts: 2}); state != Failed {
		t.Fatalf("unavailable profile edit returned %s", state)
	}
	if err := prior.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	call(prior, goodKey, http.StatusOK)
	call(prior, brokenKey, http.StatusOK)
	if _, err := direct.ExecContext(ctx, "UPDATE relay_upstreams SET enabled = FALSE, restriction_generation = restriction_generation + 1 WHERE id = ?", brokenIDs.UpstreamID); err != nil {
		t.Fatal(err)
	}
	if err := prior.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	call(prior, brokenKey, http.StatusServiceUnavailable)
}

func TestFailedPublicationPreservesRelatedActivePlans(t *testing.T) {
	current := map[int64]*plan{
		1: {dependencies: map[string]string{"shared": "old", "transitive": "old"}},
		2: {dependencies: map[string]string{"shared": "old"}},
		3: {dependencies: map[string]string{"transitive": "old"}},
		5: {dependencies: map[string]string{"shared": "old"}},
	}
	candidates := map[int64]*plan{
		1: {dependencies: map[string]string{"shared": "new", "transitive": "new"}},
		2: {dependencies: map[string]string{"shared": "new"}},
		3: {dependencies: map[string]string{"transitive": "new"}},
		4: {dependencies: map[string]string{"unrelated": "new"}},
		5: {dependencies: map[string]string{"unrelated": "new"}},
	}
	failed := map[int64]bool{2: true}
	holdFailedBatches(current, candidates, failed, map[string]string{"shared": "new", "transitive": "new", "unrelated": "new"})
	for _, id := range []int64{1, 2, 3, 5} {
		if !failed[id] {
			t.Fatalf("profile %d was cleared to switch despite a failed related plan", id)
		}
	}
	if failed[4] {
		t.Fatal("an unrelated first-use plan was blocked")
	}
	failed = map[int64]bool{2: true}
	holdFailedBatches(nil, candidates, failed, map[string]string{"shared": "new", "transitive": "new"})
	if len(failed) != 1 {
		t.Fatal("a cold-start failure blocked independent preparation")
	}
}

func TestDefaultAddressPublishesIndependentlyOfUnrelatedOverride(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "address.db")
	store, err := database.Open(ctx, database.Config{SQLitePath: path}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Initialize(ctx, "fixture", []byte("fixture password")); err != nil {
		t.Fatal(err)
	}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, _ = io.WriteString(w, req.URL.Path)
	}))
	defer provider.Close()
	messagesEp := database.NativeEndpoint{Version: "v1", Operation: database.OperationMessages}
	responsesEp := database.NativeEndpoint{Version: "v1", Operation: database.OperationResponses}
	base := provider.URL + "/old"
	messages := database.NativeAnthropic
	responses := database.NativeOpenAI
	shared, err := store.CreateUpstream(ctx, database.UpstreamConfig{
		DefaultBaseURL: &base,
		Connections: map[database.NativeInterface]database.UpstreamConnection{
			messages:  {Endpoints: map[database.NativeEndpoint]string{messagesEp: "/messages"}},
			responses: {BaseURL: provider.URL + "/override", Endpoints: map[database.NativeEndpoint]string{responsesEp: "/responses"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	other, err := store.CreateUpstream(ctx, database.UpstreamConfig{
		Connections: map[database.NativeInterface]database.UpstreamConnection{
			messages: {BaseURL: provider.URL, Endpoints: map[database.NativeEndpoint]string{messagesEp: "/other"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	credential := func(upstream int64, native database.NativeInterface) int64 {
		t.Helper()
		id, err := store.CreateUpstreamCredential(ctx, database.NewUpstreamCredential{
			UpstreamID: upstream, Material: "fixture-token",
			Authentication: map[database.NativeInterface]database.UpstreamAuth{native: {Mode: database.UpstreamAuthBearer}},
			ModelAccess:    map[database.NativeInterface]database.ModelAccess{native: {Mode: database.ModelAccessDiscovery}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	makeProfile := func(upstreams, credentials []int64) (int64, string) {
		t.Helper()
		exact := func(ids []int64) database.NewTargetRange {
			return database.NewTargetRange{AllowMode: database.TargetAllowMatching, Allow: []database.TargetConditionInput{
				{ObjectMode: database.TargetObjectIDs, ObjectIDs: ids},
			}}
		}
		id, err := store.CreateRequestProfile(ctx, database.NewRequestProfile{
			TargetSelection:        &database.NewTargetSelection{Upstream: exact(upstreams), Credential: exact(credentials)},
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
	firstID, firstKey := makeProfile([]int64{shared}, []int64{credential(shared, messages)})
	secondID, secondKey := makeProfile([]int64{shared, other}, []int64{credential(shared, responses), credential(other, messages)})
	runtime := NewRuntime(store)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	call := func(key, endpoint, want string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, endpoint, strings.NewReader(`{"model":"wire"}`))
		req.Header.Set("Authorization", "Bearer "+key)
		result := httptest.NewRecorder()
		runtime.ServeHTTP(result, req)
		if result.Code != http.StatusOK || result.Body.String() != want {
			t.Fatalf("%s returned %d %s, want %s", endpoint, result.Code, result.Body, want)
		}
	}
	call(firstKey, "/v1/messages", "/old/messages")
	call(secondKey, "/v1/responses", "/override/responses")
	direct, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer direct.Close()
	if _, err := direct.ExecContext(ctx, "UPDATE relay_upstream_connections SET base_url = 'invalid' WHERE upstream_id = ?", other); err != nil {
		t.Fatal(err)
	}
	_, marks, err := store.GetUpstreamForEdit(ctx, shared)
	if err != nil {
		t.Fatal(err)
	}
	next := provider.URL + "/new"
	state, err := runtime.Change(ctx, func() error {
		return store.UpdateUpstream(ctx, shared, database.UpstreamEdit{
			DefaultBaseURL: &database.FieldEdit[*string]{Baseline: marks.DefaultBaseURL, Value: &next},
		})
	}, func() []PublicationTarget { return []PublicationTarget{{Kind: "upstream", ID: shared}} })
	if err != nil || state != Applied {
		t.Errorf("default address edit returned %s, %v", state, err)
	}
	if runtime.failed[firstID] || !runtime.failed[secondID] {
		t.Errorf("independent branches were not isolated: %v", runtime.failed)
	}
	call(firstKey, "/v1/messages", "/new/messages")
	call(secondKey, "/v1/responses", "/override/responses")
}

func TestPinnedConfigurationSurvivesPublication(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "pin.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Initialize(ctx, "fixture", []byte("fixture password")); err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, _ = w.Write([]byte(req.URL.Path + " " + req.Header.Get("Authorization")))
	}))
	defer upstream.Close()
	ids, secret, err := store.CreateMinimalAccess(ctx, database.NewMinimalAccess{
		Upstream: database.UpstreamConfig{DefaultBaseURL: &upstream.URL, Connections: map[database.NativeInterface]database.UpstreamConnection{
			database.NativeAnthropic: {Endpoints: map[database.NativeEndpoint]string{{Version: "v1", Operation: database.OperationMessages}: "/messages"}},
		}},
		Credential: database.NewMinimalAccessCredential{Material: "old-token", Authentication: map[database.NativeInterface]database.UpstreamAuth{
			database.NativeAnthropic: {Mode: database.UpstreamAuthBearer},
		}}, NativePassthroughMode: database.NativePassthroughAny,
	})
	if err != nil {
		t.Fatal(err)
	}
	runtime := NewRuntime(store)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	ready, proceed, done := make(chan struct{}), make(chan struct{}), make(chan string, 1)
	go func() {
		key, old, err := runtime.pin(secret)
		close(ready)
		<-proceed
		if err != nil {
			done <- err.Error()
			return
		}
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		op, _ := identifyOperation(req)
		outbound, err := createOutbound(req, nil, op, nil, old.targets[0], "wire")
		if err != nil {
			done <- err.Error()
			return
		}
		response := httptest.NewRecorder()
		runtime.send(response, req, key, old.targets[0], outbound, false, nil, responsePolicy{}, nil, database.Routing{}, nil, continuationContext{})
		done <- response.Body.String()
	}()
	<-ready
	_, upstreamMarks, err := store.GetUpstreamForEdit(ctx, ids.UpstreamID)
	if err != nil {
		close(proceed)
		t.Fatal(err)
	}
	newBase := upstream.URL + "/new"
	state, err := runtime.Change(ctx, func() error {
		return store.UpdateUpstream(ctx, ids.UpstreamID, database.UpstreamEdit{
			DefaultBaseURL: &database.FieldEdit[*string]{Baseline: upstreamMarks.DefaultBaseURL, Value: &newBase},
		})
	}, func() []PublicationTarget {
		return []PublicationTarget{{Kind: "upstream", ID: ids.UpstreamID}}
	})
	if err != nil || state != Applied {
		close(proceed)
		t.Fatalf("change inherited address %s %v", state, err)
	}
	_, marks, err := store.GetUpstreamCredentialForEdit(ctx, ids.UpstreamCredentialID)
	if err != nil {
		close(proceed)
		t.Fatal(err)
	}
	state, err = runtime.Change(ctx, func() error {
		return store.UpdateUpstreamCredential(ctx, ids.UpstreamCredentialID, database.UpstreamCredentialEdit{Material: &database.FieldEdit[string]{Baseline: marks.Material, Value: "new-token"}})
	}, func() []PublicationTarget {
		return []PublicationTarget{{Kind: "credential", ID: ids.UpstreamCredentialID}}
	})
	close(proceed)
	if err != nil || state != Applied {
		t.Fatalf("rotate material %s %v", state, err)
	}
	if got := <-done; got != "/messages Bearer old-token" {
		t.Fatalf("pinned request sent %q", got)
	}
	key, fresh, err := runtime.pin(secret)
	if err != nil || fresh.targets[0].credential.Material != "new-token" {
		t.Fatal("fresh request did not pin the new material")
	}
	if got := fresh.targets[0].upstream.Connections[database.NativeAnthropic].BaseURL; got != newBase {
		t.Fatalf("fresh request pinned %q, want %q", got, newBase)
	}
	if _, _, err := runtime.SetRestriction(ctx, database.Restriction{Kind: database.RestrictKey, ID: key.ID}, false, false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runtime.begin(ctx, key, fresh.targets[0], operation{}, "wire"); err != ErrRestricted {
		t.Fatal("pinned request escaped key revocation")
	}
}
