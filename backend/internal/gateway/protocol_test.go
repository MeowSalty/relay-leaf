package gateway

import (
	"net/http"
	"net/http/httptest"
	"testing"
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
