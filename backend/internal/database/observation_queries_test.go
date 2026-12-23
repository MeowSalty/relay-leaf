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
		if err := store.ApplyEnvObservationRetention(ctx, EnvObservationRetention{
			MainTTLSec:       intPtr(int((2 * time.Hour) / time.Second)),
			DiagnosticTTLSec: intPtr(int(time.Hour / time.Second)),
		}, now); err != nil {
			t.Fatal(err)
		}
		for i, id := range []string{"a", "b"} {
			attempt1 := observation.Attempt{StartedAt: start.Add(25*time.Minute + time.Duration(i)*time.Second), Native: "openai",
				Operation: "responses", UpstreamID: 2, WireModel: "m", Usage: &observation.Usage{
					Counters: map[string]observation.Counter{"input": {Value: "5"}}, Completeness: "partial",
				}}
			attempt2 := attempt1
			attempt2.UpstreamID, attempt2.WireModel = 3, "other"
			record := observation.Request{ID: id, StartedAt: start, CallerID: 1,
				Attempts: []observation.Attempt{attempt1, attempt2}, Delivery: &observation.Delivery{Attempt: 2, State: "committed"},
				Diagnostics: []observation.Diagnostic{{Source: "policy", Attempt: 2, Category: "policy_error", At: start.Add(45 * time.Minute), Text: "test private text"}}}
			encoded, _ := json.Marshal(record)
			if err := store.SaveObservation(ctx, id, start, 1, encoded); err != nil {
				t.Fatal(err)
			}
		}
		filter := AttemptQuery{ObservationQuery: ObservationQuery{Limit: 1, Since: start.Add(20 * time.Minute)}, UpstreamID: 2}
		items, _, err := store.QueryAttemptsPage(ctx, filter)
		if err != nil {
			t.Fatalf("QueryAttemptsPage err=%v", err)
		}
		stats, _, err := store.QueryAttemptStats(ctx, filter)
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
			Source: "policy", Category: "policy_error", At: start.Add(45 * time.Minute), Text: "late text",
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
		if err := reopened.ApplyEnvObservationRetention(ctx, EnvObservationRetention{
			MainTTLSec:       intPtr(int((30 * time.Minute) / time.Second)),
			DiagnosticTTLSec: intPtr(int((10 * time.Minute) / time.Second)),
		}, now); err != nil {
			t.Fatal(err)
		}
		if err := reopened.ApplyEnvObservationRetention(ctx, EnvObservationRetention{
			MainTTLSec:       intPtr(int((2 * time.Hour) / time.Second)),
			DiagnosticTTLSec: intPtr(int(time.Hour / time.Second)),
		}, now); err != nil {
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
						Native:       "openai",
						Operation:    "responses",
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
						Native:       "openai",
						Operation:    "responses",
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
						Native:       "openai",
						Operation:    "responses",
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

func TestObservationAndAttemptCursorPagination(t *testing.T) {
	testMaintenanceDatabases(t, func(t *testing.T, config Config) {
		ctx, store := maintenanceStore(t, config)
		now := time.Now().UTC().Truncate(time.Second)
		t1 := now.Add(-5 * time.Minute)
		t2 := now.Add(-4 * time.Minute)
		t3 := now.Add(-3 * time.Minute)

		// Include same-timestamp tie-breakers and multi-attempt / unknown-start attempts.
		records := []observation.Request{
			{
				ID: "req-1", StartedAt: t1, CallerID: 1,
				Attempts: []observation.Attempt{
					{StartedAt: t1, UpstreamID: 1, WireModel: "m"},
					{UpstreamID: 1, WireModel: "m"}, // unknown start, sorts last
				},
			},
			{
				ID: "req-2a", StartedAt: t2, CallerID: 1,
				Attempts: []observation.Attempt{
					{StartedAt: t2, UpstreamID: 1, WireModel: "m"},
					{StartedAt: t2, UpstreamID: 1, WireModel: "m"},
				},
			},
			{
				ID: "req-2b", StartedAt: t2, CallerID: 1,
				Attempts: []observation.Attempt{
					{StartedAt: t2, UpstreamID: 1, WireModel: "m"},
				},
			},
			{
				ID: "req-3", StartedAt: t3, CallerID: 1,
				Attempts: []observation.Attempt{
					{StartedAt: t3, UpstreamID: 1, WireModel: "m"},
				},
			},
		}
		for _, rec := range records {
			encoded, _ := json.Marshal(rec)
			if err := store.SaveObservation(ctx, rec.ID, rec.StartedAt, rec.CallerID, encoded); err != nil {
				t.Fatal(err)
			}
		}

		// Request pagination: expected order req-3, req-2b, req-2a, req-1.
		var gotReqs []string
		var cursor string
		for page := 0; page < 5; page++ {
			rows, next, err := store.ObservationsPage(ctx, ObservationQuery{Limit: 2, Cursor: cursor})
			if err != nil {
				t.Fatalf("page %d: %v", page, err)
			}
			for _, raw := range rows {
				var rec struct {
					ID string `json:"id"`
				}
				if err := json.Unmarshal(raw, &rec); err != nil {
					t.Fatal(err)
				}
				gotReqs = append(gotReqs, rec.ID)
			}
			if page == 0 && next == "" {
				t.Fatal("expected next_cursor on page 0")
			}
			if next == "" {
				break
			}
			cursor = next
		}
		wantReqs := []string{"req-3", "req-2b", "req-2a", "req-1"}
		if strings.Join(gotReqs, ",") != strings.Join(wantReqs, ",") {
			t.Fatalf("request pagination got=%v want=%v", gotReqs, wantReqs)
		}

		// Invalid request cursor and cross-type cursor must fail with ErrInvalidObservationRange.
		if _, _, err := store.ObservationsPage(ctx, ObservationQuery{Limit: 2, Cursor: "not-valid-base64!!!"}); err != ErrInvalidObservationRange {
			t.Fatalf("expected ErrInvalidObservationRange for bad request cursor, got %v", err)
		}

		// Attempt pagination: expected order:
		// (t3, req-3, 1), (t2, req-2b, 1), (t2, req-2a, 2), (t2, req-2a, 1), (t1, req-1, 1), (zero, req-1, 2)
		var gotAttempts []string
		var firstAttemptCursor string
		cursor = ""
		for page := 0; page < 10; page++ {
			items, next, err := store.QueryAttemptsPage(ctx, AttemptQuery{ObservationQuery: ObservationQuery{Limit: 2, Cursor: cursor}})
			if err != nil {
				t.Fatalf("attempt page %d: %v", page, err)
			}
			for _, item := range items {
				gotAttempts = append(gotAttempts, item.RequestID+"#"+string(rune('0'+item.Ordinal)))
			}
			if page == 0 {
				firstAttemptCursor = next
			}
			if next == "" {
				break
			}
			cursor = next
		}
		wantAttempts := []string{"req-3#1", "req-2b#1", "req-2a#2", "req-2a#1", "req-1#1", "req-1#2"}
		if strings.Join(gotAttempts, ",") != strings.Join(wantAttempts, ",") {
			t.Fatalf("attempt pagination got=%v want=%v", gotAttempts, wantAttempts)
		}

		// Passing attempt cursor to ObservationsPage and vice versa must be rejected.
		if firstAttemptCursor == "" {
			t.Fatal("expected non-empty first attempt cursor")
		}
		if _, _, err := store.ObservationsPage(ctx, ObservationQuery{Limit: 2, Cursor: firstAttemptCursor}); err != ErrInvalidObservationRange {
			t.Fatalf("expected ErrInvalidObservationRange when passing attempt cursor to requests, got %v", err)
		}
		_, reqCursor, err := store.ObservationsPage(ctx, ObservationQuery{Limit: 2})
		if err != nil || reqCursor == "" {
			t.Fatalf("expected request cursor, got %q err=%v", reqCursor, err)
		}
		if _, _, err := store.QueryAttemptsPage(ctx, AttemptQuery{ObservationQuery: ObservationQuery{Limit: 2, Cursor: reqCursor}}); err != ErrInvalidObservationRange {
			t.Fatalf("expected ErrInvalidObservationRange when passing request cursor to attempts, got %v", err)
		}
	})
}

func TestObservationReasoningEffortModelAndOutcomeFilters(t *testing.T) {
	testMaintenanceDatabases(t, func(t *testing.T, config Config) {
		ctx, store := maintenanceStore(t, config)
		now := time.Now().UTC().Truncate(time.Second)
		start := now.Add(-15 * time.Minute)

		records := []observation.Request{
			{
				ID:              "req-1",
				StartedAt:       start,
				CallerID:        1,
				Model:           "gpt-5",
				ReasoningEffort: "high",
				Stage:           "delivery",
				Delivery:        &observation.Delivery{Attempt: 2, State: "committed"},
				Attempts: []observation.Attempt{
					{StartedAt: start.Add(time.Second), UpstreamID: 1, CredentialID: 1, Native: "openai", Operation: "responses", WireModel: "gpt-5", ReasoningEffort: "high", Status: 429, State: "completed"},
					{StartedAt: start.Add(2 * time.Second), UpstreamID: 1, CredentialID: 1, Native: "openai", Operation: "responses", WireModel: "gpt-5", ReasoningEffort: "medium", Status: 200, State: "completed"},
				},
			},
			{
				ID:              "req-2",
				StartedAt:       start.Add(time.Minute),
				CallerID:        1,
				Model:           "gpt-5",
				ReasoningEffort: "high",
				Stage:           "attempt",
				Attempts: []observation.Attempt{
					{StartedAt: start.Add(time.Minute + time.Second), UpstreamID: 1, CredentialID: 1, Native: "openai", Operation: "responses", WireModel: "gpt-5", ReasoningEffort: "high", Status: 400, State: "completed"},
				},
			},
			{
				ID:              "req-3",
				StartedAt:       start.Add(2 * time.Minute),
				CallerID:        1,
				Model:           "claude-sonnet-4-5",
				ReasoningEffort: "budget:4096",
				Stage:           "canceled",
				Attempts: []observation.Attempt{
					{StartedAt: start.Add(2*time.Minute + time.Second), UpstreamID: 2, CredentialID: 2, Native: "anthropic", Operation: "messages", WireModel: "claude-sonnet-4-5", ReasoningEffort: "budget:4096", Canceled: true, State: "transport_failure"},
				},
			},
			{
				ID:              "req-4",
				StartedAt:       start.Add(3 * time.Minute),
				CallerID:        1,
				Model:           "gpt-5",
				ReasoningEffort: "high",
				Stage:           "delivery",
				Delivery:        &observation.Delivery{Attempt: 1, State: "committed"},
				Attempts: []observation.Attempt{
					{StartedAt: start.Add(3*time.Minute + time.Second), UpstreamID: 1, CredentialID: 1, Native: "openai", Operation: "responses", WireModel: "gpt-5", ReasoningEffort: "high", Status: 200, State: "completed"},
				},
			},
			{
				ID:              "req-5",
				StartedAt:       start.Add(4 * time.Minute),
				CallerID:        1,
				Model:           "gemini-2.5-pro",
				ReasoningEffort: "HIGH",
				Stage:           "routing",
				ErrorCode:       "no_target",
				ErrorStatus:     503,
			},
		}
		for _, rec := range records {
			raw, _ := json.Marshal(rec)
			if err := store.SaveObservation(ctx, rec.ID, rec.StartedAt, rec.CallerID, raw); err != nil {
				t.Fatal(err)
			}
		}

		// Request pagination with reasoning_effort="high" (req-4, req-2, req-1).
		page1, cur1, err := store.ObservationsPage(ctx, ObservationQuery{Limit: 2, ReasoningEffort: "high"})
		if err != nil || len(page1) != 2 || cur1 == "" {
			t.Fatalf("page1 len=%d cur=%q err=%v", len(page1), cur1, err)
		}
		page2, cur2, err := store.ObservationsPage(ctx, ObservationQuery{Limit: 2, ReasoningEffort: "high", Cursor: cur1})
		if err != nil || len(page2) != 1 || cur2 != "" {
			t.Fatalf("page2 len=%d cur=%q err=%v", len(page2), cur2, err)
		}

		// Request model + outcome filters.
		okRows, _, err := store.ObservationsPage(ctx, ObservationQuery{Limit: 10, Model: "gpt-5", Outcome: "ok"})
		if err != nil || len(okRows) != 2 {
			t.Fatalf("model=gpt-5 outcome=ok got %d err=%v", len(okRows), err)
		}
		failedRows, _, err := store.ObservationsPage(ctx, ObservationQuery{Limit: 10, Outcome: "failed"})
		if err != nil || len(failedRows) != 2 {
			t.Fatalf("outcome=failed got %d err=%v", len(failedRows), err)
		}
		canceledRows, _, err := store.ObservationsPage(ctx, ObservationQuery{Limit: 10, Outcome: "canceled"})
		if err != nil || len(canceledRows) != 1 {
			t.Fatalf("outcome=canceled got %d err=%v", len(canceledRows), err)
		}
		if _, _, err := store.ObservationsPage(ctx, ObservationQuery{Limit: 10, Outcome: "bogus"}); err != ErrInvalidObservationRange {
			t.Fatalf("expected ErrInvalidObservationRange for invalid request outcome, got %v", err)
		}

		// Request stats with model + reasoning_effort + outcome.
		reqStats, err := store.RequestObservationStats(ctx, ObservationQuery{Limit: 10, Model: "gpt-5", ReasoningEffort: "high", Outcome: "ok"}, "delivery")
		if err != nil || reqStats.Count != 2 {
			t.Fatalf("RequestObservationStats got count=%d err=%v", reqStats.Count, err)
		}
		if _, err := store.RequestObservationStats(ctx, ObservationQuery{Limit: 10, Outcome: "bogus"}, "delivery"); err != ErrInvalidObservationRange {
			t.Fatalf("expected ErrInvalidObservationRange for invalid stats outcome, got %v", err)
		}

		// Attempt filters: reasoning_effort="medium" matches rewritten attempt 2 of req-1.
		medAttempts, _, err := store.QueryAttemptsPage(ctx, AttemptQuery{ObservationQuery: ObservationQuery{Limit: 10}, ReasoningEffort: "medium"})
		if err != nil || len(medAttempts) != 1 || medAttempts[0].RequestID != "req-1" || medAttempts[0].Ordinal != 2 {
			t.Fatalf("medium attempts got %+v err=%v", medAttempts, err)
		}

		// Attempt outcome filters.
		failedAttempts, _, err := store.QueryAttemptsPage(ctx, AttemptQuery{ObservationQuery: ObservationQuery{Limit: 10}, Outcome: "failed"})
		if err != nil || len(failedAttempts) != 2 {
			t.Fatalf("failed attempts got %d err=%v", len(failedAttempts), err)
		}
		rlAttempts, _, err := store.QueryAttemptsPage(ctx, AttemptQuery{ObservationQuery: ObservationQuery{Limit: 10}, Outcome: "rate_limited"})
		if err != nil || len(rlAttempts) != 1 || rlAttempts[0].Status != 429 {
			t.Fatalf("rate_limited attempts got %+v err=%v", rlAttempts, err)
		}
		canceledAttempts, _, err := store.QueryAttemptsPage(ctx, AttemptQuery{ObservationQuery: ObservationQuery{Limit: 10}, Outcome: "canceled"})
		if err != nil || len(canceledAttempts) != 1 || !canceledAttempts[0].Canceled {
			t.Fatalf("canceled attempts got %+v err=%v", canceledAttempts, err)
		}
		if _, _, err := store.QueryAttemptsPage(ctx, AttemptQuery{ObservationQuery: ObservationQuery{Limit: 10}, Outcome: "bogus"}); err != ErrInvalidObservationRange {
			t.Fatalf("expected ErrInvalidObservationRange for invalid attempt outcome, got %v", err)
		}

		// Attempt stats group_by=reasoning_effort.
		_, breakdown, err := store.QueryAttemptStats(ctx, AttemptQuery{ObservationQuery: ObservationQuery{Limit: 10}, GroupBy: "reasoning_effort"})
		if err != nil || breakdown == nil || breakdown.GroupBy != "reasoning_effort" || len(breakdown.Items) != 3 {
			t.Fatalf("breakdown=%+v err=%v", breakdown, err)
		}
		if breakdown.Items[0].Key != "high" || breakdown.Items[0].Count != 3 {
			t.Fatalf("expected top group high=3, got %+v", breakdown.Items[0])
		}
	})
}

func TestObservationRequestProfileAndOperationFilters(t *testing.T) {
	testMaintenanceDatabases(t, func(t *testing.T, config Config) {
		ctx, store := maintenanceStore(t, config)
		now := time.Now().UTC().Truncate(time.Second)
		start := now.Add(-20 * time.Minute)

		usageOf := func(input string) *observation.Usage {
			return &observation.Usage{
				Counters:     map[string]observation.Counter{"input": {Value: input}},
				Completeness: "complete",
			}
		}

		records := []observation.Request{
			{
				ID:               "req-1",
				StartedAt:        start,
				CallerID:         1,
				RequestProfileID: 10,
				Operation:        "openai/responses",
				Model:            "gpt-5",
				Stage:            "delivery",
				Delivery:         &observation.Delivery{Attempt: 2, State: "committed"},
				Attempts: []observation.Attempt{
					{StartedAt: start.Add(time.Second), UpstreamID: 1, CredentialID: 1, Native: "openai", Operation: "responses", WireModel: "gpt-5", Status: 429, State: "completed", Usage: usageOf("5")},
					{StartedAt: start.Add(2 * time.Second), UpstreamID: 1, CredentialID: 1, Native: "openai", Operation: "responses", WireModel: "gpt-5", Status: 200, State: "completed", Usage: usageOf("10")},
				},
			},
			{
				ID:               "req-2",
				StartedAt:        start.Add(time.Minute),
				CallerID:         1,
				RequestProfileID: 10,
				Operation:        "openai/chat_completions",
				Model:            "gpt-5",
				Stage:            "delivery",
				Delivery:         &observation.Delivery{Attempt: 1, State: "committed"},
				Attempts: []observation.Attempt{
					{StartedAt: start.Add(time.Minute + time.Second), UpstreamID: 1, CredentialID: 1, Native: "openai", Operation: "chat_completions", WireModel: "gpt-5", Status: 200, State: "completed", Usage: usageOf("20")},
				},
			},
			{
				ID:               "req-3",
				StartedAt:        start.Add(2 * time.Minute),
				CallerID:         1,
				RequestProfileID: 20,
				Operation:        "openai/responses",
				Model:            "gpt-5",
				Stage:            "delivery",
				Delivery:         &observation.Delivery{Attempt: 1, State: "committed"},
				Attempts: []observation.Attempt{
					{StartedAt: start.Add(2*time.Minute + time.Second), UpstreamID: 1, CredentialID: 1, Native: "openai", Operation: "responses", WireModel: "gpt-5", Status: 200, State: "completed", Usage: usageOf("30")},
				},
			},
			{
				ID:               "req-4",
				StartedAt:        start.Add(3 * time.Minute),
				CallerID:         1,
				RequestProfileID: 10,
				Operation:        "openai/responses",
				Model:            "gpt-5",
				Stage:            "delivery",
				Delivery:         &observation.Delivery{Attempt: 1, State: "committed"},
				Attempts: []observation.Attempt{
					{StartedAt: start.Add(3*time.Minute + time.Second), UpstreamID: 1, CredentialID: 1, Native: "openai", Operation: "responses", WireModel: "gpt-5", Status: 200, State: "completed", Usage: usageOf("40")},
				},
			},
			{
				ID:               "req-5",
				StartedAt:        start.Add(4 * time.Minute),
				CallerID:         1,
				RequestProfileID: 10,
				Operation:        "openai/responses",
				Model:            "gpt-5",
				Stage:            "delivery",
				Delivery:         &observation.Delivery{Attempt: 1, State: "committed"},
				Attempts: []observation.Attempt{
					{StartedAt: start.Add(4*time.Minute + time.Second), UpstreamID: 1, CredentialID: 1, Native: "openai", Operation: "responses", WireModel: "gpt-5", Status: 200, State: "completed", Usage: usageOf("50")},
				},
			},
			{
				ID:        "req-6",
				StartedAt: start.Add(5 * time.Minute),
				CallerID:  1,
				Operation: "anthropic/messages",
				Model:     "claude-sonnet-4-5",
				Stage:     "delivery",
				Delivery:  &observation.Delivery{Attempt: 1, State: "committed"},
				Attempts: []observation.Attempt{
					{StartedAt: start.Add(5*time.Minute + time.Second), UpstreamID: 2, CredentialID: 2, Native: "anthropic", Operation: "messages", WireModel: "claude-sonnet-4-5", Status: 200, State: "completed", Usage: usageOf("60")},
				},
			},
		}
		for _, rec := range records {
			raw, _ := json.Marshal(rec)
			if err := store.SaveObservation(ctx, rec.ID, rec.StartedAt, rec.CallerID, raw); err != nil {
				t.Fatal(err)
			}
		}

		collectIDs := func(rows []json.RawMessage) []string {
			t.Helper()
			ids := make([]string, 0, len(rows))
			for _, raw := range rows {
				var rec struct {
					ID string `json:"id"`
				}
				if err := json.Unmarshal(raw, &rec); err != nil {
					t.Fatal(err)
				}
				ids = append(ids, rec.ID)
			}
			return ids
		}
		paginateAll := func(q ObservationQuery) []string {
			t.Helper()
			var all []string
			for page := 0; page < 10; page++ {
				rows, next, err := store.ObservationsPage(ctx, q)
				if err != nil {
					t.Fatalf("ObservationsPage(%+v) page %d: %v", q, page, err)
				}
				all = append(all, collectIDs(rows)...)
				if next == "" {
					break
				}
				q.Cursor = next
			}
			return all
		}
		groupInput := func(stats ObservationStats, semantics string) string {
			for _, g := range stats.Groups {
				if g.Semantics == semantics {
					return g.Counters["input"].Value
				}
			}
			return ""
		}

		// 1. Filter by RequestProfileID only (and paginate with limit=2).
		byProfile := paginateAll(ObservationQuery{Limit: 2, RequestProfileID: 10})
		wantByProfile := []string{"req-5", "req-4", "req-2", "req-1"}
		if strings.Join(byProfile, ",") != strings.Join(wantByProfile, ",") {
			t.Fatalf("request_profile_id=10 pagination got=%v want=%v", byProfile, wantByProfile)
		}

		// 2. Filter by Operation only (and paginate with limit=2).
		byOp := paginateAll(ObservationQuery{Limit: 2, Operation: "openai/responses"})
		wantByOp := []string{"req-5", "req-4", "req-3", "req-1"}
		if strings.Join(byOp, ",") != strings.Join(wantByOp, ",") {
			t.Fatalf("operation=openai/responses pagination got=%v want=%v", byOp, wantByOp)
		}

		// 3. Filter by RequestProfileID + Operation combined (and paginate with limit=2).
		page1, cur1, err := store.ObservationsPage(ctx, ObservationQuery{Limit: 2, RequestProfileID: 10, Operation: "openai/responses"})
		if err != nil || cur1 == "" || strings.Join(collectIDs(page1), ",") != "req-5,req-4" {
			t.Fatalf("combined page1 ids=%v cur=%q err=%v", collectIDs(page1), cur1, err)
		}
		page2, cur2, err := store.ObservationsPage(ctx, ObservationQuery{Limit: 2, RequestProfileID: 10, Operation: "openai/responses", Cursor: cur1})
		if err != nil || cur2 != "" || strings.Join(collectIDs(page2), ",") != "req-1" {
			t.Fatalf("combined page2 ids=%v cur=%q err=%v", collectIDs(page2), cur2, err)
		}

		// 4. Non-matching filters return empty slice and zero stats.
		emptyRows, emptyCur, err := store.ObservationsPage(ctx, ObservationQuery{Limit: 10, RequestProfileID: 999})
		if err != nil || len(emptyRows) != 0 || emptyCur != "" {
			t.Fatalf("non-matching profile rows=%d cur=%q err=%v", len(emptyRows), emptyCur, err)
		}
		emptyStats, err := store.RequestObservationStats(ctx, ObservationQuery{Limit: 10, Operation: "unknown/op"}, "delivery")
		if err != nil || emptyStats.Count != 0 {
			t.Fatalf("non-matching operation stats=%+v err=%v", emptyStats, err)
		}

		// 5. RequestObservationStats for RequestProfileID only, Operation only, and both combined across delivery & all views.
		for _, tc := range []struct {
			name        string
			filter      ObservationQuery
			view        string
			wantCount   int
			wantTotal   int
			wantOK      int
			want429     int
			wantInput   string
			wantGroupID string
		}{
			{
				name:        "profile_only_delivery",
				filter:      ObservationQuery{Limit: 10, RequestProfileID: 10},
				view:        "delivery",
				wantCount:   4,
				wantTotal:   4,
				wantOK:      4,
				want429:     0,
				wantInput:   "120",
				wantGroupID: "openai_generation",
			},
			{
				name:        "profile_only_all",
				filter:      ObservationQuery{Limit: 10, RequestProfileID: 10},
				view:        "all",
				wantCount:   4,
				wantTotal:   5,
				wantOK:      4,
				want429:     1,
				wantInput:   "125",
				wantGroupID: "openai_generation",
			},
			{
				name:        "operation_only_delivery",
				filter:      ObservationQuery{Limit: 10, Operation: "openai/responses"},
				view:        "delivery",
				wantCount:   4,
				wantTotal:   4,
				wantOK:      4,
				want429:     0,
				wantInput:   "130",
				wantGroupID: "openai_generation",
			},
			{
				name:        "operation_only_all",
				filter:      ObservationQuery{Limit: 10, Operation: "openai/responses"},
				view:        "all",
				wantCount:   4,
				wantTotal:   5,
				wantOK:      4,
				want429:     1,
				wantInput:   "135",
				wantGroupID: "openai_generation",
			},
			{
				name:        "combined_delivery",
				filter:      ObservationQuery{Limit: 10, RequestProfileID: 10, Operation: "openai/responses"},
				view:        "delivery",
				wantCount:   3,
				wantTotal:   3,
				wantOK:      3,
				want429:     0,
				wantInput:   "100",
				wantGroupID: "openai_generation",
			},
			{
				name:        "combined_all",
				filter:      ObservationQuery{Limit: 10, RequestProfileID: 10, Operation: "openai/responses"},
				view:        "all",
				wantCount:   3,
				wantTotal:   4,
				wantOK:      3,
				want429:     1,
				wantInput:   "105",
				wantGroupID: "openai_generation",
			},
			{
				name:        "anthropic_operation_only",
				filter:      ObservationQuery{Limit: 10, Operation: "anthropic/messages"},
				view:        "delivery",
				wantCount:   1,
				wantTotal:   1,
				wantOK:      1,
				want429:     0,
				wantInput:   "60",
				wantGroupID: "anthropic_generation",
			},
		} {
			stats, err := store.RequestObservationStats(ctx, tc.filter, tc.view)
			if err != nil {
				t.Fatalf("%s: unexpected error %v", tc.name, err)
			}
			if stats.Count != tc.wantCount || stats.Outcomes == nil ||
				stats.Outcomes.Total != tc.wantTotal ||
				stats.Outcomes.Success2xx != tc.wantOK ||
				stats.Outcomes.RateLimited429 != tc.want429 ||
				groupInput(stats, tc.wantGroupID) != tc.wantInput {
				t.Fatalf("%s: got count=%d outcomes=%+v input(%s)=%q (groups=%+v)",
					tc.name, stats.Count, stats.Outcomes, tc.wantGroupID, groupInput(stats, tc.wantGroupID), stats.Groups)
			}
		}
	})
}
