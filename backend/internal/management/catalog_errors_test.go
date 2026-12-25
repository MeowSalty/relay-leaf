package management

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
)

func newManagementTestStore(t *testing.T) *database.Store {
	t.Helper()
	store, err := database.Open(t.Context(), database.Config{SQLitePath: filepath.Join(t.TempDir(), "relay.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Initialize(t.Context(), "fixture", []byte("fixture-password")); err != nil {
		t.Fatal(err)
	}
	return store
}

func managementTestSession(t *testing.T, admin http.Handler) *http.Cookie {
	t.Helper()
	login := adminCall(admin, http.MethodPost, "/session", `{"username":"fixture","password":"fixture-password"}`, nil)
	if login.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", login.Code, login.Body)
	}
	return login.Result().Cookies()[0]
}

func TestUpstreamCatalogProblems(t *testing.T) {
	store := newManagementTestStore(t)
	admin := New(store, gateway.NewRuntime(store))
	cookie := managementTestSession(t, admin)
	ctx := t.Context()
	const native = database.NativeOpenAI
	const material = "fixture-catalog-material"
	const privateBody = "upstream-private-response"
	const previewPath = "/upstream-models/preview"
	const readBody = `{"native_interface":"openai"}`
	const adoptBody = `{"native_interface":"openai","adopt_catalog":true}`

	type details struct {
		Kind           string `json:"kind"`
		Reason         string `json:"reason"`
		UpstreamStatus int    `json:"upstream_status"`
	}
	check := func(t *testing.T, result *httptest.ResponseRecorder, status int, code, field string, want details) {
		t.Helper()
		assertProblemContentType(t, result)
		var body struct {
			Type    string  `json:"type"`
			Title   string  `json:"title"`
			Status  int     `json:"status"`
			Detail  string  `json:"detail"`
			Code    string  `json:"code"`
			Field   string  `json:"field"`
			Details details `json:"details"`
		}
		err := json.Unmarshal(result.Body.Bytes(), &body)
		if err != nil || result.Code != status || body.Type != "about:blank" || body.Title == "" || body.Status != status ||
			body.Code != code || body.Field != field || body.Details != want ||
			body.Detail == "" || body.Detail == "current result cannot be verified" {
			t.Fatalf("unexpected response: %d %s; want %d %s %s %+v", result.Code, result.Body, status, code, field, want)
		}
		if strings.Contains(result.Body.String(), material) || strings.Contains(result.Body.String(), privateBody) {
			t.Fatal("management failure exposed upstream data")
		}
	}

	var upstreamStatus atomic.Int32
	var calls atomic.Int32
	waitStarted := make(chan struct{}, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		switch req.URL.Path {
		case "/timeout":
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"data":[`)
			w.(http.Flusher).Flush()
			waitStarted <- struct{}{}
			<-req.Context().Done()
		case "/too-large":
			_, _ = io.WriteString(w, strings.Repeat("x", (1<<20)+1))
		default:
			code := int(upstreamStatus.Load())
			w.WriteHeader(code)
			if code == http.StatusOK {
				_, _ = io.WriteString(w, `{"data":[{"id":"partial"}],"has_more":true}`)
			} else {
				_, _ = io.WriteString(w, privateBody)
			}
		}
	}))
	t.Cleanup(upstream.Close)
	previewBody := func(base, path string) string {
		return fmt.Sprintf(`{"native_interface":"openai","base_url":%q,"catalog_path":%q,"authentication":{"mode":"bearer"},"material":%q}`, base, path, material)
	}
	createSaved := func(t *testing.T, base string, connected, authenticated, filtered bool) database.UpstreamAccessGroup {
		t.Helper()
		config := database.UpstreamConfig{DefaultBaseURL: &base}
		credential := database.NewUpstreamCredential{Material: material}
		if connected {
			config.Connections = map[database.NativeInterface]database.UpstreamConnection{native: {}}
		}
		if authenticated {
			credential.Authentication = map[database.NativeInterface]database.UpstreamAuth{native: {Mode: database.UpstreamAuthBearer}}
		}
		if filtered {
			credential.ModelAccess = map[database.NativeInterface]database.ModelAccess{
				native: {CatalogFilter: &database.CatalogFilter{Mode: "all"}},
			}
		}
		ids, err := store.CreateUpstreamAccessGroup(ctx, config, []database.NewUpstreamCredential{credential})
		if err != nil {
			t.Fatal(err)
		}
		return ids
	}
	credentialPath := func(id int64) string { return "/credentials/" + strconv.FormatInt(id, 10) }
	refresh := func(id int64, body string) *httptest.ResponseRecorder {
		return adminCall(admin, http.MethodPost, credentialPath(id)+"/refresh-models", body, cookie)
	}
	preview := func(base, path string) *httptest.ResponseRecorder {
		return adminCall(admin, http.MethodPost, previewPath, previewBody(base, path), cookie)
	}

	id := createSaved(t, upstream.URL, true, true, true).CredentialIDs[0]
	source, err := store.UpstreamCatalogSource(ctx, id, native)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveUpstreamCatalog(ctx, source, []string{"prior"}); err != nil {
		t.Fatal(err)
	}
	for _, code := range []int{401, 403, 404, 200} {
		t.Run("upstream_"+strconv.Itoa(code), func(t *testing.T) {
			upstreamStatus.Store(int32(code))
			want := details{Kind: "upstream_http_status", UpstreamStatus: code}
			if code == http.StatusOK {
				want = details{Kind: "invalid_response"}
			}
			check(t, preview(upstream.URL, ""), 502, "catalog_fetch_failed", "", want)
			check(t, refresh(id, readBody), 502, "catalog_fetch_failed", "", want)
			check(t, refresh(id, adoptBody), 502, "catalog_fetch_failed", "", want)
			current := adminCall(admin, http.MethodGet, credentialPath(id)+"/catalog-models?native_interface=openai", "", cookie)
			if current.Code != 200 || !strings.Contains(current.Body.String(), `"models":["prior"]`) {
				t.Fatalf("last complete snapshot lost: %d %s", current.Code, current.Body)
			}
		})
	}

	t.Run("connection_refused", func(t *testing.T) {
		listener, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		base := "http://" + listener.Addr().String()
		if err := listener.Close(); err != nil {
			t.Fatal(err)
		}
		want := details{Kind: "upstream_unreachable"}
		check(t, preview(base, ""), 502, "catalog_fetch_failed", "", want)
		check(t, refresh(createSaved(t, base, true, true, true).CredentialIDs[0], adoptBody), 502, "catalog_fetch_failed", "", want)
	})
	t.Run("response_limit", func(t *testing.T) {
		check(t, preview(upstream.URL, "/too-large"), 502, "catalog_fetch_failed", "", details{Kind: "response_too_large"})
	})
	t.Run("saved_source_requirements", func(t *testing.T) {
		before := calls.Load()
		missingConnection := createSaved(t, upstream.URL, false, true, true)
		missingAuthentication := createSaved(t, upstream.URL, true, false, true)
		missingFilter := createSaved(t, upstream.URL, true, true, false)
		disabledUpstream := createSaved(t, upstream.URL, true, true, true)
		disabledCredential := createSaved(t, upstream.URL, true, true, true)
		_, upstreamMarks, err := store.GetUpstreamForEdit(ctx, disabledUpstream.UpstreamID)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SetRestriction(ctx, database.Restriction{Kind: database.RestrictUpstream, ID: disabledUpstream.UpstreamID, Baseline: upstreamMarks.Enabled}, false, nil); err != nil {
			t.Fatal(err)
		}
		_, credentialMarks, err := store.GetUpstreamCredentialForEdit(ctx, disabledCredential.CredentialIDs[0])
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SetRestriction(ctx, database.Restriction{Kind: database.RestrictCredential, ID: disabledCredential.CredentialIDs[0], Baseline: credentialMarks.Enabled}, false, nil); err != nil {
			t.Fatal(err)
		}
		for _, test := range []struct {
			id            int64
			field, reason string
		}{
			{missingConnection.CredentialIDs[0], "connections.openai", "missing_connection"},
			{missingAuthentication.CredentialIDs[0], "authentication.openai", "missing_authentication"},
			{missingFilter.CredentialIDs[0], "model_access.openai.catalog_filter", "missing_catalog_filter"},
			{disabledUpstream.CredentialIDs[0], "upstream.enabled", "upstream_disabled"},
			{disabledCredential.CredentialIDs[0], "enabled", "credential_disabled"},
		} {
			check(t, refresh(test.id, adoptBody), 400, "invalid_input", test.field, details{Reason: test.reason})
		}
		if calls.Load() != before {
			t.Fatal("an invalid saved configuration reached the upstream")
		}
	})
	t.Run("invalid_draft", func(t *testing.T) {
		before := calls.Load()
		check(t, preview(upstream.URL, "/%0Amodels"), 400, "invalid_input", "catalog_path", details{Reason: "invalid_catalog_path"})
		check(t, preview(upstream.URL+"/%0D", ""), 400, "invalid_input", "base_url", details{Reason: "invalid_base_url"})
		for _, tc := range []struct{ params, field, reason string }{
			{`"catalog_headers":[{"name":"Host","value":"example.test"}]`, "catalog_headers.0.name", "invalid_catalog_header"},
			{`"catalog_headers":[{"name":"x-tenant","value":"one\r\ntwo"}]`, "catalog_headers.0.value", "invalid_catalog_header"},
			{`"catalog_headers":[{"name":"X-Auth","value":"other"}]`, "catalog_headers.0.name", "invalid_catalog_header"},
			{`"catalog_query":[{"name":"PageToken","value":"first"}]`, "catalog_query.0.name", "invalid_catalog_query"},
			{`"catalog_query":[{"name":"key","value":"other"}]`, "catalog_query.0.name", "invalid_catalog_query"},
		} {
			body := fmt.Sprintf(`{"native_interface":"openai","base_url":%q,"authentication":{"mode":"header","header_name":"x-auth"},"material":%q,%s}`,
				upstream.URL, material, tc.params)
			check(t, adminCall(admin, http.MethodPost, previewPath, body, cookie), 400, "invalid_input", tc.field, details{Reason: tc.reason})
		}
		if calls.Load() != before {
			t.Fatal("an invalid draft reached the upstream")
		}
	})
	t.Run("body_read_timeout", func(t *testing.T) {
		requestCtx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		req := httptest.NewRequestWithContext(requestCtx, http.MethodPost, "http://127.0.0.1"+Prefix+previewPath, strings.NewReader(previewBody(upstream.URL, "/timeout")))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(cookie)
		result := httptest.NewRecorder()
		admin.ServeHTTP(result, req)
		select {
		case <-waitStarted:
		default:
			t.Fatal("preview did not reach the upstream before its deadline")
		}
		check(t, result, 504, "catalog_fetch_failed", "", details{Kind: "timeout"})
	})
}

func TestManagementPublicationStatus(t *testing.T) {
	store := newManagementTestStore(t)
	admin := New(store, gateway.NewRuntime(store))
	cookie := managementTestSession(t, admin)
	check := func(cookie *http.Cookie, want string) {
		t.Helper()
		result := adminCall(admin, http.MethodGet, "/status", "", cookie)
		var body map[string]string
		if err := json.Unmarshal(result.Body.Bytes(), &body); err != nil ||
			result.Code != http.StatusOK || body["initialization"] != "initialized" || body["publication"] != want {
			t.Fatalf("unexpected status: %d %s; want publication %q", result.Code, result.Body, want)
		}
	}
	check(nil, "")
	check(cookie, "not_configured")
	// Saving directly to the store leaves this runtime without a publication record.
	if _, err := store.CreateRequestProfile(t.Context(), database.NewRequestProfile{TargetSelection: &database.NewTargetSelection{}}); err != nil {
		t.Fatal(err)
	}
	check(cookie, "unavailable")
}
