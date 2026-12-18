package gateway

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"relay-leaf/backend/internal/database"
)

func TestNativeProtocolMatrix(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "native.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Initialize(ctx, "fixture", []byte("fixture password")); err != nil {
		t.Fatal(err)
	}
	type observed struct {
		path, query, auth, key, contentEncoding string
		body                                    []byte
	}
	calls := make(chan observed, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		calls <- observed{req.URL.EscapedPath(), req.URL.RawQuery, req.Header.Get("Authorization"), req.Header.Get("X-Goog-Api-Key"), req.Header.Get("Content-Encoding"), body}
		_, _ = io.WriteString(w, "{}")
	}))
	defer upstream.Close()
	matrix := []struct {
		native                   database.NativeInterface
		op                       database.NativeOperation
		version, ingress, egress string
	}{
		{database.NativeOpenAI, database.OperationResponses, "v1", "/v1/responses", "/responses"},
		{database.NativeOpenAI, database.OperationResponsesCompact, "v1", "/v1/responses/compact", "/compact"},
		{database.NativeOpenAI, database.OperationResponsesInputTokens, "v1", "/v1/responses/input_tokens", "/responses/input_tokens"},
		{database.NativeOpenAI, database.OperationChatCompletions, "v1", "/v1/chat/completions", "/chat"},
		{database.NativeOpenAI, database.OperationEmbeddings, "v1", "/v1/embeddings", "/embeddings"},
		{database.NativeOpenAI, database.OperationImagesGenerations, "v1", "/v1/images/generations", "/images/generations"},
		{database.NativeOpenAI, database.OperationAudioSpeech, "v1", "/v1/audio/speech", "/audio/speech"},
		{database.NativeOpenAI, database.OperationModerations, "v1", "/v1/moderations", "/moderations"},
		{database.NativeAnthropic, database.OperationMessages, "v1", "/v1/messages", "/messages"},
		{database.NativeAnthropic, database.OperationCountTokens, "v1", "/v1/messages/count_tokens", "/count"},
	}
	for _, version := range []string{"v1", "v1beta"} {
		for verb, op := range map[string]database.NativeOperation{
			"generateContent":       database.OperationGenerate,
			"streamGenerateContent": database.OperationStreamGenerateContent,
			"countTokens":           database.OperationCountTokens,
			"embedContent":          database.OperationEmbedContent,
			"batchEmbedContents":    database.OperationBatchEmbedContents,
		} {
			matrix = append(matrix, struct {
				native                   database.NativeInterface
				op                       database.NativeOperation
				version, ingress, egress string
			}{
				database.NativeGemini, op, version, "/" + version + "/models/wire:" + verb, "/" + version + "/models/{model}:" + verb,
			})
		}
	}
	connections := map[database.NativeInterface]database.UpstreamConnection{}
	auth := map[database.NativeInterface]database.UpstreamAuth{}
	access := map[database.NativeInterface]database.ModelAccess{}
	for _, entry := range matrix {
		conn := connections[entry.native]
		if conn.Endpoints == nil {
			conn = database.UpstreamConnection{BaseURL: upstream.URL + "/provider", Endpoints: map[database.NativeEndpoint]string{}}
		}
		conn.Endpoints[database.NativeEndpoint{Version: entry.version, Operation: entry.op}] = entry.egress
		connections[entry.native] = conn
		auth[entry.native] = database.UpstreamAuth{Mode: database.UpstreamAuthBearer}
		access[entry.native] = database.ModelAccess{Mode: database.ModelAccessDiscovery, Models: []string{"wire", "mapped"}}
	}
	_, secret, err := store.CreateMinimalAccess(ctx, database.NewMinimalAccess{
		Upstream:   database.UpstreamConfig{Connections: connections},
		Credential: database.NewMinimalAccessCredential{Material: "upstream-fixture", Authentication: auth, ModelAccess: access}, NativePassthroughMode: database.NativePassthroughAny,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreatePublicModel(ctx, database.NewPublicModel{RequestName: "public", Rules: []database.NewModelRule{{ModelMatch: database.ModelMatch{Mode: "exact", Pattern: "mapped"}}}}); err != nil {
		t.Fatal(err)
	}
	runtime := NewRuntime(store)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	for _, entry := range matrix {
		t.Run(entry.ingress, func(t *testing.T) {
			path := entry.ingress
			body := `{ "model" : "wire", "untouched": true }`
			expectedQuery := ""
			if entry.native == database.NativeGemini {
				body = `{ "contents" : [] }`
			}
			if entry.op == database.OperationStreamGenerateContent {
				expectedQuery = "alt=sse"
			}
			if entry.native == database.NativeGemini {
				if expectedQuery == "" {
					path += "?"
				} else {
					path += "?" + expectedQuery + "&"
				}
				path += "key=" + secret
			}
			var compressed bytes.Buffer
			writer := gzip.NewWriter(&compressed)
			_, _ = io.WriteString(writer, body)
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(compressed.Bytes()))
			req.Header.Set("Content-Encoding", "gzip")
			if entry.native != database.NativeGemini {
				req.Header.Set("Authorization", "Bearer "+secret)
			}
			result := httptest.NewRecorder()
			runtime.ServeHTTP(result, req)
			if result.Code != 200 {
				t.Fatalf("request %d %s", result.Code, result.Body)
			}
			actual := <-calls
			if actual.path != "/provider"+strings.ReplaceAll(entry.egress, "{model}", "wire") || actual.query != expectedQuery ||
				actual.auth != "Bearer upstream-fixture" || actual.key != "" || actual.contentEncoding != "gzip" || !bytes.Equal(actual.body, compressed.Bytes()) {
				t.Fatalf("wrong upstream shape: %+v", actual)
			}
		})
	}
	for _, version := range []string{"v1", "v1beta"} {
		path := fmt.Sprintf("/%s/models/public:countTokens", version)
		body := `{ "generateContentRequest" : { "model" : "models/public", "contents": [] } }`
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("X-Goog-Api-Key", secret)
		result := httptest.NewRecorder()
		runtime.ServeHTTP(result, req)
		if result.Code != 200 {
			t.Fatalf("Gemini mapped request %d %s", result.Code, result.Body)
		}
		actual := <-calls
		if actual.path != "/provider/"+version+"/models/mapped:countTokens" || !strings.Contains(string(actual.body), `"models/mapped"`) || actual.key != "" {
			t.Fatalf("mapping diverged: %+v", actual)
		}
	}
}
