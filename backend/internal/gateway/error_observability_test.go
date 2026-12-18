package gateway

import (
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/logging"
	"relay-leaf/backend/internal/observation"
)

func TestClassifyTransportDetailAndCoarsePreservation(t *testing.T) {
	validCoarse := map[string]bool{
		"connect":  true,
		"write":    true,
		"timeout":  true,
		"response": true,
		"other":    true,
	}

	cases := []struct {
		name          string
		err           error
		connected     bool
		writeFailed   bool
		usesProxy     bool
		timeoutReason string
		wantCoarse    string
		wantDetail    string
	}{
		{
			name:          "named first_byte_timeout takes precedence",
			err:           context.Canceled,
			connected:     true,
			timeoutReason: "first_byte_timeout",
			wantCoarse:    "response",
			wantDetail:    "first_byte_timeout",
		},
		{
			name:          "named idle_timeout takes precedence",
			err:           errUpstreamIdleTimeout,
			connected:     true,
			timeoutReason: "idle_timeout",
			wantCoarse:    "response",
			wantDetail:    "idle_timeout",
		},
		{
			name:          "named attempt_timeout takes precedence",
			err:           context.DeadlineExceeded,
			connected:     false,
			timeoutReason: "attempt_timeout",
			wantCoarse:    "timeout",
			wantDetail:    "attempt_timeout",
		},
		{
			name:       "proxy_auth",
			err:        &proxyAuthError{status: http.StatusProxyAuthRequired},
			usesProxy:  true,
			wantCoarse: "connect",
			wantDetail: "proxy_auth",
		},
		{
			name:       "proxy_connect before connected",
			err:        &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("proxy refused")},
			usesProxy:  true,
			wantCoarse: "connect",
			wantDetail: "proxy_connect",
		},
		{
			name:       "dns lookup failure",
			err:        &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: "missing.invalid"}},
			wantCoarse: "connect",
			wantDetail: "dns",
		},
		{
			name:       "tls unknown authority",
			err:        x509.UnknownAuthorityError{},
			wantCoarse: "other",
			wantDetail: "tls",
		},
		{
			name:       "tls hostname mismatch",
			err:        x509.HostnameError{Host: "api.example.com"},
			wantCoarse: "other",
			wantDetail: "tls",
		},
		{
			name:       "tls certificate verification error",
			err:        &tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}},
			wantCoarse: "other",
			wantDetail: "tls",
		},
		{
			name:       "tls record header error",
			err:        tls.RecordHeaderError{Msg: "first record does not look like a TLS handshake"},
			wantCoarse: "other",
			wantDetail: "tls",
		},
		{
			name:       "tls alert error",
			err:        tls.AlertError(40),
			wantCoarse: "other",
			wantDetail: "tls",
		},
		{
			name:       "net timeout without named profile timer",
			err:        timeoutNetError{},
			connected:  true,
			wantCoarse: "timeout",
			wantDetail: "transport_timeout",
		},
		{
			name:       "connect_refused",
			err:        &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED},
			wantCoarse: "connect",
			wantDetail: "connect_refused",
		},
		{
			name:       "connection_reset after connect",
			err:        &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET},
			connected:  true,
			wantCoarse: "response",
			wantDetail: "connection_reset",
		},
		{
			name:       "eof after connect",
			err:        io.ErrUnexpectedEOF,
			connected:  true,
			wantCoarse: "response",
			wantDetail: "eof",
		},
		{
			name:       "unclassifiable error yields empty detail",
			err:        errors.New("custom transport mystery"),
			connected:  true,
			wantCoarse: "response",
			wantDetail: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			failure := classifyTransportFailure(tc.err, tc.connected, tc.writeFailed, tc.usesProxy)
			if !validCoarse[failure.category] {
				t.Fatalf("coarse category %q is outside 5-value enum", failure.category)
			}
			if failure.category != tc.wantCoarse {
				t.Fatalf("coarse category = %q, want %q", failure.category, tc.wantCoarse)
			}
			detail := classifyTransportDetail(tc.err, tc.usesProxy, tc.connected, tc.writeFailed, tc.timeoutReason)
			if detail != tc.wantDetail {
				t.Fatalf("detail = %q, want %q", detail, tc.wantDetail)
			}
			if tc.timeoutReason == "" && failure.detail != tc.wantDetail {
				t.Fatalf("failure.detail = %q, want %q", failure.detail, tc.wantDetail)
			}
		})
	}
}

func TestGatewayTransportErrorDetailsEndToEnd(t *testing.T) {
	t.Run("dns connect_refused tls proxy_auth proxy_connect and mid-body eof", func(t *testing.T) {
		ctx := t.Context()
		// Self-signed TLS server triggers real x509 / tls.CertificateVerificationError.
		tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(tlsSrv.Close)

		// Proxy returning 407 Proxy Authentication Required.
		proxyAuthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Proxy-Authenticate", `Basic realm="test"`)
			w.WriteHeader(http.StatusProxyAuthRequired)
		}))
		t.Cleanup(proxyAuthSrv.Close)

		// Mid-body EOF server: sends 200 chunked SSE header + partial frame then closes TCP.
		eofSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "data: {\"chunk\":1}\n\n")
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
				_ = conn.Close()
			}
		}))
		t.Cleanup(eofSrv.Close)

		cases := []struct {
			name        string
			baseURL     string
			proxyURL    string
			dialErr     error
			wantCoarse  string
			wantDetail  string
			expectAbort bool
		}{
			{
				name:       "dns",
				baseURL:    "http://127.0.0.1:1",
				dialErr:    &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: "upstream.invalid"}},
				wantCoarse: "connect",
				wantDetail: "dns",
			},
			{
				name:       "connect_refused",
				baseURL:    "http://127.0.0.1:1",
				dialErr:    &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED},
				wantCoarse: "connect",
				wantDetail: "connect_refused",
			},
			{
				name:       "tls",
				baseURL:    tlsSrv.URL,
				wantCoarse: "other",
				wantDetail: "tls",
			},
			{
				name:       "proxy_auth",
				baseURL:    "http://upstream.example.invalid",
				proxyURL:   proxyAuthSrv.URL,
				wantCoarse: "connect",
				wantDetail: "proxy_auth",
			},
			{
				name:       "proxy_connect",
				baseURL:    "http://upstream.example.invalid",
				proxyURL:   "http://127.0.0.1:1",
				wantCoarse: "connect",
				wantDetail: "proxy_connect",
			},
			{
				name:        "mid_body_eof_preserves_empty_coarse_transport_error",
				baseURL:     eofSrv.URL,
				wantCoarse:  "",
				wantDetail:  "eof",
				expectAbort: true,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				store, _ := openGatewayTestStore(t, tc.name+".db")
				var proxyID *string
				if tc.proxyURL != "" {
					id, err := store.CreateOutboundProxy(ctx, database.OutboundProxyInput{URL: tc.proxyURL})
					if err != nil {
						t.Fatal(err)
					}
					s := fmt.Sprintf("%d", id)
					proxyID = &s
				}
				ep := database.NativeEndpoint{Version: database.NativeVersionV1, Operation: database.OperationChatCompletions}
				_, keyMaterial, err := store.CreateMinimalAccess(ctx, database.NewMinimalAccess{
					Upstream: database.UpstreamConfig{
						ProxyID: proxyID,
						Connections: map[database.NativeInterface]database.UpstreamConnection{
							database.NativeOpenAI: {BaseURL: tc.baseURL, Endpoints: map[database.NativeEndpoint]string{ep: "/v1/chat/completions"}},
						},
					},
					Credential: database.NewMinimalAccessCredential{
						Material:       "upstream-secret",
						Authentication: map[database.NativeInterface]database.UpstreamAuth{database.NativeOpenAI: {Mode: database.UpstreamAuthBearer}},
						ModelAccess:    map[database.NativeInterface]database.ModelAccess{database.NativeOpenAI: {Mode: database.ModelAccessDiscovery}},
					},
					NativePassthroughMode: database.NativePassthroughAny,
				})
				if err != nil {
					t.Fatal(err)
				}
				rt := NewRuntime(store)
				if tc.dialErr != nil {
					rt.transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
						return nil, tc.dialErr
					}
				}
				t.Cleanup(rt.transport.CloseIdleConnections)
				if err := rt.Refresh(ctx); err != nil {
					t.Fatal(err)
				}
				_, panicked := callGateway(t, rt, keyMaterial, "/v1/chat/completions", `{"model":"gpt-4o","stream":true}`)
				if tc.expectAbort && panicked != http.ErrAbortHandler {
					t.Fatalf("expected http.ErrAbortHandler, got %v", panicked)
				}
				if !tc.expectAbort && panicked != nil {
					t.Fatalf("unexpected panic: %v", panicked)
				}
				obs := drainObservation(t, rt)
				if len(obs.Attempts) != 1 {
					t.Fatalf("expected 1 attempt, got %+v", obs.Attempts)
				}
				att := obs.Attempts[0]
				if att.TransportError != tc.wantCoarse || att.TransportErrorDetail != tc.wantDetail {
					t.Fatalf("attempt transport_error=%q detail=%q, want (%q, %q) (attempt=%+v)",
						att.TransportError, att.TransportErrorDetail, tc.wantCoarse, tc.wantDetail, att)
				}
			})
		}
	})

	t.Run("profile timers set first_byte_timeout idle_timeout and attempt_timeout details", func(t *testing.T) {
		overrideTimeouts(t, 50*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)

		hangBeforeHeaders := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-time.After(400 * time.Millisecond):
			}
		}))
		t.Cleanup(hangBeforeHeaders.Close)

		hangAfterSSEChunk := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "data: {\"chunk\":1}\n\n")
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			select {
			case <-r.Context().Done():
			case <-time.After(400 * time.Millisecond):
			}
		}))
		t.Cleanup(hangAfterSSEChunk.Close)

		// 1. first_byte_timeout
		f1 := newTimeoutFixture(t, hangBeforeHeaders.URL, "", 0, 0)
		k1 := f1.createKeyWithRouting(t, database.Routing{StreamFirstByteTimeoutSec: 1}, nil)
		rec1, _ := callGateway(t, f1.runtime, k1, "/v1/chat/completions", `{"model":"gpt-4o","stream":true}`)
		obs1 := f1.nextObservation(t)
		if rec1.Code != http.StatusGatewayTimeout || obs1.ErrorCode != "upstream_timeout" || obs1.ErrorStatus != 504 {
			t.Fatalf("first_byte_timeout rec=%d obs.ErrorCode=%q obs.ErrorStatus=%d", rec1.Code, obs1.ErrorCode, obs1.ErrorStatus)
		}
		if obs1.Attempts[0].TransportError != "timeout" || obs1.Attempts[0].TransportErrorDetail != "first_byte_timeout" {
			t.Fatalf("first_byte_timeout attempt=%+v", obs1.Attempts[0])
		}

		// 2. idle_timeout
		f2 := newTimeoutFixture(t, hangAfterSSEChunk.URL, "", 0, 0)
		k2 := f2.createKeyWithRouting(t, database.Routing{StreamIdleTimeoutSec: 1}, nil)
		_, panicked := callGateway(t, f2.runtime, k2, "/v1/chat/completions", `{"model":"gpt-4o","stream":true}`)
		if panicked != http.ErrAbortHandler {
			t.Fatalf("expected http.ErrAbortHandler on idle timeout, got %v", panicked)
		}
		obs2 := f2.nextObservation(t)
		if obs2.Attempts[0].TransportError != "timeout" || obs2.Attempts[0].TransportErrorDetail != "idle_timeout" {
			t.Fatalf("idle_timeout attempt=%+v", obs2.Attempts[0])
		}

		// 3. attempt_timeout
		f3 := newTimeoutFixture(t, hangBeforeHeaders.URL, "", 0, 0)
		k3 := f3.createKeyWithRouting(t, database.Routing{NonStreamTimeoutSec: 1}, nil)
		rec3, _ := callGateway(t, f3.runtime, k3, "/v1/chat/completions", `{"model":"gpt-4o"}`)
		obs3 := f3.nextObservation(t)
		if rec3.Code != http.StatusGatewayTimeout || obs3.Attempts[0].TransportError != "timeout" || obs3.Attempts[0].TransportErrorDetail != "attempt_timeout" {
			t.Fatalf("attempt_timeout rec=%d attempt=%+v", rec3.Code, obs3.Attempts[0])
		}
	})
}

func TestGatewayLocalErrorCodeAndPrecommitLogicalStatus(t *testing.T) {
	prevKeep := sseKeepAliveInterval
	prevPre := sseKeepAlivePrecommitDelay
	sseKeepAliveInterval = func(r database.Routing) time.Duration {
		if r.SSEKeepAliveIntervalSec <= 0 {
			return 0
		}
		return 15 * time.Millisecond
	}
	sseKeepAlivePrecommitDelay = func(r database.Routing) time.Duration {
		if !r.SSEKeepAlivePrecommitEnabled() {
			return 0
		}
		return 15 * time.Millisecond
	}
	t.Cleanup(func() {
		sseKeepAliveInterval = prevKeep
		sseKeepAlivePrecommitDelay = prevPre
	})
	overrideTimeouts(t, 60*time.Millisecond, 0, 0)

	var mode atomic.Int32 // 0 = hang, 1 = 429 JSON after 35ms
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if mode.Load() == 1 {
			time.Sleep(35 * time.Millisecond)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error":{"type":"rate_limit_error","code":"rate_limit_exceeded","message":"Slow down"}}`)
			return
		}
		select {
		case <-r.Context().Done():
		case <-time.After(400 * time.Millisecond):
		}
	}))
	t.Cleanup(upstream.Close)

	f := newTimeoutFixture(t, upstream.URL, "", 0, 0)

	// 1. Auth rejection records error_code + error_status = 401.
	recAuth, _ := callGateway(t, f.runtime, "invalid-key", "/v1/chat/completions", `{"model":"gpt-4o"}`)
	obsAuth := f.nextObservation(t)
	if recAuth.Code != 401 || obsAuth.ErrorCode != "authentication_required" || obsAuth.ErrorStatus != 401 {
		t.Fatalf("auth obs=%+v status=%d", obsAuth, recAuth.Code)
	}

	// 2. Unsupported operation records 404 operation_not_supported.
	reqBad := httptest.NewRequest(http.MethodGet, "/v1/unknown", nil)
	recBad := httptest.NewRecorder()
	f.runtime.ServeHTTP(recBad, reqBad)
	obsBad := f.nextObservation(t)
	if recBad.Code != 404 || obsBad.ErrorCode != "operation_not_supported" || obsBad.ErrorStatus != 404 {
		t.Fatalf("unsupported obs=%+v status=%d", obsBad, recBad.Code)
	}

	// 3. Precommit SSE first-byte timeout: wire HTTP 200, logical ErrorStatus 504, ErrorCode upstream_timeout.
	key := f.createKeyWithRouting(t, database.Routing{
		SSEKeepAliveIntervalSec:   15,
		SSEKeepAlivePrecommit:     true,
		StreamFirstByteTimeoutSec: 1,
		SaveUpstreamErrorText:     true,
	}, nil)
	mode.Store(0)
	recPreTimeout, _ := callGateway(t, f.runtime, key, "/v1/chat/completions", `{"model":"gpt-4o","stream":true}`)
	obsPreTimeout := f.nextObservation(t)
	if recPreTimeout.Code != http.StatusOK || obsPreTimeout.ErrorCode != "upstream_timeout" || obsPreTimeout.ErrorStatus != http.StatusGatewayTimeout {
		t.Fatalf("precommit timeout wire=%d error_code=%q error_status=%d", recPreTimeout.Code, obsPreTimeout.ErrorCode, obsPreTimeout.ErrorStatus)
	}

	// 4. Precommit SSE upstream 429 JSON: wire HTTP 200, logical ErrorStatus 429, ErrorCode upstream_error,
	//    plus Layer 2 UpstreamErrorCode & Layer 3 opt-in diagnostic preserved!
	mode.Store(1)
	recPre429, _ := callGateway(t, f.runtime, key, "/v1/chat/completions", `{"model":"gpt-4o","stream":true}`)
	obsPre429 := f.nextObservation(t)
	if recPre429.Code != http.StatusOK || obsPre429.ErrorCode != "upstream_error" || obsPre429.ErrorStatus != http.StatusTooManyRequests {
		t.Fatalf("precommit 429 wire=%d error_code=%q error_status=%d", recPre429.Code, obsPre429.ErrorCode, obsPre429.ErrorStatus)
	}
	if len(obsPre429.Attempts) != 1 || obsPre429.Attempts[0].UpstreamErrorCode != "rate_limit_exceeded" {
		t.Fatalf("precommit 429 attempt=%+v", obsPre429.Attempts)
	}
	if len(obsPre429.Diagnostics) != 1 || obsPre429.Diagnostics[0].Source != "upstream" || !strings.Contains(obsPre429.Diagnostics[0].Text, "Slow down") {
		t.Fatalf("precommit 429 diagnostics=%+v", obsPre429.Diagnostics)
	}
}

func TestUpstreamErrorOptInBoundedFailoverPeekRedactionAndZeroPlaintextLogs(t *testing.T) {
	ctx := t.Context()
	store, _ := openGatewayTestStore(t, "upstream_err_optin.db")

	const (
		upstreamSecret   = "UPSTREAM_REAL_SECRET_KEY_ABCDEF"
		upstreamLeakBody = "SECRET_UPSTREAM_ERROR_PHRASE_XYZ"
	)

	var primaryMode atomic.Value
	primaryMode.Store("429_with_secrets")
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch primaryMode.Load().(string) {
		case "429_with_secrets":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			// Contains upstream secret, URL with userinfo & query key, inline Bearer token, and custom/whitelisted code.
			msg := fmt.Sprintf("%s using %s and https://u:p@api.vendor.test/v1?key=secretQ#f with Bearer live-inline-tok-999 and sk-ant-secret1234567890 %s",
				upstreamLeakBody, upstreamSecret, strings.Repeat("限流消息", 150))
			payload, _ := json.Marshal(map[string]any{
				"error": map[string]any{
					"type":    "rate_limit_error",
					"code":    "rate_limit_exceeded",
					"message": msg,
				},
			})
			_, _ = w.Write(payload)
		case "503_gzip":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Encoding", "gzip")
			w.WriteHeader(http.StatusServiceUnavailable)
			gz := gzip.NewWriter(w)
			_, _ = io.WriteString(gz, `{"error":{"type":"server_error","code":"overloaded","message":"gzipped `+upstreamLeakBody+`"}}`)
			_ = gz.Close()
		case "503_stalled_body":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			select {
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
			}
		case "503_huge_body":
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, "START_MARKER "+strings.Repeat("A", 16<<10)+" END_MARKER")
		case "200_sse_error":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `event: error`+"\n"+`data: {"type":"error","code":"server_error","message":"mid-stream `+upstreamLeakBody+`"}`+"\n\n")
		}
	}))
	t.Cleanup(primary.Close)

	backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"id":"resp_ok","model":"gpt-4o","status":"completed"}`)
	}))
	t.Cleanup(backup.Close)

	createTarget := func(address string) int64 {
		t.Helper()
		ids, _, err := store.CreateMinimalAccess(ctx, database.NewMinimalAccess{
			Upstream: database.UpstreamConfig{
				Connections: map[database.NativeInterface]database.UpstreamConnection{
					database.NativeOpenAI: {
						BaseURL: address,
						Endpoints: map[database.NativeEndpoint]string{
							{Version: database.NativeVersionV1, Operation: database.OperationResponses}: "/v1/responses",
						},
					},
				},
			},
			Credential: database.NewMinimalAccessCredential{
				Material:       upstreamSecret,
				Authentication: map[database.NativeInterface]database.UpstreamAuth{database.NativeOpenAI: {Mode: database.UpstreamAuthBearer}},
				ModelAccess:    map[database.NativeInterface]database.ModelAccess{database.NativeOpenAI: {Mode: database.ModelAccessDiscovery}},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		return ids.UpstreamID
	}
	primaryID := createTarget(primary.URL)
	backupID := createTarget(backup.URL)

	logger, logBuf := newJSONTestLogger(slog.LevelDebug)
	rt := NewRuntime(store)
	rt.SetLogger(logger)

	makeKey := func(routing database.Routing, policySource string) string {
		t.Helper()
		var bindings []database.PolicyBinding
		if policySource != "" {
			pid, err := store.CreatePolicy(ctx, database.PolicyInput{Source: policySource})
			if err != nil {
				t.Fatal(err)
			}
			bindings = []database.PolicyBinding{{PolicyID: fmt.Sprintf("%d", pid), Enabled: true}}
		}
		if routing.Selection == "" {
			routing.Selection = "priority"
			routing.UpstreamPriorities = map[int64]int{primaryID: 10, backupID: 1}
		}
		profID, err := store.CreateRequestProfile(ctx, database.NewRequestProfile{
			NativePassthroughMode: database.NativePassthroughAny,
			PolicyBindings:         bindings,
			TargetSelection: &database.NewTargetSelection{
				Upstream:   database.NewTargetRange{AllowMode: database.TargetAllowAll},
				Credential: database.NewTargetRange{AllowMode: database.TargetAllowAll},
			},
			Routing: routing,
		})
		if err != nil {
			t.Fatal(err)
		}
		_, key, err := store.CreateGatewayKey(ctx, database.NewGatewayKey{RequestProfileID: profID})
		if err != nil {
			t.Fatal(err)
		}
		if err := rt.Refresh(ctx); err != nil {
			t.Fatal(err)
		}
		return key
	}

	// 1. Default SaveUpstreamErrorText=false: failover closes unread, no upstream diagnostic, no peek.
	keyDefaultFailover := makeKey(database.Routing{
		AllowRetries:          true,
		MaxAttempts:           2,
		FailoverStatuses:      []int{429, 503},
		SaveUpstreamErrorText: false,
	}, "")
	primaryMode.Store("429_with_secrets")
	rec, _ := callGateway(t, rt, keyDefaultFailover, "/v1/responses", `{"model":"gpt-4o"}`)
	obs := drainObservation(t, rt)
	if rec.Code != 200 || len(obs.Attempts) != 2 || obs.Attempts[0].Status != 429 {
		t.Fatalf("default failover failed: status=%d attempts=%+v", rec.Code, obs.Attempts)
	}
	if obs.Attempts[0].UpstreamErrorCode != "" || len(obs.Diagnostics) != 0 {
		t.Fatalf("expected default failover to close unread without diagnostics, got code=%q diag=%+v",
			obs.Attempts[0].UpstreamErrorCode, obs.Diagnostics)
	}

	// 2. Default SaveUpstreamErrorText=false on FINAL delivered non-stream error: Layer 2 code extracted, NO Layer 3 diagnostic.
	keyDefaultNoRetry := makeKey(database.Routing{
		AllowRetries:          false,
		SaveUpstreamErrorText: false,
	}, "")
	rec, _ = callGateway(t, rt, keyDefaultNoRetry, "/v1/responses", `{"model":"gpt-4o"}`)
	obs = drainObservation(t, rt)
	if rec.Code != 429 || len(obs.Attempts) != 1 || obs.Attempts[0].UpstreamErrorCode != "rate_limit_exceeded" || len(obs.Diagnostics) != 0 {
		t.Fatalf("default final error: status=%d att=%+v diag=%+v", rec.Code, obs.Attempts, obs.Diagnostics)
	}

	// 3. Default SaveUpstreamErrorText=false with Starlark response_body buffering: Layer 2 code extracted from decisionBody, NO Layer 3 text!
	keyPolicyBuffered := makeKey(database.Routing{
		AllowRetries:          true,
		MaxAttempts:           2,
		FailoverStatuses:      []int{429},
		SaveUpstreamErrorText: false,
	}, `def response_headers(ctx):
    if ctx.facts["status"] == 429:
        return {"buffer": {"max_bytes": 16384, "allow_passthrough": True}}
def response_body(ctx):
    return None
`)
	rec, _ = callGateway(t, rt, keyPolicyBuffered, "/v1/responses", `{"model":"gpt-4o"}`)
	obs = drainObservation(t, rt)
	if rec.Code != 200 || len(obs.Attempts) != 2 || obs.Attempts[0].UpstreamErrorCode != "rate_limit_exceeded" || len(obs.Diagnostics) != 0 {
		t.Fatalf("policy-buffered failover: status=%d att=%+v diag=%+v", rec.Code, obs.Attempts, obs.Diagnostics)
	}

	// 4. Opt-in SaveUpstreamErrorText=true: A2 bounded failover peek extracts code + redacted/truncated UTF-8 text.
	keyOptIn := makeKey(database.Routing{
		AllowRetries:          true,
		MaxAttempts:           2,
		FailoverStatuses:      []int{429, 503},
		SaveUpstreamErrorText: true,
	}, "")
	primaryMode.Store("429_with_secrets")
	rec, _ = callGateway(t, rt, keyOptIn, "/v1/responses", `{"model":"gpt-4o"}`)
	obs = drainObservation(t, rt)
	if rec.Code != 200 || len(obs.Attempts) != 2 || obs.Attempts[0].UpstreamErrorCode != "rate_limit_exceeded" {
		t.Fatalf("opt-in failover failed: status=%d att=%+v", rec.Code, obs.Attempts)
	}
	if len(obs.Diagnostics) != 1 {
		t.Fatalf("expected 1 upstream diagnostic, got %+v", obs.Diagnostics)
	}
	d := obs.Diagnostics[0]
	if d.Source != "upstream" || d.Attempt != 1 || d.Status != 429 || d.ErrorCode != "rate_limit_exceeded" ||
		d.Category != "upstream_error" || d.Window != "failover" || d.TextState != "recorded" || !d.Truncated {
		t.Fatalf("unexpected failover diagnostic metadata: %+v", d)
	}
	if len(d.Text) > maxDiagnosticTextBytes || !utf8.ValidString(d.Text) {
		t.Fatalf("invalid truncated text len=%d valid=%v text=%q", len(d.Text), utf8.ValidString(d.Text), d.Text)
	}
	for _, leaked := range []string{upstreamSecret, keyOptIn, "u:p@", "secretQ", "#f", "live-inline-tok-999", "sk-ant-secret1234567890"} {
		if strings.Contains(d.Text, leaked) {
			t.Fatalf("diagnostic text leaked secret %q: %q", leaked, d.Text)
		}
	}
	if !strings.Contains(d.Text, "[redacted]") || !strings.Contains(d.Text, "https://api.vendor.test/v1") {
		t.Fatalf("expected redaction markers and sanitized URL in %q", d.Text)
	}

	// 5. Opt-in A2 bounded failover peek on gzipped 503 response.
	primaryMode.Store("503_gzip")
	rec, _ = callGateway(t, rt, keyOptIn, "/v1/responses", `{"model":"gpt-4o"}`)
	obs = drainObservation(t, rt)
	if rec.Code != 200 || obs.Attempts[0].UpstreamErrorCode != "overloaded" || len(obs.Diagnostics) != 1 || !strings.Contains(obs.Diagnostics[0].Text, "gzipped") {
		t.Fatalf("gzip failover peek failed: status=%d att=%+v diag=%+v", rec.Code, obs.Attempts, obs.Diagnostics)
	}

	// 6. Opt-in A2 bounded failover peek on stalled error body: times out at ~100ms, does NOT mark TransportError="timeout", fails over promptly!
	primaryMode.Store("503_stalled_body")
	start := time.Now()
	rec, _ = callGateway(t, rt, keyOptIn, "/v1/responses", `{"model":"gpt-4o"}`)
	elapsed := time.Since(start)
	obs = drainObservation(t, rt)
	if rec.Code != 200 || elapsed >= time.Second {
		t.Fatalf("stalled failover peek blocked or failed: status=%d elapsed=%v", rec.Code, elapsed)
	}
	if obs.Attempts[0].TransportError != "" || obs.Attempts[0].TransportErrorDetail != "" {
		t.Fatalf("failover peek timeout must NOT mark attempt TransportError: %+v", obs.Attempts[0])
	}
	if len(obs.Diagnostics) != 1 || obs.Diagnostics[0].TextState != "unavailable" || obs.Diagnostics[0].Window != "failover" {
		t.Fatalf("expected unavailable failover diagnostic for stalled body, got %+v", obs.Diagnostics)
	}

	// 7. Opt-in A2 bounded failover peek caps oversized body read at 4 KiB.
	primaryMode.Store("503_huge_body")
	rec, _ = callGateway(t, rt, keyOptIn, "/v1/responses", `{"model":"gpt-4o"}`)
	obs = drainObservation(t, rt)
	if rec.Code != 200 || len(obs.Diagnostics) != 1 || !strings.Contains(obs.Diagnostics[0].Text, "START_MARKER") || strings.Contains(obs.Diagnostics[0].Text, "END_MARKER") {
		t.Fatalf("oversized failover peek failed: diag=%+v", obs.Diagnostics)
	}

	// 8. Opt-in mid-stream SSE event: error saves upstream_sse_error diagnostic with Window="response".
	primaryMode.Store("200_sse_error")
	rec, _ = callGateway(t, rt, keyOptIn, "/v1/responses", `{"model":"gpt-4o","stream":true}`)
	obs = drainObservation(t, rt)
	if rec.Code != 200 || len(obs.Attempts) != 1 || obs.Attempts[0].UpstreamErrorCode != "server_error" {
		t.Fatalf("sse error attempt=%+v", obs.Attempts)
	}
	if len(obs.Diagnostics) != 1 || obs.Diagnostics[0].Category != "upstream_sse_error" || obs.Diagnostics[0].Window != "response" ||
		obs.Diagnostics[0].Status != 200 || obs.Diagnostics[0].ErrorCode != "server_error" || obs.Diagnostics[0].TextState != "recorded" {
		t.Fatalf("unexpected sse error diagnostic: %+v", obs.Diagnostics)
	}

	// 9. Strict slog ZERO-PLAINTEXT redline check!
	allLogs := logBuf.String()
	for name, forbidden := range map[string]string{
		"upstream_error_body_phrase": upstreamLeakBody,
		"upstream_secret":            upstreamSecret,
		"gateway_key":                keyOptIn,
		"inline_bearer":              "live-inline-tok-999",
		"huge_body_marker":           "START_MARKER",
	} {
		if strings.Contains(allLogs, forbidden) {
			t.Fatalf("SECURITY REDLINE VIOLATION: %s (%q) leaked into slog:\n%s", name, forbidden, allLogs)
		}
	}
}

func TestInFlightCompletedAttemptsAndDiagnosticsMemoryLifecycle(t *testing.T) {
	ctx := t.Context()
	store, _ := openGatewayTestStore(t, "inflight_diag.db")

	inBackup := make(chan struct{})
	releaseBackup := make(chan struct{})
	const secretErrPhrase = "RETRY_DIAGNOSTIC_TEXT_PRIVATE_999"

	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"error":{"type":"rate_limit_error","code":"rate_limit_exceeded","message":"`+secretErrPhrase+`"}}`)
	}))
	t.Cleanup(primary.Close)

	backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(inBackup)
		<-releaseBackup
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"id":"resp_2","model":"gpt-4o","status":"completed"}`)
	}))
	t.Cleanup(backup.Close)

	createTarget := func(address string) int64 {
		t.Helper()
		ids, _, err := store.CreateMinimalAccess(ctx, database.NewMinimalAccess{
			Upstream: database.UpstreamConfig{
				Connections: map[database.NativeInterface]database.UpstreamConnection{
					database.NativeOpenAI: {
						BaseURL: address,
						Endpoints: map[database.NativeEndpoint]string{
							{Version: database.NativeVersionV1, Operation: database.OperationResponses}: "/v1/responses",
						},
					},
				},
			},
			Credential: database.NewMinimalAccessCredential{
				Material:       "upstream-secret",
				Authentication: map[database.NativeInterface]database.UpstreamAuth{database.NativeOpenAI: {Mode: database.UpstreamAuthBearer}},
				ModelAccess:    map[database.NativeInterface]database.ModelAccess{database.NativeOpenAI: {Mode: database.ModelAccessDiscovery}},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		return ids.UpstreamID
	}
	primaryID := createTarget(primary.URL)
	backupID := createTarget(backup.URL)

	profID, err := store.CreateRequestProfile(ctx, database.NewRequestProfile{
		NativePassthroughMode: database.NativePassthroughAny,
		TargetSelection: &database.NewTargetSelection{
			Upstream:   database.NewTargetRange{AllowMode: database.TargetAllowAll},
			Credential: database.NewTargetRange{AllowMode: database.TargetAllowAll},
		},
		Routing: database.Routing{
			Selection:             "priority",
			UpstreamPriorities:    map[int64]int{primaryID: 10, backupID: 1},
			AllowRetries:          true,
			MaxAttempts:           2,
			FailoverStatuses:      []int{429},
			SaveUpstreamErrorText: true,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, keyMaterial, err := store.CreateGatewayKey(ctx, database.NewGatewayKey{RequestProfileID: profID})
	if err != nil {
		t.Fatal(err)
	}

	rt := NewRuntime(store)
	if err := rt.Refresh(ctx); err != nil {
		t.Fatal(err)
	}

	const reqID = "INFLIGHT-RETRY-001"
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"gpt-4o"}`))
		req = req.WithContext(logging.WithRequestID(ctx, reqID))
		req.Header.Set("Authorization", "Bearer "+keyMaterial)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		rt.ServeHTTP(rec, req)
		done <- rec
	}()

	<-inBackup

	snap := rt.InFlight(time.Now().UTC(), InFlightQuery{})
	if snap.Total != 1 || len(snap.Items) != 1 {
		t.Fatalf("unexpected in-flight snapshot: %+v", snap)
	}
	rawSnap, _ := json.Marshal(snap)
	if strings.Contains(string(rawSnap), secretErrPhrase) {
		t.Fatalf("InFlightSnapshot leaked raw diagnostic text: %s", rawSnap)
	}
	item := snap.Items[0]
	if item.ID != reqID || item.AttemptsCompleted != 1 || len(item.CompletedAttempts) != 1 ||
		item.DiagnosticCount != 1 || !item.HasDiagnosticText || item.CurrentAttempt == nil || item.CurrentAttempt.Ordinal != 2 {
		t.Fatalf("unexpected in-flight item during 2nd attempt: %+v", item)
	}
	ca := item.CompletedAttempts[0]
	if ca.Ordinal != 1 || ca.UpstreamID != primaryID || ca.Status != 429 || ca.UpstreamErrorCode != "rate_limit_exceeded" || !ca.HasDiagnosticText {
		t.Fatalf("unexpected completed attempt summary: %+v", ca)
	}

	// Default (includeText=false) strips text.
	noText, ok := rt.InFlightDiagnostics(reqID, false)
	if !ok || len(noText) != 1 || noText[0].Text != "" || noText[0].TextState != "recorded" || noText[0].ErrorCode != "rate_limit_exceeded" {
		t.Fatalf("unexpected default in-flight diagnostics: ok=%v items=%+v", ok, noText)
	}

	// Explicit includeText=true returns redacted text.
	withText, ok := rt.InFlightDiagnostics(reqID, true)
	if !ok || len(withText) != 1 || !strings.Contains(withText[0].Text, secretErrPhrase) || withText[0].TextState != "recorded" {
		t.Fatalf("unexpected includeText in-flight diagnostics: ok=%v items=%+v", ok, withText)
	}

	close(releaseBackup)
	rec := <-done
	if rec.Code != http.StatusOK {
		t.Fatalf("request failed: %d %s", rec.Code, rec.Body.String())
	}
	_ = drainObservation(t, rt)

	// After completion, in-flight diagnostics must return not-found.
	if items, ok := rt.InFlightDiagnostics(reqID, true); ok || items != nil {
		t.Fatalf("expected (nil, false) after completion, got ok=%v items=%+v", ok, items)
	}

	// Also verify unit-level retention cap and non-nil empty diagnostics slice.
	active := rt.inFlight.register("empty-req", time.Now().UTC())
	emptyItems, ok := rt.InFlightDiagnostics("empty-req", false)
	if !ok || emptyItems == nil || len(emptyItems) != 0 {
		t.Fatalf("expected non-nil empty slice for active req with no diagnostics, got ok=%v items=%#v", ok, emptyItems)
	}
	// Verify waiting_retry stage preserves completed_attempts cleanly.
	active.beginAttempt(1, time.Now().UTC(), primaryID, 1, "openai", "v1", "responses", "gpt-4o")
	active.finishAttempt(observation.Attempt{State: "transport_failure", TransportError: "connect", TransportErrorDetail: "dns"})
	active.setStage("waiting_retry")
	waitSnap := rt.InFlight(time.Now().UTC(), InFlightQuery{})
	if len(waitSnap.Items) != 1 || waitSnap.Items[0].Stage != "waiting_retry" || len(waitSnap.Items[0].CompletedAttempts) != 1 ||
		waitSnap.Items[0].CompletedAttempts[0].TransportErrorDetail != "dns" {
		t.Fatalf("unexpected waiting_retry snapshot: %+v", waitSnap.Items)
	}
	rt.inFlight.unregister("empty-req")
}
