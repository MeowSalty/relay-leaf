package database

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/dialect"
)

func TestUpstream(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		testUpstream(t, Config{SQLitePath: filepath.Join(t.TempDir(), "upstreams.db")})
	})
	t.Run("postgres", func(t *testing.T) {
		dsn := os.Getenv("RELAY_LEAF_TEST_POSTGRES_DSN")
		if dsn == "" {
			t.Skip("RELAY_LEAF_TEST_POSTGRES_DSN is unset")
		}
		testUpstream(t, Config{Engine: dialect.Postgres, PostgresURL: isolatedPostgresDSN(t, dsn)})
	})
}

func testUpstream(t *testing.T, config Config) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	store := openTestStore(t, ctx, config, ReadWriteCreate)
	engine := store.driver.Dialect()
	prefix := schemaPrefix(engine)
	if _, err := store.GetUpstream(ctx, 1); !errors.Is(err, ErrDatabaseUninitialized) {
		t.Fatalf("get from empty database = %v", err)
	}
	if id, err := store.CreateUpstream(ctx, UpstreamConfig{}); id != 0 || !errors.Is(err, ErrDatabaseUninitialized) {
		t.Fatalf("create in empty database = %d, %v", id, err)
	}
	expectState(t, ctx, store, Uninitialized)

	if err := store.Initialize(ctx, "admin", []byte("fixture password")); err != nil {
		t.Fatal(err)
	}
	reader := openTestStore(t, ctx, config, ReadOnly)
	expectState(t, ctx, reader, Initialized)
	if _, err := reader.GetUpstream(ctx, 1); !errors.Is(err, ErrUpstreamNotFound) {
		t.Fatalf("get from initialized database without upstreams = %v", err)
	}
	if id, err := reader.CreateUpstream(ctx, UpstreamConfig{}); id != 0 || !errors.Is(err, ErrDatabaseReadOnly) {
		t.Fatalf("create using ReadOnly mode = %d, %v", id, err)
	}
	bad := UpstreamConfig{Connections: map[NativeInterface]UpstreamConnection{NativeMessages: {BaseURL: "https://example.test?token=secret"}}}
	if id, err := store.CreateUpstream(ctx, bad); id != 0 || !errors.Is(err, ErrInvalidUpstream) || strings.Contains(err.Error(), "secret") {
		t.Fatalf("create with invalid config = %d, %v", id, err)
	}
	if _, err := reader.GetUpstream(ctx, 1); !errors.Is(err, ErrUpstreamNotFound) {
		t.Fatalf("invalid input changed the database: %v", err)
	}
	if id, err := store.CreateUpstream(ctx, UpstreamConfig{Labels: []string{"ok", "bad\nlabel"}}); id != 0 ||
		!errors.Is(err, ErrInvalidUpstream) {
		t.Fatalf("create with invalid upstream labels = %d, %v", id, err)
	}

	name := "  同名 upstream  "
	generate := NativeEndpoint{NativeVersionV1, OperationGenerate}
	count := NativeEndpoint{NativeVersionV1, OperationCountTokens}
	stream := NativeEndpoint{NativeVersionV1Beta, OperationStreamGenerateContent}
	input := UpstreamConfig{DisplayName: &name, Labels: []string{" GPU ", "生产", "GPU"}, Connections: map[NativeInterface]UpstreamConnection{
		NativeResponses: {BaseURL: "https://same.test/prefix/",
			Endpoints: map[NativeEndpoint]string{generate: "/vendor%20one/v2/responses"}},
		NativeChatCompletions: {BaseURL: "https://same.test/another"},
		NativeMessages: {BaseURL: "http://messages.test:8080",
			Endpoints: map[NativeEndpoint]string{count: "custom/count"}},
		NativeGemini: {BaseURL: "https://gemini.test/v1/",
			Endpoints: map[NativeEndpoint]string{
				generate:                                 "/custom/models/{model}:generateContent",
				{NativeVersionV1Beta, OperationGenerate}: "/custom/models/{model}:generateContent",
				stream:                                   "/native/models/{model}:streamGenerateContent",
			}},
	}}
	writer := openTestStore(t, ctx, config, ReadWrite)
	start := make(chan struct{})
	type createResult struct {
		id  int64
		err error
	}
	configured, sameName := make(chan createResult, 1), make(chan createResult, 1)
	go func() {
		<-start
		id, err := writer.CreateUpstream(ctx, input)
		configured <- createResult{id, err}
	}()
	go func() {
		<-start
		id, err := store.CreateUpstream(ctx, UpstreamConfig{DisplayName: &name})
		sameName <- createResult{id, err}
	}()
	close(start)
	configuredResult, sameNameResult := <-configured, <-sameName
	if configuredResult.err != nil || sameNameResult.err != nil ||
		configuredResult.id <= 0 || sameNameResult.id <= 0 || configuredResult.id == sameNameResult.id {
		t.Fatalf("create configured and same-name upstreams = %+v and %+v", configuredResult, sameNameResult)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	reader = openTestStore(t, ctx, config, ReadOnly)
	expectState(t, ctx, reader, Initialized)
	saved, err := reader.GetUpstream(ctx, configuredResult.id)
	expected := input
	expected.Labels = []string{"GPU", "生产"}
	expected.PolicyBindings = []PolicyBinding{}
	if err != nil || saved.ID != configuredResult.id || !reflect.DeepEqual(saved.UpstreamConfig, expected) {
		t.Fatalf("read configured upstream = %+v, %v", saved, err)
	}
	empty, err := reader.GetUpstream(ctx, sameNameResult.id)
	if err != nil || empty.ID != sameNameResult.id || !reflect.DeepEqual(empty.UpstreamConfig, UpstreamConfig{DisplayName: &name, PolicyBindings: []PolicyBinding{}}) {
		t.Fatalf("read same-name upstream = %+v, %v", empty, err)
	}
	newID, err := store.CreateUpstream(ctx, UpstreamConfig{})
	if err != nil {
		t.Fatalf("create unnamed upstream = %d, %v", newID, err)
	}
	unnamed, err := reader.GetUpstream(ctx, newID)
	if err != nil || unnamed.DisplayName != nil || len(unnamed.Connections) != 0 {
		t.Fatalf("read unnamed upstream = %+v, %v", unnamed, err)
	}
	// Delete the greatest committed ID. Without AUTOINCREMENT SQLite would reuse it.
	execTestSQL(t, ctx, store, "DELETE FROM "+prefix+"relay_upstreams WHERE id = "+strconv.FormatInt(newID, 10))
	if _, err := reader.GetUpstream(ctx, newID); !errors.Is(err, ErrUpstreamNotFound) {
		t.Fatalf("get deleted stable ID = %v", err)
	}
	if next, err := store.CreateUpstream(ctx, UpstreamConfig{}); next <= newID || err != nil {
		t.Fatalf("create upstream after deletion = %d, %v", next, err)
	}
	testUpstreamRollback(t, ctx, store, reader)

	execTestSQL(t, ctx, store, "DROP INDEX "+prefix+"reject_fixture_endpoint")
	execTestSQL(t, ctx, store, "ALTER TABLE "+prefix+"relay_upstream_endpoints RENAME COLUMN path TO alternate_path")
	if _, err := reader.GetUpstream(ctx, configuredResult.id); !errors.Is(err, ErrIncompatibleSchema) {
		t.Fatalf("read upstream with missing required column = %v", err)
	}
	execTestSQL(t, ctx, store, "DROP TABLE "+prefix+"relay_upstream_endpoints")
	if id, err := store.CreateUpstream(ctx, UpstreamConfig{}); id != 0 || !errors.Is(err, ErrIncompatibleSchema) {
		t.Fatalf("create with missing required table = %d, %v", id, err)
	}
	if _, err := reader.InitializationStatus(ctx); !errors.Is(err, ErrIncompatibleSchema) {
		t.Fatalf("status with missing required table = %v", err)
	}
}

func testUpstreamRollback(t *testing.T, ctx context.Context, store, reader *Store) {
	t.Helper()
	engine := store.driver.Dialect()
	prefix := schemaPrefix(engine)
	countRecords := func() [3]int {
		t.Helper()
		var counts [3]int
		for i, name := range []string{"relay_upstreams", "relay_upstream_connections", "relay_upstream_endpoints"} {
			err := reader.driver.DB().QueryRowContext(ctx, "SELECT count(*) FROM "+prefix+name).Scan(&counts[i])
			if err != nil {
				t.Fatal(dbError("read upstream fixture counts", err))
			}
		}
		return counts
	}
	before := countRecords()
	// Add a fixture-only constraint so the endpoint insert fails after both
	// the new upstream and the connection have been inserted.
	table := prefix + "relay_upstream_endpoints"
	indexName := "reject_fixture_endpoint"
	if engine == dialect.SQLite {
		// SQLite qualifies the index name, and takes the table from that schema.
		table = "relay_upstream_endpoints"
		indexName = prefix + indexName
	}
	execTestSQL(t, ctx, store, "CREATE UNIQUE INDEX "+indexName+" ON "+table+" (path) WHERE path = 'custom/count'")
	input := UpstreamConfig{Connections: map[NativeInterface]UpstreamConnection{
		NativeMessages: {BaseURL: "https://unreachable.test", Endpoints: map[NativeEndpoint]string{
			{NativeVersionV1, OperationCountTokens}: "custom/count",
		}},
	}}
	if id, err := store.CreateUpstream(ctx, input); id != 0 || err == nil || !strings.HasPrefix(err.Error(), "insert upstream endpoint") {
		t.Fatalf("create with failing endpoint insert = %d, %v", id, err)
	}
	if after := countRecords(); after != before {
		t.Fatalf("failed endpoint insert changed persisted row counts from %v to %v", before, after)
	}

	// A deferred FK reports the failure at commit, after all application SQL
	// has run successfully.
	references := "relay_upstreams"
	if engine == dialect.Postgres {
		references = prefix + references
	}
	execTestSQL(t, ctx, store, "CREATE TABLE "+prefix+"relay_test_commit (upstream_id BIGINT REFERENCES "+
		references+"(id) DEFERRABLE INITIALLY DEFERRED)")
	if engine == dialect.Postgres {
		execTestSQL(t, ctx, store, `CREATE FUNCTION public.fail_upstream_commit() RETURNS trigger LANGUAGE plpgsql
			AS $$ BEGIN INSERT INTO public.relay_test_commit VALUES (-1); RETURN NEW; END; $$`)
		execTestSQL(t, ctx, store, `CREATE TRIGGER fail_upstream_commit AFTER INSERT ON public.relay_upstreams
			FOR EACH ROW WHEN (NEW.display_name = 'reject commit') EXECUTE FUNCTION public.fail_upstream_commit()`)
	} else {
		execTestSQL(t, ctx, store, `CREATE TRIGGER main.fail_upstream_commit AFTER INSERT ON relay_upstreams
			WHEN NEW.display_name = 'reject commit' BEGIN INSERT INTO relay_test_commit VALUES (-1); END`)
	}
	name := "reject commit"
	if id, err := store.CreateUpstream(ctx, UpstreamConfig{DisplayName: &name}); id != 0 || !errors.Is(err, ErrCommitRejected) {
		t.Fatalf("create with failing commit = %d, %v", id, err)
	}
	if after := countRecords(); after != before {
		t.Fatalf("failed commit changed persisted row counts from %v to %v", before, after)
	}
	if id, err := store.CreateUpstream(ctx, UpstreamConfig{}); id <= 0 || err != nil {
		t.Fatalf("create after failed commit = %d, %v", id, err)
	}
}

func TestCommitOutcomeUnknown(t *testing.T) {
	err := commitError("save fixture", errors.New("private driver details"))
	if !errors.Is(err, ErrCommitOutcomeUnknown) || strings.Contains(err.Error(), "private") {
		t.Fatalf("unconfirmed commit result = %v", err)
	}
}

func TestUpstreamValidation(t *testing.T) {
	tests := []struct {
		name     string
		native   NativeInterface
		endpoint NativeEndpoint
		path     string
	}{
		{"unsupported interface", "unsupported", NativeEndpoint{NativeVersionV1, OperationGenerate}, "/generate"},
		{"wrong version", NativeMessages, NativeEndpoint{NativeVersionV1Beta, OperationGenerate}, "/generate"},
		{"wrong operation", NativeMessages, NativeEndpoint{NativeVersionV1, OperationCompact}, "/compact"},
		{"wrong Gemini operation", NativeGemini, NativeEndpoint{NativeVersionV1, OperationCompact}, "/models/{model}:compact"},
		{"missing Gemini model", NativeGemini, NativeEndpoint{NativeVersionV1, OperationGenerate}, "/models/static:generateContent"},
		{"extra Gemini variable", NativeGemini, NativeEndpoint{NativeVersionV1, OperationGenerate}, "/{scope}/models/{model}:generateContent"},
		{"authority in path", NativeResponses, NativeEndpoint{NativeVersionV1, OperationGenerate}, "//other.test/generate"},
		{"query in path", NativeResponses, NativeEndpoint{NativeVersionV1, OperationGenerate}, "/generate?token=value"},
		{"encoded traversal", NativeResponses, NativeEndpoint{NativeVersionV1, OperationGenerate}, "/%2e%2e/generate"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input := UpstreamConfig{Connections: map[NativeInterface]UpstreamConnection{
				tt.native: {BaseURL: "https://upstream.test/prefix", Endpoints: map[NativeEndpoint]string{tt.endpoint: tt.path}},
			}}
			if err := validateUpstream(input); !errors.Is(err, ErrInvalidUpstream) {
				t.Fatalf("validate upstream = %v", err)
			}
		})
	}
}
