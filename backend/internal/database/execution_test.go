package database

import (
	"errors"
	"fmt"
	"strconv"
	"testing"
	"time"
)

func TestExecutionIsolationOfInvalidTargetRows(t *testing.T) {
	testMaintenanceDatabases(t, func(t *testing.T, config Config) {
		ctx, store := maintenanceStore(t, config)
		createPair := func(label string) MinimalAccessIDs {
			ids, _, err := store.CreateMinimalAccess(ctx, NewMinimalAccess{
				Upstream: UpstreamConfig{Labels: []string{label}, Connections: map[NativeInterface]UpstreamConnection{
					NativeAnthropic: {BaseURL: "https://fixture.test", Endpoints: map[NativeEndpoint]string{{Version: NativeVersionV1, Operation: OperationMessages}: "/messages"}},
				}},
				Credential: NewMinimalAccessCredential{Labels: []string{label}, Material: "fixture-token", Authentication: map[NativeInterface]UpstreamAuth{
					NativeAnthropic: {Mode: UpstreamAuthBearer},
				}},
			})
			if err != nil {
				t.Fatal(err)
			}
			return ids
		}
		good, badUpstream, badCredential := createPair("good"), createPair("bad-upstream"), createPair("bad-credential")
		labelProfile, err := store.CreateRequestProfile(ctx, NewRequestProfile{TargetSelection: &NewTargetSelection{
			Upstream: NewTargetRange{AllowMode: TargetAllowMatching, Allow: []TargetConditionInput{{Labels: &TargetLabelInput{Mode: TargetLabelAny, Values: []string{"good"}}}}},
		}})
		if err != nil {
			t.Fatal(err)
		}
		allProfile, err := store.CreateRequestProfile(ctx, NewRequestProfile{TargetSelection: &NewTargetSelection{}})
		if err != nil {
			t.Fatal(err)
		}
		prefix := schemaPrefix(store.driver.Dialect())
		execTestSQL(t, ctx, store, fmt.Sprintf("UPDATE %srelay_upstream_connections SET base_url = 'invalid' WHERE upstream_id = %d", prefix, badUpstream.UpstreamID))
		execTestSQL(t, ctx, store, fmt.Sprintf("UPDATE %srelay_upstream_credential_auth SET mode = 'header', header_name = 'host' WHERE credential_id = %d", prefix, badCredential.UpstreamCredentialID))
		view, err := store.ReadExecutionConfig(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range []int64{badUpstream.RequestProfileID, badCredential.RequestProfileID, allProfile} {
			if !errors.Is(view.ProfileErrors[id], ErrUnverifiedDatabase) {
				t.Errorf("profile %d missed invalid target: %v", id, view.ProfileErrors[id])
			}
		}
		if view.ProfileErrors[good.RequestProfileID] != nil || view.ProfileErrors[labelProfile] != nil || len(view.TargetErrors) != 2 {
			t.Fatalf("independent selections were not isolated: errors %v targets %v", view.ProfileErrors, view.TargetErrors)
		}
		if !view.Restrictions[Restriction{Kind: RestrictUpstream, ID: badUpstream.UpstreamID}].Enabled {
			t.Fatal("current safety state was lost with an invalid ordinary connection edit")
		}
	})
}

func TestExecutionSources(t *testing.T) {
	testMaintenanceDatabases(t, func(t *testing.T, config Config) {
		ctx, store := maintenanceStore(t, config)
		modelID, err := store.CreatePublicModel(ctx, NewPublicModel{RequestName: "Public", Rules: []NewModelRule{{ModelMatch: ModelMatch{Mode: "exact", Pattern: "wire"}}}})
		if err != nil {
			t.Fatal(err)
		}
		if id, err := store.CreatePublicModel(ctx, NewPublicModel{RequestName: "Public"}); !errors.Is(err, ErrModelNameTaken) || id != 0 {
			t.Fatalf("duplicate model %d, %v", id, err)
		}
		if _, err := store.CreatePublicModel(ctx, NewPublicModel{RequestName: "public"}); err != nil {
			t.Fatal(err)
		}
		model, marks, err := store.PublicModel(ctx, modelID)
		if err != nil || len(model.Rules) != 1 {
			t.Fatalf("read model %+v %v", model, err)
		}
		ruleID := model.Rules[0].ID
		if err := store.EditModelRule(ctx, modelID, ruleID, &ModelRuleEdit{Enabled: &FieldEdit[bool]{Baseline: marks.Rules[ruleID].Enabled, Value: false}}); err != nil {
			t.Fatal(err)
		}
		policyID, err := store.CreatePolicy(ctx, PolicyInput{Source: "def prepare_request(ctx):\n    return None\n"})
		if err != nil {
			t.Fatal(err)
		}
		policyName := strconv.FormatInt(policyID, 10)
		profileID, err := store.CreateRequestProfile(ctx, NewRequestProfile{
			PolicyBindings:  []PolicyBinding{{PolicyID: policyName, Enabled: true}},
			TargetSelection: &NewTargetSelection{},
			Routing:         Routing{TrackResponses: true},
		})
		if err != nil {
			t.Fatal(err)
		}
		var inUse *PolicyInUse
		if err := store.DeletePolicy(ctx, policyID); !errors.As(err, &inUse) || len(inUse.RequestProfiles) != 1 || inUse.RequestProfiles[0] != profileID {
			t.Fatalf("policy reference %v", err)
		}
		input, err := store.ReadExecutionConfig(ctx)
		if err != nil || len(input.Policies) != 1 || len(input.Models) != 2 || len(input.Profiles) != 1 || input.Models[0].Rules[0].Enabled || !input.Profiles[0].Routing.TrackResponses {
			t.Fatalf("cannot read complete execution view: %v", err)
		}
		binding := ResponseBinding{UpstreamID: 1, CredentialID: 1, Source: "source"}
		now := time.Now().UTC()
		if err := store.RememberResponse(ctx, 1, "response", binding, now.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		reader := openTestStore(t, ctx, config, ReadWrite)
		bindings, err := reader.ResponseBindings(ctx, 1, "response", now)
		if err != nil || len(bindings) != 1 || !bindings[0].SameAccess(binding) {
			t.Fatalf("read binding %+v %v", bindings, err)
		}
		bindings, err = reader.ResponseBindings(ctx, 2, "response", now)
		if err != nil || len(bindings) != 0 {
			t.Fatalf("foreign caller binding %+v %v", bindings, err)
		}
	})
}
