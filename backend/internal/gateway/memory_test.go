package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/policy"
	"relay-leaf/backend/internal/recovery"
	"relay-leaf/backend/internal/sessionkey"
)

func TestRecoveryMemoryThroughGateway(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "memory.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Initialize(ctx, "fixture", []byte("fixture password")); err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, _ = io.WriteString(w, req.Header.Get("X-Retained"))
	}))
	defer upstream.Close()
	script := `def prepare_request(ctx):
    value = "first" if ctx.memory == None else ctx.memory["value"]
    return {"headers":{"X-Retained":[value]},"memory":{"action":"write","scope":"independent","evidence":"written","data":{"value":"retained"}}}

def response_headers(ctx):
    return {"confirm_memory":ctx.pending_memory != None}
`
	policyID, err := store.CreatePolicy(ctx, database.PolicyInput{Source: script})
	if err != nil {
		t.Fatal(err)
	}
	policyName := strconv.FormatInt(policyID, 10)
	ids, secret, err := store.CreateMinimalAccess(ctx, database.NewMinimalAccess{
		Upstream: database.UpstreamConfig{PolicyBindings: []database.PolicyBinding{{PolicyID: policyName, Enabled: true, RecoveryMemory: true}}, Connections: map[database.NativeInterface]database.UpstreamConnection{
			database.NativeAnthropic: {BaseURL: upstream.URL, Endpoints: map[database.NativeEndpoint]string{{Version: "v1", Operation: database.OperationMessages}: "/messages"}},
		}},
		Credential: database.NewMinimalAccessCredential{Material: "test token",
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
		Value: database.Routing{SessionSources: []sessionkey.Source{{ID: "session", Kind: sessionkey.Header, Name: "X-Session"}}}}}); err != nil {
		t.Fatal(err)
	}
	runtime := NewRuntime(store)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct{ session, want string }{{"thread", "first"}, {"thread", "retained"}, {"other", "first"}} {
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"wire"}`))
		req.Header.Set("Authorization", "Bearer "+secret)
		req.Header.Set("X-Session", step.session)
		result := httptest.NewRecorder()
		runtime.ServeHTTP(result, req)
		if result.Code != 200 || result.Body.String() != step.want {
			t.Fatalf("session %s returned %d %s, want %s", step.session, result.Code, result.Body, step.want)
		}
	}
}

func TestResponseMemoryReadPreservesProposalBaseline(t *testing.T) {
	storage := recovery.New()
	active := attachment("upstream", 1, "2", "version", true, 1)
	active.stage = storage.Activate(map[recovery.Attachment]string{active.owner: active.content})[active.owner]
	scope := recovery.Scope{CallerID: 1, Source: "source", Session: "session", Operation: "openai/responses"}
	memory := &policyMemory{store: storage, scope: scope, attachments: []policyAttachment{active}, slots: make([]memorySlot, 1)}
	var input policy.Input
	slot := memory.input(0, &input)
	slot.propose(&policy.MemoryProposal{Action: "write", Scope: "independent", Evidence: "written", Data: []byte(`"stale"`)}, true)
	updated := storage.Adopt(recovery.Proposal{Snapshot: storage.Read(active.stage, scope, time.Now()), Attempt: "other", Evidence: "written", Data: []byte(`"fresh"`)}, recovery.Evidence{Attempt: "other", Written: true}, time.Now())
	if !updated {
		t.Fatal("concurrent update could not take effect")
	}
	input = policy.Input{}
	memory.responseInput(0, &input)
	if string(input.Memory) != `"fresh"` || input.PendingMemory == nil || string(input.PendingMemory.Data) != `"stale"` {
		t.Fatalf("unexpected response memory view: %s, %+v", input.Memory, input.PendingMemory)
	}
	memory.adopt("stale", true, true)
	if got := storage.Read(active.stage, scope, time.Now()); string(got.Data) != `"fresh"` {
		t.Fatalf("old proposal overwrote current memory: %s", got.Data)
	}
}
