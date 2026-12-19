package database

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"relay-leaf/backend/internal/catalog"
	"relay-leaf/backend/internal/database/ent/admintoken"
	"relay-leaf/backend/internal/database/ent/requestobservation"
	"relay-leaf/backend/internal/database/ent/responsebinding"
	"relay-leaf/backend/internal/observation"
)

func TestSystemSettingsCRUDMarksValidationAndEnvLocks(t *testing.T) {
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "settings.db")
	store, err := Open(ctx, Config{SQLitePath: dbPath}, ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Initialize(ctx, "admin", []byte("settings-test-password")); err != nil {
		t.Fatal(err)
	}

	// 1. Defaults and initial marks.
	edit, err := store.GetSystemSettingsForEdit(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if edit.Item != DefaultSystemSettings() || edit.Defaults != DefaultSystemSettings() {
		t.Fatalf("initial settings mismatch: got %+v want %+v", edit.Item, DefaultSystemSettings())
	}
	if edit.RetentionState.MainUntil != nil || edit.RetentionState.TextUntil != nil || edit.RetentionState.TextFormedUntil != nil {
		t.Fatalf("expected empty initial retention state, got %+v", edit.RetentionState)
	}

	// 2. Empty patch rejected.
	if _, err := store.UpdateSystemSettings(ctx, SystemSettingsPatch{}, nil, time.Now().UTC()); !errors.Is(err, ErrInvalidSystemSettings) {
		t.Fatalf("empty patch error = %v, want ErrInvalidSystemSettings", err)
	}

	// 3. Wrong baseline rejected with ErrEditBaseline.
	badHealth := edit.Item.Health
	badHealth.ShortWindowSec = 120
	if _, err := store.UpdateSystemSettings(ctx, SystemSettingsPatch{
		Health: &FieldEdit[HealthSettings]{Baseline: "wrong-mark", Value: badHealth},
	}, nil, time.Now().UTC()); !errors.Is(err, ErrEditBaseline) {
		t.Fatalf("stale baseline error = %v, want ErrEditBaseline", err)
	}

	// 4. Out-of-range validation errors report exact dot-path field.
	badHealth.ShortWindowSec = 5 // < 10
	_, err = store.UpdateSystemSettings(ctx, SystemSettingsPatch{
		Health: &FieldEdit[HealthSettings]{Baseline: edit.Marks.Health, Value: badHealth},
	}, nil, time.Now().UTC())
	var fieldErr *FieldInputError
	if !errors.Is(err, ErrInvalidSystemSettings) || !errors.As(err, &fieldErr) || fieldErr.Field != "health.short_window_sec" {
		t.Fatalf("expected FieldInputError on health.short_window_sec, got %v", err)
	}

	// 5. Env lock blocks changing locked field, but allows changing sibling unlocked field.
	locks := map[string]string{"observation.main_ttl_sec": "RELAY_LEAF_OBSERVATION_TTL"}
	obsLockedChange := edit.Item.Observation
	obsLockedChange.MainTTLSec = 3600
	_, err = store.UpdateSystemSettings(ctx, SystemSettingsPatch{
		Observation: &FieldEdit[ObservationSettings]{Baseline: edit.Marks.Observation, Value: obsLockedChange},
	}, locks, time.Now().UTC())
	var envErr *EnvLockedError
	if !errors.As(err, &envErr) || envErr.Field != "observation.main_ttl_sec" || envErr.Env != "RELAY_LEAF_OBSERVATION_TTL" {
		t.Fatalf("expected EnvLockedError, got %v", err)
	}

	obsUnlockedChange := edit.Item.Observation
	obsUnlockedChange.MaxGroups = 50000
	updatedCleanup := edit.Item.Cleanup
	updatedCleanup.ResponsesAutoCleanup = false
	updatedCleanup.ExpiredAdminTokenRetentionDays = 30
	updatedCatalog := edit.Item.Catalog
	updatedCatalog.ModelsDevAutoUpdate = false
	updatedCatalog.ModelsDevRefreshIntervalSec = 7200
	updatedHealth := edit.Item.Health
	updatedHealth.DegradedErrorRate = 0.25
	updatedHealth.AutoSuspendAuthFailure = false
	updatedLifetimes := edit.Item.Lifetimes
	updatedLifetimes.AdminSessionTTLSec = 3600
	updatedLifetimes.ResponseBindingMaxEntries = 2000

	now := time.Now().UTC()
	updated, err := store.UpdateSystemSettings(ctx, SystemSettingsPatch{
		Observation: &FieldEdit[ObservationSettings]{Baseline: edit.Marks.Observation, Value: obsUnlockedChange},
		Cleanup:     &FieldEdit[CleanupSettings]{Baseline: edit.Marks.Cleanup, Value: updatedCleanup},
		Catalog:     &FieldEdit[CatalogSettings]{Baseline: edit.Marks.Catalog, Value: updatedCatalog},
		Health:      &FieldEdit[HealthSettings]{Baseline: edit.Marks.Health, Value: updatedHealth},
		Lifetimes:   &FieldEdit[LifetimesSettings]{Baseline: edit.Marks.Lifetimes, Value: updatedLifetimes},
	}, locks, now)
	if err != nil {
		t.Fatalf("valid update failed: %v", err)
	}
	if updated.Item.Observation.MaxGroups != 50000 ||
		updated.Item.Cleanup.ResponsesAutoCleanup ||
		updated.Item.Cleanup.ExpiredAdminTokenRetentionDays != 30 ||
		updated.Item.Catalog.ModelsDevAutoUpdate ||
		updated.Item.Health.AutoSuspendAuthFailure ||
		updated.Item.Lifetimes.AdminSessionTTLSec != 3600 {
		t.Fatalf("unexpected updated settings: %+v", updated.Item)
	}

	// 6. Reopen DB and verify persistence + ApplyEnvObservationRetention only overrides explicit fields.
	_ = store.Close()
	reopened, err := Open(ctx, Config{SQLitePath: dbPath}, ReadWrite)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()

	// Apply only MainTTLSec from env; MaxGroups=50000 from DB must NOT be clobbered!
	if err := reopened.ApplyEnvObservationRetention(ctx, EnvObservationRetention{MainTTLSec: intPtr(7200)}, now); err != nil {
		t.Fatal(err)
	}
	readBack, err := reopened.ReadSystemSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if readBack.Observation.MainTTLSec != 7200 || readBack.Observation.MaxGroups != 50000 || readBack.Observation.DiagnosticTTLSec != 86400 {
		t.Fatalf("ApplyEnvObservationRetention clobbered unset fields: %+v", readBack.Observation)
	}
	if readBack.Cleanup.ResponsesAutoCleanup || readBack.Catalog.ModelsDevAutoUpdate || readBack.Health.AutoSuspendAuthFailure || readBack.Lifetimes.AdminSessionTTLSec != 3600 {
		t.Fatalf("persisted non-observation settings lost across reopen: %+v", readBack)
	}
}

func TestSystemSettingsMonotonicObservationTruncation(t *testing.T) {
	ctx := t.Context()
	store, err := Open(ctx, Config{SQLitePath: filepath.Join(t.TempDir(), "mono.db")}, ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Initialize(ctx, "admin", []byte("mono-test-password")); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	for i := 1; i <= 5; i++ {
		started := now.Add(-time.Duration(i*10) * time.Minute)
		raw, _ := json.Marshal(observation.Request{
			ID:        fmt.Sprintf("obs-%d", i),
			StartedAt: started,
			Stage:     "delivery",
		})
		if err := store.SaveObservation(ctx, fmt.Sprintf("obs-%d", i), started, 1, raw); err != nil {
			t.Fatal(err)
		}
	}

	// Shorten max_groups to 2 -> immediately hides oldest 3 via main_until!
	edit, err := store.GetSystemSettingsForEdit(ctx)
	if err != nil {
		t.Fatal(err)
	}
	obs := edit.Item.Observation
	obs.MaxGroups = 2
	edit, err = store.UpdateSystemSettings(ctx, SystemSettingsPatch{
		Observation: &FieldEdit[ObservationSettings]{Baseline: edit.Marks.Observation, Value: obs},
	}, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	if edit.RetentionState.MainUntil == nil {
		t.Fatal("expected main_until to advance when max_groups reduced below stored count")
	}
	rows, err := store.Observations(ctx, ObservationQuery{Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("expected 2 visible observations after shrinking max_groups, got %d", len(rows))
	}

	// Lengthening max_groups back to 100000 MUST NOT resurrect old records!
	obs.MaxGroups = 100000
	if _, err := store.UpdateSystemSettings(ctx, SystemSettingsPatch{
		Observation: &FieldEdit[ObservationSettings]{Baseline: edit.Marks.Observation, Value: obs},
	}, nil, now); err != nil {
		t.Fatal(err)
	}
	rows, err = store.Observations(ctx, ObservationQuery{Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("lengthening max_groups resurrected old observations: got %d", len(rows))
	}
}

func TestMaintenanceCleanupStorageOverviewAndCompact(t *testing.T) {
	ctx := t.Context()
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "maint.db")
	catalogDir := filepath.Join(tmpDir, "catalog")
	store, err := Open(ctx, Config{SQLitePath: dbPath, CatalogDir: catalogDir}, ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Initialize(ctx, "admin", []byte("maint-test-password")); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Truncate(time.Second)

	// 1. Seed expired & active response bindings (including non-UTC offset on SQLite).
	east := time.FixedZone("CST", 8*3600)
	if err := store.maintainConfig(ctx, "seed response bindings", []string{responsebinding.Table}, func(tx transaction) error {
		for i, exp := range []time.Time{
			now.Add(-2 * time.Hour),
			now.Add(-time.Minute).In(east),
			now,
			now.Add(time.Hour),
		} {
			if err := tx.ResponseBinding.Create().
				SetCallerID(1).SetResponseID(fmt.Sprintf("resp-%d", i)).
				SetUpstreamID(1).SetCredentialID(1).SetSource("src").
				SetExpiresAt(exp).Exec(ctx); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// 2. Seed admin tokens: active, revoked-old, revoked-recent, expired-old, revoked-and-expired.
	accounts, err := store.AdminAccounts(ctx)
	if err != nil || len(accounts) != 1 {
		t.Fatalf("accounts = %+v, err = %v", accounts, err)
	}
	acctID := accounts[0].ID
	createTok := func(name string, exp *time.Time, rev *time.Time) int64 {
		tok, _, err := store.CreateAdminToken(ctx, acctID, name, []string{AdminTokenScopeRead}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.maintainConfig(ctx, "adjust token timestamps", []string{admintoken.Table}, func(tx transaction) error {
			upd := tx.AdminToken.UpdateOneID(tok.ID)
			if exp != nil {
				upd.SetExpiresAt(*exp)
			}
			if rev != nil {
				upd.SetRevokedAt(*rev)
			}
			return upd.Exec(ctx)
		}); err != nil {
			t.Fatal(err)
		}
		return tok.ID
	}
	oldTime := now.Add(-10 * 24 * time.Hour)
	recentTime := now.Add(-2 * time.Hour)
	futureTime := now.Add(24 * time.Hour)

	activeTokID := createTok("active", &futureTime, nil)
	_ = createTok("revoked-old", nil, &oldTime)
	recentRevTokID := createTok("revoked-recent", nil, &recentTime)
	_ = createTok("expired-old", &oldTime, nil)
	_ = createTok("expired-old-revoked-recent", &oldTime, &recentTime)

	// 3. Seed catalog snapshot + orphan files.
	client := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			body := `{"models":{"gpt-4o":{"id":"gpt-4o","name":"GPT-4o"}},"providers":{}}`
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(bytes.NewBufferString(body)),
			}, nil
		}),
	}
	dl, err := catalog.FetchModelsDev(ctx, client, catalogDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveCatalog(ctx, dl); err != nil {
		t.Fatal(err)
	}
	oldOrphan := filepath.Join(catalogDir, "models-dev-0000000000000000000000000000000000000000000000000000000000000000.json")
	freshTmp := filepath.Join(catalogDir, ".models-dev-fresh.tmp")
	if err := os.WriteFile(oldOrphan, []byte(`{"stale":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(oldOrphan, now.Add(-time.Hour), now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(freshTmp, []byte(`partial`), 0600); err != nil {
		t.Fatal(err)
	}

	// 4. Inspect StorageOverview before cleanup.
	overview, err := store.StorageOverview(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if overview.DBEngine != "sqlite" || overview.SQLite == nil || overview.Postgres != nil {
		t.Fatalf("unexpected storage engine stats: %+v", overview)
	}
	if overview.SQLite.FileBytes <= 0 || overview.SQLite.PageSize <= 0 || overview.SQLite.PageCount <= 0 {
		t.Fatalf("unexpected sqlite stats: %+v", overview.SQLite)
	}
	if overview.Tables.ResponseBindingsTotal != 4 || overview.Tables.ResponseBindingsExpired != 3 {
		t.Fatalf("unexpected response binding counts: %+v", overview.Tables)
	}
	if overview.Tables.AdminTokensTotal != 5 || overview.Tables.AdminTokensInactive != 4 {
		t.Fatalf("unexpected admin token counts: %+v", overview.Tables)
	}
	if overview.CatalogCache.FileCount != 3 || overview.CatalogCache.OrphanFileCount != 2 || overview.CatalogCache.ModelsDevFetchedAt == nil {
		t.Fatalf("unexpected catalog cache stats: %+v", overview.CatalogCache)
	}
	rawOverview, _ := json.Marshal(overview)
	if strings.Contains(string(rawOverview), tmpDir) || strings.Contains(string(rawOverview), "maint.db") {
		t.Fatalf("StorageOverview leaked filesystem path: %s", string(rawOverview))
	}

	// 5. CleanExpiredResponseBindings deletes 3 expired and keeps 1 active.
	deletedResp, err := store.CleanExpiredResponseBindings(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if deletedResp != 3 {
		t.Fatalf("deleted response bindings = %d, want 3", deletedResp)
	}

	// 6. CleanInactiveAdminTokens with 5-day cutoff deletes the 3 tokens inactivated >= 5d ago, keeps active and recent-revoked.
	deletedToks, err := store.CleanInactiveAdminTokens(ctx, now.Add(-5*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if deletedToks != 3 {
		t.Fatalf("deleted admin tokens (5d cutoff) = %d, want 3", deletedToks)
	}
	remaining, err := store.AdminTokens(ctx)
	if err != nil || len(remaining) != 2 {
		t.Fatalf("remaining tokens = %+v, err = %v", remaining, err)
	}
	// Manual cleanup with cutoff=now removes the recent-revoked token too, keeping only active.
	deletedToks, err = store.CleanInactiveAdminTokens(ctx, now)
	if err != nil || deletedToks != 1 {
		t.Fatalf("deleted admin tokens (now cutoff) = %d, err = %v, want 1", deletedToks, err)
	}
	remaining, err = store.AdminTokens(ctx)
	if err != nil || len(remaining) != 1 || remaining[0].ID != activeTokID || remaining[0].ID == recentRevTokID {
		t.Fatalf("expected only active token remaining, got %+v", remaining)
	}

	// 7. CleanOrphanCatalogFiles respects minAge=10m (deletes oldOrphan, skips freshTmp), then minAge=0 deletes freshTmp.
	delFiles, freed, err := store.CleanOrphanCatalogFiles(ctx, 10*time.Minute, now)
	if err != nil || delFiles != 1 || freed == 0 {
		t.Fatalf("CleanOrphanCatalogFiles(10m) = (%d, %d, %v), want (1, >0, nil)", delFiles, freed, err)
	}
	delFiles, freed, err = store.CleanOrphanCatalogFiles(ctx, 0, now)
	if err != nil || delFiles != 1 || freed == 0 {
		t.Fatalf("CleanOrphanCatalogFiles(0) = (%d, %d, %v), want (1, >0, nil)", delFiles, freed, err)
	}
	// Current snapshot must still load cleanly.
	if _, err := store.Catalog(ctx); err != nil {
		t.Fatalf("current catalog snapshot broken after orphan cleanup: %v", err)
	}

	// 8. CompactSQLite + concurrent ErrCompactInProgress.
	bigPayload := strings.Repeat("x", 4096)
	for i := range 60 {
		raw, _ := json.Marshal(observation.Request{ID: fmt.Sprintf("bulk-%d", i), StartedAt: now, Model: bigPayload})
		if err := store.SaveObservation(ctx, fmt.Sprintf("bulk-%d", i), now, 1, raw); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.ClearObservations(ctx, "main", now); err != nil {
		t.Fatal(err)
	}
	store.compactMu.Lock()
	if _, err := store.CompactSQLite(ctx); !errors.Is(err, ErrCompactInProgress) {
		store.compactMu.Unlock()
		t.Fatalf("expected ErrCompactInProgress while lock held, got %v", err)
	}
	store.compactMu.Unlock()

	compactRes, err := store.CompactSQLite(ctx)
	if err != nil {
		t.Fatalf("CompactSQLite failed: %v", err)
	}
	if compactRes.BeforeBytes <= 0 || compactRes.AfterBytes <= 0 || compactRes.AfterBytes > compactRes.BeforeBytes {
		t.Fatalf("unexpected compact result: %+v", compactRes)
	}
}

func TestReclaimObservationTextBatchedTransactions(t *testing.T) {
	ctx := t.Context()
	store, err := Open(ctx, Config{SQLitePath: filepath.Join(t.TempDir(), "batch_text.db")}, ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Initialize(ctx, "admin", []byte("batch-text-password")); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	// Seed more rows than observationReclaimBatch (256) so multi-batch loop executes > 1 transaction.
	const totalRows = observationReclaimBatch + 45
	if err := store.maintainConfig(ctx, "seed diagnostic text rows", []string{requestobservation.Table}, func(tx transaction) error {
		for i := range totalRows {
			id := fmt.Sprintf("obs-%04d", i)
			started := now.Add(-2 * time.Hour)
			diagJSON, _ := json.Marshal([]observationText{{
				Index:   0,
				At:      started,
				Text:    "sensitive diagnostic message",
				Expires: now.Add(-time.Minute), // expired
			}})
			facts, _ := json.Marshal(observation.Request{ID: id, StartedAt: started, Stage: "delivery"})
			if err := tx.RequestObservation.Create().
				SetID(id).SetStartedAt(started).SetFacts(facts).SetDiagnosticText(diagJSON).Exec(ctx); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := store.reclaimObservationText(ctx, now, time.Time{}); err != nil {
		t.Fatalf("reclaimObservationText failed: %v", err)
	}

	overview, err := store.StorageOverview(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if overview.Tables.ObservationsTotal != totalRows || overview.Tables.ObservationsWithText != 0 {
		t.Fatalf("expected all %d rows to have diagnostic_text cleared, got total=%d with_text=%d",
			totalRows, overview.Tables.ObservationsTotal, overview.Tables.ObservationsWithText)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}
