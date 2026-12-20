package observation

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"strconv"
)

// LatencyHistogramBuckets is the total number of buckets in a LatencyHistogram
// (27 fixed logarithmic millisecond upper bounds plus 1 overflow bucket for >300000ms).
const LatencyHistogramBuckets = 28

// LatencyHistogramOverflowMs is the lower bound of the overflow bucket (index 27)
// and the sentinel value returned when a percentile falls in the overflow bucket.
const LatencyHistogramOverflowMs int64 = 300000

// LatencyBucketUpperBounds defines the 27 inclusive millisecond upper bounds for
// buckets 0..26. Bucket 27 collects all samples strictly greater than 300000ms.
var LatencyBucketUpperBounds = [LatencyHistogramBuckets - 1]int64{
	25, 50, 75, 100, 150, 200, 300, 400, 500,
	750, 1000, 1500, 2000, 3000, 4000, 5000,
	7500, 10000, 15000, 20000, 30000, 45000, 60000,
	90000, 120000, 180000, 300000,
}

// LatencyHistogram stores a fixed logarithmic latency distribution together
// with exact sample count and sum (in milliseconds) for mergeable rollup stats.
type LatencyHistogram struct {
	Count   int64
	SumMs   int64
	Buckets [LatencyHistogramBuckets]int64
}

// IsZero reports whether the histogram contains no samples.
func (h LatencyHistogram) IsZero() bool {
	return h.Count == 0
}

// Add records a single latency sample in milliseconds. Negative values are clamped to 0.
func (h *LatencyHistogram) Add(ms int64) {
	if ms < 0 {
		ms = 0
	}
	h.Count++
	h.SumMs += ms
	h.Buckets[latencyBucketIndex(ms)]++
}

func latencyBucketIndex(ms int64) int {
	lo, hi := 0, len(LatencyBucketUpperBounds)
	for lo < hi {
		mid := lo + (hi-lo)/2
		if ms <= LatencyBucketUpperBounds[mid] {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	return lo
}

// Merge adds all samples from other into h.
func (h *LatencyHistogram) Merge(other LatencyHistogram) {
	h.Count += other.Count
	h.SumMs += other.SumMs
	for i := range h.Buckets {
		h.Buckets[i] += other.Buckets[i]
	}
}

// AvgMs returns the rounded exact arithmetic mean in milliseconds, or nil when empty.
func (h LatencyHistogram) AvgMs() *int64 {
	if h.Count <= 0 {
		return nil
	}
	avg := int64(math.Round(float64(h.SumMs) / float64(h.Count)))
	return &avg
}

// PercentileMs estimates percentile p (1 <= p <= 100) using linear interpolation
// within the target bucket. Samples landing in the overflow bucket (>300000ms)
// return 300000. Returns nil when empty or p is out of range.
func (h LatencyHistogram) PercentileMs(p int) *int64 {
	if h.Count <= 0 || p <= 0 || p > 100 {
		return nil
	}
	var total int64
	for _, n := range h.Buckets {
		if n > 0 {
			total += n
		}
	}
	if total <= 0 {
		return nil
	}
	target := float64(total) * float64(p) / 100.0
	var cum int64
	for i, n := range h.Buckets {
		if n <= 0 {
			continue
		}
		next := cum + n
		if float64(next) >= target {
			if i == LatencyHistogramBuckets-1 {
				v := LatencyHistogramOverflowMs
				return &v
			}
			var lower float64
			if i > 0 {
				lower = float64(LatencyBucketUpperBounds[i-1])
			}
			upper := float64(LatencyBucketUpperBounds[i])
			fraction := (target - float64(cum)) / float64(n)
			if fraction < 0 {
				fraction = 0
			} else if fraction > 1 {
				fraction = 1
			}
			est := int64(math.Round(lower + (upper-lower)*fraction))
			return &est
		}
		cum = next
	}
	v := LatencyHistogramOverflowMs
	return &v
}

type histogramWire struct {
	C int64            `json:"c"`
	S int64            `json:"s"`
	B map[string]int64 `json:"b"`
}

// MarshalJSON encodes the histogram into compact sparse JSON:
// {"c":count,"s":sum_ms,"b":{"idx":count,...}}.
func (h LatencyHistogram) MarshalJSON() ([]byte, error) {
	sparse := make(map[string]int64)
	for i, n := range h.Buckets {
		if n > 0 {
			sparse[strconv.Itoa(i)] = n
		}
	}
	return json.Marshal(histogramWire{
		C: h.Count,
		S: h.SumMs,
		B: sparse,
	})
}

// UnmarshalJSON decodes compact sparse histogram JSON. Empty, null, or "{}"
// inputs decode cleanly to a zero-value LatencyHistogram.
func (h *LatencyHistogram) UnmarshalJSON(data []byte) error {
	*h = LatencyHistogram{}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	var wire histogramWire
	if err := json.Unmarshal(trimmed, &wire); err != nil {
		return err
	}
	if wire.C < 0 || wire.S < 0 {
		return errors.New("invalid negative histogram count or sum")
	}
	h.Count = wire.C
	h.SumMs = wire.S
	for k, n := range wire.B {
		idx, err := strconv.Atoi(k)
		if err != nil || idx < 0 || idx >= LatencyHistogramBuckets {
			return errors.New("invalid histogram bucket index")
		}
		if n < 0 {
			return errors.New("invalid negative histogram bucket count")
		}
		h.Buckets[idx] = n
	}
	return nil
}
