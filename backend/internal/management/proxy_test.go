package management

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
)

func TestManagementOutboundProxiesLifecycleAndBindings(t *testing.T) {
	testManagementDatabases(t, testManagementOutboundProxiesLifecycleAndBindings)
}

func testManagementOutboundProxiesLifecycleAndBindings(t *testing.T, config database.Config) {
	ctx := t.Context()
	store, err := database.Open(ctx, config, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Initialize(ctx, "fixture", []byte("fixture-password")); err != nil {
		t.Fatal(err)
	}
	runtime := gateway.NewRuntime(store)
	admin := New(store, runtime)
	cookie := managementTestSession(t, admin)

	call := func(method, path, body string, wantStatus int) *httptest.ResponseRecorder {
		t.Helper()
		res := adminCall(admin, method, path, body, cookie)
		if res.Code != wantStatus {
			t.Fatalf("%s %s: status=%d want=%d body=%s", method, path, res.Code, wantStatus, res.Body)
		}
		return res
	}

	// 1. Empty initial list
	emptyList := call(http.MethodGet, "/proxies", "", http.StatusOK)
	if !strings.Contains(emptyList.Body.String(), `"items":[]`) {
		t.Fatalf("expected empty items list, got %s", emptyList.Body)
	}

	// 2. Validation failures with exact field names
	invalidCases := []struct {
		name      string
		body      string
		wantField string
	}{
		{name: "bad scheme", body: `{"url":"ftp://proxy.test:21"}`, wantField: "url"},
		{name: "embedded userinfo", body: `{"url":"http://user:pass@proxy.test:8080"}`, wantField: "url"},
		{name: "path disallowed", body: `{"url":"http://proxy.test:8080/path"}`, wantField: "url"},
		{name: "bad port", body: `{"url":"http://proxy.test:70000"}`, wantField: "url"},
		{name: "http username colon", body: `{"url":"http://proxy.test:8080","username":"bad:user"}`, wantField: "username"},
		{name: "socks5 password without username", body: `{"url":"socks5://proxy.test:1080","password":"secret"}`, wantField: "username"},
		{name: "empty password string", body: `{"url":"http://proxy.test:8080","username":"u","password":""}`, wantField: "password"},
	}
	for _, tc := range invalidCases {
		t.Run("invalid_"+tc.name, func(t *testing.T) {
			res := call(http.MethodPost, "/proxies", tc.body, http.StatusBadRequest)
			var errDoc struct {
				Error struct {
					Code  string `json:"code"`
					Field string `json:"field"`
				} `json:"error"`
			}
			if err := json.Unmarshal(res.Body.Bytes(), &errDoc); err != nil || errDoc.Error.Code != "invalid_input" || errDoc.Error.Field != tc.wantField {
				t.Fatalf("unexpected error response: %s (want field %q)", res.Body, tc.wantField)
			}
		})
	}

	// 3. Create proxy with secret password, verify non-echo on list/detail and explicit /secret reveal
	const initialPass = "proxy-secret-v1"
	const rotatedPass = "proxy-secret-v2"
	createRes := call(http.MethodPost, "/proxies", fmt.Sprintf(`{"display_name":"Egress A","url":"http://proxy-a.test:8080","username":"alice","password":%q}`, initialPass), http.StatusCreated)
	if strings.Contains(createRes.Body.String(), initialPass) {
		t.Fatalf("create response echoed password: %s", createRes.Body)
	}
	var created struct {
		ID     string          `json:"id"`
		Result operationResult `json:"result"`
	}
	if err := json.Unmarshal(createRes.Body.Bytes(), &created); err != nil || created.ID == "" || created.Result.Application != gateway.Applied {
		t.Fatalf("unexpected create payload: %s", createRes.Body)
	}

	listRes := call(http.MethodGet, "/proxies", "", http.StatusOK)
	if strings.Contains(listRes.Body.String(), initialPass) || !strings.Contains(listRes.Body.String(), `"password_set":true`) || !strings.Contains(listRes.Body.String(), `"upstream_count":0`) {
		t.Fatalf("unexpected proxy list: %s", listRes.Body)
	}

	detailRes := call(http.MethodGet, "/proxies/"+created.ID, "", http.StatusOK)
	if strings.Contains(detailRes.Body.String(), initialPass) {
		t.Fatalf("proxy detail echoed password: %s", detailRes.Body)
	}
	var detail struct {
		Item       database.OutboundProxy            `json:"item"`
		Marks      database.OutboundProxyEditMarks   `json:"marks"`
		References []database.OutboundProxyReference `json:"references"`
	}
	if err := json.Unmarshal(detailRes.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if !detail.Item.PasswordSet || detail.Item.URL != "http://proxy-a.test:8080" || len(detail.References) != 0 ||
		detail.Marks.DisplayName == "" || detail.Marks.URL == "" || detail.Marks.Username == "" || detail.Marks.Password == "" {
		t.Fatalf("unexpected proxy detail: %+v", detail)
	}

	secretRes := call(http.MethodGet, "/proxies/"+created.ID+"/secret", "", http.StatusOK)
	if secretRes.Header().Get("Cache-Control") != "no-store" || !strings.Contains(secretRes.Body.String(), fmt.Sprintf(`"password":%q`, initialPass)) {
		t.Fatalf("unexpected secret response: headers=%v body=%s", secretRes.Header(), secretRes.Body)
	}

	// 4. Rotate password with CAS baseline, reject stale baseline with 409 edit_baseline, then clear password with null
	call(http.MethodPatch, "/proxies/"+created.ID, fmt.Sprintf(`{"password":{"baseline":%q,"value":%q}}`, detail.Marks.Password, rotatedPass), http.StatusOK)
	staleRes := call(http.MethodPatch, "/proxies/"+created.ID, fmt.Sprintf(`{"password":{"baseline":%q,"value":"other"}}`, detail.Marks.Password), http.StatusConflict)
	if !strings.Contains(staleRes.Body.String(), `"code":"edit_baseline"`) {
		t.Fatalf("expected edit_baseline conflict, got %s", staleRes.Body)
	}
	rotatedSecret := call(http.MethodGet, "/proxies/"+created.ID+"/secret", "", http.StatusOK)
	if !strings.Contains(rotatedSecret.Body.String(), fmt.Sprintf(`"password":%q`, rotatedPass)) {
		t.Fatalf("expected rotated password, got %s", rotatedSecret.Body)
	}

	detailRes2 := call(http.MethodGet, "/proxies/"+created.ID, "", http.StatusOK)
	var detail2 struct {
		Marks database.OutboundProxyEditMarks `json:"marks"`
	}
	_ = json.Unmarshal(detailRes2.Body.Bytes(), &detail2)
	call(http.MethodPatch, "/proxies/"+created.ID, fmt.Sprintf(`{"password":{"baseline":%q,"value":null}}`, detail2.Marks.Password), http.StatusOK)

	clearedDetail := call(http.MethodGet, "/proxies/"+created.ID, "", http.StatusOK)
	if !strings.Contains(clearedDetail.Body.String(), `"password_set":false`) {
		t.Fatalf("expected password_set=false after clear, got %s", clearedDetail.Body)
	}
	clearedSecret := call(http.MethodGet, "/proxies/"+created.ID+"/secret", "", http.StatusOK)
	if !strings.Contains(clearedSecret.Body.String(), `"password":""`) {
		t.Fatalf("expected empty password secret after clear, got %s", clearedSecret.Body)
	}

	// 5. Missing/invalid proxy ID endpoints
	call(http.MethodGet, "/proxies/99999", "", http.StatusNotFound)
	call(http.MethodGet, "/proxies/99999/secret", "", http.StatusNotFound)
	call(http.MethodDelete, "/proxies/99999", "", http.StatusNotFound)
	call(http.MethodGet, "/proxies/abc", "", http.StatusBadRequest)

	// 6. Upstream binding validation across /upstreams, /upstream-access, /minimal-access
	createProxy2 := call(http.MethodPost, "/proxies", `{"display_name":"Egress B","url":"socks5://proxy-b.test:1080"}`, http.StatusCreated)
	var p2 struct{ ID string `json:"id"` }
	_ = json.Unmarshal(createProxy2.Body.Bytes(), &p2)

	badUp := call(http.MethodPost, "/upstreams", `{"display_name":"Bad","proxy_id":"99999"}`, http.StatusBadRequest)
	if !strings.Contains(badUp.Body.String(), `"field":"proxy_id"`) {
		t.Fatalf("expected field proxy_id, got %s", badUp.Body)
	}
	badUpFmt := call(http.MethodPost, "/upstreams", `{"display_name":"BadFmt","proxy_id":"not-num"}`, http.StatusBadRequest)
	if !strings.Contains(badUpFmt.Body.String(), `"field":"proxy_id"`) {
		t.Fatalf("expected field proxy_id, got %s", badUpFmt.Body)
	}
	badAccess := call(http.MethodPost, "/upstream-access", `{"upstream":{"display_name":"BadAccess","proxy_id":"99999"},"credentials":[]}`, http.StatusBadRequest)
	if !strings.Contains(badAccess.Body.String(), `"field":"upstream.proxy_id"`) {
		t.Fatalf("expected field upstream.proxy_id, got %s", badAccess.Body)
	}
	badMin := call(http.MethodPost, "/minimal-access", `{
		"upstream":{"display_name":"BadMin","proxy_id":"99999","connections":{"anthropic":{"base_url":"https://api.test","endpoints":{"v1/messages":"/messages"}}}},
		"credential":{"material":"m1","authentication":{"anthropic":{"mode":"bearer"}}}
	}`, http.StatusBadRequest)
	if !strings.Contains(badMin.Body.String(), `"field":"upstream.proxy_id"`) {
		t.Fatalf("expected field upstream.proxy_id, got %s", badMin.Body)
	}

	// Bind three upstreams via /upstreams, /upstream-access, and /minimal-access to P1
	up1Res := call(http.MethodPost, "/upstreams", fmt.Sprintf(`{"display_name":"Up-DirectAPI","proxy_id":%q}`, created.ID), http.StatusCreated)
	var up1 struct{ ID string `json:"id"` }
	_ = json.Unmarshal(up1Res.Body.Bytes(), &up1)

	up2Res := call(http.MethodPost, "/upstream-access", fmt.Sprintf(`{"upstream":{"display_name":"Up-Access","proxy_id":%q},"credentials":[]}`, created.ID), http.StatusCreated)
	var up2 struct {
		UpstreamID string `json:"upstream_id"`
	}
	_ = json.Unmarshal(up2Res.Body.Bytes(), &up2)

	up3Res := call(http.MethodPost, "/minimal-access", fmt.Sprintf(`{
		"upstream":{"display_name":"Up-Min","proxy_id":%q,"connections":{"anthropic":{"base_url":"https://api.test","endpoints":{"v1/messages":"/messages"}}}},
		"credential":{"material":"m1","authentication":{"anthropic":{"mode":"bearer"}}}
	}`, created.ID), http.StatusCreated)
	var up3 struct {
		UpstreamID string `json:"upstream_id"`
	}
	_ = json.Unmarshal(up3Res.Body.Bytes(), &up3)

	// Disable up2 to ensure disabled upstreams still show in references and block deletion!
	up2Get := call(http.MethodGet, "/upstreams/"+up2.UpstreamID, "", http.StatusOK)
	var up2Detail struct {
		Marks database.UpstreamEditMarks `json:"marks"`
	}
	_ = json.Unmarshal(up2Get.Body.Bytes(), &up2Detail)
	call(http.MethodPost, "/upstreams/"+up2.UpstreamID+"/state", fmt.Sprintf(`{"enabled":false,"baseline":%q}`, up2Detail.Marks.Enabled), http.StatusOK)

	// 7. GET /proxies/{P1} lists all 3 references; DELETE /proxies/{P1} returns 409 conflict with details.upstream_ids
	p1RefsRes := call(http.MethodGet, "/proxies/"+created.ID, "", http.StatusOK)
	var p1Detail struct {
		References []database.OutboundProxyReference `json:"references"`
	}
	_ = json.Unmarshal(p1RefsRes.Body.Bytes(), &p1Detail)
	if len(p1Detail.References) != 3 {
		t.Fatalf("expected 3 references including disabled upstream, got %+v", p1Detail.References)
	}
	var foundDisabled bool
	for _, r := range p1Detail.References {
		if fmt.Sprintf("%d", r.UpstreamID) == up2.UpstreamID && !r.Enabled {
			foundDisabled = true
		}
	}
	if !foundDisabled {
		t.Fatalf("expected disabled upstream %s in references: %+v", up2.UpstreamID, p1Detail.References)
	}

	delInUse := call(http.MethodDelete, "/proxies/"+created.ID, "", http.StatusConflict)
	var conflictDoc struct {
		Error struct {
			Code    string `json:"code"`
			Details struct {
				UpstreamIDs []string `json:"upstream_ids"`
			} `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(delInUse.Body.Bytes(), &conflictDoc); err != nil || conflictDoc.Error.Code != "conflict" {
		t.Fatalf("unexpected delete conflict response: %s", delInUse.Body)
	}
	wantIDs := []string{up1.ID, up2.UpstreamID, up3.UpstreamID}
	slices.Sort(wantIDs)
	gotIDs := slices.Clone(conflictDoc.Error.Details.UpstreamIDs)
	slices.Sort(gotIDs)
	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("conflict upstream_ids=%v want %v", gotIDs, wantIDs)
	}

	// 8. Rebind up1 to P2, unbind up2 & up3 to direct (null), then DELETE P1 succeeds!
	patchUpstreamProxy := func(uid string, nextProxy *string, wantStatus int) {
		t.Helper()
		res := call(http.MethodGet, "/upstreams/"+uid, "", http.StatusOK)
		var u struct {
			Marks database.UpstreamEditMarks `json:"marks"`
		}
		_ = json.Unmarshal(res.Body.Bytes(), &u)
		valJSON := "null"
		if nextProxy != nil {
			valJSON = fmt.Sprintf("%q", *nextProxy)
		}
		call(http.MethodPatch, "/upstreams/"+uid, fmt.Sprintf(`{"proxy_id":{"baseline":%q,"value":%s}}`, u.Marks.ProxyID, valJSON), wantStatus)
	}

	patchUpstreamProxy(up1.ID, &p2.ID, http.StatusOK)
	up1After := call(http.MethodGet, "/upstreams/"+up1.ID, "", http.StatusOK)
	if !strings.Contains(up1After.Body.String(), fmt.Sprintf(`"proxy_id":%q`, p2.ID)) {
		t.Fatalf("expected up1 rebound to p2, got %s", up1After.Body)
	}
	// Invalid proxy on PATCH returns 400 with field proxy_id
	badID := "88888"
	patchUpstreamProxy(up2.UpstreamID, &badID, http.StatusBadRequest)

	// Unbind up2 and up3 to direct
	patchUpstreamProxy(up2.UpstreamID, nil, http.StatusOK)
	patchUpstreamProxy(up3.UpstreamID, nil, http.StatusOK)

	// Now DELETE P1 succeeds
	call(http.MethodDelete, "/proxies/"+created.ID, "", http.StatusOK)
	call(http.MethodGet, "/proxies/"+created.ID, "", http.StatusNotFound)
}

func TestManagementUpstreamModelsPreviewWithProxy(t *testing.T) {
	store := newManagementTestStore(t)
	runtime := gateway.NewRuntime(store)
	admin := New(store, runtime)
	cookie := managementTestSession(t, admin)

	var trapHits atomic.Int32
	trap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		trapHits.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(trap.Close)
	t.Setenv("HTTP_PROXY", trap.URL)
	t.Setenv("HTTPS_PROXY", trap.URL)
	t.Setenv("NO_PROXY", "")

	const proxyUser = "preview-user"
	const proxyPass = "preview-top-secret-password"
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(proxyUser+":"+proxyPass))

	var proxyHits atomic.Int32
	proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		proxyHits.Add(1)
		if req.Header.Get("Proxy-Authorization") != wantAuth {
			w.Header().Set("Proxy-Authenticate", `Basic realm="preview"`)
			w.WriteHeader(http.StatusProxyAuthRequired)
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
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.Proxy = nil
		defer tr.CloseIdleConnections()
		resp, err := tr.RoundTrip(outReq)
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
		_, _ = io.Copy(w, resp.Body)
	}))
	t.Cleanup(proxyServer.Close)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, _ = io.WriteString(w, `{"data":[{"id":"preview-via-proxy"}]}`)
	}))
	t.Cleanup(upstream.Close)

	createGood := adminCall(admin, http.MethodPost, "/proxies",
		fmt.Sprintf(`{"display_name":"GoodPreview","url":%q,"username":%q,"password":%q}`, proxyServer.URL, proxyUser, proxyPass), cookie)
	if createGood.Code != http.StatusCreated {
		t.Fatalf("create proxy: %d %s", createGood.Code, createGood.Body)
	}
	var goodProxy struct{ ID string `json:"id"` }
	_ = json.Unmarshal(createGood.Body.Bytes(), &goodProxy)

	createBad := adminCall(admin, http.MethodPost, "/proxies",
		fmt.Sprintf(`{"display_name":"BadPreview","url":%q,"username":%q,"password":"wrong-pass"}`, proxyServer.URL, proxyUser), cookie)
	if createBad.Code != http.StatusCreated {
		t.Fatalf("create bad proxy: %d %s", createBad.Code, createBad.Body)
	}
	var badProxy struct{ ID string `json:"id"` }
	_ = json.Unmarshal(createBad.Body.Bytes(), &badProxy)

	// 1. Preview via saved authenticated proxy
	proxyHits.Store(0)
	res := adminCall(admin, http.MethodPost, "/upstream-models/preview",
		fmt.Sprintf(`{"native_interface":"openai","base_url":%q,"proxy_id":%q,"authentication":{"mode":"bearer"},"material":"tok"}`, upstream.URL, goodProxy.ID), cookie)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"models":["preview-via-proxy"]`) || proxyHits.Load() != 1 || trapHits.Load() != 0 {
		t.Fatalf("proxied preview failed: %d %s proxyHits=%d trapHits=%d", res.Code, res.Body, proxyHits.Load(), trapHits.Load())
	}
	if strings.Contains(res.Body.String(), proxyPass) {
		t.Fatalf("preview response echoed proxy password: %s", res.Body)
	}

	// 2. Preview with proxy_id: null goes direct and ignores HTTP_PROXY trap
	proxyHits.Store(0)
	directRes := adminCall(admin, http.MethodPost, "/upstream-models/preview",
		fmt.Sprintf(`{"native_interface":"openai","base_url":%q,"proxy_id":null,"authentication":{"mode":"bearer"},"material":"tok"}`, upstream.URL), cookie)
	if directRes.Code != http.StatusOK || !strings.Contains(directRes.Body.String(), `"models":["preview-via-proxy"]`) || proxyHits.Load() != 0 || trapHits.Load() != 0 {
		t.Fatalf("direct preview failed: %d %s proxyHits=%d trapHits=%d", directRes.Code, directRes.Body, proxyHits.Load(), trapHits.Load())
	}

	// 3. Invalid proxy_id format -> 400 invalid_input with field proxy_id & reason invalid_proxy_id
	badFmt := adminCall(admin, http.MethodPost, "/upstream-models/preview",
		fmt.Sprintf(`{"native_interface":"openai","base_url":%q,"proxy_id":"bad-id","authentication":{"mode":"bearer"},"material":"tok"}`, upstream.URL), cookie)
	if badFmt.Code != http.StatusBadRequest || !strings.Contains(badFmt.Body.String(), `"field":"proxy_id"`) || !strings.Contains(badFmt.Body.String(), `"reason":"invalid_proxy_id"`) {
		t.Fatalf("expected invalid_proxy_id error, got %d %s", badFmt.Code, badFmt.Body)
	}

	// 4. Non-existent proxy_id -> 400 invalid_input with field proxy_id & reason proxy_not_found
	missing := adminCall(admin, http.MethodPost, "/upstream-models/preview",
		fmt.Sprintf(`{"native_interface":"openai","base_url":%q,"proxy_id":"99999","authentication":{"mode":"bearer"},"material":"tok"}`, upstream.URL), cookie)
	if missing.Code != http.StatusBadRequest || !strings.Contains(missing.Body.String(), `"field":"proxy_id"`) || !strings.Contains(missing.Body.String(), `"reason":"proxy_not_found"`) {
		t.Fatalf("expected proxy_not_found error, got %d %s", missing.Code, missing.Body)
	}

	// 5. Proxy auth rejection (407) -> 502 catalog_fetch_failed with kind upstream_unreachable (never upstream_http_status 407)
	authFail := adminCall(admin, http.MethodPost, "/upstream-models/preview",
		fmt.Sprintf(`{"native_interface":"openai","base_url":%q,"proxy_id":%q,"authentication":{"mode":"bearer"},"material":"tok"}`, upstream.URL, badProxy.ID), cookie)
	if authFail.Code != http.StatusBadGateway || !strings.Contains(authFail.Body.String(), `"code":"catalog_fetch_failed"`) || !strings.Contains(authFail.Body.String(), `"kind":"upstream_unreachable"`) {
		t.Fatalf("expected 502 upstream_unreachable on proxy 407, got %d %s", authFail.Code, authFail.Body)
	}
	if strings.Contains(authFail.Body.String(), "wrong-pass") {
		t.Fatalf("preview error leaked proxy password: %s", authFail.Body)
	}
}
