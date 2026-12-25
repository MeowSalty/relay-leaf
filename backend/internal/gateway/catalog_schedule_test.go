package gateway

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"relay-leaf/backend/internal/database"
)

func TestAutomaticCatalogStartsOnStartupAndEnable(t *testing.T) {
	ctx := t.Context()
	store, _ := openGatewayTestStore(t, "catalog.db")
	var calls atomic.Int32
	requests := make(chan int32, 4)
	unblock := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Header.Get("OpenAI-Project") != "project-a" || req.URL.Query().Get("api-version") != "v2" {
			t.Error("automatic fetch omitted saved model list parameters")
		}
		ordinal := calls.Add(1)
		requests <- ordinal
		if ordinal == 2 {
			select {
			case <-unblock:
			case <-req.Context().Done():
				return
			}
		}
		_, _ = fmt.Fprintf(w, `{"data":[{"id":"model-%d"}]}`, ordinal)
	}))
	t.Cleanup(upstream.Close)

	const native = database.NativeOpenAI
	access := database.ModelAccess{
		AutoUpdate: true, CatalogFilter: &database.CatalogFilter{Mode: "all"},
		CatalogHeaders: []database.CatalogParameter{{Name: "OpenAI-Project", Value: "project-a"}, {Name: "X-Team", Value: "team-1"}},
		CatalogQuery:   []database.CatalogParameter{{Name: "api-version", Value: "v2"}},
	}
	created, err := store.CreateUpstreamAccessGroup(ctx, database.UpstreamConfig{
		DefaultBaseURL: &upstream.URL, Connections: map[database.NativeInterface]database.UpstreamConnection{native: {
			DefaultAuthentication: &database.UpstreamAuth{Mode: database.UpstreamAuthBearer},
		}},
	}, []database.NewUpstreamCredential{{
		Material: "fixture-token", Authentication: map[database.NativeInterface]database.UpstreamAuth{native: {Mode: database.UpstreamAuthInherit}},
		ModelAccess: map[database.NativeInterface]database.ModelAccess{native: access},
	}})
	if err != nil {
		t.Fatal(err)
	}
	id := created.CredentialIDs[0]
	runtime := NewRuntime(store)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if status := runtime.CredentialCatalogStatus(id, native); status.Activity != "queued" || status.State != "unknown" {
		t.Fatalf("initial catalog status = %+v", status)
	}
	worker, cancel := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() { defer close(stopped); runtime.syncCatalogs(worker) }()
	t.Cleanup(func() { cancel(); <-stopped })

	awaitRequest := func(want int32) {
		t.Helper()
		select {
		case actual := <-requests:
			if actual != want {
				t.Fatalf("catalog request %d, want %d", actual, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("catalog request %d did not start", want)
		}
	}
	awaitSnapshot := func(model string) {
		t.Helper()
		deadline := time.After(5 * time.Second)
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			snapshot, err := store.ReadUpstreamCatalogModels(ctx, id, native)
			if err != nil {
				t.Fatal(err)
			}
			status := runtime.CredentialCatalogStatus(id, native)
			if slices.Equal(snapshot.Models, []string{model}) && status.Activity == "" {
				return
			}
			select {
			case <-deadline:
				t.Fatalf("snapshot was not updated to %s", model)
			case <-ticker.C:
			}
		}
	}
	awaitRequest(1)
	awaitSnapshot("model-1")

	setAuto := func(enabled bool, batch []catalogSource) {
		t.Helper()
		var refresh sync.WaitGroup
		_, err := runtime.Change(ctx, func() error {
			if batch != nil {
				refresh.Go(func() { runtime.refreshUpstreamCatalogs(ctx, batch) })
			}
			_, marks, err := store.GetUpstreamCredentialForEdit(ctx, id)
			if err != nil {
				return err
			}
			access.AutoUpdate = enabled
			return store.UpdateUpstreamCredential(ctx, id, database.UpstreamCredentialEdit{
				ModelAccess: &database.FieldEdit[map[database.NativeInterface]database.ModelAccess]{Baseline: marks.ModelAccess, Value: map[database.NativeInterface]database.ModelAccess{native: access}},
			})
		}, func() []PublicationTarget { return []PublicationTarget{{Kind: "credential", ID: id}} })
		refresh.Wait()
		if err != nil {
			t.Fatal(err)
		}
	}
	setAuto(false, nil)
	setAuto(true, nil)
	awaitRequest(2)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	retrying := runtime.CredentialCatalogStatus(id, native)
	if retrying.Activity != "refreshing" || retrying.State != "current" || retrying.LastSuccessAt == nil {
		t.Fatalf("lost the prior result during automatic refresh: %+v", retrying)
	}
	close(unblock)
	awaitSnapshot("model-2")
	cancel()
	<-stopped

	// Start an earlier periodic batch during the save that re-enables updates.
	// Draining the wake must produce one fresh result without another tick.
	batch := runtime.takeCatalogSources(true)
	setAuto(false, nil)
	setAuto(true, batch)
	runtime.refreshUpstreamCatalogs(ctx, runtime.takeCatalogSources(false))
	if got := calls.Load(); got != 3 {
		t.Fatalf("re-enable should fetch once before the next tick, got %d total requests", got)
	}

	// An independent upstream edit can make a previously valid header conflict.
	_, marks, err := store.GetUpstreamForEdit(ctx, created.UpstreamID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = runtime.Change(ctx, func() error {
		return store.UpdateUpstream(ctx, created.UpstreamID, database.UpstreamEdit{
			Connections: map[database.NativeInterface]database.UpstreamConnectionEdit{native: {
				DefaultAuthentication: &database.FieldEdit[*database.UpstreamAuth]{
					Baseline: marks.Connections[native].DefaultAuthentication,
					Value:    &database.UpstreamAuth{Mode: database.UpstreamAuthHeader, HeaderName: "x-team"},
				},
			}},
		})
	}, func() []PublicationTarget { return []PublicationTarget{{Kind: "upstream", ID: created.UpstreamID}} })
	if err != nil {
		t.Fatal(err)
	}
	runtime.takeCatalogSources(true)
	_, _, err = runtime.fetchUpstreamCatalog(ctx, id, native, true, true)
	var input *database.CatalogInputError
	if !errors.As(err, &input) || input.Reason != "invalid_catalog_header" || calls.Load() != 3 {
		t.Fatalf("expected local authentication conflict, got %v, calls=%d", err, calls.Load())
	}
	if status := runtime.CredentialCatalogStatus(id, native); status.State != "refresh_failed" || status.LastSuccessAt != nil || status.Activity != "" {
		t.Fatalf("status after authentication conflict = %+v", status)
	}
	awaitSnapshot("model-3")
}

func TestAdoptedPreviewSatisfiesFirstAutomaticRefresh(t *testing.T) {
	ctx := t.Context()
	store, _ := openGatewayTestStore(t, "catalog-adoption.db")
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, _ = fmt.Fprintf(w, `{"data":[{"id":"model-%d"}]}`, calls.Add(1))
	}))
	t.Cleanup(upstream.Close)
	const native = database.NativeOpenAI
	auth := database.UpstreamAuth{Mode: database.UpstreamAuthBearer}
	access := database.ModelAccess{CatalogFilter: &database.CatalogFilter{Mode: "all"}}
	group, err := store.CreateUpstreamAccessGroup(ctx, database.UpstreamConfig{
		DefaultBaseURL: &upstream.URL, Connections: map[database.NativeInterface]database.UpstreamConnection{native: {}},
	}, []database.NewUpstreamCredential{{
		Material: "fixture-token", Authentication: map[database.NativeInterface]database.UpstreamAuth{native: auth},
		ModelAccess: map[database.NativeInterface]database.ModelAccess{native: access},
	}})
	if err != nil {
		t.Fatal(err)
	}
	id := group.CredentialIDs[0]
	runtime := NewRuntime(store)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	adopt := func() {
		t.Helper()
		_, token, err := runtime.PreviewUpstreamCatalog(ctx, database.UpstreamCatalogPreview{
			CredentialID: strconv.FormatInt(id, 10), Native: native, BaseURL: upstream.URL, Authentication: auth,
		})
		if err != nil {
			t.Fatal(err)
		}
		_, marks, err := store.GetUpstreamCredentialForEdit(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		access.AutoUpdate = true
		state, err := runtime.Change(ctx, func() error {
			return store.UpdateUpstreamCredential(ctx, id, database.UpstreamCredentialEdit{
				ModelAccess: &database.FieldEdit[map[database.NativeInterface]database.ModelAccess]{
					Baseline: marks.ModelAccess, Value: map[database.NativeInterface]database.ModelAccess{native: access},
				},
				CatalogPreviews: map[database.NativeInterface]string{native: token},
			})
		}, func() []PublicationTarget {
			return []PublicationTarget{{Kind: "credential", ID: id, AdoptedCatalogs: []database.NativeInterface{native}}}
		})
		if err != nil || state != Applied {
			t.Fatalf("adopt preview: state=%s err=%v", state, err)
		}
	}
	check := func(want int32) {
		t.Helper()
		status := runtime.CredentialCatalogStatus(id, native)
		if status.State != "current" || status.Activity != "" || status.LastSuccessAt == nil {
			t.Fatalf("refresh status after adoption: %+v", status)
		}
		if calls.Load() != want {
			t.Fatalf("unexpected catalog activity, requests=%d, want %d", calls.Load(), want)
		}
		snapshot, err := store.ReadUpstreamCatalogModels(ctx, id, native)
		if err != nil || !slices.Equal(snapshot.Models, []string{fmt.Sprintf("model-%d", want)}) {
			t.Fatalf("saved models: %v, err=%v", snapshot.Models, err)
		}
	}
	adopt()
	runtime.refreshUpstreamCatalogs(ctx, runtime.takeCatalogSources(false))
	check(1)

	// Neither a late failure nor an older batch should supersede a new preview.
	previous, err := store.UpstreamCatalogSource(ctx, id, native)
	if err != nil {
		t.Fatal(err)
	}
	queued := runtime.takeCatalogSources(true)
	if status := runtime.CredentialCatalogStatus(id, native); status.Activity != "queued" {
		t.Fatalf("periodic refresh not queued: %+v", status)
	}
	adopt()
	runtime.noteCatalogRefresh(previous, false)
	runtime.refreshUpstreamCatalogs(ctx, queued)
	check(2)

	runtime.refreshUpstreamCatalogs(ctx, runtime.takeCatalogSources(true))
	check(3)
	restarted := NewRuntime(store)
	if err := restarted.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if status := restarted.CredentialCatalogStatus(id, native); status.Activity != "queued" {
		t.Fatalf("missing startup refresh after adoption: %+v", status)
	}
}
