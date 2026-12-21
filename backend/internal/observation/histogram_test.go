package observation

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestLatencyHistogramBucketsAndBounds(t *testing.T) {
	if LatencyHistogramBuckets != 34 {
		t.Fatalf("expected 34 total buckets, got %d", LatencyHistogramBuckets)
	}
	if LatencyHistogramOverflowMs != 3600000 {
		t.Fatalf("expected overflow sentinel 3600000ms, got %d", LatencyHistogramOverflowMs)
	}
	if len(LatencyBucketUpperBounds) != 33 {
		t.Fatalf("expected 33 upper bounds, got %d", len(LatencyBucketUpperBounds))
	}
	for i := 1; i < len(LatencyBucketUpperBounds); i++ {
		if LatencyBucketUpperBounds[i] <= LatencyBucketUpperBounds[i-1] {
			t.Fatalf("bounds not strictly increasing at %d: %v", i, LatencyBucketUpperBounds)
		}
	}
	if LatencyBucketUpperBounds[0] != 25 || LatencyBucketUpperBounds[26] != 300000 || LatencyBucketUpperBounds[32] != 3600000 {
		t.Fatalf("unexpected boundary endpoints: first=%d idx26=%d last=%d",
			LatencyBucketUpperBounds[0], LatencyBucketUpperBounds[26], LatencyBucketUpperBounds[32])
	}
	wantExtended := []int64{420000, 600000, 900000, 1200000, 1800000, 3600000}
	for i, want := range wantExtended {
		if got := LatencyBucketUpperBounds[27+i]; got != want {
			t.Fatalf("extended bound[%d]=%d, want %d", 27+i, got, want)
		}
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
	// 300001 -> bucket 27 (<=420000)
	h.Add(300001)
	// Exact upper bound 3600000 -> bucket 32
	h.Add(3600000)
	// Overflow 3600001 -> bucket 33
	h.Add(3600001)

	if h.Count != 7 {
		t.Fatalf("expected count=7, got %d", h.Count)
	}
	if h.SumMs != 0+25+26+300000+300001+3600000+3600001 {
		t.Fatalf("unexpected sum=%d", h.SumMs)
	}
	if h.Buckets[0] != 2 || h.Buckets[1] != 1 || h.Buckets[26] != 1 || h.Buckets[27] != 1 || h.Buckets[32] != 1 || h.Buckets[33] != 1 {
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

	// Extended bucket (420000, 600000]: 500000ms is accurately interpolated (no longer capped at 300000ms).
	var longDur LatencyHistogram
	for i := 0; i < 10; i++ {
		longDur.Add(500000)
	}
	if avg := longDur.AvgMs(); avg == nil || *avg != 500000 {
		t.Fatalf("expected avg=500000, got %v", avg)
	}
	if p := longDur.PercentileMs(50); p == nil || *p != 510000 {
		t.Fatalf("expected p50=510000, got %v", p)
	}
	if p := longDur.PercentileMs(95); p == nil || *p != 591000 {
		t.Fatalf("expected p95=591000, got %v", p)
	}

	// Exact 3600000ms boundary stays in bucket 32 (1800000, 3600000], not overflow.
	var atCap LatencyHistogram
	atCap.Add(3600000)
	if p := atCap.PercentileMs(50); p == nil || *p != 2700000 {
		t.Fatalf("expected at-cap p50=2700000, got %v", p)
	}
	if p := atCap.PercentileMs(100); p == nil || *p != 3600000 {
		t.Fatalf("expected at-cap p100=3600000, got %v", p)
	}

	// Overflow bucket (>3600000ms) returns 3600000.
	var over LatencyHistogram
	over.Add(4500000)
	if avg := over.AvgMs(); avg == nil || *avg != 4500000 {
		t.Fatalf("expected exact avg=4500000 even for overflow, got %v", avg)
	}
	if p := over.PercentileMs(50); p == nil || *p != 3600000 {
		t.Fatalf("expected overflow p50=3600000, got %v", p)
	}
	if p := over.PercentileMs(95); p == nil || *p != 3600000 {
		t.Fatalf("expected overflow p95=3600000, got %v", p)
	}
}

func TestLatencyHistogramMergeAndMonotonicity(t *testing.T) {
	var a, b LatencyHistogram
	for _, ms := range []int64{10, 20, 80, 120, 500} {
		a.Add(ms)
	}
	for _, ms := range []int64{1500, 4000, 60000, 900000, 4000000} {
		b.Add(ms)
	}
	a.Merge(b)
	if a.Count != 10 {
		t.Fatalf("expected merged count=10, got %d", a.Count)
	}
	if a.SumMs != 10+20+80+120+500+1500+4000+60000+900000+4000000 {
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
	// p95 should land in the 10th sample (overflow bucket -> 3600000).
	if p95 := a.PercentileMs(95); p95 == nil || *p95 != 3600000 {
		t.Fatalf("expected p95=3600000, got %v", p95)
	}
}

func TestLatencyHistogramJSONRoundTripAndEdgeCases(t *testing.T) {
	var h LatencyHistogram
	h.Add(20)      // <= 25
	h.Add(100)     // <= 100
	h.Add(300000)  // <= 300000
	h.Add(350000)  // <= 420000
	h.Add(3600000) // <= 3600000
	h.Add(4000000) // > 3600000 ("inf")

	raw, err := json.Marshal(h)
	if err != nil {
		t.Fatalf("marshal failed: %v", err)
	}
	// Must be compact sparse v2 representation with self-describing millisecond upper-bound keys.
	s := string(raw)
	if !strings.Contains(s, `"v":2`) || !strings.Contains(s, `"c":6`) || !strings.Contains(s, `"s":8250120`) ||
		!strings.Contains(s, `"25":1`) || !strings.Contains(s, `"100":1`) ||
		!strings.Contains(s, `"300000":1`) || !strings.Contains(s, `"420000":1`) ||
		!strings.Contains(s, `"3600000":1`) || !strings.Contains(s, `"inf":1`) ||
		strings.Contains(s, `"50":`) {
		t.Fatalf("unexpected compact v2 JSON: %s", s)
	}

	var decoded LatencyHistogram
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if decoded != h {
		t.Fatalf("round-trip mismatch: got %+v want %+v", decoded, h)
	}

	// Forward-compatible arbitrary positive millisecond upper-bound keys fold into matching buckets.
	var folded LatencyHistogram
	foldedRaw := `{"v":2,"c":8,"s":9500000,"b":{"30":2,"45":3,"500000":1,"5000000":1,"inf":1}}`
	if err := json.Unmarshal([]byte(foldedRaw), &folded); err != nil {
		t.Fatalf("unmarshal arbitrary bounds failed: %v", err)
	}
	if folded.Count != 8 || folded.SumMs != 9500000 ||
		folded.Buckets[1] != 5 || folded.Buckets[28] != 1 || folded.Buckets[33] != 2 {
		t.Fatalf("unexpected folded histogram: count=%d sum=%d b1=%d b28=%d b33=%d",
			folded.Count, folded.SumMs, folded.Buckets[1], folded.Buckets[28], folded.Buckets[33])
	}

	// Null / empty object / v2 zero-value round-trip.
	zeroRaw, err := json.Marshal(LatencyHistogram{})
	if err != nil {
		t.Fatalf("marshal zero histogram failed: %v", err)
	}
	if !strings.Contains(string(zeroRaw), `"v":2`) {
		t.Fatalf("expected v2 tag in zero histogram JSON: %s", string(zeroRaw))
	}
	for _, input := range []string{`null`, `{}`, `{ }`, `{"v":2,"c":0,"s":0}`, `{"v":2,"c":0,"s":0,"b":{}}`, string(zeroRaw)} {
		var z LatencyHistogram
		z.Add(50) // ensure stale state is cleared on unmarshal
		if err := json.Unmarshal([]byte(input), &z); err != nil {
			t.Fatalf("unmarshal %s failed: %v", input, err)
		}
		if !z.IsZero() || z.SumMs != 0 || z.Buckets[1] != 0 {
			t.Fatalf("expected zero histogram for %s, got %+v", input, z)
		}
	}

	// Old v1 format (missing v), wrong version, negative counts/sums, and invalid keys must fail cleanly.
	for _, bad := range []string{
		`{"c":0,"s":0}`,
		`{"c":0,"s":0,"b":{}}`,
		`{"c":1,"s":10,"b":{"0":1}}`,
		`{"c":1,"s":10,"b":{"25":1}}`,
		`{"v":0,"c":0,"s":0}`,
		`{"v":1,"c":1,"s":10,"b":{"25":1}}`,
		`{"v":3,"c":1,"s":10,"b":{"25":1}}`,
		`{"v":2,"c":-1,"s":0}`,
		`{"v":2,"c":0,"s":-1}`,
		`{"v":2,"c":1,"s":10,"b":{"25":-2}}`,
		`{"v":2,"c":1,"s":10,"b":{"inf":-1}}`,
		`{"v":2,"c":1,"s":10,"b":{"0":1}}`,
		`{"v":2,"c":1,"s":10,"b":{"-1":1}}`,
		`{"v":2,"c":1,"s":10,"b":{"+25":1}}`,
		`{"v":2,"c":1,"s":10,"b":{"abc":1}}`,
		`{"v":2,"c":1,"s":10,"b":{"25.5":1}}`,
		`{"v":2,"c":1,"s":10,"b":{"":1}}`,
	} {
		var target LatencyHistogram
		target.Add(50)
		if err := json.Unmarshal([]byte(bad), &target); err == nil {
			t.Fatalf("expected error for malformed or incompatible histogram JSON %s", bad)
		}
		if !target.IsZero() || target.SumMs != 0 || target.Buckets[1] != 0 {
			t.Fatalf("expected zeroed target after failed unmarshal of %s, got %+v", bad, target)
		}
	}
}
