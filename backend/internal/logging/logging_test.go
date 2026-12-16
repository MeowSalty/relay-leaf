package logging

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestParseConfig(t *testing.T) {
	cfg, err := ParseConfig("", "", "")
	if err != nil {
		t.Fatalf("default config error: %v", err)
	}
	if cfg.Level != slog.LevelInfo || cfg.Format != FormatText || cfg.AddSource {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}

	cfg, err = ParseConfig(" DEBUG ", " JSON ", "true")
	if err != nil {
		t.Fatalf("valid config error: %v", err)
	}
	if cfg.Level != slog.LevelDebug || cfg.Format != FormatJSON || !cfg.AddSource {
		t.Fatalf("unexpected parsed config: %+v", cfg)
	}

	for _, tc := range []struct {
		level, format, source string
	}{
		{"verbose", "", ""},
		{"", "xml", ""},
		{"", "", "maybe"},
	} {
		if _, err := ParseConfig(tc.level, tc.format, tc.source); err == nil {
			t.Errorf("expected error for (%q, %q, %q)", tc.level, tc.format, tc.source)
		}
	}
}

func TestRedactAttrAndSafeKeys(t *testing.T) {
	var buf bytes.Buffer
	logger := New(Config{Level: slog.LevelDebug, Format: FormatJSON}, &buf)
	logger.Info("redaction.test",
		"password", "p@ss123",
		"api_key", "sk-secret",
		"upstream_material", "cred-secret",
		"session_token", "tok-secret",
		"cookie", "relay_leaf_admin=abc",
		"postgres_dsn", "postgres://user:pass@localhost/db",
		"token_count", 42,
		"key_id", int64(7),
		"account_id", "acct-1",
	)
	out := buf.String()
	for _, secret := range []string{"p@ss123", "sk-secret", "cred-secret", "tok-secret", "relay_leaf_admin=abc", "user:pass"} {
		if strings.Contains(out, secret) {
			t.Fatalf("log output leaked secret %q: %s", secret, out)
		}
	}
	var parsed map[string]any
	if err := json.Unmarshal(buf.Bytes(), &parsed); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	for _, redactedKey := range []string{"password", "api_key", "upstream_material", "session_token", "cookie", "postgres_dsn"} {
		if parsed[redactedKey] != "[redacted]" {
			t.Errorf("key %q = %v, want [redacted]", redactedKey, parsed[redactedKey])
		}
	}
	if parsed["token_count"] != float64(42) || parsed["key_id"] != float64(7) || parsed["account_id"] != "acct-1" {
		t.Errorf("safe keys were unexpectedly modified: %v", parsed)
	}
}

func TestSanitizeURLAndError(t *testing.T) {
	got := SanitizeURL("https://user:secret@api.example.com/v1/models?key=AIzaSecret#frag")
	if got != "https://api.example.com/v1/models" {
		t.Fatalf("SanitizeURL = %q", got)
	}
	urlErr := &url.Error{
		Op:  "Post",
		URL: "https://api.example.com/v1beta/models/gemini:generateContent?key=AIzaSecret",
		Err: errors.New("connection refused"),
	}
	safe := SanitizeError(urlErr)
	if strings.Contains(safe, "AIzaSecret") || !strings.Contains(safe, "connection refused") {
		t.Fatalf("SanitizeError = %q", safe)
	}
	text := SanitizeText("failed calling https://alice:pw@api.example.com/v1/chat?api_key=topsecret#part: 403")
	if strings.Contains(text, "alice") || strings.Contains(text, "pw") || strings.Contains(text, "topsecret") || strings.Contains(text, "#part") {
		t.Fatalf("SanitizeText leaked secret: %q", text)
	}
	if !strings.Contains(text, "https://api.example.com/v1/chat") {
		t.Fatalf("SanitizeText mangled URL path: %q", text)
	}
}

func TestRedactProxySensitiveAndSafeKeys(t *testing.T) {
	var buf bytes.Buffer
	logger := New(Config{Level: slog.LevelDebug, Format: FormatJSON}, &buf)
	logger.Info("proxy.redaction.test",
		"proxy", "http://u1:p1@proxy1.example:8080",
		"proxy_url", "https://u2:p2@proxy2.example:8443",
		"http_proxy", "http://u3:p3@proxy3.example:8080",
		"https_proxy", "https://u4:p4@proxy4.example:8443",
		"proxy_password", "proxy-pass-secret",
		"proxy-authorization", "Basic dXNlcjpwYXNz",
		"proxy_authorization", "Basic dXNlcjpwYXNzMg==",
		"Proxy-Authorization", "Basic dXNlcjpwYXNzMw==",
		"proxy_auth", "u5:p5",
		"upstream_proxy_url", "socks5://u6:p6@127.0.0.1:1080",
		"outbound_proxy", "socks5h://u7:p7@127.0.0.1:1081",
		"proxy_id", int64(42),
		"proxy_scheme", "socks5",
		"proxy_host", "127.0.0.1:1080",
	)
	out := buf.String()
	for _, secret := range []string{
		"u1:p1", "u2:p2", "u3:p3", "u4:p4", "proxy-pass-secret",
		"dXNlcjpwYXNz", "dXNlcjpwYXNzMg==", "dXNlcjpwYXNzMw==",
		"u5:p5", "u6:p6", "u7:p7",
	} {
		if strings.Contains(out, secret) {
			t.Fatalf("log output leaked proxy secret %q: %s", secret, out)
		}
	}

	var parsed map[string]any
	if err := json.Unmarshal(buf.Bytes(), &parsed); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	for _, redactedKey := range []string{
		"proxy",
		"proxy_url",
		"http_proxy",
		"https_proxy",
		"proxy_password",
		"proxy-authorization",
		"proxy_authorization",
		"Proxy-Authorization",
		"proxy_auth",
		"upstream_proxy_url",
		"outbound_proxy",
	} {
		if parsed[redactedKey] != "[redacted]" {
			t.Errorf("key %q = %v, want [redacted]", redactedKey, parsed[redactedKey])
		}
	}
	if parsed["proxy_id"] != float64(42) || parsed["proxy_scheme"] != "socks5" || parsed["proxy_host"] != "127.0.0.1:1080" {
		t.Errorf("safe proxy keys were unexpectedly modified: %v", parsed)
	}
}

func TestSanitizeURLProxySchemes(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "http proxy with credentials",
			raw:  "http://user:pass@proxy:8080",
			want: "http://proxy:8080",
		},
		{
			name: "https proxy with credentials",
			raw:  "https://user:pass@proxy:8443",
			want: "https://proxy:8443",
		},
		{
			name: "socks5 proxy with credentials",
			raw:  "socks5://user:pass@proxy:1080",
			want: "socks5://proxy:1080",
		},
		{
			name: "socks5h proxy with credentials and ipv6",
			raw:  "socks5h://user:pass@[::1]:1080",
			want: "socks5h://[::1]:1080",
		},
		{
			name: "invalid proxy url with credentials",
			raw:  "http://user:secret@bad host:8080",
			want: "[invalid_url]",
		},
		{
			name: "empty",
			raw:  "",
			want: "",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := SanitizeURL(tc.raw); got != tc.want {
				t.Fatalf("SanitizeURL(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestSanitizeErrorNestedAndEmbeddedProxyCredentials(t *testing.T) {
	t.Run("nil error", func(t *testing.T) {
		if got := SanitizeError(nil); got != "" {
			t.Fatalf("SanitizeError(nil) = %q, want empty", got)
		}
	})

	t.Run("nested url.Error directly", func(t *testing.T) {
		err := &url.Error{
			Op:  "Post",
			URL: "https://api.example.com/v1/responses?key=AIzaOuterSecret",
			Err: &url.Error{
				Op:  "proxyconnect",
				URL: "socks5://proxyuser:proxysecret@127.0.0.1:1080",
				Err: errors.New("connection refused"),
			},
		}
		got := SanitizeError(err)
		want := `Post "https://api.example.com/v1/responses": proxyconnect "socks5://127.0.0.1:1080": connection refused`
		if got != want {
			t.Fatalf("SanitizeError = %q, want %q", got, want)
		}
	})

	t.Run("nested unparseable url.Error", func(t *testing.T) {
		err := &url.Error{
			Op:  "Post",
			URL: "https://api.example.com/v1?key=outerSecret",
			Err: &url.Error{
				Op:  "parse",
				URL: "http://user:innerSecret@bad host:8080",
				Err: errors.New("invalid host"),
			},
		}
		got := SanitizeError(err)
		for _, secret := range []string{"outerSecret", "user", "innerSecret"} {
			if strings.Contains(got, secret) {
				t.Fatalf("SanitizeError leaked %q: %q", secret, got)
			}
		}
		want := `Post "https://api.example.com/v1": parse "[invalid_url]": invalid host`
		if got != want {
			t.Fatalf("SanitizeError = %q, want %q", got, want)
		}
	})

	t.Run("wrapped url.Error preserves outer context prefix", func(t *testing.T) {
		inner := &url.Error{
			Op:  "Dial",
			URL: "https://u:p@proxy.example:8443?token=tok1",
			Err: errors.New("i/o timeout"),
		}
		outer := &url.Error{
			Op:  "Post",
			URL: "https://api.example.com/v1?key=k1",
			Err: fmt.Errorf("proxyconnect tcp: %w", inner),
		}
		wrapped := fmt.Errorf("upstream call failed: %w", outer)

		got := SanitizeError(wrapped)
		want := `upstream call failed: Post "https://api.example.com/v1": proxyconnect tcp: Dial "https://proxy.example:8443": i/o timeout`
		if got != want {
			t.Fatalf("SanitizeError = %q, want %q", got, want)
		}
	})

	t.Run("errors.Join with multiple url.Errors", func(t *testing.T) {
		err := errors.Join(
			&url.Error{Op: "Get", URL: "http://u1:p1@proxy1:8080", Err: errors.New("eof")},
			&url.Error{Op: "Get", URL: "socks5://u2:p2@proxy2:1080", Err: errors.New("refused")},
		)
		got := SanitizeError(err)
		for _, secret := range []string{"u1", "p1", "u2", "p2"} {
			if strings.Contains(got, secret) {
				t.Fatalf("SanitizeError leaked %q: %q", secret, got)
			}
		}
		if !strings.Contains(got, `Get "http://proxy1:8080": eof`) || !strings.Contains(got, `Get "socks5://proxy2:1080": refused`) {
			t.Fatalf("SanitizeError = %q", got)
		}
	})

	t.Run("embedded proxy credentials in error strings", func(t *testing.T) {
		tests := []struct {
			name string
			err  error
			want string
		}{
			{
				name: "socks5 embedded credentials",
				err:  errors.New("socks5://user:secret@127.0.0.1:1080"),
				want: "socks5://127.0.0.1:1080",
			},
			{
				name: "socks5h with trailing error detail",
				err:  errors.New("socks5h://user:secret@proxy.internal:1080: dial tcp: connection refused"),
				want: "socks5h://proxy.internal:1080: dial tcp: connection refused",
			},
			{
				name: "proxyconnect http credentials",
				err:  errors.New("proxyconnect tcp: http://u:p@10.0.0.1:8080"),
				want: "proxyconnect tcp: http://10.0.0.1:8080",
			},
			{
				name: "url.Error wrapping proxyconnect text with embedded proxy credentials",
				err: &url.Error{
					Op:  "Post",
					URL: "https://api.example.com/v1?key=AIzaSecret",
					Err: errors.New("proxyconnect tcp: http://u:p@10.0.0.1:8080: 407 Proxy Authentication Required"),
				},
				want: `Post "https://api.example.com/v1": proxyconnect tcp: http://10.0.0.1:8080: 407 Proxy Authentication Required`,
			},
			{
				name: "password containing literal at-sign and query",
				err:  errors.New("proxyconnect tcp: https://user:p@ss@10.0.0.1:8443/tunnel?token=tok123: 407 Proxy Authentication Required"),
				want: "proxyconnect tcp: https://10.0.0.1:8443/tunnel: 407 Proxy Authentication Required",
			},
			{
				name: "parenthesized embedded url with query preserves punctuation",
				err:  errors.New("failed (https://user:secret@api.example.com/v1?key=AIzaSecret#frag): timeout"),
				want: "failed (https://api.example.com/v1): timeout",
			},
			{
				name: "email after credential-less url is not corrupted",
				err:  errors.New("dial http://proxy.example:8080 for admin@example.com"),
				want: "dial http://proxy.example:8080 for admin@example.com",
			},
			{
				name: "at-sign in path is not treated as userinfo",
				err:  errors.New("dial http://proxy.example:8080/users/admin@example.com"),
				want: "dial http://proxy.example:8080/users/admin@example.com",
			},
			{
				name: "nested url inside path is also scrubbed",
				err:  errors.New("https://api.example.com/redirect/http://u:p@proxy:8080?token=xyz"),
				want: "https://api.example.com/redirect/http://proxy:8080",
			},
		}

		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				if got := SanitizeError(tc.err); got != tc.want {
					t.Fatalf("SanitizeError(%v) = %q, want %q", tc.err, got, tc.want)
				}
			})
		}
	})
}

func TestThrottler(t *testing.T) {
	th := NewThrottler(30 * time.Second)
	t0 := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)

	emit, suppressed := th.Allow("watch_refresh", t0)
	if !emit || suppressed != 0 {
		t.Fatalf("first Allow = (%v, %d), want (true, 0)", emit, suppressed)
	}
	for i := 1; i <= 4; i++ {
		emit, suppressed = th.Allow("watch_refresh", t0.Add(time.Duration(i)*3*time.Second))
		if emit || suppressed != 0 {
			t.Fatalf("suppressed Allow #%d = (%v, %d)", i, emit, suppressed)
		}
	}
	emit, suppressed = th.Allow("watch_refresh", t0.Add(30*time.Second))
	if !emit || suppressed != 4 {
		t.Fatalf("post-window Allow = (%v, %d), want (true, 4)", emit, suppressed)
	}
	had, sup := th.Reset("watch_refresh")
	if !had || sup != 0 {
		t.Fatalf("Reset = (%v, %d), want (true, 0)", had, sup)
	}
	had, _ = th.Reset("watch_refresh")
	if had {
		t.Fatal("second Reset unexpectedly reported failure")
	}

	// Concurrent safety check.
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := range 20 {
				th.Allow("concurrent", t0.Add(time.Duration(id*j)*time.Second))
			}
		}(i)
	}
	wg.Wait()
}

func TestHTTPMiddlewarePanicAndAbort(t *testing.T) {
	var buf bytes.Buffer
	logger := New(Config{Level: slog.LevelDebug, Format: FormatJSON}, &buf)

	// 1. Unexpected panic -> recovered, 500 JSON, ERROR log with request_id.
	panicHandler := HTTPMiddleware(logger, "management", http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if RequestIDFromContext(req.Context()) == "" {
			t.Error("missing request_id in context")
		}
		panic("boom")
	}))
	rr := httptest.NewRecorder()
	panicHandler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/admin/v1/status?token=secret", nil))
	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rr.Code)
	}
	out := buf.String()
	if !strings.Contains(out, `"msg":"http.panic_recovered"`) || !strings.Contains(out, `"level":"ERROR"`) {
		t.Fatalf("missing panic log: %s", out)
	}
	if strings.Contains(out, "token=secret") {
		t.Fatalf("query leaked into log: %s", out)
	}

	// 2. http.ErrAbortHandler -> logged as WARN and re-panicked.
	buf.Reset()
	abortHandler := HTTPMiddleware(logger, "gateway", http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		panic(http.ErrAbortHandler)
	}))
	func() {
		defer func() {
			r := recover()
			if r != http.ErrAbortHandler {
				t.Fatalf("recovered = %v, want http.ErrAbortHandler", r)
			}
		}()
		abortHandler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/v1/responses", nil))
	}()
	if !strings.Contains(buf.String(), `"msg":"http.response_aborted"`) || !strings.Contains(buf.String(), `"level":"WARN"`) {
		t.Fatalf("missing abort log: %s", buf.String())
	}
}
