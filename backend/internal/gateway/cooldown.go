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
	until     time.Time
	transport [sha256.Size]byte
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
	encoded, _ := json.Marshal([]any{connection.BaseURL, connection.Endpoints[endpoint], selected.credential.Authentication[native], selected.credential.Material})
	return sha256.Sum256(encoded)
}

func (r *Runtime) noteUpstreamOutcome(selected target, op operation, model string, status int) {
	settings := selected.upstream.RuntimeSettings
	if model == "" || settings.CooldownMilliseconds == 0 || (status == 0 && !settings.CooldownTransportFailure) ||
		(status != 0 && !slices.Contains(settings.CooldownStatuses, status)) {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	current, ok := r.currentTargets[selected.credential.ID]
	transport := transportIdentity(selected, op.native, op.endpoint)
	if !ok || !reflect.DeepEqual(settings, current.upstream.RuntimeSettings) || transport != transportIdentity(current, op.native, op.endpoint) {
		return
	}
	key := securityKey(selected, op, model)
	until := time.Now().Add(time.Duration(settings.CooldownMilliseconds) * time.Millisecond)
	if r.cooldowns[key].until.Before(until) {
		if len(r.cooldowns) < 32768 || r.cooling(key) {
			r.cooldowns[key] = cooldownState{until: until, transport: transport}
		}
	}
}
