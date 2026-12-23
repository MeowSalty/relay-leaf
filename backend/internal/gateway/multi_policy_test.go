package gateway

import (
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/policy"
	"relay-leaf/backend/internal/sessionkey"
)

func openMultiPolicyStore(t *testing.T, name string) (*database.Store, string) {
	t.Helper()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), name)
	store, err := database.Open(ctx, database.Config{SQLitePath: path}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Initialize(ctx, "fixture", []byte("fixture password")); err != nil {
		t.Fatal(err)
	}
	return store, path
}

func addPolicy(t *testing.T, store *database.Store, source string) string {
	t.Helper()
	id, err := store.CreatePolicy(t.Context(), database.PolicyInput{Source: source})
	if err != nil {
		t.Fatal(err)
	}
	return strconv.FormatInt(id, 10)
}

func setupMultiPolicyFixture(t *testing.T, store *database.Store, upstreamURL string,
	entry, up, cred []database.PolicyBinding, routing database.Routing,
) (database.MinimalAccessIDs, string, *Runtime) {
	t.Helper()
	ctx := t.Context()
	ep := database.NativeEndpoint{Version: "v1", Operation: database.OperationMessages}
	ids, secret, err := store.CreateMinimalAccess(ctx, database.NewMinimalAccess{
		Upstream: database.UpstreamConfig{
			PolicyBindings: up,
			Connections: map[database.NativeInterface]database.UpstreamConnection{
				database.NativeAnthropic: {BaseURL: upstreamURL, Endpoints: map[database.NativeEndpoint]string{ep: "/messages"}},
			},
		},
		Credential: database.NewMinimalAccessCredential{
			PolicyBindings: cred,
			Material:       "upstream-secret",
			Authentication: map[database.NativeInterface]database.UpstreamAuth{database.NativeAnthropic: {Mode: database.UpstreamAuthBearer}},
			ModelAccess:    map[database.NativeInterface]database.ModelAccess{database.NativeAnthropic: {}},
		},
		NativePassthroughMode: database.NativePassthroughAny,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, marks, err := store.GetRequestProfileForEdit(ctx, ids.RequestProfileID)
	if err != nil {
		t.Fatal(err)
	}
	edit := database.RequestProfileEdit{
		Routing: &database.FieldEdit[database.Routing]{Baseline: marks.Routing, Value: routing},
	}
	if len(entry) > 0 {
		edit.PolicyBindings = &database.FieldEdit[[]database.PolicyBinding]{Baseline: marks.PolicyBindings, Value: entry}
	}
	if _, err := store.UpdateRequestProfile(ctx, ids.RequestProfileID, edit); err != nil {
		t.Fatal(err)
	}
	rt := NewRuntime(store)
	if err := rt.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	return ids, secret, rt
}

func TestMultiPolicyChainingAndSSEDropShortCircuit(t *testing.T) {
	store, _ := openMultiPolicyStore(t, "chain.db")
	var gotHeader string
	var gotBody string
	var streamMode atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeader = strings.Join(r.Header.Values("X-Trace"), ",")
		raw, _ := io.ReadAll(r.Body)
		gotBody = string(raw)
		if streamMode.Load() {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: msg\ndata: {\"frame\":1,\"drop\":true,\"seq\":[]}\n\n")
			_, _ = io.WriteString(w, "event: msg\ndata: {\"frame\":2,\"drop\":false,\"seq\":[]}\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"seq":[]}`)
	}))
	defer upstream.Close()

	appendChain := func(tag string, dropOnFrame1 bool, bufMax int, bufPass bool) string {
		bufLine := ""
		if bufMax > 0 {
			pass := "False"
			if bufPass {
				pass = "True"
			}
			bufLine = `, "buffer": {"max_bytes": ` + strconv.Itoa(bufMax) + `, "allow_passthrough": ` + pass + `}`
		}
		frameBody := `    data, err = ctx.json()
    if err == None:
        if data.get("drop") and "` + tag + `" == "C1":
            fail("dropped frame reached later policy")
        data["seq"] = list(data["seq"]) + ["` + tag + `"]
        return {"body": {"json": data}}`
		if dropOnFrame1 {
			frameBody = `    data, err = ctx.json()
    if err == None and data.get("drop"):
        return {"body": {"drop": True}}
    if err == None:
        data["seq"] = list(data["seq"]) + ["` + tag + `"]
        return {"body": {"json": data}}`
		}
		return `def prepare_request(ctx):
    prev = list(ctx.headers.get("x-trace", []))
    data, _ = ctx.json()
    data["chain"] = list(data.get("chain", [])) + ["` + tag + `"]
    return {"headers": {"X-Trace": prev + ["` + tag + `"]}, "body": {"json": data}}

def response_headers(ctx):
    prev = list(ctx.headers.get("x-resp-trace", []))
    return {"headers": {"X-Resp-Trace": prev + ["` + tag + `"]}` + bufLine + `}

def response_body(ctx):
    data, _ = ctx.json()
    data["seq"] = list(data["seq"]) + ["` + tag + `"]
    return {"body": {"json": data}}

def response_frame(ctx):
` + frameBody + "\n"
	}

	e1 := addPolicy(t, store, appendChain("E1", false, 4096, true))
	eDisabled := addPolicy(t, store, `def prepare_request(ctx): fail("disabled must not run")`)
	e2 := addPolicy(t, store, appendChain("E2", false, 0, false))
	u1 := addPolicy(t, store, appendChain("U1", true, 2048, false))
	c1 := addPolicy(t, store, appendChain("C1", false, 0, false))

	_, secret, rt := setupMultiPolicyFixture(t, store, upstream.URL,
		[]database.PolicyBinding{{PolicyID: e1, Enabled: true}, {PolicyID: eDisabled, Enabled: false}, {PolicyID: e2, Enabled: true}},
		[]database.PolicyBinding{{PolicyID: u1, Enabled: true}},
		[]database.PolicyBinding{{PolicyID: c1, Enabled: true}},
		database.Routing{},
	)

	// Non-stream: verify E1->E2->U1->C1 request/response chaining + merged Buffer.
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"wire"}`))
	req.Header.Set("Authorization", "Bearer "+secret)
	rec := httptest.NewRecorder()
	rt.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("non-stream status=%d body=%s", rec.Code, rec.Body.String())
	}
	if gotHeader != "E1,E2,U1,C1" {
		t.Fatalf("request header chain=%q, want E1,E2,U1,C1", gotHeader)
	}
	var sent map[string]any
	_ = json.Unmarshal([]byte(gotBody), &sent)
	if got := strings.Join(rec.Header().Values("X-Resp-Trace"), ","); got != "E1,E2,U1,C1" {
		t.Fatalf("response header chain=%q, want E1,E2,U1,C1", got)
	}
	if rec.Body.String() != `{"seq":["E1","E2","U1","C1"]}` {
		t.Fatalf("response body=%s", rec.Body.String())
	}

	// SSE stream: Frame 1 dropped at U1 (short-circuits C1), Frame 2 runs fresh E1->E2->U1->C1.
	streamMode.Store(true)
	req = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"wire"}`))
	req.Header.Set("Authorization", "Bearer "+secret)
	rec = httptest.NewRecorder()
	rt.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("stream status=%d body=%s", rec.Code, rec.Body.String())
	}
	wantFrame := "event: msg\ndata: {\"frame\":2,\"drop\":false,\"seq\":[\"E1\",\"E2\",\"U1\",\"C1\"]}\n\n"
	if rec.Body.String() != wantFrame {
		t.Fatalf("sse output=%q, want %q", rec.Body.String(), wantFrame)
	}
}

func TestMultiPolicyConflictRepairDedupAndScopedDiagnostics(t *testing.T) {
	t.Run("identical continue and repair deduplicate without chaining replay", func(t *testing.T) {
		store, _ := openMultiPolicyStore(t, "dedup.db")
		var calls atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			if calls.Add(1) == 1 {
				w.WriteHeader(503)
				return
			}
			_, _ = w.Write(raw)
		}))
		defer upstream.Close()

		same := `def response_headers(ctx):
    if ctx.facts["status"] == 503:
        replay, err = ctx.replay_json()
        if err != None or replay.get("repaired") != None:
            fail("replay should remain original pre-target body")
        return {"continue": {"action": "retry_same"}, "repair": {"json": {"model": "wire", "repaired": True}}}
`
		p1 := addPolicy(t, store, same)
		p2 := addPolicy(t, store, same)
		_, secret, rt := setupMultiPolicyFixture(t, store, upstream.URL,
			[]database.PolicyBinding{{PolicyID: p1, Enabled: true}},
			[]database.PolicyBinding{{PolicyID: p2, Enabled: true}},
			nil,
			database.Routing{AllowRetries: true, AllowPossibleDuplicate: true},
		)
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"wire"}`))
		req.Header.Set("Authorization", "Bearer "+secret)
		rec := httptest.NewRecorder()
		rt.ServeHTTP(rec, req)
		if rec.Code != 200 || calls.Load() != 2 || !strings.Contains(rec.Body.String(), `"repaired":true`) {
			t.Fatalf("dedup status=%d calls=%d body=%s", rec.Code, calls.Load(), rec.Body.String())
		}
	})

	cases := []struct {
		name       string
		p1, p2     string
		wantWindow string
	}{
		{
			name: "same-window continue conflict",
			p1:   `def response_headers(ctx): return {"continue": {"action": "retry_same"}}`,
			p2:   `def response_headers(ctx): return {"continue": {"action": "stop"}}`,
			wantWindow: string(policy.ResponseHeaders),
		},
		{
			name: "same-window repair conflict",
			p1:   `def response_headers(ctx): return {"continue": {"action": "retry_same"}, "repair": {"json": {"model": "wire", "v": 1}}}`,
			p2:   `def response_headers(ctx): return {"continue": {"action": "retry_same"}, "repair": {"json": {"model": "wire", "v": 2}}}`,
			wantWindow: string(policy.ResponseHeaders),
		},
		{
			name: "cross-window continue conflict stops immediately",
			p1: `def response_headers(ctx): return {"continue": {"action": "retry_same"}, "buffer": {"max_bytes": 512, "allow_passthrough": False}}
def response_body(ctx): return {"continue": {"action": "stop"}}`,
			p2:         `def response_body(ctx): fail("later policy must not run after cross-window conflict")`,
			wantWindow: string(policy.ResponseBody),
		},
		{
			name: "cross-window repair conflict",
			p1: `def response_headers(ctx): return {"continue": {"action": "retry_same"}, "repair": {"json": {"model": "wire", "v": 1}}, "buffer": {"max_bytes": 512, "allow_passthrough": False}}`,
			p2:         `def response_body(ctx): return {"repair": {"json": {"model": "wire", "v": 2}}}`,
			wantWindow: string(policy.ResponseBody),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store, _ := openMultiPolicyStore(t, "conflict.db")
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(503)
				_, _ = io.WriteString(w, `{"err":true}`)
			}))
			defer upstream.Close()

			id1 := addPolicy(t, store, tc.p1)
			id2 := addPolicy(t, store, tc.p2)
			_, secret, rt := setupMultiPolicyFixture(t, store, upstream.URL,
				[]database.PolicyBinding{{PolicyID: id1, Enabled: true}},
				[]database.PolicyBinding{{PolicyID: id2, Enabled: true}},
				nil,
				database.Routing{AllowRetries: true, AllowPossibleDuplicate: true, FailoverStatuses: []int{503}},
			)
			req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"wire"}`))
			req.Header.Set("Authorization", "Bearer "+secret)
			rec := httptest.NewRecorder()
			rt.ServeHTTP(rec, req)
			obs := drainObservation(t, rt)
			if rec.Code != 502 || len(obs.Attempts) != 1 || len(obs.Diagnostics) != 1 {
				t.Fatalf("status=%d attempts=%d diagnostics=%+v", rec.Code, len(obs.Attempts), obs.Diagnostics)
			}
			d := obs.Diagnostics[0]
			if d.Scope != "response" || d.Window != tc.wantWindow || d.Category != "invalid_output" || d.Attempt != 1 ||
				d.PolicyID != "" || d.OwnerKind != "" || d.OwnerID != "" || d.Position != 0 {
				t.Fatalf("unexpected conflict diagnostic: %+v", d)
			}
		})
	}
}

func TestMultiPolicyUnitBudgetAndPerFrameReset(t *testing.T) {
	origBudget := newPolicyUnitBudget
	t.Cleanup(func() { newPolicyUnitBudget = origBudget })

	burn := func(hook string, iters int) string {
		return "def " + hook + "(ctx):\n  s = 0\n  for i in range(" + strconv.Itoa(iters) + "):\n    s += i\n  return None\n"
	}

	// Cumulative budget exhaustion across entry, target, and response windows -> Scope attribution, not last policy.
	newPolicyUnitBudget = func() *policy.UnitBudget {
		return &policy.UnitBudget{Steps: 1200, InputBytes: 1 << 20, OutputBytes: 1 << 20, WallTime: 2 * time.Second}
	}

	for _, tc := range []struct {
		name        string
		hook        string
		entry       bool
		target      bool
		wantStatus  int
		wantScope   string
		wantAttempt int
	}{
		{"entry unit budget", "prepare_request", true, false, 400, "request_profile", 0},
		{"target unit budget", "prepare_request", false, true, 400, "target", 1},
		{"response unit budget", "response_headers", true, true, 502, "response", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, _ := openMultiPolicyStore(t, "budget.db")
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, `{}`)
			}))
			defer upstream.Close()

			p1 := addPolicy(t, store, burn(tc.hook, 80))
			p2 := addPolicy(t, store, burn(tc.hook, 80))
			p3 := addPolicy(t, store, burn(tc.hook, 80))
			var eb, ub, cb []database.PolicyBinding
			switch {
			case tc.entry && tc.target:
				eb = []database.PolicyBinding{{PolicyID: p1, Enabled: true}}
				ub = []database.PolicyBinding{{PolicyID: p2, Enabled: true}}
				cb = []database.PolicyBinding{{PolicyID: p3, Enabled: true}}
			case tc.entry:
				eb = []database.PolicyBinding{{PolicyID: p1, Enabled: true}, {PolicyID: p2, Enabled: true}, {PolicyID: p3, Enabled: true}}
			default:
				ub = []database.PolicyBinding{{PolicyID: p1, Enabled: true}, {PolicyID: p2, Enabled: true}}
				cb = []database.PolicyBinding{{PolicyID: p3, Enabled: true}}
			}
			_, secret, rt := setupMultiPolicyFixture(t, store, upstream.URL, eb, ub, cb, database.Routing{})
			req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"wire"}`))
			req.Header.Set("Authorization", "Bearer "+secret)
			rec := httptest.NewRecorder()
			rt.ServeHTTP(rec, req)
			obs := drainObservation(t, rt)
			if rec.Code != tc.wantStatus || len(obs.Diagnostics) != 1 {
				t.Fatalf("status=%d diagnostics=%+v", rec.Code, obs.Diagnostics)
			}
			d := obs.Diagnostics[0]
			if d.Scope != tc.wantScope || d.Category != "budget" || d.Attempt != tc.wantAttempt ||
				d.PolicyID != "" || d.OwnerKind != "" || d.Position != 0 {
				t.Fatalf("unexpected budget diagnostic: %+v", d)
			}
		})
	}

	// SSE per-frame independent unit budget: 2 policies use ~350 steps per frame (<500), 5 frames total (~1750 > 500) all succeed.
	t.Run("sse per-frame independent budget", func(t *testing.T) {
		store, _ := openMultiPolicyStore(t, "frame_budget.db")
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			for i := 1; i <= 5; i++ {
				_, _ = io.WriteString(w, "data: {\"n\":"+strconv.Itoa(i)+"}\n\n")
			}
		}))
		defer upstream.Close()

		p1 := addPolicy(t, store, burn("response_frame", 50))
		p2 := addPolicy(t, store, burn("response_frame", 50))
		_, secret, rt := setupMultiPolicyFixture(t, store, upstream.URL,
			[]database.PolicyBinding{{PolicyID: p1, Enabled: true}},
			[]database.PolicyBinding{{PolicyID: p2, Enabled: true}},
			nil,
			database.Routing{},
		)
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"wire"}`))
		req.Header.Set("Authorization", "Bearer "+secret)
		rec := httptest.NewRecorder()
		rt.ServeHTTP(rec, req)
		if rec.Code != 200 || strings.Count(rec.Body.String(), "data: ") != 5 {
			t.Fatalf("per-frame budget failed: status=%d body=%q", rec.Code, rec.Body.String())
		}
	})
}

func TestDisabledBindingEditPreservesPlanAndSkipsCompile(t *testing.T) {
	ctx := t.Context()
	store, dbPath := openMultiPolicyStore(t, "disabled.db")
	p1 := addPolicy(t, store, `def prepare_request(ctx): return None`)
	p2 := addPolicy(t, store, `def prepare_request(ctx): return None`)
	p3 := addPolicy(t, store, `def prepare_request(ctx): return None`)

	ids, secret, rt := setupMultiPolicyFixture(t, store, "http://127.0.0.1:1",
		[]database.PolicyBinding{
			{PolicyID: p1, Enabled: true, RecoveryMemory: true},
			{PolicyID: p2, Enabled: false, RecoveryMemory: false},
		},
		nil, nil, database.Routing{},
	)
	_, beforePlan, err := rt.pin(secret)
	if err != nil {
		t.Fatal(err)
	}
	beforeStage := beforePlan.entryMemory[0].stage

	// Move p2 before p1, toggle p2.RecoveryMemory while disabled, and add disabled p3.
	_, marks, err := store.GetRequestProfileForEdit(ctx, ids.RequestProfileID)
	if err != nil {
		t.Fatal(err)
	}
	state, err := rt.Change(ctx, func() error {
		_, err := store.UpdateRequestProfile(ctx, ids.RequestProfileID, database.RequestProfileEdit{
			PolicyBindings: &database.FieldEdit[[]database.PolicyBinding]{
				Baseline: marks.PolicyBindings,
				Value: []database.PolicyBinding{
					{PolicyID: p2, Enabled: false, RecoveryMemory: true},
					{PolicyID: p1, Enabled: true, RecoveryMemory: true},
					{PolicyID: p3, Enabled: false, RecoveryMemory: false},
				},
			},
		})
		return err
	}, func() []PublicationTarget { return []PublicationTarget{{Kind: "profile", ID: ids.RequestProfileID}} })
	if err != nil || state != Applied {
		t.Fatalf("disabled-only edit state=%s err=%v", state, err)
	}
	_, afterPlan, err := rt.pin(secret)
	if err != nil {
		t.Fatal(err)
	}
	if afterPlan != beforePlan {
		t.Fatal("disabled binding reorder/add switched active *plan pointer")
	}
	if afterPlan.entryMemory[0].stage != beforeStage {
		t.Fatal("disabled binding edit changed active memory Stage")
	}

	// Corrupt disabled-only p2 in SQLite directly; Refresh must NOT compile p2 or fail profile.
	direct, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer direct.Close()
	if _, err := direct.ExecContext(ctx, "UPDATE relay_policy_sources SET source = 'def broken(' WHERE id = ?", p2); err != nil {
		t.Fatal(err)
	}
	if err := rt.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	_, afterCorrupt, err := rt.pin(secret)
	if err != nil || afterCorrupt != beforePlan || rt.failed[ids.RequestProfileID] {
		t.Fatalf("disabled-only invalid policy affected active plan: err=%v failed=%v", err, rt.failed[ids.RequestProfileID])
	}
}

func TestMultiPolicyMemoryReorderDisableAndInFlightIsolation(t *testing.T) {
	ctx := t.Context()
	store, _ := openMultiPolicyStore(t, "mem_multi.db")
	inUpstream := make(chan struct{})
	releaseUpstream := make(chan struct{})
	var holdFirst atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if holdFirst.CompareAndSwap(true, false) {
			close(inUpstream)
			<-releaseUpstream
		}
		_, _ = io.WriteString(w, r.Header.Get("X-E1")+"|"+r.Header.Get("X-E2")+"|"+r.Header.Get("X-U1"))
	}))
	defer upstream.Close()

	memScript := func(header, tag string) string {
		return `def prepare_request(ctx):
    v = "empty" if ctx.memory == None else ctx.memory["v"]
    return {"headers": {"` + header + `": [v]}, "memory": {"action": "write", "scope": "independent", "evidence": "written", "data": {"v": "` + tag + `"}}}
def response_headers(ctx):
    return {"confirm_memory": ctx.pending_memory != None}
`
	}
	e1 := addPolicy(t, store, memScript("X-E1", "e1-saved"))
	e2 := addPolicy(t, store, memScript("X-E2", "e2-saved"))
	u1 := addPolicy(t, store, memScript("X-U1", "u1-saved"))

	ids, secret, rt := setupMultiPolicyFixture(t, store, upstream.URL,
		[]database.PolicyBinding{
			{PolicyID: e1, Enabled: true, RecoveryMemory: true},
			{PolicyID: e2, Enabled: true, RecoveryMemory: true},
		},
		[]database.PolicyBinding{{PolicyID: u1, Enabled: true, RecoveryMemory: true}},
		nil,
		database.Routing{SessionSources: []sessionkey.Source{{ID: "session", Kind: sessionkey.Header, Name: "X-Session"}}},
	)

	call := func() string {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"wire"}`))
		req.Header.Set("Authorization", "Bearer "+secret)
		req.Header.Set("X-Session", "s1")
		rec := httptest.NewRecorder()
		rt.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}

	// 1. First request writes independent memory for E1, E2, U1 without slot cross-talk.
	if got := call(); got != "empty|empty|empty" {
		t.Fatalf("first call=%q", got)
	}
	if got := call(); got != "e1-saved|e2-saved|u1-saved" {
		t.Fatalf("second call=%q", got)
	}

	// 2. Reorder [E2, E1]: both retain active Stage and memory.
	updateEntry := func(bindings []database.PolicyBinding) {
		t.Helper()
		_, marks, err := store.GetRequestProfileForEdit(ctx, ids.RequestProfileID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.UpdateRequestProfile(ctx, ids.RequestProfileID, database.RequestProfileEdit{
			PolicyBindings: &database.FieldEdit[[]database.PolicyBinding]{Baseline: marks.PolicyBindings, Value: bindings},
		}); err != nil {
			t.Fatal(err)
		}
		if err := rt.Refresh(ctx); err != nil {
			t.Fatal(err)
		}
	}
	updateEntry([]database.PolicyBinding{
		{PolicyID: e2, Enabled: true, RecoveryMemory: true},
		{PolicyID: e1, Enabled: true, RecoveryMemory: true},
	})
	if got := call(); got != "e1-saved|e2-saved|u1-saved" {
		t.Fatalf("after reorder=%q, want all retained", got)
	}

	// 3. Start in-flight request; while paused, disable E1 then re-enable E1.
	// In-flight finishes with old pinned plan, but its late adopt for E1 must be rejected.
	holdFirst.Store(true)
	inFlightDone := make(chan string, 1)
	go func() { inFlightDone <- call() }()
	<-inUpstream

	updateEntry([]database.PolicyBinding{
		{PolicyID: e2, Enabled: true, RecoveryMemory: true},
		{PolicyID: e1, Enabled: false, RecoveryMemory: true},
	})
	updateEntry([]database.PolicyBinding{
		{PolicyID: e2, Enabled: true, RecoveryMemory: true},
		{PolicyID: e1, Enabled: true, RecoveryMemory: true},
	})
	close(releaseUpstream)
	if got := <-inFlightDone; got != "e1-saved|e2-saved|u1-saved" {
		t.Fatalf("in-flight did not keep old pinned list/snapshot: %q", got)
	}
	// Next request: E1 was reset (and late write rejected), while continuously active E2 & U1 retained memory.
	if got := call(); got != "empty|e2-saved|u1-saved" {
		t.Fatalf("after disable/re-enable=%q, want empty|e2-saved|u1-saved", got)
	}
}

func TestSkippedHookPreservesEnabledPositionInDiagnostics(t *testing.T) {
	store, _ := openMultiPolicyStore(t, "pos.db")
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(503)
			return
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	defer upstream.Close()

	// Entry: [P0(disabled), P1(prepare_request only), P2(prepare_request only), P3(response_headers fails)]
	// Skipping P0 (disabled) and P1/P2 (missing response_headers) must report P3 at 1-based enabled position 3.
	pDisabled := addPolicy(t, store, `def response_headers(ctx): return None`)
	pNoResp1 := addPolicy(t, store, `def prepare_request(ctx): return None`)
	pNoResp2 := addPolicy(t, store, `def prepare_request(ctx): return None`)
	pRespFail := addPolicy(t, store, `def response_headers(ctx): fail("boom")`)

	ids, secret, rt := setupMultiPolicyFixture(t, store, upstream.URL,
		[]database.PolicyBinding{
			{PolicyID: pDisabled, Enabled: false},
			{PolicyID: pNoResp1, Enabled: true},
			{PolicyID: pNoResp2, Enabled: true},
			{PolicyID: pRespFail, Enabled: true},
		},
		nil, nil, database.Routing{},
	)
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"wire"}`))
	req.Header.Set("Authorization", "Bearer "+secret)
	rec := httptest.NewRecorder()
	rt.ServeHTTP(rec, req)
	obs := drainObservation(t, rt)
	if rec.Code != 502 || len(obs.Diagnostics) != 1 {
		t.Fatalf("status=%d diagnostics=%+v", rec.Code, obs.Diagnostics)
	}
	d := obs.Diagnostics[0]
	if d.OwnerKind != "request_profile" || d.OwnerID != strconv.FormatInt(ids.RequestProfileID, 10) ||
		d.Position != 3 || d.PolicyID != pRespFail || d.Revision == "" || d.Scope != "" || d.Attempt != 1 {
		t.Fatalf("unexpected entry position diagnostic: %+v", d)
	}

	// Target prepare_request failure on attempt 2 after retry: reports Attempt=2, OwnerKind="credential", Position=2.
	calls.Store(0)
	c1 := addPolicy(t, store, `def response_headers(ctx): return None`)
	c2FailOnAttempt2 := addPolicy(t, store, `def prepare_request(ctx):
    if ctx.previous_failure != None:
        fail("attempt2 fail")
`)
	ids2, secret2, rt2 := setupMultiPolicyFixture(t, store, upstream.URL,
		nil,
		nil,
		[]database.PolicyBinding{{PolicyID: c1, Enabled: true}, {PolicyID: c2FailOnAttempt2, Enabled: true}},
		database.Routing{AllowRetries: true, RetryMode: database.RetryModeFailoverFirst, FailoverStatuses: []int{503}},
	)
	req = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"wire"}`))
	req.Header.Set("Authorization", "Bearer "+secret2)
	rec = httptest.NewRecorder()
	rt2.ServeHTTP(rec, req)
	obs = drainObservation(t, rt2)
	if rec.Code != 400 || len(obs.Diagnostics) != 1 {
		t.Fatalf("attempt 2 target fail status=%d diagnostics=%+v", rec.Code, obs.Diagnostics)
	}
	d = obs.Diagnostics[0]
	if d.OwnerKind != "credential" || d.OwnerID != strconv.FormatInt(ids2.UpstreamCredentialID, 10) ||
		d.Position != 2 || d.PolicyID != c2FailOnAttempt2 || d.Attempt != 2 || d.Scope != "" {
		t.Fatalf("unexpected target attempt 2 diagnostic: %+v", d)
	}
}
