package gateway

import (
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
	rt.cooldowns[cooldownKey{credential: 11, native: op.native, endpoint: op.endpoint, model: "expired"}] = cooldownState{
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
