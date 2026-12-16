package gateway

import (
	"bytes"
	"compress/gzip"
	"net/http"
	"net/http/httptest"
	"testing"

	"relay-leaf/backend/internal/database"
)

func TestIsDataPlanePath(t *testing.T) {
	cases := []struct {
		name string
		path string
		want bool
	}{
		// Supported and future/unsupported data-plane version prefixes.
		{name: "v1_root_slash", path: "/v1/", want: true},
		{name: "v1_chat_completions", path: "/v1/chat/completions", want: true},
		{name: "v1_models", path: "/v1/models", want: true},
		{name: "v1_audio_transcriptions", path: "/v1/audio/transcriptions", want: true},
		{name: "v1beta_gemini", path: "/v1beta/models/gemini-2.5-flash:generateContent", want: true},
		{name: "v1alpha_gemini", path: "/v1alpha/models/gemini-2.5-flash:generateContent", want: true},
		{name: "v2_chat_completions", path: "/v2/chat/completions", want: true},
		{name: "v1beta1_models", path: "/v1beta1/models", want: true},
		{name: "v1p1beta1_models", path: "/v1p1beta1/models", want: true},
		{name: "v0_path", path: "/v0/test", want: true},
		{name: "v10_path", path: "/v10/responses", want: true},

		// Non-data-plane site, scanner, and malformed version paths.
		{name: "empty", path: "", want: false},
		{name: "missing_leading_slash", path: "v1/chat/completions", want: false},
		{name: "root", path: "/", want: false},
		{name: "double_leading_slash", path: "//v1/chat/completions", want: false},
		{name: "favicon", path: "/favicon.ico", want: false},
		{name: "robots", path: "/robots.txt", want: false},
		{name: "well_known", path: "/.well-known/appspecific/com.chrome.devtools.json", want: false},
		{name: "dotenv", path: "/.env", want: false},
		{name: "wp_login", path: "/wp-login.php", want: false},
		{name: "vendor_phpunit", path: "/vendor/phpunit", want: false},
		{name: "version_info", path: "/version/info", want: false},
		{name: "bare_v_slash", path: "/v/", want: false},
		{name: "v1_without_trailing_slash", path: "/v1", want: false},
		{name: "v1_php_without_slash", path: "/v1.php", want: false},
		{name: "v1_php_with_slash", path: "/v1.php/index", want: false},
		{name: "uppercase_V1", path: "/V1/chat/completions", want: false},
		{name: "uppercase_letter_in_suffix", path: "/v1Beta/models", want: false},
		{name: "hyphen_in_version", path: "/v1-beta/models", want: false},
		{name: "underscore_in_version", path: "/v1_beta/models", want: false},
		{name: "escaped_slash_in_version", path: "/v1%2Fchat/completions", want: false},
		{name: "management_api", path: "/api/admin/v1/status", want: false},
		{name: "admin_web", path: "/admin/", want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsDataPlanePath(tc.path); got != tc.want {
				t.Fatalf("IsDataPlanePath(%q) = %v, want %v", tc.path, got, tc.want)
			}
		})
	}
}

func TestIsDataPlanePathCoversAllTwentySupportedRoutes(t *testing.T) {
	supported := []string{
		"/v1/responses",
		"/v1/responses/compact",
		"/v1/responses/input_tokens",
		"/v1/chat/completions",
		"/v1/embeddings",
		"/v1/images/generations",
		"/v1/audio/speech",
		"/v1/moderations",
		"/v1/messages",
		"/v1/messages/count_tokens",
		"/v1/models/gemini-2.5-flash:generateContent",
		"/v1/models/gemini-2.5-flash:streamGenerateContent",
		"/v1/models/gemini-2.5-flash:countTokens",
		"/v1/models/gemini-2.5-flash:embedContent",
		"/v1/models/gemini-2.5-flash:batchEmbedContents",
		"/v1beta/models/gemini-2.5-flash:generateContent",
		"/v1beta/models/gemini-2.5-flash:streamGenerateContent",
		"/v1beta/models/gemini-2.5-flash:countTokens",
		"/v1beta/models/gemini-2.5-flash:embedContent",
		"/v1beta/models/gemini-2.5-flash:batchEmbedContents",
	}
	if len(supported) != 20 {
		t.Fatalf("expected 20 supported routes, got %d", len(supported))
	}

	for _, path := range supported {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		if _, ok := identifyOperation(req); !ok {
			t.Errorf("identifyOperation(POST %q) = false, want true", path)
		}
		if !IsDataPlanePath(req.URL.EscapedPath()) {
			t.Errorf("IsDataPlanePath(%q) = false, want true", req.URL.EscapedPath())
		}
	}
}

func TestInspectReasoningEffort(t *testing.T) {
	gzipBytes := func(raw string) []byte {
		var buf bytes.Buffer
		w := gzip.NewWriter(&buf)
		_, _ = w.Write([]byte(raw))
		_ = w.Close()
		return buf.Bytes()
	}

	opResponses := operation{native: database.NativeOpenAI, endpoint: database.NativeEndpoint{Version: database.NativeVersionV1, Operation: database.OperationResponses}}
	opChat := operation{native: database.NativeOpenAI, endpoint: database.NativeEndpoint{Version: database.NativeVersionV1, Operation: database.OperationChatCompletions}}
	opEmbeddings := operation{native: database.NativeOpenAI, endpoint: database.NativeEndpoint{Version: database.NativeVersionV1, Operation: database.OperationEmbeddings}}
	opAnthropic := operation{native: database.NativeAnthropic, endpoint: database.NativeEndpoint{Version: database.NativeVersionV1, Operation: database.OperationMessages}}
	opGeminiGen := operation{native: database.NativeGemini, endpoint: database.NativeEndpoint{Version: database.NativeVersionV1Beta, Operation: database.OperationGenerate}}
	opGeminiStream := operation{native: database.NativeGemini, endpoint: database.NativeEndpoint{Version: database.NativeVersionV1Beta, Operation: database.OperationStreamGenerateContent}}

	cases := []struct {
		name     string
		op       operation
		encoding string
		body     []byte
		want     string
	}{
		{name: "openai_responses_effort", op: opResponses, body: []byte(`{"model":"o3","reasoning":{"effort":"HIGH"}}`), want: "HIGH"},
		{name: "openai_responses_missing", op: opResponses, body: []byte(`{"model":"o3"}`), want: ""},
		{name: "openai_responses_non_string", op: opResponses, body: []byte(`{"reasoning":{"effort":123}}`), want: ""},
		{name: "openai_chat_effort", op: opChat, body: []byte(`{"model":"o3","reasoning_effort":"medium"}`), want: "medium"},
		{name: "openai_chat_gzip", op: opChat, encoding: "gzip", body: gzipBytes(`{"reasoning_effort":"low"}`), want: "low"},
		{name: "openai_chat_empty_string", op: opChat, body: []byte(`{"reasoning_effort":""}`), want: ""},
		{name: "openai_non_generation", op: opEmbeddings, body: []byte(`{"reasoning_effort":"high"}`), want: ""},
		{name: "anthropic_output_config_priority", op: opAnthropic, body: []byte(`{"output_config":{"effort":"max"},"thinking":{"type":"enabled","budget_tokens":4096}}`), want: "max"},
		{name: "anthropic_thinking_disabled", op: opAnthropic, body: []byte(`{"thinking":{"type":"disabled"}}`), want: "disabled"},
		{name: "anthropic_thinking_adaptive", op: opAnthropic, body: []byte(`{"thinking":{"type":"adaptive"}}`), want: "adaptive"},
		{name: "anthropic_thinking_enabled_budget", op: opAnthropic, body: []byte(`{"thinking":{"type":"enabled","budget_tokens":8192}}`), want: "budget:8192"},
		{name: "anthropic_thinking_enabled_float_budget", op: opAnthropic, body: []byte(`{"thinking":{"type":"enabled","budget_tokens":8192.5}}`), want: "enabled"},
		{name: "anthropic_thinking_enabled_no_budget", op: opAnthropic, body: []byte(`{"thinking":{"type":"enabled"}}`), want: "enabled"},
		{name: "gemini_generate_level_priority", op: opGeminiGen, body: []byte(`{"generationConfig":{"thinkingConfig":{"thinkingLevel":"HIGH","thinkingBudget":1024}}}`), want: "HIGH"},
		{name: "gemini_generate_budget_positive", op: opGeminiGen, body: []byte(`{"generationConfig":{"thinkingConfig":{"thinkingBudget":2048}}}`), want: "budget:2048"},
		{name: "gemini_stream_budget_zero", op: opGeminiStream, body: []byte(`{"generationConfig":{"thinkingConfig":{"thinkingBudget":0}}}`), want: "budget:0"},
		{name: "gemini_stream_budget_negative_one", op: opGeminiStream, body: []byte(`{"generationConfig":{"thinkingConfig":{"thinkingBudget":-1}}}`), want: "budget:-1"},
		{name: "gemini_budget_float_ignored", op: opGeminiGen, body: []byte(`{"generationConfig":{"thinkingConfig":{"thinkingBudget":10.5}}}`), want: ""},
		{name: "empty_body", op: opResponses, body: nil, want: ""},
		{name: "invalid_json", op: opChat, body: []byte(`{bad json`), want: ""},
		{name: "invalid_gzip", op: opChat, encoding: "gzip", body: []byte(`not gzip`), want: ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			if tc.encoding != "" {
				req.Header.Set("Content-Encoding", tc.encoding)
			}
			if got := inspectReasoningEffort(req, tc.op, tc.body); got != tc.want {
				t.Fatalf("inspectReasoningEffort() = %q, want %q", got, tc.want)
			}
		})
	}
}
