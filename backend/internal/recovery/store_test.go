package recovery

import (
	"encoding/json"
	"testing"
	"time"
)

func TestEvidenceAndScope(t *testing.T) {
	s := New()
	a := Attachment{"upstream", 1, 2}
	stage := s.Activate(map[Attachment]string{a: "same"})[a]
	now := time.Now()
	scope := Scope{CallerID: 1, Source: "client_header", Session: "x", Operation: "responses/v1/generate"}
	target := Target{UpstreamID: 1, CredentialID: 2, Native: "responses", Version: "v1", Model: "M", ModelState: "known", Context: "not-provided"}
	scope.Target = &target
	current := s.Read(stage, scope, now)
	if current.Data != nil || !current.Compatible(scope) {
		t.Fatal("missing but writable scope expected")
	}
	original := Proposal{Snapshot: current, Attempt: "a", Evidence: "original", RequireDelivery: true, Data: json.RawMessage("123")}
	for _, evidence := range []Evidence{
		{Attempt: "b", Written: true, OriginalMatched: true, DeliveryComplete: true},
		{Attempt: "a", OriginalMatched: true, DeliveryComplete: true},
		{Attempt: "a", Written: true, DeliveryComplete: true},
		{Attempt: "a", Written: true, OriginalMatched: true},
	} {
		if s.Adopt(original, evidence, now) {
			t.Fatalf("accepted unverified evidence: %+v", evidence)
		}
	}
	if !s.Adopt(original, Evidence{Attempt: "a", Written: true, OriginalMatched: true, DeliveryComplete: true}, now) {
		t.Fatal("confirmed original conditions did not enable adoption")
	}
	got := s.Read(stage, scope, now)
	if string(got.Data) != "123" {
		t.Fatalf("got %q", got.Data)
	}
	scope.CallerID++
	if got.Compatible(scope) || s.Read(stage, scope, now).Data != nil {
		t.Fatal("reused across a different caller")
	}
	scope.CallerID--
	target.CredentialID++
	if got.Compatible(scope) || s.Read(stage, scope, now).Data != nil {
		t.Fatal("reused across a different credential")
	}
	target.CredentialID--
	target.Context = "changed"
	if got.Compatible(scope) {
		t.Fatal("used a stale context at final verification")
	}
	target.Context = "not-provided"
	low := Proposal{Snapshot: got, Attempt: "b", Evidence: "written", Data: json.RawMessage("456")}
	if !s.Adopt(low, Evidence{Attempt: "b", Written: true}, now) {
		t.Fatal("explicit weaker choice did not permit a verified write")
	}
}

func TestMemoryCASExpiryAndEffectiveStage(t *testing.T) {
	s := New()
	a := Attachment{"request_profile", 1, 2}
	stage := s.Activate(map[Attachment]string{a: "A"})[a]
	now := time.Now()
	scope := Scope{CallerID: 1, Source: "src", Session: "sid", Operation: "chat/v1/generate"}
	makeProposal := func(snapshot Snapshot, data string) Proposal {
		return Proposal{Snapshot: snapshot, Attempt: "a", Evidence: "written", Data: json.RawMessage(data)}
	}
	evidence := Evidence{Attempt: "a", Written: true}
	empty := s.Read(stage, scope, now)
	if !s.Adopt(makeProposal(empty, "0"), evidence, now) {
		t.Fatal("could not establish first record")
	}
	read := s.Read(stage, scope, now)
	newer := now.Add(time.Minute)
	if !s.Adopt(makeProposal(read, "0"), evidence, newer) || s.Adopt(makeProposal(read, "1"), evidence, newer) {
		t.Fatal("a stale proposal overwrote a renewed record")
	}
	if got := s.Read(stage, scope, now.Add(defaultTTL)); string(got.Data) != "0" {
		t.Fatal("fresh actual application did not extend TTL")
	}
	if got := s.Read(stage, scope, newer.Add(defaultTTL)); got.Data != nil {
		t.Fatal("record outlived its TTL")
	}
	if s.Adopt(makeProposal(empty, "1"), evidence, newer.Add(defaultTTL)) {
		t.Fatal("old reliable empty token revived a previously written record")
	}
	current := s.Read(stage, scope, newer.Add(defaultTTL))
	if !s.Adopt(makeProposal(current, "2"), evidence, newer.Add(defaultTTL)) {
		t.Fatal("a new proposal could not replace expired data")
	}
	if stable := s.Activate(map[Attachment]string{a: "A"})[a]; stable != stage {
		t.Fatal("same effective content unexpectedly changed use stage")
	}
	old := s.Read(stage, scope, newer.Add(defaultTTL))
	s.Activate(map[Attachment]string{a: "B"})
	next := s.Activate(map[Attachment]string{a: "A"})[a]
	if next == stage || s.Read(next, scope, newer.Add(defaultTTL)).Data != nil ||
		s.Adopt(makeProposal(old, "3"), evidence, newer.Add(defaultTTL)) {
		t.Fatal("an effective content change revived the old stage")
	}
}

func TestForgetInvalidatesBaselinesWithoutEvidence(t *testing.T) {
	s := New()
	a := Attachment{"upstream", 1, 2}
	stage := s.Activate(map[Attachment]string{a: "A"})[a]
	now := time.Now()
	scope := Scope{CallerID: 1, Source: "src", Session: "sid", Operation: "messages/v1/generate"}
	empty := s.Read(stage, scope, now)
	proposal := Proposal{Snapshot: empty, Attempt: "a", Evidence: "written", Data: json.RawMessage("1")}
	evidence := Evidence{Attempt: "a", Written: true}
	if !s.Adopt(proposal, evidence, now) {
		t.Fatal("could not create record")
	}
	used := s.Read(stage, scope, now)
	if !s.Adopt(Proposal{Snapshot: used, Forget: true}, Evidence{}, now) {
		t.Fatal("forget incorrectly required proof of a new repair")
	}
	if s.Adopt(proposal, evidence, now) || s.Read(stage, scope, now).Data != nil {
		t.Fatal("forget allowed an older snapshot to re-establish the data")
	}
}
