package gateway

import (
	"testing"
	"time"

	"relay-leaf/backend/internal/observation"
)

func TestInFlightSnapshotSortingFilteringAndTruncation(t *testing.T) {
	rt := NewRuntime(nil)
	t0 := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	r1 := rt.inFlight.register("req-1", t0.Add(-30*time.Second))
	r1.setOperation("anthropic/v1/messages")
	r1.setCaller(101, "configuration")
	r1.setProfile(11, "input")
	r1.setModel("claude-sonnet", "routing")
	r1.beginAttempt(1, t0.Add(-29*time.Second), 5, 8, "anthropic", "v1", "messages", "wire-a")
	r1.setResponseHeaders(200, "sse", 320)
	r1.setFirstEvent(450)
	r1.setDelivering()

	r2 := rt.inFlight.register("req-2", t0.Add(-10*time.Second))
	r2.setOperation("openai/v1/chat_completions")
	r2.setCaller(102, "routing")
	r2.setModel("gpt-5", "routing")
	r2.beginAttempt(2, t0.Add(-5*time.Second), 6, 9, "openai", "v1", "chat_completions", "wire-b")

	r3 := rt.inFlight.register("req-3", t0.Add(-2*time.Second))
	r3.setOperation("openai/v1/responses")
	r3.setCaller(101, "routing")
	r3.setModel("gpt-5", "routing")

	// All items sorted by started_at DESC.
	all := rt.InFlight(t0, InFlightQuery{})
	if all.Scope != "current_process" || all.Total != 3 || all.Truncated || len(all.Items) != 3 {
		t.Fatalf("unexpected all snapshot: %+v", all)
	}
	if all.Items[0].ID != "req-3" || all.Items[1].ID != "req-2" || all.Items[2].ID != "req-1" {
		t.Fatalf("unexpected order: %+v", all.Items)
	}
	if all.Items[2].ElapsedMs != 30000 || all.Items[2].Stage != "delivery" {
		t.Fatalf("unexpected req-1 timing/stage: %+v", all.Items[2])
	}
	ca := all.Items[2].CurrentAttempt
	if ca == nil || ca.Phase != "streaming" || ca.Status != 200 || ca.ResponseMode != "sse" || ca.TTFBMs == nil || *ca.TTFBMs != 320 || ca.TTFTMs == nil || *ca.TTFTMs != 450 {
		t.Fatalf("unexpected req-1 attempt: %+v", ca)
	}

	// Filter by caller_id.
	byCaller := rt.InFlight(t0, InFlightQuery{CallerID: 101})
	if byCaller.Total != 2 || len(byCaller.Items) != 2 || byCaller.Items[0].ID != "req-3" || byCaller.Items[1].ID != "req-1" {
		t.Fatalf("unexpected caller filter: %+v", byCaller)
	}

	// Filter by upstream_id / wire_model requires active current_attempt.
	byUpstream := rt.InFlight(t0, InFlightQuery{UpstreamID: 6, WireModel: "wire-b"})
	if byUpstream.Total != 1 || len(byUpstream.Items) != 1 || byUpstream.Items[0].ID != "req-2" {
		t.Fatalf("unexpected upstream/model filter: %+v", byUpstream)
	}
	if byUpstream.Items[0].CurrentAttempt.Phase != "waiting_response" {
		t.Fatalf("expected waiting_response phase, got %+v", byUpstream.Items[0].CurrentAttempt)
	}

	// Limit & truncation.
	limited := rt.InFlight(t0, InFlightQuery{Limit: 2})
	if limited.Total != 3 || !limited.Truncated || len(limited.Items) != 2 {
		t.Fatalf("unexpected limited snapshot: %+v", limited)
	}

	// Finish attempt and unregister.
	r1.finishAttempt(observation.Attempt{})
	afterFinish := rt.InFlight(t0, InFlightQuery{CallerID: 101})
	if afterFinish.Items[1].AttemptsCompleted != 1 || afterFinish.Items[1].CurrentAttempt != nil {
		t.Fatalf("expected finished attempt reflected, got %+v", afterFinish.Items[1])
	}
	rt.inFlight.unregister("req-1")
	rt.inFlight.unregister("req-2")
	rt.inFlight.unregister("req-3")
	empty := rt.InFlight(t0, InFlightQuery{})
	if empty.Total != 0 || empty.Items == nil || len(empty.Items) != 0 {
		t.Fatalf("expected non-nil empty items slice, got %+v", empty)
	}
}
