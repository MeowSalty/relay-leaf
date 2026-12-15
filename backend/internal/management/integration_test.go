package management

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"github.com/jackc/pgx/v5"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"relay-leaf/backend/internal/catalog"
	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestAdminToNativeForwarding(t *testing.T) {
	testManagementDatabases(t, testAdminToNativeForwarding)
}

func testManagementDatabases(t *testing.T, run func(*testing.T, database.Config)) {
	t.Helper()
	t.Run("sqlite", func(t *testing.T) {
		run(t, database.Config{SQLitePath: filepath.Join(t.TempDir(), "relay.db")})
	})
	t.Run("postgres", func(t *testing.T) {
		dsn := os.Getenv("RELAY_LEAF_TEST_POSTGRES_DSN")
		if dsn == "" {
			t.Skip("RELAY_LEAF_TEST_POSTGRES_DSN is unset")
		}
		uri, err := url.Parse(dsn)
		if err != nil {
			t.Fatal("invalid PostgreSQL test URL")
		}
		conn, err := pgx.Connect(t.Context(), dsn)
		if err != nil {
			t.Fatal("connect to PostgreSQL integration fixture host")
		}
		t.Cleanup(func() { _ = conn.Close(context.Background()) })
		name := "relay_leaf_test_" + strings.ToLower(rand.Text())
		identifier := pgx.Identifier{name}.Sanitize()
		if _, err := conn.Exec(t.Context(), "CREATE DATABASE "+identifier+" TEMPLATE template0"); err != nil {
			t.Fatal("create isolated integration fixture database")
		}
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if _, err := conn.Exec(ctx, "DROP DATABASE "+identifier); err != nil {
				t.Errorf("drop integration fixture database %s: %v", name, err)
			}
		})
		uri.Path, uri.RawPath = "/"+name, ""
		run(t, database.Config{Engine: "postgres", PostgresURL: uri.String()})
	})
}

func testAdminToNativeForwarding(t *testing.T, databaseConfig database.Config) {
	t.Helper()
	ctx := t.Context()
	store, err := database.Open(ctx, databaseConfig, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Initialize(ctx, "keeper", []byte("old-fixture-password")); err != nil {
		t.Fatal(err)
	}
	runtime := gateway.NewRuntime(store)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	worker, stopWorker := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() { defer close(stopped); runtime.Observe(worker) }()
	t.Cleanup(func() { stopWorker(); <-stopped })
	admin := New(store, runtime)
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		if req.URL.Path != "/vendor/messages" || req.Header.Get("Authorization") != "Bearer upstream-secret" || req.Header.Get("X-Api-Key") != "" {
			t.Error("upstream address or authentication differs")
		}
		body, _ := io.ReadAll(req.Body)
		if strings.Contains(string(body), "stream") {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
			return
		}
		if string(body) != `{ "model" : "wire", "input": 9 }` {
			t.Error("raw entity changed")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"model":"wire","usage":{"output_tokens":2}}`)
	}))
	t.Cleanup(upstream.Close)

	login := adminCall(admin, http.MethodPost, "/session", `{"username":"keeper","password":"old-fixture-password"}`, nil)
	if login.Code != http.StatusOK {
		t.Fatalf("login returned %d: %s", login.Code, login.Body)
	}
	cookie := login.Result().Cookies()[0]
	created := adminCall(admin, http.MethodPost, "/minimal-access", `{
"upstream":{"connections":{"anthropic":{"base_url":"`+upstream.URL+`/vendor","endpoints":{"v1/messages":"/messages"}}}},
"credential":{"authentication":{"anthropic":{"mode":"bearer"}},"material":"upstream-secret","model_access":{"anthropic":{"mode":"discovery","models":["wire"]}}},
"allow_native_passthrough":true}`, cookie)
	if created.Code != http.StatusCreated {
		t.Fatalf("minimal access returned %d: %s", created.Code, created.Body)
	}
	var config struct {
		UpstreamID   string `json:"upstream_id"`
		KeyID        string `json:"gateway_key_id"`
		CredentialID string `json:"credential_id"`
		Material     string `json:"material"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &config); err != nil || config.Material == "" {
		t.Fatalf("missing generated material: %v", err)
	}
	snapshot, err := catalog.ParseModelsDev([]byte(`{"models":{"lab/base":{"id":"lab/base","name":"Base"}},"providers":{"provider":{"id":"provider","models":{"wire":{"id":"wire","canonical_model_id":"lab/base"},"Wire":{"id":"Wire","canonical_model_id":"lab/base"}}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	snapshot.FetchedAt = time.Now().UTC()
	if err := store.SaveCatalog(ctx, snapshot); err != nil {
		t.Fatal(err)
	}
	candidates := adminCall(admin, http.MethodGet, "/catalog?base_id=lab%2Fbase", "", cookie)
	var candidateBody struct {
		Found      bool                        `json:"base_found"`
		Candidates []database.CatalogCandidate `json:"candidates"`
	}
	if err := json.Unmarshal(candidates.Body.Bytes(), &candidateBody); err != nil || candidates.Code != 200 || !candidateBody.Found || len(candidateBody.Candidates) != 2 {
		t.Fatalf("candidate query: %d %s", candidates.Code, candidates.Body)
	}
	for _, candidate := range candidateBody.Candidates {
		if (candidate.WireID == "wire" && len(candidate.Matches) != 1) || (candidate.WireID == "Wire" && len(candidate.Matches) != 0) {
			t.Fatalf("exact candidate scope: %+v", candidate)
		}
	}
	missingBase := adminCall(admin, http.MethodGet, "/catalog?base_id=missing", "", cookie)
	if err := json.Unmarshal(missingBase.Body.Bytes(), &candidateBody); err != nil || candidateBody.Found {
		t.Fatal("missing base was not distinguished")
	}
	for _, path := range []string{"/gateway-keys/" + config.KeyID, "/credentials/" + config.CredentialID, "/upstreams/" + config.UpstreamID} {
		missingBaseline := adminCall(admin, http.MethodPost, path+"/state", `{"enabled":false}`, cookie)
		if missingBaseline.Code != http.StatusBadRequest {
			t.Fatalf("missing baseline %s: %d", path, missingBaseline.Code)
		}
	}

	ordinary := adminCall(admin, http.MethodGet, "/credentials/"+config.CredentialID, "", cookie)
	if ordinary.Code != http.StatusOK || strings.Contains(ordinary.Body.String(), "upstream-secret") {
		t.Fatal("ordinary read leaked or failed")
	}
	secret := adminCall(admin, http.MethodGet, "/credentials/"+config.CredentialID+"/secret", "", cookie)
	if secret.Code != http.StatusOK || !strings.Contains(secret.Body.String(), "upstream-secret") {
		t.Fatal("explicit secret read failed")
	}

	for _, test := range []struct {
		path, body string
		duplicate  bool
		status     int
	}{
		{"/v1/messages", `{ "model" : "wire", "input": 9 }`, false, 200},
		{"/v1/messages", `{"model":"wire","stream":true}`, false, 200},
		{"/v1/messages", `{"model":"wire","model":"wire"}`, false, 400},
		{"/v1/messages", `{"model":"wire"}`, true, 401},
		{"/v1/messages/batches", `{"model":"wire"}`, false, 404},
	} {
		request := httptest.NewRequest(http.MethodPost, test.path, strings.NewReader(test.body))
		request.Header.Set("X-Api-Key", config.Material)
		if test.duplicate {
			request.Header.Set("Authorization", "Bearer "+config.Material)
		}
		result := httptest.NewRecorder()
		runtime.ServeHTTP(result, request)
		if result.Code != test.status {
			t.Fatalf("%s status %d expected %d: %s", test.path, result.Code, test.status, result.Body)
		}
	}
	if calls.Load() != 2 {
		t.Fatalf("upstream calls = %d", calls.Load())
	}
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	probe := time.NewTicker(20 * time.Millisecond)
	defer probe.Stop()
findObservation:
	for {
		rows := adminCall(admin, http.MethodGet, "/observations", "", cookie)
		if rows.Code == http.StatusOK && strings.Contains(rows.Body.String(), `output_tokens`) {
			break findObservation
		}
		select {
		case <-deadline.C:
			t.Fatalf("asynchronous observation was not queryable: %d %s", rows.Code, rows.Body)
		case <-probe.C:
		}
	}
	keyRead := adminCall(admin, http.MethodGet, "/gateway-keys/"+config.KeyID, "", cookie)
	var keyBaseline struct {
		Marks struct {
			Enabled string `json:"enabled"`
		} `json:"marks"`
	}
	if err := json.Unmarshal(keyRead.Body.Bytes(), &keyBaseline); err != nil {
		t.Fatal(err)
	}
	stop := adminCall(admin, http.MethodPost, "/gateway-keys/"+config.KeyID+"/state", `{"enabled":false,"baseline":"`+keyBaseline.Marks.Enabled+`"}`, cookie)
	stale := adminCall(admin, http.MethodPost, "/gateway-keys/"+config.KeyID+"/state", `{"enabled":true,"baseline":"`+keyBaseline.Marks.Enabled+`"}`, cookie)
	if stale.Code != http.StatusConflict {
		t.Fatalf("stale state baseline returned %d: %s", stale.Code, stale.Body)
	}
	if stop.Code != http.StatusOK {
		t.Fatalf("disable returned %d: %s", stop.Code, stop.Body)
	}
	request := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"wire"}`))
	request.Header.Set("Authorization", "Bearer "+config.Material)
	result := httptest.NewRecorder()
	runtime.ServeHTTP(result, request)
	if result.Code != http.StatusUnauthorized || calls.Load() != 2 {
		t.Fatal("disabled key continued forwarding")
	}

	if err := store.RecoverAdmin(context.Background(), "keeper", []byte("new-fixture-password"), false); err != nil {
		t.Fatal(err)
	}
	invalid := adminCall(admin, http.MethodGet, "/session", "", cookie)
	if invalid.Code != http.StatusUnauthorized {
		t.Fatal("recover did not invalidate the old browser session")
	}
	newLogin := adminCall(admin, http.MethodPost, "/session", `{"username":"keeper","password":"new-fixture-password"}`, nil)
	if newLogin.Code != http.StatusOK {
		t.Fatalf("new login returned %d", newLogin.Code)
	}
}

func adminCall(handler http.Handler, method, path, body string, session *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "http://127.0.0.1"+Prefix+path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if session != nil {
		req.AddCookie(session)
	}
	result := httptest.NewRecorder()
	handler.ServeHTTP(result, req)
	return result
}
