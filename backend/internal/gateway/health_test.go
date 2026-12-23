package gateway

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/observation"
)

func int64Ptr(v int64) *int64 { return &v }

func TestHealthSlidingWindowAndBuckets(t *testing.T) {
	rt := NewRuntime(nil)
	now := time.Date(2026, 6, 1, 12, 30, 0, 0, time.UTC)

	// Record an old attempt outside the 1-hour window (should be ignored in snapshot).
	rt.health.record(observation.Attempt{
		UpstreamID:   10,
		CredentialID: 100,
		Status:       200,
		StartedAt:    now.Add(-2 * time.Hour),
		FinishedAt:   now.Add(-2*time.Hour + 50*time.Millisecond),
		TTFBMs:       int64Ptr(10),
	})

	// Record attempts inside the window across two buckets.
	b1Time := now.Add(-10 * time.Minute)
	rt.health.record(observation.Attempt{
		UpstreamID:   10,
		CredentialID: 100,
		Status:       200,
		StartedAt:    b1Time,
		FinishedAt:   b1Time.Add(100 * time.Millisecond),
		TTFBMs:       int64Ptr(20),
		TTFTMs:       int64Ptr(40),
	})
	rt.health.record(observation.Attempt{
		UpstreamID:   10,
		CredentialID: 100,
		Status:       429,
		StartedAt:    now.Add(-1 * time.Minute),
		FinishedAt:   now.Add(-1*time.Minute + 300*time.Millisecond),
		TTFBMs:       int64Ptr(60),
	})
	rt.health.record(observation.Attempt{
		UpstreamID:   10,
		CredentialID: 101,
		Status:       200,
		Canceled:     true,
		StartedAt:    now.Add(-30 * time.Second),
		FinishedAt:   now.Add(-30*time.Second + 200*time.Millisecond),
		TTFBMs:       int64Ptr(30),
	})
	rt.health.record(observation.Attempt{
		UpstreamID:   20,
		CredentialID: 200,
		Status:       502,
		StartedAt:    now.Add(-2 * time.Minute),
		FinishedAt:   now.Add(-2*time.Minute + 500*time.Millisecond),
		TTFBMs:       int64Ptr(80),
	})

	snap := rt.Health(now, 0)
	if snap.Scope != "current_process" || snap.WindowSeconds != 3600 || snap.BucketSeconds != 300 {
		t.Fatalf("unexpected health metadata: %+v", snap)
	}
	if len(snap.Upstreams) != 2 || len(snap.Credentials) != 3 {
		t.Fatalf("upstreams=%d credentials=%d, want 2 and 3", len(snap.Upstreams), len(snap.Credentials))
	}
	u10 := snap.Upstreams[0]
	if u10.UpstreamID != 10 || len(u10.Buckets) != 0 {
		t.Fatalf("expected upstream 10 without buckets, got %+v", u10)
	}
	if u10.Window.Total != 3 || u10.Window.Success2xx != 1 || u10.Window.RateLimited429 != 1 || u10.Window.Canceled != 1 {
		t.Fatalf("unexpected upstream 10 window counts: %+v", u10.Window)
	}
	if u10.Window.TTFBP50Ms == nil || *u10.Window.TTFBP50Ms != 30 || u10.Window.TTFBP95Ms == nil || *u10.Window.TTFBP95Ms != 60 {
		t.Fatalf("unexpected upstream 10 TTFB percentiles: %+v", u10.Window)
	}
	if u10.Window.TTFTP50Ms == nil || *u10.Window.TTFTP50Ms != 40 {
		t.Fatalf("unexpected upstream 10 TTFT p50: %+v", u10.Window)
	}

	filtered := rt.Health(now, 10)
	if len(filtered.Upstreams) != 1 || len(filtered.Credentials) != 2 {
		t.Fatalf("filtered upstreams=%d credentials=%d, want 1 and 2", len(filtered.Upstreams), len(filtered.Credentials))
	}
	buckets := filtered.Upstreams[0].Buckets
	if len(buckets) != 12 {
		t.Fatalf("expected 12 buckets, got %d", len(buckets))
	}
	for i := 1; i < len(buckets); i++ {
		if !buckets[i].Start.Equal(buckets[i-1].End) {
			t.Fatalf("buckets not contiguous at %d: %v vs %v", i, buckets[i-1].End, buckets[i].Start)
		}
	}
	if buckets[10].Total != 2 || buckets[9].Total != 1 {
		t.Fatalf("unexpected bucket totals: b9=%+v b10=%+v", buckets[9], buckets[10])
	}

	// Verify ring buffer stays bounded even with > healthMaxSamplesPerBucket samples.
	for i := 0; i < healthMaxSamplesPerBucket+50; i++ {
		rt.health.record(observation.Attempt{
			UpstreamID:   30,
			CredentialID: 300,
			Status:       200,
			StartedAt:    now,
			FinishedAt:   now.Add(10 * time.Millisecond),
			TTFBMs:       int64Ptr(int64(i)),
		})
	}
	b := rt.health.upstreams[30].buckets[bucketIndex(bucketSlot(now))]
	if b.ttfb.count != healthMaxSamplesPerBucket {
		t.Fatalf("ring buffer count = %d, want %d", b.ttfb.count, healthMaxSamplesPerBucket)
	}
}

func TestCooldownTriggerMetadataAndManualClear(t *testing.T) {
	rt := NewRuntime(nil)
	makeTarget := func(uid, cid int64) target {
		return target{
			upstream: database.Upstream{
				ID: uid,
				UpstreamConfig: database.UpstreamConfig{
					RuntimeSettings: database.UpstreamRuntime{
						CooldownMilliseconds:     60_000,
						CooldownStatuses:         []int{400, 429, 500},
						CooldownTransportFailure: true,
					},
				},
			},
			credential: database.ExecutionCredential{
				UpstreamCredential: database.UpstreamCredential{ID: cid, UpstreamID: uid},
			},
		}
	}

	t1 := makeTarget(1, 11)
	t2 := makeTarget(1, 12)
	t3 := makeTarget(2, 21)
	rt.mu.Lock()
	rt.currentTargets = map[int64]target{11: t1, 12: t2, 21: t3}
	rt.mu.Unlock()

	op := operation{
		native:   database.NativeOpenAI,
		endpoint: database.NativeEndpoint{Version: "v1", Operation: database.OperationChatCompletions},
	}

	rt.noteUpstreamOutcome(t1, op, "gpt-4o", 429)
	rt.noteUpstreamOutcome(t2, op, "gpt-4o", 500)
	rt.noteUpstreamOutcome(t3, op, "claude-3", 0)

	// Add an already-expired cooldown to verify pruning during Health snapshot.
	rt.mu.Lock()
	rt.cooldowns[cooldownKey{scope: CooldownScopeTarget, credential: 11, native: op.native, endpoint: op.endpoint, model: "expired"}] = cooldownState{
		kind:          CooldownKindCooldown,
		until:         time.Now().Add(-time.Second),
		upstreamID:    1,
		trigger:       "status_4xx",
		triggerStatus: 400,
	}
	rt.mu.Unlock()

	snap := rt.Health(time.Now().UTC(), 0)
	if len(snap.Cooldowns) != 3 {
		t.Fatalf("expected 3 active cooldowns after pruning, got %+v", snap.Cooldowns)
	}
	if snap.Cooldowns[0].Trigger != "status_429" || snap.Cooldowns[0].TriggerStatus != 429 || snap.Cooldowns[0].RemainingMs <= 0 {
		t.Fatalf("unexpected cooldown[0]: %+v", snap.Cooldowns[0])
	}
	if snap.Cooldowns[1].Trigger != "status_5xx" || snap.Cooldowns[1].TriggerStatus != 500 {
		t.Fatalf("unexpected cooldown[1]: %+v", snap.Cooldowns[1])
	}
	if snap.Cooldowns[2].Trigger != "transport_failure" || snap.Cooldowns[2].TriggerStatus != 0 {
		t.Fatalf("unexpected cooldown[2]: %+v", snap.Cooldowns[2])
	}

	// Exact target clear + idempotency.
	exact := CooldownClearSelector{
		CredentialID:    11,
		NativeInterface: op.native,
		Version:         "v1",
		Operation:       database.OperationChatCompletions,
		WireModel:       "gpt-4o",
	}
	if cleared := rt.ClearCooldowns(exact); cleared != 1 {
		t.Fatalf("exact clear = %d, want 1", cleared)
	}
	if cleared := rt.ClearCooldowns(exact); cleared != 0 {
		t.Fatalf("repeat exact clear = %d, want 0", cleared)
	}

	// Upstream-wide clear clears remaining cooldown on upstream 1, leaves upstream 2 intact.
	if cleared := rt.ClearCooldowns(CooldownClearSelector{UpstreamID: 1}); cleared != 1 {
		t.Fatalf("upstream clear = %d, want 1", cleared)
	}
	if cleared := rt.ClearCooldowns(CooldownClearSelector{UpstreamID: 1}); cleared != 0 {
		t.Fatalf("repeat upstream clear = %d, want 0", cleared)
	}
	snap = rt.Health(time.Now().UTC(), 0)
	if len(snap.Cooldowns) != 1 || snap.Cooldowns[0].UpstreamID != 2 {
		t.Fatalf("expected only upstream 2 cooldown remaining, got %+v", snap.Cooldowns)
	}
}

func TestHealthLastCallSuccessFailureAcrossWindowAndCanceled(t *testing.T) {
	rt := NewRuntime(nil)
	now := time.Date(2026, 6, 1, 14, 0, 0, 0, time.UTC)
	tzPlus8 := time.FixedZone("UTC+8", 8*3600)

	makeTarget := func(uid, cid int64) target {
		return target{
			upstream:   database.Upstream{ID: uid},
			credential: database.ExecutionCredential{UpstreamCredential: database.UpstreamCredential{ID: cid, UpstreamID: uid}},
		}
	}
	rt.mu.Lock()
	rt.currentTargets = map[int64]target{
		100: makeTarget(10, 100),
		101: makeTarget(10, 101),
	}
	rt.mu.Unlock()

	tSuccess := now.Add(-2 * time.Hour).In(tzPlus8)
	rt.health.record(observation.Attempt{
		UpstreamID:   10,
		CredentialID: 100,
		Native:       "openai",
		WireModel:    "gpt-4o",
		Status:       200,
		StartedAt:    tSuccess.Add(-50 * time.Millisecond),
		FinishedAt:   tSuccess,
	})

	tFail := now.Add(-90 * time.Minute)
	rt.health.record(observation.Attempt{
		UpstreamID:        10,
		CredentialID:      100,
		Native:            "openai",
		WireModel:         "gpt-4o",
		Status:            502,
		UpstreamErrorCode: "server_error",
		StartedAt:         tFail.Add(-100 * time.Millisecond),
		FinishedAt:        tFail,
	})

	// Earlier out-of-order failure must not overwrite newer tFail.
	tOldFail := now.Add(-110 * time.Minute)
	rt.health.record(observation.Attempt{
		UpstreamID:   10,
		CredentialID: 100,
		Native:       "openai",
		WireModel:    "gpt-4o-mini",
		Status:       429,
		StartedAt:    tOldFail.Add(-20 * time.Millisecond),
		FinishedAt:   tOldFail,
	})

	// Newer canceled attempt updates last_call_at only, must not pollute last_failure or last_success_at.
	tCanceled := now.Add(-70 * time.Minute)
	rt.health.record(observation.Attempt{
		UpstreamID:           10,
		CredentialID:         100,
		Native:               "openai",
		WireModel:            "gpt-4o",
		Status:               500,
		Canceled:             true,
		TransportError:       "timeout",
		TransportErrorDetail: "idle_timeout",
		StartedAt:            tCanceled.Add(-30 * time.Millisecond),
		FinishedAt:           tCanceled,
	})

	// Credential 101 only has a canceled attempt within window -> last_call_at set, last_success_at & last_failure remain nil.
	tCred101Cancel := now.Add(-5 * time.Minute)
	rt.health.record(observation.Attempt{
		UpstreamID:   10,
		CredentialID: 101,
		Native:       "openai",
		WireModel:    "gpt-4o",
		Status:       503,
		Canceled:     true,
		StartedAt:    tCred101Cancel.Add(-10 * time.Millisecond),
		FinishedAt:   tCred101Cancel,
	})

	// PruneMemory must retain healthSeries for active targets even when all attempts aged out of 1h window.
	rt.PruneMemory(now)

	snap := rt.HealthWithQuery(now, HealthQuery{UpstreamID: 10})
	if len(snap.Upstreams) != 1 || len(snap.Credentials) != 2 {
		t.Fatalf("unexpected counts: up=%d cred=%d", len(snap.Upstreams), len(snap.Credentials))
	}
	u10 := snap.Upstreams[0]
	if u10.LastCallAt == nil || !u10.LastCallAt.Equal(tCred101Cancel) || u10.LastCallAt.Location() != time.UTC {
		t.Fatalf("unexpected upstream last_call_at: %v, want %v UTC", u10.LastCallAt, tCred101Cancel)
	}
	if u10.LastSuccessAt == nil || !u10.LastSuccessAt.Equal(tSuccess.UTC()) || u10.LastSuccessAt.Location() != time.UTC {
		t.Fatalf("unexpected upstream last_success_at: %v, want %v UTC", u10.LastSuccessAt, tSuccess.UTC())
	}
	if u10.LastFailure == nil || !u10.LastFailure.At.Equal(tFail) || u10.LastFailure.Outcome != "server_or_transport" ||
		u10.LastFailure.Status != 502 || u10.LastFailure.UpstreamErrorCode != "server_error" ||
		u10.LastFailure.NativeInterface != "openai" || u10.LastFailure.WireModel != "gpt-4o" || u10.LastFailure.CredentialID != 100 {
		t.Fatalf("unexpected upstream last_failure: %+v", u10.LastFailure)
	}

	c100 := snap.Credentials[0]
	if c100.CredentialID != 100 || c100.Window.Total != 0 {
		t.Fatalf("expected cred 100 with empty 1h window, got %+v", c100)
	}
	if c100.LastCallAt == nil || !c100.LastCallAt.Equal(tCanceled) {
		t.Fatalf("cred 100 last_call_at = %v, want %v", c100.LastCallAt, tCanceled)
	}
	if c100.LastSuccessAt == nil || !c100.LastSuccessAt.Equal(tSuccess.UTC()) {
		t.Fatalf("cred 100 last_success_at = %v, want %v", c100.LastSuccessAt, tSuccess.UTC())
	}
	if c100.LastFailure == nil || c100.LastFailure.Status != 502 || !c100.LastFailure.At.Equal(tFail) {
		t.Fatalf("cred 100 last_failure = %+v, want 502 at %v", c100.LastFailure, tFail)
	}

	c101 := snap.Credentials[1]
	if c101.CredentialID != 101 || c101.LastCallAt == nil || !c101.LastCallAt.Equal(tCred101Cancel) {
		t.Fatalf("cred 101 last_call_at = %v, want %v", c101.LastCallAt, tCred101Cancel)
	}
	if c101.LastSuccessAt != nil || c101.LastFailure != nil {
		t.Fatalf("expected canceled-only cred 101 to have nil last_success_at and last_failure, got success=%v failure=%+v", c101.LastSuccessAt, c101.LastFailure)
	}

	// Transport failure populates structured transport error fields without mutating prior snapshot copy.
	c100.LastFailure.Status = 999
	tTransport := now.Add(-1 * time.Minute)
	rt.health.record(observation.Attempt{
		UpstreamID:           10,
		CredentialID:         100,
		Native:               "anthropic",
		WireModel:            "claude-3-7-sonnet",
		State:                "transport_failure",
		TransportError:       "timeout",
		TransportErrorDetail: "first_byte_timeout",
		StartedAt:            tTransport.Add(-5 * time.Second),
		FinishedAt:           tTransport,
	})
	snap2 := rt.HealthWithQuery(now, HealthQuery{CredentialID: 100})
	if len(snap2.Credentials) != 1 || snap2.Credentials[0].LastFailure == nil {
		t.Fatalf("expected cred 100 with transport failure, got %+v", snap2.Credentials)
	}
	lf := snap2.Credentials[0].LastFailure
	if lf.Outcome != "server_or_transport" || lf.Status != 0 || lf.TransportError != "timeout" ||
		lf.TransportErrorDetail != "first_byte_timeout" || lf.NativeInterface != "anthropic" ||
		lf.WireModel != "claude-3-7-sonnet" || lf.CredentialID != 100 || !lf.At.Equal(tTransport) {
		t.Fatalf("unexpected transport last_failure: %+v", lf)
	}
}

func TestHealthQueryFiltersBucketsAndInheritedSuspension(t *testing.T) {
	rt := NewRuntime(nil)
	now := time.Date(2026, 6, 1, 15, 0, 0, 0, time.UTC)

	makeTarget := func(uid, cid int64) target {
		return target{
			upstream:   database.Upstream{ID: uid},
			credential: database.ExecutionCredential{UpstreamCredential: database.UpstreamCredential{ID: cid, UpstreamID: uid}},
		}
	}
	rt.mu.Lock()
	rt.currentTargets = map[int64]target{
		100: makeTarget(10, 100),
		101: makeTarget(10, 101),
		200: makeTarget(20, 200),
	}
	op := operation{
		native:   database.NativeOpenAI,
		endpoint: database.NativeEndpoint{Version: "v1", Operation: database.OperationChatCompletions},
	}
	// Upstream-scoped suspend on upstream 10 (inherited by creds 100 and 101).
	rt.cooldowns[cooldownKey{scope: CooldownScopeUpstream, upstream: 10}] = cooldownState{
		kind:       CooldownKindSuspend,
		upstreamID: 10,
		trigger:    "policy_isolate",
		reason:     "upstream maintenance",
	}
	// Target cooldown on cred 100.
	rt.cooldowns[cooldownKey{scope: CooldownScopeTarget, credential: 100, native: op.native, endpoint: op.endpoint, model: "gpt-4o"}] = cooldownState{
		kind:          CooldownKindCooldown,
		upstreamID:    10,
		trigger:       "status_429",
		triggerStatus: 429,
		until:         now.Add(time.Minute),
	}
	// Target cooldown on sibling cred 101.
	rt.cooldowns[cooldownKey{scope: CooldownScopeTarget, credential: 101, native: op.native, endpoint: op.endpoint, model: "gpt-4o"}] = cooldownState{
		kind:          CooldownKindCooldown,
		upstreamID:    10,
		trigger:       "status_5xx",
		triggerStatus: 500,
		until:         now.Add(time.Minute),
	}
	// Upstream-scoped suspend on unrelated upstream 20.
	rt.cooldowns[cooldownKey{scope: CooldownScopeUpstream, upstream: 20}] = cooldownState{
		kind:       CooldownKindSuspend,
		upstreamID: 20,
		trigger:    "policy_isolate",
	}
	rt.mu.Unlock()

	for _, a := range []observation.Attempt{
		{UpstreamID: 10, CredentialID: 100, Native: "openai", WireModel: "gpt-4o", Status: 200, StartedAt: now.Add(-10 * time.Second), FinishedAt: now.Add(-9 * time.Second), TTFBMs: int64Ptr(120)},
		{UpstreamID: 10, CredentialID: 101, Native: "openai", WireModel: "gpt-4o", Status: 200, StartedAt: now.Add(-10 * time.Second), FinishedAt: now.Add(-9 * time.Second), TTFBMs: int64Ptr(150)},
		{UpstreamID: 20, CredentialID: 200, Native: "openai", WireModel: "gpt-4o", Status: 200, StartedAt: now.Add(-10 * time.Second), FinishedAt: now.Add(-9 * time.Second), TTFBMs: int64Ptr(90)},
	} {
		rt.health.record(a)
		rt.dynamicHealth.record(a)
	}

	// 1. Default query: no buckets, no short_window_targets.
	all := rt.HealthWithQuery(now, HealthQuery{})
	if len(all.Upstreams) != 2 || len(all.Credentials) != 3 || len(all.Cooldowns) != 4 {
		t.Fatalf("unexpected default snapshot counts: up=%d cred=%d cd=%d", len(all.Upstreams), len(all.Credentials), len(all.Cooldowns))
	}
	for _, u := range all.Upstreams {
		if len(u.Buckets) != 0 || len(u.ShortWindowTargets) != 0 {
			t.Fatalf("expected default upstream without buckets/targets, got %+v", u)
		}
	}
	for _, c := range all.Credentials {
		if len(c.Buckets) != 0 || len(c.ShortWindowTargets) != 0 {
			t.Fatalf("expected default cred without buckets/targets, got %+v", c)
		}
	}

	// 2. IncludeBuckets=true fills 12 buckets on all upstreams and credentials, no short_window_targets.
	withBuckets := rt.HealthWithQuery(now, HealthQuery{IncludeBuckets: true})
	for _, u := range withBuckets.Upstreams {
		if len(u.Buckets) != 12 || len(u.ShortWindowTargets) != 0 {
			t.Fatalf("expected upstream 12 buckets and no short targets, got buckets=%d targets=%d", len(u.Buckets), len(u.ShortWindowTargets))
		}
	}
	for _, c := range withBuckets.Credentials {
		if len(c.Buckets) != 12 || len(c.ShortWindowTargets) != 0 {
			t.Fatalf("expected cred 12 buckets and no short targets, got buckets=%d targets=%d", len(c.Buckets), len(c.ShortWindowTargets))
		}
	}

	// 3. Upstream filter: buckets on upstream + its credentials, short_window_targets on upstream only.
	byUp := rt.HealthWithQuery(now, HealthQuery{UpstreamID: 10})
	if len(byUp.Upstreams) != 1 || len(byUp.Credentials) != 2 || len(byUp.Cooldowns) != 3 {
		t.Fatalf("unexpected upstream filter counts: up=%d cred=%d cd=%d", len(byUp.Upstreams), len(byUp.Credentials), len(byUp.Cooldowns))
	}
	if len(byUp.Upstreams[0].Buckets) != 12 || len(byUp.Upstreams[0].ShortWindowTargets) != 2 {
		t.Fatalf("expected upstream 10 to have 12 buckets and 2 short targets, got %+v", byUp.Upstreams[0])
	}
	for _, c := range byUp.Credentials {
		if len(c.Buckets) != 12 || len(c.ShortWindowTargets) != 0 {
			t.Fatalf("expected upstream-filtered cred 12 buckets and no short targets, got %+v", c)
		}
	}

	// 4. Credential filter: inherits upstream suspension, returns parent upstream (without buckets),
	//    credential with 12 buckets + short_window_targets, and own + parent-upstream cooldowns only.
	byCred := rt.HealthWithQuery(now, HealthQuery{CredentialID: 100})
	if len(byCred.Upstreams) != 1 || byCred.Upstreams[0].UpstreamID != 10 {
		t.Fatalf("expected parent upstream 10, got %+v", byCred.Upstreams)
	}
	if len(byCred.Upstreams[0].Buckets) != 0 || len(byCred.Upstreams[0].ShortWindowTargets) != 0 {
		t.Fatalf("expected parent upstream without buckets/targets when only credential_id given, got %+v", byCred.Upstreams[0])
	}
	if len(byCred.Credentials) != 1 || byCred.Credentials[0].CredentialID != 100 {
		t.Fatalf("expected only cred 100, got %+v", byCred.Credentials)
	}
	c100 := byCred.Credentials[0]
	if c100.HealthTier != HealthTierSuspended {
		t.Fatalf("expected cred 100 to inherit upstream suspended tier, got %q", c100.HealthTier)
	}
	if len(c100.Buckets) != 12 || len(c100.ShortWindowTargets) != 1 || c100.ShortWindowTargets[0].CredentialID != 100 {
		t.Fatalf("expected cred 100 buckets=12 and 1 short target, got buckets=%d targets=%+v", len(c100.Buckets), c100.ShortWindowTargets)
	}
	if len(byCred.Cooldowns) != 2 {
		t.Fatalf("expected 2 cooldowns (cred 100 target + upstream 10 suspend), got %+v", byCred.Cooldowns)
	}
	for _, cd := range byCred.Cooldowns {
		if cd.CredentialID == 101 || cd.UpstreamID == 20 {
			t.Fatalf("unexpected sibling/foreign cooldown in credential filter: %+v", cd)
		}
	}

	// 5. Intersection filter: matching (upstream=10, cred=100) vs mismatched (upstream=20, cred=100).
	matchBoth := rt.HealthWithQuery(now, HealthQuery{UpstreamID: 10, CredentialID: 100})
	if len(matchBoth.Upstreams) != 1 || len(matchBoth.Credentials) != 1 || len(matchBoth.Cooldowns) != 2 {
		t.Fatalf("unexpected matching intersection: up=%d cred=%d cd=%d", len(matchBoth.Upstreams), len(matchBoth.Credentials), len(matchBoth.Cooldowns))
	}
	if len(matchBoth.Upstreams[0].Buckets) != 12 || len(matchBoth.Upstreams[0].ShortWindowTargets) != 2 ||
		len(matchBoth.Credentials[0].Buckets) != 12 || len(matchBoth.Credentials[0].ShortWindowTargets) != 1 {
		t.Fatalf("unexpected buckets/targets in matching intersection: up=%+v cred=%+v", matchBoth.Upstreams[0], matchBoth.Credentials[0])
	}

	mismatch := rt.HealthWithQuery(now, HealthQuery{UpstreamID: 20, CredentialID: 100})
	if len(mismatch.Upstreams) != 0 || len(mismatch.Credentials) != 0 || len(mismatch.Cooldowns) != 0 {
		t.Fatalf("expected empty mismatched intersection, got %+v", mismatch)
	}
}

func TestHealthShortWindowTargetsSortingAndLimit(t *testing.T) {
	rt := NewRuntime(nil)
	now := time.Date(2026, 6, 1, 16, 0, 0, 0, time.UTC)

	rt.mu.Lock()
	rt.currentTargets = map[int64]target{
		100: {upstream: database.Upstream{ID: 10}, credential: database.ExecutionCredential{UpstreamCredential: database.UpstreamCredential{ID: 100, UpstreamID: 10}}},
		101: {upstream: database.Upstream{ID: 10}, credential: database.ExecutionCredential{UpstreamCredential: database.UpstreamCredential{ID: 101, UpstreamID: 10}}},
	}
	rt.mu.Unlock()

	rec := func(cid int64, native, model string, status int, at time.Time, ttfbMs int64) {
		rt.dynamicHealth.record(observation.Attempt{
			UpstreamID:   10,
			CredentialID: cid,
			Native:       native,
			WireModel:    model,
			Status:       status,
			StartedAt:    at.Add(-10 * time.Millisecond),
			FinishedAt:   at,
			TTFBMs:       int64Ptr(ttfbMs),
		})
	}

	// 1. Degraded by error rate (3/3 errors -> error_rate 1.0, degraded=true) on cred 101.
	for i := range 3 {
		rec(101, "openai", "deg-err", 500, now.Add(-time.Duration(10-i)*time.Second), 100)
	}
	// 2. Degraded by slow TTFB (error_rate 0.0, ttfb >= 15000ms -> degraded=true) on cred 100.
	tSlow := now.Add(-5 * time.Second)
	rec(100, "openai", "deg-slow", 200, tSlow, 20000)
	// 3. Non-degraded with error_rate 0.5 (only 2 samples < min 3 -> not degraded).
	rec(100, "openai", "err-half", 500, now.Add(-8*time.Second), 100)
	rec(100, "openai", "err-half", 200, now.Add(-7*time.Second), 100)
	// 4. Non-degraded healthy targets to test SampleCount desc, then CredentialID / Native / WireModel asc.
	for i := range 4 {
		rec(101, "openai", "ok-many", 200, now.Add(-time.Duration(12-i)*time.Second), 80)
	}
	rec(100, "anthropic", "ok-a", 200, now.Add(-4*time.Second), 80)
	rec(100, "openai", "ok-a", 200, now.Add(-4*time.Second), 80)
	rec(100, "openai", "ok-b", 200, now.Add(-4*time.Second), 80)
	rec(101, "anthropic", "ok-a", 200, now.Add(-4*time.Second), 80)
	// 5. Expired target (outside 60s window) must be skipped.
	rec(100, "openai", "expired-model", 500, now.Add(-2*time.Minute), 20000)
	// 6. Verify last_updated_at picks ttfbUpdatedAt from a later canceled attempt when newer than samples.
	tLaterTTFB := now.Add(-1 * time.Second)
	rt.dynamicHealth.record(observation.Attempt{
		UpstreamID:   10,
		CredentialID: 100,
		Native:       "openai",
		WireModel:    "deg-slow",
		Status:       200,
		Canceled:     true,
		StartedAt:    tLaterTTFB.Add(-5 * time.Millisecond),
		FinishedAt:   tLaterTTFB,
		TTFBMs:       int64Ptr(21000),
	})

	snap := rt.HealthWithQuery(now, HealthQuery{UpstreamID: 10})
	if len(snap.Upstreams) != 1 {
		t.Fatalf("expected 1 upstream, got %d", len(snap.Upstreams))
	}
	got := snap.Upstreams[0].ShortWindowTargets
	wantOrder := []struct {
		cid      int64
		native   string
		model    string
		degraded bool
	}{
		{101, "openai", "deg-err", true},
		{100, "openai", "deg-slow", true},
		{100, "openai", "err-half", false},
		{101, "openai", "ok-many", false},
		{100, "anthropic", "ok-a", false},
		{100, "openai", "ok-a", false},
		{100, "openai", "ok-b", false},
		{101, "anthropic", "ok-a", false},
	}
	if len(got) != len(wantOrder) {
		t.Fatalf("short_window_targets len = %d, want %d: %+v", len(got), len(wantOrder), got)
	}
	for i, want := range wantOrder {
		g := got[i]
		if g.CredentialID != want.cid || g.NativeInterface != want.native || g.WireModel != want.model || g.Degraded != want.degraded {
			t.Fatalf("target[%d] = %+v, want %+v", i, g, want)
		}
	}
	if got[1].LastUpdatedAt == nil || !got[1].LastUpdatedAt.Equal(tLaterTTFB) {
		t.Fatalf("expected deg-slow last_updated_at = %v, got %v", tLaterTTFB, got[1].LastUpdatedAt)
	}

	// Verify 24-item cap keeps highest-priority targets first.
	for i := range 30 {
		rec(100, "openai", "extra-"+string(rune('a'+i/26))+string(rune('a'+i%26)), 200, now.Add(-2*time.Second), 50)
	}
	capped := rt.HealthWithQuery(now, HealthQuery{UpstreamID: 10}).Upstreams[0].ShortWindowTargets
	if len(capped) != shortWindowTargetsMax {
		t.Fatalf("expected capped len %d, got %d", shortWindowTargetsMax, len(capped))
	}
	if !capped[0].Degraded || capped[0].WireModel != "deg-err" || !capped[1].Degraded || capped[1].WireModel != "deg-slow" {
		t.Fatalf("expected degraded targets at front after cap, got %+v", capped[:3])
	}
}

func TestHealthWaitingCapacityCountsAndDeduplication(t *testing.T) {
	rt := NewRuntime(nil)
	now := time.Date(2026, 6, 1, 17, 0, 0, 0, time.UTC)

	t100 := target{upstream: database.Upstream{ID: 10}, credential: database.ExecutionCredential{UpstreamCredential: database.UpstreamCredential{ID: 100, UpstreamID: 10}}}
	t101 := target{upstream: database.Upstream{ID: 10}, credential: database.ExecutionCredential{UpstreamCredential: database.UpstreamCredential{ID: 101, UpstreamID: 10}}}
	t200 := target{upstream: database.Upstream{ID: 20}, credential: database.ExecutionCredential{UpstreamCredential: database.UpstreamCredential{ID: 200, UpstreamID: 20}}}

	rt.mu.Lock()
	rt.currentTargets = map[int64]target{100: t100, 101: t101, 200: t200}
	rt.capacityWaiters = []*capacityWaiter{
		{
			// Watches upstream 10 twice (cred 100 twice + cred 101 once) and upstream 20 once (cred 200).
			watch: []candidateModel{
				{target: t100, wire: "m1"},
				{target: t100, wire: "m2"},
				{target: t101, wire: "m1"},
				{target: t200, wire: "m1"},
			},
		},
		{
			// Second active waiter watching only (10, 100).
			watch: []candidateModel{
				{target: t100, wire: "m1"},
			},
		},
		{
			// Removed waiter must not be counted.
			removed: true,
			watch: []candidateModel{
				{target: t100, wire: "m1"},
				{target: t200, wire: "m1"},
			},
		},
	}
	rt.mu.Unlock()

	snap := rt.HealthWithQuery(now, HealthQuery{})
	if snap.WaitingCapacityTotal != 2 {
		t.Fatalf("waiting_capacity_total = %d, want 2", snap.WaitingCapacityTotal)
	}
	if len(snap.Upstreams) != 2 || snap.Upstreams[0].WaitingCapacity != 2 || snap.Upstreams[1].WaitingCapacity != 1 {
		t.Fatalf("unexpected upstream waiting_capacity: %+v", snap.Upstreams)
	}
	if len(snap.Credentials) != 3 ||
		snap.Credentials[0].WaitingCapacity != 2 ||
		snap.Credentials[1].WaitingCapacity != 1 ||
		snap.Credentials[2].WaitingCapacity != 1 {
		t.Fatalf("unexpected credential waiting_capacity: %+v", snap.Credentials)
	}
}

func assertInt64PtrEqual(t *testing.T, name string, got *int64, want int64) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s = nil, want %d", name, want)
	}
	if *got != want {
		t.Fatalf("%s = %d, want %d", name, *got, want)
	}
}

func assertLatencyDist(t *testing.T, prefix string, minP, p50P, p95P, maxP *int64, samples int, wantMin, wantP50, wantP95, wantMax int64, wantSamples int) {
	t.Helper()
	assertInt64PtrEqual(t, prefix+"_min_ms", minP, wantMin)
	assertInt64PtrEqual(t, prefix+"_p50_ms", p50P, wantP50)
	assertInt64PtrEqual(t, prefix+"_p95_ms", p95P, wantP95)
	assertInt64PtrEqual(t, prefix+"_max_ms", maxP, wantMax)
	if samples != wantSamples {
		t.Fatalf("%s_samples = %d, want %d", prefix, samples, wantSamples)
	}
}

func assertLatencyAbsent(t *testing.T, prefix string, minP, p50P, p95P, maxP *int64, samples int) {
	t.Helper()
	if minP != nil || p50P != nil || p95P != nil || maxP != nil || samples != 0 {
		t.Fatalf("%s expected all nil and 0 samples, got min=%v p50=%v p95=%v max=%v samples=%d", prefix, minP, p50P, p95P, maxP, samples)
	}
}

func TestHealthBucketLatencyDistribution(t *testing.T) {
	rt := NewRuntime(nil)
	now := time.Date(2026, 6, 1, 18, 0, 0, 0, time.UTC)

	// Bucket 11 (current slot: 18:00-18:05): 20 unsorted samples for TTFB & Duration, 5 for TTFT.
	ttfbValues := []int64{140, 20, 190, 10, 80, 150, 40, 200, 60, 110, 30, 170, 90, 120, 50, 180, 70, 130, 160, 100}
	ttftValues := []int64{350, 120, 480, 210, 600}
	for i, ttfb := range ttfbValues {
		var ttftPtr *int64
		if i < len(ttftValues) {
			ttftPtr = int64Ptr(ttftValues[i])
		}
		durMs := ttfb + 500
		rt.health.record(observation.Attempt{
			UpstreamID:   10,
			CredentialID: 100,
			Status:       200,
			StartedAt:    now,
			FinishedAt:   now.Add(time.Duration(durMs) * time.Millisecond),
			TTFBMs:       int64Ptr(ttfb),
			TTFTMs:       ttftPtr,
		})
	}

	// Bucket 10 (17:55-18:00): single sample -> min == p50 == p95 == max, samples == 1.
	bSingleTime := now.Add(-5 * time.Minute)
	rt.health.record(observation.Attempt{
		UpstreamID:   10,
		CredentialID: 100,
		Status:       200,
		StartedAt:    bSingleTime,
		FinishedAt:   bSingleTime.Add(130 * time.Millisecond),
		TTFBMs:       int64Ptr(42),
		TTFTMs:       int64Ptr(75),
	})

	// Bucket 9 (17:50-17:55): attempt lacking TTFB and TTFT (transport failure with duration only).
	bDurOnlyTime := now.Add(-10 * time.Minute)
	rt.health.record(observation.Attempt{
		UpstreamID:   10,
		CredentialID: 100,
		State:        "transport_failure",
		StartedAt:    bDurOnlyTime,
		FinishedAt:   bDurOnlyTime.Add(250 * time.Millisecond),
	})

	// Bucket 8 (17:45-17:50): attempt lacking TTFB, TTFT, and Duration (StartedAt zero).
	bNoLatencyTime := now.Add(-15 * time.Minute)
	rt.health.record(observation.Attempt{
		UpstreamID:   10,
		CredentialID: 100,
		State:        "transport_failure",
		FinishedAt:   bNoLatencyTime,
	})

	// Bucket 7 (17:40-17:45): zero-millisecond sample must stay non-nil *int64(0).
	bZeroTime := now.Add(-20 * time.Minute)
	rt.health.record(observation.Attempt{
		UpstreamID:   10,
		CredentialID: 100,
		Status:       200,
		StartedAt:    bZeroTime,
		FinishedAt:   bZeroTime,
		TTFBMs:       int64Ptr(0),
		TTFTMs:       int64Ptr(0),
	})

	// Capture original ring-buffer order before snapshot to prove non-mutation.
	curIdx := bucketIndex(bucketSlot(now))
	origTTFB := slices.Clone(rt.health.upstreams[10].buckets[curIdx].ttfb.slice())
	origTTFT := slices.Clone(rt.health.upstreams[10].buckets[curIdx].ttft.slice())
	origDur := slices.Clone(rt.health.upstreams[10].buckets[curIdx].duration.slice())

	snap1 := rt.HealthWithQuery(now, HealthQuery{UpstreamID: 10})
	snap2 := rt.HealthWithQuery(now, HealthQuery{UpstreamID: 10})

	// Verify underlying sampleRing buffers were not mutated in place.
	if !slices.Equal(rt.health.upstreams[10].buckets[curIdx].ttfb.slice(), origTTFB) {
		t.Fatalf("ttfb sampleRing mutated in place: got %v, want %v", rt.health.upstreams[10].buckets[curIdx].ttfb.slice(), origTTFB)
	}
	if !slices.Equal(rt.health.upstreams[10].buckets[curIdx].ttft.slice(), origTTFT) {
		t.Fatalf("ttft sampleRing mutated in place: got %v, want %v", rt.health.upstreams[10].buckets[curIdx].ttft.slice(), origTTFT)
	}
	if !slices.Equal(rt.health.upstreams[10].buckets[curIdx].duration.slice(), origDur) {
		t.Fatalf("duration sampleRing mutated in place: got %v, want %v", rt.health.upstreams[10].buckets[curIdx].duration.slice(), origDur)
	}

	if len(snap1.Upstreams) != 1 || len(snap1.Upstreams[0].Buckets) != 12 {
		t.Fatalf("expected 1 upstream with 12 buckets, got %+v", snap1.Upstreams)
	}
	if len(snap1.Credentials) != 1 || len(snap1.Credentials[0].Buckets) != 12 {
		t.Fatalf("expected 1 credential with 12 buckets, got %+v", snap1.Credentials)
	}

	// Verify both upstream & credential buckets and repeated snapshot consistency.
	for label, buckets := range map[string][]HealthBucket{
		"upstream_snap1":   snap1.Upstreams[0].Buckets,
		"credential_snap1": snap1.Credentials[0].Buckets,
		"upstream_snap2":   snap2.Upstreams[0].Buckets,
	} {
		// Multi-sample bucket (index 11): check min <= p50 <= p95 <= max and match observation.Percentile.
		bMulti := buckets[11]
		if bMulti.Total != 20 {
			t.Fatalf("%s bMulti.Total = %d, want 20", label, bMulti.Total)
		}
		assertLatencyDist(t, label+".ttfb", bMulti.TTFBMinMs, bMulti.TTFBP50Ms, bMulti.TTFBP95Ms, bMulti.TTFBMaxMs, bMulti.TTFBSamples, 10, 100, 190, 200, 20)
		assertLatencyDist(t, label+".ttft", bMulti.TTFTMinMs, bMulti.TTFTP50Ms, bMulti.TTFTP95Ms, bMulti.TTFTMaxMs, bMulti.TTFTSamples, 120, 350, 600, 600, 5)
		assertLatencyDist(t, label+".duration", bMulti.DurationMinMs, bMulti.DurationP50Ms, bMulti.DurationP95Ms, bMulti.DurationMaxMs, bMulti.DurationSamples, 510, 600, 690, 700, 20)
		if want := observation.Percentile(ttfbValues, 50); *bMulti.TTFBP50Ms != *want {
			t.Fatalf("%s ttfb p50 = %d, observation.Percentile = %d", label, *bMulti.TTFBP50Ms, *want)
		}
		if want := observation.Percentile(ttfbValues, 95); *bMulti.TTFBP95Ms != *want {
			t.Fatalf("%s ttfb p95 = %d, observation.Percentile = %d", label, *bMulti.TTFBP95Ms, *want)
		}

		// Single-sample bucket (index 10).
		bSingle := buckets[10]
		if bSingle.Total != 1 {
			t.Fatalf("%s bSingle.Total = %d, want 1", label, bSingle.Total)
		}
		assertLatencyDist(t, label+".single.ttfb", bSingle.TTFBMinMs, bSingle.TTFBP50Ms, bSingle.TTFBP95Ms, bSingle.TTFBMaxMs, bSingle.TTFBSamples, 42, 42, 42, 42, 1)
		assertLatencyDist(t, label+".single.ttft", bSingle.TTFTMinMs, bSingle.TTFTP50Ms, bSingle.TTFTP95Ms, bSingle.TTFTMaxMs, bSingle.TTFTSamples, 75, 75, 75, 75, 1)
		assertLatencyDist(t, label+".single.duration", bSingle.DurationMinMs, bSingle.DurationP50Ms, bSingle.DurationP95Ms, bSingle.DurationMaxMs, bSingle.DurationSamples, 130, 130, 130, 130, 1)

		// Duration-only bucket (index 9): TTFB and TTFT absent.
		bDurOnly := buckets[9]
		if bDurOnly.Total != 1 {
			t.Fatalf("%s bDurOnly.Total = %d, want 1", label, bDurOnly.Total)
		}
		assertLatencyAbsent(t, label+".durOnly.ttfb", bDurOnly.TTFBMinMs, bDurOnly.TTFBP50Ms, bDurOnly.TTFBP95Ms, bDurOnly.TTFBMaxMs, bDurOnly.TTFBSamples)
		assertLatencyAbsent(t, label+".durOnly.ttft", bDurOnly.TTFTMinMs, bDurOnly.TTFTP50Ms, bDurOnly.TTFTP95Ms, bDurOnly.TTFTMaxMs, bDurOnly.TTFTSamples)
		assertLatencyDist(t, label+".durOnly.duration", bDurOnly.DurationMinMs, bDurOnly.DurationP50Ms, bDurOnly.DurationP95Ms, bDurOnly.DurationMaxMs, bDurOnly.DurationSamples, 250, 250, 250, 250, 1)

		// No-latency bucket (index 8): Total=1 but all latency fields absent.
		bNoLat := buckets[8]
		if bNoLat.Total != 1 {
			t.Fatalf("%s bNoLat.Total = %d, want 1", label, bNoLat.Total)
		}
		assertLatencyAbsent(t, label+".noLat.ttfb", bNoLat.TTFBMinMs, bNoLat.TTFBP50Ms, bNoLat.TTFBP95Ms, bNoLat.TTFBMaxMs, bNoLat.TTFBSamples)
		assertLatencyAbsent(t, label+".noLat.ttft", bNoLat.TTFTMinMs, bNoLat.TTFTP50Ms, bNoLat.TTFTP95Ms, bNoLat.TTFTMaxMs, bNoLat.TTFTSamples)
		assertLatencyAbsent(t, label+".noLat.duration", bNoLat.DurationMinMs, bNoLat.DurationP50Ms, bNoLat.DurationP95Ms, bNoLat.DurationMaxMs, bNoLat.DurationSamples)

		// Zero-millisecond sample bucket (index 7): non-nil *int64(0) and samples == 1.
		bZero := buckets[7]
		if bZero.Total != 1 {
			t.Fatalf("%s bZero.Total = %d, want 1", label, bZero.Total)
		}
		assertLatencyDist(t, label+".zero.ttfb", bZero.TTFBMinMs, bZero.TTFBP50Ms, bZero.TTFBP95Ms, bZero.TTFBMaxMs, bZero.TTFBSamples, 0, 0, 0, 0, 1)
		assertLatencyDist(t, label+".zero.ttft", bZero.TTFTMinMs, bZero.TTFTP50Ms, bZero.TTFTP95Ms, bZero.TTFTMaxMs, bZero.TTFTSamples, 0, 0, 0, 0, 1)
		assertLatencyDist(t, label+".zero.duration", bZero.DurationMinMs, bZero.DurationP50Ms, bZero.DurationP95Ms, bZero.DurationMaxMs, bZero.DurationSamples, 0, 0, 0, 0, 1)

		// Empty bucket (index 0): Total=0 and all latency fields absent.
		bEmpty := buckets[0]
		if bEmpty.Total != 0 {
			t.Fatalf("%s bEmpty.Total = %d, want 0", label, bEmpty.Total)
		}
		assertLatencyAbsent(t, label+".empty.ttfb", bEmpty.TTFBMinMs, bEmpty.TTFBP50Ms, bEmpty.TTFBP95Ms, bEmpty.TTFBMaxMs, bEmpty.TTFBSamples)
		assertLatencyAbsent(t, label+".empty.ttft", bEmpty.TTFTMinMs, bEmpty.TTFTP50Ms, bEmpty.TTFTP95Ms, bEmpty.TTFTMaxMs, bEmpty.TTFTSamples)
		assertLatencyAbsent(t, label+".empty.duration", bEmpty.DurationMinMs, bEmpty.DurationP50Ms, bEmpty.DurationP95Ms, bEmpty.DurationMaxMs, bEmpty.DurationSamples)
	}

	// Verify JSON serialization: empty/absent fields omitted, 0ms values explicitly emitted as 0.
	latencyKeys := []string{
		"ttfb_min_ms", "ttfb_p50_ms", "ttfb_p95_ms", "ttfb_max_ms", "ttfb_samples",
		"ttft_min_ms", "ttft_p50_ms", "ttft_p95_ms", "ttft_max_ms", "ttft_samples",
		"duration_min_ms", "duration_p50_ms", "duration_p95_ms", "duration_max_ms", "duration_samples",
	}

	decodeBucketJSON := func(hb HealthBucket) map[string]any {
		t.Helper()
		raw, err := json.Marshal(hb)
		if err != nil {
			t.Fatalf("json.Marshal(HealthBucket) failed: %v", err)
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatalf("json.Unmarshal(HealthBucket) failed: %v", err)
		}
		return m
	}

	emptyJSON := decodeBucketJSON(snap1.Upstreams[0].Buckets[0])
	for _, k := range latencyKeys {
		if _, exists := emptyJSON[k]; exists {
			t.Fatalf("empty bucket unexpectedly serialized key %q: %v", k, emptyJSON)
		}
	}

	durOnlyJSON := decodeBucketJSON(snap1.Upstreams[0].Buckets[9])
	for _, k := range latencyKeys[:10] {
		if _, exists := durOnlyJSON[k]; exists {
			t.Fatalf("duration-only bucket unexpectedly serialized key %q: %v", k, durOnlyJSON)
		}
	}
	for _, k := range []string{"duration_min_ms", "duration_p50_ms", "duration_p95_ms", "duration_max_ms"} {
		if v, ok := durOnlyJSON[k].(float64); !ok || v != 250 {
			t.Fatalf("duration-only bucket %q = %v, want 250", k, durOnlyJSON[k])
		}
	}
	if v, ok := durOnlyJSON["duration_samples"].(float64); !ok || v != 1 {
		t.Fatalf("duration-only bucket duration_samples = %v, want 1", durOnlyJSON["duration_samples"])
	}

	zeroJSON := decodeBucketJSON(snap1.Upstreams[0].Buckets[7])
	for _, k := range []string{
		"ttfb_min_ms", "ttfb_p50_ms", "ttfb_p95_ms", "ttfb_max_ms",
		"ttft_min_ms", "ttft_p50_ms", "ttft_p95_ms", "ttft_max_ms",
		"duration_min_ms", "duration_p50_ms", "duration_p95_ms", "duration_max_ms",
	} {
		v, ok := zeroJSON[k].(float64)
		if !ok || v != 0 {
			t.Fatalf("zero-ms bucket %q = %v (present=%v), want 0", k, zeroJSON[k], ok)
		}
	}
	for _, k := range []string{"ttfb_samples", "ttft_samples", "duration_samples"} {
		v, ok := zeroJSON[k].(float64)
		if !ok || v != 1 {
			t.Fatalf("zero-ms bucket %q = %v (present=%v), want 1", k, zeroJSON[k], ok)
		}
	}
}
