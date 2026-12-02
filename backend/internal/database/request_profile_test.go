package database

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
	"time"

	"entgo.io/ent/dialect"
)

func TestRequestProfile(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		testRequestProfile(t, Config{SQLitePath: filepath.Join(t.TempDir(), "profiles.db")})
	})
	t.Run("postgres", func(t *testing.T) {
		dsn := os.Getenv("RELAY_LEAF_TEST_POSTGRES_DSN")
		if dsn == "" {
			t.Skip("RELAY_LEAF_TEST_POSTGRES_DSN is unset")
		}
		testRequestProfile(t, Config{Engine: dialect.Postgres, PostgresURL: isolatedPostgresDSN(t, dsn)})
	})
}

func testRequestProfile(t *testing.T, config Config) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	store := openTestStore(t, ctx, config, ReadWriteCreate)
	minimal := NewRequestProfile{TargetSelection: &NewTargetSelection{}}
	if id, err := store.CreateRequestProfile(ctx, minimal); id != 0 || !errors.Is(err, ErrDatabaseUninitialized) {
		t.Fatalf("create profile in an empty database = %d, %v", id, err)
	}
	if _, err := store.GetRequestProfile(ctx, 1); !errors.Is(err, ErrDatabaseUninitialized) {
		t.Fatalf("read profile in an empty database = %v", err)
	}
	if err := store.Initialize(ctx, "admin", []byte("fixture password")); err != nil {
		t.Fatal(err)
	}
	reader := openTestStore(t, ctx, config, ReadOnly)
	if _, err := reader.GetRequestProfile(ctx, 1); !errors.Is(err, ErrRequestProfileNotFound) {
		t.Fatalf("read unknown profile = %v", err)
	}
	if id, err := reader.CreateRequestProfile(ctx, minimal); id != 0 || !errors.Is(err, ErrDatabaseReadOnly) {
		t.Fatalf("create using read-only store = %d, %v", id, err)
	}

	createProfile := func(input NewRequestProfile) RequestProfile {
		t.Helper()
		id, err := store.CreateRequestProfile(ctx, input)
		if err != nil || id <= 0 {
			t.Fatalf("create profile = %d, %v", id, err)
		}
		profile, err := reader.GetRequestProfile(ctx, id)
		if err != nil || profile.ID != id || !reflect.DeepEqual(profile.DisplayName, input.DisplayName) {
			t.Fatalf("read profile = %+v, %v", profile, err)
		}
		return profile
	}
	matcherFor := func(profile RequestProfile) TargetMatcher {
		t.Helper()
		matcher, err := profile.TargetSelection.Matcher()
		if err != nil {
			t.Fatal(err)
		}
		return matcher
	}
	unrestricted := createProfile(minimal)
	if unrestricted.TargetSelection.Upstream.AllowMode != TargetAllowAll || unrestricted.TargetSelection.Credential.AllowMode != TargetAllowAll {
		t.Fatalf("default target selection = %+v", unrestricted.TargetSelection)
	}
	zero := createProfile(NewRequestProfile{TargetSelection: &NewTargetSelection{Upstream: NewTargetRange{AllowMode: TargetAllowMatching}}})
	if zero.TargetSelection.Upstream.AllowMode != TargetAllowMatching || len(zero.TargetSelection.Upstream.Allow) != 0 {
		t.Fatalf("explicit empty allow range = %+v", zero.TargetSelection.Upstream)
	}

	createUpstream := func(labels ...string) Upstream {
		t.Helper()
		id, err := store.CreateUpstream(ctx, UpstreamConfig{Labels: labels})
		if err != nil {
			t.Fatal(err)
		}
		upstream, err := reader.GetUpstream(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return upstream
	}
	createCredential := func(owner Upstream, labels ...string) UpstreamCredential {
		t.Helper()
		id, err := store.CreateUpstreamCredential(ctx, NewUpstreamCredential{UpstreamID: owner.ID, Material: "fixture", Labels: labels})
		if err != nil {
			t.Fatal(err)
		}
		credential, err := reader.GetUpstreamCredential(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return credential
	}
	u1 := createUpstream("生产, 一", "prod", "extra")
	u2 := createUpstream("prod", "blocked")
	u3 := createUpstream("prod", "生产, 一", "active")
	u4 := createUpstream("active")
	c1 := createCredential(u1, "active", "expired")
	c2 := createCredential(u2, "active")
	c3 := createCredential(u3, "active")
	c4 := createCredential(u4, "active")
	allowedUpstream := TargetConditionInput{ObjectMode: TargetObjectIDs, ObjectIDs: []int64{u3.ID, u2.ID, u1.ID, u3.ID},
		Labels: &TargetLabelInput{Values: []string{"\u3000生产, 一", " prod ", "生产, 一"}}}
	name := "  配置  "
	input := NewRequestProfile{DisplayName: &name, TargetSelection: &NewTargetSelection{
		Upstream: NewTargetRange{
			AllowMode: TargetAllowMatching,
			Allow:     []TargetConditionInput{allowedUpstream, allowedUpstream, {Labels: &TargetLabelInput{Values: []string{"blocked"}}}},
			Exclude:   []TargetConditionInput{{Labels: &TargetLabelInput{Mode: TargetLabelAny, Values: []string{"blocked", "disabled"}}}},
		},
		Credential: NewTargetRange{
			AllowMode: TargetAllowMatching,
			Allow: []TargetConditionInput{
				{ObjectMode: TargetObjectIDs, ObjectIDs: []int64{c1.ID, c2.ID, c4.ID}},
				{ObjectMode: TargetObjectIDs, Labels: &TargetLabelInput{Values: []string{"active"}}},
				{ObjectMode: TargetObjectByUpstream, ObjectIDs: []int64{u3.ID}, Labels: &TargetLabelInput{Mode: TargetLabelAny, Values: []string{"active", "trial"}}},
			},
			Exclude: []TargetConditionInput{
				{Labels: &TargetLabelInput{Values: []string{"expired"}}},
				{Labels: &TargetLabelInput{Values: []string{}}},
			},
		},
	}}
	profile := createProfile(input)
	selection := profile.TargetSelection
	matcher := matcherFor(profile)
	if len(selection.Upstream.Allow) != 3 || len(selection.Upstream.Exclude) != 1 ||
		len(selection.Credential.Allow) != 3 || len(selection.Credential.Exclude) != 2 {
		t.Fatalf("read four condition groups = %+v", selection)
	}
	a, b := selection.Upstream.Allow[0], selection.Upstream.Allow[1]
	if a.ID <= 0 || b.ID <= 0 || a.ID == b.ID || !reflect.DeepEqual(a.TargetConditionInput, b.TargetConditionInput) ||
		!reflect.DeepEqual(a.ObjectIDs, []int64{u1.ID, u2.ID, u3.ID}) ||
		!reflect.DeepEqual(a.Labels, &TargetLabelInput{Mode: TargetLabelAll, Values: []string{"prod", "生产, 一"}}) {
		t.Fatalf("read distinct conditions with equal unordered values = %+v and %+v", a, b)
	}
	if saved := selection.Credential.Allow[1]; saved.ObjectMode != TargetObjectIDs || saved.ObjectIDs == nil || len(saved.ObjectIDs) != 0 {
		t.Fatalf("read explicit empty object limit = %+v", saved)
	}
	if labels := selection.Credential.Exclude[1].Labels; labels == nil || labels.Mode != TargetLabelAll || labels.Values == nil || len(labels.Values) != 0 {
		t.Fatalf("read explicit empty label limit = %+v", labels)
	}
	if saved, err := reader.GetRequestProfile(ctx, profile.ID); err != nil || !reflect.DeepEqual(saved, profile) {
		t.Fatalf("reread profile with stable conditions = %+v, %v", saved, err)
	}
	if duplicate := createProfile(input); duplicate.ID == profile.ID || duplicate.TargetSelection.Upstream.Allow[0].ID == a.ID {
		t.Fatalf("profile and condition identity reused = %+v", duplicate)
	}

	c5 := createCredential(u3, "trial")
	c6 := createCredential(u3)
	c7 := createCredential(u1, "active")
	c8 := createCredential(u3, "Active")
	for _, test := range []struct {
		name       string
		upstream   Upstream
		credential UpstreamCredential
		want       bool
	}{
		{"credential exclusion overrides explicit ID", u1, c1, false},
		{"upstream exclusion overrides alternate allow", u2, c2, false},
		{"existing credential matches selected owning upstream", u3, c3, true},
		{"credential allowed but upstream outside scope", u4, c4, false},
		{"new credential matches selected owning upstream", u3, c5, true},
		{"credential does not inherit upstream label", u3, c6, false},
		{"empty ID set remains closed despite matching label", u1, c7, false},
		{"credential labels compare exact case", u3, c8, false},
		{"credential owned by another upstream", u1, c3, false},
	} {
		if got := matcher.Matches(test.upstream, test.credential); got != test.want {
			t.Errorf("%s: Matches = %v, want %v", test.name, got, test.want)
		}
	}
	if matcherFor(zero).Matches(u3, c3) || !matcherFor(unrestricted).Matches(u3, c3) {
		t.Fatal("explicit empty allow range and default unrestricted mode must differ")
	}
	inactive := createProfile(NewRequestProfile{TargetSelection: &NewTargetSelection{
		Upstream: NewTargetRange{Allow: []TargetConditionInput{{ObjectMode: TargetObjectIDs, ObjectIDs: []int64{u1.ID}}}},
	}})
	if len(inactive.TargetSelection.Upstream.Allow) != 1 || !matcherFor(inactive).Matches(u3, c3) {
		t.Fatal("unrestricted allow mode must retain its saved conditions without applying them")
	}
	allLabels := createProfile(NewRequestProfile{TargetSelection: &NewTargetSelection{
		Upstream: NewTargetRange{AllowMode: TargetAllowMatching, Allow: []TargetConditionInput{allowedUpstream}},
	}})
	if !matcherFor(allLabels).Matches(u1, c1) || matcherFor(allLabels).Matches(u2, c2) {
		t.Fatal("label ALL requires every specified label and accepts extra labels")
	}

	testRequestProfileInvalid(t, ctx, store, u1.ID, c1.ID)
	prefix := schemaPrefix(store.driver.Dialect())
	latest := createProfile(minimal)
	execTestSQL(t, ctx, store, "DELETE FROM "+prefix+"relay_request_profiles WHERE id = "+strconv.FormatInt(latest.ID, 10))
	if _, err := reader.GetRequestProfile(ctx, latest.ID); !errors.Is(err, ErrRequestProfileNotFound) {
		t.Fatalf("read deleted profile ID = %v", err)
	}
	if next := createProfile(minimal); next.ID <= latest.ID {
		t.Fatalf("profile ID reused after deletion: %d after %d", next.ID, latest.ID)
	}
	if store.driver.Dialect() == dialect.SQLite {
		corrupt := createProfile(NewRequestProfile{TargetSelection: &NewTargetSelection{
			Credential: NewTargetRange{Exclude: []TargetConditionInput{{ObjectMode: TargetObjectIDs, ObjectIDs: []int64{c1.ID}}}},
		}})
		testRequestProfileBrokenReference(t, ctx, store, reader, corrupt)
	}
}

func testRequestProfileBrokenReference(t *testing.T, ctx context.Context, store, reader *Store, profile RequestProfile) {
	t.Helper()
	keyID, _, err := store.CreateGatewayKey(ctx, NewGatewayKey{RequestProfileID: profile.ID})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := store.driver.DB().Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	exec := func(query string, args ...any) sql.Result {
		t.Helper()
		result, err := conn.ExecContext(ctx, query, args...)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	conditionID := profile.TargetSelection.Credential.Exclude[0].ID
	credentialID := profile.TargetSelection.Credential.Exclude[0].ObjectIDs[0]
	const invalidID int64 = 10000
	t.Run("malformed label encoding", func(t *testing.T) {
		defer exec("UPDATE relay_request_profile_conditions SET label_mode = 'none', labels = '[]' WHERE id = ?", conditionID)
		for _, malformed := range [][]byte{
			{'[', '"', 0xff, '"', ']'},
			[]byte("[\"\\ud800\"]"),
		} {
			exec("UPDATE relay_request_profile_conditions SET label_mode = 'any', labels = ? WHERE id = ?", malformed, conditionID)
			if _, err := reader.GetRequestProfile(ctx, profile.ID); !errors.Is(err, ErrUnverifiedDatabase) {
				t.Fatalf("read profile with malformed label %q = %v", malformed, err)
			}
		}
	})
	t.Run("dangling credential reference", func(t *testing.T) {
		exec("PRAGMA foreign_keys = OFF")
		defer exec("PRAGMA foreign_keys = ON")
		defer exec("UPDATE relay_request_profile_condition_objects SET credential_id = ? WHERE condition_id = ?", credentialID, conditionID)
		result := exec("UPDATE relay_request_profile_condition_objects SET credential_id = ? WHERE condition_id = ?", invalidID, conditionID)
		if changed, err := result.RowsAffected(); err != nil || changed != 1 {
			t.Fatalf("corrupt fixture changed %d reference rows, %v", changed, err)
		}
		if _, err := reader.GetRequestProfile(ctx, profile.ID); !errors.Is(err, ErrUnverifiedDatabase) {
			t.Fatalf("read profile with dangling credential exclusion = %v", err)
		}
		if id, material, err := store.CreateGatewayKey(ctx, NewGatewayKey{RequestProfileID: profile.ID}); id != 0 || material != "" || !errors.Is(err, ErrUnverifiedDatabase) {
			t.Fatalf("create key with dangling credential exclusion = ID %d, material set %t, error %v", id, material != "", err)
		}
	})
	t.Run("member row missing both targets", func(t *testing.T) {
		exec("PRAGMA ignore_check_constraints = ON")
		defer exec("PRAGMA ignore_check_constraints = OFF")
		defer exec("UPDATE relay_request_profile_condition_objects SET credential_id = ? WHERE condition_id = ?", credentialID, conditionID)
		result := exec("UPDATE relay_request_profile_condition_objects SET credential_id = NULL WHERE condition_id = ?", conditionID)
		if changed, err := result.RowsAffected(); err != nil || changed != 1 {
			t.Fatalf("corrupt fixture changed %d reference rows, %v", changed, err)
		}
		if _, err := reader.GetRequestProfile(ctx, profile.ID); !errors.Is(err, ErrUnverifiedDatabase) {
			t.Fatalf("read profile with missing exclusion reference = %v", err)
		}
	})
	t.Run("dangling gateway key profile and credential owner", func(t *testing.T) {
		exec("PRAGMA foreign_keys = OFF")
		defer exec("PRAGMA foreign_keys = ON")
		exec("UPDATE relay_gateway_keys SET request_profile_id = ? WHERE id = ?", invalidID, keyID)
		exec("UPDATE relay_upstream_credentials SET upstream_id = ? WHERE id = ?", invalidID, credentialID)
		if _, err := reader.GetGatewayKey(ctx, keyID); !errors.Is(err, ErrUnverifiedDatabase) {
			t.Fatalf("read key with missing profile = %v", err)
		}
		if _, err := reader.GetUpstreamCredential(ctx, credentialID); !errors.Is(err, ErrUnverifiedDatabase) {
			t.Fatalf("read credential with missing upstream = %v", err)
		}
		if _, err := reader.GetRequestProfile(ctx, profile.ID); !errors.Is(err, ErrUnverifiedDatabase) {
			t.Fatalf("read profile with orphaned credential exclusion = %v", err)
		}
		if id, material, err := store.CreateGatewayKey(ctx, NewGatewayKey{RequestProfileID: profile.ID}); id != 0 || material != "" || !errors.Is(err, ErrUnverifiedDatabase) {
			t.Fatalf("create key with orphaned credential exclusion = ID %d, material set %t, error %v", id, material != "", err)
		}
	})
}

func TestTargetMatcher(t *testing.T) {
	upstream := Upstream{ID: 1}
	credential := UpstreamCredential{ID: 2, UpstreamID: upstream.ID, Labels: []string{"restricted"}}
	selection := TargetSelection{Upstream: TargetRange{AllowMode: TargetAllowAll}, Credential: TargetRange{
		AllowMode: TargetAllowAll,
		Exclude: []TargetCondition{{ID: 1, TargetConditionInput: TargetConditionInput{
			ObjectMode: TargetObjectNone, Labels: &TargetLabelInput{Mode: TargetLabelAny, Values: []string{"restricted"}},
		}}},
	}}
	matcher, err := selection.Matcher()
	if err != nil || matcher.Matches(upstream, credential) {
		t.Fatalf("match valid declaration with credential exclusion = %v, %v", matcher.Matches(upstream, credential), err)
	}
	condition := &selection.Credential.Exclude[0]
	condition.Labels.Values[0] = "other"
	condition.Labels.Mode = "invalid"
	condition.ObjectIDs = []int64{credential.ID}
	if matcher.Matches(upstream, credential) {
		t.Fatal("existing matcher changed after the declaration was edited")
	}
	for _, test := range []struct {
		name string
		edit func()
	}{
		{"unknown label mode", func() { condition.ObjectIDs = nil }},
		{"object IDs without an object restriction", func() {
			condition.Labels.Mode = TargetLabelAny
			condition.ObjectIDs = []int64{credential.ID}
		}},
	} {
		test.edit()
		if matcher, err := selection.Matcher(); !errors.Is(err, ErrInvalidRequestProfile) || matcher.Matches(upstream, credential) {
			t.Errorf("%s: match invalid declaration = %v, %v", test.name, matcher.Matches(upstream, credential), err)
		}
	}
}

func testRequestProfileInvalid(t *testing.T, ctx context.Context, store *Store, upstreamID, credentialID int64) {
	t.Helper()
	count := func() [3]int {
		t.Helper()
		var result [3]int
		prefix := schemaPrefix(store.driver.Dialect())
		for i, table := range []string{"relay_request_profiles", "relay_request_profile_conditions", "relay_request_profile_condition_objects"} {
			if err := store.driver.DB().QueryRowContext(ctx, "SELECT count(*) FROM "+prefix+table).Scan(&result[i]); err != nil {
				t.Fatal(err)
			}
		}
		return result
	}
	before := count()
	valid := TargetConditionInput{ObjectMode: TargetObjectIDs, ObjectIDs: []int64{upstreamID}}
	blank := TargetConditionInput{}
	badLabel := TargetConditionInput{Labels: &TargetLabelInput{Values: []string{"ok", "\tprod"}}}
	blankLabel := TargetConditionInput{Labels: &TargetLabelInput{Values: []string{"\u3000"}}}
	wrongDimension := TargetConditionInput{ObjectMode: TargetObjectByUpstream, ObjectIDs: []int64{upstreamID}}
	unknownUpstream := TargetConditionInput{ObjectMode: TargetObjectIDs, ObjectIDs: []int64{upstreamID + 1000}}
	unknownOwner := TargetConditionInput{ObjectMode: TargetObjectByUpstream, ObjectIDs: []int64{upstreamID + 1000}}
	unknownCredential := TargetConditionInput{ObjectMode: TargetObjectIDs, ObjectIDs: []int64{credentialID + 1000}}
	for _, test := range []struct {
		name        string
		declaration *NewTargetSelection
		cause       error
	}{
		{"missing declaration", nil, nil},
		{"unknown allow mode", &NewTargetSelection{Upstream: NewTargetRange{AllowMode: "unknown"}}, nil},
		{"blank condition", &NewTargetSelection{Upstream: NewTargetRange{Allow: []TargetConditionInput{valid, blank}}}, nil},
		{"control character in a label", &NewTargetSelection{Upstream: NewTargetRange{Allow: []TargetConditionInput{valid, badLabel}}}, nil},
		{"whitespace-only label", &NewTargetSelection{Upstream: NewTargetRange{Allow: []TargetConditionInput{valid, blankLabel}}}, nil},
		{"by owning upstream under upstream dimension", &NewTargetSelection{Upstream: NewTargetRange{Allow: []TargetConditionInput{valid, wrongDimension}}}, nil},
		{"unknown upstream in inactive allow group", &NewTargetSelection{Upstream: NewTargetRange{Allow: []TargetConditionInput{valid, unknownUpstream}}}, ErrUpstreamNotFound},
		{"unknown credential owner", &NewTargetSelection{Upstream: NewTargetRange{Allow: []TargetConditionInput{valid}}, Credential: NewTargetRange{Allow: []TargetConditionInput{unknownOwner}}}, ErrUpstreamNotFound},
		{"unknown explicitly excluded credential", &NewTargetSelection{Upstream: NewTargetRange{Allow: []TargetConditionInput{valid}}, Credential: NewTargetRange{Exclude: []TargetConditionInput{unknownCredential}}}, ErrUpstreamCredentialNotFound},
	} {
		id, err := store.CreateRequestProfile(ctx, NewRequestProfile{TargetSelection: test.declaration})
		if id != 0 || !errors.Is(err, ErrInvalidRequestProfile) || (test.cause != nil && !errors.Is(err, test.cause)) {
			t.Errorf("%s: create = %d, %v", test.name, id, err)
		}
		if after := count(); after != before {
			t.Fatalf("%s: invalid create changed row counts from %v to %v", test.name, before, after)
		}
	}
}
