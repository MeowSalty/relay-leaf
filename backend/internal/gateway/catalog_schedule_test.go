package gateway

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"relay-leaf/backend/internal/database"
)

func TestAutomaticCatalogStartsOnStartupAndEnable(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "catalog.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Initialize(ctx, "fixture", []byte("fixture-password")); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	requests := make(chan int32, 4)
	unblock := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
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

	const native = database.NativeResponses
	access := database.ModelAccess{Mode: database.ModelAccessDiscovery, AutoUpdate: true, CatalogFilter: &database.CatalogFilter{Mode: "all"}}
	created, err := store.CreateUpstreamAccessGroup(ctx, database.UpstreamConfig{
		DefaultBaseURL: &upstream.URL, Connections: map[database.NativeInterface]database.UpstreamConnection{native: {}},
	}, []database.NewUpstreamCredential{{
		Material: "fixture-token", Authentication: map[database.NativeInterface]database.UpstreamAuth{native: {Mode: database.UpstreamAuthBearer}},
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
			if slices.Equal(snapshot.Models, []string{model}) {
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

	setAuto := func(enabled bool) {
		t.Helper()
		_, marks, err := store.GetUpstreamCredentialForEdit(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		access.AutoUpdate = enabled
		_, err = runtime.Change(ctx, func() error {
			return store.UpdateUpstreamCredential(ctx, id, database.UpstreamCredentialEdit{
				ModelAccess: &database.FieldEdit[map[database.NativeInterface]database.ModelAccess]{Baseline: marks.ModelAccess, Value: map[database.NativeInterface]database.ModelAccess{native: access}},
			})
		}, func() []PublicationTarget { return []PublicationTarget{{Kind: "credential", ID: id}} })
		if err != nil {
			t.Fatal(err)
		}
	}
	setAuto(false)
	setAuto(true)
	awaitRequest(2)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	runtime.mu.Lock()
	pending := len(runtime.catalogPending)
	runtime.mu.Unlock()
	if pending != 0 {
		t.Fatal("refresh with an unchanged active declaration queued another fetch")
	}
	close(unblock)
	awaitSnapshot("model-2")
}

func TestStageCatalogFile(t *testing.T) {
	dir := t.TempDir()
	want := bytes.Repeat([]byte(`{"models":{"a":{"id":"a"}}}`), 1024)
	got, err := stageCatalogFile(dir, want)
	if err != nil {
		t.Fatalf("stageCatalogFile failed: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("staged content mismatch: got %d bytes, want %d bytes", len(got), len(want))
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected temp file to be removed, found %d leftover entries", len(entries))
	}

	missingDir := filepath.Join(dir, "does-not-exist")
	_, err = stageCatalogFile(missingDir, want)
	if err == nil || !strings.Contains(err.Error(), "create catalog temp file:") {
		t.Fatalf("expected create catalog temp file error, got %v", err)
	}
}
