package database

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/dialect"
)

func testMaintenanceDatabases(t *testing.T, run func(*testing.T, Config)) {
	t.Helper()
	t.Run("sqlite", func(t *testing.T) {
		run(t, Config{SQLitePath: filepath.Join(t.TempDir(), "maintenance.db")})
	})
	t.Run("postgres", func(t *testing.T) {
		dsn := os.Getenv("RELAY_LEAF_TEST_POSTGRES_DSN")
		if dsn == "" {
			t.Skip("RELAY_LEAF_TEST_POSTGRES_DSN is unset")
		}
		run(t, Config{Engine: dialect.Postgres, PostgresURL: isolatedPostgresDSN(t, dsn)})
	})
}

func maintenanceStore(t *testing.T, config Config) (context.Context, *Store) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	t.Cleanup(cancel)
	store := openTestStore(t, ctx, config, ReadWriteCreate)
	requireMaintenanceError(t, store.Initialize(ctx, "admin", []byte("fixture-password")), nil)
	return ctx, store
}

func requireMaintenanceError(t *testing.T, got, want error) {
	t.Helper()
	if want == nil && got != nil || want != nil && !errors.Is(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func patchField[T any](baseline EditMark, value T) *FieldEdit[T] {
	return &FieldEdit[T]{Baseline: baseline, Value: value}
}

func TestConfigurationMaintenance(t *testing.T) {
	testMaintenanceDatabases(t, func(t *testing.T, config Config) {
		ctx, store := maintenanceStore(t, config)
		t.Run("fields", func(t *testing.T) { testMaintenanceFields(t, ctx, store, config) })
		t.Run("references", func(t *testing.T) { testMaintenanceReferences(t, ctx, store) })
		t.Run("rename", func(t *testing.T) { testMaintenanceLabelRename(t, ctx, store) })
		t.Run("commit", func(t *testing.T) { testMaintenanceCommit(t, ctx, store) })
	})
}

func testMaintenanceFields(t *testing.T, ctx context.Context, store *Store, config Config) {
	name := "A"
	id, err := store.CreateUpstream(ctx, UpstreamConfig{DisplayName: &name, Labels: []string{"a", "b"}})
	requireMaintenanceError(t, err, nil)
	peerID, err := store.CreateUpstream(ctx, UpstreamConfig{DisplayName: &name, Labels: []string{"a", "b"}})
	requireMaintenanceError(t, err, nil)
	_, initial, err := store.GetUpstreamForEdit(ctx, id)
	requireMaintenanceError(t, err, nil)
	_, peer, err := store.GetUpstreamForEdit(ctx, peerID)
	requireMaintenanceError(t, err, nil)
	other := "B"
	requireMaintenanceError(t, store.UpdateUpstream(ctx, id, UpstreamEdit{DisplayName: patchField(peer.DisplayName, &other)}), ErrEditBaseline)
	requireMaintenanceError(t, store.UpdateUpstream(ctx, id, UpstreamEdit{DisplayName: patchField(initial.Labels, &other)}), ErrEditBaseline)
	foreignKeyMark := newEditSigningKey().mark("upstream", id, "display_name", &name)
	requireMaintenanceError(t, store.UpdateUpstream(ctx, id, UpstreamEdit{DisplayName: patchField(foreignKeyMark, &other)}), ErrEditBaseline)
	writer := openTestStore(t, ctx, config, ReadWrite)
	requireMaintenanceError(t, writer.UpdateUpstream(ctx, id, UpstreamEdit{DisplayName: patchField(initial.DisplayName, &other)}), nil)

	requireMaintenanceError(t, store.UpdateUpstream(ctx, id, UpstreamEdit{
		DisplayName: patchField(initial.DisplayName, &name), Labels: patchField(initial.Labels, []string{"changed"}),
	}), ErrEditBaseline)
	current, marks, err := store.GetUpstreamForEdit(ctx, id)
	requireMaintenanceError(t, err, nil)
	if current.DisplayName == nil || *current.DisplayName != other || marks.Labels != initial.Labels {
		t.Fatalf("partial update escaped failed edit: %+v", current)
	}
	requireMaintenanceError(t, store.UpdateUpstream(ctx, id, UpstreamEdit{
		DisplayName: patchField(marks.DisplayName, &name), Labels: patchField(marks.Labels, []string{" b ", "a", "a"}),
	}), nil)
	_, marks, err = store.GetUpstreamForEdit(ctx, id)
	requireMaintenanceError(t, err, nil)
	if marks.DisplayName != initial.DisplayName || marks.Labels != initial.Labels {
		t.Fatal("restored source field or normalized label set changed content mark")
	}
	requireMaintenanceError(t, store.UpdateUpstream(ctx, id, UpstreamEdit{
		DisplayName: patchField(initial.DisplayName, &other), Labels: patchField(initial.Labels, []string(nil)),
	}), ErrInvalidUpstream)
	requireMaintenanceError(t, store.UpdateUpstream(ctx, id, UpstreamEdit{Labels: patchField(initial.Labels, []string{})}), nil)
	addr, path := "https://example.test/api", "/responses"
	selector := NativeEndpoint{NativeVersionV1, OperationGenerate}
	response := marks.Connections[NativeResponses]
	requireMaintenanceError(t, store.UpdateUpstream(ctx, id, UpstreamEdit{Connections: map[NativeInterface]UpstreamConnectionEdit{
		NativeResponses: {Endpoints: map[NativeEndpoint]FieldEdit[*string]{selector: *patchField(response.Endpoints[selector], &path)}},
	}}), ErrInvalidUpstream)
	requireMaintenanceError(t, store.UpdateUpstream(ctx, id, UpstreamEdit{Connections: map[NativeInterface]UpstreamConnectionEdit{
		NativeResponses: {
			BaseURL:   patchField(response.BaseURL, &addr),
			Endpoints: map[NativeEndpoint]FieldEdit[*string]{selector: *patchField(response.Endpoints[selector], &path)},
		},
	}}), nil)
	current, marks, err = store.GetUpstreamForEdit(ctx, id)
	requireMaintenanceError(t, err, nil)
	if conn := current.Connections[NativeResponses]; conn.BaseURL != addr || conn.Endpoints[selector] != path || len(current.Labels) != 0 {
		t.Fatalf("upstream interface or labels = %+v", current)
	}
	requireMaintenanceError(t, store.UpdateUpstream(ctx, id, UpstreamEdit{Connections: map[NativeInterface]UpstreamConnectionEdit{
		NativeResponses: {
			BaseURL:   patchField(marks.Connections[NativeResponses].BaseURL, (*string)(nil)),
			Endpoints: map[NativeEndpoint]FieldEdit[*string]{selector: *patchField(marks.Connections[NativeResponses].Endpoints[selector], (*string)(nil))},
		},
	}}), nil)

	credentialID, err := store.CreateUpstreamCredential(ctx, NewUpstreamCredential{UpstreamID: id, Material: "secret-fixture-token"})
	requireMaintenanceError(t, err, nil)
	credential, secret, err := store.GetUpstreamCredentialForEdit(ctx, credentialID)
	requireMaintenanceError(t, err, nil)
	data, err := json.Marshal(credential)
	requireMaintenanceError(t, err, nil)
	if strings.Contains(string(data), "secret-fixture-token") || secret.Material == "" {
		t.Fatal("the edit read must contain a material mark and conceal the material")
	}
	requireMaintenanceError(t, store.UpdateUpstreamCredential(ctx, credentialID, UpstreamCredentialEdit{
		DisplayName: patchField(secret.DisplayName, &other),
		Authentication: map[NativeInterface]FieldEdit[*UpstreamAuth]{
			NativeResponses: *patchField(secret.Authentication[NativeResponses], &UpstreamAuth{Mode: UpstreamAuthBearer}),
		},
	}), nil)
	_, currentSecret, err := store.GetUpstreamCredentialForEdit(ctx, credentialID)
	requireMaintenanceError(t, err, nil)
	if currentSecret.Material != secret.Material {
		t.Fatal("unrelated metadata or authentication changed the material mark")
	}
	requireMaintenanceError(t, store.UpdateUpstreamCredential(ctx, credentialID, UpstreamCredentialEdit{
		Material: patchField(secret.Material, "invalid bearer"),
	}), ErrInvalidUpstreamCredential)
	requireMaintenanceError(t, store.UpdateUpstreamCredential(ctx, credentialID, UpstreamCredentialEdit{
		Material: patchField(secret.Material, "rotated-token"),
	}), nil)
	requireMaintenanceError(t, store.UpdateUpstreamCredential(ctx, credentialID, UpstreamCredentialEdit{
		DisplayName: patchField(currentSecret.DisplayName, &name), Material: patchField(secret.Material, "obsolete-token"),
	}), ErrEditBaseline)
	credential, _, err = store.GetUpstreamCredentialForEdit(ctx, credentialID)
	requireMaintenanceError(t, err, nil)
	if credential.DisplayName == nil || *credential.DisplayName != other || credential.UpstreamID != id {
		t.Fatal("credential edit changed fixed ownership or partially saved a name")
	}
}

func conditionOf(ids []int64, labels ...string) TargetConditionInput {
	return TargetConditionInput{ObjectMode: TargetObjectIDs, ObjectIDs: ids, Labels: &TargetLabelInput{Mode: TargetLabelAll, Values: labels}}
}

func testMaintenanceReferences(t *testing.T, ctx context.Context, store *Store) {
	upID, err := store.CreateUpstream(ctx, UpstreamConfig{})
	requireMaintenanceError(t, err, nil)
	otherUp, err := store.CreateUpstream(ctx, UpstreamConfig{})
	requireMaintenanceError(t, err, nil)
	oldCred, err := store.CreateUpstreamCredential(ctx, NewUpstreamCredential{UpstreamID: upID, Material: "old", Labels: []string{"prod"}})
	requireMaintenanceError(t, err, nil)
	otherCred, err := store.CreateUpstreamCredential(ctx, NewUpstreamCredential{UpstreamID: otherUp, Material: "other", Labels: []string{"prod"}})
	requireMaintenanceError(t, err, nil)
	profileID, err := store.CreateRequestProfile(ctx, NewRequestProfile{TargetSelection: &NewTargetSelection{
		Upstream: NewTargetRange{Exclude: []TargetConditionInput{{ObjectMode: TargetObjectIDs, ObjectIDs: []int64{upID, otherUp}}}},
		Credential: NewTargetRange{AllowMode: TargetAllowMatching, Allow: []TargetConditionInput{
			conditionOf([]int64{oldCred}, "prod"),
			conditionOf([]int64{oldCred}, "prod"),
			{ObjectMode: TargetObjectByUpstream, ObjectIDs: []int64{upID}, Labels: &TargetLabelInput{Mode: TargetLabelAny, Values: []string{"prod"}}},
			conditionOf([]int64{oldCred}, "prod"),
			conditionOf([]int64{oldCred}, "prod"),
		}},
	}})
	requireMaintenanceError(t, err, nil)
	profile, marks, err := store.GetRequestProfileForEdit(ctx, profileID)
	requireMaintenanceError(t, err, nil)
	c1, c2, dynamic := profile.TargetSelection.Credential.Allow[0].ID, profile.TargetSelection.Credential.Allow[1].ID, profile.TargetSelection.Credential.Allow[2].ID
	_, err = store.UpdateRequestProfile(ctx, profileID, RequestProfileEdit{
		CredentialAllowMode: patchField(marks.CredentialAllowMode, TargetAllowAll),
		EditConditions:      map[int64]TargetConditionEdit{c1: {Labels: patchField(marks.Conditions[c1].Labels, &TargetLabelInput{Mode: TargetLabelAll, Values: []string{"blue"}})}},
	})
	requireMaintenanceError(t, err, nil)
	_, err = store.UpdateRequestProfile(ctx, profileID, RequestProfileEdit{
		EditConditions: map[int64]TargetConditionEdit{c1: {Objects: patchField(marks.Conditions[c1].Objects, TargetObjectInput{TargetObjectIDs, []int64{oldCred, otherCred}})}},
	})
	requireMaintenanceError(t, err, nil)
	_, err = store.UpdateRequestProfile(ctx, profileID, RequestProfileEdit{
		EditConditions: map[int64]TargetConditionEdit{c2: {Objects: patchField(marks.Conditions[c2].Objects, TargetObjectInput{Mode: TargetObjectNone})}},
	})
	requireMaintenanceError(t, err, nil)
	_, err = store.UpdateRequestProfile(ctx, profileID, RequestProfileEdit{
		EditConditions: map[int64]TargetConditionEdit{c2: {Labels: patchField(marks.Conditions[c2].Labels, (*TargetLabelInput)(nil))}},
	})
	requireMaintenanceError(t, err, ErrInvalidRequestProfile)
	profile, current, err := store.GetRequestProfileForEdit(ctx, profileID)
	requireMaintenanceError(t, err, nil)
	if current.Conditions[c1].Labels == marks.Conditions[c1].Labels || current.Conditions[c2].Labels != marks.Conditions[c2].Labels ||
		current.Conditions[c1].Objects == marks.Conditions[c1].Objects {
		t.Fatal("condition fields did not preserve independent baselines")
	}
	newInput := NewUpstreamCredential{UpstreamID: upID, Material: "new"}
	baselineCounts := minimalAccessCounts(t, ctx, store)
	if id, err := store.CreateUpstreamCredentialAndReplace(ctx, oldCred, newInput, []CredentialReference{
		{profileID, c1, current.Conditions[c1].Objects}, {profileID, dynamic, current.Conditions[dynamic].Objects},
	}); id != 0 || !errors.Is(err, ErrEditBaseline) {
		t.Fatalf("invalid selected replacement = %d, %v", id, err)
	}
	if minimalAccessCounts(t, ctx, store) != baselineCounts {
		t.Fatal("failed replacement leaked writes")
	}
	secondSelected := profile.TargetSelection.Credential.Allow[3].ID
	unselected := profile.TargetSelection.Credential.Allow[4].ID
	selected := []CredentialReference{
		{profileID, c1, current.Conditions[c1].Objects},
		{profileID, secondSelected, current.Conditions[secondSelected].Objects},
	}
	// Fail the second selected member insert, after the new credential and
	// first selected member have already been written in the transaction.
	removeFault := failSecondReplacement(t, ctx, store, secondSelected)
	newID, err := store.CreateUpstreamCredentialAndReplace(ctx, oldCred, newInput, selected)
	if newID != 0 || err == nil || !strings.Contains(err.Error(), "insert request profile condition object") {
		t.Fatalf("mid-transaction replacement failure = %d, %v", newID, err)
	}
	removeFault()
	afterFailure, err := store.GetRequestProfile(ctx, profileID)
	requireMaintenanceError(t, err, nil)
	if !reflect.DeepEqual(profile, afterFailure) || minimalAccessCounts(t, ctx, store) != baselineCounts {
		t.Fatal("failed second selected write changed the references or created a credential")
	}

	newID, err = store.CreateUpstreamCredentialAndReplace(ctx, oldCred, newInput, selected)
	requireMaintenanceError(t, err, nil)
	profile, current, err = store.GetRequestProfileForEdit(ctx, profileID)
	requireMaintenanceError(t, err, nil)
	allow := profile.TargetSelection.Credential.Allow
	if allow[0].ID != c1 || !slices.Equal(allow[0].ObjectIDs, []int64{otherCred, newID}) || !slices.Equal(allow[0].Labels.Values, []string{"blue"}) ||
		allow[1].ID != c2 || !slices.Equal(allow[2].ObjectIDs, []int64{upID}) ||
		allow[3].ID != secondSelected || !slices.Equal(allow[3].ObjectIDs, []int64{newID}) ||
		allow[4].ID != unselected || !slices.Equal(allow[4].ObjectIDs, []int64{oldCred}) {
		t.Fatalf("selected replacement changed another input: %+v", allow)
	}
	requireMaintenanceError(t, store.DeleteUpstreamCredential(ctx, oldCred), nil)
	profile, err = store.GetRequestProfile(ctx, profileID)
	requireMaintenanceError(t, err, nil)
	cleared := profile.TargetSelection.Credential.Allow[4]
	if cleared.ID != unselected || cleared.ObjectMode != TargetObjectIDs || len(cleared.ObjectIDs) != 0 ||
		!slices.Equal(cleared.Labels.Values, []string{"prod"}) {
		t.Fatalf("last explicit credential deletion lost the condition or empty limitation: %+v", cleared)
	}
	requireMaintenanceError(t, store.DeleteUpstream(ctx, upID), nil)
	profile, current, err = store.GetRequestProfileForEdit(ctx, profileID)
	requireMaintenanceError(t, err, nil)
	allow = profile.TargetSelection.Credential.Allow
	if !slices.Equal(allow[0].ObjectIDs, []int64{otherCred}) || allow[2].ObjectMode != TargetObjectByUpstream ||
		len(allow[2].ObjectIDs) != 0 || !slices.Equal(allow[2].Labels.Values, []string{"prod"}) ||
		!slices.Equal(profile.TargetSelection.Upstream.Exclude[0].ObjectIDs, []int64{otherUp}) {
		t.Fatalf("upstream removal widened or destroyed another condition: %+v", profile)
	}

	added, err := store.UpdateRequestProfile(ctx, profileID, RequestProfileEdit{
		CredentialAllowMode: patchField(current.CredentialAllowMode, TargetAllowMatching),
		DeleteConditions:    []int64{c1},
		AddConditions:       []NewTargetCondition{{Dimension: TargetCredential, Effect: TargetAllow, Input: conditionOf([]int64{otherCred}, "blue")}},
	})
	requireMaintenanceError(t, err, nil)
	if len(added) != 1 || added[0] == c1 {
		t.Fatalf("created condition identity = %v, deleted identity = %d", added, c1)
	}
	keyID, originalMaterial, err := store.CreateGatewayKey(ctx, NewGatewayKey{RequestProfileID: profileID})
	requireMaintenanceError(t, err, nil)
	otherKey, _, err := store.CreateGatewayKey(ctx, NewGatewayKey{RequestProfileID: profileID})
	requireMaintenanceError(t, err, nil)
	err = store.DeleteRequestProfile(ctx, profileID)
	var used *RequestProfileInUseError
	if !errors.Is(err, ErrRequestProfileInUse) || !errors.As(err, &used) || !slices.Equal(used.GatewayKeyIDs, []int64{keyID, otherKey}) {
		t.Fatalf("expected both key references, got %v", err)
	}
	dest, err := store.CreateRequestProfile(ctx, NewRequestProfile{TargetSelection: &NewTargetSelection{}})
	requireMaintenanceError(t, err, nil)
	_, keyMarks, err := store.GetGatewayKeyForEdit(ctx, keyID)
	requireMaintenanceError(t, err, nil)
	requireMaintenanceError(t, store.UpdateGatewayKey(ctx, keyID, GatewayKeyEdit{RequestProfileID: patchField(keyMarks.RequestProfileID, dest)}), nil)
	key, _, err := store.GetGatewayKeyForEdit(ctx, keyID)
	requireMaintenanceError(t, err, nil)
	if key.ID != keyID || key.RequestProfileID != dest {
		t.Fatalf("rebind did not preserve key identity: %+v", key)
	}
	prefix := schemaPrefix(store.driver.Dialect())
	var storedMaterial string
	var storedDigest []byte
	err = store.driver.DB().QueryRowContext(ctx, fmt.Sprintf(
		"SELECT material, material_digest FROM %srelay_gateway_keys WHERE id = %d", prefix, keyID)).
		Scan(&storedMaterial, &storedDigest)
	requireMaintenanceError(t, err, nil)
	originalDigest := sha256.Sum256([]byte(originalMaterial))
	if storedMaterial != originalMaterial || !slices.Equal(storedDigest, originalDigest[:]) {
		t.Fatal("rebind changed the stored gateway key or its digest")
	}
	requireMaintenanceError(t, store.DeleteGatewayKey(ctx, otherKey), nil)
	requireMaintenanceError(t, store.DeleteRequestProfile(ctx, profileID), nil)
	_, err = store.GetRequestProfile(ctx, profileID)
	requireMaintenanceError(t, err, ErrRequestProfileNotFound)
}

func failSecondReplacement(t *testing.T, ctx context.Context, store *Store, conditionID int64) func() {
	t.Helper()
	if store.driver.Dialect() == dialect.Postgres {
		execTestSQL(t, ctx, store, `CREATE FUNCTION public.fail_second_replacement() RETURNS trigger LANGUAGE plpgsql
			AS $$ BEGIN RAISE EXCEPTION 'test replacement error'; END; $$`)
		execTestSQL(t, ctx, store, fmt.Sprintf(`CREATE TRIGGER fail_second_replacement
			BEFORE INSERT ON public.relay_request_profile_condition_objects
			FOR EACH ROW WHEN (NEW.condition_id = %d) EXECUTE FUNCTION public.fail_second_replacement()`, conditionID))
		return func() {
			execTestSQL(t, ctx, store, "DROP TRIGGER fail_second_replacement ON public.relay_request_profile_condition_objects")
			execTestSQL(t, ctx, store, "DROP FUNCTION public.fail_second_replacement()")
		}
	}
	execTestSQL(t, ctx, store, fmt.Sprintf(`CREATE TRIGGER main.fail_second_replacement
		BEFORE INSERT ON relay_request_profile_condition_objects WHEN NEW.condition_id = %d
		BEGIN SELECT RAISE(ABORT, 'test replacement error'); END`, conditionID))
	return func() { execTestSQL(t, ctx, store, "DROP TRIGGER main.fail_second_replacement") }
}

func testMaintenanceLabelRename(t *testing.T, ctx context.Context, store *Store) {
	upID, err := store.CreateUpstream(ctx, UpstreamConfig{Labels: []string{"rename-me"}})
	requireMaintenanceError(t, err, nil)
	credID, err := store.CreateUpstreamCredential(ctx, NewUpstreamCredential{UpstreamID: upID, Material: "label-key", Labels: []string{"rename-me"}})
	requireMaintenanceError(t, err, nil)
	profileID, err := store.CreateRequestProfile(ctx, NewRequestProfile{TargetSelection: &NewTargetSelection{
		Upstream: NewTargetRange{Allow: []TargetConditionInput{
			conditionOf([]int64{}, "rename-me", "other"),
			conditionOf([]int64{}, "taken"),
		}},
	}})
	requireMaintenanceError(t, err, nil)
	for _, pair := range [][2]string{{" taken ", "taken"}, {"missing", "taken"}} {
		noOp := LabelRename{RenameUpstreamLabels, pair[0], pair[1]}
		preview, err := store.PreviewLabelRename(ctx, noOp)
		requireMaintenanceError(t, err, nil)
		requireMaintenanceError(t, store.RenameTargetLabel(ctx, noOp, preview.Baseline), nil)
	}
	_, err = store.PreviewLabelRename(ctx, LabelRename{RenameUpstreamLabels, "rename-me", "taken"})
	requireMaintenanceError(t, err, ErrLabelRenameTargetInUse)
	rename := LabelRename{RenameUpstreamLabels, " rename-me ", "renamed"}
	preview, err := store.PreviewLabelRename(ctx, rename)
	requireMaintenanceError(t, err, nil)
	if len(preview.Uses) != 2 || preview.Uses[0].Condition || !preview.Uses[1].Condition {
		t.Fatalf("rename did not include the dormant, zero-match condition: %+v", preview.Uses)
	}
	another, err := store.CreateUpstream(ctx, UpstreamConfig{Labels: []string{"rename-me"}})
	requireMaintenanceError(t, err, nil)
	requireMaintenanceError(t, store.RenameTargetLabel(ctx, rename, preview.Baseline), ErrEditBaseline)
	preview, err = store.PreviewLabelRename(ctx, rename)
	requireMaintenanceError(t, err, nil)
	_, anotherMarks, err := store.GetUpstreamForEdit(ctx, another)
	requireMaintenanceError(t, err, nil)
	title := "metadata"
	requireMaintenanceError(t, store.UpdateUpstream(ctx, another, UpstreamEdit{DisplayName: patchField(anotherMarks.DisplayName, &title)}), nil)
	requireMaintenanceError(t, store.RenameTargetLabel(ctx, rename, preview.Baseline), nil)
	up, err := store.GetUpstream(ctx, upID)
	requireMaintenanceError(t, err, nil)
	creds, err := store.GetUpstreamCredential(ctx, credID)
	requireMaintenanceError(t, err, nil)
	profile, err := store.GetRequestProfile(ctx, profileID)
	requireMaintenanceError(t, err, nil)
	if !slices.Equal(up.Labels, []string{"renamed"}) || !slices.Equal(creds.Labels, []string{"rename-me"}) ||
		!slices.Equal(profile.TargetSelection.Upstream.Allow[0].Labels.Values, []string{"other", "renamed"}) {
		t.Fatalf("rename used the wrong source or scope: %v %v %+v", up.Labels, creds.Labels, profile)
	}
}

func testMaintenanceCommit(t *testing.T, ctx context.Context, store *Store) {
	id, err := store.CreateUpstream(ctx, UpstreamConfig{})
	requireMaintenanceError(t, err, nil)
	_, marks, err := store.GetUpstreamForEdit(ctx, id)
	requireMaintenanceError(t, err, nil)
	engine := store.driver.Dialect()
	prefix := schemaPrefix(engine)
	table := prefix + "relay_upstreams"
	references := table
	if engine == dialect.SQLite {
		references = "relay_upstreams"
	}
	execTestSQL(t, ctx, store, "CREATE TABLE "+prefix+"relay_test_maintenance_commit (upstream_id BIGINT REFERENCES "+
		references+"(id) DEFERRABLE INITIALLY DEFERRED)")
	if engine == dialect.Postgres {
		execTestSQL(t, ctx, store, `CREATE FUNCTION public.reject_maintenance_commit() RETURNS trigger LANGUAGE plpgsql
			AS $$ BEGIN INSERT INTO public.relay_test_maintenance_commit VALUES (-1); RETURN NEW; END; $$`)
		execTestSQL(t, ctx, store, `CREATE TRIGGER reject_maintenance_commit AFTER UPDATE ON public.relay_upstreams
			FOR EACH ROW WHEN (NEW.display_name = 'reject commit') EXECUTE FUNCTION public.reject_maintenance_commit()`)
		execTestSQL(t, ctx, store, `CREATE FUNCTION public.unconfirmed_maintenance_commit() RETURNS trigger LANGUAGE plpgsql
			AS $$ BEGIN RAISE EXCEPTION 'test commit error'; END; $$`)
		execTestSQL(t, ctx, store, `CREATE CONSTRAINT TRIGGER unconfirmed_maintenance_commit
			AFTER UPDATE ON public.relay_upstreams DEFERRABLE INITIALLY DEFERRED
			FOR EACH ROW WHEN (NEW.display_name = 'unconfirmed commit') EXECUTE FUNCTION public.unconfirmed_maintenance_commit()`)
		unconfirmed := "unconfirmed commit"
		requireMaintenanceError(t, store.UpdateUpstream(ctx, id, UpstreamEdit{DisplayName: patchField(marks.DisplayName, &unconfirmed)}), ErrCommitOutcomeUnknown)
	} else {
		execTestSQL(t, ctx, store, `CREATE TRIGGER main.reject_maintenance_commit AFTER UPDATE ON relay_upstreams
			WHEN NEW.display_name = 'reject commit' BEGIN INSERT INTO relay_test_maintenance_commit VALUES (-1); END`)
	}
	rejected := "reject commit"
	requireMaintenanceError(t, store.UpdateUpstream(ctx, id, UpstreamEdit{
		DisplayName: patchField(marks.DisplayName, &rejected), Labels: patchField(marks.Labels, []string{"rollback"}),
	}), ErrCommitRejected)
	current, after, err := store.GetUpstreamForEdit(ctx, id)
	requireMaintenanceError(t, err, nil)
	if current.DisplayName != nil || after.Labels != marks.Labels || after.DisplayName != marks.DisplayName {
		t.Fatalf("rejected commit changed persisted data: %+v", current)
	}
}

func TestMaintenanceDirectSQL(t *testing.T) {
	testMaintenanceDatabases(t, func(t *testing.T, config Config) {
		ctx, store := maintenanceStore(t, config)
		engine := store.driver.Dialect()
		upID, err := store.CreateUpstream(ctx, UpstreamConfig{Labels: []string{"old"}})
		requireMaintenanceError(t, err, nil)
		otherID, err := store.CreateUpstream(ctx, UpstreamConfig{})
		requireMaintenanceError(t, err, nil)
		profileID, err := store.CreateRequestProfile(ctx, NewRequestProfile{TargetSelection: &NewTargetSelection{
			Credential: NewTargetRange{Allow: []TargetConditionInput{{ObjectMode: TargetObjectIDs, ObjectIDs: []int64{}}}},
		}})
		requireMaintenanceError(t, err, nil)
		profile, err := store.GetRequestProfile(ctx, profileID)
		requireMaintenanceError(t, err, nil)
		conditionID := profile.TargetSelection.Credential.Allow[0].ID
		prefix := schemaPrefix(engine)
		rename := LabelRename{RenameUpstreamLabels, "old", "reserved"}
		preview, err := store.PreviewLabelRename(ctx, rename)
		requireMaintenanceError(t, err, nil)
		// The new target exists only in external writes after the preview.
		execTestSQL(t, ctx, store, fmt.Sprintf(`UPDATE %srelay_upstreams SET labels = '["reserved"]' WHERE id = %d`, prefix, otherID))
		requireMaintenanceError(t, store.RenameTargetLabel(ctx, rename, preview.Baseline), ErrLabelRenameTargetInUse)

		direct, err := store.driver.DB().BeginTx(ctx, nil)
		requireMaintenanceError(t, err, nil)
		defer direct.Rollback()
		var inserted int64
		requireMaintenanceError(t, direct.QueryRowContext(ctx, fmt.Sprintf(
			"INSERT INTO %srelay_upstream_credentials (upstream_id, material) VALUES (%d, 'direct') RETURNING id", prefix, upID)).Scan(&inserted), nil)
		_, err = direct.ExecContext(ctx, fmt.Sprintf(
			"INSERT INTO %srelay_request_profile_condition_objects (condition_id, credential_id) VALUES (%d, %d)", prefix, conditionID, inserted))
		requireMaintenanceError(t, err, nil)
		started, finished := make(chan struct{}), make(chan error, 1)
		go func() {
			close(started)
			finished <- store.DeleteUpstream(ctx, upID)
		}()
		<-started
		if engine == dialect.Postgres {
			waitForMaintenanceLock(t, ctx, store)
		}
		requireMaintenanceError(t, direct.Commit(), nil)
		requireMaintenanceError(t, <-finished, nil)
		_, err = store.GetUpstreamCredential(ctx, inserted)
		requireMaintenanceError(t, err, ErrUpstreamCredentialNotFound)
		profile, err = store.GetRequestProfile(ctx, profileID)
		requireMaintenanceError(t, err, nil)
		if condition := profile.TargetSelection.Credential.Allow[0]; condition.ID != conditionID ||
			len(condition.ObjectIDs) != 0 || condition.ObjectMode != TargetObjectIDs {
			t.Fatalf("concurrent explicit reference did not retain the empty restriction: %+v", condition)
		}
	})
}

func waitForMaintenanceLock(t *testing.T, ctx context.Context, store *Store) {
	t.Helper()
	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	poll := time.NewTicker(20 * time.Millisecond)
	defer poll.Stop()
	for {
		var waiting bool
		err := store.driver.DB().QueryRowContext(waitCtx, `SELECT EXISTS (
			SELECT 1 FROM pg_catalog.pg_locks
			WHERE database = (SELECT oid FROM pg_catalog.pg_database WHERE datname = current_database())
				AND mode = 'ShareRowExclusiveLock' AND NOT granted)`).Scan(&waiting)
		requireMaintenanceError(t, err, nil)
		if waiting {
			return
		}
		select {
		case <-waitCtx.Done():
			t.Fatal("maintenance did not wait for the concurrent direct SQL transaction")
		case <-poll.C:
		}
	}
}

func TestMaintenanceInvalidMaterialEncoding(t *testing.T) {
	ctx, store := maintenanceStore(t, Config{SQLitePath: filepath.Join(t.TempDir(), "invalid_material.db")})
	upID, err := store.CreateUpstream(ctx, UpstreamConfig{})
	requireMaintenanceError(t, err, nil)
	id, err := store.CreateUpstreamCredential(ctx, NewUpstreamCredential{UpstreamID: upID, Material: "\uFFFD"})
	requireMaintenanceError(t, err, nil)
	_, marks, err := store.GetUpstreamCredentialForEdit(ctx, id)
	requireMaintenanceError(t, err, nil)
	execTestSQL(t, ctx, store, fmt.Sprintf("UPDATE relay_upstream_credentials SET material = CAST(X'FF' AS TEXT) WHERE id = %d", id))
	requireMaintenanceError(t, store.UpdateUpstreamCredential(ctx, id, UpstreamCredentialEdit{Material: patchField(marks.Material, "new-token")}), ErrUnverifiedDatabase)
}
