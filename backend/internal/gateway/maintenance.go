package gateway

import (
	"context"
	"errors"
	"slices"
	"time"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/logging"
)

const (
	maintenanceMemorySweepInterval = 5 * time.Minute
	maintenancePeriodicInterval    = time.Hour
	catalogOrphanAutoMinAge        = 10 * time.Minute
)

type MaintenanceStats struct {
	LastObservationTrimAt           *time.Time `json:"last_observation_trim_at,omitempty"`
	LastObservationTrimError        string     `json:"last_observation_trim_error,omitempty"`
	LastResponsesCleanupAt          *time.Time `json:"last_responses_cleanup_at,omitempty"`
	LastResponsesCleanupDeleted     int        `json:"last_responses_cleanup_deleted"`
	LastAdminTokenCleanupAt         *time.Time `json:"last_admin_token_cleanup_at,omitempty"`
	LastAdminTokenCleanupDeleted    int        `json:"last_admin_token_cleanup_deleted"`
	LastCatalogOrphanCleanupAt      *time.Time `json:"last_catalog_orphan_cleanup_at,omitempty"`
	LastCatalogOrphanCleanupDeleted int        `json:"last_catalog_orphan_cleanup_deleted"`
	LastVacuumAt                    *time.Time `json:"last_vacuum_at,omitempty"`
}

type ObservationQueueStats struct {
	Queued         int `json:"queued"`
	Capacity       int `json:"capacity"`
	RecentGapCount int `json:"recent_gap_count"`
}

type MemoryOverview struct {
	ActiveSessions           int `json:"active_sessions"`
	MaxSessions              int `json:"max_sessions"`
	SoftAffinityEntries      int `json:"soft_affinity_entries"`
	SoftAffinityCapacity     int `json:"soft_affinity_capacity"`
	RecoveryMemoryEntries    int `json:"recovery_memory_entries"`
	RecoveryMemoryBytes      int `json:"recovery_memory_bytes"`
	RecoveryMemoryMaxEntries int `json:"recovery_memory_max_entries"`
	RecoveryMemoryMaxBytes   int `json:"recovery_memory_max_bytes"`
	ActiveCooldowns          int `json:"active_cooldowns"`
	ActiveSuspensions        int `json:"active_suspensions"`
	ResponseCacheEntries     int `json:"response_cache_entries"`
	InFlightRequests         int `json:"in_flight_requests"`
}

func (r *Runtime) StartedAt() time.Time {
	if r == nil {
		return time.Time{}
	}
	return r.startedAt
}

func (r *Runtime) SystemSettings() database.SystemSettings {
	if r != nil {
		if current := r.settings.Load(); current != nil {
			return *current
		}
	}
	return database.DefaultSystemSettings()
}

func (r *Runtime) ApplySystemSettings(next database.SystemSettings) {
	if r == nil {
		return
	}
	prev := r.SystemSettings()
	copied := next
	r.settings.Store(&copied)

	if r.dynamicHealth != nil {
		r.dynamicHealth.SetConfig(DynamicHealthConfig{
			ShortWindow:        time.Duration(copied.Health.ShortWindowSec) * time.Second,
			DegradedMinSamples: copied.Health.DegradedMinSamples,
			DegradedErrorRate:  copied.Health.DegradedErrorRate,
			DegradedTTFBMs:     int64(copied.Health.DegradedTTFBMs),
		})
	}
	if r.memory != nil && copied.Lifetimes.RecoveryMemoryTTLSec > 0 {
		r.memory.SetTTL(time.Duration(copied.Lifetimes.RecoveryMemoryTTLSec) * time.Second)
	}

	if copied.Cleanup.ObservationReclaimIntervalSec != prev.Cleanup.ObservationReclaimIntervalSec || copied.Observation != prev.Observation {
		signalWake(r.observeWake)
	}
	if copied.Catalog != prev.Catalog {
		signalWake(r.catalogSettingsWake)
	}
	if copied.Cleanup != prev.Cleanup {
		signalWake(r.maintenanceWake)
	}
}

func (r *Runtime) WakeObservationTrim() {
	if r == nil {
		return
	}
	signalWake(r.observeWake)
}

func signalWake(ch chan struct{}) {
	if ch == nil {
		return
	}
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (r *Runtime) SetEnvObservationRetention(env database.EnvObservationRetention) {
	if r == nil || env.IsEmpty() {
		return
	}
	copied := env
	if env.MainTTLSec != nil {
		v := *env.MainTTLSec
		copied.MainTTLSec = &v
	}
	if env.DiagnosticTTLSec != nil {
		v := *env.DiagnosticTTLSec
		copied.DiagnosticTTLSec = &v
	}
	if env.MaxGroups != nil {
		v := *env.MaxGroups
		copied.MaxGroups = &v
	}
	if env.Rollup5mTTLSec != nil {
		v := *env.Rollup5mTTLSec
		copied.Rollup5mTTLSec = &v
	}
	if env.Rollup1hTTLSec != nil {
		v := *env.Rollup1hTTLSec
		copied.Rollup1hTTLSec = &v
	}
	r.envObsMu.Lock()
	r.envObsRetention = &copied
	r.envObsApplied = false
	r.envObsMu.Unlock()
}

func (r *Runtime) maybeApplyPendingEnvObservationRetention(ctx context.Context) {
	if r == nil || r.store == nil {
		return
	}
	r.envObsMu.Lock()
	if r.envObsApplied || r.envObsRetention == nil {
		r.envObsMu.Unlock()
		return
	}
	env := *r.envObsRetention
	r.envObsMu.Unlock()

	err := r.store.ApplyEnvObservationRetention(database.WithoutAdminAuthorization(ctx), env, time.Now().UTC())
	if err == nil {
		r.envObsMu.Lock()
		r.envObsApplied = true
		r.envObsMu.Unlock()
		return
	}
	if !errors.Is(err, database.ErrDatabaseUninitialized) {
		r.runtimeLogger().Warn("runtime.observation_retention.apply_failed", "err", logging.SanitizeError(err))
	}
}

func (r *Runtime) TriggerObservationTrim(ctx context.Context) error {
	err := r.store.TrimObservations(database.WithoutAdminAuthorization(ctx), time.Now().UTC())
	r.NoteMaintenanceResult("observations_trim", 0, err)
	return err
}

func (r *Runtime) NoteMaintenanceResult(action string, count int, err error) {
	if r == nil {
		return
	}
	now := time.Now().UTC()
	r.maintMu.Lock()
	defer r.maintMu.Unlock()
	switch action {
	case "observations_trim":
		r.maintStats.LastObservationTrimAt = &now
		if err != nil {
			r.maintStats.LastObservationTrimError = logging.SanitizeError(err)
		} else {
			r.maintStats.LastObservationTrimError = ""
		}
	case "response_bindings":
		if err == nil {
			r.maintStats.LastResponsesCleanupAt = &now
			r.maintStats.LastResponsesCleanupDeleted = count
		}
	case "admin_tokens":
		if err == nil {
			r.maintStats.LastAdminTokenCleanupAt = &now
			r.maintStats.LastAdminTokenCleanupDeleted = count
		}
	case "catalog_orphans":
		if err == nil {
			r.maintStats.LastCatalogOrphanCleanupAt = &now
			r.maintStats.LastCatalogOrphanCleanupDeleted = count
		}
	case "sqlite_compact":
		if err == nil {
			r.maintStats.LastVacuumAt = &now
		}
	}
}

func copyTimePtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

func (r *Runtime) MaintenanceStats() MaintenanceStats {
	if r == nil {
		return MaintenanceStats{}
	}
	r.maintMu.Lock()
	defer r.maintMu.Unlock()
	s := r.maintStats
	s.LastObservationTrimAt = copyTimePtr(s.LastObservationTrimAt)
	s.LastResponsesCleanupAt = copyTimePtr(s.LastResponsesCleanupAt)
	s.LastAdminTokenCleanupAt = copyTimePtr(s.LastAdminTokenCleanupAt)
	s.LastCatalogOrphanCleanupAt = copyTimePtr(s.LastCatalogOrphanCleanupAt)
	s.LastVacuumAt = copyTimePtr(s.LastVacuumAt)
	return s
}

func (r *Runtime) ObservationQueueStats() ObservationQueueStats {
	if r == nil {
		return ObservationQueueStats{}
	}
	r.observationGaps.mu.Lock()
	recentGaps := 0
	for _, entry := range r.observationGaps.recent {
		if !entry.requestStart.IsZero() {
			recentGaps++
		}
	}
	r.observationGaps.mu.Unlock()
	return ObservationQueueStats{
		Queued:         len(r.observations),
		Capacity:       cap(r.observations),
		RecentGapCount: recentGaps,
	}
}

func (r *Runtime) MemoryOverview() MemoryOverview {
	if r == nil {
		return MemoryOverview{SoftAffinityCapacity: maxAffinityEntries}
	}
	now := time.Now()
	r.mu.Lock()
	r.pruneAffinityLocked(now)
	softAffinityEntries := len(r.affinity)
	activeCooldowns := 0
	activeSuspensions := 0
	for key := range r.cooldowns {
		state, active := r.isEntryActiveLocked(key, now)
		if !active {
			continue
		}
		if state.kind == CooldownKindSuspend {
			activeSuspensions++
		} else {
			activeCooldowns++
		}
	}
	responseCacheEntries := len(r.verifiedReferences)
	r.mu.Unlock()

	recEntries, recBytes, recMaxEntries, recMaxBytes := r.memory.Stats()
	return MemoryOverview{
		SoftAffinityEntries:      softAffinityEntries,
		SoftAffinityCapacity:     maxAffinityEntries,
		RecoveryMemoryEntries:    recEntries,
		RecoveryMemoryBytes:      recBytes,
		RecoveryMemoryMaxEntries: recMaxEntries,
		RecoveryMemoryMaxBytes:   recMaxBytes,
		ActiveCooldowns:          activeCooldowns,
		ActiveSuspensions:        activeSuspensions,
		ResponseCacheEntries:     responseCacheEntries,
		InFlightRequests:         r.inFlight.count(),
	}
}

// PruneMemory sweeps expired and idle entries from in-memory runtime maps.
func (r *Runtime) PruneMemory(now time.Time) {
	if r == nil {
		return
	}
	if now.IsZero() {
		now = time.Now()
	}
	r.mu.Lock()
	r.pruneCooldownsLocked(now)
	r.pruneAffinityLocked(now)
	for key, expires := range r.invalidReferences {
		if !expires.After(now) {
			delete(r.invalidReferences, key)
		}
	}
	for key, refs := range r.verifiedReferences {
		if refs = slices.DeleteFunc(refs, func(ref database.ResponseBinding) bool { return !ref.ExpiresAt.After(now) }); len(refs) > 0 {
			r.verifiedReferences[key] = refs
		} else {
			delete(r.verifiedReferences, key)
		}
	}
	activeUpstreams := make(map[int64]bool, len(r.currentTargets))
	activeCredentials := make(map[int64]bool, len(r.currentTargets))
	for cid, t := range r.currentTargets {
		activeCredentials[cid] = true
		activeUpstreams[t.upstream.ID] = true
	}
	r.mu.Unlock()

	if r.dynamicHealth != nil {
		r.dynamicHealth.prune(now)
	}
	if r.health != nil {
		r.health.prune(now, activeUpstreams, activeCredentials)
	}
	if r.memory != nil {
		r.memory.Prune(now)
	}
}

func (r *Runtime) responsesCleanupSchedule() (enabled bool, interval time.Duration) {
	cfg := r.SystemSettings().Cleanup
	sec := cfg.ResponsesCleanupIntervalSec
	if sec < 60 {
		sec = 3600
	}
	return cfg.ResponsesAutoCleanup, time.Duration(sec) * time.Second
}

func (r *Runtime) maintainStorage(ctx context.Context) {
	respEnabled, respInterval := r.responsesCleanupSchedule()
	var respTick *time.Ticker
	var respCh <-chan time.Time
	if respEnabled {
		respTick = time.NewTicker(respInterval)
		respCh = respTick.C
	}
	defer func() {
		if respTick != nil {
			respTick.Stop()
		}
	}()

	periodicTick := time.NewTicker(maintenancePeriodicInterval)
	defer periodicTick.Stop()

	memoryTick := time.NewTicker(maintenanceMemorySweepInterval)
	defer memoryTick.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-respCh:
			if r.SystemSettings().Cleanup.ResponsesAutoCleanup {
				r.runResponsesCleanup(ctx)
			}
		case <-periodicTick.C:
			r.runPeriodicMaintenance(ctx)
		case now := <-memoryTick.C:
			r.PruneMemory(now)
		case <-r.maintenanceWake:
			nextEnabled, nextInterval := r.responsesCleanupSchedule()
			if nextEnabled != respEnabled || (nextEnabled && nextInterval != respInterval) {
				if respTick != nil {
					respTick.Stop()
					respTick = nil
					respCh = nil
				}
				respEnabled = nextEnabled
				respInterval = nextInterval
				if respEnabled {
					respTick = time.NewTicker(respInterval)
					respCh = respTick.C
				}
			}
		}
	}
}

func (r *Runtime) runResponsesCleanup(ctx context.Context) {
	if r.store == nil {
		return
	}
	limited, cancel := context.WithTimeout(ctx, 15*time.Second)
	deleted, err := r.store.CleanExpiredResponseBindings(database.WithoutAdminAuthorization(limited), time.Now().UTC())
	cancel()
	if errors.Is(err, database.ErrDatabaseUninitialized) {
		return
	}
	r.NoteMaintenanceResult("response_bindings", deleted, err)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		r.runtimeLogger().Warn("maintenance.response_bindings_cleanup_failed", "err", logging.SanitizeError(err))
		return
	}
	if deleted > 0 {
		r.runtimeLogger().Info("maintenance.response_bindings_cleaned", "deleted", deleted)
	}
}

func (r *Runtime) runPeriodicMaintenance(ctx context.Context) {
	if r.store == nil {
		return
	}
	cleanupCfg := r.SystemSettings().Cleanup
	now := time.Now().UTC()

	if cleanupCfg.ExpiredAdminTokenRetentionDays > 0 {
		cutoff := now.Add(-time.Duration(cleanupCfg.ExpiredAdminTokenRetentionDays) * 24 * time.Hour)
		limited, cancel := context.WithTimeout(ctx, 15*time.Second)
		deleted, err := r.store.CleanInactiveAdminTokens(database.WithoutAdminAuthorization(limited), cutoff)
		cancel()
		if err != nil && !errors.Is(err, database.ErrDatabaseUninitialized) {
			if ctx.Err() != nil {
				return
			}
			r.runtimeLogger().Warn("maintenance.admin_tokens_cleanup_failed", "err", logging.SanitizeError(err))
		} else if err == nil {
			r.NoteMaintenanceResult("admin_tokens", deleted, nil)
			if deleted > 0 {
				r.runtimeLogger().Info("maintenance.admin_tokens_cleaned", "deleted", deleted)
			}
		}
	}

	if cleanupCfg.CatalogOrphanCleanup {
		limited, cancel := context.WithTimeout(ctx, 15*time.Second)
		deletedFiles, freedBytes, err := r.store.CleanOrphanCatalogFiles(database.WithoutAdminAuthorization(limited), catalogOrphanAutoMinAge, now)
		cancel()
		if err != nil && !errors.Is(err, database.ErrDatabaseUninitialized) {
			if ctx.Err() != nil {
				return
			}
			r.runtimeLogger().Warn("maintenance.catalog_orphans_cleanup_failed", "err", logging.SanitizeError(err))
		} else if err == nil {
			r.NoteMaintenanceResult("catalog_orphans", deletedFiles, nil)
			if deletedFiles > 0 {
				r.runtimeLogger().Info("maintenance.catalog_orphans_cleaned", "deleted_files", deletedFiles, "freed_bytes", freedBytes)
			}
		}
	}
}
