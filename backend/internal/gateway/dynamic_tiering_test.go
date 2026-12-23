package gateway

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/observation"
	"relay-leaf/backend/internal/policy"
)

func makeTestTarget(uid, cid int64, prio, weight int, rt database.UpstreamRuntime) target {
	rt.Priority = prio
	rt.Weight = weight
	return target{
		upstream: database.Upstream{
			ID:         uid,
			Generation: 1,
			UpstreamConfig: database.UpstreamConfig{
				RuntimeSettings: rt,
			},
		},
		credential: database.ExecutionCredential{
			UpstreamCredential: database.UpstreamCredential{
				ID:         cid,
				UpstreamID: uid,
				Generation: 1,
				Weight:     weight,
			},
		},
	}
}

func i64p(v int64) *int64 { return &v }

func isTargetSuspended(r *Runtime, selected target, op operation, model string) bool {
	_, suspended := r.targetBlockStatus(selected, op, model)
	return suspended
}

func TestDynamicHealthShortWindowAndTiering(t *testing.T) {
	tracker := newDynamicHealthTracker()
	now := time.Now().UTC()

	// 1. Error rate excludes canceled attempts; TTFB EMA; streaming tokens/s filters short replies.
	k1 := dynamicHealthKey{credentialID: 1, native: database.NativeOpenAI, wireModel: "gpt-4o"}
	tracker.record(observation.Attempt{
		UpstreamID: 10, CredentialID: 1, Native: "openai", WireModel: "gpt-4o",
		Status: 200, ResponseMode: "sse",
		StartedAt: now.Add(-2 * time.Second), FinishedAt: now.Add(-1 * time.Second),
		TTFBMs: i64p(200), TTFTMs: i64p(200),
		Usage: &observation.Usage{Counters: map[string]observation.Counter{
			"output": {Value: "8"}, // < 16 tokens: filtered out
		}},
	})
	tracker.record(observation.Attempt{
		UpstreamID: 10, CredentialID: 1, Native: "openai", WireModel: "gpt-4o",
		Status: 500, Canceled: true, // canceled: excluded from error rate denominator
		StartedAt: now.Add(-1 * time.Second), FinishedAt: now,
	})
	snap1, deg1 := tracker.targetSnapshot(k1, now)
	if snap1.SampleCount != 1 || snap1.ErrorRate != 0 || deg1 {
		t.Fatalf("unexpected snap1: %+v degraded=%v", snap1, deg1)
	}
	if snap1.TokensPerSec != nil {
		t.Fatalf("expected short reply (<16 tokens) to be filtered out, got %v", *snap1.TokensPerSec)
	}
	if snap1.SmoothedTTFBMs == nil || *snap1.SmoothedTTFBMs != 200 {
		t.Fatalf("expected smoothed TTFB 200, got %v", snap1.SmoothedTTFBMs)
	}

	// Valid streaming sample using observation unified role key "output" (>= 16 tokens, 800ms generation -> 50 tok/s)
	tracker.record(observation.Attempt{
		UpstreamID: 10, CredentialID: 1, Native: "openai", WireModel: "gpt-4o",
		Status: 200, ResponseMode: "sse", State: "ended",
		StartedAt: now.Add(-1000 * time.Millisecond), FinishedAt: now,
		TTFBMs: i64p(200), TTFTMs: i64p(200),
		Usage: &observation.Usage{Counters: map[string]observation.Counter{
			"output": {Value: "40"},
		}},
	})
	snap1, _ = tracker.targetSnapshot(k1, now)
	if snap1.TokensPerSec == nil || *snap1.TokensPerSec < 49.0 || *snap1.TokensPerSec > 51.0 {
		t.Fatalf("expected ~50 tok/s from unified 'output' role key, got %v", snap1.TokensPerSec)
	}

	// Incomplete streaming attempt or raw branch (empty wire_model) must not pollute TPS/snapshots.
	kInc := dynamicHealthKey{credentialID: 99, native: database.NativeOpenAI, wireModel: "gpt-4o"}
	tracker.record(observation.Attempt{
		UpstreamID: 10, CredentialID: 99, Native: "openai", WireModel: "gpt-4o",
		Status: 200, ResponseMode: "sse", State: "incomplete",
		StartedAt: now.Add(-1000 * time.Millisecond), FinishedAt: now,
		TTFBMs: i64p(100), TTFTMs: i64p(100),
		Usage: &observation.Usage{Counters: map[string]observation.Counter{
			"output": {Value: "80", Incomplete: true},
		}},
	})
	if snapInc, _ := tracker.targetSnapshot(kInc, now); snapInc.TokensPerSec != nil {
		t.Fatalf("expected incomplete SSE attempt to skip TPS, got %v", *snapInc.TokensPerSec)
	}
	tracker.record(observation.Attempt{
		UpstreamID: 10, CredentialID: 99, Native: "openai", WireModel: "",
		Status: 200, ResponseMode: "sse", State: "ended",
		StartedAt: now.Add(-1000 * time.Millisecond), FinishedAt: now,
		TTFBMs: i64p(100), TTFTMs: i64p(100),
		Usage: &observation.Usage{Counters: map[string]observation.Counter{
			"output": {Value: "80"},
		}},
	})
	if snapRaw, _ := tracker.targetSnapshot(dynamicHealthKey{credentialID: 99, native: database.NativeOpenAI, wireModel: ""}, now); snapRaw.SampleCount != 0 || snapRaw.TokensPerSec != nil {
		t.Fatalf("expected raw attempt with empty wire_model to be skipped, got %+v", snapRaw)
	}

	// Real observation.Capture producing unified "output" role across OpenAI / Anthropic / Gemini SSE streams.
	captureCases := []struct {
		name      string
		credID    int64
		native    string
		operation string
		payload   string
		wantTPS   float64
	}{
		{
			name:      "openai chat completions SSE",
			credID:    201,
			native:    "openai",
			operation: "chat_completions",
			payload: "data: {\"model\":\"gpt-4o\",\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\n\n" +
				"data: {\"model\":\"gpt-4o\",\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":40,\"total_tokens\":50}}\n\n" +
				"data: [DONE]\n\n",
			wantTPS: 50.0,
		},
		{
			name:      "anthropic messages SSE",
			credID:    202,
			native:    "anthropic",
			operation: "messages",
			payload: "event: message_start\ndata: {\"message\":{\"model\":\"claude\",\"usage\":{\"input_tokens\":10,\"output_tokens\":0}}}\n\n" +
				"event: message_delta\ndata: {\"usage\":{\"output_tokens\":80}}\n\n" +
				"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
			wantTPS: 100.0,
		},
		{
			name:      "gemini streamGenerateContent SSE",
			credID:    203,
			native:    "gemini",
			operation: "stream_generate_content",
			payload: "data: {\"modelVersion\":\"gemini-2.5\",\"usageMetadata\":{\"promptTokenCount\":12,\"candidatesTokenCount\":24,\"totalTokenCount\":36}}\n\n",
			wantTPS: 30.0,
		},
	}
	for _, tc := range captureCases {
		cap := observation.NewCapture(tc.native, tc.operation, "text/event-stream", "", http.StatusOK)
		_, _ = cap.Write([]byte(tc.payload))
		rep := cap.Finish(true, http.StatusOK)
		if rep.Usage == nil || rep.Usage.Counters["output"].Value == "" {
			t.Fatalf("%s: expected capture to populate unified 'output' counter, got %+v", tc.name, rep.Usage)
		}
		tracker.record(observation.Attempt{
			UpstreamID: 20, CredentialID: tc.credID, Native: tc.native, Operation: tc.operation, WireModel: "m-cap",
			Status: http.StatusOK, ResponseMode: "sse", State: "ended",
			StartedAt: now.Add(-1000 * time.Millisecond), FinishedAt: now,
			TTFBMs: i64p(200), TTFTMs: i64p(200),
			Usage: rep.Usage, Report: rep,
		})
		snapCap, _ := tracker.targetSnapshot(dynamicHealthKey{
			credentialID: tc.credID, native: database.NativeInterface(tc.native), wireModel: "m-cap",
		}, now)
		if snapCap.TokensPerSec == nil || *snapCap.TokensPerSec < tc.wantTPS-1.0 || *snapCap.TokensPerSec > tc.wantTPS+1.0 {
			t.Fatalf("%s: expected ~%.1f tok/s, got %+v", tc.name, tc.wantTPS, snapCap.TokensPerSec)
		}
	}

	// Verify TPS-driven relative pool tiering (identical TTFB, differentiated by tokens/s from "output" key).
	tpsPool := []candidateModel{
		{target: makeTestTarget(21, 301, 0, 1, database.UpstreamRuntime{}), wire: "m-tps"},
		{target: makeTestTarget(22, 302, 0, 1, database.UpstreamRuntime{}), wire: "m-tps"},
		{target: makeTestTarget(23, 303, 0, 1, database.UpstreamRuntime{}), wire: "m-tps"},
	}
	// Median TPS = 50 (40 tok / 0.8s). 301: 100 tok/s (fast), 302: 50 tok/s (normal), 303: 25 tok/s (slow).
	tracker.record(observation.Attempt{
		UpstreamID: 21, CredentialID: 301, Native: "openai", WireModel: "m-tps",
		Status: 200, ResponseMode: "sse", State: "ended",
		StartedAt: now.Add(-1000 * time.Millisecond), FinishedAt: now, TTFBMs: i64p(200), TTFTMs: i64p(200),
		Usage: &observation.Usage{Counters: map[string]observation.Counter{"output": {Value: "80"}}},
	})
	tracker.record(observation.Attempt{
		UpstreamID: 22, CredentialID: 302, Native: "openai", WireModel: "m-tps",
		Status: 200, ResponseMode: "sse", State: "ended",
		StartedAt: now.Add(-1000 * time.Millisecond), FinishedAt: now, TTFBMs: i64p(200), TTFTMs: i64p(200),
		Usage: &observation.Usage{Counters: map[string]observation.Counter{"output": {Value: "40"}}},
	})
	tracker.record(observation.Attempt{
		UpstreamID: 23, CredentialID: 303, Native: "openai", WireModel: "m-tps",
		Status: 200, ResponseMode: "sse", State: "ended",
		StartedAt: now.Add(-1000 * time.Millisecond), FinishedAt: now, TTFBMs: i64p(200), TTFTMs: i64p(200),
		Usage: &observation.Usage{Counters: map[string]observation.Counter{"output": {Value: "20"}}},
	})
	tpsTiers := tracker.classifyPoolTiers(tpsPool, database.NativeOpenAI, now)
	if tpsTiers[dynamicHealthKey{301, database.NativeOpenAI, "m-tps"}] != HealthTierFast {
		t.Fatalf("expected 301 fast by TPS, got %s", tpsTiers[dynamicHealthKey{301, database.NativeOpenAI, "m-tps"}])
	}
	if tpsTiers[dynamicHealthKey{302, database.NativeOpenAI, "m-tps"}] != HealthTierNormal {
		t.Fatalf("expected 302 normal by TPS, got %s", tpsTiers[dynamicHealthKey{302, database.NativeOpenAI, "m-tps"}])
	}
	if tpsTiers[dynamicHealthKey{303, database.NativeOpenAI, "m-tps"}] != HealthTierSlow {
		t.Fatalf("expected 303 slow by TPS, got %s", tpsTiers[dynamicHealthKey{303, database.NativeOpenAI, "m-tps"}])
	}

	// 2. Absolute degradation: error rate >= 0.50 with >= 3 samples.
	kDeg := dynamicHealthKey{credentialID: 2, native: database.NativeOpenAI, wireModel: "gpt-4o"}
	for _, status := range []int{200, 502, 429} {
		tracker.record(observation.Attempt{
			UpstreamID: 10, CredentialID: 2, Native: "openai", WireModel: "gpt-4o",
			Status: status, StartedAt: now.Add(-1 * time.Second), FinishedAt: now,
		})
	}
	snapDeg, isDeg := tracker.targetSnapshot(kDeg, now)
	if !isDeg || snapDeg.SampleCount != 3 {
		t.Fatalf("expected degraded target, got snap=%+v degraded=%v", snapDeg, isDeg)
	}

	// 3. Relative pool tiering: fast vs normal vs slow.
	pool := []candidateModel{
		{target: makeTestTarget(1, 101, 0, 1, database.UpstreamRuntime{}), wire: "m"},
		{target: makeTestTarget(2, 102, 0, 1, database.UpstreamRuntime{}), wire: "m"},
		{target: makeTestTarget(3, 103, 0, 1, database.UpstreamRuntime{}), wire: "m"},
	}
	// Median TTFB = 1000ms. 101: 300ms (fast: <=700 & diff>=200), 102: 1000ms (normal), 103: 1800ms (slow: >=1300 & diff>=200)
	tracker.record(observation.Attempt{UpstreamID: 1, CredentialID: 101, Native: "openai", WireModel: "m", Status: 200, TTFBMs: i64p(300), FinishedAt: now})
	tracker.record(observation.Attempt{UpstreamID: 2, CredentialID: 102, Native: "openai", WireModel: "m", Status: 200, TTFBMs: i64p(1000), FinishedAt: now})
	tracker.record(observation.Attempt{UpstreamID: 3, CredentialID: 103, Native: "openai", WireModel: "m", Status: 200, TTFBMs: i64p(1800), FinishedAt: now})

	tiers := tracker.classifyPoolTiers(pool, database.NativeOpenAI, now)
	if tiers[dynamicHealthKey{101, database.NativeOpenAI, "m"}] != HealthTierFast {
		t.Fatalf("expected 101 fast, got %s", tiers[dynamicHealthKey{101, database.NativeOpenAI, "m"}])
	}
	if tiers[dynamicHealthKey{102, database.NativeOpenAI, "m"}] != HealthTierNormal {
		t.Fatalf("expected 102 normal, got %s", tiers[dynamicHealthKey{102, database.NativeOpenAI, "m"}])
	}
	if tiers[dynamicHealthKey{103, database.NativeOpenAI, "m"}] != HealthTierSlow {
		t.Fatalf("expected 103 slow, got %s", tiers[dynamicHealthKey{103, database.NativeOpenAI, "m"}])
	}
}

func TestEscalatingCooldownAutoSuspendAndClear(t *testing.T) {
	rt := NewRuntime(nil)
	op := operation{native: database.NativeOpenAI, endpoint: database.NativeEndpoint{Version: "v1", Operation: database.OperationChatCompletions}}
	rtCfg := database.UpstreamRuntime{
		CooldownMilliseconds:     1000,
		CooldownStatuses:         []int{429, 500},
		CooldownTransportFailure: true,
	}
	t1 := makeTestTarget(1, 11, 0, 1, rtCfg)
	t2 := makeTestTarget(1, 12, 0, 1, rtCfg)
	rt.mu.Lock()
	rt.currentTargets = map[int64]target{11: t1, 12: t2}
	rt.permissions = map[database.Restriction]permission{
		{Kind: database.RestrictUpstream, ID: 1}:    {enabled: true, generation: 1},
		{Kind: database.RestrictCredential, ID: 11}: {enabled: true, generation: 1},
		{Kind: database.RestrictCredential, ID: 12}: {enabled: true, generation: 1},
	}
	rt.mu.Unlock()

	// Escalating cooldown: level 1 (1s) -> level 2 (2s) -> 2xx resets streak.
	rt.noteUpstreamOutcome(t1, op, "gpt-4o", 429)
	key1 := securityKey(t1, op, "gpt-4o")
	rt.mu.Lock()
	st1 := rt.cooldowns[key1]
	rt.mu.Unlock()
	if st1.level != 1 || st1.kind != CooldownKindCooldown {
		t.Fatalf("expected level 1 cooldown, got %+v", st1)
	}

	rt.noteUpstreamOutcome(t1, op, "gpt-4o", 500)
	rt.mu.Lock()
	st2 := rt.cooldowns[key1]
	rt.mu.Unlock()
	if st2.level != 2 || !st2.until.After(st1.until) {
		t.Fatalf("expected level 2 longer cooldown, got %+v vs %+v", st2, st1)
	}

	// 2xx resets consecutive failure streak.
	rt.noteUpstreamOutcome(t1, op, "gpt-4o", 200)
	rt.ClearCooldowns(CooldownClearSelector{CredentialID: 11, NativeInterface: op.native, Version: "v1", Operation: op.endpoint.Operation, WireModel: "gpt-4o"})
	rt.noteUpstreamOutcome(t1, op, "gpt-4o", 429)
	rt.mu.Lock()
	stReset := rt.cooldowns[key1]
	rt.mu.Unlock()
	if stReset.level != 1 {
		t.Fatalf("expected streak reset to level 1 after 2xx, got %d", stReset.level)
	}

	// Fatal 401 -> credential suspend; blocks all models on cred 11.
	rt.noteUpstreamOutcome(t1, op, "gpt-4o", 401)
	if rt.available(t1, op, "gpt-4o") || rt.available(t1, op, "other-model") {
		t.Fatalf("expected credential 11 to be blocked for all models after 401")
	}
	if !isTargetSuspended(rt, t1, op, "gpt-4o") {
		t.Fatalf("expected t1 to be suspended")
	}

	// Fatal 404 + model_not_found -> target suspend on cred 12 only for that model.
	rt.noteUpstreamErrorCode(t2, op, "missing-model", 404, "model_not_found")
	if rt.available(t2, op, "missing-model") {
		t.Fatalf("expected missing-model suspended on cred 12")
	}
	if !rt.available(t2, op, "gpt-4o") {
		t.Fatalf("expected other model still available on cred 12")
	}

	// Failover skips same-target retry when target is suspended.
	routing := database.Routing{
		AllowRetries:          true,
		FailoverStatuses:      []int{401},
		RetryMode:             database.RetryModeSameTargetFirst,
		SameTargetMaxAttempts: 3,
	}
	next := acceptedContinuation(routing, policy.Result{}, attemptFailure{status: 401}, continuationContext{
		currentAttempts:      func() int { return 1 },
		hasReselectCandidate: func() bool { return true },
		currentBlock:         func() (time.Duration, bool) { return rt.targetBlockRemaining(t1, op, "gpt-4o", time.Now()) },
	})
	if next == nil || next.plan.Action != policy.Reselect {
		t.Fatalf("expected failover to skip RetrySame and Reselect when suspended, got %+v", next)
	}

	// Clear by credential_id clears cred 11's cooldown + suspend.
	if n := rt.ClearCooldowns(CooldownClearSelector{CredentialID: 11}); n != 2 {
		t.Fatalf("expected 2 entries cleared for cred 11, got %d", n)
	}
	if n := rt.ClearCooldowns(CooldownClearSelector{CredentialID: 11}); n != 0 {
		t.Fatalf("expected idempotent 0 on second clear, got %d", n)
	}
	if !rt.available(t1, op, "gpt-4o") {
		t.Fatalf("expected t1 available after clear")
	}

	// Clear by upstream_id clears remaining cred 12 target suspend.
	if n := rt.ClearCooldowns(CooldownClearSelector{UpstreamID: 1}); n != 1 {
		t.Fatalf("expected 1 entry cleared for upstream 1, got %d", n)
	}
}

func TestHybridDynamicTieringSelection(t *testing.T) {
	rt := NewRuntime(nil)
	now := time.Now().UTC()

	cFast := candidateModel{target: makeTestTarget(1, 1, 10, 1, database.UpstreamRuntime{}), wire: "m"}
	cSlow := candidateModel{target: makeTestTarget(2, 2, 10, 100, database.UpstreamRuntime{}), wire: "m"}
	cDeg := candidateModel{target: makeTestTarget(3, 3, 10, 100, database.UpstreamRuntime{}), wire: "m"}
	cLowPrioFast := candidateModel{target: makeTestTarget(4, 4, 1, 100, database.UpstreamRuntime{}), wire: "m"}

	rt.dynamicHealth.record(observation.Attempt{UpstreamID: 1, CredentialID: 1, Native: "openai", WireModel: "m", Status: 200, TTFBMs: i64p(200), FinishedAt: now})
	rt.dynamicHealth.record(observation.Attempt{UpstreamID: 2, CredentialID: 2, Native: "openai", WireModel: "m", Status: 200, TTFBMs: i64p(1500), FinishedAt: now})
	rt.dynamicHealth.record(observation.Attempt{UpstreamID: 4, CredentialID: 4, Native: "openai", WireModel: "m", Status: 200, TTFBMs: i64p(100), FinishedAt: now})
	for range 3 {
		rt.dynamicHealth.record(observation.Attempt{UpstreamID: 3, CredentialID: 3, Native: "openai", WireModel: "m", Status: 500, FinishedAt: now})
	}

	routing := database.Routing{Selection: "priority", DynamicTiering: true, SoftAffinity: true}

	// 1. Static priority is never preempted; degraded is excluded; fast beats slow despite lower weight.
	for range 20 {
		chosen, ok := selectCandidateDynamic([]candidateModel{cFast, cSlow, cDeg, cLowPrioFast}, routing, database.NativeOpenAI, rt.dynamicHealth, now)
		if !ok || chosen.credential.ID != 1 {
			t.Fatalf("expected cFast (id=1), got ok=%v id=%d", ok, chosen.credential.ID)
		}
	}

	// 2. Soft affinity: kept on slow healthy target, broken on degraded target.
	guard := affinityGuard{active: true, unlock: func() {}}
	rt.rememberAffinity(guard, cSlow)
	chosen, ok := rt.selectWithAffinity(guard, []candidateModel{cFast, cSlow, cDeg}, routing, database.NativeOpenAI)
	if !ok || chosen.credential.ID != 2 {
		t.Fatalf("expected affinity to stay on healthy slow target (id=2), got ok=%v id=%d", ok, chosen.credential.ID)
	}

	rt.rememberAffinity(guard, cDeg)
	chosen, ok = rt.selectWithAffinity(guard, []candidateModel{cFast, cSlow, cDeg}, routing, database.NativeOpenAI)
	if !ok || chosen.credential.ID != 1 {
		t.Fatalf("expected affinity to break on degraded target and pick cFast (id=1), got ok=%v id=%d", ok, chosen.credential.ID)
	}
}

func TestGatewayPolicyRuntimeHealthAndIsolate(t *testing.T) {
	rt := NewRuntime(nil)
	op := operation{native: database.NativeOpenAI, endpoint: database.NativeEndpoint{Version: "v1", Operation: database.OperationChatCompletions}}
	t1 := makeTestTarget(1, 11, 0, 1, database.UpstreamRuntime{})
	rt.mu.Lock()
	rt.currentTargets = map[int64]target{11: t1}
	rt.permissions = map[database.Restriction]permission{
		{Kind: database.RestrictUpstream, ID: 1}:    {enabled: true, generation: 1},
		{Kind: database.RestrictCredential, ID: 11}: {enabled: true, generation: 1},
	}
	rt.mu.Unlock()

	prog, err := policy.Compile("isolate.star", `
def response_headers(ctx):
    if ctx.runtime_health == None or ctx.runtime_health["tier"] != "normal":
        fail("unexpected runtime_health")
    return {"isolate": {"scope": "credential", "mode": "suspend", "reason": "policy_ban"}}
`)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}

	rp := responsePolicy{
		runtime:      rt,
		selected:     t1,
		upstreamID:   1,
		credentialID: 11,
		programs:     []*policy.Program{prog},
		op:           op,
		model:        "gpt-4o",
	}
	res, err := rp.run(context.Background(), policy.ResponseHeaders, &http.Response{StatusCode: 200, Header: make(http.Header)}, nil)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if res.Isolate == nil || res.Isolate.Reason != "policy_ban" {
		t.Fatalf("expected isolate result, got %+v", res.Isolate)
	}
	if rt.available(t1, op, "gpt-4o") {
		t.Fatalf("expected credential 11 to be suspended after policy isolate")
	}
	h := rt.Health(time.Now().UTC(), 1)
	if len(h.Cooldowns) != 1 || h.Cooldowns[0].Kind != CooldownKindSuspend || h.Cooldowns[0].Scope != CooldownScopeCredential || h.Cooldowns[0].Reason != "policy_ban" {
		t.Fatalf("unexpected health cooldowns: %+v", h.Cooldowns)
	}
	if len(h.Credentials) != 1 || h.Credentials[0].HealthTier != HealthTierSuspended || h.Credentials[0].ActiveSuspensions != 1 {
		t.Fatalf("unexpected credential health: %+v", h.Credentials)
	}
}

func TestGatewayEndToEndStreamingTPSAndPrepareRequestRuntimeHealth(t *testing.T) {
	store, _ := openMultiPolicyStore(t, "dynamic_e2e.db")

	var gotEntryHealth, gotUpstreamHealth, gotCredHealth, gotCredModel string
	var callNum int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callNum++
		gotEntryHealth = r.Header.Get("X-Entry-Health")
		gotUpstreamHealth = r.Header.Get("X-Upstream-Health")
		gotCredHealth = r.Header.Get("X-Cred-Health")
		gotCredModel = r.Header.Get("X-Cred-Model")
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "event: message_start\ndata: {\"message\":{\"model\":\"wire\",\"usage\":{\"input_tokens\":10,\"output_tokens\":0}}}\n\n")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		// Ensure measurable generation duration after first event for TokensPerSec calculation.
		time.Sleep(40 * time.Millisecond)
		_, _ = io.WriteString(w, "event: message_delta\ndata: {\"usage\":{\"output_tokens\":40}}\n\n")
		_, _ = io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	}))
	defer upstream.Close()

	entryPolicyID := addPolicy(t, store, `
def prepare_request(ctx):
    if ctx.runtime_health != None:
        fail("entry prepare_request must see runtime_health == None")
    return {"headers": {"X-Entry-Health": ["none"]}}
`)
	upstreamPolicyID := addPolicy(t, store, `
def prepare_request(ctx):
    h = ctx.runtime_health
    if h == None:
        fail("upstream target prepare_request must see runtime_health")
    tag = h["tier"] + ":" + str(h["sample_count"]) + ":" + ("tps" if h["tokens_per_sec"] != None else "notps")
    # Also rewrite model on second call to verify credential policy sees refreshed model view.
    if ctx.facts["model"] == "wire-switch":
        return {"headers": {"X-Upstream-Health": [tag]}, "model": "wire"}
    return {"headers": {"X-Upstream-Health": [tag]}}
`)
	credPolicyID := addPolicy(t, store, `
def prepare_request(ctx):
    h = ctx.runtime_health
    if h == None:
        fail("credential target prepare_request must see runtime_health")
    tag = h["tier"] + ":" + str(h["sample_count"]) + ":" + ("tps" if h["tokens_per_sec"] != None else "notps")
    return {"headers": {"X-Cred-Health": [tag], "X-Cred-Model": [ctx.facts["model"]]}}

def attempt_result(ctx):
    h = ctx.runtime_health
    if h == None:
        fail("attempt_result must see runtime_health")
    if ctx.facts.get("wire_model") == "trigger-isolate":
        return {"isolate": {"scope": "target", "mode": "cooldown", "duration_ms": 60000, "reason": "attempt_slow"}}
    return None
`)

	ids, secret, rt := setupMultiPolicyFixture(t, store, upstream.URL,
		[]database.PolicyBinding{{PolicyID: entryPolicyID, Enabled: true}},
		[]database.PolicyBinding{{PolicyID: upstreamPolicyID, Enabled: true}},
		[]database.PolicyBinding{{PolicyID: credPolicyID, Enabled: true}},
		database.Routing{},
	)

	send := func(model string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"`+model+`","stream":true}`))
		req.Header.Set("x-api-key", secret)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		rt.ServeHTTP(rec, req)
		return rec
	}

	// Call 1: streaming call on "wire" -> records real observation.Capture "output" usage and TPS.
	rec1 := send("wire")
	if rec1.Code != http.StatusOK {
		t.Fatalf("call 1 status = %d: %s", rec1.Code, rec1.Body.String())
	}
	if gotEntryHealth != "none" || gotUpstreamHealth != "normal:0:notps" || gotCredHealth != "normal:0:notps" {
		t.Fatalf("call 1 headers: entry=%q upstream=%q cred=%q", gotEntryHealth, gotUpstreamHealth, gotCredHealth)
	}

	// Verify GET /runtime/health short_window.tokens_per_sec is populated from the real gateway SSE attempt.
	h := rt.Health(time.Now().UTC(), ids.UpstreamID)
	if len(h.Upstreams) != 1 || h.Upstreams[0].ShortWindow == nil || h.Upstreams[0].ShortWindow.TokensPerSec == nil || *h.Upstreams[0].ShortWindow.TokensPerSec <= 0 {
		t.Fatalf("expected upstream short_window.tokens_per_sec > 0 after SSE call, got %+v", h.Upstreams)
	}
	if len(h.Credentials) != 1 || h.Credentials[0].ShortWindow == nil || h.Credentials[0].ShortWindow.TokensPerSec == nil || *h.Credentials[0].ShortWindow.TokensPerSec <= 0 {
		t.Fatalf("expected credential short_window.tokens_per_sec > 0 after SSE call, got %+v", h.Credentials)
	}

	// Call 2: starts as "wire-switch" (0 samples), upstream policy rewrites model to "wire" (1 sample with TPS),
	// so credential prepare_request sees updated runtime_health for "wire" (sample_count=1 and tokens_per_sec present).
	rec2 := send("wire-switch")
	if rec2.Code != http.StatusOK {
		t.Fatalf("call 2 status = %d: %s", rec2.Code, rec2.Body.String())
	}
	if gotEntryHealth != "none" {
		t.Fatalf("call 2 entry health = %q, want none", gotEntryHealth)
	}
	if gotUpstreamHealth != "normal:0:notps" {
		t.Fatalf("call 2 upstream health = %q, want normal:0:notps (before model rewrite)", gotUpstreamHealth)
	}
	if gotCredHealth != "normal:1:tps" || gotCredModel != "wire" {
		t.Fatalf("call 2 credential health = %q model = %q, want normal:1:tps and wire (after model rewrite)", gotCredHealth, gotCredModel)
	}

	// Call 3: attempt_result reads runtime_health and installs target cooldown via isolate action.
	rec3 := send("trigger-isolate")
	if rec3.Code != http.StatusOK {
		t.Fatalf("call 3 status = %d: %s", rec3.Code, rec3.Body.String())
	}
	hAfter := rt.Health(time.Now().UTC(), ids.UpstreamID)
	foundIsolate := false
	for _, cd := range hAfter.Cooldowns {
		if cd.Scope == CooldownScopeTarget && cd.Kind == CooldownKindCooldown && cd.WireModel == "trigger-isolate" && cd.Trigger == "policy_isolate" && cd.Reason == "attempt_slow" {
			foundIsolate = true
		}
	}
	if !foundIsolate {
		t.Fatalf("expected target cooldown installed by attempt_result isolate, got %+v", hAfter.Cooldowns)
	}

	// Verify target prepare_request cannot mutate ctx.runtime_health nor return isolate.
	mutatePolicyID := addPolicy(t, store, `
def prepare_request(ctx):
    ctx.runtime_health["tier"] = "fast"
    return None
`)
	_, marks, err := store.GetUpstreamForEdit(t.Context(), ids.UpstreamID)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateUpstream(t.Context(), ids.UpstreamID, database.UpstreamEdit{
		PolicyBindings: &database.FieldEdit[[]database.PolicyBinding]{
			Baseline: marks.PolicyBindings,
			Value:    []database.PolicyBinding{{PolicyID: mutatePolicyID, Enabled: true}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := rt.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	recMutate := send("wire")
	if recMutate.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 policy_failure when mutating ctx.runtime_health in target prepare_request, got %d: %s", recMutate.Code, recMutate.Body.String())
	}

	isolatePrepID := addPolicy(t, store, `
def prepare_request(ctx):
    return {"isolate": {"scope": "target", "mode": "suspend", "reason": "forbidden_in_prepare"}}
`)
	_, marks, err = store.GetUpstreamForEdit(t.Context(), ids.UpstreamID)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateUpstream(t.Context(), ids.UpstreamID, database.UpstreamEdit{
		PolicyBindings: &database.FieldEdit[[]database.PolicyBinding]{
			Baseline: marks.PolicyBindings,
			Value:    []database.PolicyBinding{{PolicyID: isolatePrepID, Enabled: true}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := rt.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	recIsolatePrep := send("wire")
	if recIsolatePrep.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 policy_failure when returning isolate in target prepare_request, got %d: %s", recIsolatePrep.Code, recIsolatePrep.Body.String())
	}
}
