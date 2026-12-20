package gateway

import (
	"crypto/sha256"
	"encoding/json"
	"reflect"
	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/policy"
	"slices"
	"time"
)

const (
	CooldownKindCooldown = "cooldown"
	CooldownKindSuspend  = "suspend"

	CooldownScopeTarget     = "target"
	CooldownScopeCredential = "credential"
	CooldownScopeUpstream   = "upstream"

	maxCooldownCapacity  = 32768
	maxEscalatedCooldown = 10 * time.Minute
	maxPolicyCooldownMs  = 3600000
	failureStreakTTL     = time.Hour
)

type failureStreak struct {
	level     int
	updatedAt time.Time
}

type cooldownKey struct {
	scope      string
	upstream   int64
	credential int64
	native     database.NativeInterface
	endpoint   database.NativeEndpoint
	model      string
}

type cooldownState struct {
	kind          string
	until         time.Time
	transport     [sha256.Size]byte
	materialHash  [sha256.Size]byte
	upstreamID    int64
	trigger       string
	reason        string
	triggerStatus int
	level         int
}

func cooldownTrigger(status int) string {
	switch {
	case status == 0:
		return "transport_failure"
	case status == 429:
		return "status_429"
	case status >= 400 && status < 500:
		return "status_4xx"
	default:
		return "status_5xx"
	}
}

func securityKey(selected target, op operation, model string) cooldownKey {
	return cooldownKey{
		scope:      CooldownScopeTarget,
		credential: selected.credential.ID,
		native:     op.native,
		endpoint:   op.endpoint,
		model:      model,
	}
}

func credentialCooldownKey(credentialID int64) cooldownKey {
	return cooldownKey{
		scope:      CooldownScopeCredential,
		credential: credentialID,
	}
}

func upstreamCooldownKey(upstreamID int64) cooldownKey {
	return cooldownKey{
		scope:    CooldownScopeUpstream,
		upstream: upstreamID,
	}
}

func (r *Runtime) hasCapacity(id database.Restriction) bool {
	return r.limits[id] == 0 || r.occupied[id] < r.limits[id]
}

func (r *Runtime) isEntryActiveLocked(key cooldownKey, now time.Time) (cooldownState, bool) {
	value, exists := r.cooldowns[key]
	if !exists {
		return cooldownState{}, false
	}
	if value.kind == CooldownKindSuspend && value.until.IsZero() {
		return value, true
	}
	if !now.Before(value.until) {
		delete(r.cooldowns, key)
		return cooldownState{}, false
	}
	return value, true
}

func (r *Runtime) cooling(key cooldownKey) bool {
	_, active := r.isEntryActiveLocked(key, time.Now())
	return active
}

func (r *Runtime) targetBlockedLocked(selected target, op operation, model string, now time.Time) (blocked bool, suspended bool) {
	keys := [3]cooldownKey{
		securityKey(selected, op, model),
		credentialCooldownKey(selected.credential.ID),
		upstreamCooldownKey(selected.upstream.ID),
	}
	for _, k := range keys {
		if st, ok := r.isEntryActiveLocked(k, now); ok {
			blocked = true
			if st.kind == CooldownKindSuspend {
				suspended = true
			}
		}
	}
	return blocked, suspended
}

func (r *Runtime) targetBlockStatus(selected target, op operation, model string) (cooldown bool, suspended bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	keys := [3]cooldownKey{
		securityKey(selected, op, model),
		credentialCooldownKey(selected.credential.ID),
		upstreamCooldownKey(selected.upstream.ID),
	}
	for _, k := range keys {
		if st, ok := r.isEntryActiveLocked(k, now); ok {
			if st.kind == CooldownKindSuspend {
				suspended = true
			} else {
				cooldown = true
			}
		}
	}
	return cooldown, suspended
}

func (r *Runtime) targetBlockRemaining(selected target, op operation, model string, now time.Time) (remaining time.Duration, suspended bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	keys := [3]cooldownKey{
		securityKey(selected, op, model),
		credentialCooldownKey(selected.credential.ID),
		upstreamCooldownKey(selected.upstream.ID),
	}
	for _, k := range keys {
		if st, ok := r.isEntryActiveLocked(k, now); ok {
			if st.kind == CooldownKindSuspend {
				suspended = true
			}
			if !st.until.IsZero() && st.until.After(now) {
				if rem := st.until.Sub(now); rem > remaining {
					remaining = rem
				}
			}
		}
	}
	return remaining, suspended
}

func (r *Runtime) isSuspended(selected target, op operation, model string) bool {
	_, suspended := r.targetBlockStatus(selected, op, model)
	return suspended
}

func transportIdentity(selected target, native database.NativeInterface, endpoint database.NativeEndpoint) [sha256.Size]byte {
	connection := selected.upstream.Connections[native]
	proxySig := proxySignature(selected.proxy)
	encoded, _ := json.Marshal([]any{connection.BaseURL, connection.Endpoints[endpoint], selected.credential.Authentication[native], selected.credential.Material, proxySig[:]})
	return sha256.Sum256(encoded)
}

func credentialMaterialHash(cred database.ExecutionCredential) [sha256.Size]byte {
	encoded, _ := json.Marshal([]any{cred.Material, cred.Authentication})
	return sha256.Sum256(encoded)
}

func isTransientCooldownStatus(status int) bool {
	return status == 0 || status == 429 || status >= 500
}

func escalatedDuration(base, maxCap time.Duration, level int) time.Duration {
	if level < 1 {
		level = 1
	}
	if maxCap <= 0 {
		maxCap = maxEscalatedCooldown
	}
	capDur := max(base, maxCap)
	shift := min(level-1, 10)
	dur := base << shift
	if dur <= 0 || dur > capDur {
		return capDur
	}
	return dur
}

func (r *Runtime) pruneCooldownsLocked(now time.Time) {
	for key := range r.cooldowns {
		r.isEntryActiveLocked(key, now)
	}
	maxCap := time.Duration(r.SystemSettings().Health.CooldownMaxEscalationSec) * time.Second
	streakTTL := max(failureStreakTTL, maxCap)
	for key, streak := range r.failureStreaks {
		expired := now.Sub(streak.updatedAt) > streakTTL
		removed := key.credential > 0 && r.currentTargets != nil
		if removed {
			_, exists := r.currentTargets[key.credential]
			removed = !exists
		}
		if expired || (removed && !r.cooling(key)) {
			delete(r.failureStreaks, key)
		}
	}
}

func (r *Runtime) noteUpstreamOutcome(selected target, op operation, model string, status int) {
	if status >= 200 && status < 300 {
		if model != "" {
			key := securityKey(selected, op, model)
			r.mu.Lock()
			delete(r.failureStreaks, key)
			r.mu.Unlock()
		}
		return
	}

	healthCfg := r.SystemSettings().Health
	// Fatal / persistent errors that trigger runtime auto-isolation (suspend).
	switch status {
	case 401, 403:
		if healthCfg.AutoSuspendAuthFailure {
			r.installSuspend(selected, op, model, CooldownScopeCredential, "auth_failure", "auth_failure", status)
			return
		}
	case 402:
		if healthCfg.AutoSuspendInsufficientBalance {
			r.installSuspend(selected, op, model, CooldownScopeCredential, "insufficient_balance", "insufficient_balance", status)
			return
		}
	}

	settings := selected.upstream.RuntimeSettings
	if model == "" || settings.CooldownMilliseconds == 0 || (status == 0 && !settings.CooldownTransportFailure) ||
		(status != 0 && !slices.Contains(settings.CooldownStatuses, status)) {
		return
	}
	r.mu.Lock()
	current, ok := r.currentTargets[selected.credential.ID]
	transport := transportIdentity(selected, op.native, op.endpoint)
	if !ok || !reflect.DeepEqual(settings, current.upstream.RuntimeSettings) || transport != transportIdentity(current, op.native, op.endpoint) {
		r.mu.Unlock()
		return
	}
	key := securityKey(selected, op, model)
	now := time.Now()
	level := 1
	if isTransientCooldownStatus(status) {
		level = r.failureStreaks[key].level + 1
		r.failureStreaks[key] = failureStreak{level: level, updatedAt: now}
	}
	base := time.Duration(settings.CooldownMilliseconds) * time.Millisecond
	maxCap := time.Duration(healthCfg.CooldownMaxEscalationSec) * time.Second
	dur := escalatedDuration(base, maxCap, level)
	until := now.Add(dur)
	activated := false
	tableFull := false
	existing, hasExisting := r.isEntryActiveLocked(key, now)
	if !hasExisting || (existing.kind != CooldownKindSuspend && existing.until.Before(until)) {
		if len(r.cooldowns) < maxCooldownCapacity || hasExisting {
			r.cooldowns[key] = cooldownState{
				kind:          CooldownKindCooldown,
				until:         until,
				transport:     transport,
				upstreamID:    selected.upstream.ID,
				trigger:       cooldownTrigger(status),
				triggerStatus: status,
				level:         level,
			}
			activated = true
			r.notifyCapacityWaitersLocked()
		} else {
			tableFull = true
		}
	}
	r.mu.Unlock()

	if activated {
		r.gatewayLogger().Warn("gateway.cooldown.activated",
			"upstream_id", selected.upstream.ID,
			"credential_id", selected.credential.ID,
			"native", string(op.native),
			"operation", string(op.endpoint.Operation),
			"wire_model", model,
			"trigger_status", status,
			"level", level,
			"cooldown_ms", dur.Milliseconds(),
		)
	} else if tableFull {
		if emit, suppressed := r.throttler.Allow("cooldown_table_full", now); emit {
			r.gatewayLogger().Warn("gateway.cooldown.capacity_exceeded",
				"upstream_id", selected.upstream.ID,
				"credential_id", selected.credential.ID,
				"capacity", maxCooldownCapacity,
				"suppressed_count", suppressed,
			)
		}
	}
}

func (r *Runtime) noteUpstreamErrorCode(selected target, op operation, model string, status int, errorCode string) {
	if errorCode == "" {
		return
	}
	healthCfg := r.SystemSettings().Health
	switch errorCode {
	case "insufficient_quota", "billing_hard_limit_reached":
		if healthCfg.AutoSuspendInsufficientBalance {
			r.installSuspend(selected, op, model, CooldownScopeCredential, "insufficient_balance", errorCode, status)
		}
	case "model_not_found":
		if healthCfg.AutoSuspendModelNotFound && status == 404 && model != "" {
			r.installSuspend(selected, op, model, CooldownScopeTarget, "model_not_found", "model_not_found", status)
		}
	}
}

func (r *Runtime) installSuspend(selected target, op operation, model, scope, trigger, reason string, status int) bool {
	r.mu.Lock()
	current, ok := r.currentTargets[selected.credential.ID]
	if !ok || current.upstream.ID != selected.upstream.ID {
		r.mu.Unlock()
		return false
	}
	var key cooldownKey
	var state cooldownState
	switch scope {
	case CooldownScopeUpstream:
		key = upstreamCooldownKey(selected.upstream.ID)
		state = cooldownState{
			kind:          CooldownKindSuspend,
			upstreamID:    selected.upstream.ID,
			trigger:       trigger,
			reason:        reason,
			triggerStatus: status,
		}
	case CooldownScopeCredential:
		key = credentialCooldownKey(selected.credential.ID)
		state = cooldownState{
			kind:          CooldownKindSuspend,
			materialHash:  credentialMaterialHash(current.credential),
			upstreamID:    selected.upstream.ID,
			trigger:       trigger,
			reason:        reason,
			triggerStatus: status,
		}
	case CooldownScopeTarget:
		if model == "" {
			r.mu.Unlock()
			return false
		}
		key = securityKey(selected, op, model)
		state = cooldownState{
			kind:          CooldownKindSuspend,
			transport:     transportIdentity(current, op.native, op.endpoint),
			upstreamID:    selected.upstream.ID,
			trigger:       trigger,
			reason:        reason,
			triggerStatus: status,
		}
	default:
		r.mu.Unlock()
		return false
	}

	now := time.Now()
	_, hasExisting := r.isEntryActiveLocked(key, now)
	if len(r.cooldowns) >= maxCooldownCapacity && !hasExisting {
		r.mu.Unlock()
		return false
	}
	r.cooldowns[key] = state
	r.notifyCapacityWaitersLocked()
	r.mu.Unlock()

	r.gatewayLogger().Warn("gateway.isolation.suspended",
		"scope", scope,
		"upstream_id", selected.upstream.ID,
		"credential_id", selected.credential.ID,
		"wire_model", model,
		"trigger", trigger,
		"reason", reason,
		"trigger_status", status,
	)
	return true
}

func (r *Runtime) installPolicyIsolation(selected target, op operation, model string, action *policy.IsolateAction) bool {
	if action == nil {
		return false
	}
	if action.Mode == CooldownKindSuspend {
		return r.installSuspend(selected, op, model, action.Scope, "policy_isolate", action.Reason, 0)
	}
	if action.Mode != CooldownKindCooldown || action.DurationMs <= 0 {
		return false
	}
	durMs := min(action.DurationMs, int64(maxPolicyCooldownMs))

	r.mu.Lock()
	current, ok := r.currentTargets[selected.credential.ID]
	if !ok || current.upstream.ID != selected.upstream.ID {
		r.mu.Unlock()
		return false
	}
	var key cooldownKey
	var state cooldownState
	now := time.Now()
	until := now.Add(time.Duration(durMs) * time.Millisecond)
	switch action.Scope {
	case CooldownScopeUpstream:
		key = upstreamCooldownKey(selected.upstream.ID)
		state = cooldownState{
			kind:       CooldownKindCooldown,
			until:      until,
			upstreamID: selected.upstream.ID,
			trigger:    "policy_isolate",
			reason:     action.Reason,
		}
	case CooldownScopeCredential:
		key = credentialCooldownKey(selected.credential.ID)
		state = cooldownState{
			kind:         CooldownKindCooldown,
			until:        until,
			materialHash: credentialMaterialHash(current.credential),
			upstreamID:   selected.upstream.ID,
			trigger:      "policy_isolate",
			reason:       action.Reason,
		}
	case CooldownScopeTarget:
		if model == "" {
			r.mu.Unlock()
			return false
		}
		key = securityKey(selected, op, model)
		state = cooldownState{
			kind:       CooldownKindCooldown,
			until:      until,
			transport:  transportIdentity(current, op.native, op.endpoint),
			upstreamID: selected.upstream.ID,
			trigger:    "policy_isolate",
			reason:     action.Reason,
		}
	default:
		r.mu.Unlock()
		return false
	}
	existing, hasExisting := r.isEntryActiveLocked(key, now)
	if hasExisting && existing.kind == CooldownKindSuspend {
		// Do not downgrade an active suspend to a temporary cooldown.
		r.mu.Unlock()
		return false
	}
	if len(r.cooldowns) >= maxCooldownCapacity && !hasExisting {
		r.mu.Unlock()
		return false
	}
	if !hasExisting || existing.until.Before(until) {
		r.cooldowns[key] = state
		r.notifyCapacityWaitersLocked()
	}
	r.mu.Unlock()

	r.gatewayLogger().Warn("gateway.isolation.cooldown",
		"scope", action.Scope,
		"upstream_id", selected.upstream.ID,
		"credential_id", selected.credential.ID,
		"wire_model", model,
		"trigger", "policy_isolate",
		"reason", action.Reason,
		"cooldown_ms", durMs,
	)
	return true
}
