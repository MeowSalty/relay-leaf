package gateway

import (
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"relay-leaf/backend/internal/catalog"
	"relay-leaf/backend/internal/database"
)

func strPtr(s string) *string { return &s }

type testHTTPProxy struct {
	server        *httptest.Server
	requireAuth   bool
	expectedUser  string
	expectedPass  string
	connectStatus int
	hits          atomic.Int32
	connectHits   atomic.Int32

	mu       sync.Mutex
	lastAuth string
}

func newTestHTTPProxy(t *testing.T, useTLS, requireAuth bool, user, pass string) *testHTTPProxy {
	t.Helper()
	p := &testHTTPProxy{
		requireAuth:  requireAuth,
		expectedUser: user,
		expectedPass: pass,
	}
	handler := http.HandlerFunc(p.serveHTTP)
	if useTLS {
		p.server = httptest.NewTLSServer(handler)
	} else {
		p.server = httptest.NewServer(handler)
	}
	t.Cleanup(p.server.Close)
	return p
}

func (p *testHTTPProxy) URL() string { return p.server.URL }

func (p *testHTTPProxy) LastAuth() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.lastAuth
}

func (p *testHTTPProxy) checkAuth(req *http.Request) bool {
	auth := req.Header.Get("Proxy-Authorization")
	p.mu.Lock()
	p.lastAuth = auth
	p.mu.Unlock()
	if !p.requireAuth {
		return true
	}
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte(p.expectedUser+":"+p.expectedPass))
	return auth == want
}

func (p *testHTTPProxy) serveHTTP(w http.ResponseWriter, req *http.Request) {
	p.hits.Add(1)
	if !p.checkAuth(req) {
		w.Header().Set("Proxy-Authenticate", `Basic realm="relay-leaf-test"`)
		w.WriteHeader(http.StatusProxyAuthRequired)
		_, _ = io.WriteString(w, "proxy auth required")
		return
	}
	if req.Method == http.MethodConnect {
		p.connectHits.Add(1)
		if p.connectStatus != 0 && p.connectStatus != http.StatusOK {
			w.WriteHeader(p.connectStatus)
			return
		}
		targetConn, err := net.DialTimeout("tcp", req.Host, 5*time.Second)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		hj, ok := w.(http.Hijacker)
		if !ok {
			_ = targetConn.Close()
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		clientConn, buf, err := hj.Hijack()
		if err != nil {
			_ = targetConn.Close()
			return
		}
		defer clientConn.Close()
		defer targetConn.Close()
		_, _ = io.WriteString(clientConn, "HTTP/1.1 200 Connection Established\r\n\r\n")
		if buf.Reader.Buffered() > 0 {
			_, _ = io.CopyN(targetConn, buf.Reader, int64(buf.Reader.Buffered()))
		}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _ = io.Copy(targetConn, clientConn)
			if tc, ok := targetConn.(*net.TCPConn); ok {
				_ = tc.CloseWrite()
			}
		}()
		go func() {
			defer wg.Done()
			_, _ = io.Copy(clientConn, targetConn)
			if tc, ok := clientConn.(*net.TCPConn); ok {
				_ = tc.CloseWrite()
			}
		}()
		wg.Wait()
		return
	}

	outReq, err := http.NewRequestWithContext(req.Context(), req.Method, req.RequestURI, req.Body)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	for k, vals := range req.Header {
		if strings.EqualFold(k, "Proxy-Authorization") || strings.EqualFold(k, "Proxy-Connection") {
			continue
		}
		for _, v := range vals {
			outReq.Header.Add(k, v)
		}
	}
	directTransport := newDirectTransport()
	defer directTransport.CloseIdleConnections()
	resp, err := directTransport.RoundTrip(outReq)
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	for k, vals := range resp.Header {
		for _, v := range vals {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	flusher, canFlush := w.(http.Flusher)
	buf := make([]byte, 4096)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			_, _ = w.Write(buf[:n])
			if canFlush {
				flusher.Flush()
			}
		}
		if readErr != nil {
			break
		}
	}
}

type testSOCKS5Proxy struct {
	listener      net.Listener
	requireAuth   bool
	expectedUser  string
	expectedPass  string
	domainMap     map[string]string
	rejectConnect byte
	hits          atomic.Int32
	authOK        atomic.Int32
	authFailed    atomic.Int32

	mu         sync.Mutex
	lastATYP   byte
	lastDomain string
	conns      map[net.Conn]struct{}
}

func newTestSOCKS5Proxy(t *testing.T, requireAuth bool, user, pass string, domainMap map[string]string) *testSOCKS5Proxy {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &testSOCKS5Proxy{
		listener:     ln,
		requireAuth:  requireAuth,
		expectedUser: user,
		expectedPass: pass,
		domainMap:    domainMap,
		conns:        make(map[net.Conn]struct{}),
	}
	go p.acceptLoop()
	t.Cleanup(func() {
		_ = ln.Close()
		p.mu.Lock()
		for c := range p.conns {
			_ = c.Close()
		}
		p.mu.Unlock()
	})
	return p
}

func (p *testSOCKS5Proxy) URL() string { return "socks5://" + p.listener.Addr().String() }

func (p *testSOCKS5Proxy) LastTarget() (byte, string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.lastATYP, p.lastDomain
}

func (p *testSOCKS5Proxy) acceptLoop() {
	for {
		conn, err := p.listener.Accept()
		if err != nil {
			return
		}
		p.mu.Lock()
		p.conns[conn] = struct{}{}
		p.mu.Unlock()
		go func() {
			defer func() {
				_ = conn.Close()
				p.mu.Lock()
				delete(p.conns, conn)
				p.mu.Unlock()
			}()
			p.handleConn(conn)
		}()
	}
}

func (p *testSOCKS5Proxy) handleConn(conn net.Conn) {
	p.hits.Add(1)
	header := make([]byte, 2)
	if _, err := io.ReadFull(conn, header); err != nil || header[0] != 0x05 {
		return
	}
	methods := make([]byte, int(header[1]))
	if _, err := io.ReadFull(conn, methods); err != nil {
		return
	}
	if p.requireAuth {
		if !slices.Contains(methods, 0x02) {
			p.authFailed.Add(1)
			_, _ = conn.Write([]byte{0x05, 0xFF})
			return
		}
		_, _ = conn.Write([]byte{0x05, 0x02})
		verUlen := make([]byte, 2)
		if _, err := io.ReadFull(conn, verUlen); err != nil || verUlen[0] != 0x01 {
			return
		}
		uname := make([]byte, int(verUlen[1]))
		if _, err := io.ReadFull(conn, uname); err != nil {
			return
		}
		plen := make([]byte, 1)
		if _, err := io.ReadFull(conn, plen); err != nil {
			return
		}
		passwd := make([]byte, int(plen[0]))
		if _, err := io.ReadFull(conn, passwd); err != nil {
			return
		}
		if string(uname) != p.expectedUser || string(passwd) != p.expectedPass {
			p.authFailed.Add(1)
			_, _ = conn.Write([]byte{0x01, 0x01})
			return
		}
		p.authOK.Add(1)
		_, _ = conn.Write([]byte{0x01, 0x00})
	} else {
		_, _ = conn.Write([]byte{0x05, 0x00})
	}

	reqHead := make([]byte, 4)
	if _, err := io.ReadFull(conn, reqHead); err != nil || reqHead[0] != 0x05 || reqHead[1] != 0x01 {
		return
	}
	atyp := reqHead[3]
	var host string
	switch atyp {
	case 0x01:
		addr := make([]byte, 4)
		if _, err := io.ReadFull(conn, addr); err != nil {
			return
		}
		host = net.IP(addr).String()
	case 0x03:
		dlen := make([]byte, 1)
		if _, err := io.ReadFull(conn, dlen); err != nil {
			return
		}
		domain := make([]byte, int(dlen[0]))
		if _, err := io.ReadFull(conn, domain); err != nil {
			return
		}
		host = string(domain)
	case 0x04:
		addr := make([]byte, 16)
		if _, err := io.ReadFull(conn, addr); err != nil {
			return
		}
		host = net.IP(addr).String()
	default:
		_, _ = conn.Write([]byte{0x05, 0x08, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	portBuf := make([]byte, 2)
	if _, err := io.ReadFull(conn, portBuf); err != nil {
		return
	}
	port := binary.BigEndian.Uint16(portBuf)

	p.mu.Lock()
	p.lastATYP = atyp
	p.lastDomain = host
	p.mu.Unlock()

	if p.rejectConnect != 0 {
		_, _ = conn.Write([]byte{0x05, p.rejectConnect, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}

	dialAddr := net.JoinHostPort(host, strconv.Itoa(int(port)))
	if mapped, ok := p.domainMap[host]; ok {
		dialAddr = mapped
	} else if mapped, ok := p.domainMap[dialAddr]; ok {
		dialAddr = mapped
	}
	targetConn, err := net.DialTimeout("tcp", dialAddr, 5*time.Second)
	if err != nil {
		_, _ = conn.Write([]byte{0x05, 0x05, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	defer targetConn.Close()
	_, _ = conn.Write([]byte{0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, 0, 0})

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(targetConn, conn)
		if tc, ok := targetConn.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(conn, targetConn)
		if tc, ok := conn.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
	}()
	wg.Wait()
}

func trustTestServers(servers ...*httptest.Server) *tls.Config {
	pool := x509.NewCertPool()
	for _, s := range servers {
		if s != nil && s.Certificate() != nil {
			pool.AddCert(s.Certificate())
		}
	}
	return &tls.Config{RootCAs: pool}
}

func setupMinimalProxyTarget(t *testing.T, store *database.Store, baseURL string, proxyID *string, runtimeSettings database.UpstreamRuntime, modelAccess *database.ModelAccess) (database.MinimalAccessIDs, string) {
	t.Helper()
	ma := database.ModelAccess{Mode: database.ModelAccessDiscovery}
	if modelAccess != nil {
		ma = *modelAccess
	}
	ids, key, err := store.CreateMinimalAccess(t.Context(), database.NewMinimalAccess{
		Upstream: database.UpstreamConfig{
			ProxyID:         proxyID,
			RuntimeSettings: runtimeSettings,
			Connections: map[database.NativeInterface]database.UpstreamConnection{
				database.NativeAnthropic: {
					BaseURL:   baseURL,
					Endpoints: map[database.NativeEndpoint]string{{Version: "v1", Operation: database.OperationMessages}: "/messages"},
				},
			},
		},
		Credential: database.NewMinimalAccessCredential{
			Material: "upstream-cred-secret",
			Authentication: map[database.NativeInterface]database.UpstreamAuth{
				database.NativeAnthropic: {Mode: database.UpstreamAuthBearer},
			},
			ModelAccess: map[database.NativeInterface]database.ModelAccess{
				database.NativeAnthropic: ma,
			},
		},
		NativePassthroughMode: database.NativePassthroughAny,
	})
	if err != nil {
		t.Fatal(err)
	}
	return ids, key
}

func callMessages(runtime *Runtime, key string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"wire"}`))
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	runtime.ServeHTTP(rec, req)
	return rec
}

func clearObservations(runtime *Runtime) {
	for {
		select {
		case <-runtime.observations:
		default:
			return
		}
	}
}

func TestDirectUpstreamIgnoresEnvironmentProxy(t *testing.T) {
	ctx := t.Context()
	store, _ := openGatewayTestStore(t, "direct-env.db")

	var trapHits atomic.Int32
	trap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		trapHits.Add(1)
		t.Errorf("direct upstream unexpectedly hit env proxy trap: %s %s", req.Method, req.URL)
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(trap.Close)

	t.Setenv("HTTP_PROXY", trap.URL)
	t.Setenv("HTTPS_PROXY", trap.URL)
	t.Setenv("NO_PROXY", "")

	var upstreamHits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		upstreamHits.Add(1)
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(upstream.Close)

	_, key := setupMinimalProxyTarget(t, store, upstream.URL, nil, database.UpstreamRuntime{}, nil)
	runtime := NewRuntime(store)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}

	resp := callMessages(runtime, key)
	if resp.Code != http.StatusOK || upstreamHits.Load() != 1 || trapHits.Load() != 0 {
		t.Fatalf("status=%d body=%s upstreamHits=%d trapHits=%d", resp.Code, resp.Body, upstreamHits.Load(), trapHits.Load())
	}
}

func TestHTTPProxyPlainAndHTTPSConnectWithAuthAndNoDirectFallback(t *testing.T) {
	ctx := t.Context()
	store, _ := openGatewayTestStore(t, "http-proxy.db")

	var plainUpstreamHits atomic.Int32
	plainUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		plainUpstreamHits.Add(1)
		if req.Header.Get("Proxy-Authorization") != "" {
			t.Errorf("Proxy-Authorization leaked to upstream: %q", req.Header.Get("Proxy-Authorization"))
		}
		_, _ = io.WriteString(w, `{"via":"plain"}`)
	}))
	t.Cleanup(plainUpstream.Close)

	var tlsUpstreamHits atomic.Int32
	tlsUpstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		tlsUpstreamHits.Add(1)
		_, _ = io.WriteString(w, `{"via":"tls"}`)
	}))
	t.Cleanup(tlsUpstream.Close)

	noAuthProxy := newTestHTTPProxy(t, false, false, "", "")
	authProxy := newTestHTTPProxy(t, false, true, "alice", "s3cr3t-http")
	tlsProxy := newTestHTTPProxy(t, true, true, "bob", "s3cr3t-https")

	runtime := NewRuntime(store)
	runtime.transport.TLSClientConfig = trustTestServers(tlsUpstream, tlsProxy.server)

	createProxy := func(rawURL string, user, pass *string) *string {
		t.Helper()
		id, err := store.CreateOutboundProxy(ctx, database.OutboundProxyInput{
			URL:      rawURL,
			Username: user,
			Password: pass,
		})
		if err != nil {
			t.Fatal(err)
		}
		s := strconv.FormatInt(id, 10)
		return &s
	}

	t.Run("plain HTTP target via unauthenticated HTTP proxy", func(t *testing.T) {
		plainUpstreamHits.Store(0)
		noAuthProxy.hits.Store(0)
		pid := createProxy(noAuthProxy.URL(), nil, nil)
		_, key := setupMinimalProxyTarget(t, store, plainUpstream.URL, pid, database.UpstreamRuntime{}, nil)
		if err := runtime.Refresh(ctx); err != nil {
			t.Fatal(err)
		}
		resp := callMessages(runtime, key)
		if resp.Code != http.StatusOK || noAuthProxy.hits.Load() != 1 || plainUpstreamHits.Load() != 1 {
			t.Fatalf("status=%d body=%s proxyHits=%d upstreamHits=%d", resp.Code, resp.Body, noAuthProxy.hits.Load(), plainUpstreamHits.Load())
		}
	})

	t.Run("plain HTTP target via authenticated HTTP proxy", func(t *testing.T) {
		plainUpstreamHits.Store(0)
		authProxy.hits.Store(0)
		pid := createProxy(authProxy.URL(), strPtr("alice"), strPtr("s3cr3t-http"))
		_, key := setupMinimalProxyTarget(t, store, plainUpstream.URL, pid, database.UpstreamRuntime{}, nil)
		if err := runtime.Refresh(ctx); err != nil {
			t.Fatal(err)
		}
		resp := callMessages(runtime, key)
		wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("alice:s3cr3t-http"))
		if resp.Code != http.StatusOK || authProxy.hits.Load() != 1 || plainUpstreamHits.Load() != 1 || authProxy.LastAuth() != wantAuth {
			t.Fatalf("status=%d proxyHits=%d upstreamHits=%d auth=%q want=%q", resp.Code, authProxy.hits.Load(), plainUpstreamHits.Load(), authProxy.LastAuth(), wantAuth)
		}
	})

	t.Run("plain HTTP target wrong proxy credentials never leaks 407 or falls back to direct", func(t *testing.T) {
		clearObservations(runtime)
		plainUpstreamHits.Store(0)
		authProxy.hits.Store(0)
		pid := createProxy(authProxy.URL(), strPtr("alice"), strPtr("wrong-password"))
		_, key := setupMinimalProxyTarget(t, store, plainUpstream.URL, pid, database.UpstreamRuntime{}, nil)
		if err := runtime.Refresh(ctx); err != nil {
			t.Fatal(err)
		}
		resp := callMessages(runtime, key)
		if resp.Code != http.StatusBadGateway || plainUpstreamHits.Load() != 0 || authProxy.hits.Load() != 1 {
			t.Fatalf("status=%d body=%s proxyHits=%d upstreamHits=%d", resp.Code, resp.Body, authProxy.hits.Load(), plainUpstreamHits.Load())
		}
		obs := drainObservation(t, runtime)
		if len(obs.Attempts) != 1 || obs.Attempts[0].Sending != "not_sent" || obs.Attempts[0].TransportError != "connect" {
			t.Fatalf("unexpected attempt observation: %+v", obs.Attempts)
		}
	})

	t.Run("HTTPS CONNECT target via authenticated HTTP proxy", func(t *testing.T) {
		tlsUpstreamHits.Store(0)
		authProxy.hits.Store(0)
		authProxy.connectHits.Store(0)
		pid := createProxy(authProxy.URL(), strPtr("alice"), strPtr("s3cr3t-http"))
		_, key := setupMinimalProxyTarget(t, store, tlsUpstream.URL, pid, database.UpstreamRuntime{}, nil)
		if err := runtime.Refresh(ctx); err != nil {
			t.Fatal(err)
		}
		resp := callMessages(runtime, key)
		wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("alice:s3cr3t-http"))
		if resp.Code != http.StatusOK || authProxy.connectHits.Load() != 1 || tlsUpstreamHits.Load() != 1 || authProxy.LastAuth() != wantAuth {
			t.Fatalf("status=%d body=%s connectHits=%d tlsHits=%d auth=%q", resp.Code, resp.Body, authProxy.connectHits.Load(), tlsUpstreamHits.Load(), authProxy.LastAuth())
		}
	})

	t.Run("HTTPS CONNECT target wrong proxy credentials fails without direct fallback", func(t *testing.T) {
		clearObservations(runtime)
		tlsUpstreamHits.Store(0)
		authProxy.hits.Store(0)
		pid := createProxy(authProxy.URL(), strPtr("alice"), strPtr("bad-pass"))
		_, key := setupMinimalProxyTarget(t, store, tlsUpstream.URL, pid, database.UpstreamRuntime{}, nil)
		if err := runtime.Refresh(ctx); err != nil {
			t.Fatal(err)
		}
		resp := callMessages(runtime, key)
		if resp.Code != http.StatusBadGateway || tlsUpstreamHits.Load() != 0 || authProxy.hits.Load() != 1 {
			t.Fatalf("status=%d body=%s proxyHits=%d tlsHits=%d", resp.Code, resp.Body, authProxy.hits.Load(), tlsUpstreamHits.Load())
		}
		obs := drainObservation(t, runtime)
		if len(obs.Attempts) != 1 || obs.Attempts[0].Sending != "not_sent" || obs.Attempts[0].TransportError != "connect" {
			t.Fatalf("unexpected CONNECT auth failure observation: %+v", obs.Attempts)
		}
	})

	t.Run("HTTPS proxy with auth forwards to TLS upstream", func(t *testing.T) {
		tlsUpstreamHits.Store(0)
		tlsProxy.connectHits.Store(0)
		pid := createProxy(tlsProxy.URL(), strPtr("bob"), strPtr("s3cr3t-https"))
		_, key := setupMinimalProxyTarget(t, store, tlsUpstream.URL, pid, database.UpstreamRuntime{}, nil)
		if err := runtime.Refresh(ctx); err != nil {
			t.Fatal(err)
		}
		resp := callMessages(runtime, key)
		if resp.Code != http.StatusOK || tlsProxy.connectHits.Load() != 1 || tlsUpstreamHits.Load() != 1 {
			t.Fatalf("status=%d body=%s connectHits=%d tlsHits=%d", resp.Code, resp.Body, tlsProxy.connectHits.Load(), tlsUpstreamHits.Load())
		}
	})
}

func TestSOCKS5ProxyAuthDomainResolutionAndFailure(t *testing.T) {
	ctx := t.Context()
	store, _ := openGatewayTestStore(t, "socks5-proxy.db")

	var upstreamHits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		upstreamHits.Add(1)
		_, _ = io.WriteString(w, `{"via":"socks5"}`)
	}))
	t.Cleanup(upstream.Close)
	parsedUpstream, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}

	const virtualHost = "socks5-remote-only.invalid"
	socks := newTestSOCKS5Proxy(t, true, "socks-user", "socks-pass", map[string]string{
		virtualHost: parsedUpstream.Host,
	})

	runtime := NewRuntime(store)
	createProxy := func(rawURL string, user, pass *string) *string {
		t.Helper()
		id, err := store.CreateOutboundProxy(ctx, database.OutboundProxyInput{
			URL:      rawURL,
			Username: user,
			Password: pass,
		})
		if err != nil {
			t.Fatal(err)
		}
		s := strconv.FormatInt(id, 10)
		return &s
	}

	t.Run("SOCKS5 auth success and proxy-side domain resolution ATYP=0x03", func(t *testing.T) {
		upstreamHits.Store(0)
		pid := createProxy(socks.URL(), strPtr("socks-user"), strPtr("socks-pass"))
		_, key := setupMinimalProxyTarget(t, store, "http://"+virtualHost, pid, database.UpstreamRuntime{}, nil)
		if err := runtime.Refresh(ctx); err != nil {
			t.Fatal(err)
		}
		resp := callMessages(runtime, key)
		atyp, domain := socks.LastTarget()
		if resp.Code != http.StatusOK || upstreamHits.Load() != 1 || socks.authOK.Load() != 1 || atyp != 0x03 || domain != virtualHost {
			t.Fatalf("status=%d body=%s upstreamHits=%d authOK=%d atyp=0x%02x domain=%q", resp.Code, resp.Body, upstreamHits.Load(), socks.authOK.Load(), atyp, domain)
		}
	})

	t.Run("SOCKS5 auth failure does not fall back to direct", func(t *testing.T) {
		clearObservations(runtime)
		upstreamHits.Store(0)
		socks.authFailed.Store(0)
		pid := createProxy(socks.URL(), strPtr("socks-user"), strPtr("wrong-socks-pass"))
		_, key := setupMinimalProxyTarget(t, store, upstream.URL, pid, database.UpstreamRuntime{}, nil)
		if err := runtime.Refresh(ctx); err != nil {
			t.Fatal(err)
		}
		resp := callMessages(runtime, key)
		if resp.Code != http.StatusBadGateway || upstreamHits.Load() != 0 || socks.authFailed.Load() != 1 {
			t.Fatalf("status=%d body=%s upstreamHits=%d authFailed=%d", resp.Code, resp.Body, upstreamHits.Load(), socks.authFailed.Load())
		}
		obs := drainObservation(t, runtime)
		if len(obs.Attempts) != 1 || obs.Attempts[0].Sending != "not_sent" || obs.Attempts[0].TransportError != "connect" {
			t.Fatalf("unexpected SOCKS5 auth failure observation: %+v", obs.Attempts)
		}
	})

	t.Run("unreachable SOCKS5 proxy classified as not_sent connect", func(t *testing.T) {
		clearObservations(runtime)
		upstreamHits.Store(0)
		closedLn, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		deadAddr := closedLn.Addr().String()
		_ = closedLn.Close()

		pid := createProxy("socks5://"+deadAddr, nil, nil)
		_, key := setupMinimalProxyTarget(t, store, upstream.URL, pid, database.UpstreamRuntime{}, nil)
		if err := runtime.Refresh(ctx); err != nil {
			t.Fatal(err)
		}
		resp := callMessages(runtime, key)
		if resp.Code != http.StatusBadGateway || upstreamHits.Load() != 0 {
			t.Fatalf("status=%d body=%s upstreamHits=%d", resp.Code, resp.Body, upstreamHits.Load())
		}
		obs := drainObservation(t, runtime)
		if len(obs.Attempts) != 1 || obs.Attempts[0].Sending != "not_sent" || obs.Attempts[0].TransportError != "connect" {
			t.Fatalf("unexpected unreachable SOCKS5 observation: %+v", obs.Attempts)
		}
	})
}

func TestProxyFailuresSafeFailoverAndCooldown(t *testing.T) {
	ctx := t.Context()
	store, _ := openGatewayTestStore(t, "proxy-failover.db")

	var primaryUpstreamHits, backupHits atomic.Int32
	primaryPlain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		primaryUpstreamHits.Add(1)
		_, _ = io.WriteString(w, `{"from":"primary"}`)
	}))
	t.Cleanup(primaryPlain.Close)

	primaryTLS := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		primaryUpstreamHits.Add(1)
		_, _ = io.WriteString(w, `{"from":"primary-tls"}`)
	}))
	t.Cleanup(primaryTLS.Close)

	backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		backupHits.Add(1)
		_, _ = io.WriteString(w, `{"from":"backup"}`)
	}))
	t.Cleanup(backup.Close)

	// Closed local port for dial failure.
	closedLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	deadProxyURL := "http://" + closedLn.Addr().String()
	_ = closedLn.Close()

	http407Proxy := newTestHTTPProxy(t, false, true, "u", "correct")
	connect502Proxy := newTestHTTPProxy(t, false, false, "", "")
	connect502Proxy.connectStatus = http.StatusBadGateway
	socksAuthFailProxy := newTestSOCKS5Proxy(t, true, "u", "correct", nil)
	socksRejectProxy := newTestSOCKS5Proxy(t, false, "", "", nil)
	socksRejectProxy.rejectConnect = 0x04 // host unreachable

	runtime := NewRuntime(store)
	runtime.transport.TLSClientConfig = trustTestServers(primaryTLS)

	backupIDs, _ := setupMinimalProxyTarget(t, store, backup.URL, nil, database.UpstreamRuntime{}, nil)

	scenarios := []struct {
		name      string
		targetURL string
		proxyURL  string
		user      *string
		pass      *string
	}{
		{name: "proxy dial refused", targetURL: primaryPlain.URL, proxyURL: deadProxyURL},
		{name: "plain HTTP proxy 407", targetURL: primaryPlain.URL, proxyURL: http407Proxy.URL(), user: strPtr("u"), pass: strPtr("wrong")},
		{name: "HTTPS CONNECT 502", targetURL: primaryTLS.URL, proxyURL: connect502Proxy.URL()},
		{name: "SOCKS5 auth fail", targetURL: primaryPlain.URL, proxyURL: socksAuthFailProxy.URL(), user: strPtr("u"), pass: strPtr("wrong")},
		{name: "SOCKS5 connect rejected", targetURL: primaryPlain.URL, proxyURL: socksRejectProxy.URL()},
	}

	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			clearObservations(runtime)
			primaryUpstreamHits.Store(0)
			backupHits.Store(0)
			proxyID, err := store.CreateOutboundProxy(ctx, database.OutboundProxyInput{
				URL:      sc.proxyURL,
				Username: sc.user,
				Password: sc.pass,
			})
			if err != nil {
				t.Fatal(err)
			}
			pidStr := strconv.FormatInt(proxyID, 10)
			primaryIDs, _ := setupMinimalProxyTarget(t, store, sc.targetURL, &pidStr, database.UpstreamRuntime{
				CooldownMilliseconds:     60_000,
				CooldownTransportFailure: true,
			}, nil)

			profileID, err := store.CreateRequestProfile(ctx, database.NewRequestProfile{
				NativePassthroughMode: database.NativePassthroughAny,
				TargetSelection: &database.NewTargetSelection{
					Upstream: database.NewTargetRange{
						AllowMode: database.TargetAllowMatching,
						Allow: []database.TargetConditionInput{
							{ObjectMode: database.TargetObjectIDs, ObjectIDs: []int64{primaryIDs.UpstreamID, backupIDs.UpstreamID}},
						},
					},
					Credential: database.NewTargetRange{AllowMode: database.TargetAllowAll},
				},
				Routing: database.Routing{
					AllowRetries:            true,
					MaxAttempts:             2,
					Selection:               "priority",
					UpstreamPriorities:      map[int64]int{primaryIDs.UpstreamID: 10, backupIDs.UpstreamID: 1},
					FailoverTransportErrors: []string{"connect"},
					// Intentionally omit FailoverDuplicateTransportErrors to prove notSent=true enables safe failover!
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			_, key, err := store.CreateGatewayKey(ctx, database.NewGatewayKey{RequestProfileID: profileID})
			if err != nil {
				t.Fatal(err)
			}
			if err := runtime.Refresh(ctx); err != nil {
				t.Fatal(err)
			}

			resp := callMessages(runtime, key)
			if resp.Code != http.StatusOK || !strings.Contains(resp.Body.String(), `"from":"backup"`) || backupHits.Load() != 1 || primaryUpstreamHits.Load() != 0 {
				t.Fatalf("status=%d body=%s backupHits=%d primaryHits=%d", resp.Code, resp.Body, backupHits.Load(), primaryUpstreamHits.Load())
			}
			obs := drainObservation(t, runtime)
			if len(obs.Attempts) != 2 {
				t.Fatalf("attempts=%d want 2: %+v", len(obs.Attempts), obs.Attempts)
			}
			if obs.Attempts[0].Sending != "not_sent" || obs.Attempts[0].TransportError != "connect" || obs.Attempts[0].State != "transport_failure" {
				t.Fatalf("attempt 0 unexpected: %+v", obs.Attempts[0])
			}
			if obs.Attempts[1].Status != http.StatusOK || obs.Attempts[1].UpstreamID != backupIDs.UpstreamID {
				t.Fatalf("attempt 1 unexpected: %+v", obs.Attempts[1])
			}

			// Verify cooldown was installed on primary target.
			health := runtime.Health(time.Now(), primaryIDs.UpstreamID)
			if len(health.Cooldowns) != 1 || health.Cooldowns[0].Trigger != "transport_failure" || health.Cooldowns[0].UpstreamID != primaryIDs.UpstreamID {
				t.Fatalf("expected active transport_failure cooldown on primary, got %+v", health.Cooldowns)
			}
		})
	}
}

func TestProxyEditBatchPublicationWarmReuseCooldownInvalidationAndInFlightStream(t *testing.T) {
	ctx := t.Context()
	store, _ := openGatewayTestStore(t, "proxy-lifecycle.db")

	streamStarted := make(chan struct{}, 1)
	streamRelease := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Header.Get("X-Long-Stream") == "1" {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "data: chunk-1\n\n")
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			select {
			case streamStarted <- struct{}{}:
			default:
			}
			<-streamRelease
			_, _ = io.WriteString(w, "data: chunk-2\n\n")
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			return
		}
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(upstream.Close)

	proxyA := newTestHTTPProxy(t, false, true, "userA", "passA")
	proxyB := newTestHTTPProxy(t, false, true, "userB", "passB")

	proxyID, err := store.CreateOutboundProxy(ctx, database.OutboundProxyInput{
		DisplayName: strPtr("Proxy-Initial"),
		URL:         proxyA.URL(),
		Username:    strPtr("userA"),
		Password:    strPtr("passA"),
	})
	if err != nil {
		t.Fatal(err)
	}
	pidStr := strconv.FormatInt(proxyID, 10)
	ids, key := setupMinimalProxyTarget(t, store, upstream.URL, &pidStr, database.UpstreamRuntime{
		CooldownMilliseconds:     60_000,
		CooldownTransportFailure: true,
		CooldownStatuses:         []int{503},
	}, &database.ModelAccess{
		Mode:          database.ModelAccessDiscovery,
		CatalogFilter: &database.CatalogFilter{Mode: "all"},
	})

	runtime := NewRuntime(store)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}

	// Capture initial managed transport pointer.
	_, planBefore, err := runtime.pin(key)
	if err != nil || len(planBefore.targets) != 1 || planBefore.targets[0].managed == nil {
		t.Fatalf("expected managed transport on initial plan: err=%v", err)
	}
	managedA := planBefore.targets[0].managed

	// Rename-only edit (no URL/auth change) must preserve warm transport pool!
	_, marks, _, err := store.GetOutboundProxyForEdit(ctx, proxyID)
	if err != nil {
		t.Fatal(err)
	}
	state, err := runtime.Change(ctx, func() error {
		return store.UpdateOutboundProxy(ctx, proxyID, database.OutboundProxyEdit{
			DisplayName: &database.FieldEdit[*string]{Baseline: marks.DisplayName, Value: strPtr("Proxy-Renamed")},
		})
	}, func() []PublicationTarget { return []PublicationTarget{{Kind: "proxy", ID: proxyID}} })
	if err != nil || state != Applied {
		t.Fatalf("rename proxy state=%s err=%v", state, err)
	}
	_, planAfterRename, err := runtime.pin(key)
	if err != nil || planAfterRename.targets[0].managed != managedA {
		t.Fatal("proxy rename replaced warm managedTransport instead of reusing it")
	}

	// Install catalog status & start an in-flight SSE stream on Proxy A.
	source, err := store.UpstreamCatalogSource(ctx, ids.UpstreamCredentialID, database.NativeAnthropic)
	if err != nil {
		t.Fatal(err)
	}
	runtime.noteCatalogRefresh(source, true)
	if status := runtime.CredentialCatalogStatus(ids.UpstreamCredentialID, database.NativeAnthropic); status.State != "current" {
		t.Fatalf("expected current catalog status, got %+v", status)
	}

	streamDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"wire","stream":true}`))
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("X-Long-Stream", "1")
		rec := httptest.NewRecorder()
		runtime.ServeHTTP(rec, req)
		streamDone <- rec
	}()

	select {
	case <-streamStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("in-flight SSE stream did not start")
	}

	// While stream is in flight, also install a cooldown on this target so we verify proxy edit invalidates it.
	op, _ := identifyOperation(httptest.NewRequest(http.MethodPost, "/v1/messages", nil))
	runtime.noteUpstreamOutcome(planAfterRename.targets[0], op, "wire", http.StatusServiceUnavailable)
	if health := runtime.Health(time.Now(), ids.UpstreamID); len(health.Cooldowns) != 1 {
		t.Fatalf("expected 1 active cooldown before proxy edit, got %+v", health.Cooldowns)
	}

	// Update proxy URL + auth to Proxy B while SSE stream is still running on Proxy A.
	_, marks, _, err = store.GetOutboundProxyForEdit(ctx, proxyID)
	if err != nil {
		t.Fatal(err)
	}
	state, err = runtime.Change(ctx, func() error {
		return store.UpdateOutboundProxy(ctx, proxyID, database.OutboundProxyEdit{
			URL:      &database.FieldEdit[string]{Baseline: marks.URL, Value: proxyB.URL()},
			Username: &database.FieldEdit[*string]{Baseline: marks.Username, Value: strPtr("userB")},
			Password: &database.FieldEdit[*string]{Baseline: marks.Password, Value: strPtr("passB")},
		})
	}, func() []PublicationTarget { return []PublicationTarget{{Kind: "proxy", ID: proxyID}} })
	if err != nil || state != Applied {
		t.Fatalf("switch proxy state=%s err=%v", state, err)
	}

	// Old managedA must be retired yet still held with refs == 1 by the active SSE stream.
	managedA.mu.Lock()
	retiredNow, refsNow := managedA.retired, managedA.refs
	managedA.mu.Unlock()
	if !retiredNow || refsNow != 1 {
		t.Fatalf("expected managedA retired=true refs=1 while stream in-flight, got retired=%v refs=%d", retiredNow, refsNow)
	}

	// Cooldown and catalog status must be invalidated immediately!
	if health := runtime.Health(time.Now(), ids.UpstreamID); len(health.Cooldowns) != 0 {
		t.Fatalf("expected cooldown invalidated after proxy change, got %+v", health.Cooldowns)
	}
	if status := runtime.CredentialCatalogStatus(ids.UpstreamCredentialID, database.NativeAnthropic); status.State != "unknown" {
		t.Fatalf("expected catalog status reset to unknown after proxy change, got %+v", status)
	}

	// New request must immediately route through Proxy B (and NOT be blocked by the invalidated cooldown).
	proxyB.hits.Store(0)
	respB := callMessages(runtime, key)
	if respB.Code != http.StatusOK || proxyB.hits.Load() != 1 {
		t.Fatalf("new request after proxy edit: status=%d body=%s proxyBHits=%d", respB.Code, respB.Body, proxyB.hits.Load())
	}

	// Release the in-flight SSE stream and verify it finishes cleanly on Proxy A and drops refs to 0.
	close(streamRelease)
	select {
	case sseRec := <-streamDone:
		if sseRec.Code != http.StatusOK || !strings.Contains(sseRec.Body.String(), "data: chunk-1") || !strings.Contains(sseRec.Body.String(), "data: chunk-2") {
			t.Fatalf("in-flight SSE stream failed: status=%d body=%q", sseRec.Code, sseRec.Body.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("in-flight SSE stream did not complete")
	}

	managedA.mu.Lock()
	refsAfter := managedA.refs
	managedA.mu.Unlock()
	if refsAfter != 0 {
		t.Fatalf("expected managedA refs=0 after stream exit, got %d", refsAfter)
	}
}

func TestProxyEditHoldFailedBatchesPreservesOldTransport(t *testing.T) {
	ctx := t.Context()
	store, dbPath := openGatewayTestStore(t, "proxy-hold-batch.db")

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(upstream.Close)

	proxyA := newTestHTTPProxy(t, false, false, "", "")
	proxyB := newTestHTTPProxy(t, false, false, "", "")

	proxyID, err := store.CreateOutboundProxy(ctx, database.OutboundProxyInput{URL: proxyA.URL()})
	if err != nil {
		t.Fatal(err)
	}
	pidStr := strconv.FormatInt(proxyID, 10)

	// Shared upstream bound to proxyID, and an extra upstream that will be corrupted to fail profile 2.
	sharedUp, err := store.CreateUpstream(ctx, database.UpstreamConfig{
		ProxyID: &pidStr,
		Connections: map[database.NativeInterface]database.UpstreamConnection{
			database.NativeAnthropic: {BaseURL: upstream.URL, Endpoints: map[database.NativeEndpoint]string{{Version: "v1", Operation: database.OperationMessages}: "/messages"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	sharedCred, err := store.CreateUpstreamCredential(ctx, database.NewUpstreamCredential{
		UpstreamID: sharedUp, Material: "tok-1",
		Authentication: map[database.NativeInterface]database.UpstreamAuth{database.NativeAnthropic: {Mode: database.UpstreamAuthBearer}},
		ModelAccess:    map[database.NativeInterface]database.ModelAccess{database.NativeAnthropic: {Mode: database.ModelAccessDiscovery}},
	})
	if err != nil {
		t.Fatal(err)
	}
	otherUp, err := store.CreateUpstream(ctx, database.UpstreamConfig{
		Connections: map[database.NativeInterface]database.UpstreamConnection{
			database.NativeAnthropic: {BaseURL: upstream.URL, Endpoints: map[database.NativeEndpoint]string{{Version: "v1", Operation: database.OperationMessages}: "/messages"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	otherCred, err := store.CreateUpstreamCredential(ctx, database.NewUpstreamCredential{
		UpstreamID: otherUp, Material: "tok-2",
		Authentication: map[database.NativeInterface]database.UpstreamAuth{database.NativeAnthropic: {Mode: database.UpstreamAuthBearer}},
		ModelAccess:    map[database.NativeInterface]database.ModelAccess{database.NativeAnthropic: {Mode: database.ModelAccessDiscovery}},
	})
	if err != nil {
		t.Fatal(err)
	}

	makeProfile := func(upIDs, credIDs []int64) (int64, string) {
		t.Helper()
		id, err := store.CreateRequestProfile(ctx, database.NewRequestProfile{
			NativePassthroughMode: database.NativePassthroughAny,
			TargetSelection: &database.NewTargetSelection{
				Upstream:   database.NewTargetRange{AllowMode: database.TargetAllowMatching, Allow: []database.TargetConditionInput{{ObjectMode: database.TargetObjectIDs, ObjectIDs: upIDs}}},
				Credential: database.NewTargetRange{AllowMode: database.TargetAllowMatching, Allow: []database.TargetConditionInput{{ObjectMode: database.TargetObjectIDs, ObjectIDs: credIDs}}},
			},
			Routing: database.Routing{Selection: "weighted"},
		})
		if err != nil {
			t.Fatal(err)
		}
		_, key, err := store.CreateGatewayKey(ctx, database.NewGatewayKey{RequestProfileID: id})
		if err != nil {
			t.Fatal(err)
		}
		return id, key
	}

	p1ID, key1 := makeProfile([]int64{sharedUp}, []int64{sharedCred})
	p2ID, _ := makeProfile([]int64{sharedUp, otherUp}, []int64{sharedCred, otherCred})

	runtime := NewRuntime(store)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	_, plan1Before, err := runtime.pin(key1)
	if err != nil || plan1Before.targets[0].managed == nil {
		t.Fatalf("pin before: err=%v", err)
	}
	managedA := plan1Before.targets[0].managed

	// Corrupt otherUp in SQLite so profile 2 fails preparation when proxyID is edited.
	directDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer directDB.Close()
	if _, err := directDB.ExecContext(ctx, "UPDATE relay_upstream_connections SET base_url = 'invalid' WHERE upstream_id = ?", otherUp); err != nil {
		t.Fatal(err)
	}

	_, marks, _, err := store.GetOutboundProxyForEdit(ctx, proxyID)
	if err != nil {
		t.Fatal(err)
	}
	state, err := runtime.Change(ctx, func() error {
		return store.UpdateOutboundProxy(ctx, proxyID, database.OutboundProxyEdit{
			URL: &database.FieldEdit[string]{Baseline: marks.URL, Value: proxyB.URL()},
		})
	}, func() []PublicationTarget { return []PublicationTarget{{Kind: "proxy", ID: proxyID}} })
	if err != nil || state != Failed {
		t.Fatalf("expected Failed batch application when sibling profile fails, got state=%s err=%v", state, err)
	}

	runtime.mu.Lock()
	p1Failed, p2Failed := runtime.failed[p1ID], runtime.failed[p2ID]
	stillActive := runtime.proxyTransports[managedA.sig] == managedA
	runtime.mu.Unlock()
	if !p1Failed || !p2Failed || !stillActive {
		t.Fatalf("expected both profiles held back and old transport active: p1Failed=%v p2Failed=%v stillActive=%v", p1Failed, p2Failed, stillActive)
	}

	// Requests on profile 1 still route via held-back Proxy A!
	proxyA.hits.Store(0)
	proxyB.hits.Store(0)
	resp := callMessages(runtime, key1)
	if resp.Code != http.StatusOK || proxyA.hits.Load() != 1 || proxyB.hits.Load() != 0 {
		t.Fatalf("held-back request: status=%d proxyA=%d proxyB=%d", resp.Code, proxyA.hits.Load(), proxyB.hits.Load())
	}
}

func TestCatalogFetchAndPreviewUseBoundProxyAndRedactPassword(t *testing.T) {
	ctx := t.Context()
	store, _ := openGatewayTestStore(t, "proxy-catalog-redact.db")

	var trapHits atomic.Int32
	trap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		trapHits.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(trap.Close)
	t.Setenv("HTTP_PROXY", trap.URL)
	t.Setenv("HTTPS_PROXY", trap.URL)
	t.Setenv("NO_PROXY", "")

	var upstreamHits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		upstreamHits.Add(1)
		_, _ = io.WriteString(w, `{"data":[{"id":"gpt-via-proxy"}]}`)
	}))
	t.Cleanup(upstream.Close)

	const secretPassword = "pr0xy-s3cr3t-p@ss/99"
	proxy := newTestHTTPProxy(t, false, true, "cat-user", secretPassword)

	proxyID, err := store.CreateOutboundProxy(ctx, database.OutboundProxyInput{
		URL:      proxy.URL(),
		Username: strPtr("cat-user"),
		Password: strPtr(secretPassword),
	})
	if err != nil {
		t.Fatal(err)
	}
	pidStr := strconv.FormatInt(proxyID, 10)

	created, err := store.CreateUpstreamAccessGroup(ctx, database.UpstreamConfig{
		ProxyID:        &pidStr,
		DefaultBaseURL: &upstream.URL,
		Connections: map[database.NativeInterface]database.UpstreamConnection{
			database.NativeOpenAI: {
				Endpoints: map[database.NativeEndpoint]string{{Version: "v1", Operation: database.OperationChatCompletions}: "/v1/chat/completions"},
			},
		},
	}, []database.NewUpstreamCredential{{
		Material: "cred-secret-val",
		Authentication: map[database.NativeInterface]database.UpstreamAuth{
			database.NativeOpenAI: {Mode: database.UpstreamAuthBearer},
		},
		ModelAccess: map[database.NativeInterface]database.ModelAccess{
			database.NativeOpenAI: {
				Mode:          database.ModelAccessDiscovery,
				CatalogFilter: &database.CatalogFilter{Mode: "all"},
			},
		},
	}})
	if err != nil {
		t.Fatal(err)
	}

	runtime := NewRuntime(store)
	logger, logBuf := newJSONTestLogger(slog.LevelDebug)
	runtime.SetLogger(logger)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}

	// 1. Direct preview (ProxyID == nil) ignores HTTP_PROXY trap.
	directModels, err := runtime.PreviewUpstreamModels(ctx, database.UpstreamCatalogPreview{
		Native:         database.NativeOpenAI,
		BaseURL:        upstream.URL,
		Authentication: database.UpstreamAuth{Mode: database.UpstreamAuthBearer},
		Material:       "cred-secret-val",
	})
	if err != nil || !slices.Equal(directModels, []string{"gpt-via-proxy"}) || trapHits.Load() != 0 {
		t.Fatalf("direct preview models=%v err=%v trapHits=%d", directModels, err, trapHits.Load())
	}

	// 2. Proxied preview routes through saved authenticated proxy.
	proxy.hits.Store(0)
	proxiedModels, err := runtime.PreviewUpstreamModels(ctx, database.UpstreamCatalogPreview{
		Native:         database.NativeOpenAI,
		BaseURL:        upstream.URL,
		ProxyID:        &pidStr,
		Authentication: database.UpstreamAuth{Mode: database.UpstreamAuthBearer},
		Material:       "cred-secret-val",
	})
	if err != nil || !slices.Equal(proxiedModels, []string{"gpt-via-proxy"}) || proxy.hits.Load() != 1 || trapHits.Load() != 0 {
		t.Fatalf("proxied preview models=%v err=%v proxyHits=%d trapHits=%d", proxiedModels, err, proxy.hits.Load(), trapHits.Load())
	}

	// 3. Saved FetchUpstreamCatalog routes through bound proxy.
	proxy.hits.Store(0)
	fetchedModels, state, err := runtime.FetchUpstreamCatalog(ctx, created.CredentialIDs[0], database.NativeOpenAI, true)
	if err != nil || state != Applied || !slices.Equal(fetchedModels, []string{"gpt-via-proxy"}) || proxy.hits.Load() != 1 || trapHits.Load() != 0 {
		t.Fatalf("FetchUpstreamCatalog models=%v state=%s err=%v proxyHits=%d trapHits=%d", fetchedModels, state, err, proxy.hits.Load(), trapHits.Load())
	}

	// 4. Secret redaction in logs, catalog failures, and policy diagnostics.
	encodedSecret := strings.TrimPrefix(url.UserPassword("x", secretPassword).String(), "x:")
	badProxyID, err := store.CreateOutboundProxy(ctx, database.OutboundProxyInput{
		URL:      proxy.URL(),
		Username: strPtr("cat-user"),
		Password: strPtr("wrong-" + secretPassword),
	})
	if err != nil {
		t.Fatal(err)
	}
	badPID := strconv.FormatInt(badProxyID, 10)
	_, previewErr := runtime.PreviewUpstreamModels(ctx, database.UpstreamCatalogPreview{
		Native:         database.NativeOpenAI,
		BaseURL:        upstream.URL,
		ProxyID:        &badPID,
		Authentication: database.UpstreamAuth{Mode: database.UpstreamAuthBearer},
		Material:       "cred-secret-val",
	})
	var catFail *catalog.UpstreamFailure
	if !errors.As(previewErr, &catFail) || catFail.Kind != catalog.UpstreamUnreachable {
		t.Fatalf("expected UpstreamUnreachable on proxy 407 preview, got %v", previewErr)
	}
	if strings.Contains(catFail.Detail, secretPassword) || strings.Contains(catFail.Detail, encodedSecret) {
		t.Fatalf("catalog failure Detail leaked proxy password: %q", catFail.Detail)
	}

	// Also verify sanitizeTargetError and diagnosticPolicy scrub proxy password.
	sel := target{
		credential: database.ExecutionCredential{Material: "cred-secret-val"},
		proxy:      &database.ExecutionOutboundProxy{URL: proxy.URL(), Username: strPtr("cat-user"), Password: strPtr(secretPassword)},
	}
	leakingErr := fmt.Errorf("dial proxy http://cat-user:%s@127.0.0.1:8080 failed raw=%s enc=%s", secretPassword, secretPassword, encodedSecret)
	sanitized := sanitizeTargetError(leakingErr, targetSecrets("client-secret", sel)...)
	if strings.Contains(sanitized, secretPassword) || strings.Contains(sanitized, encodedSecret) {
		t.Fatalf("sanitizeTargetError leaked proxy password: %q", sanitized)
	}

	// Trigger a real data-plane failure with a bad proxy and check structured logs.
	_, badKey := setupMinimalProxyTarget(t, store, upstream.URL, &badPID, database.UpstreamRuntime{}, nil)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	failResp := callMessages(runtime, badKey)
	if failResp.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 on bad proxy data-plane call, got %d %s", failResp.Code, failResp.Body)
	}
	if strings.Contains(logBuf.String(), secretPassword) || strings.Contains(logBuf.String(), encodedSecret) || strings.Contains(failResp.Body.String(), secretPassword) {
		t.Fatalf("proxy password leaked into logs or response!\nlogs=%s\nresp=%s", logBuf.String(), failResp.Body.String())
	}
}
