package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"relay-leaf/backend/internal/database"
	"strings"
	"testing"
)

func TestResponsesBindingSurvivesRestart(t *testing.T) {
	ctx := t.Context()
	config := database.Config{SQLitePath: filepath.Join(t.TempDir(), "relay.db")}
	store, err := database.Open(ctx, config, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Initialize(ctx, "fixture", []byte("fixture password")); err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"tracked-response","model":"wire"}`)
	}))
	defer upstream.Close()
	ids, material, err := store.CreateMinimalAccess(ctx, database.NewMinimalAccess{
		Upstream: database.UpstreamConfig{Connections: map[database.NativeInterface]database.UpstreamConnection{
			database.NativeOpenAI: {BaseURL: upstream.URL, Endpoints: map[database.NativeEndpoint]string{{Version: "v1", Operation: database.OperationResponses}: "/responses"}},
		}},
		Credential: database.NewMinimalAccessCredential{Material: "upstream-token",
			Authentication: map[database.NativeInterface]database.UpstreamAuth{database.NativeOpenAI: {Mode: database.UpstreamAuthBearer}},
			ModelAccess:    map[database.NativeInterface]database.ModelAccess{database.NativeOpenAI: {Mode: database.ModelAccessDiscovery}},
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
		Value: database.Routing{TrackResponses: true}}}); err != nil {
		t.Fatal(err)
	}

	call := func(runtime *Runtime, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+material)
		out := httptest.NewRecorder()
		runtime.ServeHTTP(out, req)
		return out
	}
	runtime := NewRuntime(store)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	first := call(runtime, `{"model":"wire"}`)
	if first.Code != 200 || !strings.Contains(first.Body.String(), `"id":"tracked-response"`) {
		t.Fatalf("first: %d %s", first.Code, first.Body)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = database.Open(ctx, config, database.ReadWrite)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	runtime = NewRuntime(store)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	continued := call(runtime, `{"model":"wire","previous_response_id":"tracked-response"}`)
	if continued.Code != 200 {
		t.Fatalf("continued: %d %s", continued.Code, continued.Body)
	}
	unknown := call(runtime, `{"model":"wire","previous_response_id":"unknown"}`)
	if unknown.Code != 503 {
		t.Fatalf("unknown: %d %s", unknown.Code, unknown.Body)
	}
}

func TestVerifiedResponseBindingSurvivesDatabaseOutage(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "verified.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Initialize(ctx, "fixture", []byte("fixture password")); err != nil {
		t.Fatal(err)
	}
	runtime := NewRuntime(store)
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	selected := target{upstream: database.Upstream{ID: 1}, credential: database.ExecutionCredential{UpstreamCredential: database.UpstreamCredential{
		ID: 2, ModelAccess: map[database.NativeInterface]database.ModelAccess{database.NativeOpenAI: {ResponseScope: "team"}},
	}}}
	other := selected
	other.credential.ID = 3
	binding := responseBinding(req, selected)
	if !binding.SameAccess(responseBinding(req, other)) {
		t.Fatal("explicit shared scope did not match")
	}
	other.upstream.ID = 4
	if binding.SameAccess(responseBinding(req, other)) {
		t.Fatal("shared scope crossed upstreams")
	}
	if _, err := runtime.persistResponseID(ctx, 1, binding, "response", map[database.ResponseAccess]bool{binding.Access(): true}); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	bound, err := runtime.responseBindings(ctx, 1, "response")
	if err != nil || len(bound) != 1 || !bound[0].SameAccess(binding) {
		t.Fatalf("could not retain verified reference during outage: %v %v", bound, err)
	}
	if _, err := runtime.responseBindings(ctx, 2, "response"); err == nil {
		t.Fatal("unverified caller bypassed the database outage")
	}
}
