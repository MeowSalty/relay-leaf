package database

import (
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"testing"
)

func TestPolicyBindingsCRUDAndValidation(t *testing.T) {
	testMaintenanceDatabases(t, func(t *testing.T, config Config) {
		ctx, store := maintenanceStore(t, config)

		var policyIDs []int64
		var policyStrs []string
		for i := 0; i < MaxPolicyBindings+1; i++ {
			name := fmt.Sprintf("Policy %d", i+1)
			id, err := store.CreatePolicy(ctx, PolicyInput{
				DisplayName: &name,
				Source:      fmt.Sprintf("def prepare_request(ctx):\n    return None # %d\n", i+1),
			})
			if err != nil {
				t.Fatalf("create policy %d: %v", i, err)
			}
			policyIDs = append(policyIDs, id)
			policyStrs = append(policyStrs, strconv.FormatInt(id, 10))
		}

		// 1. Empty / omitted bindings read back as non-nil empty slice
		upName := "Upstream Alpha"
		upID, err := store.CreateUpstream(ctx, UpstreamConfig{DisplayName: &upName})
		if err != nil {
			t.Fatal(err)
		}
		gotUp, upMarks, err := store.GetUpstreamForEdit(ctx, upID)
		if err != nil {
			t.Fatal(err)
		}
		if gotUp.PolicyBindings == nil || len(gotUp.PolicyBindings) != 0 {
			t.Fatalf("expected non-nil empty upstream bindings, got %#v", gotUp.PolicyBindings)
		}

		credName := "Cred Beta"
		credID, err := store.CreateUpstreamCredential(ctx, NewUpstreamCredential{
			UpstreamID:  upID,
			DisplayName: &credName,
			Material:    "secret-token",
			PolicyBindings: []PolicyBinding{
				{PolicyID: policyStrs[0], Enabled: true, RecoveryMemory: true},
				{PolicyID: policyStrs[1], Enabled: false, RecoveryMemory: true},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		gotCred, credMarks, err := store.GetUpstreamCredentialForEdit(ctx, credID)
		if err != nil {
			t.Fatal(err)
		}
		wantCredBindings := []PolicyBinding{
			{PolicyID: policyStrs[0], Enabled: true, RecoveryMemory: true},
			{PolicyID: policyStrs[1], Enabled: false, RecoveryMemory: true},
		}
		if !reflect.DeepEqual(gotCred.PolicyBindings, wantCredBindings) {
			t.Fatalf("credential bindings = %+v, want %+v", gotCred.PolicyBindings, wantCredBindings)
		}

		profName := "Profile Gamma"
		profID, err := store.CreateRequestProfile(ctx, NewRequestProfile{
			DisplayName:     &profName,
			TargetSelection: &NewTargetSelection{},
			PolicyBindings: []PolicyBinding{
				{PolicyID: policyStrs[1], Enabled: true, RecoveryMemory: false},
				{PolicyID: policyStrs[0], Enabled: false, RecoveryMemory: false},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		gotProf, profMarks, err := store.GetRequestProfileForEdit(ctx, profID)
		if err != nil {
			t.Fatal(err)
		}
		wantProfBindings := []PolicyBinding{
			{PolicyID: policyStrs[1], Enabled: true, RecoveryMemory: false},
			{PolicyID: policyStrs[0], Enabled: false, RecoveryMemory: false},
		}
		if !reflect.DeepEqual(gotProf.PolicyBindings, wantProfBindings) {
			t.Fatalf("profile bindings = %+v, want %+v", gotProf.PolicyBindings, wantProfBindings)
		}

		// 2. Attach 8 policies (at limit) to upstream succeeds; 9 policies fails with field="policy_bindings"
		eight := make([]PolicyBinding, MaxPolicyBindings)
		for i := 0; i < MaxPolicyBindings; i++ {
			eight[i] = PolicyBinding{PolicyID: policyStrs[i], Enabled: i%2 == 0, RecoveryMemory: i%3 == 0}
		}
		nine := append(append([]PolicyBinding(nil), eight...), PolicyBinding{PolicyID: policyStrs[MaxPolicyBindings], Enabled: true})
		err = store.UpdateUpstream(ctx, upID, UpstreamEdit{
			PolicyBindings: &FieldEdit[[]PolicyBinding]{Baseline: upMarks.PolicyBindings, Value: nine},
		})
		var fieldErr *FieldInputError
		if !errors.As(err, &fieldErr) || !errors.Is(err, ErrInvalidPolicy) || fieldErr.Field != "policy_bindings" {
			t.Fatalf("expected FieldInputError(policy_bindings) for >8 bindings, got %v", err)
		}

		if err := store.UpdateUpstream(ctx, upID, UpstreamEdit{
			PolicyBindings: &FieldEdit[[]PolicyBinding]{Baseline: upMarks.PolicyBindings, Value: eight},
		}); err != nil {
			t.Fatalf("update upstream with 8 bindings: %v", err)
		}
		gotUp, upMarks2, err := store.GetUpstreamForEdit(ctx, upID)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(gotUp.PolicyBindings, eight) {
			t.Fatalf("upstream 8 bindings = %+v, want %+v", gotUp.PolicyBindings, eight)
		}

		// 3. Stale baseline on reorder / edit triggers ErrEditBaseline
		if err := store.UpdateUpstream(ctx, upID, UpstreamEdit{
			PolicyBindings: &FieldEdit[[]PolicyBinding]{Baseline: upMarks.PolicyBindings, Value: []PolicyBinding{}},
		}); !errors.Is(err, ErrEditBaseline) {
			t.Fatalf("expected ErrEditBaseline on stale mark, got %v", err)
		}

		// Editing policy display_name / source does NOT invalidate owner's policy_bindings mark
		_, pMarks, _, err := store.GetPolicy(ctx, policyIDs[0])
		if err != nil {
			t.Fatal(err)
		}
		newPolicyName := "Renamed Policy 1"
		if err := store.UpdatePolicy(ctx, policyIDs[0], PolicyEdit{
			DisplayName: &FieldEdit[*string]{Baseline: pMarks["display_name"], Value: &newPolicyName},
		}); err != nil {
			t.Fatal(err)
		}

		// Reorder credential bindings using existing credMarks (still valid after policy rename)
		reordered := []PolicyBinding{
			{PolicyID: policyStrs[1], Enabled: false, RecoveryMemory: true},
			{PolicyID: policyStrs[0], Enabled: true, RecoveryMemory: false},
		}
		if err := store.UpdateUpstreamCredential(ctx, credID, UpstreamCredentialEdit{
			PolicyBindings: &FieldEdit[[]PolicyBinding]{Baseline: credMarks.PolicyBindings, Value: reordered},
		}); err != nil {
			t.Fatalf("reorder credential bindings: %v", err)
		}
		// Concurrent edit with old credMarks fails with ErrEditBaseline
		if err := store.UpdateUpstreamCredential(ctx, credID, UpstreamCredentialEdit{
			PolicyBindings: &FieldEdit[[]PolicyBinding]{Baseline: credMarks.PolicyBindings, Value: []PolicyBinding{}},
		}); !errors.Is(err, ErrEditBaseline) {
			t.Fatalf("expected ErrEditBaseline after reorder, got %v", err)
		}

		// 4. Duplicate policy_id (including disabled entry) rejected with exact index field
		err = store.UpdateUpstream(ctx, upID, UpstreamEdit{
			PolicyBindings: &FieldEdit[[]PolicyBinding]{
				Baseline: upMarks2.PolicyBindings,
				Value: []PolicyBinding{
					{PolicyID: policyStrs[0], Enabled: true},
					{PolicyID: policyStrs[0], Enabled: false},
				},
			},
		})
		fieldErr = nil
		if !errors.As(err, &fieldErr) || !errors.Is(err, ErrInvalidPolicy) || fieldErr.Field != "policy_bindings.1.policy_id" {
			t.Fatalf("expected duplicate field error at index 1, got %v", err)
		}

		// Missing policy_id rejected as ErrInvalidPolicy (not ErrPolicyNotFound) with exact index field
		err = store.UpdateUpstream(ctx, upID, UpstreamEdit{
			PolicyBindings: &FieldEdit[[]PolicyBinding]{
				Baseline: upMarks2.PolicyBindings,
				Value: []PolicyBinding{
					{PolicyID: policyStrs[0], Enabled: true},
					{PolicyID: "999999", Enabled: true},
				},
			},
		})
		fieldErr = nil
		if !errors.As(err, &fieldErr) || !errors.Is(err, ErrInvalidPolicy) || errors.Is(err, ErrPolicyNotFound) || fieldErr.Field != "policy_bindings.1.policy_id" {
			t.Fatalf("expected invalid input error for missing policy, got %v", err)
		}

		// Null value in edit rejected
		err = store.UpdateUpstream(ctx, upID, UpstreamEdit{
			PolicyBindings: &FieldEdit[[]PolicyBinding]{Baseline: upMarks2.PolicyBindings, Value: nil},
		})
		fieldErr = nil
		if !errors.As(err, &fieldErr) || !errors.Is(err, ErrInvalidPolicy) || fieldErr.Field != "policy_bindings" {
			t.Fatalf("expected error for nil policy_bindings edit, got %v", err)
		}

		// 5. GetPolicy returns sorted references including disabled entries; ListPolicies counts disabled entries
		_, _, refs, err := store.GetPolicy(ctx, policyIDs[1])
		if err != nil {
			t.Fatal(err)
		}
		wantRefs := []PolicyReference{
			{OwnerKind: "credential", OwnerID: strconv.FormatInt(credID, 10), DisplayName: credName, Position: 1, Enabled: false, RecoveryMemory: true},
			{OwnerKind: "request_profile", OwnerID: strconv.FormatInt(profID, 10), DisplayName: profName, Position: 1, Enabled: true, RecoveryMemory: false},
			{OwnerKind: "upstream", OwnerID: strconv.FormatInt(upID, 10), DisplayName: upName, Position: 2, Enabled: false, RecoveryMemory: false},
		}
		if !reflect.DeepEqual(refs, wantRefs) {
			t.Fatalf("policy references = %+v, want %+v", refs, wantRefs)
		}

		summaries, err := store.ListPolicies(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var foundSummary PolicySummary
		for _, s := range summaries {
			if s.ID == policyIDs[1] {
				foundSummary = s
			}
		}
		if foundSummary.UpstreamCount != 1 || foundSummary.CredentialCount != 1 || foundSummary.RequestProfileCount != 1 {
			t.Fatalf("summary counts for policy 2 = %+v, want (1,1,1)", foundSummary)
		}

		// 6. DeletePolicy rejects when only disabled references remain
		// Clear profile binding so policyIDs[1] is only referenced by disabled entries on cred & upstream
		if _, err := store.UpdateRequestProfile(ctx, profID, RequestProfileEdit{
			PolicyBindings: &FieldEdit[[]PolicyBinding]{Baseline: profMarks.PolicyBindings, Value: []PolicyBinding{}},
		}); err != nil {
			t.Fatal(err)
		}
		var inUse *PolicyInUse
		if err := store.DeletePolicy(ctx, policyIDs[1]); !errors.As(err, &inUse) ||
			!reflect.DeepEqual(inUse.Upstreams, []int64{upID}) ||
			!reflect.DeepEqual(inUse.Credentials, []int64{credID}) ||
			len(inUse.RequestProfiles) != 0 {
			t.Fatalf("DeletePolicy with disabled refs = %v (%+v)", err, inUse)
		}

		// Deleting upstream cascades its and its credential's bindings, allowing policy deletion
		if err := store.DeleteUpstream(ctx, upID); err != nil {
			t.Fatal(err)
		}
		if err := store.DeletePolicy(ctx, policyIDs[1]); err != nil {
			t.Fatalf("DeletePolicy after cascade delete failed: %v", err)
		}
	})
}

func TestPolicyBindingsCombinedCreationAndRollback(t *testing.T) {
	testMaintenanceDatabases(t, func(t *testing.T, config Config) {
		ctx, store := maintenanceStore(t, config)
		p1, err := store.CreatePolicy(ctx, PolicyInput{Source: "def prepare_request(ctx):\n    return None\n"})
		if err != nil {
			t.Fatal(err)
		}
		p2, err := store.CreatePolicy(ctx, PolicyInput{Source: "def prepare_request(ctx):\n    return None\n"})
		if err != nil {
			t.Fatal(err)
		}
		p1Str, p2Str := strconv.FormatInt(p1, 10), strconv.FormatInt(p2, 10)

		conn := map[NativeInterface]UpstreamConnection{
			NativeAnthropic: {BaseURL: "https://api.test", Endpoints: map[NativeEndpoint]string{{Version: NativeVersionV1, Operation: OperationMessages}: "/messages"}},
		}
		auth := map[NativeInterface]UpstreamAuth{NativeAnthropic: {Mode: UpstreamAuthBearer}}

		// UpstreamAccessGroup rollback on second credential duplicate binding
		_, err = store.CreateUpstreamAccessGroup(ctx,
			UpstreamConfig{
				Connections:    conn,
				PolicyBindings: []PolicyBinding{{PolicyID: p1Str, Enabled: true}},
			},
			[]NewUpstreamCredential{
				{Material: "m1", Authentication: auth, PolicyBindings: []PolicyBinding{{PolicyID: p1Str, Enabled: true}}},
				{Material: "m2", Authentication: auth, PolicyBindings: []PolicyBinding{{PolicyID: p1Str, Enabled: true}, {PolicyID: p1Str, Enabled: false}}},
			},
		)
		var accessErr *UpstreamAccessInputError
		if !errors.As(err, &accessErr) || accessErr.Field != "credentials.1.policy_bindings.1.policy_id" {
			t.Fatalf("expected credentials.1.policy_bindings.1.policy_id, got %v", err)
		}
		if ids, err := store.InitializedResourceIDs(ctx, "upstreams"); err != nil || len(ids) != 0 {
			t.Fatalf("expected rollback with 0 upstreams, got %v %v", ids, err)
		}

		// MinimalAccess rollback on invalid credential policy binding
		_, _, err = store.CreateMinimalAccess(ctx, NewMinimalAccess{
			Upstream: UpstreamConfig{
				Connections:    conn,
				PolicyBindings: []PolicyBinding{{PolicyID: p1Str, Enabled: true}},
			},
			Credential: NewMinimalAccessCredential{
				Material:       "m1",
				Authentication: auth,
				PolicyBindings: []PolicyBinding{{PolicyID: "888888", Enabled: true}},
			},
		})
		var fieldErr *FieldInputError
		if !errors.As(err, &fieldErr) || fieldErr.Field != "credential.policy_bindings.0.policy_id" {
			t.Fatalf("expected credential.policy_bindings.0.policy_id, got %v", err)
		}
		if ids, err := store.InitializedResourceIDs(ctx, "upstreams"); err != nil || len(ids) != 0 {
			t.Fatalf("expected minimal access rollback with 0 upstreams, got %v %v", ids, err)
		}

		// MinimalAccess success roundtrip
		ids, _, err := store.CreateMinimalAccess(ctx, NewMinimalAccess{
			Upstream: UpstreamConfig{
				Connections:    conn,
				PolicyBindings: []PolicyBinding{{PolicyID: p1Str, Enabled: true, RecoveryMemory: true}},
			},
			Credential: NewMinimalAccessCredential{
				Material:       "m1",
				Authentication: auth,
				PolicyBindings: []PolicyBinding{{PolicyID: p2Str, Enabled: false, RecoveryMemory: true}},
			},
		})
		if err != nil {
			t.Fatalf("CreateMinimalAccess: %v", err)
		}
		up, err := store.GetUpstream(ctx, ids.UpstreamID)
		if err != nil || !reflect.DeepEqual(up.PolicyBindings, []PolicyBinding{{PolicyID: p1Str, Enabled: true, RecoveryMemory: true}}) {
			t.Fatalf("upstream bindings = %+v %v", up.PolicyBindings, err)
		}
		cred, err := store.GetUpstreamCredential(ctx, ids.UpstreamCredentialID)
		if err != nil || !reflect.DeepEqual(cred.PolicyBindings, []PolicyBinding{{PolicyID: p2Str, Enabled: false, RecoveryMemory: true}}) {
			t.Fatalf("credential bindings = %+v %v", cred.PolicyBindings, err)
		}

		// CreateUpstreamCredentialAndReplace roundtrip and rollback
		prof, profMarks, err := store.GetRequestProfileForEdit(ctx, ids.RequestProfileID)
		if err != nil {
			t.Fatal(err)
		}
		condID := prof.TargetSelection.Credential.Allow[0].ID
		ref := CredentialReference{ProfileID: ids.RequestProfileID, ConditionID: condID, Objects: profMarks.Conditions[condID].Objects}

		_, err = store.CreateUpstreamCredentialAndReplace(ctx, ids.UpstreamCredentialID, NewUpstreamCredential{
			UpstreamID:     ids.UpstreamID,
			Material:       "m-bad",
			Authentication: auth,
			PolicyBindings: []PolicyBinding{{PolicyID: "not-an-id", Enabled: true}},
		}, []CredentialReference{ref})
		fieldErr = nil
		if !errors.As(err, &fieldErr) || fieldErr.Field != "credential.policy_bindings.0.policy_id" {
			t.Fatalf("expected credential.policy_bindings.0.policy_id, got %v", err)
		}

		newCredID, err := store.CreateUpstreamCredentialAndReplace(ctx, ids.UpstreamCredentialID, NewUpstreamCredential{
			UpstreamID:     ids.UpstreamID,
			Material:       "m-new",
			Authentication: auth,
			PolicyBindings: []PolicyBinding{
				{PolicyID: p2Str, Enabled: true, RecoveryMemory: false},
				{PolicyID: p1Str, Enabled: false, RecoveryMemory: true},
			},
		}, []CredentialReference{ref})
		if err != nil {
			t.Fatalf("CreateUpstreamCredentialAndReplace: %v", err)
		}
		replaced, err := store.GetUpstreamCredential(ctx, newCredID)
		if err != nil || len(replaced.PolicyBindings) != 2 || replaced.PolicyBindings[0].PolicyID != p2Str || replaced.PolicyBindings[1].PolicyID != p1Str {
			t.Fatalf("replaced credential bindings = %+v %v", replaced.PolicyBindings, err)
		}
	})
}
