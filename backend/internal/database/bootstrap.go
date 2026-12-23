package database

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"

	"relay-leaf/backend/internal/admin"
	"relay-leaf/backend/internal/database/ent/admincredential"
)

type InitializationState string

const (
	Uninitialized InitializationState = "uninitialized"
	Initialized   InitializationState = "initialized"
)

var (
	ErrAlreadyInitialized = errors.New("database is already initialized")
	ErrUnverifiedDatabase = errors.New("database initialization state cannot be verified")
)

func (s *Store) InitializationStatus(ctx context.Context) (InitializationState, error) {
	var state InitializationState
	err := s.transact(ctx, sql.TxOptions{ReadOnly: true}, "", func(tx transaction) error {
		var err error
		state, err = readInitializationState(ctx, tx)
		return err
	})
	return state, err
}

func (s *Store) ConfigurationStatus(ctx context.Context) (InitializationState, bool, error) {
	var state InitializationState
	var hasProfiles bool
	err := s.transact(ctx, sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead}, "", func(tx transaction) error {
		var err error
		state, err = readInitializationState(ctx, tx)
		if err != nil || state != Initialized {
			return err
		}
		hasProfiles, err = tx.RequestProfile.Query().Exist(ctx)
		if err != nil {
			return dbError("check for saved request profiles", err)
		}
		return nil
	})
	return state, hasProfiles, err
}

func (s *Store) Initialize(ctx context.Context, username string, password []byte) error {
	if err := admin.ValidateUsername(username); err != nil {
		return err
	}
	hash, err := admin.HashPassword(password)
	if err != nil {
		return err
	}
	return s.initialize(ctx, rand.Text(), username, hash)
}

func (s *Store) initialize(ctx context.Context, id, username, hash string) error {
	return s.transact(ctx, sql.TxOptions{}, "commit initialization; check admin status", func(tx transaction) error {
		state, err := readInitializationState(ctx, tx)
		if err != nil {
			return err
		}
		if state == Initialized {
			return ErrAlreadyInitialized
		}
		if err := createSchemaTables(ctx, tx); err != nil {
			return err
		}
		if err := tx.AdminAccount.Create().SetID(id).SetUsername(username).SetEnabled(true).Exec(ctx); err != nil {
			return dbError("save initial administrator", err)
		}
		if err := tx.AdminCredential.Create().SetAdminID(id).SetPasswordHash(hash).Exec(ctx); err != nil {
			return dbError("save initial administrator credential", err)
		}
		if err := tx.Initialization.Create().SetID(1).SetFirstAdminID(id).SetSchemaVersion(CurrentSchemaVersion).Exec(ctx); err != nil {
			return dbError("save initialization marker", err)
		}
		return verifyInitializationMarker(ctx, tx)
	})
}

func readInitializationState(ctx context.Context, tx transaction) (InitializationState, error) {
	empty, err := inspectSchema(ctx, tx)
	if err != nil {
		return "", err
	}
	if empty {
		return Uninitialized, nil
	}
	if err := verifyInitializationMarker(ctx, tx); err != nil {
		return "", err
	}
	return Initialized, nil
}

func verifyInitializationMarker(ctx context.Context, tx transaction) error {
	state, err := tx.Initialization.Query().Only(ctx)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrUnverifiedDatabase, dbError("read initialization marker", err))
	}
	if state.SchemaVersion != CurrentSchemaVersion {
		return ErrIncompatibleSchema
	}
	if state.ID != 1 || state.FirstAdminID == "" {
		return ErrUnverifiedDatabase
	}
	account, err := tx.AdminAccount.Get(ctx, state.FirstAdminID)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrUnverifiedDatabase, dbError("read initial administrator", err))
	}
	hash, err := tx.AdminCredential.Query().Where(admincredential.AdminIDEQ(account.ID)).
		Select(admincredential.FieldPasswordHash).String(ctx)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrUnverifiedDatabase, dbError("read initial administrator credential", err))
	}
	if admin.ValidateUsername(account.Username) != nil || !admin.ValidPasswordHash(hash) {
		return ErrUnverifiedDatabase
	}
	return nil
}
