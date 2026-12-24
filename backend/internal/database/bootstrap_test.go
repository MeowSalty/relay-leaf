package database

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/argon2"
	"relay-leaf/backend/internal/database/ent/initialization"
	"relay-leaf/backend/internal/database/ent/migrate"
)

func TestSchemaVersionDefaults(t *testing.T) {
	// Bootstrap writes the version explicitly, which can mask stale ent defaults.
	if got := initialization.DefaultSchemaVersion; got != CurrentSchemaVersion {
		t.Errorf("ent schema_version default = %d, want %d", got, CurrentSchemaVersion)
	}
	column, ok := migrate.RelayInitializationTable.Column(initialization.FieldSchemaVersion)
	if !ok {
		t.Fatal("generated initialization table is missing schema_version")
	}
	if column.Default != CurrentSchemaVersion {
		t.Errorf("generated schema_version default = %v, want %d", column.Default, CurrentSchemaVersion)
	}
}

func TestBootstrap(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		testBootstrap(t, Config{SQLitePath: filepath.Join(t.TempDir(), "relay # test.db")})
	})
	t.Run("postgres", func(t *testing.T) {
		dsn := os.Getenv("RELAY_LEAF_TEST_POSTGRES_DSN")
		if dsn == "" {
			t.Skip("RELAY_LEAF_TEST_POSTGRES_DSN is unset")
		}
		testBootstrap(t, Config{Engine: "postgres", PostgresURL: isolatedPostgresDSN(t, dsn)})
	})
}

func testBootstrap(t *testing.T, config Config) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	first := openTestStore(t, ctx, config, ReadWriteCreate)
	expectState(t, ctx, first, Uninitialized)
	prefix := schemaPrefix(first.driver.Dialect())
	execTestSQL(t, ctx, first, "CREATE TABLE "+prefix+"relay_test_foreign (id INTEGER)")
	if err := first.initialize(ctx, "refused", "refused", "$argon2id$fixture"); !errors.Is(err, ErrIncompatibleSchema) {
		t.Fatalf("unrecognized database initialization = %v", err)
	}
	execTestSQL(t, ctx, first, "DROP TABLE "+prefix+"relay_test_foreign")

	// The account insert precedes the credential constraint failure. Both those
	// writes and the newly created schema must roll back together.
	err := first.initialize(ctx, "partial", "partial", "invalid password verifier")
	if err == nil || !strings.HasPrefix(err.Error(), "save initial administrator credential") {
		t.Fatalf("expected a write failure after schema creation, got %v", err)
	}
	expectState(t, ctx, first, Uninitialized)

	second := openTestStore(t, ctx, config, ReadWriteCreate)
	start := make(chan struct{})
	type result struct {
		username string
		err      error
	}
	results := make(chan result, 2)
	create := func(store *Store, username string) {
		<-start
		results <- result{username, store.Initialize(ctx, username, []byte("demo "+username))}
	}
	go create(first, "first")
	go create(second, "second")
	close(start)
	var winner string
	for range 2 {
		result := <-results
		if result.err == nil && winner == "" {
			winner = result.username
		} else if !errors.Is(result.err, ErrAlreadyInitialized) {
			t.Fatalf("unexpected concurrent result = %v", result.err)
		}
	}
	if winner == "" {
		t.Fatal("both initialization attempts were rejected")
	}

	readAccount := func(store *Store) (string, string, string) {
		t.Helper()
		var id, username, verifier string
		err := store.driver.DB().QueryRowContext(ctx, "SELECT a.id, a.username, c.password_hash FROM "+
			prefix+"relay_admin_accounts a JOIN "+prefix+"relay_admin_credentials c ON c.admin_id = a.id").
			Scan(&id, &username, &verifier)
		if err != nil {
			t.Fatal(dbError("read test account", err))
		}
		return id, username, verifier
	}
	id, username, verifier := readAccount(second)
	if id == "" || username != winner {
		t.Fatal("persisted account differs from successful initialization")
	}
	assertPasswordMatches(t, verifier, "demo "+winner)
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := openTestStore(t, ctx, config, ReadWriteCreate)
	expectState(t, ctx, reopened, Initialized)
	execTestSQL(t, ctx, reopened, "UPDATE "+prefix+"relay_admin_accounts SET enabled = FALSE")
	expectState(t, ctx, reopened, Initialized)
	if err := reopened.Initialize(ctx, "new", []byte("new test password")); !errors.Is(err, ErrAlreadyInitialized) {
		t.Fatalf("initialization after reopening and disabling account = %v", err)
	}
	if actualID, actualName, actualVerifier := readAccount(reopened); actualID != id || actualName != username || actualVerifier != verifier {
		t.Fatal("repeated initialization rewrote the account or its password")
	}
	row := reopened.driver.DB().QueryRowContext(ctx, "SELECT count(*) FROM "+prefix+"relay_admin_accounts")
	var accounts int
	if err := row.Scan(&accounts); err != nil || accounts != 1 {
		t.Fatalf("unexpected number of accounts = %d", accounts)
	}
	var persistedVersion int
	if err := reopened.driver.DB().QueryRowContext(ctx, "SELECT schema_version FROM "+prefix+"relay_initialization").Scan(&persistedVersion); err != nil || persistedVersion != CurrentSchemaVersion {
		t.Fatalf("persisted schema_version = %d, err = %v; want %d", persistedVersion, err, CurrentSchemaVersion)
	}
	readonly := openTestStore(t, ctx, config, ReadOnly)
	// An unexpected extra column must be rejected as incompatible even when all
	// current columns are present.
	execTestSQL(t, ctx, reopened, "ALTER TABLE "+prefix+"relay_initialization ADD COLUMN unexpected_column INTEGER NOT NULL DEFAULT 3")
	if _, err := readonly.InitializationStatus(ctx); !errors.Is(err, ErrIncompatibleSchema) {
		t.Fatalf("status with unexpected column = %v", err)
	}
	for _, mode := range []OpenMode{ReadWrite, ReadWriteCreate} {
		opened, err := Open(ctx, config, mode)
		if opened != nil {
			_ = opened.Close()
		}
		if !errors.Is(err, ErrIncompatibleSchema) {
			t.Fatalf("writable open mode %d with unexpected column = %v", mode, err)
		}
	}
	if err := reopened.initialize(ctx, "unexpected-admin", "unexpected-admin", verifier); !errors.Is(err, ErrIncompatibleSchema) {
		t.Fatalf("initialize with unexpected column = %v", err)
	}
	if id, err := reopened.CreateUpstream(ctx, UpstreamConfig{}); id != 0 || !errors.Is(err, ErrIncompatibleSchema) {
		t.Fatalf("create upstream with unexpected column = %d, %v", id, err)
	}
	if _, err := readonly.GetUpstream(ctx, 1); !errors.Is(err, ErrIncompatibleSchema) {
		t.Fatalf("read upstream with unexpected column = %v", err)
	}
	var extraColumn, upstreams int
	err = reopened.driver.DB().QueryRowContext(ctx, "SELECT unexpected_column, (SELECT count(*) FROM "+prefix+
		"relay_upstreams) FROM "+prefix+"relay_initialization").Scan(&extraColumn, &upstreams)
	if err != nil || extraColumn != 3 || upstreams != 0 {
		t.Fatalf("unexpected_column = %d, upstreams = %d, error = %v", extraColumn, upstreams, err)
	}
	if actualID, actualName, actualVerifier := readAccount(reopened); actualID != id || actualName != username || actualVerifier != verifier {
		t.Fatal("incompatible schema checks rewrote the account or its password")
	}
	execTestSQL(t, ctx, reopened, "ALTER TABLE "+prefix+"relay_initialization DROP COLUMN unexpected_column")
	expectState(t, ctx, readonly, Initialized)

	// An unsupported schema_version must be rejected with ErrIncompatibleSchema
	// without modifying the database.
	const futureVersion = CurrentSchemaVersion + 1
	execTestSQL(t, ctx, reopened, fmt.Sprintf("UPDATE %srelay_initialization SET schema_version = %d", prefix, futureVersion))
	if _, err := readonly.InitializationStatus(ctx); !errors.Is(err, ErrIncompatibleSchema) {
		t.Fatalf("status with schema_version=%d = %v", futureVersion, err)
	}
	for _, mode := range []OpenMode{ReadWrite, ReadWriteCreate} {
		opened, err := Open(ctx, config, mode)
		if opened != nil {
			_ = opened.Close()
		}
		if !errors.Is(err, ErrIncompatibleSchema) {
			t.Fatalf("writable open mode %d with schema_version=%d = %v", mode, futureVersion, err)
		}
	}
	if err := reopened.initialize(ctx, "unexpected-admin", "unexpected-admin", verifier); !errors.Is(err, ErrIncompatibleSchema) {
		t.Fatalf("initialize with schema_version=%d = %v", futureVersion, err)
	}
	if id, err := reopened.CreateUpstream(ctx, UpstreamConfig{}); id != 0 || !errors.Is(err, ErrIncompatibleSchema) {
		t.Fatalf("create upstream with schema_version=%d = %d, %v", futureVersion, id, err)
	}
	if _, err := readonly.GetUpstream(ctx, 1); !errors.Is(err, ErrIncompatibleSchema) {
		t.Fatalf("read upstream with schema_version=%d = %v", futureVersion, err)
	}
	var storedVersion int
	err = reopened.driver.DB().QueryRowContext(ctx, "SELECT schema_version, (SELECT count(*) FROM "+prefix+
		"relay_upstreams) FROM "+prefix+"relay_initialization").Scan(&storedVersion, &upstreams)
	if err != nil || storedVersion != futureVersion || upstreams != 0 {
		t.Fatalf("schema_version = %d, upstreams = %d, error = %v", storedVersion, upstreams, err)
	}
	if actualID, actualName, actualVerifier := readAccount(reopened); actualID != id || actualName != username || actualVerifier != verifier {
		t.Fatal("schema_version mismatch checks rewrote the account or its password")
	}
	execTestSQL(t, ctx, reopened, fmt.Sprintf("UPDATE %srelay_initialization SET schema_version = %d", prefix, CurrentSchemaVersion))
	expectState(t, ctx, readonly, Initialized)
	execTestSQL(t, ctx, reopened, "UPDATE "+prefix+"relay_admin_credentials SET password_hash = '$argon2id$invalid'")
	if _, err := readonly.InitializationStatus(ctx); !errors.Is(err, ErrUnverifiedDatabase) {
		t.Fatalf("damaged password verifier status = %v", err)
	}
	if err := reopened.initialize(ctx, id, username, verifier); !errors.Is(err, ErrUnverifiedDatabase) {
		t.Fatalf("damaged password verifier result = %v", err)
	}
}

func isolatedPostgresDSN(t *testing.T, dsn string) string {
	t.Helper()
	db, err := openPostgres(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	name := "relay_leaf_test_" + strings.ToLower(rand.Text())
	identifier := pgx.Identifier{name}.Sanitize()
	if _, err := db.ExecContext(ctx, "CREATE DATABASE "+identifier+" TEMPLATE template0"); err != nil {
		t.Fatal(dbError("create isolated PostgreSQL test database", err))
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if _, err := db.ExecContext(ctx, "DROP DATABASE "+identifier); err != nil {
			// The generated name lets the test operator clean up this exact database manually.
			t.Errorf("remove isolated PostgreSQL test database %s: %v", name, dbError("drop test database", err))
		}
	})
	uri, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("invalid PostgreSQL test URL")
	}
	uri.Path = "/" + name
	uri.RawPath = ""
	return uri.String()
}

func openTestStore(t *testing.T, ctx context.Context, config Config, mode OpenMode) *Store {
	t.Helper()
	store, err := Open(ctx, config, mode)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func expectState(t *testing.T, ctx context.Context, store *Store, want InitializationState) {
	t.Helper()
	state, err := store.InitializationStatus(ctx)
	if state != want || err != nil {
		t.Fatalf("initialization state = %q, %v; want %q", state, err, want)
	}
}

func execTestSQL(t *testing.T, ctx context.Context, store *Store, query string) {
	t.Helper()
	if _, err := store.driver.DB().ExecContext(ctx, query); err != nil {
		t.Fatal(dbError("change test fixture", err))
	}
}

func assertPasswordMatches(t *testing.T, verifier, password string) {
	t.Helper()
	parts := strings.Split(verifier, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" ||
		parts[2] != "v=19" || parts[3] != "m=65536,t=3,p=4" {
		t.Fatal("invalid password verifier format")
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil || len(salt) != 16 {
		t.Fatal("invalid password verifier salt")
	}
	hash := argon2.IDKey([]byte(password), salt, 3, 65536, 4, 32)
	if base64.RawStdEncoding.EncodeToString(hash) != parts[5] {
		t.Fatal("stored verifier differs from the successful password")
	}
}
