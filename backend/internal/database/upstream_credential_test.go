package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	"relay-leaf/backend/internal/database/ent/upstreamcredential"
)

func TestUpstreamCredential(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		testUpstreamCredential(t, Config{SQLitePath: filepath.Join(t.TempDir(), "credentials.db")})
	})
	t.Run("postgres", func(t *testing.T) {
		dsn := os.Getenv("RELAY_LEAF_TEST_POSTGRES_DSN")
		if dsn == "" {
			t.Skip("RELAY_LEAF_TEST_POSTGRES_DSN is unset")
		}
		testUpstreamCredential(t, Config{Engine: dialect.Postgres, PostgresURL: isolatedPostgresDSN(t, dsn)})
	})
}

func testUpstreamCredential(t *testing.T, config Config) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	store := openTestStore(t, ctx, config, ReadWriteCreate)
	const firstMaterial = "fixture-sensitive-first-token"
	const secondMaterial = "fixture-sensitive-second-token"
	name := "  同名凭据  "
	input := NewUpstreamCredential{
		UpstreamID:  1,
		DisplayName: &name,
		Material:    firstMaterial,
		Labels:      []string{" live ", "live", "key"},
		Authentication: map[NativeInterface]UpstreamAuth{
			NativeResponses: {Mode: UpstreamAuthBearer},
			NativeMessages:  {Mode: UpstreamAuthHeader, HeaderName: "X-Api-Key", Prefix: "Fixed "},
			NativeGemini:    {Mode: UpstreamAuthHeader, HeaderName: "x-goog-api-key"},
		},
		ModelAccess: map[NativeInterface]ModelAccess{NativeResponses: {Mode: ModelAccessDiscovery, Models: []string{"fixture-model"}}},
	}
	if id, err := store.CreateUpstreamCredential(ctx, input); id != 0 || !errors.Is(err, ErrDatabaseUninitialized) {
		t.Fatalf("create credential in empty database = %d, %v", id, err)
	}
	if _, err := store.GetUpstreamCredential(ctx, 1); !errors.Is(err, ErrDatabaseUninitialized) {
		t.Fatalf("read credential from empty database = %v", err)
	}
	if err := store.Initialize(ctx, "admin", []byte("fixture password")); err != nil {
		t.Fatal(err)
	}

	createOwner := func() int64 {
		t.Helper()
		id, err := store.CreateUpstream(ctx, UpstreamConfig{Labels: []string{"owner"}, Connections: map[NativeInterface]UpstreamConnection{
			NativeResponses: {BaseURL: "https://upstream.test"},
		}})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	firstOwner, otherOwner := createOwner(), createOwner()
	createCredential := func(input NewUpstreamCredential) int64 {
		t.Helper()
		id, err := store.CreateUpstreamCredential(ctx, input)
		if err != nil || id <= 0 {
			t.Fatalf("create credential = %d, %v", id, err)
		}
		return id
	}
	input.UpstreamID = firstOwner
	first := createCredential(input)
	siblingInput := input
	siblingInput.Material = secondMaterial
	siblingInput.Labels = nil
	siblingInput.Authentication = map[NativeInterface]UpstreamAuth{NativeChatCompletions: {Mode: UpstreamAuthBearer}}
	siblingInput.ModelAccess = nil
	sibling := createCredential(siblingInput)
	otherInput := input
	otherInput.UpstreamID = otherOwner
	copied := createCredential(otherInput)
	if first >= sibling || sibling >= copied {
		t.Fatalf("created credentials have non-increasing IDs %d, %d, %d", first, sibling, copied)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reader := openTestStore(t, ctx, config, ReadOnly)
	store = openTestStore(t, ctx, config, ReadWrite)
	for _, want := range []struct {
		id     int64
		input  NewUpstreamCredential
		labels []string
	}{{first, input, []string{"key", "live"}}, {sibling, siblingInput, nil}, {copied, otherInput, []string{"key", "live"}}} {
		saved, err := reader.GetUpstreamCredential(ctx, want.id)
		expected := UpstreamCredential{
			ID: want.id, UpstreamID: want.input.UpstreamID, DisplayName: want.input.DisplayName,
			Labels: want.labels, Authentication: want.input.Authentication,
			Enabled: true, ModelAccess: want.input.ModelAccess, PolicyBindings: []PolicyBinding{},
		}
		if err != nil || !reflect.DeepEqual(saved, expected) {
			t.Fatalf("verify saved credential ID %d = %+v, %v", want.id, saved, err)
		}
		encoded, err := json.Marshal(saved)
		if err != nil || strings.Contains(string(encoded), want.input.Material) {
			t.Fatalf("encode saved credential ID %d returned material or error %v", want.id, err)
		}
		err = reader.transact(ctx, sql.TxOptions{ReadOnly: true}, "", func(tx transaction) error {
			material, err := tx.UpstreamCredential.Query().Where(upstreamcredential.IDEQ(want.id)).
				Select(upstreamcredential.FieldMaterial).String(ctx)
			if err != nil {
				return dbError("read test credential material", err)
			}
			if material != want.input.Material {
				return errors.New("stored material does not match the input")
			}
			return nil
		})
		if err != nil {
			t.Fatalf("verify material for credential ID %d: %v", want.id, err)
		}
	}
	if id, err := reader.CreateUpstreamCredential(ctx, input); id != 0 || !errors.Is(err, ErrDatabaseReadOnly) {
		t.Fatalf("create credential using ReadOnly mode = %d, %v", id, err)
	}
	if _, err := reader.GetUpstreamCredential(ctx, copied+1); !errors.Is(err, ErrUpstreamCredentialNotFound) {
		t.Fatalf("get missing credential = %v", err)
	}

	engine := store.driver.Dialect()
	prefix := schemaPrefix(engine)
	countRecords := func() [2]int {
		t.Helper()
		var counts [2]int
		for i, table := range []string{"relay_upstream_credentials", "relay_upstream_credential_auth"} {
			err := reader.driver.DB().QueryRowContext(ctx, "SELECT count(*) FROM "+prefix+table).Scan(&counts[i])
			if err != nil {
				t.Fatal(dbError("count credential fixture rows", err))
			}
		}
		return counts
	}
	before := countRecords()
	badLabels := input
	badLabels.Labels = []string{"ok", "bad\nlabel"}
	if id, err := store.CreateUpstreamCredential(ctx, badLabels); id != 0 || !errors.Is(err, ErrInvalidUpstreamCredential) {
		t.Fatalf("create credential with invalid labels = %d, %v", id, err)
	}
	missingOwner := input
	missingOwner.UpstreamID = otherOwner + 1
	if id, err := store.CreateUpstreamCredential(ctx, missingOwner); id != 0 || !errors.Is(err, ErrUpstreamNotFound) {
		t.Fatalf("create credential for missing upstream = %d, %v", id, err)
	}
	if after := countRecords(); after != before {
		t.Fatalf("save with missing upstream changed row counts from %v to %v", before, after)
	}

	table, index := prefix+"relay_upstream_credential_auth", "reject_fixture_authentication"
	if engine == dialect.SQLite {
		table, index = "relay_upstream_credential_auth", prefix+index
	}
	execTestSQL(t, ctx, store, "CREATE UNIQUE INDEX "+index+" ON "+table+" (prefix) WHERE prefix = 'Fixed ' AND credential_id <> "+strconv.FormatInt(copied, 10))
	if id, err := store.CreateUpstreamCredential(ctx, input); id != 0 || err == nil ||
		!strings.HasPrefix(err.Error(), "insert upstream credential authentication") || strings.Contains(err.Error(), firstMaterial) {
		t.Fatalf("create credential with failing mode insert = %d, %v", id, err)
	}
	if after := countRecords(); after != before {
		t.Fatalf("failed mode insert changed row counts from %v to %v", before, after)
	}

	unassigned := NewUpstreamCredential{UpstreamID: firstOwner, Material: firstMaterial}
	greatest := createCredential(unassigned)
	empty, err := reader.GetUpstreamCredential(ctx, greatest)
	if err != nil || empty.UpstreamID != firstOwner || empty.DisplayName != nil || len(empty.Authentication) != 0 {
		t.Fatalf("credential with no interface modes = %+v, %v", empty, err)
	}
	execTestSQL(t, ctx, store, "DELETE FROM "+prefix+"relay_upstream_credentials WHERE id = "+strconv.FormatInt(greatest, 10))
	if id := createCredential(unassigned); id <= greatest {
		t.Fatalf("create credential after deleting ID %d reused ID %d", greatest, id)
	}

	execTestSQL(t, ctx, store, "ALTER TABLE "+prefix+"relay_upstream_credential_auth RENAME COLUMN prefix TO alternate_prefix")
	if _, err := reader.GetUpstreamCredential(ctx, first); !errors.Is(err, ErrIncompatibleSchema) {
		t.Fatalf("get credential with incompatible schema = %v", err)
	}
}

func TestUpstreamCredentialValidation(t *testing.T) {
	const material = "fixture-sensitive-token"
	for _, test := range []struct {
		name     string
		native   NativeInterface
		auth     UpstreamAuth
		material string
		valid    bool
	}{
		{name: "bearer", native: NativeResponses, auth: UpstreamAuth{Mode: UpstreamAuthBearer}, material: material, valid: true},
		{name: "header", native: NativeMessages, auth: UpstreamAuth{Mode: UpstreamAuthHeader, HeaderName: "X-Test-Key", Prefix: "Token "}, material: material, valid: true},
		{name: "missing mode", native: NativeResponses, material: material},
		{name: "unknown native interface", native: NativeInterface(material), auth: UpstreamAuth{Mode: UpstreamAuthBearer}, material: material},
		{name: "empty material", native: NativeMessages, auth: UpstreamAuth{Mode: UpstreamAuthBearer}},
		{name: "Bearer header override", native: NativeResponses, auth: UpstreamAuth{Mode: UpstreamAuthBearer, HeaderName: material}, material: material},
		{name: "invalid material", native: NativeResponses, auth: UpstreamAuth{Mode: UpstreamAuthBearer}, material: material + "\r\n"},
		{name: "invalid header name", native: NativeMessages, auth: UpstreamAuth{Mode: UpstreamAuthHeader, HeaderName: material + ":"}, material: material},
		{name: "invalid prefix", native: NativeMessages, auth: UpstreamAuth{Mode: UpstreamAuthHeader, HeaderName: "X-Test-Key", Prefix: material + "\r\n"}, material: material},
		{name: "Host", native: NativeMessages, auth: UpstreamAuth{Mode: UpstreamAuthHeader, HeaderName: "hOsT"}, material: material},
		{name: "framing", native: NativeMessages, auth: UpstreamAuth{Mode: UpstreamAuthHeader, HeaderName: "Content-Length"}, material: material},
		{name: "project", native: NativeResponses, auth: UpstreamAuth{Mode: UpstreamAuthHeader, HeaderName: "OpenAI-Project"}, material: material},
		{name: "version", native: NativeMessages, auth: UpstreamAuth{Mode: UpstreamAuthHeader, HeaderName: "Anthropic-Version"}, material: material},
	} {
		t.Run(test.name, func(t *testing.T) {
			input := NewUpstreamCredential{UpstreamID: 1, Material: test.material,
				Authentication: map[NativeInterface]UpstreamAuth{test.native: test.auth}}
			err := validateUpstreamCredential(input)
			if test.valid {
				if err != nil {
					t.Fatalf("valid input rejected: %v", err)
				}
				return
			}
			if !errors.Is(err, ErrInvalidUpstreamCredential) || strings.Contains(err.Error(), material) {
				t.Fatal("invalid input was accepted or the validation error exposed input")
			}
		})
	}
}
