package database

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	"relay-leaf/backend/internal/database/ent"
	"relay-leaf/backend/internal/database/ent/gatewaykey"
)

func TestGatewayKey(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		testGatewayKey(t, Config{SQLitePath: filepath.Join(t.TempDir(), "gateway-keys.db")})
	})
	t.Run("postgres", func(t *testing.T) {
		dsn := os.Getenv("RELAY_LEAF_TEST_POSTGRES_DSN")
		if dsn == "" {
			t.Skip("RELAY_LEAF_TEST_POSTGRES_DSN is unset")
		}
		testGatewayKey(t, Config{Engine: dialect.Postgres, PostgresURL: isolatedPostgresDSN(t, dsn)})
	})
}

func testGatewayKey(t *testing.T, config Config) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	store := openTestStore(t, ctx, config, ReadWriteCreate)
	input := NewGatewayKey{RequestProfileID: 1}
	if id, material, err := store.CreateGatewayKey(ctx, input); id != 0 || material != "" ||
		!errors.Is(err, ErrDatabaseUninitialized) {
		t.Fatalf("create key in empty database = ID %d, material set %t, error %v", id, material != "", err)
	}
	if _, err := store.GetGatewayKey(ctx, 1); !errors.Is(err, ErrDatabaseUninitialized) {
		t.Fatalf("read key from empty database = %v", err)
	}
	if err := store.Initialize(ctx, "admin", []byte("fixture password")); err != nil {
		t.Fatal(err)
	}
	profileID, err := store.CreateRequestProfile(ctx, NewRequestProfile{TargetSelection: &NewTargetSelection{}})
	if err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		name  string
		input NewGatewayKey
		err   error
	}{
		{"absent binding", NewGatewayKey{}, ErrInvalidGatewayKey},
		{"unknown profile", NewGatewayKey{RequestProfileID: profileID + 1}, ErrRequestProfileNotFound},
	} {
		if id, material, err := store.CreateGatewayKey(ctx, test.input); id != 0 || material != "" ||
			!errors.Is(err, test.err) {
			t.Fatalf("%s = ID %d, material set %t, error %v", test.name, id, material != "", err)
		}
	}

	createKey := func(input NewGatewayKey) (int64, string) {
		t.Helper()
		id, material, err := store.CreateGatewayKey(ctx, input)
		if err != nil || id <= 0 {
			t.Fatalf("create key = ID %d, error %v", id, err)
		}
		if decoded, err := base64.RawURLEncoding.Strict().DecodeString(material); err != nil || len(decoded) != 32 {
			t.Fatal("generated key material must encode 32 bytes in unpadded base64url")
		}
		return id, material
	}
	name := "共享配置的 Key"
	input = NewGatewayKey{RequestProfileID: profileID, DisplayName: &name}
	firstID, firstMaterial := createKey(input)
	secondID, secondMaterial := createKey(input)
	if secondID <= firstID || secondMaterial == firstMaterial {
		t.Fatal("two keys sharing a profile must have separate IDs and materials")
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reader := openTestStore(t, ctx, config, ReadOnly)
	store = openTestStore(t, ctx, config, ReadWrite)
	for _, want := range []struct {
		id       int64
		material string
	}{{firstID, firstMaterial}, {secondID, secondMaterial}} {
		key, err := reader.GetGatewayKey(ctx, want.id)
		if err != nil || key.ID != want.id || key.RequestProfileID != profileID ||
			key.DisplayName == nil || *key.DisplayName != name {
			t.Fatalf("get key %d = ID %d, profile %d, error %v", want.id, key.ID, key.RequestProfileID, err)
		}
		metadata, err := json.Marshal(key)
		digest := sha256.Sum256([]byte(want.material))
		if err != nil || bytes.Contains(metadata, []byte(want.material)) ||
			bytes.Contains(metadata, []byte(base64.StdEncoding.EncodeToString(digest[:]))) {
			t.Fatalf("metadata for key %d returned secret data or an error", want.id)
		}
		err = reader.transact(ctx, sql.TxOptions{ReadOnly: true}, "", func(tx transaction) error {
			key, err := tx.GatewayKey.Query().Where(gatewaykey.IDEQ(want.id)).
				Select(gatewaykey.FieldMaterial, gatewaykey.FieldMaterialDigest).Only(ctx)
			if err != nil {
				return dbError("read stored test key material", err)
			}
			if key.Material != want.material || !bytes.Equal(key.MaterialDigest, digest[:]) {
				return errors.New("stored key material or digest did not match")
			}
			return nil
		})
		if err != nil {
			t.Fatalf("verify stored key %d: %v", want.id, err)
		}
	}
	if id, material, err := reader.CreateGatewayKey(ctx, input); id != 0 || material != "" ||
		!errors.Is(err, ErrDatabaseReadOnly) {
		t.Fatalf("create key using ReadOnly mode = ID %d, material set %t, error %v", id, material != "", err)
	}

	errProfileStillReferenced := errors.New("request profile still referenced")
	err = store.transact(ctx, sql.TxOptions{}, "delete referenced request profile", func(tx transaction) error {
		err := tx.RequestProfile.DeleteOneID(profileID).Exec(ctx)
		if ent.IsConstraintError(err) {
			return errProfileStillReferenced
		}
		if err != nil {
			return dbError("delete request profile fixture", err)
		}
		return nil
	})
	if !errors.Is(err, errProfileStillReferenced) {
		t.Fatalf("delete referenced request profile = %v", err)
	}

	err = store.transact(ctx, sql.TxOptions{}, "delete key fixture", func(tx transaction) error {
		if err := tx.GatewayKey.DeleteOneID(secondID).Exec(ctx); err != nil {
			return dbError("delete key fixture", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reader.GetGatewayKey(ctx, secondID); !errors.Is(err, ErrGatewayKeyNotFound) {
		t.Fatalf("get missing key %d = %v", secondID, err)
	}
	replacement, _ := createKey(NewGatewayKey{RequestProfileID: profileID})
	if replacement <= secondID {
		t.Fatalf("new key ID %d must not reuse deleted key ID %d", replacement, secondID)
	}

	prefix := schemaPrefix(store.driver.Dialect())
	table, index := prefix+gatewaykey.Table, "reject_fixture_gateway_key"
	if store.driver.Dialect() == dialect.SQLite {
		table, index = gatewaykey.Table, prefix+index
	}
	execTestSQL(t, ctx, store, "CREATE UNIQUE INDEX "+index+" ON "+table+" (display_name)")
	if id, material, err := store.CreateGatewayKey(ctx, input); id != 0 || material != "" || err == nil ||
		!strings.HasPrefix(err.Error(), "insert gateway key") || strings.Contains(err.Error(), name) {
		t.Fatalf("create key when insert fails = ID %d, material set %t, error %v", id, material != "", err)
	}
}
