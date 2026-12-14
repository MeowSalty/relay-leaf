package policy

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestUnitBudgetStepsSingleVsCumulative(t *testing.T) {
	loop := compileTest(t,
		"def prepare_request(ctx):",
		"  n = 0",
		"  for i in range(40):",
		"    n += i",
		"  return None",
	)
	huge := compileTest(t,
		"def prepare_request(ctx):",
		"  n = 0",
		"  for i in range(10000):",
		"    n += i",
		"  return None",
	)

	// Single-call limit exceeded when unit still has headroom -> ErrBudget, NOT ErrUnitBudget.
	unit := DefaultUnitBudget()
	_, err := huge.Run(context.Background(), PrepareRequest, Input{}, Limits{Steps: 200, Unit: unit})
	if !errors.Is(err, ErrBudget) || errors.Is(err, ErrUnitBudget) {
		t.Fatalf("single-call step limit returned %v, want ErrBudget (not ErrUnitBudget)", err)
	}

	// Multiple calls each under single-call limit cumulatively exhaust UnitBudget -> ErrUnitBudget.
	unit = &UnitBudget{Steps: 900, InputBytes: 64 << 10, OutputBytes: 64 << 10, WallTime: time.Second}
	limits := Limits{Steps: 600, Unit: unit}
	succeeded := 0
	var lastErr error
	for range 10 {
		_, err = loop.Run(context.Background(), PrepareRequest, Input{}, limits)
		if err != nil {
			lastErr = err
			break
		}
		succeeded++
	}
	if succeeded == 0 || !errors.Is(lastErr, ErrUnitBudget) || !errors.Is(lastErr, ErrBudget) {
		t.Fatalf("cumulative steps: succeeded=%d err=%v, want >=1 success then ErrUnitBudget", succeeded, lastErr)
	}
	if unit.Steps != 0 {
		t.Fatalf("expected exhausted unit steps to be 0, got %d", unit.Steps)
	}
}

func TestUnitBudgetInputBytesContextAndLazyBody(t *testing.T) {
	reader := compileTest(t,
		"def prepare_request(ctx):",
		"  text, err = ctx.text()",
		"  if err != None:",
		"    return {'headers': {'X-View': ['unavailable']}}",
		"  return {'headers': {'X-Len': [str(len(text))]}}",
	)
	body := []byte(strings.Repeat("a", 120))
	loadBody := func(context.Context) ([]byte, error) { return body, nil }

	// Cumulative lazy body reads exhaust unit InputBytes -> hard ErrUnitBudget (not swallowed as ErrViewUnknown).
	unit := &UnitBudget{Steps: 100_000, InputBytes: 240, OutputBytes: 64 << 10, WallTime: time.Second}
	limits := Limits{InputBytes: 256, Unit: unit}
	res1, err := reader.Run(context.Background(), PrepareRequest, Input{Body: loadBody}, limits)
	if err != nil || len(res1.Headers["X-Len"]) != 1 || res1.Headers["X-Len"][0] != "120" {
		t.Fatalf("first read got %+v, %v", res1, err)
	}
	_, err = reader.Run(context.Background(), PrepareRequest, Input{Body: loadBody}, limits)
	if !errors.Is(err, ErrUnitBudget) || !errors.Is(err, ErrBudget) {
		t.Fatalf("second lazy body read returned %v, want ErrUnitBudget", err)
	}
	if unit.InputBytes != 0 {
		t.Fatalf("expected exhausted unit input bytes to be 0, got %d", unit.InputBytes)
	}

	// Single-call oversized body (> Limits.InputBytes) still reports soft view unavailable.
	oversized := []byte(strings.Repeat("b", 400))
	unit = DefaultUnitBudget()
	res, err := reader.Run(context.Background(), PrepareRequest, Input{
		Body: func(context.Context) ([]byte, error) { return oversized, nil },
	}, Limits{InputBytes: 256, Unit: unit})
	if err != nil || len(res.Headers["X-View"]) != 1 || res.Headers["X-View"][0] != "unavailable" {
		t.Fatalf("oversized single body got %+v, %v, want soft unavailable", res, err)
	}

	// Cumulative makeContext headers exhaust unit InputBytes -> ErrUnitBudget.
	noop := compileTest(t, "def prepare_request(ctx):\n  return None\n")
	headers := http.Header{"X-Pad": {strings.Repeat("h", 120)}}
	unit = &UnitBudget{Steps: 100_000, InputBytes: 250, OutputBytes: 64 << 10, WallTime: time.Second}
	if _, err := noop.Run(context.Background(), PrepareRequest, Input{Headers: headers}, Limits{InputBytes: 200, Unit: unit}); err != nil {
		t.Fatalf("first header pass failed: %v", err)
	}
	if _, err := noop.Run(context.Background(), PrepareRequest, Input{Headers: headers}, Limits{InputBytes: 200, Unit: unit}); !errors.Is(err, ErrUnitBudget) {
		t.Fatalf("second header pass returned %v, want ErrUnitBudget", err)
	}
}

func TestUnitBudgetOutputBytesAndMemoryRecordCap(t *testing.T) {
	writer := compileTest(t,
		"def response_body(ctx):",
		"  return {'body': {'text': 'x' * 120}}",
	)
	unit := &UnitBudget{Steps: 100_000, InputBytes: 64 << 10, OutputBytes: 220, WallTime: time.Second}
	limits := Limits{OutputBytes: 200, Unit: unit}
	if _, err := writer.Run(context.Background(), ResponseBody, Input{}, limits); err != nil {
		t.Fatalf("first output failed: %v", err)
	}
	if _, err := writer.Run(context.Background(), ResponseBody, Input{}, limits); !errors.Is(err, ErrUnitBudget) {
		t.Fatalf("second output returned %v, want ErrUnitBudget", err)
	}
	if unit.OutputBytes != 0 {
		t.Fatalf("expected exhausted unit output bytes to be 0, got %d", unit.OutputBytes)
	}

	// Exceeding the 4 KiB per-record memory cap when unit has >4 KiB remaining must NOT be classified as ErrUnitBudget.
	bigMemory := compileTest(t,
		"def prepare_request(ctx):",
		"  return {'memory': {'action': 'write', 'scope': 'independent', 'evidence': 'written', 'data': {'pad': 'm' * 5000}}}",
	)
	unit = &UnitBudget{Steps: 100_000, InputBytes: 64 << 10, OutputBytes: 10_000, WallTime: time.Second}
	_, err := bigMemory.Run(context.Background(), PrepareRequest, Input{MemoryEnabled: true}, Limits{OutputBytes: 20_000, Unit: unit})
	if !errors.Is(err, ErrBudget) || errors.Is(err, ErrUnitBudget) {
		t.Fatalf("oversized memory record returned %v, want single-call ErrBudget (not ErrUnitBudget)", err)
	}
}

func TestUnitBudgetWallTimePreExhaustedAndCumulative(t *testing.T) {
	noop := compileTest(t, "def prepare_request(ctx):\n  return None\n")
	unit := &UnitBudget{Steps: 100_000, InputBytes: 64 << 10, OutputBytes: 64 << 10, WallTime: 0}
	if _, err := noop.Run(context.Background(), PrepareRequest, Input{}, Limits{Unit: unit}); !errors.Is(err, ErrUnitBudget) {
		t.Fatalf("zero wall time unit returned %v, want ErrUnitBudget", err)
	}

	slow := compileTest(t,
		"def prepare_request(ctx):",
		"  _, _ = ctx.text()",
		"  return None",
	)
	unit = &UnitBudget{Steps: 100_000, InputBytes: 64 << 10, OutputBytes: 64 << 10, WallTime: 35 * time.Millisecond}
	_, err := slow.Run(context.Background(), PrepareRequest, Input{
		Body: func(ctx context.Context) ([]byte, error) {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(150 * time.Millisecond):
				return []byte("ok"), nil
			}
		},
	}, Limits{WallTime: 250 * time.Millisecond, Unit: unit})
	if !errors.Is(err, ErrUnitBudget) {
		t.Fatalf("unit wall time cap returned %v, want ErrUnitBudget", err)
	}
}
