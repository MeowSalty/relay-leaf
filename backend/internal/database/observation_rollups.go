package database

import (
	"bytes"
	"context"
	"encoding/json"
	"math/big"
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
	rollupGranularity5m = "5m"
	rollupGranularity1h = "1h"

	minRollup5mTTL = time.Hour
	maxRollup5mTTL = 30 * 24 * time.Hour
	minRollup1hTTL = 24 * time.Hour
	maxRollup1hTTL = 365 * 24 * time.Hour
)

var rollupGranularities = [2]string{rollupGranularity5m, rollupGranularity1h}

func alignRollupBucket(ts time.Time, granularity string) time.Time {
	ts = ts.UTC()
	if granularity == rollupGranularity5m {
		return ts.Truncate(5 * time.Minute)
	}
	return ts.Truncate(time.Hour)
}

func rollupBucketStep(granularity string) time.Duration {
	if granularity == rollupGranularity5m {
		return 5 * time.Minute
	}
	return time.Hour
}

func (r observationRetention) rollupCutoff(granularity string, now time.Time) time.Time {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	var ttl time.Duration
	var until time.Time
	if granularity == rollupGranularity5m {
		ttl = r.policy.Rollup5m
		if ttl <= 0 {
			ttl = observationRollup5mTTL
		}
		until = r.rollup5mUntil
	} else {
		ttl = r.policy.Rollup1h
		if ttl <= 0 {
			ttl = observationRollup1hTTL
		}
		until = r.rollup1hUntil
	}
	earliest := alignRollupBucket(now.Add(-ttl), granularity)
	if !until.IsZero() && until.After(time.Unix(0, 0).UTC()) {
		aligned := alignRollupBucket(until, granularity)
		if aligned.After(earliest) {
			return aligned
		}
	}
	return earliest
}

type rollupCounterWire struct {
	Sum         string `json:"sum,omitempty"`
	Known       int64  `json:"known"`
	Incomplete  bool   `json:"incomplete,omitempty"`
	Unfinalized bool   `json:"unfinalized,omitempty"`
}

type rollupUsageWire struct {
	Members  int64                        `json:"members"`
	Counters map[string]rollupCounterWire `json:"counters,omitempty"`
}

type rollupCounterAcc struct {
	sum         big.Int
	known       int64
	incomplete  bool
	unfinalized bool
}

type rollupUsageAcc struct {
	members  int64
	counters map[string]*rollupCounterAcc
}

func newRollupUsageAcc() *rollupUsageAcc {
	return &rollupUsageAcc{counters: make(map[string]*rollupCounterAcc)}
}

func (u *rollupUsageAcc) addGroup(group observation.UsageGroup) {
	u.members++
	for name, subtotal := range group.Counters {
		c := u.counters[name]
		if c == nil {
			c = &rollupCounterAcc{}
			u.counters[name] = c
		}
		if v, ok := new(big.Int).SetString(subtotal.Value, 10); ok {
			c.known++
			c.sum.Add(&c.sum, v)
		}
		if subtotal.Completeness == "unfinalized" {
			c.unfinalized = true
		} else if subtotal.Completeness != "complete" {
			c.incomplete = true
		}
	}
}

func (u *rollupUsageAcc) merge(other *rollupUsageAcc) {
	if other == nil || other.members == 0 {
		return
	}
	u.members += other.members
	for name, sc := range other.counters {
		dc := u.counters[name]
		if dc == nil {
			dc = &rollupCounterAcc{}
			u.counters[name] = dc
		}
		dc.sum.Add(&dc.sum, &sc.sum)
		dc.known += sc.known
		dc.incomplete = dc.incomplete || sc.incomplete
		dc.unfinalized = dc.unfinalized || sc.unfinalized
	}
}

func (u *rollupUsageAcc) marshalJSON() (json.RawMessage, error) {
	if u == nil || u.members == 0 {
		return nil, nil
	}
	wire := rollupUsageWire{
		Members:  u.members,
		Counters: make(map[string]rollupCounterWire, len(u.counters)),
	}
	for name, c := range u.counters {
		cw := rollupCounterWire{
			Known:       c.known,
			Incomplete:  c.incomplete,
			Unfinalized: c.unfinalized,
		}
		if c.known > 0 {
			cw.Sum = c.sum.String()
		}
		wire.Counters[name] = cw
	}
	raw, err := json.Marshal(wire)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(raw), nil
}

func unmarshalRollupUsage(raw json.RawMessage) (*rollupUsageAcc, error) {
	acc := newRollupUsageAcc()
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return acc, nil
	}
	var wire rollupUsageWire
	if err := json.Unmarshal(trimmed, &wire); err != nil {
		return nil, ErrUnverifiedDatabase
	}
	acc.members = wire.Members
	for name, cw := range wire.Counters {
		c := &rollupCounterAcc{
			known:       cw.Known,
			incomplete:  cw.Incomplete,
			unfinalized: cw.Unfinalized,
		}
		if cw.Sum != "" {
			if _, ok := c.sum.SetString(cw.Sum, 10); !ok {
				return nil, ErrUnverifiedDatabase
			}
		}
		acc.counters[name] = c
	}
	return acc, nil
}

func (u *rollupUsageAcc) toUsageGroup(semantics string) observation.UsageGroup {
	fields := make(map[string]observation.Subtotal, len(u.counters))
	for name, c := range u.counters {
		sub := observation.Subtotal{Completeness: "unknown"}
		if c.known > 0 {
			sub.Value = c.sum.String()
			switch {
			case c.known != u.members || c.incomplete:
				sub.Completeness = "partial"
			case c.unfinalized:
				sub.Completeness = "unfinalized"
			default:
				sub.Completeness = "complete"
			}
		}
		fields[name] = sub
	}
	return observation.UsageGroup{
		Semantics: semantics,
		Counters:  fields,
	}
}

type rollupUsageGroups map[string]*rollupUsageAcc

func (g rollupUsageGroups) mergeRaw(semantics string, raw json.RawMessage) error {
	if semantics == "" {
		return nil
	}
	parsed, err := unmarshalRollupUsage(raw)
	if err != nil {
		return err
	}
	if parsed.members == 0 {
		return nil
	}
	acc := g[semantics]
	if acc == nil {
		acc = newRollupUsageAcc()
		g[semantics] = acc
	}
	acc.merge(parsed)
	return nil
}

func (g rollupUsageGroups) summarize() []observation.UsageGroup {
	if len(g) == 0 {
		return make([]observation.UsageGroup, 0)
	}
	keys := make([]string, 0, len(g))
	for k := range g {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	out := make([]observation.UsageGroup, 0, len(keys))
	for _, k := range keys {
		out = append(out, g[k].toUsageGroup(k))
	}
	return out
}

type requestRollupKey struct {
	granularity      string
	bucketStart      time.Time
	callerID         int64
	requestProfileID int64
	model            string
	operation        string
	reasoningEffort  string
	semantics        string
}

type requestRollupDelta struct {
	requestCount        int64
	okCount             int64
	failedCount         int64
	canceledCount       int64
	firstTryOkCount     int64
	retriedRequestCount int64
	retryRecoveredCount int64
	totalAttempts       int64
	unclassifiedCount   int64
	usage               *rollupUsageAcc
	durationHist        observation.LatencyHistogram
}

type attemptRollupKey struct {
	granularity     string
	bucketStart     time.Time
	upstreamID      int64
	credentialID    int64
	wireModel       string
	callerID        int64
	reasoningEffort string
	semantics       string
}

type attemptRollupDelta struct {
	attemptCount       int64
	success2xx         int64
	rateLimited429     int64
	client4xx          int64
	serverOrTransport  int64
	canceled           int64
	unclassifiedCount  int64
	streamOutputTokens int64
	streamGenMs        int64
	usage              *rollupUsageAcc
	ttfbHist           observation.LatencyHistogram
	ttftHist           observation.LatencyHistogram
	durationHist       observation.LatencyHistogram
}

type errorRollupKey struct {
	granularity string
	bucketStart time.Time
	kind        string
	code        string
	upstreamID  int64
	model       string
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func extractStreamOutputTokens(att observation.Attempt) (int64, bool) {
	usage := att.Usage
	if usage == nil {
		usage = att.Report.Usage
	}
	if usage == nil || len(usage.Counters) == 0 {
		return 0, false
	}
	for _, key := range []string{"output", "output_tokens", "completion_tokens", "candidates_token_count"} {
		if counter, ok := usage.Counters[key]; ok && !counter.Incomplete && usage.Unknown[key] == "" && counter.Value != "" {
			if v, err := strconv.ParseInt(counter.Value, 10, 64); err == nil && v > 0 {
				return v, true
			}
		}
	}
	return 0, false
}

func requestDurationMs(prep preparedObservation, deliveryAttempt *preparedAttempt) (int64, bool) {
	started := prep.request.StartedAt
	if started.IsZero() {
		started = prep.startedAt
	}
	if !started.IsZero() && !prep.request.FinishedAt.IsZero() {
		dur := prep.request.FinishedAt.Sub(started).Milliseconds()
		if dur >= 0 {
			return dur, true
		}
	}
	if deliveryAttempt != nil && deliveryAttempt.durationMs != nil && *deliveryAttempt.durationMs >= 0 {
		return *deliveryAttempt.durationMs, true
	}
	return 0, false
}

func unmarshalHistogram(raw json.RawMessage) (observation.LatencyHistogram, error) {
	var h observation.LatencyHistogram
	if len(bytes.TrimSpace(raw)) == 0 {
		return h, nil
	}
	if err := json.Unmarshal(raw, &h); err != nil {
		return observation.LatencyHistogram{}, ErrUnverifiedDatabase
	}
	return h, nil
}

func marshalHistogram(h observation.LatencyHistogram) (json.RawMessage, error) {
	if h.IsZero() {
		return nil, nil
	}
	raw, err := json.Marshal(h)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(raw), nil
}

func accumulateObservationRollups(ctx context.Context, tx transaction, retention observationRetention, now time.Time, prepared []preparedObservation) error {
	if len(prepared) == 0 {
		return nil
	}
	cutoffByGran := map[string]time.Time{
		rollupGranularity5m: retention.rollupCutoff(rollupGranularity5m, now),
		rollupGranularity1h: retention.rollupCutoff(rollupGranularity1h, now),
	}

	reqAgg := make(map[requestRollupKey]*requestRollupDelta)
	attAgg := make(map[attemptRollupKey]*attemptRollupDelta)
	errAgg := make(map[errorRollupKey]int64)

	addErr := func(ts time.Time, kind, code string, upstreamID int64, model string) {
		if code == "" {
			return
		}
		if upstreamID < 0 {
			upstreamID = 0
		}
		for _, g := range rollupGranularities {
			bucket := alignRollupBucket(ts, g)
			if !bucket.After(cutoffByGran[g]) {
				continue
			}
			key := errorRollupKey{
				granularity: g,
				bucketStart: bucket,
				kind:        kind,
				code:        code,
				upstreamID:  upstreamID,
				model:       model,
			}
			errAgg[key]++
		}
	}

	for _, prep := range prepared {
		req := prep.request
		callerID := prep.record.CallerID
		if callerID <= 0 {
			callerID = req.CallerID
		}
		if callerID < 0 {
			callerID = 0
		}
		profileID := req.RequestProfileID
		if profileID < 0 {
			profileID = 0
		}

		var deliveryAttempt *preparedAttempt
		if req.Delivery != nil && req.Delivery.State != "unknown" && req.Delivery.Attempt > 0 && req.Delivery.Attempt <= len(prep.attempts) {
			deliveryAttempt = &prep.attempts[req.Delivery.Attempt-1]
		}
		var (
			deliverySemantics string
			deliveryGroup     observation.UsageGroup
			hasDeliveryGroup  bool
		)
		if deliveryAttempt != nil {
			if group, ok := deliveryAttempt.raw.UsageGroup(); ok {
				deliverySemantics = group.Semantics
				deliveryGroup = group
				hasDeliveryGroup = true
			}
		}

		reqDur, hasReqDur := requestDurationMs(prep, deliveryAttempt)
		attemptCount := int64(len(req.Attempts))
		isFirstTryOk := prep.outcome == "ok" && req.Delivery != nil && req.Delivery.Attempt == 1
		isRetried := len(req.Attempts) > 1
		isRetryRecovered := isRetried && prep.outcome == "ok"

		for _, g := range rollupGranularities {
			bucket := alignRollupBucket(prep.startedAt, g)
			if !bucket.After(cutoffByGran[g]) {
				continue
			}
			key := requestRollupKey{
				granularity:      g,
				bucketStart:      bucket,
				callerID:         callerID,
				requestProfileID: profileID,
				model:            req.Model,
				operation:        req.Operation,
				reasoningEffort:  req.ReasoningEffort,
				semantics:        deliverySemantics,
			}
			delta := reqAgg[key]
			if delta == nil {
				delta = &requestRollupDelta{usage: newRollupUsageAcc()}
				reqAgg[key] = delta
			}
			delta.requestCount++
			switch prep.outcome {
			case "ok":
				delta.okCount++
			case "canceled":
				delta.canceledCount++
			default:
				delta.failedCount++
			}
			if isFirstTryOk {
				delta.firstTryOkCount++
			}
			if isRetried {
				delta.retriedRequestCount++
			}
			if isRetryRecovered {
				delta.retryRecoveredCount++
			}
			delta.totalAttempts += attemptCount
			if hasDeliveryGroup {
				delta.usage.addGroup(deliveryGroup)
			} else {
				delta.unclassifiedCount++
			}
			if hasReqDur {
				delta.durationHist.Add(reqDur)
			}
		}

		// Gateway error diagnostic rollup.
		if req.ErrorCode != "" {
			addErr(prep.startedAt, "gateway", req.ErrorCode, 0, req.Model)
		}
		// Policy diagnostics rollup.
		for _, d := range req.Diagnostics {
			if (d.Source == "" || d.Source == "policy") && d.Category != "" {
				addErr(prep.startedAt, "policy", d.Category, 0, req.Model)
			}
		}

		// Attempt rollups and upstream/transport error rollups.
		for _, att := range prep.attempts {
			attTS := prep.startedAt
			if att.startedAt != nil && !att.startedAt.IsZero() {
				attTS = att.startedAt.UTC()
			}
			upstreamID := max(int64(0), att.upstreamID)
			credentialID := max(int64(0), att.credentialID)
			attCallerID := max(int64(0), att.callerID)

			attGroup, hasAttGroup := att.raw.UsageGroup()
			attSemantics := ""
			if hasAttGroup {
				attSemantics = attGroup.Semantics
			}

			var streamTokens, streamGenMs int64
			if att.responseMode == "sse" && att.durationMs != nil {
				if outTokens, ok := extractStreamOutputTokens(att.raw); ok {
					durMs := *att.durationMs
					genMs := durMs
					if att.ttftMs != nil && *att.ttftMs >= 0 && durMs-*att.ttftMs > 0 {
						genMs = durMs - *att.ttftMs
					}
					if genMs > 0 {
						streamTokens = outTokens
						streamGenMs = genMs
					}
				}
			}

			for _, g := range rollupGranularities {
				bucket := alignRollupBucket(attTS, g)
				if !bucket.After(cutoffByGran[g]) {
					continue
				}
				key := attemptRollupKey{
					granularity:     g,
					bucketStart:     bucket,
					upstreamID:      upstreamID,
					credentialID:    credentialID,
					wireModel:       att.wireModel,
					callerID:        attCallerID,
					reasoningEffort: att.reasoningEffort,
					semantics:       attSemantics,
				}
				delta := attAgg[key]
				if delta == nil {
					delta = &attemptRollupDelta{usage: newRollupUsageAcc()}
					attAgg[key] = delta
				}
				delta.attemptCount++
				switch att.outcome {
				case "success_2xx":
					delta.success2xx++
				case "rate_limited_429":
					delta.rateLimited429++
				case "client_4xx":
					delta.client4xx++
				case "canceled":
					delta.canceled++
				default:
					delta.serverOrTransport++
				}
				if hasAttGroup {
					delta.usage.addGroup(attGroup)
				} else {
					delta.unclassifiedCount++
				}
				if att.ttfbMs != nil {
					delta.ttfbHist.Add(*att.ttfbMs)
				}
				if att.ttftMs != nil {
					delta.ttftHist.Add(*att.ttftMs)
				}
				if att.durationMs != nil {
					delta.durationHist.Add(*att.durationMs)
				}
				delta.streamOutputTokens += streamTokens
				delta.streamGenMs += streamGenMs
			}

			errModel := firstNonEmpty(att.wireModel, req.Model)
			if att.raw.UpstreamErrorCode != "" {
				addErr(attTS, "upstream", att.raw.UpstreamErrorCode, upstreamID, errModel)
			}
			if code := firstNonEmpty(att.raw.TransportErrorDetail, att.raw.TransportError); code != "" {
				addErr(attTS, "transport", code, upstreamID, errModel)
			}
		}
	}

	if err := upsertRequestRollups(ctx, tx, reqAgg); err != nil {
		return err
	}
	if err := upsertAttemptRollups(ctx, tx, attAgg); err != nil {
		return err
	}
	return upsertErrorRollups(ctx, tx, errAgg)
}

func upsertRequestRollups(ctx context.Context, tx transaction, agg map[requestRollupKey]*requestRollupDelta) error {
	if len(agg) == 0 {
		return nil
	}
	bucketsByGran := map[string]map[time.Time]struct{}{
		rollupGranularity5m: make(map[time.Time]struct{}),
		rollupGranularity1h: make(map[time.Time]struct{}),
	}
	for key := range agg {
		bucketsByGran[key.granularity][key.bucketStart] = struct{}{}
	}
	existing := make(map[requestRollupKey]*ent.ObservationRequestRollup)
	for _, g := range rollupGranularities {
		buckets := mapKeysTime(bucketsByGran[g])
		for start := 0; start < len(buckets); start += 100 {
			end := min(start+100, len(buckets))
			rows, err := tx.ObservationRequestRollup.Query().
				Where(
					observationrequestrollup.GranularityEQ(g),
					observationrequestrollup.BucketStartIn(buckets[start:end]...),
				).
				All(ctx)
			if err != nil {
				return dbError("read existing request rollups", err)
			}
			for _, row := range rows {
				k := requestRollupKey{
					granularity:      row.Granularity,
					bucketStart:      row.BucketStart.UTC(),
					callerID:         row.CallerID,
					requestProfileID: row.RequestProfileID,
					model:            row.Model,
					operation:        row.Operation,
					reasoningEffort:  row.ReasoningEffort,
					semantics:        row.Semantics,
				}
				existing[k] = row
			}
		}
	}

	creates := make([]*ent.ObservationRequestRollupCreate, 0)
	for key, delta := range agg {
		if row, found := existing[key]; found {
			mergedUsage, err := unmarshalRollupUsage(row.UsageJSON)
			if err != nil {
				return err
			}
			mergedUsage.merge(delta.usage)
			usageRaw, err := mergedUsage.marshalJSON()
			if err != nil {
				return dbError("encode merged request rollup usage", err)
			}
			durHist, err := unmarshalHistogram(row.DurationHist)
			if err != nil {
				return err
			}
			durHist.Merge(delta.durationHist)
			durRaw, err := marshalHistogram(durHist)
			if err != nil {
				return dbError("encode merged request rollup duration histogram", err)
			}

			upd := tx.ObservationRequestRollup.UpdateOneID(row.ID).
				SetRequestCount(row.RequestCount + delta.requestCount).
				SetOkCount(row.OkCount + delta.okCount).
				SetFailedCount(row.FailedCount + delta.failedCount).
				SetCanceledCount(row.CanceledCount + delta.canceledCount).
				SetFirstTryOkCount(row.FirstTryOkCount + delta.firstTryOkCount).
				SetRetriedRequestCount(row.RetriedRequestCount + delta.retriedRequestCount).
				SetRetryRecoveredCount(row.RetryRecoveredCount + delta.retryRecoveredCount).
				SetTotalAttempts(row.TotalAttempts + delta.totalAttempts).
				SetUnclassifiedCount(row.UnclassifiedCount + delta.unclassifiedCount)
			if len(usageRaw) > 0 {
				upd.SetUsageJSON(usageRaw)
			}
			if len(durRaw) > 0 {
				upd.SetDurationHist(durRaw)
			}
			if err := upd.Exec(ctx); err != nil {
				return dbError("update request rollup", err)
			}
			continue
		}

		usageRaw, err := delta.usage.marshalJSON()
		if err != nil {
			return dbError("encode request rollup usage", err)
		}
		durRaw, err := marshalHistogram(delta.durationHist)
		if err != nil {
			return dbError("encode request rollup duration histogram", err)
		}
		create := tx.ObservationRequestRollup.Create().
			SetGranularity(key.granularity).
			SetBucketStart(key.bucketStart).
			SetCallerID(key.callerID).
			SetRequestProfileID(key.requestProfileID).
			SetModel(key.model).
			SetOperation(key.operation).
			SetReasoningEffort(key.reasoningEffort).
			SetSemantics(key.semantics).
			SetRequestCount(delta.requestCount).
			SetOkCount(delta.okCount).
			SetFailedCount(delta.failedCount).
			SetCanceledCount(delta.canceledCount).
			SetFirstTryOkCount(delta.firstTryOkCount).
			SetRetriedRequestCount(delta.retriedRequestCount).
			SetRetryRecoveredCount(delta.retryRecoveredCount).
			SetTotalAttempts(delta.totalAttempts).
			SetUnclassifiedCount(delta.unclassifiedCount)
		if len(usageRaw) > 0 {
			create.SetUsageJSON(usageRaw)
		}
		if len(durRaw) > 0 {
			create.SetDurationHist(durRaw)
		}
		creates = append(creates, create)
	}
	for start := 0; start < len(creates); start += observationInsertChunk {
		end := min(start+observationInsertChunk, len(creates))
		if err := tx.ObservationRequestRollup.CreateBulk(creates[start:end]...).Exec(ctx); err != nil {
			return dbError("insert request rollups", err)
		}
	}
	return nil
}

func upsertAttemptRollups(ctx context.Context, tx transaction, agg map[attemptRollupKey]*attemptRollupDelta) error {
	if len(agg) == 0 {
		return nil
	}
	bucketsByGran := map[string]map[time.Time]struct{}{
		rollupGranularity5m: make(map[time.Time]struct{}),
		rollupGranularity1h: make(map[time.Time]struct{}),
	}
	for key := range agg {
		bucketsByGran[key.granularity][key.bucketStart] = struct{}{}
	}
	existing := make(map[attemptRollupKey]*ent.ObservationAttemptRollup)
	for _, g := range rollupGranularities {
		buckets := mapKeysTime(bucketsByGran[g])
		for start := 0; start < len(buckets); start += 100 {
			end := min(start+100, len(buckets))
			rows, err := tx.ObservationAttemptRollup.Query().
				Where(
					observationattemptrollup.GranularityEQ(g),
					observationattemptrollup.BucketStartIn(buckets[start:end]...),
				).
				All(ctx)
			if err != nil {
				return dbError("read existing attempt rollups", err)
			}
			for _, row := range rows {
				k := attemptRollupKey{
					granularity:     row.Granularity,
					bucketStart:     row.BucketStart.UTC(),
					upstreamID:      row.UpstreamID,
					credentialID:    row.CredentialID,
					wireModel:       row.WireModel,
					callerID:        row.CallerID,
					reasoningEffort: row.ReasoningEffort,
					semantics:       row.Semantics,
				}
				existing[k] = row
			}
		}
	}

	creates := make([]*ent.ObservationAttemptRollupCreate, 0)
	for key, delta := range agg {
		if row, found := existing[key]; found {
			mergedUsage, err := unmarshalRollupUsage(row.UsageJSON)
			if err != nil {
				return err
			}
			mergedUsage.merge(delta.usage)
			usageRaw, err := mergedUsage.marshalJSON()
			if err != nil {
				return dbError("encode merged attempt rollup usage", err)
			}
			ttfbHist, err := unmarshalHistogram(row.TtfbHist)
			if err != nil {
				return err
			}
			ttfbHist.Merge(delta.ttfbHist)
			ttfbRaw, err := marshalHistogram(ttfbHist)
			if err != nil {
				return dbError("encode merged attempt rollup ttfb histogram", err)
			}
			ttftHist, err := unmarshalHistogram(row.TtftHist)
			if err != nil {
				return err
			}
			ttftHist.Merge(delta.ttftHist)
			ttftRaw, err := marshalHistogram(ttftHist)
			if err != nil {
				return dbError("encode merged attempt rollup ttft histogram", err)
			}
			durHist, err := unmarshalHistogram(row.DurationHist)
			if err != nil {
				return err
			}
			durHist.Merge(delta.durationHist)
			durRaw, err := marshalHistogram(durHist)
			if err != nil {
				return dbError("encode merged attempt rollup duration histogram", err)
			}

			upd := tx.ObservationAttemptRollup.UpdateOneID(row.ID).
				SetAttemptCount(row.AttemptCount + delta.attemptCount).
				SetSuccess2xx(row.Success2xx + delta.success2xx).
				SetRateLimited429(row.RateLimited429 + delta.rateLimited429).
				SetClient4xx(row.Client4xx + delta.client4xx).
				SetServerOrTransport(row.ServerOrTransport + delta.serverOrTransport).
				SetCanceled(row.Canceled + delta.canceled).
				SetUnclassifiedCount(row.UnclassifiedCount + delta.unclassifiedCount).
				SetStreamOutputTokens(row.StreamOutputTokens + delta.streamOutputTokens).
				SetStreamGenMs(row.StreamGenMs + delta.streamGenMs)
			if len(usageRaw) > 0 {
				upd.SetUsageJSON(usageRaw)
			}
			if len(ttfbRaw) > 0 {
				upd.SetTtfbHist(ttfbRaw)
			}
			if len(ttftRaw) > 0 {
				upd.SetTtftHist(ttftRaw)
			}
			if len(durRaw) > 0 {
				upd.SetDurationHist(durRaw)
			}
			if err := upd.Exec(ctx); err != nil {
				return dbError("update attempt rollup", err)
			}
			continue
		}

		usageRaw, err := delta.usage.marshalJSON()
		if err != nil {
			return dbError("encode attempt rollup usage", err)
		}
		ttfbRaw, err := marshalHistogram(delta.ttfbHist)
		if err != nil {
			return dbError("encode attempt rollup ttfb histogram", err)
		}
		ttftRaw, err := marshalHistogram(delta.ttftHist)
		if err != nil {
			return dbError("encode attempt rollup ttft histogram", err)
		}
		durRaw, err := marshalHistogram(delta.durationHist)
		if err != nil {
			return dbError("encode attempt rollup duration histogram", err)
		}
		create := tx.ObservationAttemptRollup.Create().
			SetGranularity(key.granularity).
			SetBucketStart(key.bucketStart).
			SetUpstreamID(key.upstreamID).
			SetCredentialID(key.credentialID).
			SetWireModel(key.wireModel).
			SetCallerID(key.callerID).
			SetReasoningEffort(key.reasoningEffort).
			SetSemantics(key.semantics).
			SetAttemptCount(delta.attemptCount).
			SetSuccess2xx(delta.success2xx).
			SetRateLimited429(delta.rateLimited429).
			SetClient4xx(delta.client4xx).
			SetServerOrTransport(delta.serverOrTransport).
			SetCanceled(delta.canceled).
			SetUnclassifiedCount(delta.unclassifiedCount).
			SetStreamOutputTokens(delta.streamOutputTokens).
			SetStreamGenMs(delta.streamGenMs)
		if len(usageRaw) > 0 {
			create.SetUsageJSON(usageRaw)
		}
		if len(ttfbRaw) > 0 {
			create.SetTtfbHist(ttfbRaw)
		}
		if len(ttftRaw) > 0 {
			create.SetTtftHist(ttftRaw)
		}
		if len(durRaw) > 0 {
			create.SetDurationHist(durRaw)
		}
		creates = append(creates, create)
	}
	for start := 0; start < len(creates); start += observationInsertChunk {
		end := min(start+observationInsertChunk, len(creates))
		if err := tx.ObservationAttemptRollup.CreateBulk(creates[start:end]...).Exec(ctx); err != nil {
			return dbError("insert attempt rollups", err)
		}
	}
	return nil
}

func upsertErrorRollups(ctx context.Context, tx transaction, agg map[errorRollupKey]int64) error {
	if len(agg) == 0 {
		return nil
	}
	bucketsByGran := map[string]map[time.Time]struct{}{
		rollupGranularity5m: make(map[time.Time]struct{}),
		rollupGranularity1h: make(map[time.Time]struct{}),
	}
	for key := range agg {
		bucketsByGran[key.granularity][key.bucketStart] = struct{}{}
	}
	existing := make(map[errorRollupKey]*ent.ObservationErrorRollup)
	for _, g := range rollupGranularities {
		buckets := mapKeysTime(bucketsByGran[g])
		for start := 0; start < len(buckets); start += 100 {
			end := min(start+100, len(buckets))
			rows, err := tx.ObservationErrorRollup.Query().
				Where(
					observationerrorrollup.GranularityEQ(g),
					observationerrorrollup.BucketStartIn(buckets[start:end]...),
				).
				All(ctx)
			if err != nil {
				return dbError("read existing error rollups", err)
			}
			for _, row := range rows {
				k := errorRollupKey{
					granularity: row.Granularity,
					bucketStart: row.BucketStart.UTC(),
					kind:        row.Kind,
					code:        row.Code,
					upstreamID:  row.UpstreamID,
					model:       row.Model,
				}
				existing[k] = row
			}
		}
	}

	creates := make([]*ent.ObservationErrorRollupCreate, 0)
	for key, count := range agg {
		if row, found := existing[key]; found {
			if err := tx.ObservationErrorRollup.UpdateOneID(row.ID).
				SetCount(row.Count + count).
				Exec(ctx); err != nil {
				return dbError("update error rollup", err)
			}
			continue
		}
		creates = append(creates, tx.ObservationErrorRollup.Create().
			SetGranularity(key.granularity).
			SetBucketStart(key.bucketStart).
			SetKind(key.kind).
			SetCode(key.code).
			SetUpstreamID(key.upstreamID).
			SetModel(key.model).
			SetCount(count))
	}
	for start := 0; start < len(creates); start += observationInsertChunk {
		end := min(start+observationInsertChunk, len(creates))
		if err := tx.ObservationErrorRollup.CreateBulk(creates[start:end]...).Exec(ctx); err != nil {
			return dbError("insert error rollups", err)
		}
	}
	return nil
}

func mapKeysTime(m map[time.Time]struct{}) []time.Time {
	if len(m) == 0 {
		return nil
	}
	out := make([]time.Time, 0, len(m))
	for t := range m {
		out = append(out, t)
	}
	slices.SortFunc(out, time.Time.Compare)
	return out
}

func (s *Store) reclaimObservationRollups(ctx context.Context, cutoff5m, cutoff1h time.Time) error {
	for _, spec := range []struct {
		granularity string
		cutoff      time.Time
	}{
		{rollupGranularity5m, cutoff5m},
		{rollupGranularity1h, cutoff1h},
	} {
		if spec.cutoff.IsZero() {
			continue
		}
		cutoff := alignRollupBucket(spec.cutoff, spec.granularity)
		if err := s.reclaimRollupGranularity(ctx, spec.granularity, cutoff); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) reclaimRollupGranularity(ctx context.Context, granularity string, cutoff time.Time) error {
	for {
		var n int
		err := s.maintainConfig(ctx, "reclaim old request rollups", []string{observationrequestrollup.Table}, func(tx transaction) error {
			ids, err := tx.ObservationRequestRollup.Query().
				Where(
					observationrequestrollup.GranularityEQ(granularity),
					observationrequestrollup.BucketStartLTE(cutoff),
				).
				Limit(observationReclaimBatch).
				IDs(ctx)
			if err != nil {
				return dbError("read old request rollup identifiers", err)
			}
			n = len(ids)
			if n == 0 {
				return nil
			}
			if _, err := tx.ObservationRequestRollup.Delete().Where(observationrequestrollup.IDIn(ids...)).Exec(ctx); err != nil {
				return dbError("delete old request rollups", err)
			}
			return nil
		})
		if err != nil {
			return err
		}
		if n < observationReclaimBatch {
			break
		}
	}
	for {
		var n int
		err := s.maintainConfig(ctx, "reclaim old attempt rollups", []string{observationattemptrollup.Table}, func(tx transaction) error {
			ids, err := tx.ObservationAttemptRollup.Query().
				Where(
					observationattemptrollup.GranularityEQ(granularity),
					observationattemptrollup.BucketStartLTE(cutoff),
				).
				Limit(observationReclaimBatch).
				IDs(ctx)
			if err != nil {
				return dbError("read old attempt rollup identifiers", err)
			}
			n = len(ids)
			if n == 0 {
				return nil
			}
			if _, err := tx.ObservationAttemptRollup.Delete().Where(observationattemptrollup.IDIn(ids...)).Exec(ctx); err != nil {
				return dbError("delete old attempt rollups", err)
			}
			return nil
		})
		if err != nil {
			return err
		}
		if n < observationReclaimBatch {
			break
		}
	}
	for {
		var n int
		err := s.maintainConfig(ctx, "reclaim old error rollups", []string{observationerrorrollup.Table}, func(tx transaction) error {
			ids, err := tx.ObservationErrorRollup.Query().
				Where(
					observationerrorrollup.GranularityEQ(granularity),
					observationerrorrollup.BucketStartLTE(cutoff),
				).
				Limit(observationReclaimBatch).
				IDs(ctx)
			if err != nil {
				return dbError("read old error rollup identifiers", err)
			}
			n = len(ids)
			if n == 0 {
				return nil
			}
			if _, err := tx.ObservationErrorRollup.Delete().Where(observationerrorrollup.IDIn(ids...)).Exec(ctx); err != nil {
				return dbError("delete old error rollups", err)
			}
			return nil
		})
		if err != nil {
			return err
		}
		if n < observationReclaimBatch {
			break
		}
	}
	return nil
}
