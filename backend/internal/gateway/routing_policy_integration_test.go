package gateway

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/observation"
	"relay-leaf/backend/internal/policy"
	"relay-leaf/backend/internal/sessionkey"
)

const testGatewayKey = "fixture-gateway-key"

func newTestGatewayRuntime(native database.NativeInterface, ep database.NativeEndpoint, url, path string, routing database.Routing) (*Runtime, *plan, target) {
	runtime := NewRuntime(nil)
	upstream := database.Upstream{ID: 10, Enabled: true, UpstreamConfig: database.UpstreamConfig{Connections: map[database.NativeInterface]database.UpstreamConnection{
		native: {BaseURL: url, Endpoints: map[database.NativeEndpoint]string{ep: path}},
	}}}
	credential := database.ExecutionCredential{
		UpstreamCredential: database.UpstreamCredential{ID: 20, Enabled: true,
			Authentication: map[database.NativeInterface]database.UpstreamAuth{native: {Mode: database.UpstreamAuthBearer}},
			ModelAccess:    map[database.NativeInterface]database.ModelAccess{native: {Models: []string{"initial", "mine"}}}},
		Material: "fixture-upstream-key",
	}
	selected := target{upstream: upstream, credential: credential}
	active := &plan{id: 30, passthroughMode: database.NativePassthroughAny, routing: routing, targets: []target{selected}}
	key := database.ExecutionKey{GatewayKey: database.GatewayKey{ID: 40, RequestProfileID: active.id, Enabled: true}}
	runtime.keys = map[[sha256.Size]byte]database.ExecutionKey{sha256.Sum256([]byte(testGatewayKey)): key}
	runtime.profiles = map[int64]*plan{active.id: active}
	runtime.permissions = map[database.Restriction]permission{
		{Kind: database.RestrictUpstream, ID: upstream.ID}:     {enabled: true},
		{Kind: database.RestrictCredential, ID: credential.ID}: {enabled: true},
		{Kind: database.RestrictKey, ID: key.ID}:               {enabled: true},
	}
	return runtime, active, selected
}

func newTestRequest(path string, body io.Reader) *http.Request {
	req := httptest.NewRequest(http.MethodPost, path, body)
	req.Header.Set("Authorization", "Bearer "+testGatewayKey)
	return req
}

func compileTestPolicy(t *testing.T, source string) *policy.Program {
	t.Helper()
	program, err := policy.Compile("test.star", source)
	if err != nil {
		t.Fatal(err)
	}
	return program
}

func TestTargetPolicyUsesCurrentAndOriginalModel(t *testing.T) {
	models := make(chan string, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		raw, _ := io.ReadAll(req.Body)
		models <- inspectModel(req, operation{native: database.NativeAnthropic}, raw).value
		_, _ = io.WriteString(w, "{}")
	}))
	defer upstream.Close()
	ep := database.NativeEndpoint{Version: "v1", Operation: database.OperationMessages}
	runtime, active, selected := newTestGatewayRuntime(database.NativeAnthropic, ep, upstream.URL, "/messages", database.Routing{})
	active.entryPolicies = []*policy.Program{compileTestPolicy(t, `def prepare_request(ctx):
    if ctx.facts["original_model_state"] == "missing":
        return {"model":"initial"}
`)}
	selected.policies = []*policy.Program{
		compileTestPolicy(t, `def prepare_request(ctx):
    if ctx.facts["original_model_state"] == "missing" and ctx.facts["model"] == "initial":
        return {"model":"intermediate"}
`),
		compileTestPolicy(t, `def prepare_request(ctx):
    if ctx.facts["original_model"] == "" and ctx.facts["model"] == "intermediate":
        return {"model":"mine"}
`),
	}
	active.targets[0] = selected
	response := httptest.NewRecorder()
	runtime.ServeHTTP(response, newTestRequest("/v1/messages", strings.NewReader("{}")))
	record := <-runtime.observations
	var upstreamModel string
	select {
	case upstreamModel = <-models:
	default:
	}
	if response.Code != 200 || upstreamModel != "mine" || record.ModelState != "missing" ||
		len(record.Attempts) != 1 || record.Attempts[0].WireModel != "mine" {
		t.Fatalf("status=%d response=%s upstream=%q observation=%+v", response.Code, response.Body, upstreamModel, record)
	}
	selected.policies = selected.policies[:1]
	active.targets[0] = selected
	active.models = map[string][]func(string) bool{"initial": {func(wire string) bool { return wire == "initial" }}}
	response = httptest.NewRecorder()
	runtime.ServeHTTP(response, newTestRequest("/v1/messages", strings.NewReader("{}")))
	record = <-runtime.observations
	if response.Code != 400 || len(record.Attempts) != 0 {
		t.Fatalf("unauthorized wire model reached the transport: %d %+v", response.Code, record)
	}
}

func TestContinuationChecksFinalWireModel(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		if got := inspectModel(req, operation{native: database.NativeAnthropic}, body).value; got != "mine" {
			t.Errorf("unexpected actual wire model %q", got)
		}
		if calls.Add(1) == 1 {
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(204)
	}))
	defer upstream.Close()
	ep := database.NativeEndpoint{Version: "v1", Operation: database.OperationMessages}
	routing := database.Routing{AllowRetries: true, AllowPossibleDuplicate: true}
	runtime, active, selected := newTestGatewayRuntime(database.NativeAnthropic, ep, upstream.URL, "/messages", routing)
	selected.policies = []*policy.Program{compileTestPolicy(t, `def prepare_request(ctx):
    return {"model":"mine"}
def attempt_result(ctx):
    if ctx.facts["status"] == 503:
        return {"continue":{"action":"retry_same"}}
`)}
	active.targets[0] = selected
	response := httptest.NewRecorder()
	runtime.ServeHTTP(response, newTestRequest("/v1/messages", strings.NewReader(`{"model":"initial"}`)))
	if response.Code != 204 || calls.Load() != 2 {
		t.Fatalf("same candidate lost its first attempt's actual model: %d %s count=%d", response.Code, response.Body, calls.Load())
	}
	req := newTestRequest("/v1/messages", nil)
	op, _ := identifyOperation(req)
	wire := candidateModel{target: selected, wire: "initial"}
	eligible := []candidateModel{wire, {target: selected, wire: "mine"}}
	taken := map[cooldownKey]int{securityKey(selected, op, "mine"): 1}
	response = httptest.NewRecorder()
	key := database.ExecutionKey{GatewayKey: database.GatewayKey{ID: 40}}
	runtime.prepareSend(response, req, key, testGatewayKey, active, []byte(`{"model":"initial"}`), nil, nil, op,
		availableModel("initial"), "initial", wire, false, affinityGuard{}, nil, nil, nil,
		&failureFacts{action: policy.Reselect}, taken, eligible, eligible, "", nil)
	if response.Code != 503 || calls.Load() != 2 {
		t.Fatalf("reselection repeated an already attempted send: %d %s count=%d", response.Code, response.Body, calls.Load())
	}
}

func TestAffinityHonorsCurrentPriorityAndSharedGeminiOperation(t *testing.T) {
	runtime := NewRuntime(nil)
	session := sessionkey.Fact{State: sessionkey.Available, Namespace: "source:test", Value: "session"}
	first := operation{native: database.NativeGemini, endpoint: database.NativeEndpoint{Version: "v1", Operation: database.OperationGenerate}}
	second := first
	second.endpoint.Operation = database.OperationStreamGenerateContent
	backup := candidateModel{target: target{upstream: database.Upstream{ID: 1}}, wire: "wire"}
	primary := candidateModel{target: target{upstream: database.Upstream{ID: 2}}, wire: "wire"}
	runtime.rememberAffinity(runtime.lockAffinity(session, 1, first, "initial", true), backup)
	guard := runtime.lockAffinity(session, 1, second, "initial", true)
	defer guard.unlock()
	candidates := []candidateModel{backup, primary}
	if got, ok := runtime.selectWithAffinity(guard, candidates, database.Routing{Selection: "weighted"}, database.NativeGemini); !ok || got.upstream.ID != backup.upstream.ID {
		t.Fatalf("stream missed previous generation target: %+v", got)
	}
	routing := database.Routing{Selection: "priority", UpstreamPriorities: map[int64]int{2: 1}}
	if got, ok := runtime.selectWithAffinity(guard, candidates, routing, database.NativeGemini); !ok || got.upstream.ID != primary.upstream.ID {
		t.Fatalf("backup displaced primary: %+v", got)
	}
	if _, ok := runtime.selectWithAffinity(guard, candidates, database.Routing{}, database.NativeGemini); ok {
		t.Fatal("soft affinity selected among multiple targets without a policy")
	}
}

type repeatedBody struct{ remaining int }

func (b *repeatedBody) Read(p []byte) (int, error) {
	n := min(len(p), b.remaining)
	if n == 0 {
		return 0, io.EOF
	}
	for index := range p[:n] {
		p[index] = 'x'
	}
	b.remaining -= n
	return n, nil
}

func TestGeminiWithoutInspectionStreamsLargeBody(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		if req.Header.Get("X-Policy") != "applied" {
			t.Errorf("header-only policy was not applied")
		}
		size, err := io.Copy(io.Discard, req.Body)
		if err != nil || size != maxRequestBody+1 {
			t.Errorf("received %d bytes, %v", size, err)
		}
		_, _ = io.WriteString(w, "{}")
	}))
	defer upstream.Close()
	ep := database.NativeEndpoint{Version: "v1", Operation: database.OperationGenerate}
	runtime, active, _ := newTestGatewayRuntime(database.NativeGemini, ep, upstream.URL, "/models/{model}:generateContent", database.Routing{})
	active.entryPolicies = []*policy.Program{compileTestPolicy(t, `def prepare_request(ctx):
    return {"headers":{"X-Policy":["applied"]}}
`)}
	for _, sessionSource := range []bool{false, true} {
		active.routing.SoftAffinity = sessionSource
		active.routing.SessionSources = []sessionkey.Source{{ID: "session", Kind: sessionkey.JSON, Name: "session"}}
		response := httptest.NewRecorder()
		runtime.ServeHTTP(response, newTestRequest("/v1/models/initial:generateContent", &repeatedBody{remaining: maxRequestBody + 1}))
		if response.Code != 200 {
			t.Fatalf("sessionSource=%t status=%d response=%s", sessionSource, response.Code, response.Body)
		}
	}
	if calls.Load() != 2 {
		t.Fatalf("calls=%d, want 2", calls.Load())
	}
}

func TestGeminiLazyGzipPolicyKeepsEntity(t *testing.T) {
	var compressed bytes.Buffer
	z := gzip.NewWriter(&compressed)
	_, _ = io.WriteString(z, `{"value":"unchanged"}`)
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		raw, err := io.ReadAll(req.Body)
		if err != nil || req.Header.Get("Content-Encoding") != "gzip" || !bytes.Equal(raw, compressed.Bytes()) {
			t.Error("optional JSON inspection changed encoded bytes")
		}
		_, _ = io.WriteString(w, "{}")
	}))
	defer upstream.Close()
	ep := database.NativeEndpoint{Version: "v1", Operation: database.OperationGenerate}
	runtime, active, _ := newTestGatewayRuntime(database.NativeGemini, ep, upstream.URL, "/models/{model}:generateContent", database.Routing{})
	active.entryPolicies = []*policy.Program{compileTestPolicy(t, `def prepare_request(ctx):
    data, err = ctx.json()
    if err != None or data["value"] != "unchanged":
        return fail("JSON unavailable")
`)}
	req := newTestRequest("/v1/models/initial:generateContent", bytes.NewReader(compressed.Bytes()))
	req.Header.Set("Content-Encoding", "gzip")
	response := httptest.NewRecorder()
	runtime.ServeHTTP(response, req)
	if response.Code != 200 {
		t.Fatalf("status=%d response=%s", response.Code, response.Body)
	}
}

func TestSoftAffinityTracksOnlyOptedInAttempts(t *testing.T) {
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) }))
	defer primary.Close()
	backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }))
	defer backup.Close()
	ep := database.NativeEndpoint{Version: "v1", Operation: database.OperationMessages}
	routing := database.Routing{Selection: "priority", UpstreamPriorities: map[int64]int{10: 1},
		AllowRetries: true, FailoverStatuses: []int{503},
		SessionSources: []sessionkey.Source{{ID: "session", Kind: sessionkey.Header, Name: "X-Session"}}}
	runtime, active, other := newTestGatewayRuntime(database.NativeAnthropic, ep, primary.URL, "/messages", routing)
	other.upstream.ID++
	other.credential.ID++
	other.upstream.Connections = map[database.NativeInterface]database.UpstreamConnection{
		database.NativeAnthropic: {BaseURL: backup.URL, Endpoints: map[database.NativeEndpoint]string{ep: "/messages"}},
	}
	runtime.permissions[database.Restriction{Kind: database.RestrictUpstream, ID: other.upstream.ID}] = permission{enabled: true}
	runtime.permissions[database.Restriction{Kind: database.RestrictCredential, ID: other.credential.ID}] = permission{enabled: true}
	active.targets = append(active.targets, other)
	for _, enabled := range []bool{false, true} {
		active.routing.SoftAffinity = enabled
		req := newTestRequest("/v1/messages", strings.NewReader(`{"model":"initial"}`))
		req.Header.Set("X-Session", "id")
		response := httptest.NewRecorder()
		runtime.ServeHTTP(response, req)
		if response.Code != 204 {
			t.Fatalf("enabled=%t status=%d response=%s", enabled, response.Code, response.Body)
		}
		if !enabled && len(runtime.affinity) != 0 {
			t.Error("session source alone enabled soft affinity")
		}
	}
	for _, record := range runtime.affinity {
		if record.upstream != other.upstream.ID {
			t.Errorf("started backup attempt did not update affinity: %+v", record)
		}
	}
	if len(runtime.affinity) != 1 {
		t.Fatalf("affinity entries=%d", len(runtime.affinity))
	}
}

func TestResponsesBackgroundAndExistingBindingAreIndependent(t *testing.T) {
	req := newTestRequest("/v1/responses", nil)
	background := inspectResponsesRequest(req, []byte(`{"background":true,"previous_response_id":17}`))
	if !background.background || !background.backgroundValid || background.referenceValid {
		t.Fatalf("failed to distinguish a background request from its bad reference: %+v", background)
	}
	existing := inspectResponsesRequest(req, []byte(`{"background":"invalid","previous_response_id":"known"}`))
	if existing.backgroundValid || !existing.referenceValid || existing.reference != "known" {
		t.Fatalf("invalid background hid a reliable reference: %+v", existing)
	}
}

func TestAttemptResultReceivesOriginalTransportFacts(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) { w.WriteHeader(418) }))
	address := upstream.URL
	upstream.Close()
	ep := database.NativeEndpoint{Version: "v1", Operation: database.OperationMessages}
	runtime, active, selected := newTestGatewayRuntime(database.NativeAnthropic, ep, address, "/messages", database.Routing{})
	selected.policies = []*policy.Program{compileTestPolicy(t, `def attempt_result(ctx):
    if "status" in ctx.facts:
        if ctx.facts["status"] != 418 or ctx.facts["sending"] != "sent":
            return fail("unexpected HTTP facts")
    elif ctx.facts["attempt_state"] != "transport_failure" or ctx.facts["sending"] != "not_sent" or ctx.facts["transport_error"] != "connect":
        return fail("unexpected transport facts")
    return {"continue":{"action":"stop"}}
`)}
	active.targets[0] = selected
	response := httptest.NewRecorder()
	runtime.ServeHTTP(response, newTestRequest("/v1/messages", strings.NewReader(`{"model":"initial"}`)))
	if response.Code != 502 || !strings.Contains(response.Body.String(), "upstream_failure") {
		t.Fatalf("transport attempt facts rejected: %d %s", response.Code, response.Body)
	}
	live := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) { w.WriteHeader(418) }))
	defer live.Close()
	active.targets[0].upstream.Connections[database.NativeAnthropic] = database.UpstreamConnection{BaseURL: live.URL, Endpoints: map[database.NativeEndpoint]string{ep: "/messages"}}
	response = httptest.NewRecorder()
	runtime.ServeHTTP(response, newTestRequest("/v1/messages", strings.NewReader(`{"model":"initial"}`)))
	if response.Code != 418 {
		t.Fatalf("HTTP attempt without a buffer did not retain its original status: %d %s", response.Code, response.Body)
	}
	active.targets[0].policies = []*policy.Program{compileTestPolicy(t, `def attempt_result(ctx):
    return fail("reject from attempt result")
`)}
	response = httptest.NewRecorder()
	runtime.ServeHTTP(response, newTestRequest("/v1/messages", strings.NewReader(`{"model":"initial"}`)))
	if response.Code != 502 || !strings.Contains(response.Body.String(), "policy_failure") {
		t.Fatalf("attempt-result error was skipped: %d %s", response.Code, response.Body)
	}
}

type failingDelivery struct{ *httptest.ResponseRecorder }

func (f failingDelivery) Write([]byte) (int, error) { return 0, errors.New("client write failed") }

func TestObservationCoverageAndDeliveryEvidence(t *testing.T) {
	start := time.Now().UTC()
	attempt := start.Add(time.Second)
	runtime := NewRuntime(nil)
	runtime.observationGaps.add(observation.Request{StartedAt: start, Attempts: []observation.Attempt{{StartedAt: attempt}}}, "queue_full")
	if gaps := runtime.ObservationCoverage(attempt, attempt, time.Time{}, true); len(gaps) != 1 || !gaps[0].Since.Equal(attempt) {
		t.Fatalf("attempt gap missing: %+v", gaps)
	}
	if gaps := runtime.ObservationCoverage(time.Time{}, time.Time{}, start, true); len(gaps) != 0 {
		t.Fatalf("group cut off by retention leaked: %+v", gaps)
	}
	writer := &responseDelivery{ResponseWriter: failingDelivery{httptest.NewRecorder()}}
	commitUpstream(writer, &http.Response{StatusCode: 200})
	_, _ = writer.Write([]byte("data"))
	if !writer.started || !writer.failed || writer.progress || writer.complete {
		t.Fatalf("write failure fabricated delivery: %+v", writer)
	}
}

type deadlineWriter struct {
	*httptest.ResponseRecorder
	deadline time.Time
	set      bool
}

func (w *deadlineWriter) SetReadDeadline(deadline time.Time) error {
	w.deadline = deadline
	w.set = true
	return nil
}

type deadlineBody struct{ writer *deadlineWriter }

func (b deadlineBody) Read([]byte) (int, error) {
	if b.writer.deadline.IsZero() {
		return 0, errors.New("read deadline missing")
	}
	return 0, os.ErrDeadlineExceeded
}
func (b deadlineBody) Close() error { return nil }

func TestRequestInspectionReadDeadline(t *testing.T) {
	writer := &deadlineWriter{ResponseRecorder: httptest.NewRecorder()}
	req := newTestRequest("/v1/messages", deadlineBody{writer})
	_, err := readRequestBody(writer, req)
	requestBodyError(writer, err)
	if !writer.set || !writer.deadline.IsZero() || writer.Code != 408 {
		t.Fatalf("inspection did not enforce the deadline: %t %s %d", writer.set, writer.deadline, writer.Code)
	}
}

func TestCredentialCatalogRefreshState(t *testing.T) {
	ep := database.NativeEndpoint{Version: "v1", Operation: database.OperationMessages}
	runtime, _, selected := newTestGatewayRuntime(database.NativeAnthropic, ep, "http://example.test", "/messages", database.Routing{})
	source := database.UpstreamCatalogSource{ID: selected.credential.ID, Native: database.NativeAnthropic, BaseURL: "http://example.test", Material: selected.credential.Material,
		Authentication: selected.credential.Authentication[database.NativeAnthropic], Declaration: database.ModelAccess{CatalogFilter: &database.CatalogFilter{Mode: "all"}}}
	selected.credential.ModelAccess[database.NativeAnthropic] = source.Declaration
	runtime.currentTargets = map[int64]target{selected.credential.ID: selected}
	runtime.noteCatalogRefresh(source, true)
	runtime.noteCatalogRefresh(source, false)
	if status := runtime.CredentialCatalogStatus(source.ID, source.Native); status.State != "refresh_failed" || status.LastAttemptAt == nil ||
		status.LastSuccessAt == nil || status.LastAttemptAt.Before(*status.LastSuccessAt) {
		t.Fatalf("lost successful baseline on refresh failure: %+v", status)
	}
	selected.credential.Material = "replacement"
	runtime.currentTargets[selected.credential.ID] = selected
	runtime.noteCatalogRefresh(source, true)
	if status := runtime.CredentialCatalogStatus(source.ID, source.Native); status.State != "unknown" {
		t.Fatalf("prior credentials set the current refresh state: %+v", status)
	}
}
