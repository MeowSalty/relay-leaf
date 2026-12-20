package gateway

import (
	"cmp"
	"math"
	"slices"
	"strconv"
	"sync"
	"time"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/observation"
	"relay-leaf/backend/internal/policy"
)

const (
	dynamicWindowDuration     = 60 * time.Second
	dynamicMaxSamples         = 20
	dynamicTTFBEMAAlpha       = 0.3
	dynamicTPSEMAAlpha        = 0.3
	dynamicMinStreamTokens    = 16
	dynamicDegradedMinSamples = 3
	dynamicDegradedErrorRate  = 0.50
	dynamicDegradedTTFBMs     = int64(15000)
	dynamicRelativeRatio      = 0.30
	dynamicMinTTFBDiffMs      = 200.0
	dynamicMinTPSDiff         = 5.0
	shortWindowTargetsMax     = 24
)

const (
	HealthTierFast      = "fast"
	HealthTierNormal    = "normal"
	HealthTierSlow      = "slow"
	HealthTierDegraded  = "degraded"
	HealthTierSuspended = "suspended"
)

type ShortWindowSummary struct {
	SampleCount    int      `json:"sample_count"`
	ErrorRate      float64  `json:"error_rate"`
	SmoothedTTFBMs *int64   `json:"smoothed_ttfb_ms,omitempty"`
	TokensPerSec   *float64 `json:"tokens_per_sec,omitempty"`
}

type ShortWindowTarget struct {
	CredentialID    int64      `json:"credential_id,string"`
	NativeInterface string     `json:"native_interface"`
	WireModel       string     `json:"wire_model"`
	Degraded        bool       `json:"degraded"`
	SampleCount     int        `json:"sample_count"`
	ErrorRate       float64    `json:"error_rate"`
	SmoothedTTFBMs  *int64     `json:"smoothed_ttfb_ms,omitempty"`
	TokensPerSec    *float64   `json:"tokens_per_sec,omitempty"`
	LastUpdatedAt   *time.Time `json:"last_updated_at,omitempty"`
}

type dynamicHealthKey struct {
	credentialID int64
	native       database.NativeInterface
	wireModel    string
}

type dynamicSample struct {
	at      time.Time
	isError bool
}

type dynamicTargetSeries struct {
	upstreamID    int64
	samples       []dynamicSample
	smoothedTTFB  float64
	hasTTFB       bool
	ttfbUpdatedAt time.Time
	smoothedTPS   float64
	hasTPS        bool
	tpsUpdatedAt  time.Time
}

type DynamicHealthConfig struct {
	ShortWindow        time.Duration
	DegradedMinSamples int
	DegradedErrorRate  float64
	DegradedTTFBMs     int64
}

func defaultDynamicHealthConfig() DynamicHealthConfig {
	return DynamicHealthConfig{
		ShortWindow:        dynamicWindowDuration,
		DegradedMinSamples: dynamicDegradedMinSamples,
		DegradedErrorRate:  dynamicDegradedErrorRate,
		DegradedTTFBMs:     dynamicDegradedTTFBMs,
	}
}

type dynamicHealthTracker struct {
	mu      sync.Mutex
	cfg     DynamicHealthConfig
	targets map[dynamicHealthKey]*dynamicTargetSeries
}

func newDynamicHealthTracker() *dynamicHealthTracker {
	return &dynamicHealthTracker{
		cfg:     defaultDynamicHealthConfig(),
		targets: make(map[dynamicHealthKey]*dynamicTargetSeries),
	}
}

func (d *dynamicHealthTracker) SetConfig(cfg DynamicHealthConfig) {
	if d == nil {
		return
	}
	def := defaultDynamicHealthConfig()
	if cfg.ShortWindow <= 0 {
		cfg.ShortWindow = def.ShortWindow
	}
	if cfg.DegradedMinSamples <= 0 {
		cfg.DegradedMinSamples = def.DegradedMinSamples
	}
	if cfg.DegradedErrorRate <= 0 || cfg.DegradedErrorRate > 1.0 {
		cfg.DegradedErrorRate = def.DegradedErrorRate
	}
	if cfg.DegradedTTFBMs <= 0 {
		cfg.DegradedTTFBMs = def.DegradedTTFBMs
	}
	d.mu.Lock()
	d.cfg = cfg
	d.mu.Unlock()
}

func (d *dynamicHealthTracker) prune(now time.Time) {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	window := d.cfg.ShortWindow
	for key, series := range d.targets {
		if series == nil {
			delete(d.targets, key)
			continue
		}
		kept := series.samples[:0]
		for _, sample := range series.samples {
			if now.Sub(sample.at) <= window {
				kept = append(kept, sample)
			}
		}
		series.samples = kept
		if series.hasTTFB && now.Sub(series.ttfbUpdatedAt) > window {
			series.hasTTFB = false
		}
		if series.hasTPS && now.Sub(series.tpsUpdatedAt) > window {
			series.hasTPS = false
		}
		if len(series.samples) == 0 && !series.hasTTFB && !series.hasTPS {
			delete(d.targets, key)
		}
	}
}

func (d *dynamicHealthTracker) record(attempt observation.Attempt) {
	if d == nil || attempt.CredentialID <= 0 || attempt.Native == "" || attempt.WireModel == "" {
		return
	}
	ts := attempt.FinishedAt
	if ts.IsZero() {
		ts = attempt.StartedAt
	}
	if ts.IsZero() {
		ts = time.Now().UTC()
	} else {
		ts = ts.UTC()
	}
	key := dynamicHealthKey{
		credentialID: attempt.CredentialID,
		native:       database.NativeInterface(attempt.Native),
		wireModel:    attempt.WireModel,
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	series := d.targets[key]
	if series == nil {
		series = &dynamicTargetSeries{upstreamID: attempt.UpstreamID}
		d.targets[key] = series
	} else if attempt.UpstreamID > 0 {
		series.upstreamID = attempt.UpstreamID
	}

	if !attempt.Canceled {
		isError := attempt.Status == 429 ||
			attempt.Status >= 500 ||
			(attempt.Status == 0 && (attempt.State == "transport_failure" || attempt.TransportError != ""))
		series.samples = append(series.samples, dynamicSample{at: ts, isError: isError})
		if len(series.samples) > dynamicMaxSamples {
			series.samples = series.samples[len(series.samples)-dynamicMaxSamples:]
		}
	}

	if attempt.TTFBMs != nil && *attempt.TTFBMs >= 0 {
		val := float64(*attempt.TTFBMs)
		if !series.hasTTFB || ts.Sub(series.ttfbUpdatedAt) > d.cfg.ShortWindow {
			series.smoothedTTFB = val
		} else {
			series.smoothedTTFB = dynamicTTFBEMAAlpha*val + (1-dynamicTTFBEMAAlpha)*series.smoothedTTFB
		}
		series.hasTTFB = true
		series.ttfbUpdatedAt = ts
	}

	if attempt.ResponseMode == "sse" && !attempt.Canceled && attempt.State != "incomplete" && attempt.State != "transport_failure" {
		if outTokens, ok := extractOutputTokens(attempt.Usage); ok && outTokens >= dynamicMinStreamTokens {
			if durMs, ok := observation.AttemptDurationMs(attempt); ok {
				genMs := durMs
				if attempt.TTFTMs != nil && *attempt.TTFTMs >= 0 && durMs > *attempt.TTFTMs {
					genMs = durMs - *attempt.TTFTMs
				} else if attempt.TTFBMs != nil && *attempt.TTFBMs >= 0 && durMs > *attempt.TTFBMs {
					genMs = durMs - *attempt.TTFBMs
				}
				if genMs > 0 {
					tps := float64(outTokens) / (float64(genMs) / 1000.0)
					if !series.hasTPS || ts.Sub(series.tpsUpdatedAt) > d.cfg.ShortWindow {
						series.smoothedTPS = tps
					} else {
						series.smoothedTPS = dynamicTPSEMAAlpha*tps + (1-dynamicTPSEMAAlpha)*series.smoothedTPS
					}
					series.hasTPS = true
					series.tpsUpdatedAt = ts
				}
			}
		}
	}
}

func extractOutputTokens(usage *observation.Usage) (int64, bool) {
	if usage == nil || len(usage.Counters) == 0 {
		return 0, false
	}
	for _, key := range []string{"output", "output_tokens", "completion_tokens", "candidates_token_count"} {
		if counter, ok := usage.Counters[key]; ok && !counter.Incomplete && usage.Unknown[key] == "" && counter.Value != "" {
			if v, err := strconv.ParseInt(counter.Value, 10, 64); err == nil && v >= 0 {
				return v, true
			}
		}
	}
	return 0, false
}

func (s *dynamicTargetSeries) snapshot(now time.Time, window time.Duration) ShortWindowSummary {
	if s == nil {
		return ShortWindowSummary{}
	}
	var summary ShortWindowSummary
	errors := 0
	for _, sample := range s.samples {
		if now.Sub(sample.at) <= window {
			summary.SampleCount++
			if sample.isError {
				errors++
			}
		}
	}
	if summary.SampleCount > 0 {
		summary.ErrorRate = float64(errors) / float64(summary.SampleCount)
	}
	if s.hasTTFB && now.Sub(s.ttfbUpdatedAt) <= window {
		v := int64(math.Round(s.smoothedTTFB))
		summary.SmoothedTTFBMs = &v
	}
	if s.hasTPS && now.Sub(s.tpsUpdatedAt) <= window {
		v := math.Round(s.smoothedTPS*100) / 100
		summary.TokensPerSec = &v
	}
	return summary
}

func (s *dynamicTargetSeries) lastUpdatedAt(now time.Time, window time.Duration) *time.Time {
	if s == nil {
		return nil
	}
	var latest time.Time
	consider := func(at time.Time) {
		if at.IsZero() || now.Sub(at) > window {
			return
		}
		u := at.UTC()
		if latest.IsZero() || u.After(latest) {
			latest = u
		}
	}
	for _, sample := range s.samples {
		consider(sample.at)
	}
	if s.hasTTFB {
		consider(s.ttfbUpdatedAt)
	}
	if s.hasTPS {
		consider(s.tpsUpdatedAt)
	}
	if latest.IsZero() {
		return nil
	}
	return &latest
}

func (d *dynamicHealthTracker) listTargets(now time.Time, match func(key dynamicHealthKey, series *dynamicTargetSeries) bool) []ShortWindowTarget {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	cfg := d.cfg
	var items []ShortWindowTarget
	for key, series := range d.targets {
		if series == nil || !match(key, series) {
			continue
		}
		snap := series.snapshot(now, cfg.ShortWindow)
		if snap.SampleCount == 0 && snap.SmoothedTTFBMs == nil && snap.TokensPerSec == nil {
			continue
		}
		items = append(items, ShortWindowTarget{
			CredentialID:    key.credentialID,
			NativeInterface: string(key.native),
			WireModel:       key.wireModel,
			Degraded:        isSummaryDegraded(snap, cfg),
			SampleCount:     snap.SampleCount,
			ErrorRate:       snap.ErrorRate,
			SmoothedTTFBMs:  snap.SmoothedTTFBMs,
			TokensPerSec:    snap.TokensPerSec,
			LastUpdatedAt:   series.lastUpdatedAt(now, cfg.ShortWindow),
		})
	}
	d.mu.Unlock()

	if len(items) == 0 {
		return nil
	}
	slices.SortFunc(items, func(a, b ShortWindowTarget) int {
		if a.Degraded != b.Degraded {
			if a.Degraded {
				return -1
			}
			return 1
		}
		return cmp.Or(
			cmp.Compare(b.ErrorRate, a.ErrorRate),
			cmp.Compare(b.SampleCount, a.SampleCount),
			cmp.Compare(a.CredentialID, b.CredentialID),
			cmp.Compare(a.NativeInterface, b.NativeInterface),
			cmp.Compare(a.WireModel, b.WireModel),
		)
	})
	if len(items) > shortWindowTargetsMax {
		items = items[:shortWindowTargetsMax]
	}
	return items
}

func (d *dynamicHealthTracker) targetsForUpstream(upstreamID int64, now time.Time) []ShortWindowTarget {
	if upstreamID <= 0 {
		return nil
	}
	return d.listTargets(now, func(_ dynamicHealthKey, series *dynamicTargetSeries) bool {
		return series.upstreamID == upstreamID
	})
}

func (d *dynamicHealthTracker) targetsForCredential(credentialID int64, now time.Time) []ShortWindowTarget {
	if credentialID <= 0 {
		return nil
	}
	return d.listTargets(now, func(key dynamicHealthKey, _ *dynamicTargetSeries) bool {
		return key.credentialID == credentialID
	})
}

func isSummaryDegraded(s ShortWindowSummary, cfg DynamicHealthConfig) bool {
	if s.SampleCount >= cfg.DegradedMinSamples && s.ErrorRate >= cfg.DegradedErrorRate {
		return true
	}
	if s.SmoothedTTFBMs != nil && *s.SmoothedTTFBMs >= cfg.DegradedTTFBMs {
		return true
	}
	return false
}

func (d *dynamicHealthTracker) targetSnapshot(key dynamicHealthKey, now time.Time) (ShortWindowSummary, bool) {
	if d == nil {
		return ShortWindowSummary{}, false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	series := d.targets[key]
	if series == nil {
		return ShortWindowSummary{}, false
	}
	summary := series.snapshot(now, d.cfg.ShortWindow)
	return summary, isSummaryDegraded(summary, d.cfg)
}

type aggregatedShortWindow struct {
	summary  ShortWindowSummary
	degraded bool
}

func (d *dynamicHealthTracker) aggregate(now time.Time) (map[int64]aggregatedShortWindow, map[int64]aggregatedShortWindow) {
	upstreams := make(map[int64]aggregatedShortWindow)
	credentials := make(map[int64]aggregatedShortWindow)
	if d == nil {
		return upstreams, credentials
	}
	type accum struct {
		samples   int
		errors    int
		ttfbSum   float64
		ttfbCount int
		tpsSum    float64
		tpsCount  int
		degraded  bool
	}
	upAcc := make(map[int64]*accum)
	credAcc := make(map[int64]*accum)

	d.mu.Lock()
	cfg := d.cfg
	for key, series := range d.targets {
		snap := series.snapshot(now, cfg.ShortWindow)
		if snap.SampleCount == 0 && snap.SmoothedTTFBMs == nil && snap.TokensPerSec == nil {
			continue
		}
		deg := isSummaryDegraded(snap, cfg)
		add := func(m map[int64]*accum, id int64) {
			if id <= 0 {
				return
			}
			a := m[id]
			if a == nil {
				a = &accum{}
				m[id] = a
			}
			a.samples += snap.SampleCount
			a.errors += int(math.Round(snap.ErrorRate * float64(snap.SampleCount)))
			if snap.SmoothedTTFBMs != nil {
				a.ttfbSum += float64(*snap.SmoothedTTFBMs)
				a.ttfbCount++
			}
			if snap.TokensPerSec != nil {
				a.tpsSum += *snap.TokensPerSec
				a.tpsCount++
			}
			if deg {
				a.degraded = true
			}
		}
		add(upAcc, series.upstreamID)
		add(credAcc, key.credentialID)
	}
	d.mu.Unlock()

	finalize := func(src map[int64]*accum, dst map[int64]aggregatedShortWindow) {
		for id, a := range src {
			var s ShortWindowSummary
			s.SampleCount = a.samples
			if a.samples > 0 {
				s.ErrorRate = float64(a.errors) / float64(a.samples)
			}
			if a.ttfbCount > 0 {
				v := int64(math.Round(a.ttfbSum / float64(a.ttfbCount)))
				s.SmoothedTTFBMs = &v
			}
			if a.tpsCount > 0 {
				v := math.Round((a.tpsSum/float64(a.tpsCount))*100) / 100
				s.TokensPerSec = &v
			}
			dst[id] = aggregatedShortWindow{summary: s, degraded: a.degraded}
		}
	}
	finalize(upAcc, upstreams)
	finalize(credAcc, credentials)
	return upstreams, credentials
}

func medianFloat64(values []float64) float64 {
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	n := len(sorted)
	if n%2 == 1 {
		return sorted[n/2]
	}
	return (sorted[n/2-1] + sorted[n/2]) / 2.0
}

// classifyPoolTiers computes relative performance tiers ("fast", "normal", "slow")
// for a pool of healthy candidates.
func (d *dynamicHealthTracker) classifyPoolTiers(candidates []candidateModel, native database.NativeInterface, now time.Time) map[dynamicHealthKey]string {
	tiers := make(map[dynamicHealthKey]string, len(candidates))
	for _, c := range candidates {
		k := dynamicHealthKey{credentialID: c.credential.ID, native: native, wireModel: c.wire}
		tiers[k] = HealthTierNormal
	}
	if d == nil || len(candidates) < 2 {
		return tiers
	}

	snaps := make(map[dynamicHealthKey]ShortWindowSummary, len(candidates))
	var ttfbs []float64
	var tpss []float64
	for _, c := range candidates {
		k := dynamicHealthKey{credentialID: c.credential.ID, native: native, wireModel: c.wire}
		if _, seen := snaps[k]; seen {
			continue
		}
		snap, _ := d.targetSnapshot(k, now)
		snaps[k] = snap
		if snap.SmoothedTTFBMs != nil {
			ttfbs = append(ttfbs, float64(*snap.SmoothedTTFBMs))
		}
		if snap.TokensPerSec != nil {
			tpss = append(tpss, *snap.TokensPerSec)
		}
	}

	hasMedTTFB := len(ttfbs) >= 2
	var medTTFB float64
	if hasMedTTFB {
		medTTFB = medianFloat64(ttfbs)
	}
	hasMedTPS := len(tpss) >= 2
	var medTPS float64
	if hasMedTPS {
		medTPS = medianFloat64(tpss)
	}

	for k, snap := range snaps {
		var fast, slow bool
		if hasMedTTFB && snap.SmoothedTTFBMs != nil {
			v := float64(*snap.SmoothedTTFBMs)
			if v <= medTTFB*(1-dynamicRelativeRatio) && (medTTFB-v) >= dynamicMinTTFBDiffMs {
				fast = true
			} else if v >= medTTFB*(1+dynamicRelativeRatio) && (v-medTTFB) >= dynamicMinTTFBDiffMs {
				slow = true
			}
		}
		if hasMedTPS && snap.TokensPerSec != nil {
			v := *snap.TokensPerSec
			if v >= medTPS*(1+dynamicRelativeRatio) && (v-medTPS) >= dynamicMinTPSDiff {
				fast = true
			} else if v <= medTPS*(1-dynamicRelativeRatio) && (medTPS-v) >= dynamicMinTPSDiff {
				slow = true
			}
		}
		switch {
		case slow && !fast:
			tiers[k] = HealthTierSlow
		case fast && !slow:
			tiers[k] = HealthTierFast
		default:
			tiers[k] = HealthTierNormal
		}
	}
	return tiers
}

func (r *Runtime) targetHealthView(selected target, op operation, model string) *policy.RuntimeHealthView {
	if r == nil || selected.credential.ID <= 0 || op.native == "" || model == "" {
		return nil
	}
	key := dynamicHealthKey{
		credentialID: selected.credential.ID,
		native:       op.native,
		wireModel:    model,
	}
	summary, degraded := r.dynamicHealth.targetSnapshot(key, time.Now().UTC())
	r.mu.Lock()
	inFlight := r.occupied[database.Restriction{Kind: database.RestrictCredential, ID: selected.credential.ID}]
	r.mu.Unlock()
	cooldown, suspended := r.targetBlockStatus(selected, op, model)
	tier := HealthTierNormal
	if degraded {
		tier = HealthTierDegraded
	}
	return &policy.RuntimeHealthView{
		ErrorRate:      summary.ErrorRate,
		SmoothedTTFBMs: summary.SmoothedTTFBMs,
		TokensPerSec:   summary.TokensPerSec,
		InFlight:       inFlight,
		Tier:           tier,
		Cooldown:       cooldown,
		Suspended:      suspended,
		SampleCount:    summary.SampleCount,
	}
}
