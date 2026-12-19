package recovery

import (
	"encoding/json"
	"testing"
	"time"
)

func TestStoreSetTTLStatsAndPrune(t *testing.T) {
	s := New()
	a := Attachment{OwnerKind: "request_profile", OwnerID: 1, PolicyID: 2}
	stage := s.Activate(map[Attachment]string{a: "rev-1"})[a]

	now := time.Now()
	scope := Scope{CallerID: 1, Source: "header", Session: "s1", Operation: "openai/responses"}

	// Configure a short TTL and adopt a record.
	s.SetTTL(2 * time.Minute)
	snap := s.Read(stage, scope, now)
	payload := json.RawMessage(`{"ok":true}`)
	if !s.Adopt(Proposal{Snapshot: snap, Attempt: "a1", Evidence: "written", Data: payload}, Evidence{Attempt: "a1", Written: true}, now) {
		t.Fatal("expected Adopt to succeed")
	}

	entries, totalBytes, maxEntries, maxBytes := s.Stats()
	if entries != 1 || totalBytes != len(payload) || maxEntries != maxRecords || maxBytes != maxStoreBytes {
		t.Fatalf("unexpected stats: entries=%d bytes=%d maxEntries=%d maxBytes=%d", entries, totalBytes, maxEntries, maxBytes)
	}

	// Still valid before custom TTL expires.
	if got := s.Read(stage, scope, now.Add(time.Minute)); string(got.Data) != string(payload) {
		t.Fatalf("expected record alive at +1m, got %q", got.Data)
	}
	// Expired at +2m (well before default 30m TTL).
	if got := s.Read(stage, scope, now.Add(2*time.Minute+time.Second)); got.Data != nil {
		t.Fatalf("expected record expired after custom 2m TTL, got %q", got.Data)
	}

	// Re-adopt and verify Prune cleans up expired entries.
	snap2 := s.Read(stage, scope, now)
	if !s.Adopt(Proposal{Snapshot: snap2, Attempt: "a2", Evidence: "written", Data: payload}, Evidence{Attempt: "a2", Written: true}, now) {
		t.Fatal("expected second Adopt to succeed")
	}
	s.Prune(now.Add(3 * time.Minute))
	entries, totalBytes, _, _ = s.Stats()
	if entries != 0 || totalBytes != 0 {
		t.Fatalf("expected 0 entries and 0 bytes after prune, got entries=%d bytes=%d", entries, totalBytes)
	}
}
