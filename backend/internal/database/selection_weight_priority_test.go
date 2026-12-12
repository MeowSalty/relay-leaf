package database

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestUpstreamAndCredentialDefaultWeightPriority(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	store := openTestStore(t, ctx, Config{SQLitePath: filepath.Join(t.TempDir(), "weight-priority.db")}, ReadWriteCreate)
	if err := store.Initialize(ctx, "admin", []byte("password")); err != nil {
		t.Fatal(err)
	}

	// 1. Upstream runtime_settings weight & priority create, read, and invalid rejection.
	for _, tc := range []struct {
		name    string
		runtime UpstreamRuntime
	}{
		{"negative weight", UpstreamRuntime{Weight: -1}},
		{"weight too large", UpstreamRuntime{Weight: 1_000_001}},
		{"negative priority", UpstreamRuntime{Priority: -1}},
	} {
		t.Run("upstream invalid "+tc.name, func(t *testing.T) {
			_, err := store.CreateUpstream(ctx, UpstreamConfig{
				RuntimeSettings: tc.runtime,
				Connections: map[NativeInterface]UpstreamConnection{
					NativeResponses: {BaseURL: "https://upstream.test"},
				},
			})
			if !errors.Is(err, ErrInvalidUpstream) {
				t.Fatalf("expected ErrInvalidUpstream, got %v", err)
			}
		})
	}

	upstreamID, err := store.CreateUpstream(ctx, UpstreamConfig{
		RuntimeSettings: UpstreamRuntime{Weight: 3, Priority: 10},
		Connections: map[NativeInterface]UpstreamConnection{
			NativeResponses: {BaseURL: "https://upstream.test", Endpoints: map[NativeEndpoint]string{
				{Version: NativeVersionV1, Operation: OperationGenerate}: "/v1/responses",
			}},
		},
	})
	if err != nil {
		t.Fatalf("CreateUpstream failed: %v", err)
	}
	savedUpstream, err := store.GetUpstream(ctx, upstreamID)
	if err != nil {
		t.Fatalf("GetUpstream failed: %v", err)
	}
	if savedUpstream.RuntimeSettings.Weight != 3 || savedUpstream.RuntimeSettings.Priority != 10 {
		t.Fatalf("got upstream runtime %+v, want weight=3 priority=10", savedUpstream.RuntimeSettings)
	}

	// Legacy upstream settings JSON without weight/priority decodes cleanly as 0.
	decodedSettings, err := decodeUpstreamSettings([]byte(`{"concurrency_limit":5}`))
	if err != nil {
		t.Fatalf("decodeUpstreamSettings legacy failed: %v", err)
	}
	if decodedSettings.Weight != 0 || decodedSettings.Priority != 0 || decodedSettings.ConcurrencyLimit != 5 {
		t.Fatalf("unexpected decoded legacy settings: %+v", decodedSettings)
	}

	// 2. Credential weight & priority create, invalid rejection, and independent edit marks.
	for _, tc := range []struct {
		name     string
		weight   int
		priority int
	}{
		{"negative weight", -1, 0},
		{"weight too large", 1_000_001, 0},
		{"negative priority", 1, -1},
	} {
		t.Run("credential invalid "+tc.name, func(t *testing.T) {
			_, err := store.CreateUpstreamCredential(ctx, NewUpstreamCredential{
				UpstreamID:     upstreamID,
				Material:       "sk-invalid",
				Weight:         tc.weight,
				Priority:       tc.priority,
				Authentication: map[NativeInterface]UpstreamAuth{NativeResponses: {Mode: UpstreamAuthBearer}},
			})
			if !errors.Is(err, ErrInvalidUpstreamCredential) {
				t.Fatalf("expected ErrInvalidUpstreamCredential, got %v", err)
			}
		})
	}

	credID, err := store.CreateUpstreamCredential(ctx, NewUpstreamCredential{
		UpstreamID:     upstreamID,
		Material:       "sk-valid-1",
		Weight:         4,
		Priority:       10,
		Authentication: map[NativeInterface]UpstreamAuth{NativeResponses: {Mode: UpstreamAuthBearer}},
	})
	if err != nil {
		t.Fatalf("CreateUpstreamCredential failed: %v", err)
	}
	cred, marks, err := store.GetUpstreamCredentialForEdit(ctx, credID)
	if err != nil {
		t.Fatalf("GetUpstreamCredentialForEdit failed: %v", err)
	}
	if cred.Weight != 4 || cred.Priority != 10 {
		t.Fatalf("got credential weight=%d priority=%d, want 4, 10", cred.Weight, cred.Priority)
	}

	// Edit weight and priority independently using their marks.
	if err := store.UpdateUpstreamCredential(ctx, credID, UpstreamCredentialEdit{
		Weight:   &FieldEdit[int]{Baseline: marks.Weight, Value: 7},
		Priority: &FieldEdit[int]{Baseline: marks.Priority, Value: 0},
	}); err != nil {
		t.Fatalf("UpdateUpstreamCredential failed: %v", err)
	}
	updated, marks2, err := store.GetUpstreamCredentialForEdit(ctx, credID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Weight != 7 || updated.Priority != 0 {
		t.Fatalf("got updated weight=%d priority=%d, want 7, 0", updated.Weight, updated.Priority)
	}

	// Stale baseline mark is rejected with ErrEditBaseline.
	if err := store.UpdateUpstreamCredential(ctx, credID, UpstreamCredentialEdit{
		Weight: &FieldEdit[int]{Baseline: marks.Weight, Value: 2},
	}); !errors.Is(err, ErrEditBaseline) {
		t.Fatalf("expected ErrEditBaseline for stale weight mark, got %v", err)
	}
	// Invalid values during edit are rejected.
	if err := store.UpdateUpstreamCredential(ctx, credID, UpstreamCredentialEdit{
		Weight: &FieldEdit[int]{Baseline: marks2.Weight, Value: 1_000_001},
	}); !errors.Is(err, ErrInvalidUpstreamCredential) {
		t.Fatalf("expected ErrInvalidUpstreamCredential for invalid weight edit, got %v", err)
	}
	if err := store.UpdateUpstreamCredential(ctx, credID, UpstreamCredentialEdit{
		Priority: &FieldEdit[int]{Baseline: marks2.Priority, Value: -1},
	}); !errors.Is(err, ErrInvalidUpstreamCredential) {
		t.Fatalf("expected ErrInvalidUpstreamCredential for invalid priority edit, got %v", err)
	}

	// 3. Combined creation paths: CreateUpstreamAccessGroup and CreateMinimalAccess.
	group, err := store.CreateUpstreamAccessGroup(ctx, UpstreamConfig{
		RuntimeSettings: UpstreamRuntime{Weight: 2, Priority: 5},
		Connections: map[NativeInterface]UpstreamConnection{
			NativeResponses: {BaseURL: "https://group.test", Endpoints: map[NativeEndpoint]string{
				{Version: NativeVersionV1, Operation: OperationGenerate}: "/v1/responses",
			}},
		},
	}, []NewUpstreamCredential{{
		Material:       "sk-group",
		Weight:         8,
		Priority:       20,
		Authentication: map[NativeInterface]UpstreamAuth{NativeResponses: {Mode: UpstreamAuthBearer}},
	}})
	if err != nil {
		t.Fatalf("CreateUpstreamAccessGroup failed: %v", err)
	}
	groupCred, err := store.GetUpstreamCredential(ctx, group.CredentialIDs[0])
	if err != nil {
		t.Fatal(err)
	}
	if groupCred.Weight != 8 || groupCred.Priority != 20 {
		t.Fatalf("group credential got weight=%d priority=%d, want 8, 20", groupCred.Weight, groupCred.Priority)
	}

	minIDs, _, err := store.CreateMinimalAccess(ctx, NewMinimalAccess{
		Upstream: UpstreamConfig{
			RuntimeSettings: UpstreamRuntime{Weight: 6, Priority: 3},
			Connections: map[NativeInterface]UpstreamConnection{
				NativeResponses: {BaseURL: "https://minimal.test", Endpoints: map[NativeEndpoint]string{
					{Version: NativeVersionV1, Operation: OperationGenerate}: "/v1/responses",
				}},
			},
		},
		Credential: NewMinimalAccessCredential{
			Material:       "sk-minimal",
			Weight:         9,
			Priority:       15,
			Authentication: map[NativeInterface]UpstreamAuth{NativeResponses: {Mode: UpstreamAuthBearer}},
		},
	})
	if err != nil {
		t.Fatalf("CreateMinimalAccess failed: %v", err)
	}
	minCred, err := store.GetUpstreamCredential(ctx, minIDs.UpstreamCredentialID)
	if err != nil {
		t.Fatal(err)
	}
	if minCred.Weight != 9 || minCred.Priority != 15 {
		t.Fatalf("minimal credential got weight=%d priority=%d, want 9, 15", minCred.Weight, minCred.Priority)
	}

	// 4. Replace credential preserves new weight and priority.
	profile, profileMarks, err := store.GetRequestProfileForEdit(ctx, minIDs.RequestProfileID)
	if err != nil {
		t.Fatal(err)
	}
	condID := profile.TargetSelection.Credential.Allow[0].ID
	replacedID, err := store.CreateUpstreamCredentialAndReplace(ctx, minIDs.UpstreamCredentialID, NewUpstreamCredential{
		UpstreamID:     minIDs.UpstreamID,
		Material:       "sk-replaced",
		Weight:         12,
		Priority:       30,
		Authentication: map[NativeInterface]UpstreamAuth{NativeResponses: {Mode: UpstreamAuthBearer}},
	}, []CredentialReference{{
		ProfileID:   minIDs.RequestProfileID,
		ConditionID: condID,
		Objects:     profileMarks.Conditions[condID].Objects,
	}})
	if err != nil {
		t.Fatalf("CreateUpstreamCredentialAndReplace failed: %v", err)
	}
	replacedCred, err := store.GetUpstreamCredential(ctx, replacedID)
	if err != nil {
		t.Fatal(err)
	}
	if replacedCred.Weight != 12 || replacedCred.Priority != 30 {
		t.Fatalf("replaced credential got weight=%d priority=%d, want 12, 30", replacedCred.Weight, replacedCred.Priority)
	}
}

func TestRoutingCredentialPrioritiesValidationAndCompat(t *testing.T) {
	valid := Routing{
		Selection:            "priority",
		UpstreamWeights:      map[int64]int{1: 5},
		UpstreamPriorities:   map[int64]int{1: 0, 2: 10},
		CredentialWeights:    map[int64]int{3: 1_000_000},
		CredentialPriorities: map[int64]int{3: 0, 4: 10},
	}
	raw, err := encodeRouting(valid)
	if err != nil {
		t.Fatalf("encodeRouting valid failed: %v", err)
	}
	decoded, err := decodeRouting(raw)
	if err != nil {
		t.Fatalf("decodeRouting valid failed: %v", err)
	}
	if !reflect.DeepEqual(decoded.CredentialPriorities, valid.CredentialPriorities) {
		t.Fatalf("CredentialPriorities mismatch: got %+v, want %+v", decoded.CredentialPriorities, valid.CredentialPriorities)
	}

	for _, tc := range []struct {
		name    string
		routing Routing
	}{
		{"credential priority non-positive id", Routing{CredentialPriorities: map[int64]int{0: 1}}},
		{"credential priority negative id", Routing{CredentialPriorities: map[int64]int{-2: 1}}},
		{"credential priority negative value", Routing{CredentialPriorities: map[int64]int{1: -1}}},
		{"upstream weight zero", Routing{UpstreamWeights: map[int64]int{1: 0}}},
		{"upstream weight too large", Routing{UpstreamWeights: map[int64]int{1: 1_000_001}}},
		{"credential weight negative", Routing{CredentialWeights: map[int64]int{1: -1}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := encodeRouting(tc.routing); !errors.Is(err, ErrInvalidRequestProfile) {
				t.Fatalf("expected ErrInvalidRequestProfile, got %v", err)
			}
		})
	}

	// Legacy routing JSON without credential_priorities decodes cleanly.
	legacy := []byte(`{"selection":"priority","upstream_priorities":{"1":10}}`)
	decodedLegacy, err := decodeRouting(legacy)
	if err != nil {
		t.Fatalf("decodeRouting legacy failed: %v", err)
	}
	if decodedLegacy.Selection != "priority" || decodedLegacy.UpstreamPriorities[1] != 10 || len(decodedLegacy.CredentialPriorities) != 0 {
		t.Fatalf("unexpected decoded legacy routing: %+v", decodedLegacy)
	}
}
