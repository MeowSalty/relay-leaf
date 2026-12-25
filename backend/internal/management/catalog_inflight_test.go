package management

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
)

func TestUpstreamCatalogInFlight(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "relay.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Initialize(ctx, "fixture", []byte("fixture-password")); err != nil {
		t.Fatal(err)
	}
	runtime := gateway.NewRuntime(store)
	admin := New(store, runtime)
	login := adminCall(admin, http.MethodPost, "/session", `{"username":"fixture","password":"fixture-password"}`, nil)
	if login.Code != http.StatusOK {
		t.Fatalf("login: %d %s", login.Code, login.Body)
	}
	cookie := login.Result().Cookies()[0]

	pending := make(chan chan struct{}, 2)
	releaseAll := make(chan struct{})
	var releaseOnce sync.Once
	unblockAll := func() { releaseOnce.Do(func() { close(releaseAll) }) }
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		release := make(chan struct{})
		pending <- release
		select {
		case <-release:
			_, _ = io.WriteString(w, `{"data":[{"id":"late"}]}`)
		case <-releaseAll:
		case <-req.Context().Done():
		}
	}))
	t.Cleanup(upstream.Close)
	t.Cleanup(unblockAll)
	auth := database.UpstreamAuth{Mode: database.UpstreamAuthBearer}
	ids, err := store.CreateUpstreamAccessGroup(ctx, database.UpstreamConfig{
		DefaultBaseURL: &upstream.URL,
		Connections:    map[database.NativeInterface]database.UpstreamConnection{database.NativeOpenAI: {}},
	}, []database.NewUpstreamCredential{{
		Material:       "fixture-token",
		Authentication: map[database.NativeInterface]database.UpstreamAuth{database.NativeOpenAI: auth},
		ModelAccess: map[database.NativeInterface]database.ModelAccess{
			database.NativeOpenAI: {CatalogFilter: &database.CatalogFilter{Mode: "all"}},
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	credentialID := ids.CredentialIDs[0]
	source, err := store.UpstreamCatalogSource(ctx, credentialID, database.NativeOpenAI)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveUpstreamCatalog(ctx, source, []string{"prior"}); err != nil {
		t.Fatal(err)
	}
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	awaitOutbound := func() chan struct{} {
		t.Helper()
		select {
		case release := <-pending:
			return release
		case <-time.After(5 * time.Second):
			t.Fatal("model list did not start")
			return nil
		}
	}
	awaitResponse := func(result <-chan *httptest.ResponseRecorder) *httptest.ResponseRecorder {
		t.Helper()
		select {
		case response := <-result:
			return response
		case <-time.After(5 * time.Second):
			t.Fatal("model list response did not complete")
			return nil
		}
	}

	path := "/credentials/" + strconv.FormatInt(credentialID, 10)
	checkActivity := func(refreshing bool) {
		t.Helper()
		for _, endpoint := range []string{"/catalog-status", "/catalog-models"} {
			reply := adminCall(admin, http.MethodGet, path+endpoint+"?native_interface=openai", "", cookie)
			if reply.Code != http.StatusOK || strings.Contains(reply.Body.String(), `"activity":"refreshing"`) != refreshing ||
				(!refreshing && strings.Contains(reply.Body.String(), `"activity"`)) {
				t.Fatalf("%s: refreshing=%v, got %d %s", endpoint, refreshing, reply.Code, reply.Body)
			}
		}
	}
	refreshed := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		refreshed <- adminCall(admin, http.MethodPost, path+"/refresh-models", `{"native_interface":"openai","adopt_catalog":true}`, cookie)
	}()
	releaseRefresh := awaitOutbound()
	checkActivity(true)
	_, marks, err := store.GetUpstreamForEdit(ctx, ids.UpstreamID)
	if err != nil {
		t.Fatal(err)
	}
	newBase := upstream.URL + "/reconfigured"
	if err := store.UpdateUpstream(ctx, ids.UpstreamID, database.UpstreamEdit{
		DefaultBaseURL: &database.FieldEdit[*string]{Baseline: marks.DefaultBaseURL, Value: &newBase},
	}); err != nil {
		t.Fatal(err)
	}
	close(releaseRefresh)
	if result := awaitResponse(refreshed); result.Code != http.StatusConflict || strings.Contains(result.Body.String(), `"late"`) {
		t.Fatalf("incompatible result was accepted: %d %s", result.Code, result.Body)
	}
	checkActivity(false)
	// Changing only the headers or only the query invalidates a read-only
	// listing too, even when the endpoint, credentials and saved snapshot match.
	for _, mutate := range []func(*database.ModelAccess){
		func(access *database.ModelAccess) {
			access.CatalogHeaders = []database.CatalogParameter{{Name: "OpenAI-Project", Value: "workspace-b"}}
		},
		func(access *database.ModelAccess) {
			access.CatalogQuery = []database.CatalogParameter{{Name: "channel", Value: "new"}}
		},
	} {
		go func() {
			refreshed <- adminCall(admin, http.MethodPost, path+"/refresh-models", `{"native_interface":"openai"}`, cookie)
		}()
		release := awaitOutbound()
		checkActivity(false)
		current, marks, err := store.GetUpstreamCredentialForEdit(ctx, credentialID)
		if err != nil {
			t.Fatal(err)
		}
		access := current.ModelAccess[database.NativeOpenAI]
		mutate(&access)
		current.ModelAccess[database.NativeOpenAI] = access
		if err := store.UpdateUpstreamCredential(ctx, credentialID, database.UpstreamCredentialEdit{
			ModelAccess: &database.FieldEdit[map[database.NativeInterface]database.ModelAccess]{Baseline: marks.ModelAccess, Value: current.ModelAccess},
		}); err != nil {
			t.Fatal(err)
		}
		close(release)
		if result := awaitResponse(refreshed); result.Code != http.StatusConflict || strings.Contains(result.Body.String(), `"late"`) {
			t.Fatalf("listing with outdated parameters was delivered: %d %s", result.Code, result.Body)
		}
	}
	catalog := adminCall(admin, http.MethodGet, path+"/catalog-models?native_interface=openai", "", cookie)
	if catalog.Code != http.StatusOK || !strings.Contains(catalog.Body.String(), `"models":["prior"]`) {
		t.Fatalf("prior snapshot was lost: %d %s", catalog.Code, catalog.Body)
	}

	previewed := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		input := `{"native_interface":"openai","base_url":"` + upstream.URL + `","authentication":{"mode":"bearer"},"material":"fixture-token"}`
		previewed <- adminCall(admin, http.MethodPost, "/upstream-models/preview", input, cookie)
	}()
	releasePreview := awaitOutbound()
	if err := store.RecoverAdmin(ctx, "fixture", []byte("replacement-password"), false); err != nil {
		t.Fatal(err)
	}
	close(releasePreview)
	if result := awaitResponse(previewed); result.Code != http.StatusUnauthorized || strings.Contains(result.Body.String(), `"late"`) {
		t.Fatalf("revoked preview was delivered: %d %s", result.Code, result.Body)
	}
	result := adminCall(admin, http.MethodPost, "/upstream-models/preview",
		`{"native_interface":"openai","base_url":"`+upstream.URL+`","authentication":{"mode":"bearer"},"material":"fixture-token"}`, cookie)
	if result.Code != http.StatusUnauthorized || len(pending) != 0 {
		t.Fatalf("revoked preview started outbound work: %d %s", result.Code, result.Body)
	}
}
