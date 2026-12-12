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

func TestObservationAttemptStatsOutcomesLatencyAndBreakdown(t *testing.T) {
	testMaintenanceDatabases(t, func(t *testing.T, config Config) {
		ctx, store := maintenanceStore(t, config)
		now := time.Now().UTC().Truncate(time.Second)
		start := now.Add(-10 * time.Minute)
		ttfb := func(v int64) *int64 { return &v }

		records := []observation.Request{
			{
				ID:        "r1",
				StartedAt: start,
				CallerID:  10,
				Attempts: []observation.Attempt{
					{
						StartedAt:    start.Add(time.Second),
						FinishedAt:   start.Add(time.Second + 100*time.Millisecond),
						UpstreamID:   2,
						CredentialID: 20,
						Native:       "responses",
						Operation:    "generate",
						WireModel:    "m-a",
						Status:       200,
						ResponseMode: "sse",
						TTFBMs:       ttfb(20),
						TTFTMs:       ttfb(30),
						Usage: &observation.Usage{
							Counters:     map[string]observation.Counter{"input": {Value: "5"}},
							Completeness: "complete",
						},
					},
					{
						StartedAt:    start.Add(2 * time.Second),
						FinishedAt:   start.Add(2*time.Second + 200*time.Millisecond),
						UpstreamID:   2,
						CredentialID: 21,
						Native:       "responses",
						Operation:    "generate",
						WireModel:    "m-a",
						Status:       429,
						ResponseMode: "non_stream",
						TTFBMs:       ttfb(40),
					},
				},
				Delivery: &observation.Delivery{Attempt: 1, State: "committed"},
			},
			{
				ID:        "r2",
				StartedAt: start.Add(time.Minute),
				CallerID:  11,
				Attempts: []observation.Attempt{
					{
						StartedAt:    start.Add(time.Minute + time.Second),
						FinishedAt:   start.Add(time.Minute + time.Second + 300*time.Millisecond),
						UpstreamID:   1,
						CredentialID: 10,
						Native:       "responses",
						Operation:    "generate",
						WireModel:    "m-b",
						Status:       200,
						Canceled:     true,
						ResponseMode: "sse",
						TTFBMs:       ttfb(60),
						TTFTMs:       ttfb(90),
					},
				},
				Delivery: &observation.Delivery{Attempt: 1, State: "partial"},
			},
		}
		for _, rec := range records {
			encoded, _ := json.Marshal(rec)
			if err := store.SaveObservation(ctx, rec.ID, rec.StartedAt, rec.CallerID, encoded); err != nil {
				t.Fatal(err)
			}
		}

		if _, _, err := store.QueryAttemptStats(ctx, AttemptQuery{ObservationQuery: ObservationQuery{Limit: 100}, GroupBy: "invalid"}); err != ErrInvalidObservationRange {
			t.Fatalf("expected ErrInvalidObservationRange for invalid group_by, got %v", err)
		}

		stats, breakdown, err := store.QueryAttemptStats(ctx, AttemptQuery{
			ObservationQuery: ObservationQuery{Limit: 100},
			GroupBy:          "upstream",
		})
		if err != nil {
			t.Fatal(err)
		}
		if stats.Count != 3 || stats.Outcomes == nil || stats.Outcomes.Success2xx != 1 || stats.Outcomes.RateLimited429 != 1 || stats.Outcomes.Canceled != 1 {
			t.Fatalf("unexpected stats outcomes: %+v", stats)
		}
		if stats.Latency == nil || stats.Latency.TTFBSamples != 3 || *stats.Latency.TTFBP50Ms != 40 || stats.Latency.TTFTSamples != 2 || *stats.Latency.TTFTP50Ms != 30 {
			t.Fatalf("unexpected stats latency: %+v", stats.Latency)
		}
		if breakdown == nil || breakdown.GroupBy != "upstream" || len(breakdown.Items) != 2 {
			t.Fatalf("unexpected breakdown: %+v", breakdown)
		}
		// Sorted by Count DESC, Key ASC: upstream "2" (count 2) before upstream "1" (count 1).
		if breakdown.Items[0].Key != "2" || breakdown.Items[0].Count != 2 || breakdown.Items[1].Key != "1" || breakdown.Items[1].Count != 1 {
			t.Fatalf("unexpected breakdown order: %+v", breakdown.Items)
		}

		_, byCaller, err := store.QueryAttemptStats(ctx, AttemptQuery{
			ObservationQuery: ObservationQuery{Limit: 100},
			GroupBy:          "caller",
		})
		if err != nil || byCaller == nil || len(byCaller.Items) != 2 || byCaller.Items[0].Key != "10" || byCaller.Items[0].Count != 2 {
			t.Fatalf("unexpected caller breakdown: %+v err=%v", byCaller, err)
		}

		reqStats, err := store.RequestObservationStats(ctx, ObservationQuery{Limit: 100}, "delivery")
		if err != nil || reqStats.Outcomes == nil || reqStats.Outcomes.Total != 2 || reqStats.Outcomes.Success2xx != 1 || reqStats.Outcomes.Canceled != 1 {
			t.Fatalf("unexpected request delivery stats: %+v err=%v", reqStats, err)
		}
	})
}
