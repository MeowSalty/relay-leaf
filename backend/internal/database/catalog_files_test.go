package database

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"relay-leaf/backend/internal/catalog"
)

const modelsDevBase = `{"models":{"lab/base":{"id":"lab/base","name":"Example"}},"providers":{"lab":{"id":"lab","models":{"base":{"id":"base"}}}}}`
const modelsDevAbsent = `{"models":{},"providers":{}}`
const modelsDevEmpty = `{"models":{"lab/base":{"id":"lab/base"}},"providers":{}}`

type catalogResponse string

func (body catalogResponse) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(body)))}, nil
}

func downloadFixture(t *testing.T, store *Store, body string) *catalog.Download {
	t.Helper()
	download, err := catalog.FetchModelsDev(t.Context(), &http.Client{Transport: catalogResponse(body)}, store.CatalogDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(download.Discard)
	return download
}

func TestModelsDevCatalogFiles(t *testing.T) {
	testMaintenanceDatabases(t, func(t *testing.T, config Config) {
		config.CatalogDir = filepath.Join(t.TempDir(), "catalog")
		ctx, store := maintenanceStore(t, config)
		save := func(body string) {
			t.Helper()
			requireMaintenanceError(t, store.SaveCatalog(ctx, downloadFixture(t, store, body)), nil)
		}
		base := "lab/base"
		save(modelsDevBase)
		assertFile := func(body string) string {
			t.Helper()
			name := fmt.Sprintf("models-dev-%x.json", sha256.Sum256([]byte(body)))
			entries, err := os.ReadDir(config.CatalogDir)
			if err != nil || len(entries) != 1 || entries[0].Name() != name {
				t.Fatalf("unexpected directory contents: %v, %v", entries, err)
			}
			file := filepath.Join(config.CatalogDir, name)
			raw, err := os.ReadFile(file)
			if err != nil || string(raw) != body {
				t.Fatalf("directory file mismatch: %s, %v", raw, err)
			}
			return file
		}
		file := assertFile(modelsDevBase)
		id, err := store.CreatePublicModel(ctx, NewPublicModel{RequestName: "public", CatalogID: &base, FollowCatalog: true})
		requireMaintenanceError(t, err, nil)
		assertMembers := func(reader *Store, want ...string) {
			t.Helper()
			model, _, err := reader.PublicModel(ctx, id)
			if err != nil || !model.FollowCatalog || model.CatalogMembers == nil || !slices.Equal(model.CatalogMembers, want) {
				t.Fatalf("adopted members: %+v, %v, want %v", model, err, want)
			}
		}
		assertMembers(store, "base")
		restarted := openTestStore(t, ctx, config, ReadWrite)
		index, err := restarted.Catalog(ctx)
		if err != nil || len(index.Find("example", 1)) != 1 || index.FetchedAt.IsZero() {
			t.Fatalf("offline reload failed: %v", err)
		}

		// A different valid JSON document must not take over the committed version.
		requireMaintenanceError(t, os.WriteFile(file, []byte(modelsDevEmpty), 0600), nil)
		index, err = restarted.Catalog(ctx)
		if err != nil || len(index.Find("example", 1)) != 1 {
			t.Fatal("search did not use the loaded index")
		}
		fresh := openTestStore(t, ctx, config, ReadWrite)
		_, err = fresh.Catalog(ctx)
		requireMaintenanceError(t, err, ErrCatalogUnavailable)
		assertMembers(fresh, "base")
		requireMaintenanceError(t, os.Remove(file), nil)
		_, err = fresh.Catalog(ctx)
		requireMaintenanceError(t, err, ErrCatalogUnavailable)
		configView, err := fresh.ReadExecutionConfig(ctx)
		if err != nil || len(configView.Models) != 1 || !slices.Equal(configView.Models[0].CatalogMembers, []string{"base"}) {
			t.Fatalf("lost runtime members without file: %v", err)
		}
		save(modelsDevBase)
		assertFile(modelsDevBase)
		index, err = fresh.Catalog(ctx)
		if err != nil || len(index.Find("example", 1)) != 1 {
			t.Fatal("same-content refresh did not restore the local file")
		}
		older := downloadFixture(t, store, modelsDevEmpty)
		save(modelsDevAbsent)
		requireMaintenanceError(t, store.SaveCatalog(ctx, older), ErrCatalogChanged)
		older.Discard()
		assertFile(modelsDevAbsent)
		assertMembers(store, "base")
		save(modelsDevEmpty)
		assertMembers(store)
		assertFile(modelsDevEmpty)
	})
}

func TestModelsDevCatalogRollback(t *testing.T) {
	config := Config{SQLitePath: filepath.Join(t.TempDir(), "rollback.db")}
	ctx, store := maintenanceStore(t, config)
	requireMaintenanceError(t, store.SaveCatalog(ctx, downloadFixture(t, store, modelsDevBase)), nil)
	base := "lab/base"
	id, err := store.CreatePublicModel(ctx, NewPublicModel{RequestName: "public", CatalogID: &base, FollowCatalog: true})
	requireMaintenanceError(t, err, nil)
	execTestSQL(t, ctx, store, `CREATE TRIGGER reject_members BEFORE UPDATE OF catalog_members ON relay_public_models
		BEGIN SELECT RAISE(ABORT, 'fixture rollback'); END`)
	err = store.SaveCatalog(ctx, downloadFixture(t, store, modelsDevEmpty))
	if err == nil || errors.Is(err, ErrCommitOutcomeUnknown) {
		t.Fatalf("expected definitive database failure, got %v", err)
	}
	files, err := os.ReadDir(store.CatalogDir())
	if err != nil || len(files) != 1 {
		t.Fatalf("unexpected files after rollback: %v %v", files, err)
	}
	for _, reader := range []*Store{store, openTestStore(t, ctx, config, ReadWrite)} {
		index, err := reader.Catalog(ctx)
		if err != nil || len(index.Find("example", 1)) != 1 {
			t.Fatalf("lost prior directory on rollback: %v", err)
		}
		model, _, err := reader.PublicModel(ctx, id)
		if err != nil || !slices.Equal(model.CatalogMembers, []string{"base"}) {
			t.Fatalf("lost prior members on rollback: %v", err)
		}
	}
}
