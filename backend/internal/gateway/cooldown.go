package gateway

import (
	"crypto/sha256"
	"encoding/json"
	"reflect"
	"relay-leaf/backend/internal/database"
	"slices"
	"time"
)

type cooldownKey struct {
	credential int64
	native     database.NativeInterface
	endpoint   database.NativeEndpoint
	model      string
}

type cooldownState struct {
	until         time.Time
	transport     [sha256.Size]byte
	upstreamID    int64
	trigger       string
	triggerStatus int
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
	return cooldownKey{selected.credential.ID, op.native, op.endpoint, model}
}

func (r *Runtime) hasCapacity(id database.Restriction) bool {
	return r.limits[id] == 0 || r.occupied[id] < r.limits[id]
}

func (r *Runtime) cooling(key cooldownKey) bool {
	value, exists := r.cooldowns[key]
	if exists && !time.Now().Before(value.until) {
		delete(r.cooldowns, key)
		return false
	}
	return exists
}

func transportIdentity(selected target, native database.NativeInterface, endpoint database.NativeEndpoint) [sha256.Size]byte {
	connection := selected.upstream.Connections[native]
	proxySig := proxySignature(selected.proxy)
	encoded, _ := json.Marshal([]any{connection.BaseURL, connection.Endpoints[endpoint], selected.credential.Authentication[native], selected.credential.Material, proxySig[:]})
	return sha256.Sum256(encoded)
}

func (r *Runtime) noteUpstreamOutcome(selected target, op operation, model string, status int) {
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
	until := now.Add(time.Duration(settings.CooldownMilliseconds) * time.Millisecond)
	activated := false
	tableFull := false
	if r.cooldowns[key].until.Before(until) {
		if len(r.cooldowns) < 32768 || r.cooling(key) {
			r.cooldowns[key] = cooldownState{
				until:         until,
				transport:     transport,
				upstreamID:    selected.upstream.ID,
				trigger:       cooldownTrigger(status),
				triggerStatus: status,
			}
			activated = true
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
			"cooldown_ms", settings.CooldownMilliseconds,
		)
	} else if tableFull {
		if emit, suppressed := r.throttler.Allow("cooldown_table_full", now); emit {
			r.gatewayLogger().Warn("gateway.cooldown.capacity_exceeded",
				"upstream_id", selected.upstream.ID,
				"credential_id", selected.credential.ID,
				"capacity", 32768,
				"suppressed_count", suppressed,
			)
		}
	}
}
