package database

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"relay-leaf/backend/internal/observation"
)

func TestObservationAttemptStatsAndDiagnosticRetention(t *testing.T) {
	testMaintenanceDatabases(t, func(t *testing.T, config Config) {
		ctx, store := maintenanceStore(t, config)
		now := time.Now().UTC().Truncate(time.Second)
		start := now.Add(-time.Hour)
		if err := store.ConfigureObservationRetention(ctx, ObservationRetentionPolicy{Main: 2 * time.Hour, Text: time.Hour}, now); err != nil {
			t.Fatal(err)
		}
		for i, id := range []string{"a", "b"} {
			attempt1 := observation.Attempt{StartedAt: start.Add(25*time.Minute + time.Duration(i)*time.Second), Native: "responses",
				Operation: "generate", UpstreamID: 2, WireModel: "m", Usage: &observation.Usage{
					Counters: map[string]observation.Counter{"input": {Value: "5"}}, Completeness: "partial",
				}}
			attempt2 := attempt1
			attempt2.UpstreamID, attempt2.WireModel = 3, "other"
			record := observation.Request{ID: id, StartedAt: start, CallerID: 1,
				Attempts: []observation.Attempt{attempt1, attempt2}, Delivery: &observation.Delivery{Attempt: 2, State: "committed"},
				Diagnostics: []observation.Diagnostic{{Attempt: 2, Category: "policy_error", At: start.Add(45 * time.Minute), Text: "test private text"}}}
			encoded, _ := json.Marshal(record)
			if err := store.SaveObservation(ctx, id, start, 1, encoded); err != nil {
				t.Fatal(err)
			}
		}
		filter := AttemptQuery{ObservationQuery: ObservationQuery{Limit: 1, Since: start.Add(20 * time.Minute)}, UpstreamID: 2}
		items, stats, err := store.QueryAttempts(ctx, filter, true)
		if err != nil || len(items) != 1 || items[0].RequestID != "b" || stats.Count != 2 ||
			stats.Groups[0].Counters["input"].Value != "10" {
			t.Fatalf("items=%+v stats=%+v err=%v", items, stats, err)
		}
		stats, err = store.RequestObservationStats(ctx, ObservationQuery{Limit: 1}, "delivery")
		if err != nil || stats.Count != 2 || stats.Groups[0].Counters["input"].Value != "10" {
			t.Fatalf("delivery stats=%+v err=%v", stats, err)
		}
		rows, err := store.Observations(ctx, ObservationQuery{Limit: 10})
		if err != nil || len(rows) != 2 || strings.Contains(string(rows[0]), "test private text") {
			t.Fatalf("text leaked into request list: %v", err)
		}
		diagnostic, err := store.ObservationDiagnostics(ctx, "a", true)
		if err != nil || len(diagnostic) != 1 || diagnostic[0].Text != "test private text" {
			t.Fatalf("expected explicit text, got %+v, %v", diagnostic, err)
		}
		if physical, err := store.ClearObservations(ctx, "text", start); err != nil || !physical {
			t.Fatalf("text clear physical=%t err=%v", physical, err)
		}
		late := observation.Request{ID: "late", StartedAt: start, Diagnostics: []observation.Diagnostic{{
			Category: "policy_error", At: start.Add(45 * time.Minute), Text: "late text",
		}}}
		encoded, _ := json.Marshal(late)
		if err := store.SaveObservation(ctx, late.ID, late.StartedAt, 1, encoded); err != nil {
			t.Fatal(err)
		}
		reopened := openTestStore(t, ctx, config, ReadWrite)
		for _, id := range []string{"a", "late"} {
			diagnostic, err := reopened.ObservationDiagnostics(ctx, id, true)
			if err != nil || len(diagnostic) != 1 || diagnostic[0].Text != "" || diagnostic[0].TextState != "policy_excluded" {
				t.Fatalf("logical text reclamation %+v, %v", diagnostic, err)
			}
		}
		if err := reopened.ConfigureObservationRetention(ctx, ObservationRetentionPolicy{Main: 30 * time.Minute, Text: 10 * time.Minute}, now); err != nil {
			t.Fatal(err)
		}
		if err := reopened.ConfigureObservationRetention(ctx, ObservationRetentionPolicy{Main: 2 * time.Hour, Text: time.Hour}, now); err != nil {
			t.Fatal(err)
		}
		if rows, err := reopened.Observations(ctx, ObservationQuery{Limit: 10}); err != nil || len(rows) != 0 {
			t.Fatalf("extending retention re-opened excluded rows: %d %v", len(rows), err)
		}
	})
}
