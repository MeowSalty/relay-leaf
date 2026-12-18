package database

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"time"

	"relay-leaf/backend/internal/admin"
	"relay-leaf/backend/internal/database/ent"
	"relay-leaf/backend/internal/database/ent/adminaccount"
	"relay-leaf/backend/internal/database/ent/admincredential"
	"relay-leaf/backend/internal/database/ent/admintoken"
)

type AdminAccount struct {
	ID       string `json:"id"`
	Username string `json:"username"`
	Enabled  bool   `json:"enabled"`
}

type AdminAuthorization struct {
	AccountID  string
	Generation int64
	Expires    time.Time
	TokenID    int64
	Scopes     []string
}

func (a AdminAuthorization) IsToken() bool {
	return a.TokenID > 0
}

func (a AdminAuthorization) HasScope(scope string) bool {
	for _, s := range a.Scopes {
		if s == scope {
			return true
		}
	}
	return false
}

var (
	ErrAdminAuthentication = errors.New("administrator authentication is not valid")
	ErrAdminAccountMissing = errors.New("administrator account does not exist")
	ErrAdminUsernameTaken  = errors.New("administrator username is already registered")
	ErrLastAdminAccount    = errors.New("at least one administrator account must remain enabled")
	ErrAdminInvalidInput   = errors.New("invalid administrator account input")
)

type adminAuthorizationKey struct{}

func WithAdminAuthorization(ctx context.Context, auth AdminAuthorization) context.Context {
	return context.WithValue(ctx, adminAuthorizationKey{}, auth)
}

func WithoutAdminAuthorization(ctx context.Context) context.Context {
	return context.WithValue(ctx, adminAuthorizationKey{}, struct{}{})
}

func verifyAdmin(ctx context.Context, tx transaction, auth AdminAuthorization) (AdminAccount, error) {
	if auth.TokenID > 0 {
		if auth.AccountID == "" {
			return AdminAccount{}, ErrAdminAuthentication
		}
		tok, err := tx.AdminToken.Get(ctx, auth.TokenID)
		if ent.IsNotFound(err) {
			return AdminAccount{}, ErrAdminAuthentication
		}
		if err != nil {
			return AdminAccount{}, dbError("verify administrator token authorization", err)
		}
		now := time.Now().UTC()
		if tok.AccountID != auth.AccountID || tok.RevokedAt != nil || (tok.ExpiresAt != nil && !now.Before(*tok.ExpiresAt)) {
			return AdminAccount{}, ErrAdminAuthentication
		}
		result, err := tx.AdminAccount.Get(ctx, auth.AccountID)
		if ent.IsNotFound(err) || (err == nil && !result.Enabled) {
			return AdminAccount{}, ErrAdminAuthentication
		}
		if err != nil {
			return AdminAccount{}, dbError("verify administrator token owner", err)
		}
		return accountSummary(result), nil
	}
	if !time.Now().Before(auth.Expires) {
		return AdminAccount{}, ErrAdminAuthentication
	}
	result, err := tx.AdminAccount.Get(ctx, auth.AccountID)
	if ent.IsNotFound(err) || (err == nil && (!result.Enabled || result.AuthGeneration != auth.Generation)) {
		return AdminAccount{}, ErrAdminAuthentication
	}
	if err != nil {
		return AdminAccount{}, dbError("verify administrator authorization", err)
	}
	return accountSummary(result), nil
}

// DeliverAdmin orders the start of an already prepared response against
// authorization changes made by the local recovery command or HTTP requests.
func (s *Store) DeliverAdmin(ctx context.Context, auth AdminAuthorization, deliver func(AdminAccount) error) error {
	completed := errors.New("administrator response started")
	// SQLite needs an immediate transaction even under WAL, whose ordinary
	// readers may otherwise overlap recovery writes from another process.
	err := s.transact(ctx, sql.TxOptions{}, "", func(tx transaction) error {
		account, err := verifyAdmin(ctx, tx, auth)
		if err != nil {
			return err
		}
		if err := deliver(account); err != nil {
			return err
		}
		return completed
	})
	if err == completed {
		return nil
	}
	return err
}

func (s *Store) AuthenticateAdmin(ctx context.Context, username string, password []byte, expires time.Time) (AdminAccount, AdminAuthorization, error) {
	var account AdminAccount
	var auth AdminAuthorization
	if admin.ValidateUsername(username) != nil || admin.ValidatePassword(password) != nil {
		return account, auth, ErrAdminAuthentication
	}
	var id, hash string
	var generation int64
	err := s.readConfig(ctx, func(tx transaction) error {
		row, err := tx.AdminAccount.Query().Where(adminaccount.UsernameEQ(username)).Only(ctx)
		if ent.IsNotFound(err) || (err == nil && !row.Enabled) {
			return ErrAdminAuthentication
		}
		if err != nil {
			return dbError("locate administrator login", err)
		}
		id, generation = row.ID, row.AuthGeneration
		hash, err = readAdminPassword(ctx, tx, id)
		return err
	})
	if err != nil {
		return account, auth, err
	}
	if !admin.CheckPassword(password, hash) {
		return account, auth, ErrAdminAuthentication
	}
	auth = AdminAuthorization{AccountID: id, Generation: generation, Expires: expires}
	err = s.DeliverAdmin(ctx, auth, func(current AdminAccount) error {
		account = current
		return nil
	})
	return account, auth, err
}

func (s *Store) AdminAccounts(ctx context.Context) ([]AdminAccount, error) {
	accounts := make([]AdminAccount, 0)
	err := s.readConfig(ctx, func(tx transaction) error {
		rows, err := tx.AdminAccount.Query().Order(adminaccount.ByUsername()).All(ctx)
		if err != nil {
			return dbError("list administrator accounts", err)
		}
		for _, row := range rows {
			accounts = append(accounts, accountSummary(row))
		}
		return nil
	})
	return accounts, err
}

func (s *Store) CreateAdmin(ctx context.Context, username string, password []byte) (string, error) {
	if admin.ValidateUsername(username) != nil || admin.ValidatePassword(password) != nil {
		return "", ErrAdminInvalidInput
	}
	hash, err := admin.HashPassword(password)
	if err != nil {
		return "", err
	}
	id := rand.Text()
	err = s.maintainConfig(ctx, "commit administrator creation", []string{adminaccount.Table}, func(tx transaction) error {
		exists, err := tx.AdminAccount.Query().Where(adminaccount.UsernameEQ(username)).Exist(ctx)
		if err != nil {
			return dbError("check administrator username", err)
		}
		if exists {
			return ErrAdminUsernameTaken
		}
		if err := tx.AdminAccount.Create().SetID(id).SetUsername(username).SetEnabled(true).Exec(ctx); err != nil {
			return dbError("save administrator account", err)
		}
		if err := tx.AdminCredential.Create().SetAdminID(id).SetPasswordHash(hash).Exec(ctx); err != nil {
			return dbError("save administrator credential", err)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return id, nil
}

func (s *Store) SetAdminEnabled(ctx context.Context, id string, enabled bool) error {
	return s.maintainConfig(ctx, "commit administrator state", []string{adminaccount.Table, admintoken.Table}, func(tx transaction) error {
		row, err := tx.AdminAccount.Get(ctx, id)
		if ent.IsNotFound(err) {
			return ErrAdminAccountMissing
		}
		if err != nil {
			return dbError("read administrator status", err)
		}
		if row.Enabled == enabled {
			return nil
		}
		update := tx.AdminAccount.UpdateOneID(id).SetEnabled(enabled)
		if !enabled {
			count, err := tx.AdminAccount.Query().Where(adminaccount.EnabledEQ(true)).Count(ctx)
			if err != nil {
				return dbError("count enabled administrators", err)
			}
			if count <= 1 {
				return ErrLastAdminAccount
			}
			update.AddAuthGeneration(1)
		}
		if err := update.Exec(ctx); err != nil {
			return dbError("save administrator status", err)
		}
		if !enabled {
			if err := revokeAccountAdminTokens(ctx, tx, id, time.Now().UTC()); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) ChangeAdminPassword(ctx context.Context, auth AdminAuthorization, current, password []byte) error {
	return s.ChangeAdminPasswordWithOptions(ctx, auth, current, password, false)
}

func (s *Store) ChangeAdminPasswordWithOptions(ctx context.Context, auth AdminAuthorization, current, password []byte, revokeTokens bool) error {
	if admin.ValidatePassword(current) != nil || admin.ValidatePassword(password) != nil {
		return ErrAdminInvalidInput
	}
	ctx = WithAdminAuthorization(ctx, auth)
	var old string
	if err := s.readConfig(ctx, func(tx transaction) error {
		var err error
		old, err = readAdminPassword(ctx, tx, auth.AccountID)
		return err
	}); err != nil {
		return err
	}
	if !admin.CheckPassword(current, old) {
		return ErrAdminAuthentication
	}
	hash, err := admin.HashPassword(password)
	if err != nil {
		return err
	}
	tables := []string{adminaccount.Table, admincredential.Table}
	if revokeTokens {
		tables = append(tables, admintoken.Table)
	}
	return s.maintainConfig(ctx, "commit administrator password change", tables, func(tx transaction) error {
		verifier, err := readAdminPassword(ctx, tx, auth.AccountID)
		if err != nil {
			return err
		}
		if old != verifier {
			return ErrAdminAuthentication
		}
		if err := saveAdminPassword(ctx, tx, auth.AccountID, hash, false); err != nil {
			return err
		}
		if revokeTokens {
			if err := revokeAccountAdminTokens(ctx, tx, auth.AccountID, time.Now().UTC()); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) RecoverAdmin(ctx context.Context, username string, password []byte, enable bool) error {
	if admin.ValidateUsername(username) != nil || admin.ValidatePassword(password) != nil {
		return ErrAdminInvalidInput
	}
	hash, err := admin.HashPassword(password)
	if err != nil {
		return err
	}
	return s.maintainConfig(ctx, "commit administrator recovery", []string{adminaccount.Table, admincredential.Table}, func(tx transaction) error {
		account, err := tx.AdminAccount.Query().Where(adminaccount.UsernameEQ(username)).Only(ctx)
		if ent.IsNotFound(err) {
			return ErrAdminAccountMissing
		}
		if err != nil {
			return dbError("locate administrator for recovery", err)
		}
		return saveAdminPassword(ctx, tx, account.ID, hash, enable)
	})
}

func accountSummary(account *ent.AdminAccount) AdminAccount {
	return AdminAccount{ID: account.ID, Username: account.Username, Enabled: account.Enabled}
}

func readAdminPassword(ctx context.Context, tx transaction, id string) (string, error) {
	hash, err := tx.AdminCredential.Query().Where(admincredential.AdminIDEQ(id)).Select(admincredential.FieldPasswordHash).String(ctx)
	if err != nil || !admin.ValidPasswordHash(hash) {
		return "", ErrUnverifiedDatabase
	}
	return hash, nil
}

func saveAdminPassword(ctx context.Context, tx transaction, id, hash string, enable bool) error {
	updated, err := tx.AdminCredential.Update().Where(admincredential.AdminIDEQ(id)).SetPasswordHash(hash).Save(ctx)
	if err != nil || updated != 1 {
		return ErrUnverifiedDatabase
	}
	account := tx.AdminAccount.UpdateOneID(id).AddAuthGeneration(1)
	if enable {
		account.SetEnabled(true)
	}
	if err := account.Exec(ctx); err != nil {
		return dbError("revoke previous administrator authorizations", err)
	}
	return nil
}
