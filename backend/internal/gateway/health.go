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

type RuntimeHealth struct {
	Scope         string             `json:"scope"`
	StartedAt     time.Time          `json:"started_at"`
	WindowSeconds int                `json:"window_seconds"`
	BucketSeconds int                `json:"bucket_seconds"`
	InFlightTotal int                `json:"in_flight_total"`
	Upstreams     []UpstreamHealth   `json:"upstreams"`
	Credentials   []CredentialHealth `json:"credentials"`
	Cooldowns     []ActiveCooldown   `json:"cooldowns"`
}

type UpstreamHealth struct {
	UpstreamID        int64               `json:"upstream_id,string"`
	InFlight          int                 `json:"in_flight"`
	ConcurrencyLimit  int                 `json:"concurrency_limit"`
	ActiveCooldowns   int                 `json:"active_cooldowns"`
	ActiveSuspensions int                 `json:"active_suspensions"`
	HealthTier        string              `json:"health_tier"`
	ShortWindow       *ShortWindowSummary `json:"short_window,omitempty"`
	Window            HealthWindow        `json:"window"`
	Buckets           []HealthBucket      `json:"buckets,omitempty"`
}

type CredentialHealth struct {
	CredentialID      int64               `json:"credential_id,string"`
	UpstreamID        int64               `json:"upstream_id,string"`
	InFlight          int                 `json:"in_flight"`
	ConcurrencyLimit  int                 `json:"concurrency_limit"`
	ActiveCooldowns   int                 `json:"active_cooldowns"`
	ActiveSuspensions int                 `json:"active_suspensions"`
	HealthTier        string              `json:"health_tier"`
	ShortWindow       *ShortWindowSummary `json:"short_window,omitempty"`
	Window            HealthWindow        `json:"window"`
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
	TTFBP50Ms     *int64 `json:"ttfb_p50_ms,omitempty"`
	TTFTP50Ms     *int64 `json:"ttft_p50_ms,omitempty"`
	DurationP50Ms *int64 `json:"duration_p50_ms,omitempty"`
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
	upstreamID int64
	buckets    [healthBucketCount]healthBucket
}

func (s *healthSeries) add(slot int64, attempt observation.Attempt) {
	idx := bucketIndex(slot)
	b := &s.buckets[idx]
	if b.slot != slot {
		b.reset(slot)
	}
	b.counts.Add(attempt)
	if attempt.TTFBMs != nil {
		b.ttfb.add(*attempt.TTFBMs)
	}
	if attempt.TTFTMs != nil {
		b.ttft.add(*attempt.TTFTMs)
	}
	if dur, ok := observation.AttemptDurationMs(attempt); ok {
		b.duration.add(dur)
	}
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
					hb.TTFBP50Ms = observation.Percentile(ttfbSlice, 50)
					hb.TTFTP50Ms = observation.Percentile(ttftSlice, 50)
					hb.DurationP50Ms = observation.Percentile(durSlice, 50)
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
		series.add(slot, attempt)
	}
	if attempt.CredentialID > 0 {
		series := h.credentials[attempt.CredentialID]
		if series == nil {
			series = &healthSeries{upstreamID: attempt.UpstreamID}
			h.credentials[attempt.CredentialID] = series
		} else if attempt.UpstreamID > 0 {
			series.upstreamID = attempt.UpstreamID
		}
		series.add(slot, attempt)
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
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	currentSlot := bucketSlot(now)

	r.mu.Lock()
	inFlightTotal := len(r.invocations)
	upstreamSet := make(map[int64]struct{})
	credUpstream := make(map[int64]int64)
	upstreamLimit := make(map[int64]int)
	credLimit := make(map[int64]int)
	upstreamInFlight := make(map[int64]int)
	credInFlight := make(map[int64]int)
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

	cooldowns := make([]ActiveCooldown, 0, len(r.cooldowns))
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
		if upstreamID > 0 && uid != upstreamID {
			continue
		}
		var untilPtr *time.Time
		var remainingMs int64
		if !state.until.IsZero() {
			u := state.until.UTC()
			untilPtr = &u
			remainingMs = max(int64(0), state.until.Sub(now).Milliseconds())
		}
		cooldowns = append(cooldowns, ActiveCooldown{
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
	for uid := range upstreamSet {
		if upstreamID > 0 && uid != upstreamID {
			continue
		}
		var series *healthSeries
		if r.health != nil {
			series = r.health.upstreams[uid]
		}
		window, buckets := series.snapshot(currentSlot, upstreamID > 0)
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
		upstreams = append(upstreams, UpstreamHealth{
			UpstreamID:        uid,
			InFlight:          upstreamInFlight[uid],
			ConcurrencyLimit:  upstreamLimit[uid],
			ActiveCooldowns:   upstreamCooldowns[uid],
			ActiveSuspensions: upstreamSuspensions[uid],
			HealthTier:        tier,
			ShortWindow:       shortPtr,
			Window:            window,
			Buckets:           buckets,
		})
	}
	for cid, uid := range credUpstream {
		if upstreamID > 0 && uid != upstreamID {
			continue
		}
		var series *healthSeries
		if r.health != nil {
			series = r.health.credentials[cid]
		}
		window, _ := series.snapshot(currentSlot, false)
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
		credentials = append(credentials, CredentialHealth{
			CredentialID:      cid,
			UpstreamID:        uid,
			InFlight:          credInFlight[cid],
			ConcurrencyLimit:  credLimit[cid],
			ActiveCooldowns:   credCooldowns[cid],
			ActiveSuspensions: credSuspensions[cid],
			HealthTier:        tier,
			ShortWindow:       shortPtr,
			Window:            window,
		})
	}
	if r.health != nil {
		r.health.mu.Unlock()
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
		Scope:         "current_process",
		StartedAt:     startedAt,
		WindowSeconds: healthWindowSeconds,
		BucketSeconds: healthBucketSeconds,
		InFlightTotal: inFlightTotal,
		Upstreams:     upstreams,
		Credentials:   credentials,
		Cooldowns:     cooldowns,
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
