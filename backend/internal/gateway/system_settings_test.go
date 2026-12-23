package gateway

import (
	"crypto/sha256"
	"path/filepath"
	"testing"
	"time"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/observation"
)

func TestDynamicHealthConfigAndAutoSuspendToggles(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "gw_sys.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Initialize(ctx, "admin", []byte("gw-sys-password")); err != nil {
		t.Fatal(err)
	}

	rt := NewRuntime(store)
	now := time.Now().UTC()

	// 1. Dynamic health threshold hot update.
	key := dynamicHealthKey{credentialID: 11, native: database.NativeOpenAI, wireModel: "gpt-4o"}
	rt.dynamicHealth.record(observation.Attempt{
		UpstreamID: 1, CredentialID: 11, Native: "openai", WireModel: "gpt-4o",
		Status: 500, StartedAt: now.Add(-2 * time.Second), FinishedAt: now.Add(-time.Second),
		TTFBMs: i64p(3000),
	})
	rt.dynamicHealth.record(observation.Attempt{
		UpstreamID: 1, CredentialID: 11, Native: "openai", WireModel: "gpt-4o",
		Status: 200, StartedAt: now.Add(-time.Second), FinishedAt: now,
		TTFBMs: i64p(3000),
	})
	// Under default thresholds (min_samples=3, error_rate=0.5, ttfb=15000ms), 2 samples (50% err, 3000ms) is NOT degraded.
	if _, degraded := rt.dynamicHealth.targetSnapshot(key, now); degraded {
		t.Fatal("expected healthy under default thresholds")
	}
	// Lower thresholds via ApplySystemSettings -> immediately degraded!
	cfg := database.DefaultSystemSettings()
	cfg.Health.DegradedMinSamples = 2
	cfg.Health.DegradedErrorRate = 0.4
	rt.ApplySystemSettings(cfg)
	if _, degraded := rt.dynamicHealth.targetSnapshot(key, now); !degraded {
		t.Fatal("expected degraded after lowering degraded_min_samples=2 and degraded_error_rate=0.4")
	}

	// Lower TTFB threshold -> triggers TTFB degradation even with 0% error rate.
	keySlow := dynamicHealthKey{credentialID: 12, native: database.NativeOpenAI, wireModel: "gpt-4o"}
	rt.dynamicHealth.record(observation.Attempt{
		UpstreamID: 1, CredentialID: 12, Native: "openai", WireModel: "gpt-4o",
		Status: 200, StartedAt: now.Add(-time.Second), FinishedAt: now,
		TTFBMs: i64p(2500),
	})
	cfg.Health.DegradedTTFBMs = 2000
	rt.ApplySystemSettings(cfg)
	if _, degraded := rt.dynamicHealth.targetSnapshot(keySlow, now); !degraded {
		t.Fatal("expected degraded when TTFB exceeds configured degraded_ttfb_ms")
	}

	// 2. Auto-suspend toggles & cooldown_max_escalation_sec.
	t1 := makeTestTarget(1, 11, 0, 1, database.UpstreamRuntime{
		CooldownMilliseconds: 10000, // 10s
		CooldownStatuses:     []int{429, 500},
	})
	t2 := makeTestTarget(2, 12, 0, 1, database.UpstreamRuntime{
		CooldownMilliseconds: 10000,
		CooldownStatuses:     []int{429, 500},
	})
	rt.mu.Lock()
	rt.currentTargets = map[int64]target{11: t1, 12: t2}
	rt.mu.Unlock()
	op := operation{
		native:   database.NativeOpenAI,
		endpoint: database.NativeEndpoint{Version: "v1", Operation: database.OperationChatCompletions},
	}

	// Disable all 3 auto-suspend toggles.
	cfg.Health.AutoSuspendAuthFailure = false
	cfg.Health.AutoSuspendInsufficientBalance = false
	cfg.Health.AutoSuspendModelNotFound = false
	cfg.Health.CooldownMaxEscalationSec = 15 // cap escalation at 15s (base=10s -> lvl1=10s, lvl2=15s instead of 20s)
	rt.ApplySystemSettings(cfg)

	rt.noteUpstreamOutcome(t1, op, "gpt-4o", 401)
	rt.noteUpstreamOutcome(t1, op, "gpt-4o", 402)
	rt.noteUpstreamErrorCode(t1, op, "gpt-4o", 429, "insufficient_quota")
	rt.noteUpstreamErrorCode(t1, op, "missing-m", 404, "model_not_found")
	if isTargetSuspended(rt, t1, op, "gpt-4o") || isTargetSuspended(rt, t1, op, "missing-m") {
		t.Fatal("expected auto-suspend disabled when health toggles are false")
	}

	// Verify cooldown_max_escalation_sec cap.
	rt.noteUpstreamOutcome(t1, op, "gpt-4o", 500) // level 1: 10s
	rt.noteUpstreamOutcome(t1, op, "gpt-4o", 500) // level 2: capped at 15s (not 20s)
	rem, susp := rt.targetBlockRemaining(t1, op, "gpt-4o", time.Now())
	if susp || rem <= 10*time.Second || rem > 16*time.Second {
		t.Fatalf("expected escalated cooldown capped near 15s, got rem=%v suspended=%v", rem, susp)
	}

	// Re-enable auto-suspend toggles -> 401 and model_not_found suspend immediately.
	cfg.Health.AutoSuspendAuthFailure = true
	cfg.Health.AutoSuspendInsufficientBalance = true
	cfg.Health.AutoSuspendModelNotFound = true
	rt.ApplySystemSettings(cfg)

	rt.noteUpstreamOutcome(t2, op, "gpt-4o", 401)
	rt.noteUpstreamErrorCode(t1, op, "missing-m", 404, "model_not_found")
	if !isTargetSuspended(rt, t2, op, "gpt-4o") || !isTargetSuspended(rt, t1, op, "missing-m") {
		t.Fatal("expected auto-suspend to activate when toggles are enabled")
	}

	// 3. ClearCooldowns with All: true clears all active cooldowns/suspensions and ignores expired ones.
	expiredKey := securityKey(t2, op, "expired-model")
	rt.mu.Lock()
	rt.cooldowns[expiredKey] = cooldownState{
		kind:  CooldownKindCooldown,
		until: time.Now().Add(-time.Minute),
	}
	rt.mu.Unlock()

	cleared := rt.ClearCooldowns(CooldownClearSelector{All: true})
	if cleared != 3 { // t1/gpt-4o cooldown + t2 cred suspend + t1/missing-m suspend
		t.Fatalf("ClearCooldowns(All:true) = %d, want 3", cleared)
	}
	rt.mu.Lock()
	if len(rt.cooldowns) != 0 || len(rt.failureStreaks) != 0 {
		t.Fatalf("expected cooldowns and failureStreaks empty after ClearAll, got %d / %d", len(rt.cooldowns), len(rt.failureStreaks))
	}
	rt.mu.Unlock()
}

func TestRuntimePruneMemoryAndTransportPool(t *testing.T) {
	direct := newDirectTransport()
	if direct.MaxIdleConnsPerHost != 32 {
		t.Fatalf("newDirectTransport().MaxIdleConnsPerHost = %d, want 32", direct.MaxIdleConnsPerHost)
	}
	rt := NewRuntime(nil)
	proxyTr, err := rt.newProxyTransport(database.ExecutionOutboundProxy{URL: "http://127.0.0.1:8888"})
	if err != nil {
		t.Fatal(err)
	}
	if proxyTr.MaxIdleConnsPerHost != 32 {
		t.Fatalf("newProxyTransport().MaxIdleConnsPerHost = %d, want 32", proxyTr.MaxIdleConnsPerHost)
	}

	now := time.Now().UTC()
	rt.mu.Lock()
	rt.affinity[sha256.Sum256([]byte("expired"))] = affinityRecord{upstream: 1, credential: 1, wire: "m", expires: now.Add(-time.Minute)}
	rt.affinity[sha256.Sum256([]byte("live"))] = affinityRecord{upstream: 1, credential: 1, wire: "m", expires: now.Add(time.Hour)}
	rt.cooldowns[cooldownKey{scope: CooldownScopeUpstream, upstream: 9}] = cooldownState{kind: CooldownKindCooldown, until: now.Add(-time.Second)}
	rt.failureStreaks[cooldownKey{scope: CooldownScopeTarget, credential: 99, model: "m"}] = failureStreak{level: 3, updatedAt: now.Add(-2 * time.Hour)}
	rt.currentTargets = map[int64]target{}
	rt.mu.Unlock()

	rt.dynamicHealth.record(observation.Attempt{
		UpstreamID: 99, CredentialID: 99, Native: "openai", WireModel: "old",
		Status: 200, StartedAt: now.Add(-10 * time.Minute), FinishedAt: now.Add(-10 * time.Minute),
		TTFBMs: i64p(100),
	})
	rt.health.record(observation.Attempt{
		UpstreamID: 99, CredentialID: 99, Native: "openai", WireModel: "old",
		Status: 200, StartedAt: now.Add(-2 * time.Hour), FinishedAt: now.Add(-2 * time.Hour),
	})

	rt.PruneMemory(now)

	mem := rt.MemoryOverview()
	if mem.SoftAffinityEntries != 1 || mem.ActiveCooldowns != 0 {
		t.Fatalf("unexpected memory overview after prune: %+v", mem)
	}
	rt.mu.Lock()
	if len(rt.failureStreaks) != 0 {
		t.Fatalf("expected stale failureStreaks pruned, got %d", len(rt.failureStreaks))
	}
	rt.mu.Unlock()
	rt.dynamicHealth.mu.Lock()
	if len(rt.dynamicHealth.targets) != 0 {
		t.Fatalf("expected expired dynamicHealth targets pruned, got %d", len(rt.dynamicHealth.targets))
	}
	rt.dynamicHealth.mu.Unlock()
	rt.health.mu.Lock()
	if len(rt.health.upstreams) != 0 || len(rt.health.credentials) != 0 {
		t.Fatalf("expected idle deleted health series pruned, got up=%d cred=%d", len(rt.health.upstreams), len(rt.health.credentials))
	}
	rt.health.mu.Unlock()
}

func TestRuntimePendingEnvObservationRetentionAppliedOnInit(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "pending_env.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	rt := NewRuntime(store)
	mainSec := 14400
	rt.SetEnvObservationRetention(database.EnvObservationRetention{MainTTLSec: &mainSec})

	// Before initialization, Refresh succeeds without applying.
	if err := rt.Refresh(ctx); err != nil {
		t.Fatalf("Refresh before init failed: %v", err)
	}
	if err := store.Initialize(ctx, "admin", []byte("pending-env-password")); err != nil {
		t.Fatal(err)
	}
	// After initialization, Refresh automatically applies pending env retention and loads settings.
	if err := rt.Refresh(ctx); err != nil {
		t.Fatalf("Refresh after init failed: %v", err)
	}
	if got := rt.SystemSettings().Observation.MainTTLSec; got != 14400 {
		t.Fatalf("expected main_ttl_sec=14400 after init refresh, got %d", got)
	}
}
