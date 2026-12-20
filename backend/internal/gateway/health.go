package gateway

import (
	"cmp"
	"slices"
	"sync"
	"time"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/observation"
)

const (
	healthWindowSeconds       = 3600
	healthBucketSeconds       = 300
	healthBucketCount         = healthWindowSeconds / healthBucketSeconds
	healthMaxSamplesPerBucket = 256
)

type HealthQuery struct {
	UpstreamID     int64
	CredentialID   int64
	IncludeBuckets bool
}

type RuntimeHealth struct {
	Scope                string             `json:"scope"`
	StartedAt            time.Time          `json:"started_at"`
	WindowSeconds        int                `json:"window_seconds"`
	BucketSeconds        int                `json:"bucket_seconds"`
	InFlightTotal        int                `json:"in_flight_total"`
	WaitingCapacityTotal int                `json:"waiting_capacity_total"`
	Upstreams            []UpstreamHealth   `json:"upstreams"`
	Credentials          []CredentialHealth `json:"credentials"`
	Cooldowns            []ActiveCooldown   `json:"cooldowns"`
}

type RuntimeFailureSummary struct {
	At                   time.Time `json:"at"`
	Outcome              string    `json:"outcome"`
	Status               int       `json:"status,omitempty"`
	TransportError       string    `json:"transport_error,omitempty"`
	TransportErrorDetail string    `json:"transport_error_detail,omitempty"`
	UpstreamErrorCode    string    `json:"upstream_error_code,omitempty"`
	NativeInterface      string    `json:"native_interface,omitempty"`
	WireModel            string    `json:"wire_model,omitempty"`
	CredentialID         int64     `json:"credential_id,string,omitempty"`
}

type UpstreamHealth struct {
	UpstreamID         int64                  `json:"upstream_id,string"`
	InFlight           int                    `json:"in_flight"`
	WaitingCapacity    int                    `json:"waiting_capacity"`
	ConcurrencyLimit   int                    `json:"concurrency_limit"`
	ActiveCooldowns    int                    `json:"active_cooldowns"`
	ActiveSuspensions  int                    `json:"active_suspensions"`
	HealthTier         string                 `json:"health_tier"`
	LastCallAt         *time.Time             `json:"last_call_at,omitempty"`
	LastSuccessAt      *time.Time             `json:"last_success_at,omitempty"`
	LastFailure        *RuntimeFailureSummary `json:"last_failure,omitempty"`
	ShortWindow        *ShortWindowSummary    `json:"short_window,omitempty"`
	ShortWindowTargets []ShortWindowTarget    `json:"short_window_targets,omitempty"`
	Window             HealthWindow           `json:"window"`
	Buckets            []HealthBucket         `json:"buckets,omitempty"`
}

type CredentialHealth struct {
	CredentialID       int64                  `json:"credential_id,string"`
	UpstreamID         int64                  `json:"upstream_id,string"`
	InFlight           int                    `json:"in_flight"`
	WaitingCapacity    int                    `json:"waiting_capacity"`
	ConcurrencyLimit   int                    `json:"concurrency_limit"`
	ActiveCooldowns    int                    `json:"active_cooldowns"`
	ActiveSuspensions  int                    `json:"active_suspensions"`
	HealthTier         string                 `json:"health_tier"`
	LastCallAt         *time.Time             `json:"last_call_at,omitempty"`
	LastSuccessAt      *time.Time             `json:"last_success_at,omitempty"`
	LastFailure        *RuntimeFailureSummary `json:"last_failure,omitempty"`
	ShortWindow        *ShortWindowSummary    `json:"short_window,omitempty"`
	ShortWindowTargets []ShortWindowTarget    `json:"short_window_targets,omitempty"`
	Window             HealthWindow           `json:"window"`
	Buckets            []HealthBucket         `json:"buckets,omitempty"`
}

type HealthWindow struct {
	observation.OutcomeCounts
	TTFBP50Ms     *int64 `json:"ttfb_p50_ms,omitempty"`
	TTFBP95Ms     *int64 `json:"ttfb_p95_ms,omitempty"`
	TTFTP50Ms     *int64 `json:"ttft_p50_ms,omitempty"`
	TTFTP95Ms     *int64 `json:"ttft_p95_ms,omitempty"`
	DurationP50Ms *int64 `json:"duration_p50_ms,omitempty"`
	DurationP95Ms *int64 `json:"duration_p95_ms,omitempty"`
}

type HealthBucket struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
	observation.OutcomeCounts
	TTFBMinMs       *int64 `json:"ttfb_min_ms,omitempty"`
	TTFBP50Ms       *int64 `json:"ttfb_p50_ms,omitempty"`
	TTFBP95Ms       *int64 `json:"ttfb_p95_ms,omitempty"`
	TTFBMaxMs       *int64 `json:"ttfb_max_ms,omitempty"`
	TTFBSamples     int    `json:"ttfb_samples,omitempty"`
	TTFTMinMs       *int64 `json:"ttft_min_ms,omitempty"`
	TTFTP50Ms       *int64 `json:"ttft_p50_ms,omitempty"`
	TTFTP95Ms       *int64 `json:"ttft_p95_ms,omitempty"`
	TTFTMaxMs       *int64 `json:"ttft_max_ms,omitempty"`
	TTFTSamples     int    `json:"ttft_samples,omitempty"`
	DurationMinMs   *int64 `json:"duration_min_ms,omitempty"`
	DurationP50Ms   *int64 `json:"duration_p50_ms,omitempty"`
	DurationP95Ms   *int64 `json:"duration_p95_ms,omitempty"`
	DurationMaxMs   *int64 `json:"duration_max_ms,omitempty"`
	DurationSamples int    `json:"duration_samples,omitempty"`
}

type ActiveCooldown struct {
	Kind            string     `json:"kind"`
	Scope           string     `json:"scope"`
	UpstreamID      int64      `json:"upstream_id,string"`
	CredentialID    int64      `json:"credential_id,string,omitempty"`
	NativeInterface string     `json:"native_interface,omitempty"`
	Version         string     `json:"version,omitempty"`
	Operation       string     `json:"operation,omitempty"`
	WireModel       string     `json:"wire_model,omitempty"`
	Trigger         string     `json:"trigger"`
	Reason          string     `json:"reason,omitempty"`
	TriggerStatus   int        `json:"trigger_status,omitempty"`
	Level           int        `json:"level,omitempty"`
	Until           *time.Time `json:"until,omitempty"`
	RemainingMs     int64      `json:"remaining_ms"`
}

type CooldownClearSelector struct {
	All             bool
	UpstreamID      int64
	CredentialID    int64
	NativeInterface database.NativeInterface
	Version         string
	Operation       database.NativeOperation
	WireModel       string
}

type sampleRing struct {
	buf   [healthMaxSamplesPerBucket]int64
	count int
	next  int
}

func (s *sampleRing) add(v int64) {
	s.buf[s.next] = v
	s.next = (s.next + 1) % healthMaxSamplesPerBucket
	if s.count < healthMaxSamplesPerBucket {
		s.count++
	}
}

func (s *sampleRing) reset() {
	s.count = 0
	s.next = 0
}

func (s *sampleRing) slice() []int64 {
	if s.count == 0 {
		return nil
	}
	return s.buf[:s.count]
}

type healthBucket struct {
	slot     int64
	counts   observation.OutcomeCounts
	ttfb     sampleRing
	ttft     sampleRing
	duration sampleRing
}

func (b *healthBucket) reset(slot int64) {
	b.slot = slot
	b.counts = observation.OutcomeCounts{}
	b.ttfb.reset()
	b.ttft.reset()
	b.duration.reset()
}

type healthSeries struct {
	upstreamID    int64
	buckets       [healthBucketCount]healthBucket
	lastCallAt    time.Time
	lastSuccessAt time.Time
	lastFailure   *RuntimeFailureSummary
}

func (s *healthSeries) add(at time.Time, slot int64, attempt observation.Attempt) {
	idx := bucketIndex(slot)
	b := &s.buckets[idx]
	if b.slot != slot {
		b.reset(slot)
	}
	outcome := observation.ClassifyAttemptOutcome(attempt)
	b.counts.AddOutcome(outcome)
	if attempt.TTFBMs != nil {
		b.ttfb.add(*attempt.TTFBMs)
	}
	if attempt.TTFTMs != nil {
		b.ttft.add(*attempt.TTFTMs)
	}
	if dur, ok := observation.AttemptDurationMs(attempt); ok {
		b.duration.add(dur)
	}

	if s.lastCallAt.IsZero() || !at.Before(s.lastCallAt) {
		s.lastCallAt = at
	}
	switch outcome {
	case "success_2xx":
		if s.lastSuccessAt.IsZero() || !at.Before(s.lastSuccessAt) {
			s.lastSuccessAt = at
		}
	case "rate_limited_429", "client_4xx", "server_or_transport":
		if s.lastFailure == nil || !at.Before(s.lastFailure.At) {
			s.lastFailure = &RuntimeFailureSummary{
				At:                   at,
				Outcome:              outcome,
				Status:               attempt.Status,
				TransportError:       attempt.TransportError,
				TransportErrorDetail: attempt.TransportErrorDetail,
				UpstreamErrorCode:    attempt.UpstreamErrorCode,
				NativeInterface:      attempt.Native,
				WireModel:            attempt.WireModel,
				CredentialID:         attempt.CredentialID,
			}
		}
	}
}

func (s *healthSeries) lastMeta() (*time.Time, *time.Time, *RuntimeFailureSummary) {
	if s == nil {
		return nil, nil, nil
	}
	var lastCallAt, lastSuccessAt *time.Time
	var lastFailure *RuntimeFailureSummary
	if !s.lastCallAt.IsZero() {
		t := s.lastCallAt
		lastCallAt = &t
	}
	if !s.lastSuccessAt.IsZero() {
		t := s.lastSuccessAt
		lastSuccessAt = &t
	}
	if s.lastFailure != nil {
		f := *s.lastFailure
		lastFailure = &f
	}
	return lastCallAt, lastSuccessAt, lastFailure
}

func (s *healthSeries) snapshot(currentSlot int64, includeBuckets bool) (HealthWindow, []HealthBucket) {
	oldestSlot := currentSlot - healthBucketCount + 1
	var (
		window      HealthWindow
		ttfbAll     []int64
		ttftAll     []int64
		durationAll []int64
		buckets     []HealthBucket
	)
	if includeBuckets {
		buckets = make([]HealthBucket, 0, healthBucketCount)
	}
	for slot := oldestSlot; slot <= currentSlot; slot++ {
		var hb HealthBucket
		if includeBuckets {
			hb.Start = time.Unix(slot*healthBucketSeconds, 0).UTC()
			hb.End = hb.Start.Add(healthBucketSeconds * time.Second)
		}
		if s != nil {
			b := &s.buckets[bucketIndex(slot)]
			if b.slot == slot && b.counts.Total > 0 {
				window.OutcomeCounts.Merge(b.counts)
				ttfbSlice := b.ttfb.slice()
				ttftSlice := b.ttft.slice()
				durSlice := b.duration.slice()
				ttfbAll = append(ttfbAll, ttfbSlice...)
				ttftAll = append(ttftAll, ttftSlice...)
				durationAll = append(durationAll, durSlice...)
				if includeBuckets {
					hb.OutcomeCounts = b.counts
					hb.TTFBMinMs, hb.TTFBP50Ms, hb.TTFBP95Ms, hb.TTFBMaxMs, hb.TTFBSamples = summarizeBucketLatency(ttfbSlice)
					hb.TTFTMinMs, hb.TTFTP50Ms, hb.TTFTP95Ms, hb.TTFTMaxMs, hb.TTFTSamples = summarizeBucketLatency(ttftSlice)
					hb.DurationMinMs, hb.DurationP50Ms, hb.DurationP95Ms, hb.DurationMaxMs, hb.DurationSamples = summarizeBucketLatency(durSlice)
				}
			}
		}
		if includeBuckets {
			buckets = append(buckets, hb)
		}
	}
	window.TTFBP50Ms = observation.Percentile(ttfbAll, 50)
	window.TTFBP95Ms = observation.Percentile(ttfbAll, 95)
	window.TTFTP50Ms = observation.Percentile(ttftAll, 50)
	window.TTFTP95Ms = observation.Percentile(ttftAll, 95)
	window.DurationP50Ms = observation.Percentile(durationAll, 50)
	window.DurationP95Ms = observation.Percentile(durationAll, 95)
	return window, buckets
}

func (s *healthSeries) hasActiveData(currentSlot int64) bool {
	if s == nil {
		return false
	}
	oldestSlot := currentSlot - healthBucketCount + 1
	for i := range s.buckets {
		if s.buckets[i].slot >= oldestSlot && s.buckets[i].slot <= currentSlot && s.buckets[i].counts.Total > 0 {
			return true
		}
	}
	return false
}

func bucketSlot(ts time.Time) int64 {
	return ts.UTC().Unix() / healthBucketSeconds
}

func bucketIndex(slot int64) int {
	idx := int(slot % healthBucketCount)
	if idx < 0 {
		idx += healthBucketCount
	}
	return idx
}

// summarizeBucketLatency computes (min, p50, p95, max, samples) from samples
// without mutating the input slice, matching observation.Percentile's
// nearest-rank formula.
func summarizeBucketLatency(samples []int64) (minMs, p50Ms, p95Ms, maxMs *int64, count int) {
	n := len(samples)
	if n == 0 {
		return nil, nil, nil, nil, 0
	}
	if n == 1 {
		minV, p50V, p95V, maxV := samples[0], samples[0], samples[0], samples[0]
		return &minV, &p50V, &p95V, &maxV, 1
	}
	cp := make([]int64, n)
	copy(cp, samples)
	slices.Sort(cp)
	minV := cp[0]
	p50V := cp[nearestRankIndex(n, 50)]
	p95V := cp[nearestRankIndex(n, 95)]
	maxV := cp[n-1]
	return &minV, &p50V, &p95V, &maxV, n
}

func nearestRankIndex(n, p int) int {
	idx := (p*n+99)/100 - 1
	if idx < 0 {
		return 0
	}
	if idx >= n {
		return n - 1
	}
	return idx
}

type healthTracker struct {
	mu          sync.Mutex
	upstreams   map[int64]*healthSeries
	credentials map[int64]*healthSeries
}

func newHealthTracker() *healthTracker {
	return &healthTracker{
		upstreams:   make(map[int64]*healthSeries),
		credentials: make(map[int64]*healthSeries),
	}
}

func (h *healthTracker) record(attempt observation.Attempt) {
	if h == nil || (attempt.UpstreamID <= 0 && attempt.CredentialID <= 0) {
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
	slot := bucketSlot(ts)
	h.mu.Lock()
	defer h.mu.Unlock()
	if attempt.UpstreamID > 0 {
		series := h.upstreams[attempt.UpstreamID]
		if series == nil {
			series = &healthSeries{upstreamID: attempt.UpstreamID}
			h.upstreams[attempt.UpstreamID] = series
		}
		series.add(ts, slot, attempt)
	}
	if attempt.CredentialID > 0 {
		series := h.credentials[attempt.CredentialID]
		if series == nil {
			series = &healthSeries{upstreamID: attempt.UpstreamID}
			h.credentials[attempt.CredentialID] = series
		} else if attempt.UpstreamID > 0 {
			series.upstreamID = attempt.UpstreamID
		}
		series.add(ts, slot, attempt)
	}
}

func (h *healthTracker) prune(now time.Time, activeUpstreams, activeCredentials map[int64]bool) {
	if h == nil {
		return
	}
	currentSlot := bucketSlot(now)
	h.mu.Lock()
	defer h.mu.Unlock()
	for uid, series := range h.upstreams {
		if !activeUpstreams[uid] && !series.hasActiveData(currentSlot) {
			delete(h.upstreams, uid)
		}
	}
	for cid, series := range h.credentials {
		if !activeCredentials[cid] && !series.hasActiveData(currentSlot) {
			delete(h.credentials, cid)
		}
	}
}

func (r *Runtime) Health(now time.Time, upstreamID int64) RuntimeHealth {
	return r.HealthWithQuery(now, HealthQuery{UpstreamID: upstreamID})
}

func (r *Runtime) HealthWithQuery(now time.Time, q HealthQuery) RuntimeHealth {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	currentSlot := bucketSlot(now)

	r.mu.Lock()
	inFlightTotal := len(r.invocations)
	waitingCapacityTotal := 0
	upstreamSet := make(map[int64]struct{})
	credUpstream := make(map[int64]int64)
	upstreamLimit := make(map[int64]int)
	credLimit := make(map[int64]int)
	upstreamInFlight := make(map[int64]int)
	credInFlight := make(map[int64]int)
	upstreamWaiting := make(map[int64]int)
	credWaiting := make(map[int64]int)
	upstreamCooldowns := make(map[int64]int)
	credCooldowns := make(map[int64]int)
	upstreamSuspensions := make(map[int64]int)
	credSuspensions := make(map[int64]int)
	upstreamSuspended := make(map[int64]bool)
	credSuspended := make(map[int64]bool)

	for id, limit := range r.limits {
		switch id.Kind {
		case database.RestrictUpstream:
			upstreamSet[id.ID] = struct{}{}
			upstreamLimit[id.ID] = limit
		case database.RestrictCredential:
			credLimit[id.ID] = limit
		}
	}
	for credID, t := range r.currentTargets {
		upstreamSet[t.upstream.ID] = struct{}{}
		credUpstream[credID] = t.upstream.ID
	}
	for id, count := range r.occupied {
		if count <= 0 {
			continue
		}
		switch id.Kind {
		case database.RestrictUpstream:
			upstreamSet[id.ID] = struct{}{}
			upstreamInFlight[id.ID] = count
		case database.RestrictCredential:
			credInFlight[id.ID] = count
		}
	}

	var seenWaitUp map[int64]struct{}
	var seenWaitCred map[int64]struct{}
	for _, w := range r.capacityWaiters {
		if w == nil || w.removed {
			continue
		}
		waitingCapacityTotal++
		if len(w.watch) == 0 {
			continue
		}
		if seenWaitUp == nil {
			seenWaitUp = make(map[int64]struct{}, len(w.watch))
			seenWaitCred = make(map[int64]struct{}, len(w.watch))
		} else {
			clear(seenWaitUp)
			clear(seenWaitCred)
		}
		for _, c := range w.watch {
			uid := c.upstream.ID
			cid := c.credential.ID
			if uid == 0 && c.credential.UpstreamID > 0 {
				uid = c.credential.UpstreamID
			}
			if uid == 0 && cid > 0 {
				if t, ok := r.currentTargets[cid]; ok {
					uid = t.upstream.ID
				}
			}
			if uid > 0 {
				upstreamSet[uid] = struct{}{}
				if _, dup := seenWaitUp[uid]; !dup {
					seenWaitUp[uid] = struct{}{}
					upstreamWaiting[uid]++
				}
			}
			if cid > 0 {
				if _, ok := credUpstream[cid]; !ok && uid > 0 {
					credUpstream[cid] = uid
				}
				if _, dup := seenWaitCred[cid]; !dup {
					seenWaitCred[cid] = struct{}{}
					credWaiting[cid]++
				}
			}
		}
	}

	allCooldowns := make([]ActiveCooldown, 0, len(r.cooldowns))
	for key, state := range r.cooldowns {
		if _, active := r.isEntryActiveLocked(key, now); !active {
			continue
		}
		kind := state.kind
		if kind == "" {
			kind = CooldownKindCooldown
		}
		scope := key.scope
		if scope == "" {
			scope = CooldownScopeTarget
		}
		uid := state.upstreamID
		if uid == 0 && scope == CooldownScopeUpstream {
			uid = key.upstream
		}
		if uid == 0 && key.credential > 0 {
			if t, ok := r.currentTargets[key.credential]; ok {
				uid = t.upstream.ID
			}
		}
		if uid > 0 {
			upstreamSet[uid] = struct{}{}
			if key.credential > 0 {
				if _, ok := credUpstream[key.credential]; !ok {
					credUpstream[key.credential] = uid
				}
			}
			if kind == CooldownKindSuspend {
				upstreamSuspensions[uid]++
				if scope == CooldownScopeUpstream {
					upstreamSuspended[uid] = true
				}
			} else {
				upstreamCooldowns[uid]++
			}
		}
		if key.credential > 0 {
			if kind == CooldownKindSuspend {
				credSuspensions[key.credential]++
				if scope == CooldownScopeCredential {
					credSuspended[key.credential] = true
				}
			} else {
				credCooldowns[key.credential]++
			}
		}
		var untilPtr *time.Time
		var remainingMs int64
		if !state.until.IsZero() {
			u := state.until.UTC()
			untilPtr = &u
			remainingMs = max(int64(0), state.until.Sub(now).Milliseconds())
		}
		allCooldowns = append(allCooldowns, ActiveCooldown{
			Kind:            kind,
			Scope:           scope,
			UpstreamID:      uid,
			CredentialID:    key.credential,
			NativeInterface: string(key.native),
			Version:         key.endpoint.Version,
			Operation:       string(key.endpoint.Operation),
			WireModel:       key.model,
			Trigger:         state.trigger,
			Reason:          state.reason,
			TriggerStatus:   state.triggerStatus,
			Level:           state.level,
			Until:           untilPtr,
			RemainingMs:     remainingMs,
		})
	}
	startedAt := r.startedAt
	r.mu.Unlock()

	upShort, credShort := r.dynamicHealth.aggregate(now)
	var upstreamShortTargets []ShortWindowTarget
	if q.UpstreamID > 0 {
		upstreamShortTargets = r.dynamicHealth.targetsForUpstream(q.UpstreamID, now)
	}
	var credShortTargets []ShortWindowTarget
	if q.CredentialID > 0 {
		credShortTargets = r.dynamicHealth.targetsForCredential(q.CredentialID, now)
	}

	upstreams := make([]UpstreamHealth, 0, len(upstreamSet))
	credentials := make([]CredentialHealth, 0, len(credUpstream))

	if r.health != nil {
		r.health.mu.Lock()
		for uid, series := range r.health.upstreams {
			if series.hasActiveData(currentSlot) {
				upstreamSet[uid] = struct{}{}
			}
		}
		for cid, series := range r.health.credentials {
			if series.hasActiveData(currentSlot) {
				if _, ok := credUpstream[cid]; !ok && series.upstreamID > 0 {
					credUpstream[cid] = series.upstreamID
					upstreamSet[series.upstreamID] = struct{}{}
				}
			}
		}
	}

	var targetCredUID int64
	var targetCredKnown bool
	if q.CredentialID > 0 {
		targetCredUID, targetCredKnown = credUpstream[q.CredentialID]
	}

	includeUpstreamBuckets := q.IncludeBuckets || q.UpstreamID > 0
	includeCredBuckets := q.IncludeBuckets || q.UpstreamID > 0 || q.CredentialID > 0

	for uid := range upstreamSet {
		if q.UpstreamID > 0 && uid != q.UpstreamID {
			continue
		}
		if q.CredentialID > 0 && (!targetCredKnown || uid != targetCredUID) {
			continue
		}
		var series *healthSeries
		if r.health != nil {
			series = r.health.upstreams[uid]
		}
		window, buckets := series.snapshot(currentSlot, includeUpstreamBuckets)
		lastCallAt, lastSuccessAt, lastFailure := series.lastMeta()
		tier := HealthTierNormal
		var shortPtr *ShortWindowSummary
		if agg, ok := upShort[uid]; ok {
			s := agg.summary
			shortPtr = &s
			if agg.degraded {
				tier = HealthTierDegraded
			}
		}
		if upstreamSuspended[uid] || upstreamSuspensions[uid] > 0 {
			tier = HealthTierSuspended
		}
		var shortTargets []ShortWindowTarget
		if q.UpstreamID > 0 && uid == q.UpstreamID {
			shortTargets = upstreamShortTargets
		}
		upstreams = append(upstreams, UpstreamHealth{
			UpstreamID:         uid,
			InFlight:           upstreamInFlight[uid],
			WaitingCapacity:    upstreamWaiting[uid],
			ConcurrencyLimit:   upstreamLimit[uid],
			ActiveCooldowns:    upstreamCooldowns[uid],
			ActiveSuspensions:  upstreamSuspensions[uid],
			HealthTier:         tier,
			LastCallAt:         lastCallAt,
			LastSuccessAt:      lastSuccessAt,
			LastFailure:        lastFailure,
			ShortWindow:        shortPtr,
			ShortWindowTargets: shortTargets,
			Window:             window,
			Buckets:            buckets,
		})
	}
	for cid, uid := range credUpstream {
		if q.UpstreamID > 0 && uid != q.UpstreamID {
			continue
		}
		if q.CredentialID > 0 && cid != q.CredentialID {
			continue
		}
		var series *healthSeries
		if r.health != nil {
			series = r.health.credentials[cid]
		}
		window, buckets := series.snapshot(currentSlot, includeCredBuckets)
		lastCallAt, lastSuccessAt, lastFailure := series.lastMeta()
		tier := HealthTierNormal
		var shortPtr *ShortWindowSummary
		if agg, ok := credShort[cid]; ok {
			s := agg.summary
			shortPtr = &s
			if agg.degraded {
				tier = HealthTierDegraded
			}
		}
		if credSuspended[cid] || credSuspensions[cid] > 0 || upstreamSuspended[uid] {
			tier = HealthTierSuspended
		}
		var shortTargets []ShortWindowTarget
		if q.CredentialID > 0 && cid == q.CredentialID {
			shortTargets = credShortTargets
		}
		credentials = append(credentials, CredentialHealth{
			CredentialID:       cid,
			UpstreamID:         uid,
			InFlight:           credInFlight[cid],
			WaitingCapacity:    credWaiting[cid],
			ConcurrencyLimit:   credLimit[cid],
			ActiveCooldowns:    credCooldowns[cid],
			ActiveSuspensions:  credSuspensions[cid],
			HealthTier:         tier,
			LastCallAt:         lastCallAt,
			LastSuccessAt:      lastSuccessAt,
			LastFailure:        lastFailure,
			ShortWindow:        shortPtr,
			ShortWindowTargets: shortTargets,
			Window:             window,
			Buckets:            buckets,
		})
	}
	if r.health != nil {
		r.health.mu.Unlock()
	}

	cooldowns := make([]ActiveCooldown, 0, len(allCooldowns))
	for _, cd := range allCooldowns {
		if q.UpstreamID > 0 && cd.UpstreamID != q.UpstreamID {
			continue
		}
		if q.CredentialID > 0 {
			matchesCred := cd.CredentialID == q.CredentialID
			matchesParentUpstream := targetCredKnown && targetCredUID > 0 &&
				cd.Scope == CooldownScopeUpstream && cd.UpstreamID == targetCredUID
			if !matchesCred && !matchesParentUpstream {
				continue
			}
		}
		cooldowns = append(cooldowns, cd)
	}

	slices.SortFunc(upstreams, func(a, b UpstreamHealth) int {
		return cmp.Compare(a.UpstreamID, b.UpstreamID)
	})
	slices.SortFunc(credentials, func(a, b CredentialHealth) int {
		return cmp.Or(
			cmp.Compare(a.UpstreamID, b.UpstreamID),
			cmp.Compare(a.CredentialID, b.CredentialID),
		)
	})
	slices.SortFunc(cooldowns, func(a, b ActiveCooldown) int {
		return cmp.Or(
			cmp.Compare(a.UpstreamID, b.UpstreamID),
			cmp.Compare(a.Scope, b.Scope),
			cmp.Compare(a.CredentialID, b.CredentialID),
			cmp.Compare(a.NativeInterface, b.NativeInterface),
			cmp.Compare(a.Version, b.Version),
			cmp.Compare(a.Operation, b.Operation),
			cmp.Compare(a.WireModel, b.WireModel),
		)
	})

	return RuntimeHealth{
		Scope:                "current_process",
		StartedAt:            startedAt,
		WindowSeconds:        healthWindowSeconds,
		BucketSeconds:        healthBucketSeconds,
		InFlightTotal:        inFlightTotal,
		WaitingCapacityTotal: waitingCapacityTotal,
		Upstreams:            upstreams,
		Credentials:          credentials,
		Cooldowns:            cooldowns,
	}
}

func (r *Runtime) ClearCooldowns(selector CooldownClearSelector) int {
	now := time.Now()
	r.mu.Lock()
	defer r.mu.Unlock()

	for key := range r.cooldowns {
		r.isEntryActiveLocked(key, now)
	}

	if selector.All {
		cleared := len(r.cooldowns)
		clear(r.cooldowns)
		clear(r.failureStreaks)
		if cleared > 0 {
			r.notifyCapacityWaitersLocked()
		}
		return cleared
	}

	if selector.UpstreamID > 0 {
		cleared := 0
		for key, state := range r.cooldowns {
			uid := state.upstreamID
			if uid == 0 && key.scope == CooldownScopeUpstream {
				uid = key.upstream
			}
			if uid == 0 && key.credential > 0 {
				if t, ok := r.currentTargets[key.credential]; ok {
					uid = t.upstream.ID
				}
			}
			if uid == selector.UpstreamID {
				delete(r.cooldowns, key)
				cleared++
			}
		}
		for key := range r.failureStreaks {
			if t, ok := r.currentTargets[key.credential]; ok && t.upstream.ID == selector.UpstreamID {
				delete(r.failureStreaks, key)
			}
		}
		if cleared > 0 {
			r.notifyCapacityWaitersLocked()
		}
		return cleared
	}

	if selector.CredentialID > 0 && selector.NativeInterface == "" && selector.Version == "" && selector.Operation == "" && selector.WireModel == "" {
		cleared := 0
		for key := range r.cooldowns {
			if key.credential == selector.CredentialID {
				delete(r.cooldowns, key)
				cleared++
			}
		}
		for key := range r.failureStreaks {
			if key.credential == selector.CredentialID {
				delete(r.failureStreaks, key)
			}
		}
		if cleared > 0 {
			r.notifyCapacityWaitersLocked()
		}
		return cleared
	}

	key := cooldownKey{
		scope:      CooldownScopeTarget,
		credential: selector.CredentialID,
		native:     selector.NativeInterface,
		endpoint: database.NativeEndpoint{
			Version:   selector.Version,
			Operation: selector.Operation,
		},
		model: selector.WireModel,
	}
	delete(r.failureStreaks, key)
	if _, exists := r.cooldowns[key]; exists {
		delete(r.cooldowns, key)
		r.notifyCapacityWaitersLocked()
		return 1
	}
	return 0
}
