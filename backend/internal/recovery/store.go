// Package recovery retains bounded, optional, in-process policy memory for
// explicitly enabled active attachments.
package recovery

import (
	"bytes"
	"encoding/json"
	"hash/maphash"
	"sync"
	"time"
)

const (
	MaxRecordBytes = 4096
	maxStoreBytes  = 4 << 20
	maxRecords     = 2048
	defaultTTL     = 30 * time.Minute
)

type Attachment struct {
	OwnerKind         string
	OwnerID, PolicyID int64
}

type Stage struct {
	attachment Attachment
	generation uint64
}

type Target struct {
	UpstreamID, CredentialID int64
	Native, Version          string
	Model, ModelState        string
	Context                  string
}

type Scope struct {
	CallerID                   int64
	Source, Session, Operation string
	Target                     *Target
}

type key struct {
	stage                      Stage
	caller                     int64
	source, session, operation string
	targeted                   bool
	target                     Target
}

type Snapshot struct {
	Data    json.RawMessage
	key     key
	version uint64
	absent  bool
}

// Compatible checks a memory scope against the final facts. A successful
// snapshot remains usable during the current accepted processing window.
func (s Snapshot) Compatible(scope Scope) bool {
	current, ok := scopeKey(s.key.stage, scope)
	return ok && current == s.key
}

type Proposal struct {
	Snapshot        Snapshot
	Attempt         string
	Evidence        string
	RequireDelivery bool
	Data            json.RawMessage
	Forget          bool
}

type Evidence struct {
	Attempt          string
	Written          bool
	OriginalMatched  bool
	DeliveryComplete bool
}

type record struct {
	data    json.RawMessage
	version uint64
	expires time.Time
}

type liveStage struct {
	stage   Stage
	content string
}

type Store struct {
	mu      sync.Mutex
	active  map[Attachment]liveStage
	entries map[key]record
	serial  uint64
	bytes   int
	ttl     time.Duration
	epochs  [256]uint64
	seed    maphash.Seed
}

func New() *Store {
	return &Store{
		active: make(map[Attachment]liveStage), entries: make(map[key]record), ttl: defaultTTL, seed: maphash.MakeSeed(),
	}
}

// SetTTL updates the TTL applied to newly adopted recovery memory records.
func (s *Store) SetTTL(d time.Duration) {
	if s == nil || d <= 0 {
		return
	}
	s.mu.Lock()
	s.ttl = d
	s.mu.Unlock()
}

// Stats returns live entry count, total payload bytes, and capacity limits.
func (s *Store) Stats() (entries, totalBytes, maxEntries, maxBytes int) {
	if s == nil {
		return 0, 0, maxRecords, maxStoreBytes
	}
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, entry := range s.entries {
		if !entry.expires.After(now) {
			s.remove(k)
		}
	}
	return len(s.entries), s.bytes, maxRecords, maxStoreBytes
}

// Prune removes expired recovery memory entries as of now.
func (s *Store) Prune(now time.Time) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, entry := range s.entries {
		if !entry.expires.After(now) {
			s.remove(k)
		}
	}
}

// Activate takes the complete set of effectively active enabled attachments.
// A content change or effective removal ends the old use stage.
func (s *Store) Activate(enabled map[Attachment]string) map[Attachment]Stage {
	s.mu.Lock()
	defer s.mu.Unlock()
	current := make(map[Attachment]liveStage, len(enabled))
	result := make(map[Attachment]Stage, len(enabled))
	for attachment, content := range enabled {
		if attachment.OwnerID <= 0 || attachment.PolicyID <= 0 || content == "" {
			continue
		}
		stage := s.active[attachment]
		if stage.content != content {
			stage = liveStage{Stage{attachment, s.bump()}, content}
		}
		current[attachment] = stage
		result[attachment] = stage.stage
	}
	s.active = current
	for k := range s.entries {
		if current[k.stage.attachment].stage != k.stage {
			s.remove(k)
		}
	}
	return result
}

func (s *Store) Read(stage Stage, scope Scope, now time.Time) Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	k, valid := scopeKey(stage, scope)
	if !valid || !s.current(stage) {
		return Snapshot{}
	}
	if old, exists := s.entries[k]; exists {
		if old.expires.After(now) {
			return Snapshot{Data: bytes.Clone(old.data), key: k, version: old.version}
		}
		s.remove(k)
	}
	return Snapshot{key: k, version: s.epochs[s.shard(k)], absent: true}
}

// Adopt commits a previously based update only after its own attempt supplies
// the requested evidence. An ordinary miss or stale proposal is optional.
func (s *Store) Adopt(proposal Proposal, evidence Evidence, now time.Time) bool {
	if !proposal.Forget {
		if proposal.Attempt == "" || proposal.Attempt != evidence.Attempt || !evidence.Written ||
			(proposal.RequireDelivery && !evidence.DeliveryComplete) ||
			(proposal.Evidence == "original" && !evidence.OriginalMatched) ||
			(proposal.Evidence != "original" && proposal.Evidence != "written") ||
			len(proposal.Data) > MaxRecordBytes || !json.Valid(proposal.Data) {
			return false
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	baseline := proposal.Snapshot
	k := baseline.key
	if !s.current(k.stage) {
		return false
	}
	previous, exists := s.entries[k]
	if exists && !previous.expires.After(now) {
		s.remove(k)
		exists = false
	}
	if baseline.absent {
		if exists || s.epochs[s.shard(k)] != baseline.version {
			return false
		}
	} else if !exists || previous.version != baseline.version {
		return false
	}
	if proposal.Forget {
		if exists {
			s.remove(k)
		}
		return exists
	}

	if s.bytes-len(previous.data)+len(proposal.Data) > maxStoreBytes || (!exists && len(s.entries) >= maxRecords) {
		for candidate, entry := range s.entries {
			if !entry.expires.After(now) {
				s.remove(candidate)
			}
		}
		// Reclaim other optional entries only as needed before giving up.
		for candidate := range s.entries {
			if s.bytes-len(previous.data)+len(proposal.Data) <= maxStoreBytes && (exists || len(s.entries) < maxRecords) {
				break
			}
			if candidate != k {
				s.remove(candidate)
			}
		}
	}

	ttl := s.ttl
	if ttl <= 0 {
		ttl = defaultTTL
	}
	version := s.bump()
	s.epochs[s.shard(k)] = version
	s.bytes += len(proposal.Data) - len(previous.data)
	s.entries[k] = record{data: bytes.Clone(proposal.Data), version: version, expires: now.Add(ttl)}
	return true
}

func scopeKey(stage Stage, scope Scope) (key, bool) {
	if stage.generation == 0 || scope.CallerID <= 0 || !bounded(scope.Source, 256) ||
		!bounded(scope.Session, 512) || !bounded(scope.Operation, 128) {
		return key{}, false
	}
	result := key{stage: stage, caller: scope.CallerID, source: scope.Source, session: scope.Session, operation: scope.Operation}
	if target := scope.Target; target != nil {
		if stage.attachment.OwnerKind == "entry" || stage.attachment.OwnerKind == "request_profile" ||
			target.UpstreamID <= 0 || target.CredentialID <= 0 || !bounded(target.Native, 48) || !bounded(target.Version, 48) ||
			!bounded(target.Context, 256) || len(target.Model) > 1024 ||
			(target.ModelState != "known" && target.ModelState != "not_applicable") ||
			(target.ModelState == "known" && target.Model == "") {
			return key{}, false
		}
		result.targeted, result.target = true, *target
	}
	return result, true
}

func bounded(value string, max int) bool { return value != "" && len(value) <= max }

func (s *Store) current(stage Stage) bool {
	return stage.generation != 0 && s.active[stage.attachment].stage == stage
}

func (s *Store) remove(k key) {
	s.bytes -= len(s.entries[k].data)
	delete(s.entries, k)
	s.epochs[s.shard(k)] = s.bump()
}

func (s *Store) shard(k key) uint64 { return maphash.Comparable(s.seed, k) % uint64(len(s.epochs)) }

func (s *Store) bump() uint64 {
	s.serial++
	return s.serial
}
