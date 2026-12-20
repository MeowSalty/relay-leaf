package observation

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestLatencyHistogramBucketsAndBounds(t *testing.T) {
	if len(LatencyBucketUpperBounds) != 27 {
		t.Fatalf("expected 27 upper bounds, got %d", len(LatencyBucketUpperBounds))
	}
	for i := 1; i < len(LatencyBucketUpperBounds); i++ {
		if LatencyBucketUpperBounds[i] <= LatencyBucketUpperBounds[i-1] {
			t.Fatalf("bounds not strictly increasing at %d: %v", i, LatencyBucketUpperBounds)
		}
	}
	if LatencyBucketUpperBounds[0] != 25 || LatencyBucketUpperBounds[26] != 300000 {
		t.Fatalf("unexpected boundary endpoints: first=%d last=%d", LatencyBucketUpperBounds[0], LatencyBucketUpperBounds[26])
	}

	var h LatencyHistogram
	// Negative clamped to 0 -> bucket 0
	h.Add(-15)
	// Exact upper bound 25 -> bucket 0
	h.Add(25)
	// 26 -> bucket 1 (<=50)
	h.Add(26)
	// Exact upper bound 300000 -> bucket 26
	h.Add(300000)
	// Overflow 300001 -> bucket 27
	h.Add(300001)

	if h.Count != 5 {
		t.Fatalf("expected count=5, got %d", h.Count)
	}
	if h.SumMs != 0+25+26+300000+300001 {
		t.Fatalf("unexpected sum=%d", h.SumMs)
	}
	if h.Buckets[0] != 2 || h.Buckets[1] != 1 || h.Buckets[26] != 1 || h.Buckets[27] != 1 {
		t.Fatalf("unexpected bucket distribution: %v", h.Buckets)
	}
}

func TestLatencyHistogramAvgPercentileAndOverflow(t *testing.T) {
	var empty LatencyHistogram
	if !empty.IsZero() {
		t.Fatal("zero histogram should report IsZero() == true")
	}
	if empty.AvgMs() != nil || empty.PercentileMs(50) != nil || empty.PercentileMs(95) != nil {
		t.Fatalf("empty histogram must return nil avg and percentiles")
	}

	// 10 samples in bucket 1 (25, 50], exact values all 40ms
	var h LatencyHistogram
	for i := 0; i < 10; i++ {
		h.Add(40)
	}
	if avg := h.AvgMs(); avg == nil || *avg != 40 {
		t.Fatalf("expected avg=40, got %v", avg)
	}
	// Linear interpolation in (25, 50]: p50 -> 25 + 25*0.5 = 37.5 -> 38; p95 -> 25 + 25*0.95 = 48.75 -> 49.
	p50 := h.PercentileMs(50)
	p95 := h.PercentileMs(95)
	if p50 == nil || *p50 != 38 {
		t.Fatalf("expected p50=38, got %v", p50)
	}
	if p95 == nil || *p95 != 49 {
		t.Fatalf("expected p95=49, got %v", p95)
	}
	if h.PercentileMs(0) != nil || h.PercentileMs(101) != nil {
		t.Fatal("out-of-range percentile must return nil")
	}

	// Overflow bucket returns 300000.
	var over LatencyHistogram
	over.Add(450000)
	if avg := over.AvgMs(); avg == nil || *avg != 450000 {
		t.Fatalf("expected exact avg=450000 even for overflow, got %v", avg)
	}
	if p := over.PercentileMs(50); p == nil || *p != 300000 {
		t.Fatalf("expected overflow p50=300000, got %v", p)
	}
	if p := over.PercentileMs(95); p == nil || *p != 300000 {
		t.Fatalf("expected overflow p95=300000, got %v", p)
	}
}

func TestLatencyHistogramMergeAndMonotonicity(t *testing.T) {
	var a, b LatencyHistogram
	for _, ms := range []int64{10, 20, 80, 120, 500} {
		a.Add(ms)
	}
	for _, ms := range []int64{1500, 4000, 12000, 60000, 400000} {
		b.Add(ms)
	}
	a.Merge(b)
	if a.Count != 10 {
		t.Fatalf("expected merged count=10, got %d", a.Count)
	}
	if a.SumMs != 10+20+80+120+500+1500+4000+12000+60000+400000 {
		t.Fatalf("unexpected merged sum=%d", a.SumMs)
	}
	var prev int64
	for p := 1; p <= 100; p++ {
		val := a.PercentileMs(p)
		if val == nil {
			t.Fatalf("nil percentile at p=%d", p)
		}
		if *val < prev {
			t.Fatalf("non-monotonic percentile at p=%d: %d < %d", p, *val, prev)
		}
		prev = *val
	}
	// p95 should land in the 10th sample (overflow bucket -> 300000).
	if p95 := a.PercentileMs(95); p95 == nil || *p95 != 300000 {
		t.Fatalf("expected p95=300000, got %v", p95)
	}
}

func TestLatencyHistogramJSONRoundTripAndEdgeCases(t *testing.T) {
	var h LatencyHistogram
	h.Add(20)
	h.Add(100)
	h.Add(350000)

	raw, err := json.Marshal(h)
	if err != nil {
		t.Fatalf("marshal failed: %v", err)
	}
	// Must be compact sparse representation: only buckets 0, 3, 27 present.
	s := string(raw)
	if !strings.Contains(s, `"c":3`) || !strings.Contains(s, `"s":350120`) ||
		!strings.Contains(s, `"0":1`) || !strings.Contains(s, `"3":1`) || !strings.Contains(s, `"27":1`) ||
		strings.Contains(s, `"1":`) {
		t.Fatalf("unexpected compact JSON: %s", s)
	}

	var decoded LatencyHistogram
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if decoded != h {
		t.Fatalf("round-trip mismatch: got %+v want %+v", decoded, h)
	}

	// Null / empty object / zero-value round-trip.
	for _, input := range []string{`null`, `{}`, `{"c":0,"s":0}`, `{"c":0,"s":0,"b":{}}`} {
		var z LatencyHistogram
		z.Add(50) // ensure stale state is cleared on unmarshal
		if err := json.Unmarshal([]byte(input), &z); err != nil {
			t.Fatalf("unmarshal %s failed: %v", input, err)
		}
		if !z.IsZero() || z.SumMs != 0 || z.Buckets[1] != 0 {
			t.Fatalf("expected zero histogram for %s, got %+v", input, z)
		}
	}

	// Invalid JSON payloads must fail cleanly.
	for _, bad := range []string{`{"c":-1,"s":0}`, `{"c":1,"s":10,"b":{"28":1}}`, `{"c":1,"s":10,"b":{"-1":1}}`, `{"c":1,"s":10,"b":{"0":-2}}`, `{"c":1,"s":10,"b":{"abc":1}}`} {
		var target LatencyHistogram
		if err := json.Unmarshal([]byte(bad), &target); err == nil {
			t.Fatalf("expected error for malformed histogram JSON %s", bad)
		}
	}
}
