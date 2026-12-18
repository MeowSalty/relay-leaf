package database

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	entsql "entgo.io/ent/dialect/sql"
	"relay-leaf/backend/internal/database/ent/gatewaykey"
	"relay-leaf/backend/internal/database/ent/requestprofile"
)

var (
	ErrInvalidGatewayKey  = errors.New("invalid gateway key configuration")
	ErrGatewayKeyNotFound = errors.New("gateway key does not exist")
)

// GatewayKey describes the saved key. ID identifies its independent caller scope.
type GatewayKey struct {
	ID               int64   `json:"id,string"`
	RequestProfileID int64   `json:"request_profile_id,string"`
	DisplayName      *string `json:"display_name"`
	Enabled          bool    `json:"enabled"`
	MaterialHint     string  `json:"material_hint,omitempty"`
	Generation       int64   `json:"-"`
}

type NewGatewayKey struct {
	RequestProfileID int64   `json:"request_profile_id,string"`
	DisplayName      *string `json:"display_name"`
}

// CreateGatewayKey binds a new key to an existing request profile. It returns
// the generated material after the transaction commits.
func (s *Store) CreateGatewayKey(ctx context.Context, input NewGatewayKey) (int64, string, error) {
	var id int64
	var material string
	err := s.transact(ctx, sql.TxOptions{}, "commit gateway key creation", func(tx transaction) error {
		state, err := readInitializationState(ctx, tx)
		if err != nil {
			return err
		}
		if state == Uninitialized {
			return ErrDatabaseUninitialized
		}

		id, material, err = createGatewayKey(ctx, tx, input)
		return err
	})
	if err != nil {
		return 0, "", err
	}
	return id, material, nil
}

// createGatewayKey requires an initialized schema in the caller's transaction.
func createGatewayKey(ctx context.Context, tx transaction, input NewGatewayKey) (int64, string, error) {
	if input.RequestProfileID <= 0 {
		return 0, "", fmt.Errorf("%w: request profile ID must be positive", ErrInvalidGatewayKey)
	}
	if !validDisplayName(input.DisplayName) {
		return 0, "", fmt.Errorf("%w: invalid display name", ErrInvalidGatewayKey)
	}
	if _, err := readRequestProfile(ctx, tx, input.RequestProfileID); err != nil {
		return 0, "", err
	}

	var random [32]byte
	rand.Read(random[:]) // crypto/rand.Read always fills the buffer.
	material := base64.RawURLEncoding.EncodeToString(random[:])
	digest := sha256.Sum256([]byte(material))
	key, err := tx.GatewayKey.Create().SetRequestProfileID(input.RequestProfileID).
		SetNillableDisplayName(input.DisplayName).SetMaterial(material).SetMaterialDigest(digest[:]).Save(ctx)
	if err != nil {
		return 0, "", dbError("insert gateway key", err)
	}
	return key.ID, material, nil
}

// GetGatewayKey returns the saved caller identity and request profile binding.
func (s *Store) GetGatewayKey(ctx context.Context, id int64) (GatewayKey, error) {
	var result GatewayKey
	err := s.readConfig(ctx, func(tx transaction) error {
		var err error
		result, err = readGatewayKey(ctx, tx, id)
		return err
	})
	return result, err
}

func readGatewayKey(ctx context.Context, tx transaction, id int64) (GatewayKey, error) {
	var result GatewayKey
	err := func() error {
		var rows []struct {
			DisplayName *string `sql:"display_name"`
			ProfileID   *int64  `sql:"profile_id"`
			Enabled     bool    `sql:"enabled"`
			Material    *string `sql:"material"`
			Generation  int64   `sql:"restriction_generation"`
		}
		err := tx.GatewayKey.Query().Where(gatewaykey.IDEQ(id)).Modify(func(root *entsql.Selector) {
			profile := entsql.Table(requestprofile.Table).Schema(strings.TrimSuffix(schemaPrefix(tx.Dialect()), "."))
			root.LeftJoin(profile).On(profile.C(requestprofile.FieldID), root.C(gatewaykey.FieldRequestProfileID)).
				Select(root.C(gatewaykey.FieldDisplayName), root.C(gatewaykey.FieldEnabled), root.C(gatewaykey.FieldMaterial), root.C(gatewaykey.FieldRestrictionGeneration)).
				AppendSelectAs(profile.C(requestprofile.FieldID), "profile_id")
		}).Scan(ctx, &rows)
		if err != nil {
			return dbError("read gateway key", err)
		}
		if len(rows) == 0 {
			return ErrGatewayKeyNotFound
		}
		key := rows[0]
		if id <= 0 || key.ProfileID == nil || *key.ProfileID <= 0 || !validDisplayName(key.DisplayName) ||
			key.Material == nil || !utf8.ValidString(*key.Material) {
			return fmt.Errorf("%w: stored gateway key metadata is invalid", ErrUnverifiedDatabase)
		}
		hint := SecretHint(*key.Material)
		result = GatewayKey{
			ID:               id,
			RequestProfileID: *key.ProfileID,
			DisplayName:      key.DisplayName,
			Enabled:          key.Enabled,
			MaterialHint:     hint,
			Generation:       key.Generation,
		}
		return nil
	}()
	if err != nil {
		return GatewayKey{}, err
	}
	return result, nil
}
