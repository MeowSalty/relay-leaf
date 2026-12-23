package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/sessionkey"
)

func TestResponseSourcesUseCurrentLegalCandidates(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "sources.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err := store.Initialize(ctx, "fixture", []byte("fixture password")); err != nil {
		t.Fatal(err)
	}
	calls := [2]atomic.Int32{}
	native := database.NativeOpenAI
	start := func(index int, model string) database.MinimalAccessIDs {
		t.Helper()
		source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			calls[index].Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"shared-response-id","source":"`+model+`"}`)
		}))
		t.Cleanup(source.Close)
		ids, _, err := store.CreateMinimalAccess(ctx, database.NewMinimalAccess{
			Upstream: database.UpstreamConfig{Connections: map[database.NativeInterface]database.UpstreamConnection{
				native: {BaseURL: source.URL, Endpoints: map[database.NativeEndpoint]string{{Version: "v1", Operation: database.OperationResponses}: "/responses"}},
			}},
			Credential: database.NewMinimalAccessCredential{Material: "upstream-token",
				Authentication: map[database.NativeInterface]database.UpstreamAuth{native: {Mode: database.UpstreamAuthBearer}},
				ModelAccess: map[database.NativeInterface]database.ModelAccess{
					native: {Models: []string{model, "either"}},
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		return ids
	}
	first, second := start(0, "first-model"), start(1, "second-model")
	for _, model := range []string{"first-model", "second-model", "either"} {
		_, err := store.CreatePublicModel(ctx, database.NewPublicModel{RequestName: model,
			Rules: []database.NewModelRule{{ModelMatch: database.ModelMatch{Mode: "exact", Pattern: model}, Enabled: new(true)}}})
		if err != nil {
			t.Fatal(err)
		}
	}
	routing := database.Routing{TrackResponses: true, Selection: "priority",
		SessionSources:     []sessionkey.Source{{ID: "session", Kind: sessionkey.Header, Name: "X-Session"}},
		UpstreamPriorities: map[int64]int{first.UpstreamID: 1, second.UpstreamID: 0}}
	profileID, err := store.CreateRequestProfile(ctx, database.NewRequestProfile{NativePassthroughMode: database.NativePassthroughAny,
		TargetSelection: &database.NewTargetSelection{}, Routing: routing})
	if err != nil {
		t.Fatal(err)
	}
	_, material, err := store.CreateGatewayKey(ctx, database.NewGatewayKey{RequestProfileID: profileID})
	if err != nil {
		t.Fatal(err)
	}
	_, otherCaller, err := store.CreateGatewayKey(ctx, database.NewGatewayKey{RequestProfileID: profileID})
	if err != nil {
		t.Fatal(err)
	}
	runtime := NewRuntime(store)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	call := func(token, model, project string, continueResponse bool) *httptest.ResponseRecorder {
		t.Helper()
		body := `{"model":"` + model + `"}`
		if continueResponse {
			body = `{"model":"` + model + `","previous_response_id":"shared-response-id"}`
		}
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("OpenAI-Project", project)
		req.Header.Set("X-Session", "same-session")
		out := httptest.NewRecorder()
		runtime.ServeHTTP(out, req)
		return out
	}
	assert := func(result *httptest.ResponseRecorder, status int, contains string) {
		t.Helper()
		if result.Code != status || !strings.Contains(result.Body.String(), contains) {
			t.Fatalf("status/body: %d %s, want %d containing %q", result.Code, result.Body, status, contains)
		}
	}
	assert(call(material, "second-model", "project", false), 200, `"source":"second-model"`)
	assert(call(material, "either", "project", false), 502, "continuation_unavailable")
	if calls[0].Load() != 1 || calls[1].Load() != 1 {
		t.Fatal("first-ID collision check did not run on the actual selected source")
	}
	assert(call(material, "first-model", "project", false), 200, `"source":"first-model"`)
	assert(call(material, "first-model", "project", true), 200, `"source":"first-model"`)
	assert(call(material, "second-model", "project", true), 200, `"source":"second-model"`)
	assert(call(material, "either", "project", true), 503, "continuation_unavailable")
	assert(call(material, "second-model", "other-project", true), 503, "continuation_unavailable")
	assert(call(otherCaller, "second-model", "project", true), 503, "continuation_unavailable")
	if calls[0].Load() != 3 || calls[1].Load() != 2 {
		t.Fatal("an ambiguous or unrelated reference reached an upstream")
	}
	if _, _, err := runtime.SetRestriction(ctx, database.Restriction{Kind: database.RestrictCredential, ID: first.UpstreamCredentialID}, false, false); err != nil {
		t.Fatal(err)
	}
	assert(call(material, "either", "project", true), 200, `"source":"second-model"`)
	assert(call(material, "first-model", "project", true), 503, "continuation_unavailable")
}
