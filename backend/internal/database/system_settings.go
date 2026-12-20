package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"relay-leaf/backend/internal/database/ent"
	"relay-leaf/backend/internal/database/ent/admintoken"
	"relay-leaf/backend/internal/database/ent/observationretention"
	"relay-leaf/backend/internal/database/ent/requestobservation"
	"relay-leaf/backend/internal/database/ent/responsebinding"
	"relay-leaf/backend/internal/database/ent/systemsettings"
)

var (
	ErrInvalidSystemSettings = errors.New("invalid system settings")
	ErrCompactUnsupported    = errors.New("database compaction is only supported for SQLite")
	ErrCompactInProgress     = errors.New("SQLite database compaction is already in progress")
)

// EnvLockedError reports an attempt to modify a setting locked by an explicit
// startup environment variable.
type EnvLockedError struct {
	Field string
	Env   string
}

func (e *EnvLockedError) Error() string {
	return fmt.Sprintf("setting %s is locked by environment variable %s", e.Field, e.Env)
}

type SystemSettings struct {
	Observation ObservationSettings `json:"observation"`
	Cleanup     CleanupSettings     `json:"cleanup"`
	Catalog     CatalogSettings     `json:"catalog"`
	Health      HealthSettings      `json:"health"`
	Lifetimes   LifetimesSettings   `json:"lifetimes"`
}

type ObservationSettings struct {
	MainTTLSec       int `json:"main_ttl_sec"`
	DiagnosticTTLSec int `json:"diagnostic_ttl_sec"`
	MaxGroups        int `json:"max_groups"`
	Rollup5mTTLSec   int `json:"rollup_5m_ttl_sec"`
	Rollup1hTTLSec   int `json:"rollup_1h_ttl_sec"`
}

type CleanupSettings struct {
	ObservationReclaimIntervalSec  int  `json:"observation_reclaim_interval_sec"`
	ResponsesAutoCleanup           bool `json:"responses_auto_cleanup"`
	ResponsesCleanupIntervalSec    int  `json:"responses_cleanup_interval_sec"`
	ExpiredAdminTokenRetentionDays int  `json:"expired_admin_token_retention_days"`
	CatalogOrphanCleanup           bool `json:"catalog_orphan_cleanup"`
}

type CatalogSettings struct {
	ModelsDevAutoUpdate         bool `json:"models_dev_auto_update"`
	ModelsDevRefreshIntervalSec int  `json:"models_dev_refresh_interval_sec"`
	UpstreamRefreshIntervalSec  int  `json:"upstream_refresh_interval_sec"`
}

type HealthSettings struct {
	ShortWindowSec                 int     `json:"short_window_sec"`
	DegradedMinSamples             int     `json:"degraded_min_samples"`
	DegradedErrorRate              float64 `json:"degraded_error_rate"`
	DegradedTTFBMs                 int     `json:"degraded_ttfb_ms"`
	AutoSuspendAuthFailure         bool    `json:"auto_suspend_auth_failure"`
	AutoSuspendInsufficientBalance bool    `json:"auto_suspend_insufficient_balance"`
	AutoSuspendModelNotFound       bool    `json:"auto_suspend_model_not_found"`
	CooldownMaxEscalationSec       int     `json:"cooldown_max_escalation_sec"`
}

type LifetimesSettings struct {
	AdminSessionTTLSec        int `json:"admin_session_ttl_sec"`
	SoftAffinityTTLSec        int `json:"soft_affinity_ttl_sec"`
	ResponseBindingTTLSec     int `json:"response_binding_ttl_sec"`
	ResponseBindingMaxEntries int `json:"response_binding_max_entries"`
	RecoveryMemoryTTLSec      int `json:"recovery_memory_ttl_sec"`
}

type SystemSettingsMarks struct {
	Observation EditMark `json:"observation"`
	Cleanup     EditMark `json:"cleanup"`
	Catalog     EditMark `json:"catalog"`
	Health      EditMark `json:"health"`
	Lifetimes   EditMark `json:"lifetimes"`
}

type ObservationRetentionState struct {
	MainUntil       *time.Time `json:"main_until,omitempty"`
	TextUntil       *time.Time `json:"text_until,omitempty"`
	TextFormedUntil *time.Time `json:"text_formed_until,omitempty"`
	Rollup5mUntil   *time.Time `json:"rollup_5m_until,omitempty"`
	Rollup1hUntil   *time.Time `json:"rollup_1h_until,omitempty"`
}

type SystemSettingsEdit struct {
	Item           SystemSettings            `json:"item"`
	Defaults       SystemSettings            `json:"defaults"`
	Marks          SystemSettingsMarks       `json:"marks"`
	RetentionState ObservationRetentionState `json:"retention_state"`
}

type SystemSettingsPatch struct {
	Observation *FieldEdit[ObservationSettings] `json:"observation"`
	Cleanup     *FieldEdit[CleanupSettings]     `json:"cleanup"`
	Catalog     *FieldEdit[CatalogSettings]     `json:"catalog"`
	Health      *FieldEdit[HealthSettings]      `json:"health"`
	Lifetimes   *FieldEdit[LifetimesSettings]   `json:"lifetimes"`
}

// EnvObservationRetention represents optional startup environment overrides for
// observation retention. Only non-nil fields override persisted values.
type EnvObservationRetention struct {
	MainTTLSec       *int
	DiagnosticTTLSec *int
	MaxGroups        *int
	Rollup5mTTLSec   *int
	Rollup1hTTLSec   *int
}

func (e EnvObservationRetention) IsEmpty() bool {
	return e.MainTTLSec == nil && e.DiagnosticTTLSec == nil && e.MaxGroups == nil &&
		e.Rollup5mTTLSec == nil && e.Rollup1hTTLSec == nil
}

// persistedSystemSettings stores the four non-observation setting groups in
// relay_system_settings. Observation retention lives exclusively in
// relay_observation_retention.
type persistedSystemSettings struct {
	Cleanup   CleanupSettings   `json:"cleanup"`
	Catalog   CatalogSettings   `json:"catalog"`
	Health    HealthSettings    `json:"health"`
	Lifetimes LifetimesSettings `json:"lifetimes"`
}

func DefaultSystemSettings() SystemSettings {
	return SystemSettings{
		Observation: ObservationSettings{
			MainTTLSec:       604800,
			DiagnosticTTLSec: 86400,
			MaxGroups:        100000,
			Rollup5mTTLSec:   172800,
			Rollup1hTTLSec:   7776000,
		},
		Cleanup: CleanupSettings{
			ObservationReclaimIntervalSec:  60,
			ResponsesAutoCleanup:           true,
			ResponsesCleanupIntervalSec:    3600,
			ExpiredAdminTokenRetentionDays: 0,
			CatalogOrphanCleanup:           true,
		},
		Catalog: CatalogSettings{
			ModelsDevAutoUpdate:         true,
			ModelsDevRefreshIntervalSec: 3600,
			UpstreamRefreshIntervalSec:  3600,
		},
		Health: HealthSettings{
			ShortWindowSec:                 60,
			DegradedMinSamples:             3,
			DegradedErrorRate:              0.5,
			DegradedTTFBMs:                 15000,
			AutoSuspendAuthFailure:         true,
			AutoSuspendInsufficientBalance: true,
			AutoSuspendModelNotFound:       true,
			CooldownMaxEscalationSec:       600,
		},
		Lifetimes: LifetimesSettings{
			AdminSessionTTLSec:        43200,
			SoftAffinityTTLSec:        1800,
			ResponseBindingTTLSec:     86400,
			ResponseBindingMaxEntries: 100000,
			RecoveryMemoryTTLSec:      1800,
		},
	}
}

func defaultPersistedSystemSettings() persistedSystemSettings {
	d := DefaultSystemSettings()
	return persistedSystemSettings{
		Cleanup:   d.Cleanup,
		Catalog:   d.Catalog,
		Health:    d.Health,
		Lifetimes: d.Lifetimes,
	}
}

func normalizeSystemSettings(s SystemSettings) SystemSettings {
	d := DefaultSystemSettings()
	if s.Observation.MainTTLSec < 1 || s.Observation.MainTTLSec > 31536000 {
		s.Observation.MainTTLSec = d.Observation.MainTTLSec
	}
	if s.Observation.DiagnosticTTLSec < 1 || s.Observation.DiagnosticTTLSec > 31536000 {
		s.Observation.DiagnosticTTLSec = d.Observation.DiagnosticTTLSec
	}
	if s.Observation.MaxGroups < 1 || s.Observation.MaxGroups > 1000000 {
		s.Observation.MaxGroups = d.Observation.MaxGroups
	}
	if s.Observation.Rollup5mTTLSec < 3600 || s.Observation.Rollup5mTTLSec > 2592000 {
		s.Observation.Rollup5mTTLSec = d.Observation.Rollup5mTTLSec
	}
	if s.Observation.Rollup1hTTLSec < 86400 || s.Observation.Rollup1hTTLSec > 31536000 {
		s.Observation.Rollup1hTTLSec = d.Observation.Rollup1hTTLSec
	}

	if s.Cleanup.ObservationReclaimIntervalSec < 10 || s.Cleanup.ObservationReclaimIntervalSec > 86400 {
		s.Cleanup.ObservationReclaimIntervalSec = d.Cleanup.ObservationReclaimIntervalSec
	}
	if s.Cleanup.ResponsesCleanupIntervalSec < 60 || s.Cleanup.ResponsesCleanupIntervalSec > 86400 {
		s.Cleanup.ResponsesCleanupIntervalSec = d.Cleanup.ResponsesCleanupIntervalSec
	}
	if s.Cleanup.ExpiredAdminTokenRetentionDays < 0 || s.Cleanup.ExpiredAdminTokenRetentionDays > 3650 {
		s.Cleanup.ExpiredAdminTokenRetentionDays = d.Cleanup.ExpiredAdminTokenRetentionDays
	}

	if s.Catalog.ModelsDevRefreshIntervalSec < 300 || s.Catalog.ModelsDevRefreshIntervalSec > 604800 {
		s.Catalog.ModelsDevRefreshIntervalSec = d.Catalog.ModelsDevRefreshIntervalSec
	}
	if s.Catalog.UpstreamRefreshIntervalSec < 300 || s.Catalog.UpstreamRefreshIntervalSec > 604800 {
		s.Catalog.UpstreamRefreshIntervalSec = d.Catalog.UpstreamRefreshIntervalSec
	}

	if s.Health.ShortWindowSec < 10 || s.Health.ShortWindowSec > 600 {
		s.Health.ShortWindowSec = d.Health.ShortWindowSec
	}
	if s.Health.DegradedMinSamples < 1 || s.Health.DegradedMinSamples > 100 {
		s.Health.DegradedMinSamples = d.Health.DegradedMinSamples
	}
	if math.IsNaN(s.Health.DegradedErrorRate) || math.IsInf(s.Health.DegradedErrorRate, 0) || s.Health.DegradedErrorRate < 0.05 || s.Health.DegradedErrorRate > 1.0 {
		s.Health.DegradedErrorRate = d.Health.DegradedErrorRate
	}
	if s.Health.DegradedTTFBMs < 500 || s.Health.DegradedTTFBMs > 300000 {
		s.Health.DegradedTTFBMs = d.Health.DegradedTTFBMs
	}
	if s.Health.CooldownMaxEscalationSec < 10 || s.Health.CooldownMaxEscalationSec > 86400 {
		s.Health.CooldownMaxEscalationSec = d.Health.CooldownMaxEscalationSec
	}

	if s.Lifetimes.AdminSessionTTLSec < 300 || s.Lifetimes.AdminSessionTTLSec > 2592000 {
		s.Lifetimes.AdminSessionTTLSec = d.Lifetimes.AdminSessionTTLSec
	}
	if s.Lifetimes.SoftAffinityTTLSec < 60 || s.Lifetimes.SoftAffinityTTLSec > 86400 {
		s.Lifetimes.SoftAffinityTTLSec = d.Lifetimes.SoftAffinityTTLSec
	}
	if s.Lifetimes.ResponseBindingTTLSec < 60 || s.Lifetimes.ResponseBindingTTLSec > 604800 {
		s.Lifetimes.ResponseBindingTTLSec = d.Lifetimes.ResponseBindingTTLSec
	}
	if s.Lifetimes.ResponseBindingMaxEntries < 1000 || s.Lifetimes.ResponseBindingMaxEntries > 1000000 {
		s.Lifetimes.ResponseBindingMaxEntries = d.Lifetimes.ResponseBindingMaxEntries
	}
	if s.Lifetimes.RecoveryMemoryTTLSec < 60 || s.Lifetimes.RecoveryMemoryTTLSec > 86400 {
		s.Lifetimes.RecoveryMemoryTTLSec = d.Lifetimes.RecoveryMemoryTTLSec
	}
	return s
}

func settingsFieldError(field, detail string) error {
	return &FieldInputError{
		Field: field,
		Err:   fmt.Errorf("%w: %s", ErrInvalidSystemSettings, detail),
	}
}

func validateObservationSettings(v ObservationSettings) error {
	if v.MainTTLSec < 1 || v.MainTTLSec > 31536000 {
		return settingsFieldError("observation.main_ttl_sec", "main_ttl_sec must be between 1 and 31536000")
	}
	if v.DiagnosticTTLSec < 1 || v.DiagnosticTTLSec > 31536000 {
		return settingsFieldError("observation.diagnostic_ttl_sec", "diagnostic_ttl_sec must be between 1 and 31536000")
	}
	if v.MaxGroups < 1 || v.MaxGroups > 1000000 {
		return settingsFieldError("observation.max_groups", "max_groups must be between 1 and 1000000")
	}
	if v.Rollup5mTTLSec < 3600 || v.Rollup5mTTLSec > 2592000 {
		return settingsFieldError("observation.rollup_5m_ttl_sec", "rollup_5m_ttl_sec must be between 3600 and 2592000")
	}
	if v.Rollup1hTTLSec < 86400 || v.Rollup1hTTLSec > 31536000 {
		return settingsFieldError("observation.rollup_1h_ttl_sec", "rollup_1h_ttl_sec must be between 86400 and 31536000")
	}
	return nil
}

func validateCleanupSettings(v CleanupSettings) error {
	if v.ObservationReclaimIntervalSec < 10 || v.ObservationReclaimIntervalSec > 86400 {
		return settingsFieldError("cleanup.observation_reclaim_interval_sec", "observation_reclaim_interval_sec must be between 10 and 86400")
	}
	if v.ResponsesCleanupIntervalSec < 60 || v.ResponsesCleanupIntervalSec > 86400 {
		return settingsFieldError("cleanup.responses_cleanup_interval_sec", "responses_cleanup_interval_sec must be between 60 and 86400")
	}
	if v.ExpiredAdminTokenRetentionDays < 0 || v.ExpiredAdminTokenRetentionDays > 3650 {
		return settingsFieldError("cleanup.expired_admin_token_retention_days", "expired_admin_token_retention_days must be between 0 and 3650")
	}
	return nil
}

func validateCatalogSettings(v CatalogSettings) error {
	if v.ModelsDevRefreshIntervalSec < 300 || v.ModelsDevRefreshIntervalSec > 604800 {
		return settingsFieldError("catalog.models_dev_refresh_interval_sec", "models_dev_refresh_interval_sec must be between 300 and 604800")
	}
	if v.UpstreamRefreshIntervalSec < 300 || v.UpstreamRefreshIntervalSec > 604800 {
		return settingsFieldError("catalog.upstream_refresh_interval_sec", "upstream_refresh_interval_sec must be between 300 and 604800")
	}
	return nil
}

func validateHealthSettings(v HealthSettings) error {
	if v.ShortWindowSec < 10 || v.ShortWindowSec > 600 {
		return settingsFieldError("health.short_window_sec", "short_window_sec must be between 10 and 600")
	}
	if v.DegradedMinSamples < 1 || v.DegradedMinSamples > 100 {
		return settingsFieldError("health.degraded_min_samples", "degraded_min_samples must be between 1 and 100")
	}
	if math.IsNaN(v.DegradedErrorRate) || math.IsInf(v.DegradedErrorRate, 0) || v.DegradedErrorRate < 0.05 || v.DegradedErrorRate > 1.0 {
		return settingsFieldError("health.degraded_error_rate", "degraded_error_rate must be between 0.05 and 1.0")
	}
	if v.DegradedTTFBMs < 500 || v.DegradedTTFBMs > 300000 {
		return settingsFieldError("health.degraded_ttfb_ms", "degraded_ttfb_ms must be between 500 and 300000")
	}
	if v.CooldownMaxEscalationSec < 10 || v.CooldownMaxEscalationSec > 86400 {
		return settingsFieldError("health.cooldown_max_escalation_sec", "cooldown_max_escalation_sec must be between 10 and 86400")
	}
	return nil
}

func validateLifetimesSettings(v LifetimesSettings) error {
	if v.AdminSessionTTLSec < 300 || v.AdminSessionTTLSec > 2592000 {
		return settingsFieldError("lifetimes.admin_session_ttl_sec", "admin_session_ttl_sec must be between 300 and 2592000")
	}
	if v.SoftAffinityTTLSec < 60 || v.SoftAffinityTTLSec > 86400 {
		return settingsFieldError("lifetimes.soft_affinity_ttl_sec", "soft_affinity_ttl_sec must be between 60 and 86400")
	}
	if v.ResponseBindingTTLSec < 60 || v.ResponseBindingTTLSec > 604800 {
		return settingsFieldError("lifetimes.response_binding_ttl_sec", "response_binding_ttl_sec must be between 60 and 604800")
	}
	if v.ResponseBindingMaxEntries < 1000 || v.ResponseBindingMaxEntries > 1000000 {
		return settingsFieldError("lifetimes.response_binding_max_entries", "response_binding_max_entries must be between 1000 and 1000000")
	}
	if v.RecoveryMemoryTTLSec < 60 || v.RecoveryMemoryTTLSec > 86400 {
		return settingsFieldError("lifetimes.recovery_memory_ttl_sec", "recovery_memory_ttl_sec must be between 60 and 86400")
	}
	return nil
}

func optionalRetentionTime(t time.Time) *time.Time {
	if t.IsZero() || !t.After(time.Unix(0, 0).UTC()) {
		return nil
	}
	u := t.UTC()
	return &u
}

func retentionStateView(r observationRetention) ObservationRetentionState {
	return ObservationRetentionState{
		MainUntil:       optionalRetentionTime(r.mainUntil),
		TextUntil:       optionalRetentionTime(r.textUntil),
		TextFormedUntil: optionalRetentionTime(r.textFormedUntil),
		Rollup5mUntil:   optionalRetentionTime(r.rollup5mUntil),
		Rollup1hUntil:   optionalRetentionTime(r.rollup1hUntil),
	}
}

func systemSettingsMarks(s SystemSettings) SystemSettingsMarks {
	return SystemSettingsMarks{
		Observation: editSigningKey.mark("system_settings", 1, "observation", s.Observation),
		Cleanup:     editSigningKey.mark("system_settings", 1, "cleanup", s.Cleanup),
		Catalog:     editSigningKey.mark("system_settings", 1, "catalog", s.Catalog),
		Health:      editSigningKey.mark("system_settings", 1, "health", s.Health),
		Lifetimes:   editSigningKey.mark("system_settings", 1, "lifetimes", s.Lifetimes),
	}
}

func readSystemSettingsWithRetention(ctx context.Context, tx transaction) (SystemSettings, observationRetention, error) {
	retention, err := readObservationRetention(ctx, tx)
	if err != nil {
		return SystemSettings{}, observationRetention{}, err
	}
	persisted := defaultPersistedSystemSettings()
	row, err := tx.SystemSettings.Get(ctx, 1)
	if err != nil && !ent.IsNotFound(err) {
		return SystemSettings{}, observationRetention{}, dbError("read system settings", err)
	}
	if row != nil && len(row.Config) > 0 {
		if err := json.Unmarshal(row.Config, &persisted); err != nil {
			return SystemSettings{}, observationRetention{}, ErrUnverifiedDatabase
		}
	}
	settings := SystemSettings{
		Observation: ObservationSettings{
			MainTTLSec:       int(retention.policy.Main / time.Second),
			DiagnosticTTLSec: int(retention.policy.Text / time.Second),
			MaxGroups:        retention.policy.MaxGroups,
			Rollup5mTTLSec:   int(retention.policy.Rollup5m / time.Second),
			Rollup1hTTLSec:   int(retention.policy.Rollup1h / time.Second),
		},
		Cleanup:   persisted.Cleanup,
		Catalog:   persisted.Catalog,
		Health:    persisted.Health,
		Lifetimes: persisted.Lifetimes,
	}
	return normalizeSystemSettings(settings), retention, nil
}

func readSystemSettings(ctx context.Context, tx transaction) (SystemSettings, error) {
	settings, _, err := readSystemSettingsWithRetention(ctx, tx)
	return settings, err
}

func (s *Store) ReadSystemSettings(ctx context.Context) (SystemSettings, error) {
	var result SystemSettings
	err := s.readConfig(ctx, func(tx transaction) error {
		var err error
		result, err = readSystemSettings(ctx, tx)
		return err
	})
	return result, err
}

func (s *Store) GetSystemSettingsForEdit(ctx context.Context) (SystemSettingsEdit, error) {
	var result SystemSettingsEdit
	err := s.readConfig(ctx, func(tx transaction) error {
		current, retention, err := readSystemSettingsWithRetention(ctx, tx)
		if err != nil {
			return err
		}
		result = SystemSettingsEdit{
			Item:           current,
			Defaults:       DefaultSystemSettings(),
			Marks:          systemSettingsMarks(current),
			RetentionState: retentionStateView(retention),
		}
		return nil
	})
	return result, err
}

func saveObservationRetentionUpdate(ctx context.Context, tx transaction, previous observationRetention, next ObservationRetentionPolicy, now time.Time) error {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	mainChanged := next.Main != previous.policy.Main
	textChanged := next.Text != previous.policy.Text
	maxChanged := next.MaxGroups != previous.policy.MaxGroups
	if next.Rollup5m <= 0 {
		next.Rollup5m = previous.policy.Rollup5m
	}
	if next.Rollup1h <= 0 {
		next.Rollup1h = previous.policy.Rollup1h
	}
	rollup5mChanged := next.Rollup5m != previous.policy.Rollup5m
	rollup1hChanged := next.Rollup1h != previous.policy.Rollup1h

	effectiveMainUntil := previous.mainUntil
	if mainChanged {
		targetCutoff := now.Add(-min(previous.policy.Main, next.Main))
		if err := advanceObservationCutoff(ctx, tx, "main", targetCutoff); err != nil {
			return err
		}
		if targetCutoff.After(effectiveMainUntil) {
			effectiveMainUntil = targetCutoff
		}
	}
	if textChanged {
		targetFormed := now.Add(-min(previous.policy.Text, next.Text))
		if err := advanceObservationCutoff(ctx, tx, "formed", targetFormed); err != nil {
			return err
		}
	}
	if maxChanged {
		cutoff := now.Add(-next.Main)
		if effectiveMainUntil.After(cutoff) {
			cutoff = effectiveMainUntil
		}
		limitGroups := min(previous.policy.MaxGroups, next.MaxGroups)
		overflowAt, found, _, err := findObservationOverflowCutoff(ctx, tx, cutoff, limitGroups)
		if err != nil {
			return err
		}
		if found {
			if err := advanceObservationCutoff(ctx, tx, "main", overflowAt); err != nil {
				return err
			}
		}
	}
	if rollup5mChanged {
		target := alignRollupBucket(now.Add(-min(previous.policy.Rollup5m, next.Rollup5m)), rollupGranularity5m)
		if err := advanceObservationCutoff(ctx, tx, "rollup_5m", target); err != nil {
			return err
		}
	}
	if rollup1hChanged {
		target := alignRollupBucket(now.Add(-min(previous.policy.Rollup1h, next.Rollup1h)), rollupGranularity1h)
		if err := advanceObservationCutoff(ctx, tx, "rollup_1h", target); err != nil {
			return err
		}
	}

	mainSec := int(next.Main / time.Second)
	textSec := int(next.Text / time.Second)
	rollup5mSec := int(next.Rollup5m / time.Second)
	rollup1hSec := int(next.Rollup1h / time.Second)
	exists, err := tx.ObservationRetention.Query().Where(observationretention.IDEQ(1)).Exist(ctx)
	if err != nil {
		return dbError("check observation retention record", err)
	}
	if !exists {
		if err := tx.ObservationRetention.Create().
			SetID(1).
			SetMainSeconds(mainSec).
			SetTextSeconds(textSec).
			SetMaxGroups(next.MaxGroups).
			SetRollup5mSeconds(rollup5mSec).
			SetRollup1hSeconds(rollup1hSec).
			Exec(ctx); err != nil {
			return dbError("create observation retention policy", err)
		}
		return nil
	}
	if err := tx.ObservationRetention.UpdateOneID(1).
		SetMainSeconds(mainSec).
		SetTextSeconds(textSec).
		SetMaxGroups(next.MaxGroups).
		SetRollup5mSeconds(rollup5mSec).
		SetRollup1hSeconds(rollup1hSec).
		Exec(ctx); err != nil {
		return dbError("update observation retention policy", err)
	}
	return nil
}

// ApplyEnvObservationRetention applies only explicitly configured (non-nil)
// environment variable overrides to relay_observation_retention without
// clobbering persisted values for unset variables.
func (s *Store) ApplyEnvObservationRetention(ctx context.Context, env EnvObservationRetention, now time.Time) error {
	if env.IsEmpty() {
		return nil
	}
	if env.MainTTLSec != nil && (*env.MainTTLSec < 1 || *env.MainTTLSec > 31536000) {
		return settingsFieldError("observation.main_ttl_sec", "main_ttl_sec must be between 1 and 31536000")
	}
	if env.DiagnosticTTLSec != nil && (*env.DiagnosticTTLSec < 1 || *env.DiagnosticTTLSec > 31536000) {
		return settingsFieldError("observation.diagnostic_ttl_sec", "diagnostic_ttl_sec must be between 1 and 31536000")
	}
	if env.MaxGroups != nil && (*env.MaxGroups < 1 || *env.MaxGroups > 1000000) {
		return settingsFieldError("observation.max_groups", "max_groups must be between 1 and 1000000")
	}
	if env.Rollup5mTTLSec != nil && (*env.Rollup5mTTLSec < 3600 || *env.Rollup5mTTLSec > 2592000) {
		return settingsFieldError("observation.rollup_5m_ttl_sec", "rollup_5m_ttl_sec must be between 3600 and 2592000")
	}
	if env.Rollup1hTTLSec != nil && (*env.Rollup1hTTLSec < 86400 || *env.Rollup1hTTLSec > 31536000) {
		return settingsFieldError("observation.rollup_1h_ttl_sec", "rollup_1h_ttl_sec must be between 86400 and 31536000")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	err := s.maintainConfig(ctx, "apply environment observation retention", []string{observationretention.Table, requestobservation.Table}, func(tx transaction) error {
		previous, err := readObservationRetention(ctx, tx)
		if err != nil {
			return err
		}
		next := previous.policy
		if env.MainTTLSec != nil {
			next.Main = time.Duration(*env.MainTTLSec) * time.Second
		}
		if env.DiagnosticTTLSec != nil {
			next.Text = time.Duration(*env.DiagnosticTTLSec) * time.Second
		}
		if env.MaxGroups != nil {
			next.MaxGroups = *env.MaxGroups
		}
		if env.Rollup5mTTLSec != nil {
			next.Rollup5m = time.Duration(*env.Rollup5mTTLSec) * time.Second
		}
		if env.Rollup1hTTLSec != nil {
			next.Rollup1h = time.Duration(*env.Rollup1hTTLSec) * time.Second
		}
		return saveObservationRetentionUpdate(ctx, tx, previous, next, now)
	})
	if err == nil {
		s.invalidateObservationCount()
	}
	return err
}

func (s *Store) UpdateSystemSettings(ctx context.Context, patch SystemSettingsPatch, envLocks map[string]string, now time.Time) (SystemSettingsEdit, error) {
	if patch.Observation == nil && patch.Cleanup == nil && patch.Catalog == nil && patch.Health == nil && patch.Lifetimes == nil {
		return SystemSettingsEdit{}, fmt.Errorf("%w: at least one settings group must be provided", ErrInvalidSystemSettings)
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	var result SystemSettingsEdit
	tables := []string{observationretention.Table, requestobservation.Table, systemsettings.Table}
	err := s.maintainConfig(ctx, "commit system settings", tables, func(tx transaction) error {
		current, retention, err := readSystemSettingsWithRetention(ctx, tx)
		if err != nil {
			return err
		}
		if err := checkEdit(patch.Observation, "system_settings", 1, "observation", current.Observation); err != nil {
			return err
		}
		if err := checkEdit(patch.Cleanup, "system_settings", 1, "cleanup", current.Cleanup); err != nil {
			return err
		}
		if err := checkEdit(patch.Catalog, "system_settings", 1, "catalog", current.Catalog); err != nil {
			return err
		}
		if err := checkEdit(patch.Health, "system_settings", 1, "health", current.Health); err != nil {
			return err
		}
		if err := checkEdit(patch.Lifetimes, "system_settings", 1, "lifetimes", current.Lifetimes); err != nil {
			return err
		}

		next := current
		if patch.Observation != nil {
			candidate := patch.Observation.Value
			if envName, locked := envLocks["observation.main_ttl_sec"]; locked && candidate.MainTTLSec != current.Observation.MainTTLSec {
				return &EnvLockedError{Field: "observation.main_ttl_sec", Env: envName}
			}
			if envName, locked := envLocks["observation.diagnostic_ttl_sec"]; locked && candidate.DiagnosticTTLSec != current.Observation.DiagnosticTTLSec {
				return &EnvLockedError{Field: "observation.diagnostic_ttl_sec", Env: envName}
			}
			if envName, locked := envLocks["observation.max_groups"]; locked && candidate.MaxGroups != current.Observation.MaxGroups {
				return &EnvLockedError{Field: "observation.max_groups", Env: envName}
			}
			if envName, locked := envLocks["observation.rollup_5m_ttl_sec"]; locked && candidate.Rollup5mTTLSec != current.Observation.Rollup5mTTLSec {
				return &EnvLockedError{Field: "observation.rollup_5m_ttl_sec", Env: envName}
			}
			if envName, locked := envLocks["observation.rollup_1h_ttl_sec"]; locked && candidate.Rollup1hTTLSec != current.Observation.Rollup1hTTLSec {
				return &EnvLockedError{Field: "observation.rollup_1h_ttl_sec", Env: envName}
			}
			if err := validateObservationSettings(candidate); err != nil {
				return err
			}
			next.Observation = candidate
		}
		if patch.Cleanup != nil {
			if err := validateCleanupSettings(patch.Cleanup.Value); err != nil {
				return err
			}
			next.Cleanup = patch.Cleanup.Value
		}
		if patch.Catalog != nil {
			if err := validateCatalogSettings(patch.Catalog.Value); err != nil {
				return err
			}
			next.Catalog = patch.Catalog.Value
		}
		if patch.Health != nil {
			if err := validateHealthSettings(patch.Health.Value); err != nil {
				return err
			}
			next.Health = patch.Health.Value
		}
		if patch.Lifetimes != nil {
			if err := validateLifetimesSettings(patch.Lifetimes.Value); err != nil {
				return err
			}
			next.Lifetimes = patch.Lifetimes.Value
		}

		if patch.Observation != nil {
			policy := ObservationRetentionPolicy{
				Main:      time.Duration(next.Observation.MainTTLSec) * time.Second,
				Text:      time.Duration(next.Observation.DiagnosticTTLSec) * time.Second,
				MaxGroups: next.Observation.MaxGroups,
				Rollup5m:  time.Duration(next.Observation.Rollup5mTTLSec) * time.Second,
				Rollup1h:  time.Duration(next.Observation.Rollup1hTTLSec) * time.Second,
			}
			if err := saveObservationRetentionUpdate(ctx, tx, retention, policy, now); err != nil {
				return err
			}
		}

		if patch.Cleanup != nil || patch.Catalog != nil || patch.Health != nil || patch.Lifetimes != nil {
			encoded, err := json.Marshal(persistedSystemSettings{
				Cleanup:   next.Cleanup,
				Catalog:   next.Catalog,
				Health:    next.Health,
				Lifetimes: next.Lifetimes,
			})
			if err != nil {
				return dbError("encode system settings", err)
			}
			exists, err := tx.SystemSettings.Query().Where(systemsettings.IDEQ(1)).Exist(ctx)
			if err != nil {
				return dbError("check system settings record", err)
			}
			if !exists {
				if err := tx.SystemSettings.Create().SetID(1).SetConfig(encoded).Exec(ctx); err != nil {
					return dbError("create system settings", err)
				}
			} else {
				if err := tx.SystemSettings.UpdateOneID(1).SetConfig(encoded).Exec(ctx); err != nil {
					return dbError("update system settings", err)
				}
			}
		}

		updated, updatedRetention, err := readSystemSettingsWithRetention(ctx, tx)
		if err != nil {
			return err
		}
		result = SystemSettingsEdit{
			Item:           updated,
			Defaults:       DefaultSystemSettings(),
			Marks:          systemSettingsMarks(updated),
			RetentionState: retentionStateView(updatedRetention),
		}
		return nil
	})
	if err == nil && patch.Observation != nil {
		s.invalidateObservationCount()
	}
	return result, err
}

// CleanExpiredResponseBindings physically deletes all relay_response_bindings
// rows with expires_at <= now and returns the deleted row count.
func (s *Store) CleanExpiredResponseBindings(ctx context.Context, now time.Time) (int, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	if s.driver.Dialect() != dialect.SQLite {
		var deleted int
		err := s.maintainConfig(ctx, "clean expired response bindings", []string{responsebinding.Table}, func(tx transaction) error {
			n, err := tx.ResponseBinding.Delete().Where(responsebinding.ExpiresAtLTE(now)).Exec(ctx)
			if err != nil {
				return dbError("clean expired response bindings", err)
			}
			deleted = n
			return nil
		})
		return deleted, err
	}

	// SQLite may hold timestamps with legacy zone offsets; scan in batches and
	// compare parsed Go time values so SQLite and PostgreSQL behave identically.
	const batchSize = 512
	totalDeleted := 0
	var after int64
	for {
		var batchLen int
		var deleted int
		err := s.maintainConfig(ctx, "clean expired response bindings", []string{responsebinding.Table}, func(tx transaction) error {
			rows, err := tx.ResponseBinding.Query().
				Where(responsebinding.IDGT(after)).
				Order(responsebinding.ByID()).
				Limit(batchSize).
				Select(responsebinding.FieldID, responsebinding.FieldExpiresAt).
				All(ctx)
			if err != nil {
				return dbError("scan expired response bindings", err)
			}
			batchLen = len(rows)
			if batchLen == 0 {
				return nil
			}
			after = rows[batchLen-1].ID
			var ids []int64
			for _, row := range rows {
				if !row.ExpiresAt.After(now) {
					ids = append(ids, row.ID)
				}
			}
			if len(ids) == 0 {
				return nil
			}
			n, err := tx.ResponseBinding.Delete().Where(responsebinding.IDIn(ids...)).Exec(ctx)
			if err != nil {
				return dbError("delete expired response bindings", err)
			}
			deleted = n
			return nil
		})
		if err != nil {
			return totalDeleted, err
		}
		totalDeleted += deleted
		if batchLen < batchSize {
			return totalDeleted, nil
		}
	}
}

func adminTokenInactivatedAt(revokedAt, expiresAt *time.Time) (time.Time, bool) {
	var earliest time.Time
	has := false
	if revokedAt != nil && !revokedAt.IsZero() {
		earliest = revokedAt.UTC()
		has = true
	}
	if expiresAt != nil && !expiresAt.IsZero() {
		exp := expiresAt.UTC()
		if !has || exp.Before(earliest) {
			earliest = exp
			has = true
		}
	}
	return earliest, has
}

// CleanInactiveAdminTokens physically deletes all relay_admin_tokens rows whose
// inactivation timestamp (the earlier non-nil of revoked_at and expires_at) is
// at or before cutoff.
func (s *Store) CleanInactiveAdminTokens(ctx context.Context, cutoff time.Time) (int, error) {
	if cutoff.IsZero() {
		cutoff = time.Now().UTC()
	} else {
		cutoff = cutoff.UTC()
	}
	const batchSize = 512
	totalDeleted := 0
	var after int64
	for {
		var batchLen int
		var deleted int
		err := s.maintainConfig(ctx, "clean inactive administrator tokens", []string{admintoken.Table}, func(tx transaction) error {
			rows, err := tx.AdminToken.Query().
				Where(admintoken.IDGT(after)).
				Order(admintoken.ByID()).
				Limit(batchSize).
				Select(admintoken.FieldID, admintoken.FieldRevokedAt, admintoken.FieldExpiresAt).
				All(ctx)
			if err != nil {
				return dbError("scan inactive administrator tokens", err)
			}
			batchLen = len(rows)
			if batchLen == 0 {
				return nil
			}
			after = rows[batchLen-1].ID
			var ids []int64
			for _, row := range rows {
				if inactivatedAt, ok := adminTokenInactivatedAt(row.RevokedAt, row.ExpiresAt); ok && !inactivatedAt.After(cutoff) {
					ids = append(ids, row.ID)
				}
			}
			if len(ids) == 0 {
				return nil
			}
			n, err := tx.AdminToken.Delete().Where(admintoken.IDIn(ids...)).Exec(ctx)
			if err != nil {
				return dbError("delete inactive administrator tokens", err)
			}
			deleted = n
			return nil
		})
		if err != nil {
			return totalDeleted, err
		}
		totalDeleted += deleted
		if batchLen < batchSize {
			return totalDeleted, nil
		}
	}
}

func isCatalogOrphanFile(name, currentHash string) bool {
	if strings.HasPrefix(name, ".models-dev-") && strings.HasSuffix(name, ".tmp") {
		return true
	}
	if strings.HasPrefix(name, "models-dev-") && strings.HasSuffix(name, ".json") {
		return currentHash == "" || name != "models-dev-"+currentHash+".json"
	}
	return false
}

// CleanOrphanCatalogFiles removes orphan Models.dev temporary files and stale
// snapshots in the catalog directory that are older than minAge relative to now.
func (s *Store) CleanOrphanCatalogFiles(ctx context.Context, minAge time.Duration, now time.Time) (int, int64, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	s.directory.publish.Lock()
	defer s.directory.publish.Unlock()

	var currentHash string
	err := s.readConfig(ctx, func(tx transaction) error {
		row, err := tx.DirectorySnapshot.Get(ctx, modelsDev)
		if ent.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return dbError("read current model directory version", err)
		}
		currentHash = row.ContentHash
		return nil
	})
	if err != nil {
		return 0, 0, err
	}
	dir := s.directory.dir
	if dir == "" {
		return 0, 0, nil
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, errors.New("read catalog cache directory failed")
	}

	deletedFiles := 0
	var freedBytes int64
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !isCatalogOrphanFile(name, currentHash) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return deletedFiles, freedBytes, errors.New("inspect catalog cache file failed")
		}
		if minAge > 0 && now.Sub(info.ModTime()) < minAge {
			continue
		}
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return deletedFiles, freedBytes, errors.New("remove orphan catalog cache file failed")
		}
		deletedFiles++
		freedBytes += info.Size()
	}
	return deletedFiles, freedBytes, nil
}

type StorageOverview struct {
	DBEngine     string                `json:"db_engine"`
	SQLite       *SQLiteStorageStats   `json:"sqlite,omitempty"`
	Postgres     *PostgresStorageStats `json:"postgres,omitempty"`
	Tables       TableStorageStats     `json:"tables"`
	CatalogCache CatalogCacheStats     `json:"catalog_cache"`
}

type SQLiteStorageStats struct {
	FileBytes        int64  `json:"file_bytes"`
	PageSize         int64  `json:"page_size"`
	PageCount        int64  `json:"page_count"`
	FreelistPages    int64  `json:"freelist_pages"`
	ReclaimableBytes int64  `json:"reclaimable_bytes"`
	JournalMode      string `json:"journal_mode"`
	AutoVacuum       string `json:"auto_vacuum"`
}

type PostgresStorageStats struct {
	DatabaseBytes int64 `json:"database_bytes"`
}

type TableStorageStats struct {
	ObservationsTotal        int        `json:"observations_total"`
	ObservationsWithText     int        `json:"observations_with_text"`
	ObservationsOldestAt     *time.Time `json:"observations_oldest_at,omitempty"`
	AttemptObservationsTotal int        `json:"attempt_observations_total"`
	RollupRequestRows        int        `json:"rollup_request_rows"`
	RollupAttemptRows        int        `json:"rollup_attempt_rows"`
	RollupErrorRows          int        `json:"rollup_error_rows"`
	ResponseBindingsTotal    int        `json:"response_bindings_total"`
	ResponseBindingsExpired  int        `json:"response_bindings_expired"`
	AdminTokensTotal         int        `json:"admin_tokens_total"`
	AdminTokensInactive      int        `json:"admin_tokens_inactive"`
}

type CatalogCacheStats struct {
	FileCount          int        `json:"file_count"`
	TotalBytes         int64      `json:"total_bytes"`
	OrphanFileCount    int        `json:"orphan_file_count"`
	OrphanBytes        int64      `json:"orphan_bytes"`
	ModelsDevFetchedAt *time.Time `json:"models_dev_fetched_at,omitempty"`
}

type SQLiteCompactResult struct {
	BeforeBytes int64 `json:"before_bytes"`
	AfterBytes  int64 `json:"after_bytes"`
	FreedBytes  int64 `json:"freed_bytes"`
}

func queryScalarInt64(ctx context.Context, tx transaction, query string) (int64, error) {
	var rows entsql.Rows
	if err := tx.Query(ctx, query, []any{}, &rows); err != nil {
		return 0, err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return 0, err
		}
		return 0, nil
	}
	var value int64
	if err := rows.Scan(&value); err != nil {
		return 0, err
	}
	return value, rows.Close()
}

func queryScalarString(ctx context.Context, tx transaction, query string) (string, error) {
	var rows entsql.Rows
	if err := tx.Query(ctx, query, []any{}, &rows); err != nil {
		return "", err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return "", err
		}
		return "", nil
	}
	var value string
	if err := rows.Scan(&value); err != nil {
		return "", err
	}
	return value, rows.Close()
}

func sqliteAutoVacuumName(mode int64) string {
	switch mode {
	case 0:
		return "none"
	case 1:
		return "full"
	case 2:
		return "incremental"
	default:
		return strconv.FormatInt(mode, 10)
	}
}

// StorageOverview gathers database storage metrics, table counts, and local
// catalog cache statistics without exposing filesystem paths or DSNs.
func (s *Store) StorageOverview(ctx context.Context, now time.Time) (StorageOverview, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	overview := StorageOverview{DBEngine: s.Engine()}
	var currentHash string
	err := s.readConfig(ctx, func(tx transaction) error {
		obsTotal, err := tx.RequestObservation.Query().Count(ctx)
		if err != nil {
			return dbError("count observations", err)
		}
		obsWithText, err := tx.RequestObservation.Query().Where(requestobservation.DiagnosticTextNotNil()).Count(ctx)
		if err != nil {
			return dbError("count observations with diagnostic text", err)
		}
		oldestRows, err := tx.RequestObservation.Query().
			Order(requestobservation.ByStartedAt(entsql.OrderAsc())).
			Limit(1).
			Select(requestobservation.FieldStartedAt).
			All(ctx)
		if err != nil {
			return dbError("read oldest observation", err)
		}
		var oldestAt *time.Time
		if len(oldestRows) == 1 && !oldestRows[0].StartedAt.IsZero() {
			u := oldestRows[0].StartedAt.UTC()
			oldestAt = &u
		}
		attemptTotal, err := tx.AttemptObservation.Query().Count(ctx)
		if err != nil {
			return dbError("count attempt observations", err)
		}
		rollupReqRows, err := tx.ObservationRequestRollup.Query().Count(ctx)
		if err != nil {
			return dbError("count observation request rollups", err)
		}
		rollupAttRows, err := tx.ObservationAttemptRollup.Query().Count(ctx)
		if err != nil {
			return dbError("count observation attempt rollups", err)
		}
		rollupErrRows, err := tx.ObservationErrorRollup.Query().Count(ctx)
		if err != nil {
			return dbError("count observation error rollups", err)
		}

		respTotal, err := tx.ResponseBinding.Query().Count(ctx)
		if err != nil {
			return dbError("count response bindings", err)
		}
		var respExpired int
		if tx.Dialect() == dialect.SQLite {
			var after int64
			for {
				rows, err := tx.ResponseBinding.Query().
					Where(responsebinding.IDGT(after)).
					Order(responsebinding.ByID()).
					Limit(512).
					Select(responsebinding.FieldID, responsebinding.FieldExpiresAt).
					All(ctx)
				if err != nil {
					return dbError("count expired response bindings", err)
				}
				if len(rows) == 0 {
					break
				}
				after = rows[len(rows)-1].ID
				for _, row := range rows {
					if !row.ExpiresAt.After(now) {
						respExpired++
					}
				}
				if len(rows) < 512 {
					break
				}
			}
		} else {
			respExpired, err = tx.ResponseBinding.Query().Where(responsebinding.ExpiresAtLTE(now)).Count(ctx)
			if err != nil {
				return dbError("count expired response bindings", err)
			}
		}

		tokenTotal, err := tx.AdminToken.Query().Count(ctx)
		if err != nil {
			return dbError("count administrator tokens", err)
		}
		var tokenInactive int
		var tokenAfter int64
		for {
			rows, err := tx.AdminToken.Query().
				Where(admintoken.IDGT(tokenAfter)).
				Order(admintoken.ByID()).
				Limit(512).
				Select(admintoken.FieldID, admintoken.FieldRevokedAt, admintoken.FieldExpiresAt).
				All(ctx)
			if err != nil {
				return dbError("count inactive administrator tokens", err)
			}
			if len(rows) == 0 {
				break
			}
			tokenAfter = rows[len(rows)-1].ID
			for _, row := range rows {
				if row.RevokedAt != nil || (row.ExpiresAt != nil && !row.ExpiresAt.After(now)) {
					tokenInactive++
				}
			}
			if len(rows) < 512 {
				break
			}
		}

		overview.Tables = TableStorageStats{
			ObservationsTotal:        obsTotal,
			ObservationsWithText:     obsWithText,
			ObservationsOldestAt:     oldestAt,
			AttemptObservationsTotal: attemptTotal,
			RollupRequestRows:        rollupReqRows,
			RollupAttemptRows:        rollupAttRows,
			RollupErrorRows:          rollupErrRows,
			ResponseBindingsTotal:    respTotal,
			ResponseBindingsExpired:  respExpired,
			AdminTokensTotal:         tokenTotal,
			AdminTokensInactive:      tokenInactive,
		}

		snapshotRow, err := tx.DirectorySnapshot.Get(ctx, modelsDev)
		if err != nil && !ent.IsNotFound(err) {
			return dbError("read model directory metadata", err)
		}
		if snapshotRow != nil {
			currentHash = snapshotRow.ContentHash
			if !snapshotRow.FetchedAt.IsZero() {
				u := snapshotRow.FetchedAt.UTC()
				overview.CatalogCache.ModelsDevFetchedAt = &u
			}
		}

		if tx.Dialect() == dialect.SQLite {
			pageSize, err := queryScalarInt64(ctx, tx, "PRAGMA page_size")
			if err != nil {
				return dbError("read SQLite page_size", err)
			}
			pageCount, err := queryScalarInt64(ctx, tx, "PRAGMA page_count")
			if err != nil {
				return dbError("read SQLite page_count", err)
			}
			freelistPages, err := queryScalarInt64(ctx, tx, "PRAGMA freelist_count")
			if err != nil {
				return dbError("read SQLite freelist_count", err)
			}
			journalMode, err := queryScalarString(ctx, tx, "PRAGMA journal_mode")
			if err != nil {
				return dbError("read SQLite journal_mode", err)
			}
			autoVacuumMode, err := queryScalarInt64(ctx, tx, "PRAGMA auto_vacuum")
			if err != nil {
				return dbError("read SQLite auto_vacuum", err)
			}
			overview.SQLite = &SQLiteStorageStats{
				PageSize:         pageSize,
				PageCount:        pageCount,
				FreelistPages:    freelistPages,
				ReclaimableBytes: freelistPages * pageSize,
				JournalMode:      strings.ToLower(strings.TrimSpace(journalMode)),
				AutoVacuum:       sqliteAutoVacuumName(autoVacuumMode),
			}
		} else if tx.Dialect() == dialect.Postgres {
			dbBytes, err := queryScalarInt64(ctx, tx, "SELECT pg_catalog.pg_database_size(pg_catalog.current_database())")
			if err != nil {
				return dbError("read PostgreSQL database size", err)
			}
			overview.Postgres = &PostgresStorageStats{DatabaseBytes: dbBytes}
		}
		return nil
	})
	if err != nil {
		return StorageOverview{}, err
	}

	if overview.SQLite != nil && s.sqlitePath != "" {
		if info, err := os.Stat(s.sqlitePath); err == nil {
			overview.SQLite.FileBytes = info.Size()
		}
	}

	if dir := s.directory.dir; dir != "" {
		entries, err := os.ReadDir(dir)
		if err == nil {
			for _, entry := range entries {
				if entry.IsDir() {
					continue
				}
				info, err := entry.Info()
				if err != nil {
					continue
				}
				size := info.Size()
				overview.CatalogCache.FileCount++
				overview.CatalogCache.TotalBytes += size
				if isCatalogOrphanFile(entry.Name(), currentHash) {
					overview.CatalogCache.OrphanFileCount++
					overview.CatalogCache.OrphanBytes += size
				}
			}
		}
	}

	return overview, nil
}

// CompactSQLite runs SQLite VACUUM serially and returns file size measurements
// before and after compaction.
func (s *Store) CompactSQLite(ctx context.Context) (SQLiteCompactResult, error) {
	if s.readOnly {
		return SQLiteCompactResult{}, ErrDatabaseReadOnly
	}
	if s.driver.Dialect() != dialect.SQLite {
		return SQLiteCompactResult{}, ErrCompactUnsupported
	}
	if !s.compactMu.TryLock() {
		return SQLiteCompactResult{}, ErrCompactInProgress
	}
	defer s.compactMu.Unlock()

	if err := s.readConfig(ctx, func(tx transaction) error { return nil }); err != nil {
		return SQLiteCompactResult{}, err
	}
	beforeInfo, err := os.Stat(s.sqlitePath)
	if err != nil {
		return SQLiteCompactResult{}, dbError("inspect SQLite database before compact", err)
	}
	beforeBytes := beforeInfo.Size()

	if _, err := s.driver.DB().ExecContext(ctx, "VACUUM"); err != nil {
		return SQLiteCompactResult{}, dbError("compact SQLite database", err)
	}
	afterInfo, err := os.Stat(s.sqlitePath)
	if err != nil {
		return SQLiteCompactResult{}, dbError("inspect SQLite database after compact", err)
	}
	afterBytes := afterInfo.Size()
	freedBytes := beforeBytes - afterBytes
	if freedBytes < 0 {
		freedBytes = 0
	}
	return SQLiteCompactResult{
		BeforeBytes: beforeBytes,
		AfterBytes:  afterBytes,
		FreedBytes:  freedBytes,
	}, nil
}
