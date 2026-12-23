package database

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"relay-leaf/backend/internal/database/ent/attemptobservation"
	"relay-leaf/backend/internal/observation"
)

func TestObservationCutoff(t *testing.T) {
	testMaintenanceDatabases(t, func(t *testing.T, config Config) {
		ctx, store := maintenanceStore(t, config)
		older := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
		newer := older.Add(time.Minute)
		for id, started := range map[string]time.Time{"old": older, "new": newer} {
			if err := store.SaveObservation(ctx, id, started, 1, []byte(`{"id":"`+id+`"}`)); err != nil {
				t.Fatal(err)
			}
		}
		if physical, err := store.ClearObservations(ctx, "main", older); err != nil || !physical {
			t.Fatalf("clear %v %v", physical, err)
		}
		if err := store.SaveObservation(ctx, "late", older, 1, []byte(`{"id":"late"}`)); err != nil {
			t.Fatal(err)
		}
		reader := openTestStore(t, ctx, config, ReadWrite)
		items, err := reader.Observations(ctx, ObservationQuery{Limit: 10})
		var item map[string]string
		if err != nil || len(items) != 1 || json.Unmarshal(items[0], &item) != nil || item["id"] != "new" {
			t.Fatalf("saved observations %s, %v", items, err)
		}
	})
}

func TestSaveObservationsBatchCapacityAndAttemptReclaim(t *testing.T) {
	testMaintenanceDatabases(t, func(t *testing.T, config Config) {
		ctx, store := maintenanceStore(t, config)
		now := time.Now().UTC().Truncate(time.Second)
		if err := store.ApplyEnvObservationRetention(ctx, EnvObservationRetention{
			MainTTLSec:       intPtr(int((2 * time.Hour) / time.Second)),
			DiagnosticTTLSec: intPtr(int(time.Hour / time.Second)),
			MaxGroups:        intPtr(3),
		}, now); err != nil {
			t.Fatal(err)
		}

		base := now.Add(-10 * time.Minute)
		var batch []ObservationRecord
		for i := 0; i < 5; i++ {
			started := base.Add(time.Duration(i) * time.Minute)
			rec := observation.Request{
				ID:               fmt.Sprintf("req-%d", i),
				StartedAt:        started,
				CallerID:         7,
				RequestProfileID: 9,
				Operation:        "openai/responses",
				Model:            "gpt-5",
				ReasoningEffort:  "high",
				Stage:            "delivery",
				Delivery:         &observation.Delivery{Attempt: 1, State: "committed"},
				Attempts: []observation.Attempt{{
					StartedAt:    started.Add(time.Second),
					FinishedAt:   started.Add(2 * time.Second),
					UpstreamID:   2,
					CredentialID: 3,
					Native:       "openai",
					Operation:    "responses",
					WireModel:    "gpt-5",
					Status:       200,
					State:        "completed",
				}},
			}
			raw, _ := json.Marshal(rec)
			batch = append(batch, ObservationRecord{
				ID:        rec.ID,
				StartedAt: rec.StartedAt,
				CallerID:  rec.CallerID,
				Detail:    raw,
			})
		}
		// Duplicate ID in the same batch must be deduplicated cleanly.
		batch = append(batch, batch[4])
		if err := store.SaveObservations(ctx, batch); err != nil {
			t.Fatalf("SaveObservations batch failed: %v", err)
		}

		rows, err := store.Observations(ctx, ObservationQuery{Limit: 10})
		if err != nil {
			t.Fatalf("Observations failed: %v", err)
		}
		if len(rows) != 3 {
			t.Fatalf("expected 3 retained observations under MaxGroups=3, got %d", len(rows))
		}
		var gotIDs []string
		for _, raw := range rows {
			var r struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal(raw, &r)
			gotIDs = append(gotIDs, r.ID)
		}
		if gotIDs[0] != "req-4" || gotIDs[1] != "req-3" || gotIDs[2] != "req-2" {
			t.Fatalf("unexpected retained order: %v", gotIDs)
		}

		// Saving an older record below the cutoff must be ignored without advancing cutoff.
		olderRaw, _ := json.Marshal(observation.Request{ID: "req-older", StartedAt: base, CallerID: 7, Stage: "delivery"})
		if err := store.SaveObservation(ctx, "req-older", base, 7, olderRaw); err != nil {
			t.Fatalf("SaveObservation older failed: %v", err)
		}
		// Saving one newer record evicts req-2 via cutoff.
		newestStart := base.Add(6 * time.Minute)
		newestRec := observation.Request{
			ID:        "req-5",
			StartedAt: newestStart,
			CallerID:  7,
			Model:     "gpt-5",
			Stage:     "delivery",
			Delivery:  &observation.Delivery{Attempt: 1, State: "committed"},
			Attempts: []observation.Attempt{{
				StartedAt:    newestStart.Add(time.Second),
				UpstreamID:   2,
				CredentialID: 3,
				Native:       "openai",
				Operation:    "responses",
				WireModel:    "gpt-5",
				Status:       200,
				State:        "completed",
			}},
		}
		newestRaw, _ := json.Marshal(newestRec)
		if err := store.SaveObservation(ctx, newestRec.ID, newestRec.StartedAt, newestRec.CallerID, newestRaw); err != nil {
			t.Fatalf("SaveObservation newest failed: %v", err)
		}

		// TrimObservations physically deletes evicted request and attempt rows.
		if err := store.TrimObservations(ctx, now); err != nil {
			t.Fatalf("TrimObservations failed: %v", err)
		}
		var attemptRows int
		if err := store.readConfig(ctx, func(tx transaction) error {
			var err error
			attemptRows, err = tx.AttemptObservation.Query().Count(ctx)
			return err
		}); err != nil {
			t.Fatalf("count attempt observations: %v", err)
		}
		if attemptRows != 3 {
			t.Fatalf("expected 3 physical attempt observation rows after trim, got %d", attemptRows)
		}

		// ClearObservations(main) physically deletes remaining attempt rows up to cutoff.
		if physical, err := store.ClearObservations(ctx, "main", base.Add(3*time.Minute)); err != nil || !physical {
			t.Fatalf("ClearObservations main physical=%v err=%v", physical, err)
		}
		if err := store.readConfig(ctx, func(tx transaction) error {
			var err error
			attemptRows, err = tx.AttemptObservation.Query().Where(attemptobservation.RequestStartedAtLTE(base.Add(3 * time.Minute))).Count(ctx)
			return err
		}); err != nil {
			t.Fatalf("count cleared attempt observations: %v", err)
		}
		if attemptRows != 0 {
			t.Fatalf("expected 0 attempt rows <= clear cutoff, got %d", attemptRows)
		}
	})
}
