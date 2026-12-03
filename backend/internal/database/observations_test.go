package database

import (
	"encoding/json"
	"testing"
	"time"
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
