package observation

import (
	"bytes"
	"compress/gzip"
	"io"
	"testing"
	"time"
)

func TestClassifyAttemptOutcome(t *testing.T) {
	cases := []struct {
		name    string
		attempt Attempt
		want    string
	}{
		{"canceled_overrides_200", Attempt{Status: 200, Canceled: true}, "canceled"},
		{"success_200", Attempt{Status: 200}, "success_2xx"},
		{"success_201", Attempt{Status: 201}, "success_2xx"},
		{"rate_limited_429", Attempt{Status: 429}, "rate_limited_429"},
		{"client_400", Attempt{Status: 400}, "client_4xx"},
		{"client_404", Attempt{Status: 404}, "client_4xx"},
		{"server_500", Attempt{Status: 500}, "server_or_transport"},
		{"server_503", Attempt{Status: 503}, "server_or_transport"},
		{"transport_zero", Attempt{Status: 0, State: "transport_failure"}, "server_or_transport"},
		{"transport_after_200", Attempt{Status: 200, State: "transport_failure", TransportError: "timeout"}, "server_or_transport"},
	}
	var counts OutcomeCounts
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClassifyAttemptOutcome(tc.attempt); got != tc.want {
				t.Fatalf("ClassifyAttemptOutcome(%+v) = %q, want %q", tc.attempt, got, tc.want)
			}
			counts.Add(tc.attempt)
		})
	}
	want := OutcomeCounts{
		Total:             10,
		Success2xx:        2,
		RateLimited429:    1,
		Client4xx:         2,
		ServerOrTransport: 4,
		Canceled:          1,
	}
	if counts != want {
		t.Fatalf("OutcomeCounts = %+v, want %+v", counts, want)
	}
}

func TestPercentileAndLatencySummary(t *testing.T) {
	if got := Percentile(nil, 50); got != nil {
		t.Fatalf("Percentile(nil, 50) = %v, want nil", *got)
	}
	single := []int64{42}
	if got := Percentile(single, 50); got == nil || *got != 42 {
		t.Fatalf("Percentile([42], 50) = %v, want 42", got)
	}
	if got := Percentile(single, 95); got == nil || *got != 42 {
		t.Fatalf("Percentile([42], 95) = %v, want 42", got)
	}

	// Unsorted 1..20: P50 = 10, P95 = 19; verify input is not mutated.
	samples := []int64{20, 1, 19, 2, 18, 3, 17, 4, 16, 5, 15, 6, 14, 7, 13, 8, 12, 9, 11, 10}
	orig := append([]int64(nil), samples...)
	summary := SummarizeLatency(samples, nil, []int64{100, 200})
	for i := range samples {
		if samples[i] != orig[i] {
			t.Fatalf("Percentile mutated input slice at %d", i)
		}
	}
	if summary.TTFBSamples != 20 || summary.TTFBP50Ms == nil || *summary.TTFBP50Ms != 10 || summary.TTFBP95Ms == nil || *summary.TTFBP95Ms != 19 {
		t.Fatalf("unexpected TTFB summary: %+v", summary)
	}
	if summary.TTFTSamples != 0 || summary.TTFTP50Ms != nil || summary.TTFTP95Ms != nil {
		t.Fatalf("unexpected TTFT summary: %+v", summary)
	}
	if summary.DurationSamples != 2 || summary.DurationP50Ms == nil || *summary.DurationP50Ms != 100 || summary.DurationP95Ms == nil || *summary.DurationP95Ms != 200 {
		t.Fatalf("unexpected duration summary: %+v", summary)
	}
}

func TestCaptureFirstEventAt(t *testing.T) {
	t.Run("live_sse_records_first_event", func(t *testing.T) {
		c := NewCapture("openai", "chat_completions", "text/event-stream; charset=utf-8", "", 0)
		if !c.FirstEventAt().IsZero() {
			t.Fatal("expected zero FirstEventAt before any write")
		}
		before := time.Now().UTC()
		_, _ = c.Write([]byte("data: {\"model\":\"m\"}\n\n"))
		first := c.FirstEventAt()
		after := time.Now().UTC()
		if first.IsZero() || first.Before(before) || first.After(after) {
			t.Fatalf("FirstEventAt = %v, want between %v and %v", first, before, after)
		}
		time.Sleep(5 * time.Millisecond)
		_, _ = c.Write([]byte("data: [DONE]\n\n"))
		if !c.FirstEventAt().Equal(first) {
			t.Fatalf("FirstEventAt changed on second event: %v vs %v", c.FirstEventAt(), first)
		}
		_ = c.Finish(true, 0)
	})

	t.Run("gzip_sse_omits_first_event", func(t *testing.T) {
		var compressed bytes.Buffer
		zw := gzip.NewWriter(&compressed)
		_, _ = io.WriteString(zw, "data: {\"model\":\"m\"}\n\ndata: [DONE]\n\n")
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		c := NewCapture("openai", "chat_completions", "text/event-stream", "gzip", 0)
		_, _ = c.Write(compressed.Bytes())
		if !c.FirstEventAt().IsZero() {
			t.Fatalf("expected zero FirstEventAt during gzip write, got %v", c.FirstEventAt())
		}
		_ = c.Finish(true, 0)
		if !c.FirstEventAt().IsZero() {
			t.Fatalf("expected zero FirstEventAt after finishGzip, got %v", c.FirstEventAt())
		}
	})

	t.Run("non_stream_omits_first_event", func(t *testing.T) {
		c := NewCapture("openai", "chat_completions", "application/json", "", 0)
		_, _ = c.Write([]byte(`{"model":"m"}`))
		_ = c.Finish(true, 0)
		if !c.FirstEventAt().IsZero() {
			t.Fatalf("expected zero FirstEventAt for non-stream, got %v", c.FirstEventAt())
		}
	})
}
