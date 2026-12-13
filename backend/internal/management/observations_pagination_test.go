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
