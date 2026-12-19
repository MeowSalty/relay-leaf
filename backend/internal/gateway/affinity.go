package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/sessionkey"
	"sync"
	"time"
)

const affinityTTL = 30 * time.Minute
const maxAffinityEntries = 16384

type affinityRecord struct {
	upstream, credential int64
	wire                 string
	expires              time.Time
}

type affinityGuard struct {
	key    [sha256.Size]byte
	active bool
	unlock func()
	logger *slog.Logger
}

func resolveSession(req *http.Request, query url.Values, body func() ([]byte, error), routing database.Routing) sessionkey.Fact {
	sources := routing.SessionSources
	if len(sources) == 0 && routing.SessionHeader != "" {
		sources = []sessionkey.Source{{ID: http.CanonicalHeaderKey(routing.SessionHeader), Name: routing.SessionHeader, Kind: sessionkey.Header}}
	}
	return sessionkey.Resolve(sources, sessionkey.Input{Headers: req.Header, Query: query, Body: body})
}

func (r *Runtime) lockAffinity(session sessionkey.Fact, callerID int64, op operation, model string, valid bool) affinityGuard {
	if !valid || session.State != sessionkey.Available {
		return affinityGuard{}
	}
	operation := op.endpoint.Operation
	if operation == database.OperationStreamGenerateContent {
		operation = database.OperationGenerate
	}
	encoded, _ := json.Marshal([]any{callerID, session.Namespace, session.Value, op.native, operation, model})
	key := sha256.Sum256(encoded)
	lock := &r.affinityLocks[key[0]]
	lock.Lock()
	return affinityGuard{key: key, active: true, unlock: sync.OnceFunc(lock.Unlock)}
}

func (r *Runtime) selectWithAffinity(guard affinityGuard, candidates []candidateModel, routing database.Routing, native ...database.NativeInterface) (candidateModel, bool) {
	if len(candidates) > 1 && routing.Selection == "" {
		return candidateModel{}, false
	}
	candidates = participatingCandidates(candidates, routing)
	var nat database.NativeInterface
	if len(native) > 0 {
		nat = native[0]
	}
	now := time.Now().UTC()
	if routing.DynamicTiering && r.dynamicHealth != nil {
		candidates = filterHealthyCandidates(candidates, nat, r.dynamicHealth, now)
	}
	if selected, found := r.preferred(guard, candidates); found {
		logger := guard.logger
		if logger == nil {
			logger = r.gatewayLogger()
		}
		if logger.Enabled(context.Background(), slog.LevelDebug) {
			logger.Debug("gateway.affinity.selected",
				"upstream_id", selected.upstream.ID,
				"credential_id", selected.credential.ID,
				"wire_model", selected.wire,
			)
		}
		return selected, true
	}
	if routing.DynamicTiering && r.dynamicHealth != nil {
		return selectCandidateDynamic(candidates, routing, nat, r.dynamicHealth, now)
	}
	return selectCandidate(candidates, routing)
}

func (r *Runtime) preferred(guard affinityGuard, candidates []candidateModel) (candidateModel, bool) {
	if guard.unlock == nil {
		return candidateModel{}, false
	}
	r.mu.Lock()
	record, exists := r.affinity[guard.key]
	r.mu.Unlock()
	if !exists || !time.Now().Before(record.expires) {
		return candidateModel{}, false
	}
	for _, candidate := range candidates {
		if candidate.upstream.ID == record.upstream && candidate.credential.ID == record.credential && candidate.wire == record.wire {
			return candidate, true
		}
	}
	return candidateModel{}, false
}

func (r *Runtime) rememberAffinity(guard affinityGuard, selected candidateModel) {
	if !guard.active {
		return
	}
	if guard.unlock != nil {
		defer guard.unlock()
	}
	now := time.Now()
	tableFull := false
	r.mu.Lock()
	if _, exists := r.affinity[guard.key]; !exists && len(r.affinity) >= maxAffinityEntries {
		for key, record := range r.affinity {
			if !now.Before(record.expires) {
				delete(r.affinity, key)
			}
		}
		if len(r.affinity) >= maxAffinityEntries {
			tableFull = true
		}
	}
	if !tableFull {
		ttl := time.Duration(r.SystemSettings().Lifetimes.SoftAffinityTTLSec) * time.Second
		if ttl <= 0 {
			ttl = affinityTTL
		}
		r.affinity[guard.key] = affinityRecord{selected.upstream.ID, selected.credential.ID, selected.wire, now.Add(ttl)}
	}
	r.mu.Unlock()

	if tableFull {
		if emit, suppressed := r.throttler.Allow("affinity_table_full", now); emit {
			r.gatewayLogger().Warn("gateway.affinity.capacity_exceeded",
				"upstream_id", selected.upstream.ID,
				"credential_id", selected.credential.ID,
				"capacity", maxAffinityEntries,
				"suppressed_count", suppressed,
			)
		}
	}
}

func (r *Runtime) pruneAffinityLocked(now time.Time) {
	for key, record := range r.affinity {
		if !now.Before(record.expires) {
			delete(r.affinity, key)
		}
	}
}
