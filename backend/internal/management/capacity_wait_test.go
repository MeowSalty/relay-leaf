package management

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
)

func TestProfileCapacityWaitRoundTripValidationAndInFlightVisibility(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "capacity_wait.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Initialize(ctx, "admin", []byte("fixture-password")); err != nil {
		t.Fatal(err)
	}
	runtime := gateway.NewRuntime(store)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	admin := New(store, runtime)

	login := adminCall(admin, http.MethodPost, "/session", `{"username":"admin","password":"fixture-password"}`, nil)
	if login.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", login.Code, login.Body)
	}
	cookie := login.Result().Cookies()[0]

	// 1. POST create with wait_when_exhausted
	createBody := `{
		"display_name": "Capacity Wait Profile",
		"native_passthrough_mode": "any",
		"target_selection": {
			"upstream": {"allow_mode": "all", "allow": [], "exclude": []},
			"credential": {"allow_mode": "all", "allow": [], "exclude": []}
		},
		"routing": {
			"selection": "priority",
			"capacity_wait_mode": "wait_when_exhausted",
			"capacity_wait_timeout_ms": 5000,
			"capacity_wait_max_queue": 16
		}
	}`
	created := adminCall(admin, http.MethodPost, "/request-profiles", createBody, cookie)
	if created.Code != http.StatusCreated {
		t.Fatalf("create profile failed: %d %s", created.Code, created.Body)
	}
	var createOut struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &createOut); err != nil || createOut.ID == "" {
		t.Fatalf("decode created id failed: %v %s", err, created.Body)
	}

	// 2. GET detail verifies round-trip
	getProfile := func() (database.Routing, any, map[string]any) {
		t.Helper()
		detail := adminCall(admin, http.MethodGet, "/request-profiles/"+createOut.ID, "", cookie)
		if detail.Code != http.StatusOK {
			t.Fatalf("get profile failed: %d %s", detail.Code, detail.Body)
		}
		var out struct {
			Item struct {
				Routing    database.Routing `json:"routing"`
				RawRouting map[string]any   `json:"-"`
			} `json:"item"`
			Marks map[string]any `json:"marks"`
		}
		if err := json.Unmarshal(detail.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		var raw struct {
			Item struct {
				Routing map[string]any `json:"routing"`
			} `json:"item"`
		}
		if err := json.Unmarshal(detail.Body.Bytes(), &raw); err != nil {
			t.Fatal(err)
		}
		return out.Item.Routing, out.Marks["routing"], raw.Item.Routing
	}

	routing, mark, _ := getProfile()
	if routing.CapacityWaitMode != database.CapacityWaitModeWaitWhenExhausted ||
		routing.CapacityWaitTimeoutMs != 5000 ||
		routing.CapacityWaitMaxQueue != 16 {
		t.Fatalf("unexpected created capacity wait routing: %+v", routing)
	}

	// 3. PATCH valid update to wait_highest_priority
	patchRouting := func(baseline any, val map[string]any) *httptest.ResponseRecorder {
		payload, err := json.Marshal(map[string]any{
			"routing": map[string]any{
				"baseline": baseline,
				"value":    val,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		return adminCall(admin, http.MethodPatch, "/request-profiles/"+createOut.ID, string(payload), cookie)
	}

	patched := patchRouting(mark, map[string]any{
		"selection":                "priority",
		"capacity_wait_mode":       "wait_highest_priority",
		"capacity_wait_timeout_ms": 300000,
		"capacity_wait_max_queue":  1000,
	})
	if patched.Code != http.StatusOK {
		t.Fatalf("patch to wait_highest_priority failed: %d %s", patched.Code, patched.Body)
	}
	routing, mark, _ = getProfile()
	if routing.CapacityWaitMode != database.CapacityWaitModeWaitHighestPriority ||
		routing.CapacityWaitTimeoutMs != 300000 ||
		routing.CapacityWaitMaxQueue != 1000 {
		t.Fatalf("unexpected patched capacity wait routing: %+v", routing)
	}

	// 4. PATCH invalid values return 400 invalid_input with exact error.field
	for _, tc := range []struct {
		name      string
		val       map[string]any
		wantField string
	}{
		{
			name: "invalid mode",
			val: map[string]any{
				"capacity_wait_mode":       "block_forever",
				"capacity_wait_timeout_ms": 1000,
				"capacity_wait_max_queue":  10,
			},
			wantField: "routing.capacity_wait_mode",
		},
		{
			name: "missing timeout when waiting enabled",
			val: map[string]any{
				"capacity_wait_mode":      "wait_when_exhausted",
				"capacity_wait_max_queue": 10,
			},
			wantField: "routing.capacity_wait_timeout_ms",
		},
		{
			name: "timeout above max",
			val: map[string]any{
				"capacity_wait_mode":       "wait_when_exhausted",
				"capacity_wait_timeout_ms": 300001,
				"capacity_wait_max_queue":  10,
			},
			wantField: "routing.capacity_wait_timeout_ms",
		},
		{
			name: "missing max_queue when waiting enabled",
			val: map[string]any{
				"capacity_wait_mode":       "wait_highest_priority",
				"capacity_wait_timeout_ms": 1000,
			},
			wantField: "routing.capacity_wait_max_queue",
		},
		{
			name: "max_queue above max",
			val: map[string]any{
				"capacity_wait_mode":       "wait_highest_priority",
				"capacity_wait_timeout_ms": 1000,
				"capacity_wait_max_queue":  1001,
			},
			wantField: "routing.capacity_wait_max_queue",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := patchRouting(mark, tc.val)
			if resp.Code != http.StatusBadRequest {
				t.Fatalf("expected 400, got %d %s", resp.Code, resp.Body)
			}
			var errBody struct {
				Error struct {
					Code  string `json:"code"`
					Field string `json:"field"`
				} `json:"error"`
			}
			if err := json.Unmarshal(resp.Body.Bytes(), &errBody); err != nil {
				t.Fatal(err)
			}
			if errBody.Error.Code != "invalid_input" || errBody.Error.Field != tc.wantField {
				t.Fatalf("got error=(code=%q, field=%q), want (invalid_input, %q)", errBody.Error.Code, errBody.Error.Field, tc.wantField)
			}
		})
	}

	// 5. PATCH to reject clears timeout & max_queue and omits them in JSON
	patchedReject := patchRouting(mark, map[string]any{
		"capacity_wait_mode":       "reject",
		"capacity_wait_timeout_ms": 1500,
		"capacity_wait_max_queue":  5,
	})
	if patchedReject.Code != http.StatusOK {
		t.Fatalf("patch to reject failed: %d %s", patchedReject.Code, patchedReject.Body)
	}
	routing, mark, rawRouting := getProfile()
	if routing.CapacityWaitMode != "" || routing.CapacityWaitTimeoutMs != 0 || routing.CapacityWaitMaxQueue != 0 {
		t.Fatalf("expected reject normalization to clear fields, got %+v", routing)
	}
	for _, k := range []string{"capacity_wait_mode", "capacity_wait_timeout_ms", "capacity_wait_max_queue"} {
		if _, exists := rawRouting[k]; exists {
			t.Fatalf("expected %q to be omitted for reject mode, got %v", k, rawRouting)
		}
	}

	// 6. GET /api/admin/v1/runtime/in-flight shows stage="waiting_capacity" while queued
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		entered <- struct{}{}
		<-release
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(upstream.Close)

	// Re-enable wait_when_exhausted on the profile and wire an upstream + key.
	reEnabled := patchRouting(mark, map[string]any{
		"capacity_wait_mode":       "wait_when_exhausted",
		"capacity_wait_timeout_ms": 5000,
		"capacity_wait_max_queue":  4,
	})
	if reEnabled.Code != http.StatusOK {
		t.Fatalf("re-enable waiting failed: %d %s", reEnabled.Code, reEnabled.Body)
	}

	upID, err := store.CreateUpstream(ctx, database.UpstreamConfig{
		Connections: map[database.NativeInterface]database.UpstreamConnection{
			database.NativeOpenAI: {
				BaseURL: upstream.URL + "/v1",
				Endpoints: map[database.NativeEndpoint]string{
					{Version: "v1", Operation: database.OperationChatCompletions}: "/chat/completions",
				},
			},
		},
		RuntimeSettings: database.UpstreamRuntime{ConcurrencyLimit: 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateUpstreamCredential(ctx, database.NewUpstreamCredential{
		UpstreamID: upID,
		Material:   "secret",
		Authentication: map[database.NativeInterface]database.UpstreamAuth{
			database.NativeOpenAI: {Mode: database.UpstreamAuthBearer},
		},
		ModelAccess: map[database.NativeInterface]database.ModelAccess{
			database.NativeOpenAI: {Mode: database.ModelAccessDiscovery, Models: []string{"m1"}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	profileID, err := parseID(createOut.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, keyMaterial, err := store.CreateGatewayKey(ctx, database.NewGatewayKey{RequestProfileID: profileID})
	if err != nil {
		t.Fatal(err)
	}
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}

	sendDataPlane := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"m1"}`))
		req.Header.Set("Authorization", "Bearer "+keyMaterial)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		runtime.ServeHTTP(rec, req)
		return rec
	}

	r0 := make(chan *httptest.ResponseRecorder, 1)
	go func() { r0 <- sendDataPlane() }()
	<-entered

	r1 := make(chan *httptest.ResponseRecorder, 1)
	go func() { r1 <- sendDataPlane() }()

	deadline := time.Now().Add(3 * time.Second)
	foundWaiting := false
	for time.Now().Before(deadline) {
		resp := adminCall(admin, http.MethodGet, "/runtime/in-flight", "", cookie)
		if resp.Code != http.StatusOK {
			t.Fatalf("GET /runtime/in-flight failed: %d %s", resp.Code, resp.Body)
		}
		var snap gateway.InFlightSnapshot
		if err := json.Unmarshal(resp.Body.Bytes(), &snap); err != nil {
			t.Fatal(err)
		}
		for _, item := range snap.Items {
			if item.Stage == "waiting_capacity" {
				foundWaiting = true
				break
			}
		}
		if foundWaiting {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !foundWaiting {
		t.Fatal("expected GET /api/admin/v1/runtime/in-flight to report stage=waiting_capacity while queued")
	}

	close(release)
	res0, res1 := <-r0, <-r1
	if res0.Code != http.StatusOK || res1.Code != http.StatusOK {
		t.Fatalf("expected both data-plane requests 200, got r0=%d r1=%d", res0.Code, res1.Code)
	}
}
