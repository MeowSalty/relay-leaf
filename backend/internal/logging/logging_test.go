package logging

import (
	"bytes"
	"encoding/json"
	"errors"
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
