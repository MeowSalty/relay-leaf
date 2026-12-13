package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/policy"
)

func TestStrictSSEDeliveryAndConflict(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "strict.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Initialize(ctx, "fixture", []byte("fixture password")); err != nil {
		t.Fatal(err)
	}
	runtime := NewRuntime(store)
	key := database.ExecutionKey{GatewayKey: database.GatewayKey{ID: 3}}
	selected := target{upstream: database.Upstream{ID: 5}, credential: database.ExecutionCredential{UpstreamCredential: database.UpstreamCredential{ID: 17}}}
	runtime.permissions = make(map[database.Restriction]permission)
	for kind, id := range map[database.RestrictionKind]int64{database.RestrictKey: key.ID, database.RestrictUpstream: selected.upstream.ID, database.RestrictCredential: selected.credential.ID} {
		runtime.permissions[database.Restriction{Kind: kind, ID: id}] = permission{enabled: true}
	}
	candidates := []candidateModel{{target: selected}}
	prepareBody := func(body io.ReadCloser, wait time.Duration, programs ...*policy.Program) (response *httptest.ResponseRecorder, aborted bool) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		response = httptest.NewRecorder()
		upstream := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: body}
		defer func() { _ = upstream.Body.Close() }()
		func() {
			defer func() {
				if found := recover(); found == http.ErrAbortHandler {
					aborted = true
				} else if found != nil {
					panic(found)
				}
			}()
			runtime.strictStreamResponse(response, req, upstream, key, selected, responsePolicy{programs: programs, responseCandidates: candidates}, database.Routing{}, wait)
		}()
		return response, aborted
	}
	prepare := func(input string, programs ...*policy.Program) (*httptest.ResponseRecorder, bool) {
		t.Helper()
		return prepareBody(io.NopCloser(strings.NewReader(input)), streamDecisionTimeout, programs...)
	}
	first := "event: response.created\ndata: {\"response\":{\"id\":\"first\"}}\n\n"
	second := "event: response.completed\ndata: {\"response\":{\"id\":\"second\"}}\n\n"
	response, aborted := prepare(first + second)
	if response.Code != 200 || !aborted || response.Body.String() != first {
		t.Fatalf("late conflict: %d %v %s", response.Code, aborted, response.Body)
	}
	if _, err := runtime.restrictResponseCandidates(ctx, key, "first", false, httptest.NewRequest(http.MethodPost, "/v1/responses", nil), candidates, nil, nil); err != database.ErrResponseAmbiguous {
		t.Fatalf("previous binding survived: %v", err)
	}
	program, err := policy.Compile("test.star", `def response_frame(ctx):
    return {"body":{"drop":True}}
`)
	if err != nil {
		t.Fatal(err)
	}
	response, _ = prepare("data: {\"response\":{\"id\":\"dropped\"}}\n\n", program)
	if strings.Contains(response.Body.String(), "dropped") {
		t.Fatal("dropped frame was delivered")
	}
	if bindings, err := store.ResponseBindings(ctx, key.ID, "dropped", time.Now()); err != nil || len(bindings) != 0 {
		t.Fatalf("dropped frame was persisted: %v %v", bindings, err)
	}
	response, aborted = prepare("event: response.created\ndata: {\"type\":\"response.created\"}\n\n")
	if response.Code != 502 || aborted || strings.Contains(response.Body.String(), "response.created") {
		t.Fatalf("required ID missing: %d %v %s", response.Code, aborted, response.Body)
	}
	response, aborted = prepare("event: response.created\ndata: {}\n\n")
	if response.Code != 502 || aborted || strings.Contains(response.Body.String(), "response.created") {
		t.Fatalf("SSE event name requires response ID: %d %v %s", response.Code, aborted, response.Body)
	}
	strip, err := policy.Compile("test.star", `def response_frame(ctx):
    return {"body":{"text":"data: {}\n\n"}}
`)
	if err != nil {
		t.Fatal(err)
	}
	response, aborted = prepare("data: {\"response\":{\"id\":\"stripped\"}}\n\n", strip)
	if response.Code != 502 || aborted || strings.Contains(response.Body.String(), "data: {}") {
		t.Fatalf("policy stripped response ID without dropping the frame: %d %v %s", response.Code, aborted, response.Body)
	}
	t.Run("silent upstream during first ID", func(t *testing.T) {
		read, write := io.Pipe()
		defer write.Close()
		fallback := time.AfterFunc(time.Second, func() { _ = write.Close() })
		defer fallback.Stop()
		response, aborted := prepareBody(read, 20*time.Millisecond)
		if response.Code != 502 || aborted || !strings.Contains(response.Body.String(), "Responses event cannot be delivered reliably") {
			t.Fatalf("idle first-ID window did not expire before EOF: %d %v %s", response.Code, aborted, response.Body)
		}
	})
	t.Run("first ID window never limits later frames", func(t *testing.T) {
		read, write := io.Pipe()
		const limit = 300 * time.Millisecond
		const created = "event: response.created\ndata: {\"response\":{\"id\":\"timely\"}}\n\n"
		const completed = "event: response.completed\ndata: {\"response\":{\"id\":\"timely\"}}\n\n"
		done := make(chan error, 1)
		go func() {
			defer write.Close()
			if _, err := io.WriteString(write, created); err != nil {
				done <- err
				return
			}
			time.Sleep(2 * limit)
			_, err := io.WriteString(write, completed)
			done <- err
		}()
		response, aborted := prepareBody(read, limit)
		if err := <-done; err != nil || response.Code != 200 || aborted || response.Body.String() != created+completed {
			t.Fatalf("later frame did not survive elapsed initial budget: %d %v %s (%v)", response.Code, aborted, response.Body, err)
		}
	})
}
