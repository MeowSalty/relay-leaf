package gateway

import (
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"relay-leaf/backend/internal/database"
)

type proxyAuthError struct {
	status int
}

func (e *proxyAuthError) Error() string {
	return "proxy authentication required"
}

func proxySignature(proxy *database.ExecutionOutboundProxy) [sha256.Size]byte {
	if proxy == nil {
		return [sha256.Size]byte{}
	}
	var username, password string
	hasUser := proxy.Username != nil
	if hasUser {
		username = *proxy.Username
	}
	hasPass := proxy.Password != nil
	if hasPass {
		password = *proxy.Password
	}
	encoded, _ := json.Marshal([]any{"proxy", proxy.URL, hasUser, username, hasPass, password})
	return sha256.Sum256(encoded)
}

func proxyPasswordSecrets(proxy *database.ExecutionOutboundProxy) []string {
	if proxy == nil || proxy.Password == nil || *proxy.Password == "" {
		return nil
	}
	raw := *proxy.Password
	encoded := strings.TrimPrefix(url.UserPassword("x", raw).String(), "x:")
	if encoded != "" && encoded != raw {
		return []string{raw, encoded}
	}
	return []string{raw}
}

func targetSecrets(clientMaterial string, selected target) []string {
	secrets := make([]string, 0, 4)
	if clientMaterial != "" {
		secrets = append(secrets, clientMaterial)
	}
	if selected.credential.Material != "" {
		secrets = append(secrets, selected.credential.Material)
	}
	secrets = append(secrets, proxyPasswordSecrets(selected.proxy)...)
	return secrets
}

func newDirectTransport() *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DisableCompression = true
	transport.MaxIdleConnsPerHost = 32
	transport.Proxy = nil
	return transport
}

func (r *Runtime) newProxyTransport(proxy database.ExecutionOutboundProxy) (*http.Transport, error) {
	parsed, err := url.Parse(proxy.URL)
	if err != nil {
		return nil, err
	}
	if proxy.Password != nil {
		username := ""
		if proxy.Username != nil {
			username = *proxy.Username
		}
		parsed.User = url.UserPassword(username, *proxy.Password)
	} else if proxy.Username != nil {
		parsed.User = url.User(*proxy.Username)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DisableCompression = true
	transport.MaxIdleConnsPerHost = 32
	transport.Proxy = http.ProxyURL(parsed)
	if r != nil && r.transport != nil && r.transport.TLSClientConfig != nil {
		transport.TLSClientConfig = r.transport.TLSClientConfig.Clone()
	}
	return transport, nil
}

type managedTransport struct {
	sig       [sha256.Size]byte
	transport *http.Transport

	mu      sync.Mutex
	refs    int
	retired bool
}

func (m *managedTransport) acquire() {
	m.mu.Lock()
	m.refs++
	m.mu.Unlock()
}

func (m *managedTransport) release() {
	m.mu.Lock()
	m.refs--
	closeIdle := m.refs == 0 && m.retired
	m.mu.Unlock()
	if closeIdle {
		m.transport.CloseIdleConnections()
	}
}

// retire marks the transport as removed from the active pool. It returns true
// when no active references remain and the caller should close idle connections
// outside locks.
func (m *managedTransport) retire() bool {
	m.mu.Lock()
	m.retired = true
	closeIdle := m.refs == 0
	m.mu.Unlock()
	return closeIdle
}

func (m *managedTransport) roundTrip(req *http.Request) (*http.Response, error) {
	resp, err := m.transport.RoundTrip(req)
	if err == nil && resp != nil && resp.StatusCode == http.StatusProxyAuthRequired {
		_ = resp.Body.Close()
		return nil, &proxyAuthError{status: resp.StatusCode}
	}
	return resp, err
}

func (m *managedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return m.roundTrip(req)
}

// syncProxyTransportsLocked reconciles the active proxy transport pool against
// all active plans (including held-back plans) and currentTargets. Must be
// called with r.mu held. Returns retired transports whose idle connections can
// be closed immediately after releasing r.mu.
func (r *Runtime) syncProxyTransportsLocked(profiles, oldProfiles map[int64]*plan, currentTargets map[int64]target) []*http.Transport {
	if r.proxyTransports == nil {
		r.proxyTransports = make(map[[sha256.Size]byte]*managedTransport)
	}
	active := make(map[[sha256.Size]byte]struct{})
	ensure := func(proxy *database.ExecutionOutboundProxy) *managedTransport {
		if proxy == nil {
			return nil
		}
		sig := proxySignature(proxy)
		active[sig] = struct{}{}
		if existing := r.proxyTransports[sig]; existing != nil {
			return existing
		}
		transport, err := r.newProxyTransport(*proxy)
		if err != nil {
			return nil
		}
		entry := &managedTransport{sig: sig, transport: transport}
		r.proxyTransports[sig] = entry
		return entry
	}
	for id, current := range currentTargets {
		if current.proxy != nil {
			current.managed = ensure(current.proxy)
			currentTargets[id] = current
		}
	}
	for id, profile := range profiles {
		if profile == nil {
			continue
		}
		if profile == oldProfiles[id] {
			// Kept plans are shared with concurrent readers and must not be mutated.
			for _, selected := range profile.targets {
				if selected.managed != nil {
					active[selected.managed.sig] = struct{}{}
				} else if selected.proxy != nil {
					active[proxySignature(selected.proxy)] = struct{}{}
				}
			}
			continue
		}
		for i := range profile.targets {
			if profile.targets[i].proxy != nil {
				profile.targets[i].managed = ensure(profile.targets[i].proxy)
			}
		}
	}
	var toClose []*http.Transport
	for sig, entry := range r.proxyTransports {
		if _, ok := active[sig]; !ok {
			delete(r.proxyTransports, sig)
			if entry.retire() {
				toClose = append(toClose, entry.transport)
			}
		}
	}
	return toClose
}

func (r *Runtime) acquireCatalogClient(proxy *database.ExecutionOutboundProxy) (*http.Client, func(), error) {
	if proxy == nil {
		transport := r.transport
		if transport == nil {
			transport = newDirectTransport()
			return &http.Client{Transport: transport}, transport.CloseIdleConnections, nil
		}
		return &http.Client{Transport: transport}, func() {}, nil
	}
	sig := proxySignature(proxy)
	r.mu.Lock()
	managed := r.proxyTransports[sig]
	if managed != nil {
		managed.acquire()
	}
	r.mu.Unlock()
	if managed != nil {
		return &http.Client{Transport: managed}, managed.release, nil
	}
	transport, err := r.newProxyTransport(*proxy)
	if err != nil {
		return nil, nil, err
	}
	transient := &managedTransport{sig: sig, transport: transport}
	return &http.Client{Transport: transient}, transport.CloseIdleConnections, nil
}
