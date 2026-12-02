package database

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/dialect"
)

func TestMinimalAccess(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		testMinimalAccess(t, Config{SQLitePath: filepath.Join(t.TempDir(), "minimal_access.db")})
	})
	t.Run("postgres", func(t *testing.T) {
		dsn := os.Getenv("RELAY_LEAF_TEST_POSTGRES_DSN")
		if dsn == "" {
			t.Skip("RELAY_LEAF_TEST_POSTGRES_DSN is unset")
		}
		testMinimalAccess(t, Config{Engine: dialect.Postgres, PostgresURL: isolatedPostgresDSN(t, dsn)})
	})
}

func testMinimalAccess(t *testing.T, config Config) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	store := openTestStore(t, ctx, config, ReadWriteCreate)
	keyName := "minimal fixture"
	input := NewMinimalAccess{
		Upstream: UpstreamConfig{
			Labels: []string{"fixture-upstream"},
			Connections: map[NativeInterface]UpstreamConnection{
				NativeResponses: {BaseURL: "https://unreachable.test", Endpoints: map[NativeEndpoint]string{
					{Version: NativeVersionV1, Operation: OperationGenerate}: "/v1/responses",
				}},
				NativeMessages: {BaseURL: "https://unreachable.test"},
			},
		},
		Credential: NewMinimalAccessCredential{
			Labels:         []string{"fixture-credential"},
			Authentication: map[NativeInterface]UpstreamAuth{NativeResponses: {Mode: UpstreamAuthBearer}},
			Material:       "minimal-upstream-fixture-token",
		},
		GatewayKeyDisplayName: &keyName,
	}
	if ids, material, err := store.CreateMinimalAccess(ctx, input); ids != (MinimalAccessIDs{}) || material != "" || !errors.Is(err, ErrDatabaseUninitialized) {
		t.Fatalf("create minimal access in empty database = %v, %v", ids, err)
	}
	if err := store.Initialize(ctx, "admin", []byte("fixture-password")); err != nil {
		t.Fatal(err)
	}
	reader := openTestStore(t, ctx, config, ReadOnly)

	ids, material, err := store.CreateMinimalAccess(ctx, input)
	if err != nil || material == "" || material == input.Credential.Material {
		t.Fatalf("create minimal access = %v, %v", ids, err)
	}
	upstream, err := reader.GetUpstream(ctx, ids.UpstreamID)
	if err != nil || upstream.ID != ids.UpstreamID ||
		!slices.Equal(upstream.Labels, input.Upstream.Labels) ||
		upstream.Connections[NativeResponses].Endpoints[NativeEndpoint{Version: NativeVersionV1, Operation: OperationGenerate}] != "/v1/responses" {
		t.Fatalf("read minimal access upstream = %v", err)
	}
	credential, err := reader.GetUpstreamCredential(ctx, ids.UpstreamCredentialID)
	if err != nil || credential.ID != ids.UpstreamCredentialID || credential.UpstreamID != ids.UpstreamID ||
		!slices.Equal(credential.Labels, input.Credential.Labels) ||
		credential.Authentication[NativeResponses].Mode != UpstreamAuthBearer {
		t.Fatalf("read minimal access credential = %v", err)
	}
	profile, err := reader.GetRequestProfile(ctx, ids.RequestProfileID)
	if err != nil || profile.ID != ids.RequestProfileID {
		t.Fatalf("read minimal access request profile = %v", err)
	}
	assertMinimalTarget(t, profile.TargetSelection.Upstream, ids.UpstreamID)
	assertMinimalTarget(t, profile.TargetSelection.Credential, ids.UpstreamCredentialID)
	key, err := reader.GetGatewayKey(ctx, ids.GatewayKeyID)
	if err != nil || key.ID != ids.GatewayKeyID || key.RequestProfileID != ids.RequestProfileID ||
		key.DisplayName == nil || *key.DisplayName != keyName {
		t.Fatalf("read minimal access gateway key = %v", err)
	}

	before := minimalAccessCounts(t, ctx, reader)
	assertFailure := func(input NewMinimalAccess, wantError error) {
		t.Helper()
		ids, material, err := store.CreateMinimalAccess(ctx, input)
		if ids != (MinimalAccessIDs{}) || material != "" || !errors.Is(err, wantError) {
			t.Fatalf("failed minimal access creation = %v, %v, expected %v", ids, err, wantError)
		}
		if after := minimalAccessCounts(t, ctx, reader); after != before {
			t.Fatalf("failed minimal access creation changed row counts from %v to %v", before, after)
		}
	}
	unmatched := input
	unmatched.Credential.Authentication = map[NativeInterface]UpstreamAuth{NativeMessages: {Mode: UpstreamAuthBearer}}
	assertFailure(unmatched, ErrMinimalAccessMissingEndpoint)

	engine := store.driver.Dialect()
	prefix := schemaPrefix(engine)
	table := prefix + "relay_gateway_keys"
	index := "relay_test_minimal_access_unique_key_name"
	references := prefix + "relay_upstreams"
	if engine == dialect.SQLite {
		table = "relay_gateway_keys"
		index = prefix + index
		references = "relay_upstreams"
	}
	// The final INSERT fails after the upstream, credential and profile have
	// been saved in the transaction.
	execTestSQL(t, ctx, store, "CREATE UNIQUE INDEX "+index+" ON "+table+" (display_name) WHERE display_name = 'minimal fixture'")
	if ids, material, err := store.CreateMinimalAccess(ctx, input); ids != (MinimalAccessIDs{}) || material != "" ||
		err == nil || !strings.Contains(err.Error(), "insert gateway key") {
		t.Fatalf("minimal access with failing key insert = %v, %v", ids, err)
	}
	if after := minimalAccessCounts(t, ctx, reader); after != before {
		t.Fatalf("failed key insert changed row counts from %v to %v", before, after)
	}

	// This fixture permits all inserts and rejects the commit using a deferred FK.
	execTestSQL(t, ctx, store, "CREATE TABLE "+prefix+"relay_test_minimal_access_commit (upstream_id BIGINT REFERENCES "+
		references+"(id) DEFERRABLE INITIALLY DEFERRED)")
	if engine == dialect.Postgres {
		execTestSQL(t, ctx, store, `CREATE FUNCTION public.fail_minimal_access_commit() RETURNS trigger LANGUAGE plpgsql
			AS $$ BEGIN INSERT INTO public.relay_test_minimal_access_commit VALUES (-1); RETURN NEW; END; $$`)
		execTestSQL(t, ctx, store, `CREATE TRIGGER fail_minimal_access_commit AFTER INSERT ON public.relay_gateway_keys
			FOR EACH ROW WHEN (NEW.display_name = 'reject commit') EXECUTE FUNCTION public.fail_minimal_access_commit()`)
	} else {
		execTestSQL(t, ctx, store, `CREATE TRIGGER main.fail_minimal_access_commit AFTER INSERT ON relay_gateway_keys
			WHEN NEW.display_name = 'reject commit' BEGIN INSERT INTO relay_test_minimal_access_commit VALUES (-1); END`)
	}
	rejectCommit := "reject commit"
	input.GatewayKeyDisplayName = &rejectCommit
	assertFailure(input, ErrCommitRejected)

	if engine == dialect.Postgres {
		// An error outside the SQLSTATE integrity-constraint class at commit
		// gives this caller an unconfirmed outcome.
		execTestSQL(t, ctx, store, `CREATE FUNCTION public.report_unconfirmed_minimal_access_commit() RETURNS trigger LANGUAGE plpgsql
			AS $$ BEGIN RAISE EXCEPTION 'test commit error'; END; $$`)
		execTestSQL(t, ctx, store, `CREATE CONSTRAINT TRIGGER unconfirmed_minimal_access_commit
			AFTER INSERT ON public.relay_gateway_keys DEFERRABLE INITIALLY DEFERRED
			FOR EACH ROW WHEN (NEW.display_name = 'unconfirmed commit')
			EXECUTE FUNCTION public.report_unconfirmed_minimal_access_commit()`)
		unconfirmedCommit := "unconfirmed commit"
		input.GatewayKeyDisplayName = &unconfirmedCommit
		assertFailure(input, ErrCommitOutcomeUnknown)
	}

	input.GatewayKeyDisplayName = nil
	if ids, material, err := store.CreateMinimalAccess(ctx, input); ids.UpstreamID <= 0 || material == "" || err != nil {
		t.Fatalf("create minimal access after failed transactions = %v, %v", ids, err)
	}
}

func assertMinimalTarget(t *testing.T, target TargetRange, id int64) {
	t.Helper()
	if target.AllowMode != TargetAllowMatching || len(target.Exclude) != 0 || len(target.Allow) != 1 {
		t.Fatalf("target declaration = %+v", target)
	}
	condition := target.Allow[0]
	if condition.ObjectMode != TargetObjectIDs || !slices.Equal(condition.ObjectIDs, []int64{id}) || condition.Labels != nil {
		t.Fatalf("target condition = %+v, expected only ID %d", condition, id)
	}
}

func minimalAccessCounts(t *testing.T, ctx context.Context, store *Store) [9]int {
	t.Helper()
	var counts [9]int
	prefix := schemaPrefix(store.driver.Dialect())
	for i, table := range [...]string{
		"relay_upstreams", "relay_upstream_connections", "relay_upstream_endpoints",
		"relay_upstream_credentials", "relay_upstream_credential_auth",
		"relay_request_profiles", "relay_request_profile_conditions", "relay_request_profile_condition_objects",
		"relay_gateway_keys",
	} {
		err := store.driver.DB().QueryRowContext(ctx, "SELECT count(*) FROM "+prefix+table).Scan(&counts[i])
		if err != nil {
			t.Fatal(dbError("read minimal access fixture counts", err))
		}
	}
	return counts
}
