package gateway

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/policy"
)

func TestStreamBufferOverflow(t *testing.T) {
	const raw = "event: payload\ndata: {\"long\":\"0123456789\"}\n\n"
	for _, allow := range []bool{false, true} {
		response := &http.Response{Header: make(http.Header), Body: io.NopCloser(strings.NewReader(raw))}
		host := responsePolicy{}
		ctx, cancel := context.WithCancel(t.Context())
		_, err := host.prepareStream(ctx, cancel, response, &policy.Result{Buffer: &policy.BufferRequest{MaxBytes: 12, AllowPassthrough: allow}}, database.Routing{}, false, time.Second, continuationContext{})
		cancel()
		if allow {
			body, readErr := io.ReadAll(response.Body)
			if err != nil || readErr != nil || string(body) != raw {
				t.Fatalf("passthrough %q, %v %v", body, err, readErr)
			}
		} else if err != errFrameTooLarge {
			t.Fatalf("required window: %v", err)
		}
	}
}

func TestStreamBufferTimeoutKeepsOriginalTransmission(t *testing.T) {
	input, producer := io.Pipe()
	defer producer.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	response := &http.Response{Header: make(http.Header), Body: input}
	host := responsePolicy{}
	decision := policy.Result{Continue: &policy.ContinuePlan{Action: policy.RetrySame}, Buffer: &policy.BufferRequest{MaxBytes: 128, AllowPassthrough: true}}
	next, err := host.prepareStream(ctx, cancel, response, &decision, database.Routing{}, false, time.Millisecond, continuationContext{})
	if err != nil || next != nil || ctx.Err() != nil || decision.Continue.Action != policy.Stop {
		t.Fatalf("timeout did not preserve live transmission: %v %v %v", next, err, ctx.Err())
	}
	const raw = "event: late\ndata: explicit\n\n"
	go func() { _, _ = io.WriteString(producer, raw); _ = producer.Close() }()
	defer response.Body.Close()
	actual, err := io.ReadAll(response.Body)
	if err != nil || string(actual) != raw {
		t.Fatalf("late stream %q %v", actual, err)
	}
}

func TestJSONResponseWindowTimeout(t *testing.T) {
	const raw = `{"id":"delayed"}`
	for _, allow := range []bool{false, true} {
		input, producer := io.Pipe()
		response := &http.Response{Header: make(http.Header), Body: input}
		body, available, err := readResponseWindow(response, &policy.BufferRequest{MaxBytes: 128, AllowPassthrough: allow}, time.Millisecond)
		if allow {
			if err != nil || available || body != nil {
				t.Fatalf("required passthrough after timeout: %q %v %v", body, available, err)
			}
			go func() { _, _ = io.WriteString(producer, raw); _ = producer.Close() }()
			actual, err := io.ReadAll(response.Body)
			if err != nil || string(actual) != raw {
				t.Fatalf("late response %q %v", actual, err)
			}
		} else if err != errStreamDecisionTimeout || available {
			t.Fatalf("required buffer did not stop: %v %v", available, err)
		}
		_ = response.Body.Close()
		_ = producer.Close()
	}
}

func TestStrictJSONResponseTimesOutBeforeCommit(t *testing.T) {
	input, producer := io.Pipe()
	defer producer.Close()
	response := &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: input}
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	result := httptest.NewRecorder()
	NewRuntime(nil).strictJSONResponse(result, req, response, database.ExecutionKey{}, target{}, responsePolicy{}, time.Millisecond)
	defer response.Body.Close()
	if result.Code != http.StatusBadGateway || !strings.Contains(result.Body.String(), "continuation_unavailable") {
		t.Fatalf("before-commit timeout returned %d %s", result.Code, result.Body)
	}
}

func TestHeaderContinueWaitsForDeclaredStreamWindow(t *testing.T) {
	program, err := policy.Compile("test.star", `def response_frame(ctx):
    data, err = ctx.json()
    if err == None and data.get("conflict") and ctx.continue_plan["action"] == "retry_same":
        return {"continue":{"action":"stop"}}
`)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	response := &http.Response{Header: make(http.Header), StatusCode: 200, Body: io.NopCloser(strings.NewReader("data: {\"first\":true}\n\ndata: {\"conflict\":true}\n\n"))}
	host := responsePolicy{programs: []*policy.Program{program}}
	decision := policy.Result{Continue: &policy.ContinuePlan{Action: policy.RetrySame}, Buffer: &policy.BufferRequest{MaxBytes: 512}}
	next, err := host.prepareStream(ctx, cancel, response, &decision, database.Routing{AllowRetries: true, AllowPossibleDuplicate: true}, false, time.Second, continuationContext{})
	defer response.Body.Close()
	if err == nil || next != nil {
		t.Fatalf("header intent ignored later frame conflict: %v %v", next, err)
	}
}

func TestStrictResponsesRechecksPolicyContextAndReference(t *testing.T) {
	program, err := policy.Compile("context.star", `def prepare_request(ctx):
    data, error = ctx.json()
    if data.get("rewrite"):
        return {"body":{"json":{"model":"wire","background":True}}}
    return {"headers":{"OpenAI-Project":["new-project"]}}
`)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "context.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Initialize(ctx, "fixture", []byte("fixture password")); err != nil {
		t.Fatal(err)
	}
	runtime := NewRuntime(store)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), `"background":true`) && r.Header.Get("OpenAI-Project") != "new-project" {
			t.Error("neither the explicit project change nor the background change reached upstream")
		}
		_, _ = io.WriteString(w, `{"id":"response"}`)
	}))
	defer upstream.Close()
	runtime.permissions = map[database.Restriction]permission{
		{Kind: database.RestrictKey, ID: 3}: {enabled: true}, {Kind: database.RestrictUpstream, ID: 1}: {enabled: true},
		{Kind: database.RestrictCredential, ID: 2}: {enabled: true},
	}
	selected := candidateModel{target: target{upstream: database.Upstream{ID: 1}, credential: database.ExecutionCredential{
		UpstreamCredential: database.UpstreamCredential{ID: 2, Authentication: map[database.NativeInterface]database.UpstreamAuth{
			database.NativeOpenAI: {Mode: database.UpstreamAuthBearer},
		}}, Material: "fixture-token",
	}, policies: []*policy.Program{program}}, wire: "wire"}
	selected.upstream.Connections = map[database.NativeInterface]database.UpstreamConnection{database.NativeOpenAI: {BaseURL: upstream.URL,
		Endpoints: map[database.NativeEndpoint]string{{Version: "v1", Operation: database.OperationResponses}: "/responses"}}}
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	req.Header.Set("OpenAI-Project", "old-project")
	op, _ := identifyOperation(req)
	if err := store.RememberResponse(ctx, 3, "known", responseBinding(req, selected.target), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	for _, request := range []struct {
		body    string
		status  int
		message string
	}{
		{`{"model":"wire","previous_response_id":"known"}`, 400, "policy changed a Responses continuation"},
		{`{"model":"wire","previous_response_id":"known","rewrite":true}`, 400, "policy changed a Responses continuation"},
		{`{"model":"wire","previous_response_id":"untracked","rewrite":true}`, 200, `"id":"response"`},
		{`{"model":"wire"}`, 200, `"id":"response"`},
	} {
		result := httptest.NewRecorder()
		key := database.ExecutionKey{GatewayKey: database.GatewayKey{ID: 3}}
		fixedReference := inspectResponsesRequest(req, []byte(request.body)).reference
		candidates := []candidateModel{selected}
		runtime.prepareSend(result, req, key, "", &plan{routing: database.Routing{TrackResponses: true}}, []byte(request.body), nil, nil, op, availableModel("wire"), "wire", selected, false, affinityGuard{}, nil, nil, nil, nil, nil, candidates, candidates, fixedReference)
		if result.Code != request.status || !strings.Contains(result.Body.String(), request.message) {
			t.Fatalf("%d %s", result.Code, result.Body)
		}
	}
}

func TestStreamingPolicyContinuesBeforeCommit(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "stream.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Initialize(ctx, "fixture", []byte("fixture password")); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if calls.Add(1) == 1 {
			_, _ = io.WriteString(w, "event: error\ndata: {\"failed\":true}\n\n")
			return
		}
		if req.Header.Get("X-Recovered") != "yes" {
			t.Error("second preparation did not see preceding transport facts")
		}
		_, _ = io.WriteString(w, "event: done\ndata: {\"ok\":true}\n\n")
	}))
	defer upstream.Close()
	script := `def prepare_request(ctx):
    if ctx.previous_failure != None:
        data, err = ctx.previous_json()
        if ctx.previous_failure["status"] == 200 and err == None and data["model"] == "wire":
            return {"headers":{"X-Recovered":["yes"]}}

def response_headers(ctx):
    return {"buffer":{"max_bytes":512,"allow_passthrough":False}}

def response_frame(ctx):
    data, err = ctx.json()
    if err == None and data.get("failed"):
        return {"body":{"drop":True},"continue":{"action":"retry_same"}}
    previous, prev_err = ctx.previous_json()
    if ctx.previous_failure == None or prev_err != None or previous["model"] != "wire":
        fail("second response lacks the prior attempt")
`
	policyID, err := store.CreatePolicy(ctx, database.PolicyInput{Source: script})
	if err != nil {
		t.Fatal(err)
	}
	policyName := strconv.FormatInt(policyID, 10)
	ids, secret, err := store.CreateMinimalAccess(ctx, database.NewMinimalAccess{
		Upstream: database.UpstreamConfig{PolicyBindings: []database.PolicyBinding{{PolicyID: policyName, Enabled: true}}, Connections: map[database.NativeInterface]database.UpstreamConnection{
			database.NativeAnthropic: {BaseURL: upstream.URL, Endpoints: map[database.NativeEndpoint]string{{Version: "v1", Operation: database.OperationMessages}: "/messages"}},
		}},
		Credential: database.NewMinimalAccessCredential{Material: "test-token", Authentication: map[database.NativeInterface]database.UpstreamAuth{
			database.NativeAnthropic: {Mode: database.UpstreamAuthBearer}}, ModelAccess: map[database.NativeInterface]database.ModelAccess{
			database.NativeAnthropic: {Mode: database.ModelAccessDiscovery}}},
		NativePassthroughMode: database.NativePassthroughAny,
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
	req.Header.Set("Authorization", "Bearer "+secret)
	result := httptest.NewRecorder()
	runtime.ServeHTTP(result, req)
	if result.Code != 200 || calls.Load() != 2 || !strings.Contains(result.Body.String(), `"ok":true`) || strings.Contains(result.Body.String(), "failed") {
		t.Fatalf("stream result = %d %s, calls = %d", result.Code, result.Body, calls.Load())
	}
}
