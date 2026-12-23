package gateway

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/policy"
)

func TestPolicyFactsAttemptAndCandidateCountsAcrossTransitions(t *testing.T) {
	ep := database.NativeEndpoint{Version: "v1", Operation: database.OperationMessages}

	var mu sync.Mutex
	var targetPrepHeaders []string
	var respHeaderSnapshots []string
	recordRespHeader := func(s string) {
		mu.Lock()
		respHeaderSnapshots = append(respHeaderSnapshots, s)
		mu.Unlock()
	}

	var aHits atomic.Int32
	serverA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		targetPrepHeaders = append(targetPrepHeaders, "A:"+req.Header.Get("X-Target-Facts"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "7")
		w.Header().Set("Set-Cookie", "secret=hidden")
		if aHits.Add(1) <= 2 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"err":"rate"}`)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"ok":"A"}`)
	}))
	defer serverA.Close()

	serverB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		targetPrepHeaders = append(targetPrepHeaders, "B:"+req.Header.Get("X-Target-Facts"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "9")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, `{"err":"bad_gw"}`)
	}))
	defer serverB.Close()

	serverC := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		targetPrepHeaders = append(targetPrepHeaders, "C:"+req.Header.Get("X-Target-Facts"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Upstream-Tag", "winner-c")
		w.Header().Set("Set-Cookie", "secret=hidden")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"ok":"C"}`)
	}))
	defer serverC.Close()

	routing := database.Routing{
		AllowRetries: true,
		MaxAttempts:  5,
		RetryRules: []database.RetryRule{
			{
				Statuses:               []int{429},
				Mode:                   database.RetryModeSameTargetFirst,
				SameTargetMaxAttempts:  2,
				SameTargetRetryDelayMs: retryIntPtr(5),
			},
			{
				Statuses: []int{502},
				Mode:     database.RetryModeFailoverOnly,
			},
		},
	}

	runtime, active, targetA := newTestGatewayRuntime(database.NativeAnthropic, ep, serverA.URL, "/messages", routing)

	// Entry policy verifies the 4 attempt/candidate facts are NOT present in entry prepare_request.
	active.entryPolicies = []*policy.Program{compileTestPolicy(t, `def prepare_request(ctx):
    for key in ["attempt", "max_attempts", "same_target_attempts", "remaining_candidates"]:
        if key in ctx.facts:
            fail("entry prepare_request must not expose " + key)
    return None
`)}

	// Target policy records facts in target prepare_request, response_headers, response_body, and attempt_result,
	// and verifies read-only ctx.headers in response_body and attempt_result.
	targetProg := compileTestPolicy(t, `def _tag(ctx):
    return str(ctx.facts["attempt"]) + "/" + str(ctx.facts["max_attempts"]) + "/" + str(ctx.facts["same_target_attempts"]) + "/" + str(ctx.facts["remaining_candidates"])

def prepare_request(ctx):
    return {"headers": {"X-Target-Facts": [_tag(ctx)]}}

def response_headers(ctx):
    return {
        "headers": {"X-Resp-Facts": [_tag(ctx)]},
        "buffer": {"max_bytes": 4096, "allow_passthrough": False},
    }

def response_body(ctx):
    if "set-cookie" in ctx.headers:
        fail("protected header leaked into response_body")
    if ctx.facts["status"] == 429 and ctx.headers.get("retry-after") != ["7"]:
        fail("expected retry-after=7 in response_body, got " + str(ctx.headers))
    if ctx.facts["status"] == 200 and ctx.headers.get("x-upstream-tag") != ["winner-c"]:
        fail("expected x-upstream-tag in response_body, got " + str(ctx.headers))
    if ctx.headers.get("x-resp-facts") != [_tag(ctx)]:
        fail("response_body facts mismatch: " + _tag(ctx) + " vs " + str(ctx.headers.get("x-resp-facts")))
    return {"body": {"json": {"ok": "C", "body_facts": _tag(ctx), "tag": ctx.headers.get("x-upstream-tag", [""])[0]}}}

def attempt_result(ctx):
    if "set-cookie" in ctx.headers:
        fail("protected header leaked into attempt_result")
    if ctx.headers.get("x-resp-facts") != [_tag(ctx)]:
        fail("attempt_result facts mismatch: " + _tag(ctx) + " vs " + str(ctx.headers.get("x-resp-facts")))
    return None
`)
	targetA.policies = []*policy.Program{targetProg}
	active.targets[0] = targetA

	makeBackup := func(offset int64, url string) target {
		b := targetA
		b.upstream.ID = targetA.upstream.ID + offset
		b.credential.ID = targetA.credential.ID + offset
		b.upstream.Connections = map[database.NativeInterface]database.UpstreamConnection{
			database.NativeAnthropic: {BaseURL: url, Endpoints: map[database.NativeEndpoint]string{ep: "/messages"}},
		}
		b.policies = []*policy.Program{targetProg}
		runtime.permissions[database.Restriction{Kind: database.RestrictUpstream, ID: b.upstream.ID}] = permission{enabled: true}
		runtime.permissions[database.Restriction{Kind: database.RestrictCredential, ID: b.credential.ID}] = permission{enabled: true}
		return b
	}
	targetB := makeBackup(1, serverB.URL)
	targetC := makeBackup(2, serverC.URL)
	active.targets = append(active.targets, targetB, targetC)
	active.routing.Selection = "priority"
	active.routing.UpstreamPriorities = map[int64]int{
		targetA.upstream.ID: 3,
		targetB.upstream.ID: 2,
		targetC.upstream.ID: 1,
	}

	resp := httptest.NewRecorder()
	runtime.ServeHTTP(resp, newTestRequest("/v1/messages", strings.NewReader(`{"model":"initial"}`)))
	recordRespHeader(resp.Header().Get("X-Resp-Facts"))

	// Expected transitions:
	// Attempt 1 on A: attempt=1, max=5, same_target=1, remaining=2 (B, C) -> 429 -> retry_same
	// Attempt 2 on A: attempt=2, max=5, same_target=2, remaining=2 (B, C) -> 429 -> perTargetLimit reached -> reselect B
	// Attempt 3 on B: attempt=3, max=5, same_target=1, remaining=1 (C)    -> 502 -> failover_only -> reselect C
	// Attempt 4 on C: attempt=4, max=5, same_target=1, remaining=0 ()     -> 200 -> commit
	wantPrep := []string{"A:1/5/1/2", "A:2/5/2/2", "B:3/5/1/1", "C:4/5/1/0"}
	if resp.Code != http.StatusOK || !slices.Equal(targetPrepHeaders, wantPrep) {
		t.Fatalf("status=%d body=%s targetPrep=%v, want 200 and %v", resp.Code, resp.Body, targetPrepHeaders, wantPrep)
	}
	if !strings.Contains(resp.Body.String(), `"body_facts":"4/5/1/0"`) || !strings.Contains(resp.Body.String(), `"tag":"winner-c"`) {
		t.Fatalf("unexpected response body: %s", resp.Body)
	}
	if respHeaderSnapshots[0] != "4/5/1/0" {
		t.Fatalf("final X-Resp-Facts=%q, want 4/5/1/0", respHeaderSnapshots[0])
	}
}

func TestPolicyFactsRemainingCandidatesReflectsIsolateInSameAttempt(t *testing.T) {
	ep := database.NativeEndpoint{Version: "v1", Operation: database.OperationMessages}

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Rate-Source", "upstream-1")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer upstream.Close()

	runtime, active, cred1 := newTestGatewayRuntime(database.NativeAnthropic, ep, upstream.URL, "/messages", database.Routing{MaxAttempts: 3})
	// Two credentials share the SAME upstream so an upstream-scoped isolate in response_headers
	// immediately makes cred2 unavailable, reducing remaining_candidates from 1 to 0 in response_body and attempt_result.
	cred2 := cred1
	cred2.credential.ID = cred1.credential.ID + 1
	runtime.permissions[database.Restriction{Kind: database.RestrictCredential, ID: cred2.credential.ID}] = permission{enabled: true}

	prog := compileTestPolicy(t, `def response_headers(ctx):
    if ctx.facts["remaining_candidates"] != 1:
        fail("expected remaining_candidates=1 before isolate, got " + str(ctx.facts["remaining_candidates"]))
    return {
        "buffer": {"max_bytes": 4096, "allow_passthrough": False},
        "isolate": {"scope": "upstream", "mode": "cooldown", "duration_ms": 60000, "reason": "upstream_busy"},
    }

def response_body(ctx):
    if ctx.facts["remaining_candidates"] != 0:
        fail("expected remaining_candidates=0 after isolate in response_body, got " + str(ctx.facts["remaining_candidates"]))
    if ctx.headers.get("x-rate-source") != ["upstream-1"]:
        fail("missing header in response_body")
    return {"body": {"json": {"remaining_after_isolate": ctx.facts["remaining_candidates"]}}}

def attempt_result(ctx):
    if ctx.facts["remaining_candidates"] != 0:
        fail("expected remaining_candidates=0 after isolate in attempt_result, got " + str(ctx.facts["remaining_candidates"]))
    return None
`)
	cred1.policies = []*policy.Program{prog}
	active.targets = []target{cred1, cred2}
	active.routing.Selection = "priority"
	active.routing.CredentialPriorities = map[int64]int{cred1.credential.ID: 2, cred2.credential.ID: 1}
	runtime.currentTargets = map[int64]target{
		cred1.credential.ID: cred1,
		cred2.credential.ID: cred2,
	}

	resp := httptest.NewRecorder()
	runtime.ServeHTTP(resp, newTestRequest("/v1/messages", strings.NewReader(`{"model":"initial"}`)))
	if resp.Code != http.StatusOK || !strings.Contains(resp.Body.String(), `"remaining_after_isolate":0`) {
		t.Fatalf("status=%d body=%s, want 200 with remaining_after_isolate=0", resp.Code, resp.Body)
	}
}

func TestPolicyHeadersInResponseFrameAndTransportAttemptResultAndMaxDelay30s(t *testing.T) {
	ep := database.NativeEndpoint{Version: "v1", Operation: database.OperationMessages}

	t.Run("response_frame reads response headers and facts", func(t *testing.T) {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("X-Stream-Meta", "s1")
			w.Header().Set("Set-Cookie", "secret=1")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "data: {\"chunk\":1}\n\n")
		}))
		defer upstream.Close()

		rt, active, sel := newTestGatewayRuntime(database.NativeAnthropic, ep, upstream.URL, "/messages", database.Routing{MaxAttempts: 4})
		sel.policies = []*policy.Program{compileTestPolicy(t, `def response_frame(ctx):
    if "set-cookie" in ctx.headers:
        fail("protected header leaked into response_frame")
    if ctx.headers.get("x-stream-meta") != ["s1"]:
        fail("missing x-stream-meta in response_frame: " + str(ctx.headers))
    if ctx.facts["attempt"] != 1 or ctx.facts["max_attempts"] != 4 or ctx.facts["same_target_attempts"] != 1 or ctx.facts["remaining_candidates"] != 0:
        fail("unexpected facts in response_frame: " + str(ctx.facts))
    return {"body": {"json": {"chunk": 1, "meta": ctx.headers["x-stream-meta"][0]}}}
`)}
		active.targets[0] = sel
		resp := httptest.NewRecorder()
		rt.ServeHTTP(resp, newTestRequest("/v1/messages", strings.NewReader(`{"model":"initial","stream":true}`)))
		if resp.Code != http.StatusOK || !strings.Contains(resp.Body.String(), `"meta":"s1"`) {
			t.Fatalf("status=%d body=%s, want 200 with meta s1", resp.Code, resp.Body)
		}
	})

	t.Run("transport failure attempt_result sees empty headers dict and accurate facts", func(t *testing.T) {
		closed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
		closedURL := closed.URL
		closed.Close()

		rt, active, sel := newTestGatewayRuntime(database.NativeAnthropic, ep, closedURL, "/messages", database.Routing{MaxAttempts: 2})
		sel.policies = []*policy.Program{compileTestPolicy(t, `def attempt_result(ctx):
    if ctx.headers != {}:
        fail("expected empty headers dict on transport failure, got " + str(ctx.headers))
    if ctx.facts["attempt"] != 1 or ctx.facts["max_attempts"] != 2 or ctx.facts["same_target_attempts"] != 1 or ctx.facts["remaining_candidates"] != 0:
        fail("unexpected facts on transport failure: " + str(ctx.facts))
    return {"continue": {"action": "stop"}}
`)}
		active.targets[0] = sel
		resp := httptest.NewRecorder()
		rt.ServeHTTP(resp, newTestRequest("/v1/messages", strings.NewReader(`{"model":"initial"}`)))
		if resp.Code != http.StatusBadGateway || !strings.Contains(resp.Body.String(), "upstream_failure") {
			t.Fatalf("status=%d body=%s, want 502 upstream_failure", resp.Code, resp.Body)
		}
	})

	t.Run("Starlark 30000ms continue delay succeeds and 30001ms fails policy", func(t *testing.T) {
		origWait := waitRetryDelay
		var waited time.Duration
		waitRetryDelay = func(_ context.Context, ready time.Time) bool {
			waited = time.Until(ready)
			return true
		}
		defer func() { waitRetryDelay = origWait }()

		var hits atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if hits.Add(1) == 1 {
				w.Header().Set("Retry-After", "30")
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"ok":true}`)
		}))
		defer upstream.Close()

		routing := database.Routing{AllowRetries: true, AllowPossibleDuplicate: true, MaxAttempts: 2}
		rt, active, sel := newTestGatewayRuntime(database.NativeAnthropic, ep, upstream.URL, "/messages", routing)
		sel.policies = []*policy.Program{compileTestPolicy(t, `def attempt_result(ctx):
    if ctx.facts.get("status") == 429 and ctx.headers.get("retry-after") == ["30"]:
        return {"continue": {"action": "retry_same", "delay_ms": 30000}}
    return None
`)}
		active.targets[0] = sel
		resp := httptest.NewRecorder()
		rt.ServeHTTP(resp, newTestRequest("/v1/messages", strings.NewReader(`{"model":"initial"}`)))
		if resp.Code != http.StatusOK || hits.Load() != 2 || waited < 29*time.Second {
			t.Fatalf("30000ms continue: status=%d hits=%d waited=%v, want 200, 2 hits, ~30s", resp.Code, hits.Load(), waited)
		}

		// 30001ms is rejected by policy output validation -> 502 policy_failure
		hits.Store(0)
		sel.policies = []*policy.Program{compileTestPolicy(t, `def attempt_result(ctx):
    if ctx.facts.get("status") == 429:
        return {"continue": {"action": "retry_same", "delay_ms": 30001}}
    return None
`)}
		active.targets[0] = sel
		resp2 := httptest.NewRecorder()
		rt.ServeHTTP(resp2, newTestRequest("/v1/messages", strings.NewReader(`{"model":"initial"}`)))
		if resp2.Code != http.StatusBadGateway || !strings.Contains(resp2.Body.String(), "policy_failure") || hits.Load() != 1 {
			t.Fatalf("30001ms continue: status=%d body=%s hits=%d, want 502 policy_failure and 1 hit", resp2.Code, resp2.Body, hits.Load())
		}
	})
}
