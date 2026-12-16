package observation

import (
	"bytes"
	"compress/gzip"
	"io"
	"strings"
	"testing"
)

func TestExtractUpstreamErrorWhitelistsAndCustomCodes(t *testing.T) {
	cases := []struct {
		name         string
		native       string
		contentType  string
		body         string
		wantCode     string
		wantContains []string
		wantEmpty    bool
	}{
		{
			name:         "openai prefers error.code over error.type",
			native:       "openai",
			contentType:  "application/json",
			body:         `{"error":{"message":"You exceeded your current quota","type":"insufficient_quota","code":"rate_limit_exceeded"}}`,
			wantCode:     "rate_limit_exceeded",
			wantContains: []string{"rate_limit_exceeded", "You exceeded your current quota"},
		},
		{
			name:         "openai falls back to error.type when code is null",
			native:       "openai",
			contentType:  "application/json",
			body:         `{"error":{"message":"Bad parameter","type":"invalid_request_error","code":null}}`,
			wantCode:     "invalid_request_error",
			wantContains: []string{"invalid_request_error", "Bad parameter"},
		},
		{
			name:         "openai unknown custom code never promoted to Code but visible in Text",
			native:       "openai",
			contentType:  "application/json",
			body:         `{"error":{"message":"VIP quota exhausted","type":"custom_proxy_error","code":"quota_exhausted_vip"}}`,
			wantCode:     "",
			wantContains: []string{"quota_exhausted_vip", "VIP quota exhausted"},
		},
		{
			name:         "openai responses flat SSE error frame",
			native:       "openai",
			contentType:  "application/json",
			body:         `{"type":"error","code":"context_length_exceeded","message":"Input is too long"}`,
			wantCode:     "context_length_exceeded",
			wantContains: []string{"context_length_exceeded", "Input is too long"},
		},
		{
			name:         "openai responses nested SSE error frame",
			native:       "openai",
			contentType:  "application/json",
			body:         `{"type":"error","error":{"type":"server_error","code":"overloaded","message":"Engine overloaded"}}`,
			wantCode:     "overloaded",
			wantContains: []string{"overloaded", "Engine overloaded"},
		},
		{
			name:         "openai responses response.failed frame",
			native:       "openai",
			contentType:  "application/json",
			body:         `{"type":"response.failed","response":{"id":"resp_1","status":"failed","error":{"code":"server_error","message":"Upstream generation failed"}}}`,
			wantCode:     "server_error",
			wantContains: []string{"server_error", "Upstream generation failed"},
		},
		{
			name:         "anthropic nested type error",
			native:       "anthropic",
			contentType:  "application/json",
			body:         `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`,
			wantCode:     "overloaded_error",
			wantContains: []string{"overloaded_error", "Overloaded"},
		},
		{
			name:         "anthropic error without outer type",
			native:       "anthropic",
			contentType:  "application/json",
			body:         `{"error":{"type":"rate_limit_error","message":"Too many requests"}}`,
			wantCode:     "rate_limit_error",
			wantContains: []string{"rate_limit_error", "Too many requests"},
		},
		{
			name:         "anthropic unknown custom type stays empty in Code",
			native:       "anthropic",
			contentType:  "application/json",
			body:         `{"type":"error","error":{"type":"vendor_custom_block","message":"Blocked by proxy"}}`,
			wantCode:     "",
			wantContains: []string{"vendor_custom_block", "Blocked by proxy"},
		},
		{
			name:         "gemini standard error object",
			native:       "gemini",
			contentType:  "application/json",
			body:         `{"error":{"code":429,"message":"Resource has been exhausted","status":"RESOURCE_EXHAUSTED"}}`,
			wantCode:     "RESOURCE_EXHAUSTED",
			wantContains: []string{"RESOURCE_EXHAUSTED", "Resource has been exhausted"},
		},
		{
			name:         "gemini array wrapped error object",
			native:       "gemini",
			contentType:  "application/json",
			body:         `[{"error":{"code":503,"message":"The model is overloaded","status":"UNAVAILABLE"}}]`,
			wantCode:     "UNAVAILABLE",
			wantContains: []string{"UNAVAILABLE", "The model is overloaded"},
		},
		{
			name:         "gemini unknown custom status stays empty in Code",
			native:       "gemini",
			contentType:  "application/json",
			body:         `{"error":{"code":499,"message":"Proxy canceled","status":"CUSTOM_PROXY_STATUS"}}`,
			wantCode:     "",
			wantContains: []string{"CUSTOM_PROXY_STATUS", "Proxy canceled"},
		},
		{
			name:         "structured error without message falls back to compact json",
			native:       "openai",
			contentType:  "application/json",
			body:         `{ "error": { "code": "rate_limit_exceeded", "param": "messages" } }`,
			wantCode:     "rate_limit_exceeded",
			wantContains: []string{`"code":"rate_limit_exceeded"`, `"param":"messages"`},
		},
		{
			name:         "html error page extracts title cleanly",
			native:       "openai",
			contentType:  "text/html; charset=utf-8",
			body:         "<!DOCTYPE html><html><head><title>502 Bad Gateway</title></head><body><h1>502 Bad Gateway</h1><p>nginx</p></body></html>",
			wantCode:     "",
			wantContains: []string{"502 Bad Gateway"},
		},
		{
			name:         "html error page without title strips style script and tags",
			native:       "anthropic",
			contentType:  "text/html",
			body:         `<html><body><style>body{color:red}</style><script>alert(1)</script><h1>Service Unavailable</h1><p>Try again later</p></body></html>`,
			wantCode:     "",
			wantContains: []string{"Service Unavailable Try again later"},
		},
		{
			name:         "plain text collapses whitespace and control chars",
			native:       "gemini",
			contentType:  "text/plain",
			body:         "  upstream\r\n\tgateway   timeout  \n",
			wantCode:     "",
			wantContains: []string{"upstream gateway timeout"},
		},
		{
			name:        "binary content type skipped",
			native:      "openai",
			contentType: "image/png",
			body:        "not actually text",
			wantEmpty:   true,
		},
		{
			name:        "binary payload with NUL byte skipped",
			native:      "openai",
			contentType: "text/plain",
			body:        "prefix\x00binary\xffdata",
			wantEmpty:   true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ExtractUpstreamError(tc.native, tc.contentType, []byte(tc.body))
			if tc.wantEmpty {
				if got.Code != "" || got.Text != "" {
					t.Fatalf("expected empty extract, got %+v", got)
				}
				return
			}
			if got.Code != tc.wantCode {
				t.Fatalf("Code = %q, want %q (full=%+v)", got.Code, tc.wantCode, got)
			}
			for _, sub := range tc.wantContains {
				if !strings.Contains(got.Text, sub) {
					t.Fatalf("Text = %q, expected to contain %q", got.Text, sub)
				}
			}
		})
	}

	// Truncated UTF-8 multi-byte rune at tail must still extract valid UTF-8 prefix.
	utf8Body := append([]byte("上游限流错误"), 0xe4, 0xb8)
	gotUTF8 := ExtractUpstreamError("openai", "text/plain", utf8Body)
	if gotUTF8.Text != "上游限流错误" {
		t.Fatalf("truncated UTF-8 tail extracted %q, want %q", gotUTF8.Text, "上游限流错误")
	}
}

func TestCaptureUpstreamErrorNonStreamGzipAndSSE(t *testing.T) {
	t.Run("non-stream gzipped 429 extracts code and text", func(t *testing.T) {
		var compressed bytes.Buffer
		gz := gzip.NewWriter(&compressed)
		_, _ = io.WriteString(gz, `{"error":{"type":"rate_limit_error","message":"Too many requests"}}`)
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
		c := NewCaptureWithStatus("anthropic", "messages", "application/json", "gzip", 429)
		_, _ = c.Write(compressed.Bytes())
		c.FinishWithStatus(true, 429)
		ext := c.UpstreamError()
		if ext.Code != "rate_limit_error" || !strings.Contains(ext.Text, "Too many requests") {
			t.Fatalf("unexpected gzip capture error extract: %+v", ext)
		}
	})

	t.Run("gemini embed_content captures 400 error while skipping 200 body", func(t *testing.T) {
		c200 := NewCaptureWithStatus("gemini", "embed_content", "application/json", "", 200)
		if !c200.skipBody {
			t.Fatal("expected skipBody=true for gemini/embed_content 200")
		}
		c400 := NewCaptureWithStatus("gemini", "embed_content", "application/json", "", 400)
		if c400.skipBody {
			t.Fatal("expected skipBody=false for gemini/embed_content 400")
		}
		_, _ = c400.Write([]byte(`{"error":{"code":400,"status":"INVALID_ARGUMENT","message":"Invalid model"}}`))
		c400.FinishWithStatus(true, 400)
		ext := c400.UpstreamError()
		if ext.Code != "INVALID_ARGUMENT" || !strings.Contains(ext.Text, "Invalid model") {
			t.Fatalf("unexpected gemini embed_content 400 extract: %+v", ext)
		}
	})

	t.Run("SSE error frames capture first error with zero extra reads", func(t *testing.T) {
		cases := []struct {
			name, native, op, stream string
			wantTerminal, wantCode   string
			wantSubstr               string
		}{
			{
				name:   "openai responses event error first frame wins",
				native: "openai", op: "responses",
				stream: "event: error\ndata: {\"type\":\"error\",\"code\":\"rate_limit_exceeded\",\"message\":\"first error\"}\n\n" +
					"event: error\ndata: {\"type\":\"error\",\"code\":\"server_error\",\"message\":\"second error\"}\n\n",
				wantTerminal: "error", wantCode: "rate_limit_exceeded", wantSubstr: "first error",
			},
			{
				name:   "openai responses response.failed",
				native: "openai", op: "responses",
				stream: "event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"model\":\"gpt-5\",\"error\":{\"code\":\"server_error\",\"message\":\"generation failed\"}}}\n\n",
				wantTerminal: "failed", wantCode: "server_error", wantSubstr: "generation failed",
			},
			{
				name:   "anthropic messages SSE error",
				native: "anthropic", op: "messages",
				stream: "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"Claude overloaded\"}}\n\n",
				wantTerminal: "error", wantCode: "overloaded_error", wantSubstr: "Claude overloaded",
			},
			{
				name:   "gemini stream_generate_content error object",
				native: "gemini", op: "stream_generate_content",
				stream: "data: {\"error\":{\"code\":429,\"status\":\"RESOURCE_EXHAUSTED\",\"message\":\"quota hit\"}}\n\n",
				wantTerminal: "error", wantCode: "RESOURCE_EXHAUSTED", wantSubstr: "quota hit",
			},
			{
				name:   "gemini stream_generate_content array error",
				native: "gemini", op: "stream_generate_content",
				stream: "data: [{\"error\":{\"code\":503,\"status\":\"UNAVAILABLE\",\"message\":\"backend down\"}}]\n\n",
				wantTerminal: "error", wantCode: "UNAVAILABLE", wantSubstr: "backend down",
			},
			{
				name:   "openai chat_completions error chunk",
				native: "openai", op: "chat_completions",
				stream: "data: {\"error\":{\"type\":\"server_error\",\"message\":\"stream broke\"}}\n\n",
				wantTerminal: "error", wantCode: "server_error", wantSubstr: "stream broke",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				c := NewCaptureWithStatus(tc.native, tc.op, "text/event-stream", "", 200)
				report := observeChunks(t, c, []byte(tc.stream), 13, true)
				if report.Terminal != tc.wantTerminal {
					t.Fatalf("Terminal = %q, want %q (report=%+v)", report.Terminal, tc.wantTerminal, report)
				}
				ext := c.UpstreamError()
				if ext.Code != tc.wantCode || !strings.Contains(ext.Text, tc.wantSubstr) {
					t.Fatalf("UpstreamError = %+v, want code=%q text containing %q", ext, tc.wantCode, tc.wantSubstr)
				}
			})
		}
	})
}
