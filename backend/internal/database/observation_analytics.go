package database

import (
	"cmp"
	"context"
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"time"

	"relay-leaf/backend/internal/database/ent"
	"relay-leaf/backend/internal/database/ent/observationattemptrollup"
	"relay-leaf/backend/internal/database/ent/observationerrorrollup"
	"relay-leaf/backend/internal/database/ent/observationrequestrollup"
	"relay-leaf/backend/internal/observation"
)

const (
	defaultAnalyticsTopN            = 15
	maxAnalyticsTopN                = 50
	maxAnalyticsBreakdownSeriesKeys = 5
	minTZOffsetMin                  = -720
	maxTZOffsetMin                  = 840
	maxDenseSeriesPoints            = 1000
	analyticsScanBatch              = 512
)

type ObservationAnalyticsQuery struct {
	Since            time.Time
	Until            time.Time
	SeriesStep       string
	TZOffsetMin      int
	CallerID         int64
	RequestProfileID int64
	Model            string
	Operation        string
	ReasoningEffort  string
	UpstreamID       int64
	CredentialID     int64
	WireModel        string
	BreakdownBy      string
	TopN             int
}

type AnalyticsDurationStats struct {
	P50Ms   *int64 `json:"p50_ms,omitempty"`
	P95Ms   *int64 `json:"p95_ms,omitempty"`
	AvgMs   *int64 `json:"avg_ms,omitempty"`
	Samples int64  `json:"samples"`
}

type AnalyticsLatencyStats struct {
	TTFBP50Ms       *int64 `json:"ttfb_p50_ms,omitempty"`
	TTFBP95Ms       *int64 `json:"ttfb_p95_ms,omitempty"`
	TTFBAvgMs       *int64 `json:"ttfb_avg_ms,omitempty"`
	TTFBSamples     int64  `json:"ttfb_samples"`
	TTFTP50Ms       *int64 `json:"ttft_p50_ms,omitempty"`
	TTFTP95Ms       *int64 `json:"ttft_p95_ms,omitempty"`
	TTFTAvgMs       *int64 `json:"ttft_avg_ms,omitempty"`
	TTFTSamples     int64  `json:"ttft_samples"`
	DurationP50Ms   *int64 `json:"duration_p50_ms,omitempty"`
	DurationP95Ms   *int64 `json:"duration_p95_ms,omitempty"`
	DurationAvgMs   *int64 `json:"duration_avg_ms,omitempty"`
	DurationSamples int64  `json:"duration_samples"`
}

type AnalyticsOutcomeCounts struct {
	Total             int64 `json:"total"`
	Success2xx        int64 `json:"success_2xx"`
	RateLimited429    int64 `json:"rate_limited_429"`
	Client4xx         int64 `json:"client_4xx"`
	ServerOrTransport int64 `json:"server_or_transport"`
	Canceled          int64 `json:"canceled"`
}

type AnalyticsRequestSummary struct {
	Total           int64                    `json:"total"`
	Ok              int64                    `json:"ok"`
	Failed          int64                    `json:"failed"`
	Canceled        int64                    `json:"canceled"`
	FirstTryOk      int64                    `json:"first_try_ok"`
	RetriedRequests int64                    `json:"retried_requests"`
	RetryRecovered  int64                    `json:"retry_recovered"`
	TotalAttempts   int64                    `json:"total_attempts"`
	Unclassified    int64                    `json:"unclassified"`
	Groups          []observation.UsageGroup `json:"groups"`
	Duration        AnalyticsDurationStats   `json:"duration"`
}

type AnalyticsAttemptSummary struct {
	Total              int64                    `json:"total"`
	Outcomes           AnalyticsOutcomeCounts   `json:"outcomes"`
	Unclassified       int64                    `json:"unclassified"`
	Groups             []observation.UsageGroup `json:"groups"`
	Latency            AnalyticsLatencyStats    `json:"latency"`
	TokensPerSec       *float64                 `json:"tokens_per_sec,omitempty"`
	StreamOutputTokens int64                    `json:"stream_output_tokens"`
	StreamGenMs        int64                    `json:"stream_gen_ms"`
}

type AnalyticsSummary struct {
	Requests AnalyticsRequestSummary `json:"requests"`
	Attempts AnalyticsAttemptSummary `json:"attempts"`
}

type AnalyticsSeriesPoint struct {
	Start    time.Time               `json:"start"`
	End      time.Time               `json:"end"`
	Requests AnalyticsRequestSummary `json:"requests"`
	Attempts AnalyticsAttemptSummary `json:"attempts"`
}

type AnalyticsBreakdown struct {
	Dimension string                   `json:"dimension"`
	Scope     string                   `json:"scope"`
	Items     []AnalyticsBreakdownItem `json:"items"`
}

type AnalyticsBreakdownSeriesBucket struct {
	Key    string                   `json:"key"`
	Count  int64                    `json:"count"`
	Groups []observation.UsageGroup `json:"groups,omitempty"`
}

type AnalyticsBreakdownSeriesPoint struct {
	Start time.Time                        `json:"start"`
	End   time.Time                        `json:"end"`
	Items []AnalyticsBreakdownSeriesBucket `json:"items"`
	Other *AnalyticsBreakdownSeriesBucket  `json:"other,omitempty"`
}

type AnalyticsBreakdownSeries struct {
	Dimension string                          `json:"dimension"`
	Scope     string                          `json:"scope"`
	TopKeys   []string                        `json:"top_keys"`
	HasOther  bool                            `json:"has_other"`
	Points    []AnalyticsBreakdownSeriesPoint `json:"points"`
}

type AnalyticsBreakdownItem struct {
	Key                string                   `json:"key"`
	Count              int64                    `json:"count"`
	Ok                 int64                    `json:"ok,omitempty"`
	Failed             int64                    `json:"failed,omitempty"`
	Canceled           int64                    `json:"canceled,omitempty"`
	FirstTryOk         int64                    `json:"first_try_ok,omitempty"`
	RetriedRequests    int64                    `json:"retried_requests,omitempty"`
	RetryRecovered     int64                    `json:"retry_recovered,omitempty"`
	TotalAttempts      int64                    `json:"total_attempts,omitempty"`
	Duration           *AnalyticsDurationStats  `json:"duration,omitempty"`
	AttemptCount       int64                    `json:"attempt_count,omitempty"`
	Outcomes           *AnalyticsOutcomeCounts  `json:"outcomes,omitempty"`
	Latency            *AnalyticsLatencyStats   `json:"latency,omitempty"`
	TokensPerSec       *float64                 `json:"tokens_per_sec,omitempty"`
	StreamOutputTokens int64                    `json:"stream_output_tokens,omitempty"`
	StreamGenMs        int64                    `json:"stream_gen_ms,omitempty"`
	Groups             []observation.UsageGroup `json:"groups"`
	Unclassified       int64                    `json:"unclassified"`
}

type AnalyticsErrorsByKind struct {
	Gateway   int64 `json:"gateway"`
	Upstream  int64 `json:"upstream"`
	Transport int64 `json:"transport"`
	Policy    int64 `json:"policy"`
}

type AnalyticsErrorItem struct {
	Kind       string `json:"kind"`
	Code       string `json:"code"`
	UpstreamID int64  `json:"upstream_id,string,omitempty"`
	Model      string `json:"model,omitempty"`
	Count      int64  `json:"count"`
}

type AnalyticsErrors struct {
	Total  int64                 `json:"total"`
	ByKind AnalyticsErrorsByKind `json:"by_kind"`
	Items  []AnalyticsErrorItem  `json:"items"`
}

type AnalyticsRetention struct {
	DetailRetainedAfter   time.Time `json:"detail_retained_after"`
	Rollup5mRetainedAfter time.Time `json:"rollup_5m_retained_after"`
	Rollup1hRetainedAfter time.Time `json:"rollup_1h_retained_after"`
}

type ObservationAnalyticsResult struct {
	Resolution      string                   `json:"resolution"`
	SeriesStep      string                   `json:"series_step"`
	TZOffsetMin     int                      `json:"tz_offset_min"`
	LatencyMode     string                   `json:"latency_mode"`
	LatencyCapMs    int64                    `json:"latency_cap_ms"`
	Retention       AnalyticsRetention       `json:"retention"`
	Summary         AnalyticsSummary         `json:"summary"`
	Series          []AnalyticsSeriesPoint   `json:"series"`
	Breakdown       AnalyticsBreakdown       `json:"breakdown"`
	BreakdownSeries AnalyticsBreakdownSeries `json:"breakdown_series"`
	Errors          AnalyticsErrors          `json:"errors"`
}

func validAnalyticsBreakdown(dim string) bool {
	switch dim {
	case "", "caller", "model", "upstream", "credential", "wire_model", "request_profile", "operation", "reasoning_effort":
		return true
	default:
		return false
	}
}

func resolveAnalyticsResolution(seriesStep string, span time.Duration) (resolution, resolvedStep string, ok bool) {
	switch seriesStep {
	case "", "auto":
		if span <= 6*time.Hour {
			return rollupGranularity5m, "5m", true
		}
		if span <= 72*time.Hour {
			return rollupGranularity1h, "1h", true
		}
		return rollupGranularity1h, "day", true
	case "5m":
		return rollupGranularity5m, "5m", true
	case "1h":
		return rollupGranularity1h, "1h", true
	case "day":
		return rollupGranularity1h, "day", true
	default:
		return "", "", false
	}
}

func analyticsSeriesSlot(bucketStart time.Time, seriesStep string, tzOffsetMin int) (start, end time.Time) {
	bucketStart = bucketStart.UTC()
	switch seriesStep {
	case "5m":
		start = bucketStart.Truncate(5 * time.Minute)
		return start, start.Add(5 * time.Minute)
	case "1h":
		start = bucketStart.Truncate(time.Hour)
		return start, start.Add(time.Hour)
	default:
		offset := time.Duration(tzOffsetMin) * time.Minute
		localDay := bucketStart.Add(offset).Truncate(24 * time.Hour)
		start = localDay.Add(-offset).UTC()
		return start, start.Add(24 * time.Hour)
	}
}

func seriesStepDuration(seriesStep string) time.Duration {
	switch seriesStep {
	case "5m":
		return 5 * time.Minute
	case "1h":
		return time.Hour
	default:
		return 24 * time.Hour
	}
}

func computeTokensPerSec(tokens, genMs int64) *float64 {
	if tokens <= 0 || genMs <= 0 {
		return nil
	}
	v := math.Round((float64(tokens)/(float64(genMs)/1000.0))*100) / 100
	return &v
}

func summarizeDurationHist(h observation.LatencyHistogram) AnalyticsDurationStats {
	return AnalyticsDurationStats{
		P50Ms:   h.PercentileMs(50),
		P95Ms:   h.PercentileMs(95),
		AvgMs:   h.AvgMs(),
		Samples: h.Count,
	}
}

func summarizeLatencyHists(ttfb, ttft, dur observation.LatencyHistogram) AnalyticsLatencyStats {
	return AnalyticsLatencyStats{
		TTFBP50Ms:       ttfb.PercentileMs(50),
		TTFBP95Ms:       ttfb.PercentileMs(95),
		TTFBAvgMs:       ttfb.AvgMs(),
		TTFBSamples:     ttfb.Count,
		TTFTP50Ms:       ttft.PercentileMs(50),
		TTFTP95Ms:       ttft.PercentileMs(95),
		TTFTAvgMs:       ttft.AvgMs(),
		TTFTSamples:     ttft.Count,
		DurationP50Ms:   dur.PercentileMs(50),
		DurationP95Ms:   dur.PercentileMs(95),
		DurationAvgMs:   dur.AvgMs(),
		DurationSamples: dur.Count,
	}
}

type analyticsRequestAcc struct {
	total           int64
	ok              int64
	failed          int64
	canceled        int64
	firstTryOk      int64
	retriedRequests int64
	retryRecovered  int64
	totalAttempts   int64
	unclassified    int64
	groups          rollupUsageGroups
	durationHist    observation.LatencyHistogram
}

func newAnalyticsRequestAcc() *analyticsRequestAcc {
	return &analyticsRequestAcc{groups: make(rollupUsageGroups)}
}

func (a *analyticsRequestAcc) addRow(row *ent.ObservationRequestRollup) error {
	a.total += row.RequestCount
	a.ok += row.OkCount
	a.failed += row.FailedCount
	a.canceled += row.CanceledCount
	a.firstTryOk += row.FirstTryOkCount
	a.retriedRequests += row.RetriedRequestCount
	a.retryRecovered += row.RetryRecoveredCount
	a.totalAttempts += row.TotalAttempts
	a.unclassified += row.UnclassifiedCount
	if err := a.groups.mergeRaw(row.Semantics, row.UsageJSON); err != nil {
		return err
	}
	if len(row.DurationHist) > 0 {
		h, err := unmarshalHistogram(row.DurationHist)
		if err != nil {
			return err
		}
		a.durationHist.Merge(h)
	}
	return nil
}

func (a *analyticsRequestAcc) toSummary() AnalyticsRequestSummary {
	if a == nil {
		return AnalyticsRequestSummary{Groups: make([]observation.UsageGroup, 0)}
	}
	return AnalyticsRequestSummary{
		Total:           a.total,
		Ok:              a.ok,
		Failed:          a.failed,
		Canceled:        a.canceled,
		FirstTryOk:      a.firstTryOk,
		RetriedRequests: a.retriedRequests,
		RetryRecovered:  a.retryRecovered,
		TotalAttempts:   a.totalAttempts,
		Unclassified:    a.unclassified,
		Groups:          a.groups.summarize(),
		Duration:        summarizeDurationHist(a.durationHist),
	}
}

type analyticsAttemptAcc struct {
	total              int64
	outcomes           AnalyticsOutcomeCounts
	unclassified       int64
	streamOutputTokens int64
	streamGenMs        int64
	groups             rollupUsageGroups
	ttfbHist           observation.LatencyHistogram
	ttftHist           observation.LatencyHistogram
	durationHist       observation.LatencyHistogram
}

func newAnalyticsAttemptAcc() *analyticsAttemptAcc {
	return &analyticsAttemptAcc{groups: make(rollupUsageGroups)}
}

func (a *analyticsAttemptAcc) addRow(row *ent.ObservationAttemptRollup) error {
	a.total += row.AttemptCount
	a.outcomes.Total += row.AttemptCount
	a.outcomes.Success2xx += row.Success2xx
	a.outcomes.RateLimited429 += row.RateLimited429
	a.outcomes.Client4xx += row.Client4xx
	a.outcomes.ServerOrTransport += row.ServerOrTransport
	a.outcomes.Canceled += row.Canceled
	a.unclassified += row.UnclassifiedCount
	a.streamOutputTokens += row.StreamOutputTokens
	a.streamGenMs += row.StreamGenMs
	if err := a.groups.mergeRaw(row.Semantics, row.UsageJSON); err != nil {
		return err
	}
	if len(row.TtfbHist) > 0 {
		h, err := unmarshalHistogram(row.TtfbHist)
		if err != nil {
			return err
		}
		a.ttfbHist.Merge(h)
	}
	if len(row.TtftHist) > 0 {
		h, err := unmarshalHistogram(row.TtftHist)
		if err != nil {
			return err
		}
		a.ttftHist.Merge(h)
	}
	if len(row.DurationHist) > 0 {
		h, err := unmarshalHistogram(row.DurationHist)
		if err != nil {
			return err
		}
		a.durationHist.Merge(h)
	}
	return nil
}

func (a *analyticsAttemptAcc) toSummary() AnalyticsAttemptSummary {
	if a == nil {
		return AnalyticsAttemptSummary{Groups: make([]observation.UsageGroup, 0)}
	}
	return AnalyticsAttemptSummary{
		Total:              a.total,
		Outcomes:           a.outcomes,
		Unclassified:       a.unclassified,
		Groups:             a.groups.summarize(),
		Latency:            summarizeLatencyHists(a.ttfbHist, a.ttftHist, a.durationHist),
		TokensPerSec:       computeTokensPerSec(a.streamOutputTokens, a.streamGenMs),
		StreamOutputTokens: a.streamOutputTokens,
		StreamGenMs:        a.streamGenMs,
	}
}

type breakdownSeriesCellAcc struct {
	count  int64
	groups rollupUsageGroups
}

func newBreakdownSeriesCellAcc() *breakdownSeriesCellAcc {
	return &breakdownSeriesCellAcc{groups: make(rollupUsageGroups)}
}

func (a *breakdownSeriesCellAcc) merge(other *breakdownSeriesCellAcc) {
	if other == nil {
		return
	}
	a.count += other.count
	for semantics, src := range other.groups {
		if src == nil || src.members == 0 {
			continue
		}
		dst := a.groups[semantics]
		if dst == nil {
			dst = newRollupUsageAcc()
			a.groups[semantics] = dst
		}
		dst.merge(src)
	}
}

func (a *breakdownSeriesCellAcc) toBucket(key string) AnalyticsBreakdownSeriesBucket {
	groups := a.groups.summarize()
	if len(groups) == 0 {
		groups = nil
	}
	return AnalyticsBreakdownSeriesBucket{
		Key:    key,
		Count:  a.count,
		Groups: groups,
	}
}

func formatOptionalID(id int64) string {
	if id <= 0 {
		return ""
	}
	return strconv.FormatInt(id, 10)
}

func requestRollupBreakdownKey(dim string, row *ent.ObservationRequestRollup) string {
	switch dim {
	case "caller":
		return formatOptionalID(row.CallerID)
	case "model":
		return row.Model
	case "request_profile":
		return formatOptionalID(row.RequestProfileID)
	case "operation":
		return row.Operation
	case "reasoning_effort":
		return row.ReasoningEffort
	default:
		return ""
	}
}

func attemptRollupBreakdownKey(dim string, row *ent.ObservationAttemptRollup) string {
	switch dim {
	case "upstream":
		return formatOptionalID(row.UpstreamID)
	case "credential":
		return formatOptionalID(row.CredentialID)
	case "wire_model":
		return row.WireModel
	case "caller":
		return formatOptionalID(row.CallerID)
	case "reasoning_effort":
		return row.ReasoningEffort
	default:
		return ""
	}
}

func (s *Store) QueryObservationAnalytics(ctx context.Context, input ObservationAnalyticsQuery) (ObservationAnalyticsResult, error) {
	return s.queryObservationAnalyticsAt(ctx, input, time.Now().UTC())
}

func (s *Store) queryObservationAnalyticsAt(ctx context.Context, input ObservationAnalyticsQuery, now time.Time) (ObservationAnalyticsResult, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	if input.TZOffsetMin < minTZOffsetMin || input.TZOffsetMin > maxTZOffsetMin {
		return ObservationAnalyticsResult{}, ErrInvalidObservationRange
	}
	if !validAnalyticsBreakdown(input.BreakdownBy) {
		return ObservationAnalyticsResult{}, ErrInvalidObservationRange
	}
	topN := input.TopN
	if topN == 0 {
		topN = defaultAnalyticsTopN
	}
	if topN < 1 || topN > maxAnalyticsTopN {
		return ObservationAnalyticsResult{}, ErrInvalidObservationRange
	}

	since, until := input.Since, input.Until
	if since.IsZero() && until.IsZero() {
		until = now
		since = until.Add(-24 * time.Hour)
	} else if until.IsZero() {
		until = now
	} else if since.IsZero() {
		since = until.UTC().Add(-24 * time.Hour)
	}
	since = since.UTC()
	until = until.UTC()
	if since.After(until) {
		return ObservationAnalyticsResult{}, ErrInvalidObservationRange
	}

	resolution, seriesStep, ok := resolveAnalyticsResolution(input.SeriesStep, until.Sub(since))
	if !ok {
		return ObservationAnalyticsResult{}, ErrInvalidObservationRange
	}

	breakdownDim := input.BreakdownBy
	if breakdownDim == "" {
		breakdownDim = "model"
	}
	hasReqOnlyFilter := input.RequestProfileID > 0 || input.Model != "" || input.Operation != ""
	hasAttOnlyFilter := input.UpstreamID > 0 || input.CredentialID > 0 || input.WireModel != ""
	isDualScopeDim := breakdownDim == "caller" || breakdownDim == "reasoning_effort"

	breakdownScope := "request"
	switch breakdownDim {
	case "upstream", "credential", "wire_model":
		breakdownScope = "attempt"
	case "caller", "reasoning_effort":
		if hasAttOnlyFilter && !hasReqOnlyFilter {
			breakdownScope = "attempt"
		}
	}
	collectReqBreakdown := breakdownScope == "request"
	collectAttBreakdown := breakdownScope == "attempt" || isDualScopeDim

	bucketFrom := alignRollupBucket(since, resolution)
	bucketTo := alignRollupBucket(until, resolution)

	reqSummary := newAnalyticsRequestAcc()
	attSummary := newAnalyticsAttemptAcc()
	type seriesBucketAcc struct {
		end       time.Time
		req       *analyticsRequestAcc
		att       *analyticsAttemptAcc
		breakdown map[string]*breakdownSeriesCellAcc
	}
	seriesMap := make(map[time.Time]*seriesBucketAcc)
	getSeriesBucket := func(bucketStart time.Time) *seriesBucketAcc {
		start, end := analyticsSeriesSlot(bucketStart, seriesStep, input.TZOffsetMin)
		slot := seriesMap[start]
		if slot == nil {
			slot = &seriesBucketAcc{
				end: end,
				req: newAnalyticsRequestAcc(),
				att: newAnalyticsAttemptAcc(),
			}
			seriesMap[start] = slot
		}
		return slot
	}
	addBreakdownCell := func(slot *seriesBucketAcc, key string, count int64, semantics string, usageJSON json.RawMessage) error {
		if slot.breakdown == nil {
			slot.breakdown = make(map[string]*breakdownSeriesCellAcc)
		}
		cell := slot.breakdown[key]
		if cell == nil {
			cell = newBreakdownSeriesCellAcc()
			slot.breakdown[key] = cell
		}
		cell.count += count
		return cell.groups.mergeRaw(semantics, usageJSON)
	}

	reqBreakdown := make(map[string]*analyticsRequestAcc)
	attBreakdown := make(map[string]*analyticsAttemptAcc)

	type errAggKey struct {
		kind       string
		code       string
		upstreamID int64
		model      string
	}
	errMap := make(map[errAggKey]int64)
	var errTotal int64
	var errByKind AnalyticsErrorsByKind

	var retentionView AnalyticsRetention

	err := s.readConfig(ctx, func(tx transaction) error {
		retention, err := readObservationRetention(ctx, tx)
		if err != nil {
			return err
		}
		cutoff5m := retention.rollupCutoff(rollupGranularity5m, now)
		cutoff1h := retention.rollupCutoff(rollupGranularity1h, now)
		retentionView = AnalyticsRetention{
			DetailRetainedAfter:   retention.mainCutoff(now),
			Rollup5mRetainedAfter: cutoff5m,
			Rollup1hRetainedAfter: cutoff1h,
		}
		cutoff := cutoff1h
		if resolution == rollupGranularity5m {
			cutoff = cutoff5m
		}

		// 1. Scan request rollups.
		var reqAfter int64
		for {
			q := tx.ObservationRequestRollup.Query().
				Where(
					observationrequestrollup.IDGT(reqAfter),
					observationrequestrollup.GranularityEQ(resolution),
					observationrequestrollup.BucketStartGTE(bucketFrom),
					observationrequestrollup.BucketStartLTE(bucketTo),
					observationrequestrollup.BucketStartGT(cutoff),
				)
			if input.CallerID > 0 {
				q.Where(observationrequestrollup.CallerIDEQ(input.CallerID))
			}
			if input.RequestProfileID > 0 {
				q.Where(observationrequestrollup.RequestProfileIDEQ(input.RequestProfileID))
			}
			if input.Model != "" {
				q.Where(observationrequestrollup.ModelEQ(input.Model))
			}
			if input.Operation != "" {
				q.Where(observationrequestrollup.OperationEQ(input.Operation))
			}
			if input.ReasoningEffort != "" {
				q.Where(observationrequestrollup.ReasoningEffortEQ(input.ReasoningEffort))
			}
			rows, err := q.Order(observationrequestrollup.ByID()).Limit(analyticsScanBatch).All(ctx)
			if err != nil {
				return dbError("query observation request rollups", err)
			}
			for _, row := range rows {
				if err := reqSummary.addRow(row); err != nil {
					return err
				}
				slot := getSeriesBucket(row.BucketStart)
				if err := slot.req.addRow(row); err != nil {
					return err
				}
				if collectReqBreakdown {
					key := requestRollupBreakdownKey(breakdownDim, row)
					acc := reqBreakdown[key]
					if acc == nil {
						acc = newAnalyticsRequestAcc()
						reqBreakdown[key] = acc
					}
					if err := acc.addRow(row); err != nil {
						return err
					}
					if breakdownScope == "request" {
						if err := addBreakdownCell(slot, key, row.RequestCount, row.Semantics, row.UsageJSON); err != nil {
							return err
						}
					}
				}
			}
			if len(rows) < analyticsScanBatch {
				break
			}
			reqAfter = rows[len(rows)-1].ID
		}

		// 2. Scan attempt rollups.
		var attAfter int64
		for {
			q := tx.ObservationAttemptRollup.Query().
				Where(
					observationattemptrollup.IDGT(attAfter),
					observationattemptrollup.GranularityEQ(resolution),
					observationattemptrollup.BucketStartGTE(bucketFrom),
					observationattemptrollup.BucketStartLTE(bucketTo),
					observationattemptrollup.BucketStartGT(cutoff),
				)
			if input.UpstreamID > 0 {
				q.Where(observationattemptrollup.UpstreamIDEQ(input.UpstreamID))
			}
			if input.CredentialID > 0 {
				q.Where(observationattemptrollup.CredentialIDEQ(input.CredentialID))
			}
			if input.WireModel != "" {
				q.Where(observationattemptrollup.WireModelEQ(input.WireModel))
			}
			if input.CallerID > 0 {
				q.Where(observationattemptrollup.CallerIDEQ(input.CallerID))
			}
			if input.ReasoningEffort != "" {
				q.Where(observationattemptrollup.ReasoningEffortEQ(input.ReasoningEffort))
			}
			rows, err := q.Order(observationattemptrollup.ByID()).Limit(analyticsScanBatch).All(ctx)
			if err != nil {
				return dbError("query observation attempt rollups", err)
			}
			for _, row := range rows {
				if err := attSummary.addRow(row); err != nil {
					return err
				}
				slot := getSeriesBucket(row.BucketStart)
				if err := slot.att.addRow(row); err != nil {
					return err
				}
				if collectAttBreakdown {
					key := attemptRollupBreakdownKey(breakdownDim, row)
					acc := attBreakdown[key]
					if acc == nil {
						acc = newAnalyticsAttemptAcc()
						attBreakdown[key] = acc
					}
					if err := acc.addRow(row); err != nil {
						return err
					}
					if breakdownScope == "attempt" {
						if err := addBreakdownCell(slot, key, row.AttemptCount, row.Semantics, row.UsageJSON); err != nil {
							return err
						}
					}
				}
			}
			if len(rows) < analyticsScanBatch {
				break
			}
			attAfter = rows[len(rows)-1].ID
		}

		// 3. Scan error rollups.
		var errAfter int64
		errModelFilter := firstNonEmpty(input.Model, input.WireModel)
		for {
			q := tx.ObservationErrorRollup.Query().
				Where(
					observationerrorrollup.IDGT(errAfter),
					observationerrorrollup.GranularityEQ(resolution),
					observationerrorrollup.BucketStartGTE(bucketFrom),
					observationerrorrollup.BucketStartLTE(bucketTo),
					observationerrorrollup.BucketStartGT(cutoff),
				)
			if input.UpstreamID > 0 {
				q.Where(observationerrorrollup.UpstreamIDEQ(input.UpstreamID))
			}
			if errModelFilter != "" {
				q.Where(observationerrorrollup.ModelEQ(errModelFilter))
			}
			rows, err := q.Order(observationerrorrollup.ByID()).Limit(analyticsScanBatch).All(ctx)
			if err != nil {
				return dbError("query observation error rollups", err)
			}
			for _, row := range rows {
				errTotal += row.Count
				switch row.Kind {
				case "gateway":
					errByKind.Gateway += row.Count
				case "upstream":
					errByKind.Upstream += row.Count
				case "transport":
					errByKind.Transport += row.Count
				case "policy":
					errByKind.Policy += row.Count
				}
				k := errAggKey{
					kind:       row.Kind,
					code:       row.Code,
					upstreamID: row.UpstreamID,
					model:      row.Model,
				}
				errMap[k] += row.Count
			}
			if len(rows) < analyticsScanBatch {
				break
			}
			errAfter = rows[len(rows)-1].ID
		}

		return nil
	})
	if err != nil {
		return ObservationAnalyticsResult{}, err
	}

	// Build time series (old -> new).
	firstSlotStart, _ := analyticsSeriesSlot(bucketFrom, seriesStep, input.TZOffsetMin)
	lastSlotStart, _ := analyticsSeriesSlot(bucketTo, seriesStep, input.TZOffsetMin)
	slotDur := seriesStepDuration(seriesStep)
	slotCount := int(lastSlotStart.Sub(firstSlotStart)/slotDur) + 1

	var series []AnalyticsSeriesPoint
	if slotCount > 0 && slotCount <= maxDenseSeriesPoints {
		series = make([]AnalyticsSeriesPoint, 0, slotCount)
		for cur := firstSlotStart; !cur.After(lastSlotStart); cur = cur.Add(slotDur) {
			if acc := seriesMap[cur]; acc != nil {
				series = append(series, AnalyticsSeriesPoint{
					Start:    cur,
					End:      acc.end,
					Requests: acc.req.toSummary(),
					Attempts: acc.att.toSummary(),
				})
			} else {
				series = append(series, AnalyticsSeriesPoint{
					Start:    cur,
					End:      cur.Add(slotDur),
					Requests: AnalyticsRequestSummary{Groups: make([]observation.UsageGroup, 0)},
					Attempts: AnalyticsAttemptSummary{Groups: make([]observation.UsageGroup, 0)},
				})
			}
		}
	} else {
		starts := make([]time.Time, 0, len(seriesMap))
		for t := range seriesMap {
			starts = append(starts, t)
		}
		slices.SortFunc(starts, time.Time.Compare)
		series = make([]AnalyticsSeriesPoint, 0, len(starts))
		for _, cur := range starts {
			acc := seriesMap[cur]
			series = append(series, AnalyticsSeriesPoint{
				Start:    cur,
				End:      acc.end,
				Requests: acc.req.toSummary(),
				Attempts: acc.att.toSummary(),
			})
		}
	}

	// Build breakdown ranking.
	breakdownItems := make([]AnalyticsBreakdownItem, 0)
	if isDualScopeDim && breakdownScope == "request" {
		keys := make(map[string]struct{}, len(reqBreakdown)+len(attBreakdown))
		for k := range reqBreakdown {
			keys[k] = struct{}{}
		}
		for k := range attBreakdown {
			keys[k] = struct{}{}
		}
		for k := range keys {
			rs := reqBreakdown[k].toSummary()
			as := attBreakdown[k].toSummary()
			dur := rs.Duration
			outcomes := as.Outcomes
			lat := as.Latency
			count := rs.Total
			if count == 0 {
				count = as.Total
			}
			groups := rs.Groups
			if len(groups) == 0 {
				groups = as.Groups
			}
			breakdownItems = append(breakdownItems, AnalyticsBreakdownItem{
				Key:                k,
				Count:              count,
				Ok:                 rs.Ok,
				Failed:             rs.Failed,
				Canceled:           rs.Canceled,
				FirstTryOk:         rs.FirstTryOk,
				RetriedRequests:    rs.RetriedRequests,
				RetryRecovered:     rs.RetryRecovered,
				TotalAttempts:      rs.TotalAttempts,
				Duration:           &dur,
				AttemptCount:       as.Total,
				Outcomes:           &outcomes,
				Latency:            &lat,
				TokensPerSec:       as.TokensPerSec,
				StreamOutputTokens: as.StreamOutputTokens,
				StreamGenMs:        as.StreamGenMs,
				Groups:             groups,
				Unclassified:       rs.Unclassified,
			})
		}
	} else if breakdownScope == "request" {
		for k, acc := range reqBreakdown {
			rs := acc.toSummary()
			dur := rs.Duration
			breakdownItems = append(breakdownItems, AnalyticsBreakdownItem{
				Key:             k,
				Count:           rs.Total,
				Ok:              rs.Ok,
				Failed:          rs.Failed,
				Canceled:        rs.Canceled,
				FirstTryOk:      rs.FirstTryOk,
				RetriedRequests: rs.RetriedRequests,
				RetryRecovered:  rs.RetryRecovered,
				TotalAttempts:   rs.TotalAttempts,
				Duration:        &dur,
				Groups:          rs.Groups,
				Unclassified:    rs.Unclassified,
			})
		}
	} else {
		for k, acc := range attBreakdown {
			as := acc.toSummary()
			outcomes := as.Outcomes
			lat := as.Latency
			breakdownItems = append(breakdownItems, AnalyticsBreakdownItem{
				Key:                k,
				Count:              as.Total,
				AttemptCount:       as.Total,
				Outcomes:           &outcomes,
				Latency:            &lat,
				TokensPerSec:       as.TokensPerSec,
				StreamOutputTokens: as.StreamOutputTokens,
				StreamGenMs:        as.StreamGenMs,
				Groups:             as.Groups,
				Unclassified:       as.Unclassified,
			})
		}
	}
	slices.SortFunc(breakdownItems, func(a, b AnalyticsBreakdownItem) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Key, b.Key))
	})
	if len(breakdownItems) > topN {
		breakdownItems = breakdownItems[:topN]
	}

	// Build breakdown time series (Top 5 + other, 1:1 aligned with series).
	topKeyLimit := min(maxAnalyticsBreakdownSeriesKeys, len(breakdownItems))
	topKeys := make([]string, 0, topKeyLimit)
	topKeySet := make(map[string]struct{}, topKeyLimit)
	for i := range topKeyLimit {
		k := breakdownItems[i].Key
		topKeys = append(topKeys, k)
		topKeySet[k] = struct{}{}
	}
	breakdownSeriesPoints := make([]AnalyticsBreakdownSeriesPoint, 0, len(series))
	hasOther := false
	for _, sp := range series {
		pt := AnalyticsBreakdownSeriesPoint{
			Start: sp.Start,
			End:   sp.End,
			Items: make([]AnalyticsBreakdownSeriesBucket, 0, len(topKeys)),
		}
		if slot := seriesMap[sp.Start]; slot != nil && len(slot.breakdown) > 0 {
			for _, k := range topKeys {
				if cell := slot.breakdown[k]; cell != nil && cell.count > 0 {
					pt.Items = append(pt.Items, cell.toBucket(k))
				}
			}
			var otherAcc *breakdownSeriesCellAcc
			for k, cell := range slot.breakdown {
				if _, isTop := topKeySet[k]; isTop || cell == nil || cell.count <= 0 {
					continue
				}
				if otherAcc == nil {
					otherAcc = newBreakdownSeriesCellAcc()
				}
				otherAcc.merge(cell)
			}
			if otherAcc != nil && otherAcc.count > 0 {
				hasOther = true
				otherBucket := otherAcc.toBucket("__other__")
				pt.Other = &otherBucket
			}
		}
		breakdownSeriesPoints = append(breakdownSeriesPoints, pt)
	}

	// Build error items Top N.
	errorItems := make([]AnalyticsErrorItem, 0, len(errMap))
	for k, count := range errMap {
		errorItems = append(errorItems, AnalyticsErrorItem{
			Kind:       k.kind,
			Code:       k.code,
			UpstreamID: k.upstreamID,
			Model:      k.model,
			Count:      count,
		})
	}
	slices.SortFunc(errorItems, func(a, b AnalyticsErrorItem) int {
		return cmp.Or(
			cmp.Compare(b.Count, a.Count),
			cmp.Compare(a.Kind, b.Kind),
			cmp.Compare(a.Code, b.Code),
			cmp.Compare(a.UpstreamID, b.UpstreamID),
			cmp.Compare(a.Model, b.Model),
		)
	})
	if len(errorItems) > topN {
		errorItems = errorItems[:topN]
	}

	return ObservationAnalyticsResult{
		Resolution:   resolution,
		SeriesStep:   seriesStep,
		TZOffsetMin:  input.TZOffsetMin,
		LatencyMode:  "histogram_estimated",
		LatencyCapMs: observation.LatencyHistogramOverflowMs,
		Retention:    retentionView,
		Summary: AnalyticsSummary{
			Requests: reqSummary.toSummary(),
			Attempts: attSummary.toSummary(),
		},
		Series: series,
		Breakdown: AnalyticsBreakdown{
			Dimension: breakdownDim,
			Scope:     breakdownScope,
			Items:     breakdownItems,
		},
		BreakdownSeries: AnalyticsBreakdownSeries{
			Dimension: breakdownDim,
			Scope:     breakdownScope,
			TopKeys:   topKeys,
			HasOther:  hasOther,
			Points:    breakdownSeriesPoints,
		},
		Errors: AnalyticsErrors{
			Total:  errTotal,
			ByKind: errByKind,
			Items:  errorItems,
		},
	}, nil
}
