package gateway

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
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
	"relay-leaf/backend/internal/observation"
)

func TestAllTwentyRoutesModelMappingAndAuth(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "routes20.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Initialize(ctx, "fixture", []byte("fixture password")); err != nil {
		t.Fatal(err)
	}

	type received struct {
		path string
		body string
	}
	calls := make(chan received, 16)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		calls <- received{path: req.URL.EscapedPath(), body: string(body)}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, "{}")
	}))
	t.Cleanup(upstream.Close)

	type routeSpec struct {
		native  database.NativeInterface
		op      database.NativeOperation
		version string
		ingress string
		egress  string
		body    string
	}
	routes := []routeSpec{
		{database.NativeOpenAI, database.OperationResponses, "v1", "/v1/responses", "/v1/responses", `{"model":"public-model","input":"hi"}`},
		{database.NativeOpenAI, database.OperationResponsesCompact, "v1", "/v1/responses/compact", "/v1/responses/compact", `{"model":"public-model"}`},
		{database.NativeOpenAI, database.OperationResponsesInputTokens, "v1", "/v1/responses/input_tokens", "/v1/responses/input_tokens", `{"model":"public-model","input":"hi"}`},
		{database.NativeOpenAI, database.OperationChatCompletions, "v1", "/v1/chat/completions", "/v1/chat/completions", `{"model":"public-model","messages":[]}`},
		{database.NativeOpenAI, database.OperationEmbeddings, "v1", "/v1/embeddings", "/v1/embeddings", `{"model":"public-model","input":"hi"}`},
		{database.NativeOpenAI, database.OperationImagesGenerations, "v1", "/v1/images/generations", "/v1/images/generations", `{"model":"public-model","prompt":"cat"}`},
		{database.NativeOpenAI, database.OperationAudioSpeech, "v1", "/v1/audio/speech", "/v1/audio/speech", `{"model":"public-model","input":"hi","voice":"alloy"}`},
		{database.NativeOpenAI, database.OperationModerations, "v1", "/v1/moderations", "/v1/moderations", `{"model":"public-model","input":"hi"}`},
		{database.NativeAnthropic, database.OperationMessages, "v1", "/v1/messages", "/v1/messages", `{"model":"public-model","messages":[]}`},
		{database.NativeAnthropic, database.OperationCountTokens, "v1", "/v1/messages/count_tokens", "/v1/messages/count_tokens", `{"model":"public-model","messages":[]}`},
	}
	for _, version := range []string{"v1", "v1beta"} {
		for _, item := range []struct {
			verb string
			op   database.NativeOperation
			body string
		}{
			{"generateContent", database.OperationGenerate, `{"contents":[]}`},
			{"streamGenerateContent", database.OperationStreamGenerateContent, `{"contents":[]}`},
			{"countTokens", database.OperationCountTokens, `{"generateContentRequest":{"model":"models/public-model","contents":[]}}`},
			{"embedContent", database.OperationEmbedContent, `{"model":"models/public-model","content":{"parts":[{"text":"hi"}]}}`},
			{"batchEmbedContents", database.OperationBatchEmbedContents, `{"requests":[{"model":"models/public-model","content":{"parts":[{"text":"hi"}]}}]}`},
		} {
			routes = append(routes, routeSpec{
				native:  database.NativeGemini,
				op:      item.op,
				version: version,
				ingress: "/" + version + "/models/public-model:" + item.verb,
				egress:  "/" + version + "/models/{model}:" + item.verb,
				body:    item.body,
			})
		}
	}
	if len(routes) != 20 {
		t.Fatalf("expected 20 routes, got %d", len(routes))
	}

	connections := map[database.NativeInterface]database.UpstreamConnection{}
	auth := map[database.NativeInterface]database.UpstreamAuth{}
	access := map[database.NativeInterface]database.ModelAccess{}
	for _, r := range routes {
		conn := connections[r.native]
		if conn.Endpoints == nil {
			conn = database.UpstreamConnection{BaseURL: upstream.URL, Endpoints: map[database.NativeEndpoint]string{}}
		}
		conn.Endpoints[database.NativeEndpoint{Version: r.version, Operation: r.op}] = r.egress
		connections[r.native] = conn
		auth[r.native] = database.UpstreamAuth{Mode: database.UpstreamAuthBearer}
		access[r.native] = database.ModelAccess{Mode: database.ModelAccessDiscovery, Models: []string{"wire-model"}}
	}
	_, secret, err := store.CreateMinimalAccess(ctx, database.NewMinimalAccess{
		Upstream: database.UpstreamConfig{Connections: connections},
		Credential: database.NewMinimalAccessCredential{
			Material:       "upstream-secret",
			Authentication: auth,
			ModelAccess:    access,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreatePublicModel(ctx, database.NewPublicModel{
		RequestName: "public-model",
		Rules:       []database.NewModelRule{{ModelMatch: database.ModelMatch{Mode: "exact", Pattern: "wire-model"}, Enabled: new(true)}},
	}); err != nil {
		t.Fatal(err)
	}
	runtime := NewRuntime(store)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}

	for _, r := range routes {
		t.Run(string(r.native)+"_"+r.version+"_"+string(r.op), func(t *testing.T) {
			path := r.ingress
			if r.op == database.OperationStreamGenerateContent {
				path += "?alt=sse"
			}
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(r.body))
			switch r.native {
			case database.NativeAnthropic:
				req.Header.Set("X-Api-Key", secret)
			case database.NativeGemini:
				req.Header.Set("X-Goog-Api-Key", secret)
			default:
				req.Header.Set("Authorization", "Bearer "+secret)
			}
			rec := httptest.NewRecorder()
			runtime.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			got := <-calls
			wantPath := strings.ReplaceAll(r.egress, "{model}", "wire-model")
			if got.path != wantPath {
				t.Fatalf("path=%q want=%q", got.path, wantPath)
			}
			if r.native != database.NativeGemini {
				if !strings.Contains(got.body, `"wire-model"`) {
					t.Fatalf("expected mapped body model wire-model, got %s", got.body)
				}
			} else if r.op == database.OperationCountTokens || r.op == database.OperationEmbedContent || r.op == database.OperationBatchEmbedContents {
				if !strings.Contains(got.body, `"models/wire-model"`) {
					t.Fatalf("expected mapped gemini body model models/wire-model, got %s", got.body)
				}
			}
		})
	}

	// Verify OpenAI rejects X-Api-Key / X-Goog-Api-Key / query key (Bearer only).
	for _, tc := range []struct {
		name string
		req  func() *http.Request
	}{
		{"openai_x_api_key", func() *http.Request {
			r := httptest.NewRequest(http.MethodPost, "/v1/embeddings", strings.NewReader(`{"model":"public-model"}`))
			r.Header.Set("X-Api-Key", secret)
			return r
		}},
		{"openai_query_key", func() *http.Request {
			return httptest.NewRequest(http.MethodPost, "/v1/embeddings?key="+secret, strings.NewReader(`{"model":"public-model"}`))
		}},
		{"unsupported_multipart_audio_transcriptions", func() *http.Request {
			r := httptest.NewRequest(http.MethodPost, "/v1/audio/transcriptions", strings.NewReader(`{}`))
			r.Header.Set("Authorization", "Bearer "+secret)
			return r
		}},
		{"unsupported_images_edits", func() *http.Request {
			r := httptest.NewRequest(http.MethodPost, "/v1/images/edits", strings.NewReader(`{}`))
			r.Header.Set("Authorization", "Bearer "+secret)
			return r
		}},
		{"unsupported_get_responses", func() *http.Request {
			r := httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
			r.Header.Set("Authorization", "Bearer "+secret)
			return r
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			runtime.ServeHTTP(rec, tc.req())
			if strings.HasPrefix(tc.name, "openai_") {
				if rec.Code != http.StatusUnauthorized {
					t.Fatalf("status=%d want 401 body=%s", rec.Code, rec.Body.String())
				}
			} else if rec.Code != http.StatusNotFound {
				t.Fatalf("status=%d want 404 body=%s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestNewOpenAIOperationsEndToEnd(t *testing.T) {
	prevInterval := sseKeepAliveInterval
	sseKeepAliveInterval = func(routing database.Routing) time.Duration {
		if routing.SSEKeepAliveIntervalSec <= 0 {
			return 0
		}
		return 25 * time.Millisecond
	}
	t.Cleanup(func() { sseKeepAliveInterval = prevInterval })

	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "openai_ops.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Initialize(ctx, "fixture", []byte("fixture password")); err != nil {
		t.Fatal(err)
	}

	largeAudio := bytes.Repeat([]byte{0xFF, 0xFB, 0x90, 0x64, 0x00, 0x11, 0x22, 0x33}, 40960) // 320 KiB > 256 KiB
	var binaryRetryAttempt atomic.Int32
	var imageMode atomic.Value
	imageMode.Store("json_with_usage")
	var speechMode atomic.Value
	speechMode.Store("binary")

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/v1/responses/input_tokens":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"object":"response.input_tokens","input_tokens":42}`)
		case "/v1/embeddings":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"object":"list","model":"text-embedding-3-small","data":[],"usage":{"prompt_tokens":11,"total_tokens":11}}`)
		case "/v1/images/generations":
			switch imageMode.Load().(string) {
			case "json_with_usage":
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"created":1,"data":[{"b64_json":"AA=="}],"usage":{"input_tokens":12,"output_tokens":34,"total_tokens":46}}`)
			case "json_without_usage":
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"created":1,"data":[{"url":"https://example.invalid/img.png"}]}`)
			case "sse_precommit":
				time.Sleep(60 * time.Millisecond)
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "event: image_generation.partial_image\ndata: {\"type\":\"image_generation.partial_image\"}\n\n")
				_, _ = io.WriteString(w, "event: image_generation.completed\ndata: {\"type\":\"image_generation.completed\",\"usage\":{\"input_tokens\":20,\"output_tokens\":80,\"total_tokens\":100}}\n\n")
			}
		case "/v1/audio/speech":
			switch speechMode.Load().(string) {
			case "binary":
				w.Header().Set("Content-Type", "audio/mpeg")
				_, _ = w.Write(largeAudio)
			case "binary_retry":
				if binaryRetryAttempt.Add(1) == 1 {
					w.Header().Set("Content-Type", "application/octet-stream")
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = w.Write([]byte{0xDE, 0xAD, 0xBE, 0xEF})
					return
				}
				w.Header().Set("Content-Type", "audio/mpeg")
				_, _ = w.Write(largeAudio)
			case "sse_precommit":
				time.Sleep(60 * time.Millisecond)
				w.Header().Set("Content-Type", "text/event-stream")
				w.Header().Set("X-Audio-SSE", "1")
				_, _ = io.WriteString(w, "event: speech.audio.delta\ndata: {\"type\":\"speech.audio.delta\",\"audio\":\"AAAA\"}\n\n")
				_, _ = io.WriteString(w, "event: speech.audio.done\ndata: {\"type\":\"speech.audio.done\",\"usage\":{\"input_tokens\":15,\"output_tokens\":25,\"total_tokens\":40}}\n\n")
			}
		case "/v1/moderations":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"modr-1","model":"omni-moderation-latest","results":[{"flagged":false}]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(upstream.Close)

	// Policy proving binary responses still run response_headers + attempt_result,
	// while skipping response_body buffering and callback entirely.
	binaryPolicyScript := `def response_headers(ctx):
    out = {"headers": {"X-Headers-Hook": ["ran"]}}
    if ctx.facts["operation"] == "audio_speech" and ctx.headers.get("x-audio-sse") == None:
        out["buffer"] = {"max_bytes": 1024, "allow_passthrough": False}
    return out

def response_body(ctx):
    if ctx.facts["operation"] == "audio_speech":
        fail("response_body must not run on binary audio_speech responses")

def attempt_result(ctx):
    if ctx.facts["operation"] == "audio_speech" and ctx.facts.get("status") == 503:
        return {"continue": {"action": "retry_same"}}
`
	policyID, err := store.CreatePolicy(ctx, database.PolicyInput{Source: binaryPolicyScript})
	if err != nil {
		t.Fatal(err)
	}

	ids, secret, err := store.CreateMinimalAccess(ctx, database.NewMinimalAccess{
		Upstream: database.UpstreamConfig{
			PolicyBindings: []database.PolicyBinding{{PolicyID: strconv.FormatInt(policyID, 10), Enabled: true}},
			Connections: map[database.NativeInterface]database.UpstreamConnection{
				database.NativeOpenAI: {
					BaseURL: upstream.URL,
					Endpoints: map[database.NativeEndpoint]string{
						{Version: "v1", Operation: database.OperationResponsesInputTokens}: "/v1/responses/input_tokens",
						{Version: "v1", Operation: database.OperationEmbeddings}:           "/v1/embeddings",
						{Version: "v1", Operation: database.OperationImagesGenerations}:    "/v1/images/generations",
						{Version: "v1", Operation: database.OperationAudioSpeech}:          "/v1/audio/speech",
						{Version: "v1", Operation: database.OperationModerations}:          "/v1/moderations",
					},
				},
			},
		},
		Credential: database.NewMinimalAccessCredential{
			Material: "upstream-key",
			Authentication: map[database.NativeInterface]database.UpstreamAuth{
				database.NativeOpenAI: {Mode: database.UpstreamAuthBearer},
			},
			ModelAccess: map[database.NativeInterface]database.ModelAccess{
				database.NativeOpenAI: {Mode: database.ModelAccessDiscovery},
			},
		},
		NativePassthroughMode: database.NativePassthroughAny,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, marks, err := store.GetRequestProfileForEdit(ctx, ids.RequestProfileID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateRequestProfile(ctx, ids.RequestProfileID, database.RequestProfileEdit{
		Routing: &database.FieldEdit[database.Routing]{
			Baseline: marks.Routing,
			Value: database.Routing{
				AllowRetries:             true,
				AllowPossibleDuplicate:   true,
				SSEKeepAliveIntervalSec:  1,
				SSEKeepAlivePrecommit:    true,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	runtime := NewRuntime(store)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}

	call := func(path, body string) (*httptest.ResponseRecorder, observation.Request) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+secret)
		rec := httptest.NewRecorder()
		runtime.ServeHTTP(rec, req)
		return rec, drainObservation(t, runtime)
	}

	t.Run("responses_input_tokens", func(t *testing.T) {
		rec, obs := call("/v1/responses/input_tokens", `{"model":"gpt-5","input":"hello"}`)
		if rec.Code != http.StatusOK || len(obs.Attempts) != 1 {
			t.Fatalf("status=%d attempts=%d body=%s", rec.Code, len(obs.Attempts), rec.Body.String())
		}
		usage := obs.Attempts[0].Usage
		if usage == nil || usage.Role != "count" || usage.Source != "openai.responses_input_tokens" || usage.Counters["input_count"].Value != "42" {
			t.Fatalf("unexpected usage: %+v", usage)
		}
		if group, ok := obs.Attempts[0].UsageGroup(); !ok || group.Semantics != "openai/responses_input_tokens" {
			t.Fatalf("unexpected usage group: %+v ok=%v", group, ok)
		}
	})

	t.Run("embeddings", func(t *testing.T) {
		rec, obs := call("/v1/embeddings", `{"model":"text-embedding-3-small","input":"hello"}`)
		if rec.Code != http.StatusOK || len(obs.Attempts) != 1 {
			t.Fatalf("status=%d attempts=%d body=%s", rec.Code, len(obs.Attempts), rec.Body.String())
		}
		att := obs.Attempts[0]
		if att.ReportedModel != "text-embedding-3-small" || att.Usage == nil || att.Usage.Role != "embedding" || att.Usage.Counters["input"].Value != "11" || att.Usage.Counters["total"].Value != "11" {
			t.Fatalf("unexpected attempt: %+v", att)
		}
		if group, ok := att.UsageGroup(); !ok || group.Semantics != "openai/embeddings" {
			t.Fatalf("unexpected usage group: %+v ok=%v", group, ok)
		}
	})

	t.Run("images_generations_json_with_and_without_usage", func(t *testing.T) {
		imageMode.Store("json_with_usage")
		rec, obs := call("/v1/images/generations", `{"model":"gpt-image-1","prompt":"sunset"}`)
		if rec.Code != http.StatusOK || len(obs.Attempts) != 1 {
			t.Fatalf("status=%d attempts=%d", rec.Code, len(obs.Attempts))
		}
		if u := obs.Attempts[0].Usage; u == nil || u.Role != "image" || u.Counters["input"].Value != "12" || u.Counters["output"].Value != "34" || u.Counters["total"].Value != "46" {
			t.Fatalf("unexpected image usage: %+v", u)
		}
		imageMode.Store("json_without_usage")
		rec, obs = call("/v1/images/generations", `{"model":"dall-e-3","prompt":"sunset"}`)
		if rec.Code != http.StatusOK || len(obs.Attempts) != 1 {
			t.Fatalf("status=%d attempts=%d", rec.Code, len(obs.Attempts))
		}
		if obs.Attempts[0].Usage != nil || obs.Attempts[0].Report.Issue != "" {
			t.Fatalf("expected optional usage absent without issue, got usage=%+v report=%+v", obs.Attempts[0].Usage, obs.Attempts[0].Report)
		}
	})

	t.Run("images_generations_sse_precommit", func(t *testing.T) {
		imageMode.Store("sse_precommit")
		rec, obs := call("/v1/images/generations", `{"model":"gpt-image-1","prompt":"sunset","stream":true}`)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), ": keep-alive\n\n") || !strings.Contains(rec.Body.String(), "image_generation.completed") {
			t.Fatalf("status=%d body=%q", rec.Code, rec.Body.String())
		}
		att := obs.Attempts[0]
		if att.Report.Terminal != "completed" || att.Usage == nil || att.Usage.Role != "image" || att.Usage.Completeness != "complete" || att.Usage.Counters["total"].Value != "100" {
			t.Fatalf("unexpected sse image attempt: %+v", att)
		}
		if group, ok := att.UsageGroup(); !ok || group.Semantics != "openai/images_generations" {
			t.Fatalf("unexpected usage group: %+v ok=%v", group, ok)
		}
	})

	t.Run("audio_speech_binary_passthrough_skips_body_buffer_and_observation", func(t *testing.T) {
		speechMode.Store("binary")
		rec, obs := call("/v1/audio/speech", `{"model":"gpt-4o-mini-tts","input":"hello","voice":"alloy"}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%q", rec.Code, rec.Body.String())
		}
		if rec.Header().Get("X-Headers-Hook") != "ran" {
			t.Fatalf("expected response_headers hook to run, headers=%v", rec.Header())
		}
		if !bytes.Equal(rec.Body.Bytes(), largeAudio) {
			t.Fatalf("binary payload mismatch: got %d bytes, want %d", rec.Body.Len(), len(largeAudio))
		}
		att := obs.Attempts[0]
		if att.Report.Observation != "not_applicable" || att.Report.Issue != "" || att.Usage != nil {
			t.Fatalf("expected not_applicable zero-buffer observation, got report=%+v usage=%+v", att.Report, att.Usage)
		}
	})

	t.Run("audio_speech_binary_still_runs_attempt_result_retry", func(t *testing.T) {
		binaryRetryAttempt.Store(0)
		speechMode.Store("binary_retry")
		rec, obs := call("/v1/audio/speech", `{"model":"gpt-4o-mini-tts","input":"hello","voice":"alloy"}`)
		if rec.Code != http.StatusOK || binaryRetryAttempt.Load() != 2 || len(obs.Attempts) != 2 {
			t.Fatalf("status=%d calls=%d attempts=%d", rec.Code, binaryRetryAttempt.Load(), len(obs.Attempts))
		}
		if !bytes.Equal(rec.Body.Bytes(), largeAudio) {
			t.Fatalf("retried binary payload mismatch: got %d bytes", rec.Body.Len())
		}
		if obs.Attempts[0].Report.Observation != "partial" || obs.Attempts[0].Report.Issue != "transport_incomplete" ||
			obs.Attempts[1].Report.Observation != "not_applicable" || obs.Attempts[1].Report.Issue != "" {
			t.Fatalf("unexpected binary reports: %+v / %+v", obs.Attempts[0].Report, obs.Attempts[1].Report)
		}
	})

	t.Run("audio_speech_sse_stream_format_precommit", func(t *testing.T) {
		// Verify stream_format detection directly.
		op := operation{native: database.NativeOpenAI, endpoint: database.NativeEndpoint{Version: "v1", Operation: database.OperationAudioSpeech}}
		req := httptest.NewRequest(http.MethodPost, "/v1/audio/speech", nil)
		if !isStreamingRequest(op, req, []byte(`{"model":"gpt-4o-mini-tts","stream_format":"sse"}`)) {
			t.Fatal("expected stream_format=sse to be streaming")
		}
		if isStreamingRequest(op, req, []byte(`{"model":"gpt-4o-mini-tts","stream_format":"audio"}`)) {
			t.Fatal("expected stream_format=audio not to be streaming")
		}
		if isStreamingRequest(op, req, []byte(`{"model":"gpt-4o-mini-tts","stream":true}`)) {
			t.Fatal("expected stream:true alone not to enable SSE for audio_speech")
		}

		speechMode.Store("sse_precommit")
		rec, obs := call("/v1/audio/speech", `{"model":"gpt-4o-mini-tts","input":"hello","voice":"alloy","stream_format":"sse"}`)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), ": keep-alive\n\n") || !strings.Contains(rec.Body.String(), "speech.audio.done") {
			t.Fatalf("status=%d body=%q", rec.Code, rec.Body.String())
		}
		att := obs.Attempts[0]
		if att.Report.Terminal != "done" || att.Usage == nil || att.Usage.Role != "audio" || att.Usage.Completeness != "complete" || att.Usage.Counters["total"].Value != "40" {
			t.Fatalf("unexpected audio sse attempt: %+v", att)
		}
		if group, ok := att.UsageGroup(); !ok || group.Semantics != "openai/audio_speech" {
			t.Fatalf("unexpected usage group: %+v ok=%v", group, ok)
		}
	})

	t.Run("moderations", func(t *testing.T) {
		rec, obs := call("/v1/moderations", `{"model":"omni-moderation-latest","input":"hello"}`)
		if rec.Code != http.StatusOK || len(obs.Attempts) != 1 {
			t.Fatalf("status=%d attempts=%d", rec.Code, len(obs.Attempts))
		}
		att := obs.Attempts[0]
		if att.ReportedModel != "omni-moderation-latest" || att.Usage != nil || att.Report.Issue != "" {
			t.Fatalf("unexpected moderation attempt: %+v", att)
		}
		if group, ok := att.UsageGroup(); !ok || group.Semantics != "openai/moderations" {
			t.Fatalf("unexpected usage group: %+v ok=%v", group, ok)
		}
	})
}

func TestGeminiEmbedDualModelValidationAndMapping(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "gemini_embed.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Initialize(ctx, "fixture", []byte("fixture password")); err != nil {
		t.Fatal(err)
	}

	type received struct {
		path            string
		contentEncoding string
		body            []byte
	}
	calls := make(chan received, 16)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		calls <- received{path: req.URL.EscapedPath(), contentEncoding: req.Header.Get("Content-Encoding"), body: body}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"embedding":{"values":[0.1,0.2]}}`)
	}))
	t.Cleanup(upstream.Close)

	// Policy that injects a mismatched body model only when header X-Corrupt-Body is set.
	corruptPolicy := `def prepare_request(ctx):
    if ctx.headers.get("x-corrupt-body") == ["embed"]:
        return {"body": {"bytes": "{\"model\":\"models/other-model\",\"content\":{}}"}}
    if ctx.headers.get("x-corrupt-body") == ["batch"]:
        return {"body": {"bytes": "{\"requests\":[{\"model\":\"other-model\",\"content\":{}}]}"}}
`
	policyID, err := store.CreatePolicy(ctx, database.PolicyInput{Source: corruptPolicy})
	if err != nil {
		t.Fatal(err)
	}

	_, secret, err := store.CreateMinimalAccess(ctx, database.NewMinimalAccess{
		Upstream: database.UpstreamConfig{
			PolicyBindings: []database.PolicyBinding{{PolicyID: strconv.FormatInt(policyID, 10), Enabled: true}},
			Connections: map[database.NativeInterface]database.UpstreamConnection{
				database.NativeGemini: {
					BaseURL: upstream.URL,
					Endpoints: map[database.NativeEndpoint]string{
						{Version: "v1", Operation: database.OperationEmbedContent}:          "/v1/models/{model}:embedContent",
						{Version: "v1beta", Operation: database.OperationEmbedContent}:      "/v1beta/models/{model}:embedContent",
						{Version: "v1", Operation: database.OperationBatchEmbedContents}:    "/v1/models/{model}:batchEmbedContents",
						{Version: "v1beta", Operation: database.OperationBatchEmbedContents}: "/v1beta/models/{model}:batchEmbedContents",
					},
				},
			},
		},
		Credential: database.NewMinimalAccessCredential{
			Material: "gemini-key",
			Authentication: map[database.NativeInterface]database.UpstreamAuth{
				database.NativeGemini: {Mode: database.UpstreamAuthBearer},
			},
			ModelAccess: map[database.NativeInterface]database.ModelAccess{
				database.NativeGemini: {Mode: database.ModelAccessDiscovery, Models: []string{"wire-embed"}},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreatePublicModel(ctx, database.NewPublicModel{
		RequestName: "pub-embed",
		Rules:       []database.NewModelRule{{ModelMatch: database.ModelMatch{Mode: "exact", Pattern: "wire-embed"}, Enabled: new(true)}},
	}); err != nil {
		t.Fatal(err)
	}
	runtime := NewRuntime(store)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}

	gzipBytes := func(raw string) []byte {
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		_, _ = io.WriteString(zw, raw)
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}

	for _, version := range []string{"v1", "v1beta"} {
		t.Run(version+"_embedContent_sync_mapping_and_prefix_preservation", func(t *testing.T) {
			// Prefixed models/pub-embed -> models/wire-embed, preserving unrelated bytes verbatim.
			raw := "{\n  \"model\" : \"models/pub-embed\",\n  \"title\": \"\\u0041\",\n  \"score\": 1.00,\n  \"content\": {\"parts\": [{\"text\": \"hello\"}]}\n}"
			req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/%s/models/pub-embed:embedContent", version), strings.NewReader(raw))
			req.Header.Set("X-Goog-Api-Key", secret)
			rec := httptest.NewRecorder()
			runtime.ServeHTTP(rec, req)
			obs := drainObservation(t, runtime)
			if rec.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			got := <-calls
			wantBody := strings.Replace(raw, `"models/pub-embed"`, `"models/wire-embed"`, 1)
			if got.path != fmt.Sprintf("/%s/models/wire-embed:embedContent", version) || string(got.body) != wantBody {
				t.Fatalf("got path=%q body=%q\nwant body=%q", got.path, string(got.body), wantBody)
			}
			if obs.Attempts[0].Report.Observation != "not_applicable" || obs.Attempts[0].Report.Issue != "" {
				t.Fatalf("unexpected embedContent observation: %+v", obs.Attempts[0].Report)
			}
			if group, ok := obs.Attempts[0].UsageGroup(); !ok || group.Semantics != "gemini/embeddings" {
				t.Fatalf("unexpected usage group: %+v ok=%v", group, ok)
			}

			// Bare pub-embed -> bare wire-embed.
			bareRaw := `{"model":"pub-embed","content":{"parts":[{"text":"hi"}]}}`
			req = httptest.NewRequest(http.MethodPost, fmt.Sprintf("/%s/models/pub-embed:embedContent", version), strings.NewReader(bareRaw))
			req.Header.Set("X-Goog-Api-Key", secret)
			rec = httptest.NewRecorder()
			runtime.ServeHTTP(rec, req)
			_ = drainObservation(t, runtime)
			if rec.Code != http.StatusOK {
				t.Fatalf("bare status=%d body=%s", rec.Code, rec.Body.String())
			}
			got = <-calls
			if string(got.body) != `{"model":"wire-embed","content":{"parts":[{"text":"hi"}]}}` {
				t.Fatalf("bare body=%s", got.body)
			}

			// Absent body model keeps original gzipped payload bytes untouched.
			gz := gzipBytes(`{"content":{"parts":[{"text":"no-model"}]}}`)
			req = httptest.NewRequest(http.MethodPost, fmt.Sprintf("/%s/models/pub-embed:embedContent", version), bytes.NewReader(gz))
			req.Header.Set("X-Goog-Api-Key", secret)
			req.Header.Set("Content-Encoding", "gzip")
			rec = httptest.NewRecorder()
			runtime.ServeHTTP(rec, req)
			_ = drainObservation(t, runtime)
			if rec.Code != http.StatusOK {
				t.Fatalf("gzip status=%d body=%s", rec.Code, rec.Body.String())
			}
			got = <-calls
			if got.contentEncoding != "gzip" || !bytes.Equal(got.body, gz) {
				t.Fatalf("expected untouched gzip body, encoding=%q len=%d", got.contentEncoding, len(got.body))
			}
		})

		t.Run(version+"_batchEmbedContents_sync_mapping_and_byte_preservation", func(t *testing.T) {
			raw := "{\n  \"requests\": [\n    { \"model\" : \"models/pub-embed\", \"title\": \"\\u0041\", \"score\": 1.00 },\n    { \"content\": {\"parts\":[{\"text\":\"omitted\"}]}, \"keep\": 2.50 },\n    { \"model\": \"pub-embed\", \"content\": {\"parts\":[{\"text\":\"bare\"}]} }\n  ]\n}"
			req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/%s/models/pub-embed:batchEmbedContents", version), strings.NewReader(raw))
			req.Header.Set("X-Goog-Api-Key", secret)
			rec := httptest.NewRecorder()
			runtime.ServeHTTP(rec, req)
			obs := drainObservation(t, runtime)
			if rec.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			got := <-calls
			wantBody := strings.Replace(raw, `"models/pub-embed"`, `"models/wire-embed"`, 1)
			wantBody = strings.Replace(wantBody, `"pub-embed"`, `"wire-embed"`, 1)
			if got.path != fmt.Sprintf("/%s/models/wire-embed:batchEmbedContents", version) || string(got.body) != wantBody {
				t.Fatalf("got path=%q body=%q\nwant body=%q", got.path, string(got.body), wantBody)
			}
			if obs.Attempts[0].Report.Observation != "not_applicable" || obs.Attempts[0].Report.Issue != "" {
				t.Fatalf("unexpected batchEmbedContents observation: %+v", obs.Attempts[0].Report)
			}

			// No element carries model -> gzipped payload untouched.
			gz := gzipBytes(`{"requests":[{"content":{"parts":[{"text":"a"}]}},{"content":{"parts":[{"text":"b"}]}}]}`)
			req = httptest.NewRequest(http.MethodPost, fmt.Sprintf("/%s/models/pub-embed:batchEmbedContents", version), bytes.NewReader(gz))
			req.Header.Set("X-Goog-Api-Key", secret)
			req.Header.Set("Content-Encoding", "gzip")
			rec = httptest.NewRecorder()
			runtime.ServeHTTP(rec, req)
			_ = drainObservation(t, runtime)
			if rec.Code != http.StatusOK {
				t.Fatalf("gzip batch status=%d body=%s", rec.Code, rec.Body.String())
			}
			got = <-calls
			if got.contentEncoding != "gzip" || !bytes.Equal(got.body, gz) {
				t.Fatalf("expected untouched gzip batch body, encoding=%q", got.contentEncoding)
			}
		})
	}

	// Rejection cases: conflict, malformed, duplicate key, non-array, non-object element.
	invalidCases := []struct {
		name string
		path string
		body string
	}{
		{"embed_conflict", "/v1/models/pub-embed:embedContent", `{"model":"models/wrong"}`},
		{"embed_empty_model", "/v1/models/pub-embed:embedContent", `{"model":""}`},
		{"embed_non_string_model", "/v1/models/pub-embed:embedContent", `{"model":123}`},
		{"embed_duplicate_model", "/v1/models/pub-embed:embedContent", `{"model":"pub-embed","model":"pub-embed"}`},
		{"batch_conflict_second_item", "/v1/models/pub-embed:batchEmbedContents", `{"requests":[{"model":"models/pub-embed"},{"model":"models/wrong"}]}`},
		{"batch_requests_not_array", "/v1/models/pub-embed:batchEmbedContents", `{"requests":{"model":"pub-embed"}}`},
		{"batch_element_not_object", "/v1/models/pub-embed:batchEmbedContents", `{"requests":[123]}`},
		{"batch_element_empty_model", "/v1/models/pub-embed:batchEmbedContents", `{"requests":[{"model":""}]}`},
		{"batch_element_duplicate_model", "/v1/models/pub-embed:batchEmbedContents", `{"requests":[{"model":"pub-embed","model":"pub-embed"}]}`},
		{"batch_duplicate_requests_key", "/v1/models/pub-embed:batchEmbedContents", `{"requests":[],"requests":[]}`},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			req.Header.Set("X-Goog-Api-Key", secret)
			rec := httptest.NewRecorder()
			runtime.ServeHTTP(rec, req)
			_ = drainObservation(t, runtime)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status=%d want 400 body=%s", rec.Code, rec.Body.String())
			}
			select {
			case leaked := <-calls:
				t.Fatalf("invalid request reached upstream: %+v", leaked)
			default:
			}
		})
	}

	// Policy prepare_request corrupting body model must be rejected by geminiNeedsBodyModelCheck.
	for _, tc := range []struct {
		name   string
		path   string
		header string
		body   string
	}{
		{"policy_corrupt_embed", "/v1/models/pub-embed:embedContent", "embed", `{"model":"models/pub-embed"}`},
		{"policy_corrupt_batch", "/v1/models/pub-embed:batchEmbedContents", "batch", `{"requests":[{"model":"models/pub-embed"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			req.Header.Set("X-Goog-Api-Key", secret)
			req.Header.Set("X-Corrupt-Body", tc.header)
			rec := httptest.NewRecorder()
			runtime.ServeHTTP(rec, req)
			_ = drainObservation(t, runtime)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "policy_failure") {
				t.Fatalf("status=%d want 400 policy_failure body=%s", rec.Code, rec.Body.String())
			}
			select {
			case leaked := <-calls:
				t.Fatalf("corrupted policy request reached upstream: %+v", leaked)
			default:
			}
		})
	}
}

func TestOpenAIResponsesAndChatCompletionsIsolation(t *testing.T) {
	prevInterval := sseKeepAliveInterval
	sseKeepAliveInterval = func(routing database.Routing) time.Duration {
		if routing.SSEKeepAliveIntervalSec <= 0 {
			return 0
		}
		return 25 * time.Millisecond
	}
	t.Cleanup(func() { sseKeepAliveInterval = prevInterval })

	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "openai_isolation.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Initialize(ctx, "fixture", []byte("fixture password")); err != nil {
		t.Fatal(err)
	}

	var mode atomic.Value
	mode.Store("normal")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch mode.Load().(string) {
		case "precommit_error":
			time.Sleep(60 * time.Millisecond)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"message":"boom"}`)
		case "rate_limit_responses":
			if req.URL.Path == "/v1/responses" {
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = io.WriteString(w, `{"error":{"message":"slow down"}}`)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"chat-ok","model":"shared-model"}`)
		case "rate_limit_chat":
			if req.URL.Path == "/v1/chat/completions" {
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = io.WriteString(w, `{"error":{"message":"slow down"}}`)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"object":"list","model":"shared-model","data":[],"usage":{"prompt_tokens":3,"total_tokens":3}}`)
		default:
			w.Header().Set("Content-Type", "application/json")
			if req.URL.Path == "/v1/responses" {
				_, _ = io.WriteString(w, `{"id":"resp-isolated-1","model":"shared-model"}`)
				return
			}
			_, _ = io.WriteString(w, `{"id":"ok","model":"shared-model"}`)
		}
	}))
	t.Cleanup(upstream.Close)

	ids, secret, err := store.CreateMinimalAccess(ctx, database.NewMinimalAccess{
		Upstream: database.UpstreamConfig{
			RuntimeSettings: database.UpstreamRuntime{
				CooldownMilliseconds: 60_000,
				CooldownStatuses:     []int{http.StatusTooManyRequests},
			},
			Connections: map[database.NativeInterface]database.UpstreamConnection{
				database.NativeOpenAI: {
					BaseURL: upstream.URL,
					Endpoints: map[database.NativeEndpoint]string{
						{Version: "v1", Operation: database.OperationResponses}:        "/v1/responses",
						{Version: "v1", Operation: database.OperationResponsesCompact}: "/v1/responses/compact",
						{Version: "v1", Operation: database.OperationChatCompletions}:  "/v1/chat/completions",
						{Version: "v1", Operation: database.OperationEmbeddings}:       "/v1/embeddings",
					},
				},
			},
		},
		Credential: database.NewMinimalAccessCredential{
			Material: "cred-1",
			Authentication: map[database.NativeInterface]database.UpstreamAuth{
				database.NativeOpenAI: {Mode: database.UpstreamAuthBearer},
			},
			ModelAccess: map[database.NativeInterface]database.ModelAccess{
				database.NativeOpenAI: {Mode: database.ModelAccessDiscovery, ResponseScope: "shared-team"},
			},
		},
		NativePassthroughMode: database.NativePassthroughAny,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Add a second credential sharing the same ResponseScope to verify shared scope on NativeOpenAI.
	if _, err := store.CreateUpstreamCredential(ctx, database.NewUpstreamCredential{
		UpstreamID: ids.UpstreamID,
		Material:   "cred-2",
		Authentication: map[database.NativeInterface]database.UpstreamAuth{
			database.NativeOpenAI: {Mode: database.UpstreamAuthBearer},
		},
		ModelAccess: map[database.NativeInterface]database.ModelAccess{
			database.NativeOpenAI: {Mode: database.ModelAccessDiscovery, ResponseScope: "shared-team"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	_, marks, err := store.GetRequestProfileForEdit(ctx, ids.RequestProfileID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateRequestProfile(ctx, ids.RequestProfileID, database.RequestProfileEdit{
		Routing: &database.FieldEdit[database.Routing]{
			Baseline: marks.Routing,
			Value: database.Routing{
				TrackResponses:          true,
				SSEKeepAliveIntervalSec: 1,
				SSEKeepAlivePrecommit:   true,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	runtime := NewRuntime(store)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}

	post := func(path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+secret)
		rec := httptest.NewRecorder()
		runtime.ServeHTTP(rec, req)
		_ = drainObservation(t, runtime)
		return rec
	}

	t.Run("distinct_precommit_sse_error_frames", func(t *testing.T) {
		mode.Store("precommit_error")
		respRec := post("/v1/responses", `{"model":"shared-model","stream":true}`)
		if respRec.Code != http.StatusOK || !strings.Contains(respRec.Body.String(), ": keep-alive\n\n") ||
			!strings.Contains(respRec.Body.String(), "event: error\ndata: ") || !strings.Contains(respRec.Body.String(), `"type":"error"`) {
			t.Fatalf("unexpected responses precommit error: %d %q", respRec.Code, respRec.Body.String())
		}

		chatRec := post("/v1/chat/completions", `{"model":"shared-model","stream":true}`)
		if chatRec.Code != http.StatusOK || !strings.Contains(chatRec.Body.String(), ": keep-alive\n\n") ||
			strings.Contains(chatRec.Body.String(), "event: error") || strings.Contains(chatRec.Body.String(), "[DONE]") {
			t.Fatalf("unexpected chat precommit error: %d %q", chatRec.Code, chatRec.Body.String())
		}
		_, dataLine, ok := strings.Cut(chatRec.Body.String(), "data: ")
		if !ok {
			t.Fatalf("missing data frame in chat precommit error: %q", chatRec.Body.String())
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(strings.TrimSpace(dataLine)), &payload); err != nil || payload["error"] == nil {
			t.Fatalf("expected chat error JSON payload, got %q err=%v", dataLine, err)
		}
	})

	t.Run("strict_responses_continuation_only_applies_to_responses_operation", func(t *testing.T) {
		mode.Store("normal")
		// Bind resp-isolated-1 via /v1/responses.
		if rec := post("/v1/responses", `{"model":"shared-model"}`); rec.Code != http.StatusOK {
			t.Fatalf("initial responses failed: %d %s", rec.Code, rec.Body.String())
		}
		// Continuing with bound ID succeeds.
		if rec := post("/v1/responses", `{"model":"shared-model","previous_response_id":"resp-isolated-1"}`); rec.Code != http.StatusOK {
			t.Fatalf("bound continuation failed: %d %s", rec.Code, rec.Body.String())
		}
		// Unknown previous_response_id on /v1/responses is rejected with 503 continuation_unavailable.
		if rec := post("/v1/responses", `{"model":"shared-model","previous_response_id":"unknown-id"}`); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "continuation_unavailable") {
			t.Fatalf("unknown responses continuation should fail 503, got %d %s", rec.Code, rec.Body.String())
		}
		// Same unknown previous_response_id on /v1/chat/completions and /v1/responses/compact is NOT blocked.
		for _, otherPath := range []string{"/v1/chat/completions", "/v1/responses/compact"} {
			if rec := post(otherPath, `{"model":"shared-model","previous_response_id":"unknown-id"}`); rec.Code != http.StatusOK {
				t.Fatalf("%s should not enforce strict Responses continuation: %d %s", otherPath, rec.Code, rec.Body.String())
			}
		}
	})

	t.Run("cooldown_isolation_between_openai_operations", func(t *testing.T) {
		// Trigger 429 cooldown on /v1/responses for shared-model.
		mode.Store("rate_limit_responses")
		if rec := post("/v1/responses", `{"model":"shared-model"}`); rec.Code != http.StatusTooManyRequests {
			t.Fatalf("expected 429 on responses, got %d %s", rec.Code, rec.Body.String())
		}
		// Second /v1/responses hits cooldown -> 503 no_target.
		if rec := post("/v1/responses", `{"model":"shared-model"}`); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "no_target") {
			t.Fatalf("expected responses cooldown 503 no_target, got %d %s", rec.Code, rec.Body.String())
		}
		// /v1/chat/completions on the exact same credential & wire model is NOT cooled down.
		if rec := post("/v1/chat/completions", `{"model":"shared-model"}`); rec.Code != http.StatusOK {
			t.Fatalf("chat_completions should not be affected by responses cooldown: %d %s", rec.Code, rec.Body.String())
		}

		// Now trigger 429 cooldown on /v1/chat/completions and verify /v1/embeddings stays unaffected.
		mode.Store("rate_limit_chat")
		if rec := post("/v1/chat/completions", `{"model":"shared-model"}`); rec.Code != http.StatusTooManyRequests {
			t.Fatalf("expected 429 on chat, got %d %s", rec.Code, rec.Body.String())
		}
		if rec := post("/v1/chat/completions", `{"model":"shared-model"}`); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "no_target") {
			t.Fatalf("expected chat cooldown 503 no_target, got %d %s", rec.Code, rec.Body.String())
		}
		if rec := post("/v1/embeddings", `{"model":"shared-model","input":"ok"}`); rec.Code != http.StatusOK {
			t.Fatalf("embeddings should not be affected by chat cooldown: %d %s", rec.Code, rec.Body.String())
		}
	})
}
