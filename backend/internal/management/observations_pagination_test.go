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

func TestObservationAndAttemptPaginationEndpoints(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "relay.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Initialize(ctx, "keeper", []byte("keeper-password")); err != nil {
		t.Fatal(err)
	}
	runtime := gateway.NewRuntime(store)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	admin := New(store, runtime)

	login := adminCall(admin, http.MethodPost, "/session", `{"username":"keeper","password":"keeper-password"}`, nil)
	if login.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", login.Code, login.Body)
	}
	cookie := login.Result().Cookies()[0]

	base := time.Now().UTC().Truncate(time.Second).Add(-10 * time.Minute)
	for i, id := range []string{"obs-1", "obs-2", "obs-3"} {
		ts := base.Add(time.Duration(i) * time.Minute)
		rec := observation.Request{
			ID:        id,
			StartedAt: ts,
			CallerID:  1,
			Stage:     "delivery",
			Attempts: []observation.Attempt{
				{StartedAt: ts.Add(time.Second), UpstreamID: 1, WireModel: "m", Status: 200, State: "ended"},
				{StartedAt: ts.Add(2 * time.Second), UpstreamID: 1, WireModel: "m", Status: 200, State: "ended"},
			},
		}
		raw, _ := json.Marshal(rec)
		if err := store.SaveObservation(ctx, id, ts, 1, raw); err != nil {
			t.Fatal(err)
		}
	}

	// Paginate GET /observations with limit=2.
	page1 := adminCall(admin, http.MethodGet, "/observations?limit=2", "", cookie)
	if page1.Code != http.StatusOK {
		t.Fatalf("observations page1: %d %s", page1.Code, page1.Body)
	}
	var p1 struct {
		Items      []struct{ ID string } `json:"items"`
		NextCursor string                `json:"next_cursor"`
	}
	if err := json.Unmarshal(page1.Body.Bytes(), &p1); err != nil {
		t.Fatal(err)
	}
	if len(p1.Items) != 2 || p1.Items[0].ID != "obs-3" || p1.Items[1].ID != "obs-2" || p1.NextCursor == "" {
		t.Fatalf("unexpected page1: %+v", p1)
	}

	page2 := adminCall(admin, http.MethodGet, "/observations?limit=2&cursor="+url.QueryEscape(p1.NextCursor), "", cookie)
	if page2.Code != http.StatusOK {
		t.Fatalf("observations page2: %d %s", page2.Code, page2.Body)
	}
	var p2 struct {
		Items      []struct{ ID string } `json:"items"`
		NextCursor string                `json:"next_cursor"`
	}
	if err := json.Unmarshal(page2.Body.Bytes(), &p2); err != nil {
		t.Fatal(err)
	}
	if len(p2.Items) != 1 || p2.Items[0].ID != "obs-1" || p2.NextCursor != "" {
		t.Fatalf("unexpected page2: %+v", p2)
	}
	if strings.Contains(page2.Body.String(), `"next_cursor"`) {
		t.Fatalf("expected next_cursor omitted on last page, got %s", page2.Body)
	}

	// Invalid cursor on /observations returns 400.
	if bad := adminCall(admin, http.MethodGet, "/observations?limit=2&cursor=invalid", "", cookie); bad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid observations cursor, got %d %s", bad.Code, bad.Body)
	}

	// Paginate GET /observations/attempts with limit=4 (6 total attempts -> 4 + 2).
	a1 := adminCall(admin, http.MethodGet, "/observations/attempts?limit=4", "", cookie)
	if a1.Code != http.StatusOK {
		t.Fatalf("attempts page1: %d %s", a1.Code, a1.Body)
	}
	var ap1 struct {
		Items      []struct{ RequestID string `json:"request_id"`; Ordinal int `json:"ordinal"` } `json:"items"`
		NextCursor string `json:"next_cursor"`
	}
	if err := json.Unmarshal(a1.Body.Bytes(), &ap1); err != nil {
		t.Fatal(err)
	}
	if len(ap1.Items) != 4 || ap1.NextCursor == "" {
		t.Fatalf("unexpected attempts page1: %+v", ap1)
	}

	a2 := adminCall(admin, http.MethodGet, "/observations/attempts?limit=4&cursor="+url.QueryEscape(ap1.NextCursor), "", cookie)
	if a2.Code != http.StatusOK {
		t.Fatalf("attempts page2: %d %s", a2.Code, a2.Body)
	}
	var ap2 struct {
		Items      []struct{ RequestID string `json:"request_id"`; Ordinal int `json:"ordinal"` } `json:"items"`
		NextCursor string `json:"next_cursor"`
	}
	if err := json.Unmarshal(a2.Body.Bytes(), &ap2); err != nil {
		t.Fatal(err)
	}
	if len(ap2.Items) != 2 || ap2.NextCursor != "" || ap2.Items[0].RequestID != "obs-1" || ap2.Items[1].RequestID != "obs-1" {
		t.Fatalf("unexpected attempts page2: %+v", ap2)
	}

	// Invalid cursor on /observations/attempts returns 400.
	if bad := adminCall(admin, http.MethodGet, "/observations/attempts?limit=4&cursor="+url.QueryEscape(p1.NextCursor), "", cookie); bad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for cross-type attempt cursor, got %d %s", bad.Code, bad.Body)
	}
}

func TestObservationRequestProfileAndOperationFiltersEndpoints(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "relay.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Initialize(ctx, "keeper", []byte("keeper-password")); err != nil {
		t.Fatal(err)
	}
	runtime := gateway.NewRuntime(store)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	admin := New(store, runtime)

	login := adminCall(admin, http.MethodPost, "/session", `{"username":"keeper","password":"keeper-password"}`, nil)
	if login.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", login.Code, login.Body)
	}
	cookie := login.Result().Cookies()[0]

	usageOf := func(input string) *observation.Usage {
		return &observation.Usage{
			Counters:     map[string]observation.Counter{"input": {Value: input}},
			Completeness: "complete",
		}
	}

	base := time.Now().UTC().Truncate(time.Second).Add(-15 * time.Minute)
	seedRecords := []observation.Request{
		{
			ID:               "obs-1",
			StartedAt:        base,
			CallerID:         1,
			RequestProfileID: 10,
			Operation:        "openai/responses",
			Model:            "gpt-5",
			Stage:            "delivery",
			Delivery:         &observation.Delivery{Attempt: 2, State: "committed"},
			Attempts: []observation.Attempt{
				{StartedAt: base.Add(time.Second), UpstreamID: 1, Native: "openai", Operation: "responses", WireModel: "gpt-5", Status: 429, State: "completed", Usage: usageOf("5")},
				{StartedAt: base.Add(2 * time.Second), UpstreamID: 1, Native: "openai", Operation: "responses", WireModel: "gpt-5", Status: 200, State: "completed", Usage: usageOf("10")},
			},
		},
		{
			ID:               "obs-2",
			StartedAt:        base.Add(time.Minute),
			CallerID:         1,
			RequestProfileID: 10,
			Operation:        "openai/chat_completions",
			Model:            "gpt-5",
			Stage:            "delivery",
			Delivery:         &observation.Delivery{Attempt: 1, State: "committed"},
			Attempts: []observation.Attempt{
				{StartedAt: base.Add(time.Minute + time.Second), UpstreamID: 1, Native: "openai", Operation: "chat_completions", WireModel: "gpt-5", Status: 200, State: "completed", Usage: usageOf("20")},
			},
		},
		{
			ID:               "obs-3",
			StartedAt:        base.Add(2 * time.Minute),
			CallerID:         1,
			RequestProfileID: 20,
			Operation:        "openai/responses",
			Model:            "gpt-5",
			Stage:            "delivery",
			Delivery:         &observation.Delivery{Attempt: 1, State: "committed"},
			Attempts: []observation.Attempt{
				{StartedAt: base.Add(2*time.Minute + time.Second), UpstreamID: 1, Native: "openai", Operation: "responses", WireModel: "gpt-5", Status: 200, State: "completed", Usage: usageOf("30")},
			},
		},
		{
			ID:               "obs-4",
			StartedAt:        base.Add(3 * time.Minute),
			CallerID:         1,
			RequestProfileID: 10,
			Operation:        "openai/responses",
			Model:            "gpt-5",
			Stage:            "delivery",
			Delivery:         &observation.Delivery{Attempt: 1, State: "committed"},
			Attempts: []observation.Attempt{
				{StartedAt: base.Add(3*time.Minute + time.Second), UpstreamID: 1, Native: "openai", Operation: "responses", WireModel: "gpt-5", Status: 200, State: "completed", Usage: usageOf("40")},
			},
		},
		{
			ID:               "obs-5",
			StartedAt:        base.Add(4 * time.Minute),
			CallerID:         1,
			RequestProfileID: 10,
			Operation:        "openai/responses",
			Model:            "gpt-5",
			Stage:            "delivery",
			Delivery:         &observation.Delivery{Attempt: 1, State: "committed"},
			Attempts: []observation.Attempt{
				{StartedAt: base.Add(4*time.Minute + time.Second), UpstreamID: 1, Native: "openai", Operation: "responses", WireModel: "gpt-5", Status: 200, State: "completed", Usage: usageOf("50")},
			},
		},
	}
	for _, rec := range seedRecords {
		raw, _ := json.Marshal(rec)
		if err := store.SaveObservation(ctx, rec.ID, rec.StartedAt, rec.CallerID, raw); err != nil {
			t.Fatal(err)
		}
	}

	assertListIDs := func(path string, wantIDs []string, wantHasCursor bool) string {
		t.Helper()
		res := adminCall(admin, http.MethodGet, path, "", cookie)
		if res.Code != http.StatusOK {
			t.Fatalf("GET %s = %d %s", path, res.Code, res.Body)
		}
		var out struct {
			Items      []struct{ ID string `json:"id"` } `json:"items"`
			NextCursor string                           `json:"next_cursor"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil {
			t.Fatalf("GET %s decode: %v", path, err)
		}
		got := make([]string, 0, len(out.Items))
		for _, item := range out.Items {
			got = append(got, item.ID)
		}
		if strings.Join(got, ",") != strings.Join(wantIDs, ",") {
			t.Fatalf("GET %s ids=%v want=%v", path, got, wantIDs)
		}
		if (out.NextCursor != "") != wantHasCursor {
			t.Fatalf("GET %s next_cursor=%q wantHasCursor=%v", path, out.NextCursor, wantHasCursor)
		}
		return out.NextCursor
	}

	// GET /observations filtered by request_profile_id only, operation only, and both + cursor pagination.
	assertListIDs("/observations?request_profile_id=10", []string{"obs-5", "obs-4", "obs-2", "obs-1"}, false)
	assertListIDs("/observations?operation="+url.QueryEscape("openai/responses"), []string{"obs-5", "obs-4", "obs-3", "obs-1"}, false)

	cur := assertListIDs("/observations?limit=2&request_profile_id=10&operation="+url.QueryEscape("openai/responses"), []string{"obs-5", "obs-4"}, true)
	assertListIDs("/observations?limit=2&request_profile_id=10&operation="+url.QueryEscape("openai/responses")+"&cursor="+url.QueryEscape(cur), []string{"obs-1"}, false)

	// GET /observations/stats with view=delivery|all and request_profile_id / operation filters.
	assertStats := func(path string, wantCount, wantOutcomesTotal, wantOK, want429 int, wantInput string) {
		t.Helper()
		res := adminCall(admin, http.MethodGet, path, "", cookie)
		if res.Code != http.StatusOK {
			t.Fatalf("GET %s = %d %s", path, res.Code, res.Body)
		}
		var out struct {
			Stats database.ObservationStats `json:"stats"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil {
			t.Fatalf("GET %s decode: %v", path, err)
		}
		var gotInput string
		for _, g := range out.Stats.Groups {
			if g.Semantics == "openai_generation" {
				gotInput = g.Counters["input"].Value
			}
		}
		if out.Stats.Count != wantCount || out.Stats.Outcomes == nil ||
			out.Stats.Outcomes.Total != wantOutcomesTotal ||
			out.Stats.Outcomes.Success2xx != wantOK ||
			out.Stats.Outcomes.RateLimited429 != want429 ||
			gotInput != wantInput {
			t.Fatalf("GET %s stats=%+v gotInput=%q want(count=%d total=%d ok=%d rl=%d input=%q)",
				path, out.Stats, gotInput, wantCount, wantOutcomesTotal, wantOK, want429, wantInput)
		}
	}

	assertStats("/observations/stats?view=delivery&request_profile_id=10", 4, 4, 4, 0, "120")
	assertStats("/observations/stats?view=all&request_profile_id=10", 4, 5, 4, 1, "125")
	assertStats("/observations/stats?view=delivery&operation="+url.QueryEscape("openai/responses"), 4, 4, 4, 0, "130")
	assertStats("/observations/stats?view=all&operation="+url.QueryEscape("openai/responses"), 4, 5, 4, 1, "135")
	assertStats("/observations/stats?view=delivery&request_profile_id=10&operation="+url.QueryEscape("openai/responses"), 3, 3, 3, 0, "100")
	assertStats("/observations/stats?view=all&request_profile_id=10&operation="+url.QueryEscape("openai/responses"), 3, 4, 3, 1, "105")

	// Invalid request_profile_id returns 400 invalid_input on both /observations and /observations/stats.
	for _, badID := range []string{"0", "-1", "abc", "010"} {
		for _, endpoint := range []string{
			"/observations?request_profile_id=" + url.QueryEscape(badID),
			"/observations/stats?view=delivery&request_profile_id=" + url.QueryEscape(badID),
			"/observations/stats?view=all&request_profile_id=" + url.QueryEscape(badID),
		} {
			res := adminCall(admin, http.MethodGet, endpoint, "", cookie)
			assertProblemContentType(t, res)
			var prob Problem
			if res.Code != http.StatusBadRequest || json.Unmarshal(res.Body.Bytes(), &prob) != nil ||
				prob.Type != "about:blank" || prob.Status != http.StatusBadRequest || prob.Detail == "" || prob.Code != CodeInvalidInput {
				t.Fatalf("GET %s = %d %s, want 400 invalid_input", endpoint, res.Code, res.Body)
			}
		}
	}

	// Attempt endpoints remain unaffected.
	attList := adminCall(admin, http.MethodGet, "/observations/attempts?limit=10", "", cookie)
	if attList.Code != http.StatusOK {
		t.Fatalf("GET /observations/attempts = %d %s", attList.Code, attList.Body)
	}
	attStats := adminCall(admin, http.MethodGet, "/observations/attempts/stats", "", cookie)
	if attStats.Code != http.StatusOK {
		t.Fatalf("GET /observations/attempts/stats = %d %s", attStats.Code, attStats.Body)
	}
}
