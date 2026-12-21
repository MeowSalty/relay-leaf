package database

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"testing"
	"time"

	"relay-leaf/backend/internal/observation"
)

func int64Ptr(v int64) *int64 { return &v }

func TestObservationRollupsAccumulationAnalyticsAndSemantics(t *testing.T) {
	testMaintenanceDatabases(t, func(t *testing.T, config Config) {
		ctx, store := maintenanceStore(t, config)
		now := time.Now().UTC().Truncate(time.Hour)
		// Place samples across two UTC hours that cross midnight in UTC+8 (+480):
		//   t1 = today 15:52 UTC -> 23:52 UTC+8 (Day 1 in UTC+8)
		//   t2 = today 16:07 UTC -> 00:07 UTC+8 (Day 2 in UTC+8)
		// Anchor relative to `now` so both are within 48h (5m rollup TTL) and 7d (main TTL).
		dayAnchor := now.Add(-24 * time.Hour).Truncate(24 * time.Hour)
		t1 := dayAnchor.Add(15*time.Hour + 52*time.Minute)
		t2 := dayAnchor.Add(16*time.Hour + 7*time.Minute)
		t3 := t2.Add(2 * time.Minute) // same 5m bucket as t2 (16:05)

		// Request 1 (t1): OpenAI generation, first-try ok, SSE streaming with TTFT & output tokens.
		req1 := observation.Request{
			ID:               "rollup-r1",
			StartedAt:        t1,
			FinishedAt:       t1.Add(1200 * time.Millisecond),
			CallerID:         11,
			RequestProfileID: 101,
			Operation:        "openai/responses",
			Model:            "gpt-5",
			ReasoningEffort:  "high",
			Stage:            "delivery",
			Delivery:         &observation.Delivery{Attempt: 1, State: "committed"},
			Attempts: []observation.Attempt{{
				StartedAt:       t1.Add(10 * time.Millisecond),
				FinishedAt:      t1.Add(1110 * time.Millisecond), // duration = 1100ms
				UpstreamID:      201,
				CredentialID:    301,
				Native:          "openai",
				Operation:       "responses",
				WireModel:       "gpt-5-wire",
				ReasoningEffort: "high",
				Status:          200,
				State:           "completed",
				ResponseMode:    "sse",
				TTFBMs:          int64Ptr(80),
				TTFTMs:          int64Ptr(100), // genMs = 1100 - 100 = 1000ms
				Usage: &observation.Usage{
					Source:       "usage",
					Role:         "generation",
					Completeness: "complete",
					Counters: map[string]observation.Counter{
						"input":  {Value: "100", Source: "usage"},
						"output": {Value: "50", Source: "usage"}, // 50 tokens / 1.0s = 50 tok/s
						"total":  {Value: "150", Source: "usage"},
					},
				},
			}},
		}

		// Request 2 (t2): Retried and recovered on attempt 2 (Anthropic messages).
		// Attempt 1 fails with 429 + upstream error code + transport detail; Attempt 2 succeeds SSE.
		req2 := observation.Request{
			ID:               "rollup-r2",
			StartedAt:        t2,
			FinishedAt:       t2.Add(2500 * time.Millisecond),
			CallerID:         11,
			RequestProfileID: 101,
			Operation:        "anthropic/messages",
			Model:            "claude-sonnet",
			ReasoningEffort:  "medium",
			Stage:            "delivery",
			Delivery:         &observation.Delivery{Attempt: 2, State: "committed"},
			Diagnostics: []observation.Diagnostic{
				{Source: "policy", Category: "policy_retry_override", At: t2},
				{Source: "upstream", Category: "upstream_error", At: t2}, // must NOT be counted as kind="policy"
			},
			Attempts: []observation.Attempt{
				{
					StartedAt:         t2.Add(5 * time.Millisecond),
					FinishedAt:        t2.Add(305 * time.Millisecond), // duration = 300ms
					UpstreamID:        202,
					CredentialID:      302,
					Native:            "anthropic",
					Operation:         "messages",
					WireModel:         "claude-wire",
					ReasoningEffort:   "medium",
					Status:            429,
					State:             "failed",
					ResponseMode:      "non_stream",
					TTFBMs:            int64Ptr(120),
					UpstreamErrorCode: "rate_limit_error",
				},
				{
					StartedAt:       t2.Add(500 * time.Millisecond),
					FinishedAt:      t2.Add(2500 * time.Millisecond), // duration = 2000ms
					UpstreamID:      201,
					CredentialID:    301,
					Native:          "anthropic",
					Operation:       "messages",
					WireModel:       "claude-wire",
					ReasoningEffort: "medium",
					Status:          200,
					State:           "completed",
					ResponseMode:    "sse",
					TTFBMs:          int64Ptr(200),
					// No TTFT -> falls back to durationMs=2000ms for genMs.
					Usage: &observation.Usage{
						Source:       "usage",
						Role:         "generation",
						Completeness: "complete",
						Counters: map[string]observation.Counter{
							"input":  {Value: "200", Source: "usage"},
							"output": {Value: "100", Source: "usage"}, // 100 tokens / 2.0s = 50 tok/s
						},
					},
				},
			},
		}

		// Request 3 (t3, same 5m bucket as t2): Gateway failure + transport error attempt (caller 12).
		req3 := observation.Request{
			ID:               "rollup-r3",
			StartedAt:        t3,
			FinishedAt:       t3.Add(600 * time.Millisecond),
			CallerID:         12,
			RequestProfileID: 102,
			Operation:        "openai/responses",
			Model:            "gpt-5",
			Stage:            "delivery",
			ErrorCode:        "upstream_unavailable",
			ErrorStatus:      503,
			Attempts: []observation.Attempt{{
				StartedAt:            t3,
				FinishedAt:           t3.Add(500 * time.Millisecond),
				UpstreamID:           202,
				CredentialID:         302,
				Native:               "openai",
				Operation:            "responses",
				WireModel:            "gpt-5-wire",
				State:                "transport_failure",
				TransportError:       "timeout",
				TransportErrorDetail: "first_byte_timeout",
			}},
		}

		// Request 4 (t3): Canceled request with unclassified attempt.
		req4 := observation.Request{
			ID:               "rollup-r4",
			StartedAt:        t3.Add(10 * time.Second),
			FinishedAt:       t3.Add(10*time.Second + 150*time.Millisecond),
			CallerID:         12,
			RequestProfileID: 102,
			Operation:        "custom/unknown",
			Model:            "gpt-5",
			Stage:            "canceled",
			Attempts: []observation.Attempt{{
				StartedAt:    t3.Add(10 * time.Second),
				FinishedAt:   t3.Add(10*time.Second + 150*time.Millisecond),
				UpstreamID:   201,
				CredentialID: 301,
				WireModel:    "gpt-5-wire",
				Canceled:     true,
				State:        "canceled",
			}},
		}

		save := func(reqs ...observation.Request) {
			t.Helper()
			records := make([]ObservationRecord, 0, len(reqs))
			for _, r := range reqs {
				raw, err := json.Marshal(r)
				if err != nil {
					t.Fatal(err)
				}
				records = append(records, ObservationRecord{
					ID:        r.ID,
					StartedAt: r.StartedAt,
					CallerID:  r.CallerID,
					Detail:    raw,
				})
			}
			if err := store.SaveObservations(ctx, records); err != nil {
				t.Fatalf("SaveObservations failed: %v", err)
			}
		}

		// Split across two SaveObservations calls to verify cross-batch upsert merging in the same bucket.
		save(req1, req2)
		save(req3, req4)

		// 1. Query 5m resolution (span <= 6h -> auto selects 5m/5m).
		res5m, err := store.queryObservationAnalyticsAt(ctx, ObservationAnalyticsQuery{
			Since:       t1.Add(-5 * time.Minute),
			Until:       t3.Add(5 * time.Minute),
			SeriesStep:  "auto",
			BreakdownBy: "caller",
		}, now)
		if err != nil {
			t.Fatalf("QueryObservationAnalytics(5m) failed: %v", err)
		}
		if res5m.Resolution != "5m" || res5m.SeriesStep != "5m" || res5m.LatencyMode != "histogram_estimated" || res5m.LatencyCapMs != 3600000 {
			t.Fatalf("unexpected resolution metadata: %+v", res5m)
		}

		// Request summary assertions.
		rs := res5m.Summary.Requests
		if rs.Total != 4 || rs.Ok != 2 || rs.Failed != 1 || rs.Canceled != 1 ||
			rs.FirstTryOk != 1 || rs.RetriedRequests != 1 || rs.RetryRecovered != 1 ||
			rs.TotalAttempts != 5 || rs.Unclassified != 2 {
			t.Fatalf("unexpected request summary: %+v", rs)
		}
		// Exact mean request duration: (1200 + 2500 + 600 + 150) / 4 = 1112.5 -> 1113ms.
		if rs.Duration.Samples != 4 || rs.Duration.AvgMs == nil || *rs.Duration.AvgMs != 1113 ||
			rs.Duration.P50Ms == nil || rs.Duration.P95Ms == nil {
			t.Fatalf("unexpected request duration stats: %+v", rs.Duration)
		}
		// 12-semantics isolation: openai_generation and anthropic_generation must stay separate.
		if len(rs.Groups) != 2 || rs.Groups[0].Semantics != "anthropic_generation" || rs.Groups[1].Semantics != "openai_generation" {
			t.Fatalf("expected isolated anthropic_generation & openai_generation groups, got %+v", rs.Groups)
		}
		if rs.Groups[0].Counters["input"].Value != "200" || rs.Groups[0].Counters["output"].Value != "100" {
			t.Fatalf("unexpected anthropic group counters: %+v", rs.Groups[0])
		}
		if rs.Groups[1].Counters["input"].Value != "100" || rs.Groups[1].Counters["output"].Value != "50" {
			t.Fatalf("unexpected openai group counters: %+v", rs.Groups[1])
		}

		// Attempt summary assertions.
		as := res5m.Summary.Attempts
		if as.Total != 5 || as.Outcomes.Total != 5 || as.Outcomes.Success2xx != 2 ||
			as.Outcomes.RateLimited429 != 1 || as.Outcomes.ServerOrTransport != 1 || as.Outcomes.Canceled != 1 ||
			as.Unclassified != 1 {
			t.Fatalf("unexpected attempt summary: %+v", as)
		}
		// Stream output rate: (50 + 100) tokens / (1000 + 2000) ms = 50.0 tok/s.
		if as.StreamOutputTokens != 150 || as.StreamGenMs != 3000 || as.TokensPerSec == nil || math.Abs(*as.TokensPerSec-50.0) > 0.01 {
			t.Fatalf("unexpected stream rate: tokens=%d genMs=%d tps=%v", as.StreamOutputTokens, as.StreamGenMs, as.TokensPerSec)
		}
		// Attempt latency exact means:
		//   TTFB: (80 + 120 + 200) / 3 = 133.33 -> 133ms (3 samples)
		//   TTFT: 100 / 1 = 100ms (1 sample)
		//   Duration: (1100 + 300 + 2000 + 500 + 150) / 5 = 810ms (5 samples)
		if as.Latency.TTFBSamples != 3 || as.Latency.TTFBAvgMs == nil || *as.Latency.TTFBAvgMs != 133 ||
			as.Latency.TTFTSamples != 1 || as.Latency.TTFTAvgMs == nil || *as.Latency.TTFTAvgMs != 100 ||
			as.Latency.DurationSamples != 5 || as.Latency.DurationAvgMs == nil || *as.Latency.DurationAvgMs != 810 {
			t.Fatalf("unexpected attempt latency stats: %+v", as.Latency)
		}

		// Caller breakdown merges request-level metrics AND attempt-level latency/outcomes/tps!
		if res5m.Breakdown.Dimension != "caller" || res5m.Breakdown.Scope != "request" || len(res5m.Breakdown.Items) != 2 {
			t.Fatalf("unexpected caller breakdown: %+v", res5m.Breakdown)
		}
		// Both caller 11 and caller 12 have count=2 -> tie-break by key asc ("11" before "12").
		c11 := res5m.Breakdown.Items[0]
		if c11.Key != "11" || c11.Count != 2 || c11.FirstTryOk != 1 || c11.RetriedRequests != 1 || c11.RetryRecovered != 1 ||
			c11.AttemptCount != 3 || c11.Outcomes == nil || c11.Outcomes.Success2xx != 2 || c11.Outcomes.RateLimited429 != 1 ||
			c11.Latency == nil || c11.Latency.TTFBSamples != 3 || c11.TokensPerSec == nil || math.Abs(*c11.TokensPerSec-50.0) > 0.01 {
			t.Fatalf("unexpected caller 11 merged breakdown: %+v", c11)
		}

		// 4 error kinds assertions.
		if res5m.Errors.Total != 4 ||
			res5m.Errors.ByKind.Gateway != 1 ||
			res5m.Errors.ByKind.Upstream != 1 ||
			res5m.Errors.ByKind.Transport != 1 ||
			res5m.Errors.ByKind.Policy != 1 {
			t.Fatalf("unexpected error summary: %+v", res5m.Errors)
		}

		// 2. Verify tz_offset_min=+480 local day grouping splits t1 (15:52 UTC = 23:52 CST) and t2/t3 (16:07 UTC = 00:07 CST next day)!
		resDay, err := store.queryObservationAnalyticsAt(ctx, ObservationAnalyticsQuery{
			Since:       t1.Add(-time.Hour),
			Until:       t3.Add(time.Hour),
			SeriesStep:  "day",
			TZOffsetMin: 480,
		}, now)
		if err != nil {
			t.Fatalf("QueryObservationAnalytics(day +480) failed: %v", err)
		}
		if resDay.Resolution != "1h" || resDay.SeriesStep != "day" || resDay.TZOffsetMin != 480 || resDay.LatencyCapMs != 3600000 {
			t.Fatalf("unexpected day metadata: %+v", resDay)
		}
		if len(resDay.Series) != 2 {
			t.Fatalf("expected 2 local UTC+8 days, got %d: %+v", len(resDay.Series), resDay.Series)
		}
		if resDay.Series[0].Requests.Total != 1 || resDay.Series[1].Requests.Total != 3 {
			t.Fatalf("expected day1=1 req and day2=3 reqs under UTC+8, got day1=%d day2=%d",
				resDay.Series[0].Requests.Total, resDay.Series[1].Requests.Total)
		}
		wantDay2Start := dayAnchor.Add(16 * time.Hour) // 00:00 UTC+8 = 16:00 UTC
		if !resDay.Series[1].Start.Equal(wantDay2Start) || !resDay.Series[1].End.Equal(wantDay2Start.Add(24*time.Hour)) {
			t.Fatalf("unexpected day2 boundaries: start=%v end=%v want start=%v", resDay.Series[1].Start, resDay.Series[1].End, wantDay2Start)
		}

		// 3. StorageOverview reports attempt_observations_total and all 3 rollup table row counts.
		overview, err := store.StorageOverview(ctx, now)
		if err != nil {
			t.Fatalf("StorageOverview failed: %v", err)
		}
		if overview.Tables.ObservationsTotal != 4 ||
			overview.Tables.AttemptObservationsTotal != 5 ||
			overview.Tables.RollupRequestRows == 0 ||
			overview.Tables.RollupAttemptRows == 0 ||
			overview.Tables.RollupErrorRows == 0 {
			t.Fatalf("unexpected StorageOverview rollup counts: %+v", overview.Tables)
		}
	})
}

func TestObservationRollupClearTrimAndMonotonicCutoffs(t *testing.T) {
	testMaintenanceDatabases(t, func(t *testing.T, config Config) {
		ctx, store := maintenanceStore(t, config)
		now := time.Now().UTC().Truncate(time.Hour)
		tOld := now.Add(-3 * time.Hour).Add(12 * time.Minute) // bucket5m=-02:50, bucket1h=-03:00
		tMid := now.Add(-2 * time.Hour).Add(17 * time.Minute) // bucket5m=-01:45, bucket1h=-02:00
		tNew := now.Add(-30 * time.Minute)                    // bucket5m=-00:30, bucket1h=-01:00

		saveSimple := func(id string, ts time.Time) {
			t.Helper()
			rec := observation.Request{
				ID:        id,
				StartedAt: ts,
				CallerID:  1,
				Model:     "m1",
				Stage:     "delivery",
				ErrorCode: "err_code",
				Delivery:  &observation.Delivery{Attempt: 1, State: "committed"},
				Attempts: []observation.Attempt{{
					StartedAt:    ts,
					FinishedAt:   ts.Add(100 * time.Millisecond),
					UpstreamID:   1,
					CredentialID: 1,
					Native:       "openai",
					Operation:    "responses",
					WireModel:    "m1",
					Status:       200,
					State:        "completed",
				}},
			}
			raw, _ := json.Marshal(rec)
			if err := store.SaveObservation(ctx, id, ts, 1, raw); err != nil {
				t.Fatalf("SaveObservation(%s) failed: %v", id, err)
			}
		}

		saveSimple("r-old", tOld)
		saveSimple("r-mid", tMid)
		saveSimple("r-new", tNew)

		// 1. scope:"text" + include_rollups:true must be rejected.
		if _, err := store.ClearObservationsWithOptions(ctx, ClearObservationsOptions{
			Scope:          "text",
			Until:          tOld,
			IncludeRollups: true,
		}); err != ErrInvalidObservationRange {
			t.Fatalf("expected ErrInvalidObservationRange for text+include_rollups, got %v", err)
		}

		// 2. scope:"main" with include_rollups:false clears main rows up to tOld, keeping rollups intact!
		if physical, err := store.ClearObservationsWithOptions(ctx, ClearObservationsOptions{
			Scope:          "main",
			Until:          tOld,
			IncludeRollups: false,
		}); err != nil || !physical {
			t.Fatalf("clear main (include_rollups=false): physical=%v err=%v", physical, err)
		}
		mainRows, err := store.Observations(ctx, ObservationQuery{Limit: 10})
		if err != nil || len(mainRows) != 2 {
			t.Fatalf("expected 2 main observations after clearing tOld, got %d err=%v", len(mainRows), err)
		}
		analytics, err := store.queryObservationAnalyticsAt(ctx, ObservationAnalyticsQuery{
			Since:      tOld.Add(-time.Hour),
			Until:      now,
			SeriesStep: "5m",
		}, now)
		if err != nil || analytics.Summary.Requests.Total != 3 {
			t.Fatalf("expected rollups preserved (3) after main clear without include_rollups, got %+v err=%v", analytics.Summary.Requests, err)
		}

		// 3. scope:"rollup" up to tOld.Add(2*time.Minute) aligns down to bucket boundary covering tOld:
		//    5m bucket = tOld.Truncate(5m) -> deletes tOld 5m bucket;
		//    1h bucket = tOld.Truncate(1h) -> deletes tOld 1h bucket;
		//    main detail rows remain untouched (still 2).
		if physical, err := store.ClearObservationsWithOptions(ctx, ClearObservationsOptions{
			Scope: "rollup",
			Until: tOld.Add(2 * time.Minute),
		}); err != nil || !physical {
			t.Fatalf("clear rollup: physical=%v err=%v", physical, err)
		}
		analytics5m, err := store.queryObservationAnalyticsAt(ctx, ObservationAnalyticsQuery{
			Since:      tOld.Add(-time.Hour),
			Until:      now,
			SeriesStep: "5m",
		}, now)
		if err != nil || analytics5m.Summary.Requests.Total != 2 {
			t.Fatalf("expected 2 requests in 5m rollup after rollup clear, got %d err=%v", analytics5m.Summary.Requests.Total, err)
		}
		// Late write into the already-cleared rollup bucket MUST NOT resurrect it!
		saveSimple("r-old-late", tOld.Add(time.Minute))
		analytics5mAfterLate, err := store.queryObservationAnalyticsAt(ctx, ObservationAnalyticsQuery{
			Since:      tOld.Add(-time.Hour),
			Until:      now,
			SeriesStep: "5m",
		}, now)
		if err != nil || analytics5mAfterLate.Summary.Requests.Total != 2 {
			t.Fatalf("late write resurrected cleared rollup bucket: got %d", analytics5mAfterLate.Summary.Requests.Total)
		}

		// 4. scope:"main" with include_rollups:true up to tMid clears BOTH main and rollup up to tMid!
		if physical, err := store.ClearObservationsWithOptions(ctx, ClearObservationsOptions{
			Scope:          "main",
			Until:          tMid,
			IncludeRollups: true,
		}); err != nil || !physical {
			t.Fatalf("clear main + include_rollups=true: physical=%v err=%v", physical, err)
		}
		mainRows, err = store.Observations(ctx, ObservationQuery{Limit: 10})
		if err != nil || len(mainRows) != 1 {
			t.Fatalf("expected 1 main observation after clearing tMid, got %d err=%v", len(mainRows), err)
		}
		analytics1h, err := store.queryObservationAnalyticsAt(ctx, ObservationAnalyticsQuery{
			Since:      tOld.Add(-time.Hour),
			Until:      now,
			SeriesStep: "1h",
		}, now)
		if err != nil || analytics1h.Summary.Requests.Total != 1 {
			t.Fatalf("expected 1 request in 1h rollup after main+rollup clear, got %d err=%v", analytics1h.Summary.Requests.Total, err)
		}

		// 5. Shorten Rollup5m TTL via SystemSettings -> advances rollup_5m_until monotonically, lengthening does NOT resurrect.
		edit, err := store.GetSystemSettingsForEdit(ctx)
		if err != nil {
			t.Fatal(err)
		}
		obs := edit.Item.Observation
		obs.Rollup5mTTLSec = 3600 // 1h
		edit, err = store.UpdateSystemSettings(ctx, SystemSettingsPatch{
			Observation: &FieldEdit[ObservationSettings]{Baseline: edit.Marks.Observation, Value: obs},
		}, nil, now.Add(2*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if edit.RetentionState.Rollup5mUntil == nil {
			t.Fatal("expected rollup_5m_until to advance when rollup_5m_ttl_sec shortened")
		}
		if err := store.TrimObservations(ctx, now.Add(2*time.Hour)); err != nil {
			t.Fatalf("TrimObservations failed: %v", err)
		}
		// After trimming with now+2h and Rollup5m=1h, tNew (now-30m) is expired in 5m rollup.
		analyticsTrimmed, err := store.queryObservationAnalyticsAt(ctx, ObservationAnalyticsQuery{
			Since:      tOld.Add(-time.Hour),
			Until:      now.Add(2 * time.Hour),
			SeriesStep: "5m",
		}, now.Add(2*time.Hour))
		if err != nil || analyticsTrimmed.Summary.Requests.Total != 0 {
			t.Fatalf("expected 0 in 5m rollup after TrimObservations, got %d err=%v", analyticsTrimmed.Summary.Requests.Total, err)
		}
		// Lengthening Rollup5m back to 48h must NOT resurrect trimmed/truncated buckets.
		obs.Rollup5mTTLSec = 172800
		if _, err := store.UpdateSystemSettings(ctx, SystemSettingsPatch{
			Observation: &FieldEdit[ObservationSettings]{Baseline: edit.Marks.Observation, Value: obs},
		}, nil, now.Add(2*time.Hour)); err != nil {
			t.Fatal(err)
		}
		analyticsReopened, err := store.queryObservationAnalyticsAt(ctx, ObservationAnalyticsQuery{
			Since:      tOld.Add(-time.Hour),
			Until:      now.Add(2 * time.Hour),
			SeriesStep: "5m",
		}, now.Add(2*time.Hour))
		if err != nil || analyticsReopened.Summary.Requests.Total != 0 {
			t.Fatalf("lengthening Rollup5m resurrected trimmed buckets: got %d", analyticsReopened.Summary.Requests.Total)
		}
	})
}

func TestObservationRollupBreakdownSeriesAndDualScope(t *testing.T) {
	testMaintenanceDatabases(t, func(t *testing.T, config Config) {
		ctx, store := maintenanceStore(t, config)
		now := time.Now().UTC().Truncate(time.Hour)

		saveReqs := func(reqs ...observation.Request) {
			t.Helper()
			records := make([]ObservationRecord, 0, len(reqs))
			for _, r := range reqs {
				raw, err := json.Marshal(r)
				if err != nil {
					t.Fatal(err)
				}
				records = append(records, ObservationRecord{
					ID:        r.ID,
					StartedAt: r.StartedAt,
					CallerID:  r.CallerID,
					Detail:    raw,
				})
			}
			if err := store.SaveObservations(ctx, records); err != nil {
				t.Fatalf("SaveObservations failed: %v", err)
			}
		}

		// =========================================================================
		// Window 1: reasoning_effort dual-scope merge & attempt-only filter scoping
		// =========================================================================
		tA := now.Add(-2*time.Hour - 40*time.Minute)
		tB := now.Add(-2*time.Hour - 30*time.Minute)

		// re-1: Caller 11, reasoning_effort="high", retried (429 on upstream 202 -> 200 SSE on upstream 201).
		re1 := observation.Request{
			ID:               "ds-re1",
			StartedAt:        tA,
			FinishedAt:       tA.Add(1600 * time.Millisecond),
			CallerID:         11,
			RequestProfileID: 101,
			Operation:        "openai/responses",
			Model:            "gpt-5",
			ReasoningEffort:  "high",
			Stage:            "delivery",
			Delivery:         &observation.Delivery{Attempt: 2, State: "committed"},
			Attempts: []observation.Attempt{
				{
					StartedAt:         tA,
					FinishedAt:        tA.Add(300 * time.Millisecond),
					UpstreamID:        202,
					CredentialID:      302,
					Native:            "openai",
					Operation:         "responses",
					WireModel:         "gpt-5-w",
					ReasoningEffort:   "high",
					Status:            429,
					State:             "failed",
					ResponseMode:      "non_stream",
					TTFBMs:            int64Ptr(120),
					UpstreamErrorCode: "rate_limit_error",
				},
				{
					StartedAt:       tA.Add(500 * time.Millisecond),
					FinishedAt:      tA.Add(1600 * time.Millisecond), // dur=1100ms, ttft=100ms -> genMs=1000ms
					UpstreamID:      201,
					CredentialID:    301,
					Native:          "openai",
					Operation:       "responses",
					WireModel:       "gpt-5-w",
					ReasoningEffort: "high",
					Status:          200,
					State:           "completed",
					ResponseMode:    "sse",
					TTFBMs:          int64Ptr(80),
					TTFTMs:          int64Ptr(100),
					Usage: &observation.Usage{
						Source:       "usage",
						Role:         "generation",
						Completeness: "complete",
						Counters: map[string]observation.Counter{
							"input":  {Value: "100", Source: "usage"},
							"output": {Value: "60", Source: "usage"},
						},
					},
				},
			},
		}

		// re-2: Caller 11, reasoning_effort="high", first-try ok SSE on upstream 201.
		re2 := observation.Request{
			ID:               "ds-re2",
			StartedAt:        tB,
			FinishedAt:       tB.Add(2100 * time.Millisecond),
			CallerID:         11,
			RequestProfileID: 101,
			Operation:        "openai/responses",
			Model:            "gpt-5",
			ReasoningEffort:  "high",
			Stage:            "delivery",
			Delivery:         &observation.Delivery{Attempt: 1, State: "committed"},
			Attempts: []observation.Attempt{{
				StartedAt:       tB,
				FinishedAt:      tB.Add(2100 * time.Millisecond), // dur=2100ms, ttft=100ms -> genMs=2000ms
				UpstreamID:      201,
				CredentialID:    301,
				Native:          "openai",
				Operation:       "responses",
				WireModel:       "gpt-5-w",
				ReasoningEffort: "high",
				Status:          200,
				State:           "completed",
				ResponseMode:    "sse",
				TTFBMs:          int64Ptr(60),
				TTFTMs:          int64Ptr(100),
				Usage: &observation.Usage{
					Source:       "usage",
					Role:         "generation",
					Completeness: "complete",
					Counters: map[string]observation.Counter{
						"input":  {Value: "200", Source: "usage"},
						"output": {Value: "120", Source: "usage"}, // total high stream: 180 / 3.0s = 60 tok/s
					},
				},
			}},
		}

		// re-3: Caller 12, reasoning_effort="low", failed on upstream 202 (no Delivery, attempt reported usage -> tests rs.Groups fallback to as.Groups).
		re3 := observation.Request{
			ID:               "ds-re3",
			StartedAt:        tB.Add(10 * time.Second),
			FinishedAt:       tB.Add(10*time.Second + 500*time.Millisecond),
			CallerID:         12,
			RequestProfileID: 102,
			Operation:        "anthropic/messages",
			Model:            "claude-sonnet",
			ReasoningEffort:  "low",
			Stage:            "delivery",
			ErrorCode:        "upstream_error",
			ErrorStatus:      500,
			Attempts: []observation.Attempt{{
				StartedAt:       tB.Add(10 * time.Second),
				FinishedAt:      tB.Add(10*time.Second + 500*time.Millisecond),
				UpstreamID:      202,
				CredentialID:    302,
				Native:          "anthropic",
				Operation:       "messages",
				WireModel:       "claude-w",
				ReasoningEffort: "low",
				Status:          500,
				State:           "failed",
				ResponseMode:    "non_stream",
				TTFBMs:          int64Ptr(150),
				Usage: &observation.Usage{
					Source:       "usage",
					Role:         "generation",
					Completeness: "complete",
					Counters: map[string]observation.Counter{
						"input":  {Value: "40", Source: "usage"},
						"output": {Value: "10", Source: "usage"},
					},
				},
			}},
		}

		saveReqs(re1, re2, re3)

		// 1a. reasoning_effort ranking merges request-side AND attempt-side metrics.
		reRes, err := store.queryObservationAnalyticsAt(ctx, ObservationAnalyticsQuery{
			Since:       tA.Add(-5 * time.Minute),
			Until:       tB.Add(5 * time.Minute),
			SeriesStep:  "5m",
			BreakdownBy: "reasoning_effort",
		}, now)
		if err != nil {
			t.Fatalf("QueryObservationAnalytics(reasoning_effort) failed: %v", err)
		}
		if reRes.Breakdown.Dimension != "reasoning_effort" || reRes.Breakdown.Scope != "request" || len(reRes.Breakdown.Items) != 2 {
			t.Fatalf("unexpected reasoning_effort breakdown: %+v", reRes.Breakdown)
		}
		if reRes.BreakdownSeries.Dimension != "reasoning_effort" || reRes.BreakdownSeries.Scope != "request" {
			t.Fatalf("unexpected reasoning_effort breakdown_series header: %+v", reRes.BreakdownSeries)
		}
		highItem := reRes.Breakdown.Items[0]
		if highItem.Key != "high" || highItem.Count != 2 || highItem.Ok != 2 || highItem.FirstTryOk != 1 ||
			highItem.RetriedRequests != 1 || highItem.RetryRecovered != 1 || highItem.TotalAttempts != 3 ||
			highItem.Duration == nil || highItem.Duration.Samples != 2 ||
			highItem.AttemptCount != 3 ||
			highItem.Outcomes == nil || highItem.Outcomes.Total != 3 || highItem.Outcomes.Success2xx != 2 || highItem.Outcomes.RateLimited429 != 1 ||
			highItem.Latency == nil || highItem.Latency.TTFBSamples != 3 || highItem.Latency.TTFTSamples != 2 || highItem.Latency.DurationSamples != 3 ||
			highItem.StreamOutputTokens != 180 || highItem.StreamGenMs != 3000 ||
			highItem.TokensPerSec == nil || math.Abs(*highItem.TokensPerSec-60.0) > 0.01 {
			t.Fatalf("unexpected merged reasoning_effort=high breakdown item: %+v", highItem)
		}
		if len(highItem.Groups) != 1 || highItem.Groups[0].Semantics != "openai_generation" || highItem.Groups[0].Counters["input"].Value != "300" {
			t.Fatalf("unexpected high item groups: %+v", highItem.Groups)
		}
		lowItem := reRes.Breakdown.Items[1]
		if lowItem.Key != "low" || lowItem.Count != 1 || lowItem.Failed != 1 || lowItem.AttemptCount != 1 ||
			lowItem.Outcomes == nil || lowItem.Outcomes.ServerOrTransport != 1 ||
			lowItem.Latency == nil || lowItem.Latency.TTFBSamples != 1 {
			t.Fatalf("unexpected merged reasoning_effort=low breakdown item: %+v", lowItem)
		}
		// Fallback to attempt-side groups when request-side groups are empty.
		if len(lowItem.Groups) != 1 || lowItem.Groups[0].Semantics != "anthropic_generation" || lowItem.Groups[0].Counters["input"].Value != "40" {
			t.Fatalf("expected low item to fall back to attempt groups, got: %+v", lowItem.Groups)
		}

		// 1b. Attempt-only filter (UpstreamID=201) switches caller & reasoning_effort to scope="attempt" and excludes upstream-202-only entries.
		for _, tc := range []struct {
			dim     string
			wantKey string
		}{
			{dim: "caller", wantKey: "11"},
			{dim: "reasoning_effort", wantKey: "high"},
		} {
			attOnly, err := store.queryObservationAnalyticsAt(ctx, ObservationAnalyticsQuery{
				Since:       tA.Add(-5 * time.Minute),
				Until:       tB.Add(5 * time.Minute),
				SeriesStep:  "5m",
				UpstreamID:  201,
				BreakdownBy: tc.dim,
			}, now)
			if err != nil {
				t.Fatalf("QueryObservationAnalytics(upstream=201, dim=%s) failed: %v", tc.dim, err)
			}
			if attOnly.Breakdown.Scope != "attempt" || attOnly.BreakdownSeries.Scope != "attempt" {
				t.Fatalf("dim=%s: expected attempt scope, got breakdown=%q series=%q",
					tc.dim, attOnly.Breakdown.Scope, attOnly.BreakdownSeries.Scope)
			}
			if len(attOnly.Breakdown.Items) != 1 || attOnly.Breakdown.Items[0].Key != tc.wantKey ||
				attOnly.Breakdown.Items[0].Count != 2 || attOnly.Breakdown.Items[0].AttemptCount != 2 {
				t.Fatalf("dim=%s: expected only upstream-201 key %q with count=2, got %+v", tc.dim, tc.wantKey, attOnly.Breakdown.Items)
			}
			if !slices.Equal(attOnly.BreakdownSeries.TopKeys, []string{tc.wantKey}) || attOnly.BreakdownSeries.HasOther {
				t.Fatalf("dim=%s: unexpected breakdown_series top_keys/has_other: %+v", tc.dim, attOnly.BreakdownSeries)
			}
			if len(attOnly.BreakdownSeries.Points) != len(attOnly.Series) {
				t.Fatalf("dim=%s: points length %d != series length %d", tc.dim, len(attOnly.BreakdownSeries.Points), len(attOnly.Series))
			}
			var seriesSum int64
			for i, pt := range attOnly.BreakdownSeries.Points {
				sp := attOnly.Series[i]
				if !pt.Start.Equal(sp.Start) || !pt.End.Equal(sp.End) {
					t.Fatalf("dim=%s slot %d boundary mismatch", tc.dim, i)
				}
				var ptCount int64
				for _, b := range pt.Items {
					ptCount += b.Count
				}
				if pt.Other != nil {
					ptCount += pt.Other.Count
				}
				if ptCount != sp.Attempts.Total {
					t.Fatalf("dim=%s slot %d count=%d != attempts.total=%d", tc.dim, i, ptCount, sp.Attempts.Total)
				}
				seriesSum += ptCount
			}
			if seriesSum != 2 {
				t.Fatalf("dim=%s: expected total 2 attempts across points, got %d", tc.dim, seriesSum)
			}
		}

		// When BOTH attempt-only and request-only filters are present, dual-scope dim keeps request scope.
		bothFilterRes, err := store.queryObservationAnalyticsAt(ctx, ObservationAnalyticsQuery{
			Since:       tA.Add(-5 * time.Minute),
			Until:       tB.Add(5 * time.Minute),
			SeriesStep:  "5m",
			UpstreamID:  201,
			Model:       "gpt-5",
			BreakdownBy: "caller",
		}, now)
		if err != nil {
			t.Fatalf("QueryObservationAnalytics(both filters) failed: %v", err)
		}
		if bothFilterRes.Breakdown.Scope != "request" || bothFilterRes.BreakdownSeries.Scope != "request" {
			t.Fatalf("expected request scope when both req and att filters set, got breakdown=%q series=%q",
				bothFilterRes.Breakdown.Scope, bothFilterRes.BreakdownSeries.Scope)
		}

		// =========================================================================
		// Window 2: >5 models across multiple time buckets (Top 5 + __other__)
		// =========================================================================
		b0 := now.Add(-45 * time.Minute)
		b1 := b0.Add(10 * time.Minute) // b0+5m intentionally empty to test dense empty slot
		b2 := b0.Add(15 * time.Minute)

		type modelSpec struct {
			name   string
			op     string
			native string
			inTok  int64
			outTok int64
			slots  []time.Time
		}
		specs := []modelSpec{
			{name: "m1", op: "openai/responses", native: "openai", inTok: 10, outTok: 5, slots: []time.Time{b0, b0, b0, b1, b1, b2, b2}}, // 7
			{name: "m2", op: "anthropic/messages", native: "anthropic", inTok: 20, outTok: 10, slots: []time.Time{b0, b0, b1, b1, b2, b2}}, // 6
			{name: "m3", op: "openai/responses", native: "openai", inTok: 30, outTok: 15, slots: []time.Time{b0, b0, b0, b0, b0}},         // 5
			{name: "m4", op: "anthropic/messages", native: "anthropic", inTok: 40, outTok: 20, slots: []time.Time{b1, b1, b1, b1}},       // 4
			{name: "m5", op: "openai/responses", native: "openai", inTok: 50, outTok: 25, slots: []time.Time{b2, b2, b2}},                // 3
			{name: "m6", op: "openai/responses", native: "openai", inTok: 60, outTok: 30, slots: []time.Time{b1, b2}},                    // 2 -> other
			{name: "m7", op: "anthropic/messages", native: "anthropic", inTok: 70, outTok: 35, slots: []time.Time{b2}},                   // 1 -> other
		}

		var modelReqs []observation.Request
		seq := 0
		for _, spec := range specs {
			for _, slot := range spec.slots {
				seq++
				ts := slot.Add(time.Duration(seq) * time.Second)
				attOp := "responses"
				if spec.native == "anthropic" {
					attOp = "messages"
				}
				modelReqs = append(modelReqs, observation.Request{
					ID:               fmt.Sprintf("bs-m-%d", seq),
					StartedAt:        ts,
					FinishedAt:       ts.Add(200 * time.Millisecond),
					CallerID:         21,
					RequestProfileID: 201,
					Operation:        spec.op,
					Model:            spec.name,
					Stage:            "delivery",
					Delivery:         &observation.Delivery{Attempt: 1, State: "committed"},
					Attempts: []observation.Attempt{{
						StartedAt:    ts,
						FinishedAt:   ts.Add(200 * time.Millisecond),
						UpstreamID:   211,
						CredentialID: 311,
						Native:       spec.native,
						Operation:    attOp,
						WireModel:    spec.name,
						Status:       200,
						State:        "completed",
						ResponseMode: "non_stream",
						Usage: &observation.Usage{
							Source:       "usage",
							Role:         "generation",
							Completeness: "complete",
							Counters: map[string]observation.Counter{
								"input":  {Value: strconv.FormatInt(spec.inTok, 10), Source: "usage"},
								"output": {Value: strconv.FormatInt(spec.outTok, 10), Source: "usage"},
							},
						},
					}},
				})
			}
		}
		saveReqs(modelReqs...)

		sumGroups := func(groups []observation.UsageGroup) map[string]map[string]int64 {
			out := make(map[string]map[string]int64)
			for _, g := range groups {
				if out[g.Semantics] == nil {
					out[g.Semantics] = make(map[string]int64)
				}
				for name, sub := range g.Counters {
					if sub.Value == "" {
						continue
					}
					v, err := strconv.ParseInt(sub.Value, 10, 64)
					if err != nil {
						t.Fatalf("parse counter %s.%s=%q: %v", g.Semantics, name, sub.Value, err)
					}
					out[g.Semantics][name] += v
				}
			}
			return out
		}
		addGroupMap := func(dst, src map[string]map[string]int64) {
			for sem, counters := range src {
				if dst[sem] == nil {
					dst[sem] = make(map[string]int64)
				}
				for name, v := range counters {
					dst[sem][name] += v
				}
			}
		}

		verifyBreakdownSeries := func(res ObservationAnalyticsResult, wantTopKeys []string, wantHasOther bool) {
			t.Helper()
			bs := res.BreakdownSeries
			if bs.Dimension != "model" || bs.Scope != "request" {
				t.Fatalf("unexpected breakdown_series header: %+v", bs)
			}
			if !slices.Equal(bs.TopKeys, wantTopKeys) {
				t.Fatalf("top_keys=%v, want %v", bs.TopKeys, wantTopKeys)
			}
			if bs.HasOther != wantHasOther {
				t.Fatalf("has_other=%v, want %v", bs.HasOther, wantHasOther)
			}
			if len(bs.Points) != len(res.Series) {
				t.Fatalf("points len=%d != series len=%d", len(bs.Points), len(res.Series))
			}
			topIdx := make(map[string]int, len(bs.TopKeys))
			for i, k := range bs.TopKeys {
				topIdx[k] = i
			}
			for i, pt := range bs.Points {
				sp := res.Series[i]
				if !pt.Start.Equal(sp.Start) || !pt.End.Equal(sp.End) {
					t.Fatalf("slot %d mismatch: pt=[%v,%v) sp=[%v,%v)", i, pt.Start, pt.End, sp.Start, sp.End)
				}
				if pt.Items == nil {
					t.Fatalf("slot %d: items slice must be non-nil", i)
				}
				var bucketCount int64
				bucketTokens := make(map[string]map[string]int64)
				prevOrder := -1
				for _, b := range pt.Items {
					if b.Count <= 0 {
						t.Fatalf("slot %d: item %q has non-positive count %d", i, b.Key, b.Count)
					}
					idx, ok := topIdx[b.Key]
					if !ok || idx <= prevOrder {
						t.Fatalf("slot %d: item %q out of top_keys order (prev=%d idx=%d ok=%v)", i, b.Key, prevOrder, idx, ok)
					}
					prevOrder = idx
					bucketCount += b.Count
					addGroupMap(bucketTokens, sumGroups(b.Groups))
				}
				if pt.Other != nil {
					if pt.Other.Key != "__other__" || pt.Other.Count <= 0 {
						t.Fatalf("slot %d: invalid other bucket %+v", i, pt.Other)
					}
					bucketCount += pt.Other.Count
					addGroupMap(bucketTokens, sumGroups(pt.Other.Groups))
				}
				if bucketCount != sp.Requests.Total {
					t.Fatalf("slot %d: breakdown_series count %d != series requests.total %d", i, bucketCount, sp.Requests.Total)
				}
				wantTokens := sumGroups(sp.Requests.Groups)
				if len(bucketTokens) != len(wantTokens) {
					t.Fatalf("slot %d: semantics groups mismatch got=%v want=%v", i, bucketTokens, wantTokens)
				}
				for sem, wantCounters := range wantTokens {
					gotCounters := bucketTokens[sem]
					if len(gotCounters) != len(wantCounters) {
						t.Fatalf("slot %d sem=%s counters mismatch got=%v want=%v", i, sem, gotCounters, wantCounters)
					}
					for cname, wv := range wantCounters {
						if gotCounters[cname] != wv {
							t.Fatalf("slot %d sem=%s counter=%s got=%d want=%d", i, sem, cname, gotCounters[cname], wv)
						}
					}
				}
			}
		}

		res7, err := store.queryObservationAnalyticsAt(ctx, ObservationAnalyticsQuery{
			Since:       b0,
			Until:       b2,
			SeriesStep:  "5m",
			BreakdownBy: "model",
			TopN:        15,
		}, now)
		if err != nil {
			t.Fatalf("QueryObservationAnalytics(7 models) failed: %v", err)
		}
		if len(res7.Breakdown.Items) != 7 {
			t.Fatalf("expected 7 models in breakdown, got %d", len(res7.Breakdown.Items))
		}
		verifyBreakdownSeries(res7, []string{"m1", "m2", "m3", "m4", "m5"}, true)

		// Verify specific per-slot behaviors on b0, b0+5m (empty), b1, b2:
		if len(res7.BreakdownSeries.Points) != 4 {
			t.Fatalf("expected 4 dense 5m slots (b0, empty, b1, b2), got %d", len(res7.BreakdownSeries.Points))
		}
		// Slot 0 (b0): only top-5 models -> Other must be nil.
		if res7.BreakdownSeries.Points[0].Other != nil {
			t.Fatalf("slot 0 (b0) should have no Other bucket, got %+v", res7.BreakdownSeries.Points[0].Other)
		}
		// Slot 1 (b0+5m): empty slot -> empty non-nil Items and nil Other.
		if len(res7.BreakdownSeries.Points[1].Items) != 0 || res7.BreakdownSeries.Points[1].Other != nil {
			t.Fatalf("slot 1 (empty) expected empty items and nil other, got %+v", res7.BreakdownSeries.Points[1])
		}
		// Slot 3 (b2): Other merges m6 (openai_generation: 60/30) and m7 (anthropic_generation: 70/35) with strict semantic isolation!
		otherB2 := res7.BreakdownSeries.Points[3].Other
		if otherB2 == nil || otherB2.Count != 2 || len(otherB2.Groups) != 2 ||
			otherB2.Groups[0].Semantics != "anthropic_generation" ||
			otherB2.Groups[0].Counters["input"].Value != "70" || otherB2.Groups[0].Counters["output"].Value != "35" ||
			otherB2.Groups[1].Semantics != "openai_generation" ||
			otherB2.Groups[1].Counters["input"].Value != "60" || otherB2.Groups[1].Counters["output"].Value != "30" {
			t.Fatalf("slot 3 (b2) expected isolated anthropic & openai groups in Other, got %+v", otherB2)
		}

		// Also verify TopN < 5 aligns top_keys with breakdown.items and folds remaining keys into Other.
		resTop3, err := store.queryObservationAnalyticsAt(ctx, ObservationAnalyticsQuery{
			Since:       b0,
			Until:       b2,
			SeriesStep:  "5m",
			BreakdownBy: "model",
			TopN:        3,
		}, now)
		if err != nil {
			t.Fatalf("QueryObservationAnalytics(7 models, top_n=3) failed: %v", err)
		}
		verifyBreakdownSeries(resTop3, []string{"m1", "m2", "m3"}, true)
	})
}
