package policy

import (
	"context"
	"strings"
	"testing"
)

func TestRuntimeHealthReadOnlyAndNone(t *testing.T) {
	t.Run("nil runtime_health is None", func(t *testing.T) {
		prog, err := Compile("test.star", `
def response_headers(ctx):
    if ctx.runtime_health != None:
        fail("expected None")
    return None
`)
		if err != nil {
			t.Fatalf("compile: %v", err)
		}
		if _, err := prog.Run(context.Background(), ResponseHeaders, Input{Facts: map[string]any{}}, Limits{}); err != nil {
			t.Fatalf("run: %v", err)
		}
	})

	t.Run("runtime_health fields readable and frozen", func(t *testing.T) {
		ttfb := int64(320)
		tps := 42.5
		input := Input{
			Facts: map[string]any{},
			RuntimeHealth: &RuntimeHealthView{
				ErrorRate:      0.25,
				SmoothedTTFBMs: &ttfb,
				TokensPerSec:   &tps,
				InFlight:       3,
				Tier:           "normal",
				Cooldown:       false,
				Suspended:      false,
				SampleCount:    8,
			},
		}
		readProg, err := Compile("read.star", `
def response_headers(ctx):
    h = ctx.runtime_health
    if h["error_rate"] != 0.25 or h["smoothed_ttfb_ms"] != 320 or h["tokens_per_sec"] != 42.5:
        fail("unexpected metrics")
    if h["in_flight"] != 3 or h["tier"] != "normal" or h["cooldown"] != False or h["suspended"] != False or h["sample_count"] != 8:
        fail("unexpected state")
    return None
`)
		if err != nil {
			t.Fatalf("compile read: %v", err)
		}
		if _, err := readProg.Run(context.Background(), ResponseHeaders, input, Limits{}); err != nil {
			t.Fatalf("run read: %v", err)
		}

		mutateProg, err := Compile("mutate.star", `
def response_headers(ctx):
    ctx.runtime_health["tier"] = "fast"
    return None
`)
		if err != nil {
			t.Fatalf("compile mutate: %v", err)
		}
		if _, err := mutateProg.Run(context.Background(), ResponseHeaders, input, Limits{}); err == nil {
			t.Fatalf("expected error when mutating frozen ctx.runtime_health")
		}
	})

	t.Run("prepare_request runtime_health nil and read-only", func(t *testing.T) {
		noneProg, err := Compile("prep_none.star", `
def prepare_request(ctx):
    if ctx.runtime_health != None:
        fail("expected None in entry prepare_request")
    return None
`)
		if err != nil {
			t.Fatalf("compile prep_none: %v", err)
		}
		if _, err := noneProg.Run(context.Background(), PrepareRequest, Input{Facts: map[string]any{"scope": "entry"}}, Limits{}); err != nil {
			t.Fatalf("run prep_none: %v", err)
		}

		ttfb := int64(250)
		tps := 38.4
		prepInput := Input{
			Facts: map[string]any{"scope": "target"},
			RuntimeHealth: &RuntimeHealthView{
				ErrorRate:      0.1,
				SmoothedTTFBMs: &ttfb,
				TokensPerSec:   &tps,
				InFlight:       2,
				Tier:           "normal",
				Cooldown:       false,
				Suspended:      false,
				SampleCount:    4,
			},
		}
		readPrep, err := Compile("prep_read.star", `
def prepare_request(ctx):
    h = ctx.runtime_health
    if h == None or h["error_rate"] != 0.1 or h["smoothed_ttfb_ms"] != 250 or h["tokens_per_sec"] != 38.4:
        fail("unexpected prepare_request runtime_health metrics")
    if h["in_flight"] != 2 or h["tier"] != "normal" or h["sample_count"] != 4:
        fail("unexpected prepare_request runtime_health state")
    return {"headers": {"X-Health-Tier": [h["tier"]]}}
`)
		if err != nil {
			t.Fatalf("compile prep_read: %v", err)
		}
		res, err := readPrep.Run(context.Background(), PrepareRequest, prepInput, Limits{})
		if err != nil {
			t.Fatalf("run prep_read: %v", err)
		}
		if vals := res.Headers["X-Health-Tier"]; len(vals) != 1 || vals[0] != "normal" {
			t.Fatalf("unexpected headers: %+v", res.Headers)
		}

		mutatePrep, err := Compile("prep_mutate.star", `
def prepare_request(ctx):
    ctx.runtime_health["tier"] = "fast"
    return None
`)
		if err != nil {
			t.Fatalf("compile prep_mutate: %v", err)
		}
		if _, err := mutatePrep.Run(context.Background(), PrepareRequest, prepInput, Limits{}); err == nil {
			t.Fatalf("expected error when mutating frozen ctx.runtime_health in prepare_request")
		}
	})
}

func TestIsolateActionValidation(t *testing.T) {
	t.Run("rejected in prepare_request", func(t *testing.T) {
		prog, err := Compile("prep.star", `
def prepare_request(ctx):
    return {"isolate": {"scope": "target", "mode": "suspend", "reason": "bad"}}
`)
		if err != nil {
			t.Fatalf("compile: %v", err)
		}
		if _, err := prog.Run(context.Background(), PrepareRequest, Input{Facts: map[string]any{}}, Limits{}); err == nil {
			t.Fatalf("expected error for isolate in prepare_request")
		}
	})

	t.Run("cooldown clamped to 3600000ms", func(t *testing.T) {
		prog, err := Compile("cool.star", `
def response_headers(ctx):
    return {"isolate": {"scope": "credential", "mode": "cooldown", "duration_ms": 9999999, "reason": "rate_spike"}}
`)
		if err != nil {
			t.Fatalf("compile: %v", err)
		}
		res, err := prog.Run(context.Background(), ResponseHeaders, Input{Facts: map[string]any{}}, Limits{})
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		if res.Isolate == nil {
			t.Fatalf("expected Isolate action")
		}
		if res.Isolate.Scope != "credential" || res.Isolate.Mode != "cooldown" || res.Isolate.DurationMs != 3600000 || res.Isolate.Reason != "rate_spike" {
			t.Fatalf("unexpected isolate: %+v", res.Isolate)
		}
	})

	t.Run("suspend valid in attempt_result", func(t *testing.T) {
		prog, err := Compile("susp.star", `
def attempt_result(ctx):
    return {"isolate": {"scope": "upstream", "mode": "suspend", "reason": "outage"}}
`)
		if err != nil {
			t.Fatalf("compile: %v", err)
		}
		res, err := prog.Run(context.Background(), AttemptResult, Input{Facts: map[string]any{}}, Limits{})
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		if res.Isolate == nil || res.Isolate.Scope != "upstream" || res.Isolate.Mode != "suspend" || res.Isolate.DurationMs != 0 {
			t.Fatalf("unexpected isolate: %+v", res.Isolate)
		}
	})

	t.Run("invalid scope, reason, or duration rejected", func(t *testing.T) {
		cases := []string{
			`{"scope": "global", "mode": "suspend", "reason": "x"}`,
			`{"scope": "target", "mode": "cooldown", "duration_ms": 0, "reason": "x"}`,
			`{"scope": "target", "mode": "suspend", "duration_ms": 1000, "reason": "x"}`,
			`{"scope": "target", "mode": "suspend", "reason": ""}`,
			`{"scope": "target", "mode": "suspend", "reason": "` + strings.Repeat("a", 65) + `"}`,
		}
		for _, expr := range cases {
			prog, err := Compile("bad.star", "def response_body(ctx):\n    return {\"isolate\": "+expr+"}\n")
			if err != nil {
				t.Fatalf("compile: %v", err)
			}
			if _, err := prog.Run(context.Background(), ResponseBody, Input{Facts: map[string]any{}}, Limits{}); err == nil {
				t.Fatalf("expected error for isolate %s", expr)
			}
		}
	})
}
