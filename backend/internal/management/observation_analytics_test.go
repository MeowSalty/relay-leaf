package management

import (
	"encoding/json"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
	"relay-leaf/backend/internal/observation"
)

func TestObservationAnalyticsClearAndRollupSettingsAPI(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "analytics.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Initialize(ctx, "admin", []byte("analytics-password")); err != nil {
		t.Fatal(err)
	}
	rt := gateway.NewRuntime(store)
	if err := rt.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	admin := New(store, rt)
	admin.SetEnvLocks(map[string]string{
		"observation.rollup_1h_ttl_sec": "RELAY_LEAF_ROLLUP_1H_TTL",
	})

	login := adminCall(admin, http.MethodPost, "/session", `{"username":"admin","password":"analytics-password"}`, nil)
	if login.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", login.Code, login.Body)
	}
	session := login.Result().Cookies()[0]

	createTok := func(name string, scopes []string) string {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"display_name": name, "scopes": scopes})
		res := adminCall(admin, http.MethodPost, "/admin-tokens", string(body), session)
		if res.Code != http.StatusCreated {
			t.Fatalf("create token %s failed: %d %s", name, res.Code, res.Body)
		}
		var out struct {
			Token string `json:"token"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return "Bearer " + out.Token
	}
	readAuth := createTok("reader", []string{database.AdminTokenScopeRead})
	writeAuth := createTok("writer", []string{database.AdminTokenScopeConfigWrite})
	bothAuth := createTok("both", []string{database.AdminTokenScopeRead, database.AdminTokenScopeConfigWrite})

	// Seed 2 observations across two distinct buckets.
	now := time.Now().UTC().Truncate(time.Minute)
	t1 := now.Add(-40 * time.Minute)
	t2 := now.Add(-15 * time.Minute)
	ttfb := int64(50)
	ttft := int64(80)

	seed := func(req observation.Request) {
		t.Helper()
		raw, _ := json.Marshal(req)
		if err := store.SaveObservation(ctx, req.ID, req.StartedAt, req.CallerID, raw); err != nil {
			t.Fatal(err)
		}
	}
	seed(observation.Request{
		ID:               "ana-1",
		StartedAt:        t1,
		FinishedAt:       t1.Add(1080 * time.Millisecond),
		CallerID:         5,
		RequestProfileID: 9,
		Operation:        "openai/responses",
		Model:            "gpt-5",
		ReasoningEffort:  "high",
		Stage:            "delivery",
		Delivery:         &observation.Delivery{Attempt: 1, State: "committed"},
		Attempts: []observation.Attempt{{
			StartedAt:    t1,
			FinishedAt:   t1.Add(1080 * time.Millisecond),
			UpstreamID:   2,
			CredentialID: 3,
			Native:       "openai",
			Operation:    "responses",
			WireModel:    "gpt-5-wire",
			Status:       200,
			State:        "completed",
			ResponseMode: "sse",
			TTFBMs:       &ttfb,
			TTFTMs:       &ttft,
			Usage: &observation.Usage{
				Source:       "usage",
				Role:         "generation",
				Completeness: "complete",
				Counters: map[string]observation.Counter{
					"input":  {Value: "10", Source: "usage"},
					"output": {Value: "40", Source: "usage"},
					"total":  {Value: "50", Source: "usage"},
				},
			},
		}},
	})
	seed(observation.Request{
		ID:               "ana-2",
		StartedAt:        t2,
		FinishedAt:       t2.Add(300 * time.Millisecond),
		CallerID:         5,
		RequestProfileID: 9,
		Operation:        "openai/responses",
		Model:            "gpt-5",
		Stage:            "delivery",
		ErrorCode:        "upstream_unavailable",
		ErrorStatus:      503,
		Attempts: []observation.Attempt{{
			StartedAt:            t2,
			FinishedAt:           t2.Add(300 * time.Millisecond),
			UpstreamID:           2,
			CredentialID:         3,
			Native:               "openai",
			Operation:            "responses",
			WireModel:            "gpt-5-wire",
			State:                "transport_failure",
			TransportError:       "timeout",
			TransportErrorDetail: "first_byte_timeout",
		}},
	})

	// 1. GET /observations/analytics via password session and read token (200); write-only token (403).
	sinceQ := url.QueryEscape(t1.Add(-10 * time.Minute).Format(time.RFC3339))
	untilQ := url.QueryEscape(now.Format(time.RFC3339))
	analyticsPath := "/observations/analytics?since=" + sinceQ + "&until=" + untilQ + "&series_step=auto&breakdown_by=caller&top_n=10"

	sessRes := adminCall(admin, http.MethodGet, analyticsPath, "", session)
	if sessRes.Code != http.StatusOK {
		t.Fatalf("session GET /observations/analytics: %d %s", sessRes.Code, sessRes.Body)
	}
	var payload struct {
		Resolution      string                            `json:"resolution"`
		SeriesStep      string                            `json:"series_step"`
		TZOffsetMin     int                               `json:"tz_offset_min"`
		LatencyMode     string                            `json:"latency_mode"`
		LatencyCapMs    int64                             `json:"latency_cap_ms"`
		Retention       database.AnalyticsRetention       `json:"retention"`
		Summary         database.AnalyticsSummary         `json:"summary"`
		Series          []database.AnalyticsSeriesPoint   `json:"series"`
		Breakdown       database.AnalyticsBreakdown       `json:"breakdown"`
		BreakdownSeries database.AnalyticsBreakdownSeries `json:"breakdown_series"`
		Errors          database.AnalyticsErrors          `json:"errors"`
		Coverage        ObservationCoverage               `json:"coverage"`
	}
	if err := json.Unmarshal(sessRes.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode analytics response: %v (body=%s)", err, sessRes.Body)
	}
	if payload.Coverage.State != "unverified" || payload.Coverage.Scope != "global" || payload.Coverage.KnownGaps == nil {
		t.Fatalf("unexpected analytics coverage shape: %+v (body=%s)", payload.Coverage, sessRes.Body)
	}
	if !strings.Contains(sessRes.Body.String(), `"breakdown_series"`) || !strings.Contains(sessRes.Body.String(), `"latency_cap_ms":3600000`) {
		t.Fatalf("expected raw JSON response to contain breakdown_series and latency_cap_ms: %s", sessRes.Body)
	}
	if payload.Resolution != "5m" || payload.SeriesStep != "5m" || payload.LatencyMode != "histogram_estimated" || payload.LatencyCapMs != 3600000 {
		t.Fatalf("unexpected analytics metadata: %+v", payload)
	}
	if payload.Summary.Requests.Total != 2 || payload.Summary.Requests.FirstTryOk != 1 || payload.Summary.Attempts.Total != 2 {
		t.Fatalf("unexpected analytics summary: %+v", payload.Summary)
	}
	if payload.Breakdown.Dimension != "caller" || payload.Breakdown.Scope != "request" || len(payload.Breakdown.Items) != 1 ||
		payload.Breakdown.Items[0].Key != "5" || payload.Breakdown.Items[0].AttemptCount != 2 || payload.Breakdown.Items[0].TokensPerSec == nil {
		t.Fatalf("unexpected caller breakdown: %+v", payload.Breakdown)
	}
	if payload.BreakdownSeries.Dimension != "caller" || payload.BreakdownSeries.Scope != "request" ||
		len(payload.BreakdownSeries.TopKeys) != 1 || payload.BreakdownSeries.TopKeys[0] != "5" ||
		payload.BreakdownSeries.HasOther || len(payload.BreakdownSeries.Points) != len(payload.Series) {
		t.Fatalf("unexpected breakdown_series: %+v", payload.BreakdownSeries)
	}
	var bsCount int64
	for i, pt := range payload.BreakdownSeries.Points {
		if !pt.Start.Equal(payload.Series[i].Start) || !pt.End.Equal(payload.Series[i].End) {
			t.Fatalf("breakdown_series point %d boundary mismatch with series", i)
		}
		if pt.Items == nil {
			t.Fatalf("breakdown_series point %d items must be non-nil array", i)
		}
		var slotCount int64
		for _, item := range pt.Items {
			slotCount += item.Count
		}
		if slotCount != payload.Series[i].Requests.Total {
			t.Fatalf("breakdown_series point %d count=%d != series requests.total=%d", i, slotCount, payload.Series[i].Requests.Total)
		}
		bsCount += slotCount
	}
	if bsCount != 2 {
		t.Fatalf("expected total breakdown_series count=2, got %d", bsCount)
	}
	// Attempt-only filter on caller switches both breakdown and breakdown_series to attempt scope.
	attScopeRes := adminCall(admin, http.MethodGet, analyticsPath+"&upstream_id=2", "", session)
	if attScopeRes.Code != http.StatusOK {
		t.Fatalf("GET analytics with upstream_id=2: %d %s", attScopeRes.Code, attScopeRes.Body)
	}
	var attScopePayload struct {
		Breakdown       database.AnalyticsBreakdown       `json:"breakdown"`
		BreakdownSeries database.AnalyticsBreakdownSeries `json:"breakdown_series"`
	}
	if err := json.Unmarshal(attScopeRes.Body.Bytes(), &attScopePayload); err != nil {
		t.Fatalf("decode attempt-scope analytics response: %v", err)
	}
	if attScopePayload.Breakdown.Scope != "attempt" || attScopePayload.BreakdownSeries.Scope != "attempt" ||
		len(attScopePayload.BreakdownSeries.TopKeys) != 1 || attScopePayload.BreakdownSeries.TopKeys[0] != "5" {
		t.Fatalf("unexpected attempt-scope response: %+v", attScopePayload)
	}
	if payload.Errors.Total != 2 || payload.Errors.ByKind.Gateway != 1 || payload.Errors.ByKind.Transport != 1 {
		t.Fatalf("unexpected errors: %+v", payload.Errors)
	}
	if payload.Retention.DetailRetainedAfter.IsZero() || payload.Retention.Rollup5mRetainedAfter.IsZero() || payload.Retention.Rollup1hRetainedAfter.IsZero() {
		t.Fatalf("expected non-zero retention cutoffs, got %+v", payload.Retention)
	}

	if r := bearerCall(admin, http.MethodGet, analyticsPath, "", readAuth, nil, nil); r.Code != http.StatusOK {
		t.Fatalf("read token GET /observations/analytics: %d %s", r.Code, r.Body)
	}
	if r := bearerCall(admin, http.MethodGet, analyticsPath, "", writeAuth, nil, nil); r.Code != http.StatusForbidden {
		t.Fatalf("write-only token GET /observations/analytics: %d, want 403", r.Code)
	}

	// 2. Invalid analytics query parameters return 400 invalid_input.
	for _, bad := range []string{
		"/observations/analytics?since=" + untilQ + "&until=" + sinceQ,
		"/observations/analytics?series_step=15m",
		"/observations/analytics?tz_offset_min=900",
		"/observations/analytics?tz_offset_min=abc",
		"/observations/analytics?breakdown_by=unknown",
		"/observations/analytics?top_n=0",
		"/observations/analytics?top_n=51",
		"/observations/analytics?caller_id=abc",
	} {
		res := adminCall(admin, http.MethodGet, bad, "", session)
		if res.Code != http.StatusBadRequest {
			t.Errorf("GET %s: status=%d, want 400 (body=%s)", bad, res.Code, res.Body)
		}
	}

	// 3. GET/PATCH /system/settings rollup TTLs & env_locks.
	getSet := adminCall(admin, http.MethodGet, "/system/settings", "", session)
	if getSet.Code != http.StatusOK {
		t.Fatalf("GET /system/settings: %d %s", getSet.Code, getSet.Body)
	}
	var settingsResp SystemSettingsBody
	if err := json.Unmarshal(getSet.Body.Bytes(), &settingsResp); err != nil {
		t.Fatal(err)
	}
	if settingsResp.Item.Observation.Rollup5mTTLSec != 172800 || settingsResp.Item.Observation.Rollup1hTTLSec != 7776000 {
		t.Fatalf("unexpected default rollup TTLs: %+v", settingsResp.Item.Observation)
	}
	if settingsResp.EnvLocks["observation.rollup_1h_ttl_sec"] != "RELAY_LEAF_ROLLUP_1H_TTL" {
		t.Fatalf("missing rollup_1h env lock: %+v", settingsResp.EnvLocks)
	}
	// Attempting to edit locked rollup_1h_ttl_sec returns 400 env_locked.
	lockedObs := settingsResp.Item.Observation
	lockedObs.Rollup1hTTLSec = 86400 * 30
	lockedPatch, _ := json.Marshal(map[string]any{
		"observation": map[string]any{"baseline": settingsResp.Marks.Observation, "value": lockedObs},
	})
	if res := adminCall(admin, http.MethodPatch, "/system/settings", string(lockedPatch), session); res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"env_locked"`) {
		t.Fatalf("expected 400 env_locked for rollup_1h_ttl_sec, got %d %s", res.Code, res.Body)
	}
	// Editing unlocked rollup_5m_ttl_sec succeeds and updates retention_state.rollup_5m_until.
	unlockedObs := settingsResp.Item.Observation
	unlockedObs.Rollup5mTTLSec = 7200
	okPatch, _ := json.Marshal(map[string]any{
		"observation": map[string]any{"baseline": settingsResp.Marks.Observation, "value": unlockedObs},
	})
	patchRes := adminCall(admin, http.MethodPatch, "/system/settings", string(okPatch), session)
	if patchRes.Code != http.StatusOK {
		t.Fatalf("PATCH rollup_5m_ttl_sec failed: %d %s", patchRes.Code, patchRes.Body)
	}
	var patchOut SystemSettingsPatchBody
	if err := json.Unmarshal(patchRes.Body.Bytes(), &patchOut); err != nil {
		t.Fatal(err)
	}
	if patchOut.Item.Observation.Rollup5mTTLSec != 7200 || patchOut.RetentionState.Rollup5mUntil == nil {
		t.Fatalf("unexpected rollup_5m patch response: %+v", patchOut)
	}

	// 4. GET /system/overview returns new table counts.
	ovRes := adminCall(admin, http.MethodGet, "/system/overview", "", session)
	if ovRes.Code != http.StatusOK {
		t.Fatalf("GET /system/overview: %d %s", ovRes.Code, ovRes.Body)
	}
	var ov SystemOverviewBody
	if err := json.Unmarshal(ovRes.Body.Bytes(), &ov); err != nil {
		t.Fatal(err)
	}
	if ov.Storage.Tables.AttemptObservationsTotal != 2 ||
		ov.Storage.Tables.RollupRequestRows == 0 ||
		ov.Storage.Tables.RollupAttemptRows == 0 ||
		ov.Storage.Tables.RollupErrorRows == 0 {
		t.Fatalf("unexpected overview table stats: %+v", ov.Storage.Tables)
	}

	// 5. POST /observations/clear permission redlines & scope:"rollup" / include_rollups.
	clearBody, _ := json.Marshal(map[string]any{"scope": "rollup", "until": t1})
	for _, tok := range []string{readAuth, writeAuth, bothAuth} {
		if r := bearerCall(admin, http.MethodPost, "/observations/clear", string(clearBody), tok, nil, nil); r.Code != http.StatusForbidden {
			t.Fatalf("API token POST /observations/clear: %d, want 403", r.Code)
		}
	}
	badClear, _ := json.Marshal(map[string]any{"scope": "text", "until": t1, "include_rollups": true})
	if r := adminCall(admin, http.MethodPost, "/observations/clear", string(badClear), session); r.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for scope=text + include_rollups=true, got %d %s", r.Code, r.Body)
	}
	if r := adminCall(admin, http.MethodPost, "/observations/clear", string(clearBody), session); r.Code != http.StatusOK {
		t.Fatalf("POST /observations/clear scope=rollup failed: %d %s", r.Code, r.Body)
	}
	// After clearing rollup up to t1, main detail still has 2 rows while 5m analytics has 1 request (t2).
	listRes := adminCall(admin, http.MethodGet, "/observations?limit=10", "", session)
	if listRes.Code != http.StatusOK || !strings.Contains(listRes.Body.String(), `"ana-1"`) || !strings.Contains(listRes.Body.String(), `"ana-2"`) {
		t.Fatalf("scope=rollup should not delete main observations: %d %s", listRes.Code, listRes.Body)
	}
	afterRollupClear := adminCall(admin, http.MethodGet, analyticsPath, "", session)
	if afterRollupClear.Code != http.StatusOK {
		t.Fatalf("analytics after rollup clear: %d %s", afterRollupClear.Code, afterRollupClear.Body)
	}
	if err := json.Unmarshal(afterRollupClear.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Summary.Requests.Total != 1 {
		t.Fatalf("expected 1 request in analytics after rollup clear up to t1, got %d", payload.Summary.Requests.Total)
	}

	// Clear main with include_rollups=true up to t2 clears both remaining detail and rollups.
	clearBoth, _ := json.Marshal(map[string]any{"scope": "main", "until": t2, "include_rollups": true})
	if r := adminCall(admin, http.MethodPost, "/observations/clear", string(clearBoth), session); r.Code != http.StatusOK {
		t.Fatalf("POST /observations/clear main+rollups failed: %d %s", r.Code, r.Body)
	}
	afterBothClear := adminCall(admin, http.MethodGet, analyticsPath, "", session)
	if err := json.Unmarshal(afterBothClear.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Summary.Requests.Total != 0 {
		t.Fatalf("expected 0 requests in analytics after main+rollups clear, got %d", payload.Summary.Requests.Total)
	}
	if payload.BreakdownSeries.TopKeys == nil || len(payload.BreakdownSeries.TopKeys) != 0 || payload.BreakdownSeries.HasOther ||
		len(payload.BreakdownSeries.Points) != len(payload.Series) {
		t.Fatalf("unexpected empty breakdown_series after clear: %+v", payload.BreakdownSeries)
	}
}
