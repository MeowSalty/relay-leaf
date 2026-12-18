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
	"time"
	"unicode"
	"unicode/utf8"

	entsql "entgo.io/ent/dialect/sql"
	"relay-leaf/backend/internal/database/ent"
	"relay-leaf/backend/internal/database/ent/adminaccount"
	"relay-leaf/backend/internal/database/ent/admintoken"
)

const (
	AdminTokenScopeRead        = "read"
	AdminTokenScopeConfigWrite = "config:write"
	AdminTokenPrefix           = "rlm_"

	adminTokenRawLength           = len(AdminTokenPrefix) + 43
	adminTokenPrefixLength        = 12
	maxAdminTokenDisplayNameBytes = 128
)

var ErrAdminTokenMissing = errors.New("administrator API token does not exist")

// AdminToken describes the persisted metadata of a scoped management API token.
// Raw token material and its SHA-256 digest are never included here.
type AdminToken struct {
	ID              int64      `json:"id,string"`
	AccountID       string     `json:"account_id"`
	AccountUsername string     `json:"account_username"`
	DisplayName     string     `json:"display_name"`
	TokenPrefix     string     `json:"token_prefix"`
	Scopes          []string   `json:"scopes"`
	CreatedAt       time.Time  `json:"created_at"`
	ExpiresAt       *time.Time `json:"expires_at,omitempty"`
	LastUsedAt      *time.Time `json:"last_used_at,omitempty"`
	RevokedAt       *time.Time `json:"revoked_at,omitempty"`
}

func validateAdminTokenDisplayName(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > maxAdminTokenDisplayNameBytes || !utf8.ValidString(trimmed) || strings.ContainsFunc(trimmed, unicode.IsControl) {
		return "", &FieldInputError{
			Field: "display_name",
			Err:   fmt.Errorf("%w: display_name must contain 1 to 128 UTF-8 bytes without control characters", ErrAdminInvalidInput),
		}
	}
	return trimmed, nil
}

func normalizeAdminTokenScopes(scopes []string) ([]string, error) {
	if len(scopes) == 0 {
		return nil, &FieldInputError{
			Field: "scopes",
			Err:   fmt.Errorf("%w: scopes must contain at least one scope", ErrAdminInvalidInput),
		}
	}
	var hasRead, hasConfigWrite bool
	for _, scope := range scopes {
		switch scope {
		case AdminTokenScopeRead:
			if hasRead {
				return nil, &FieldInputError{
					Field: "scopes",
					Err:   fmt.Errorf("%w: duplicate scope", ErrAdminInvalidInput),
				}
			}
			hasRead = true
		case AdminTokenScopeConfigWrite:
			if hasConfigWrite {
				return nil, &FieldInputError{
					Field: "scopes",
					Err:   fmt.Errorf("%w: duplicate scope", ErrAdminInvalidInput),
				}
			}
			hasConfigWrite = true
		default:
			return nil, &FieldInputError{
				Field: "scopes",
				Err:   fmt.Errorf("%w: unsupported scope", ErrAdminInvalidInput),
			}
		}
	}
	normalized := make([]string, 0, 2)
	if hasRead {
		normalized = append(normalized, AdminTokenScopeRead)
	}
	if hasConfigWrite {
		normalized = append(normalized, AdminTokenScopeConfigWrite)
	}
	return normalized, nil
}

func utcTimePtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

func adminTokenSummary(row *ent.AdminToken, username string) (AdminToken, error) {
	if row == nil || row.ID <= 0 || row.AccountID == "" || row.DisplayName == "" || row.TokenPrefix == "" {
		return AdminToken{}, fmt.Errorf("%w: stored administrator token metadata is invalid", ErrUnverifiedDatabase)
	}
	scopes, err := normalizeAdminTokenScopes(row.Scopes)
	if err != nil {
		return AdminToken{}, fmt.Errorf("%w: stored administrator token scopes are invalid", ErrUnverifiedDatabase)
	}
	return AdminToken{
		ID:              row.ID,
		AccountID:       row.AccountID,
		AccountUsername: username,
		DisplayName:     row.DisplayName,
		TokenPrefix:     row.TokenPrefix,
		Scopes:          scopes,
		CreatedAt:       row.CreatedAt.UTC(),
		ExpiresAt:       utcTimePtr(row.ExpiresAt),
		LastUsedAt:      utcTimePtr(row.LastUsedAt),
		RevokedAt:       utcTimePtr(row.RevokedAt),
	}, nil
}

// CreateAdminToken creates a new scoped management API token owned by accountID.
// The plaintext rawToken is returned only once after the transaction commits.
func (s *Store) CreateAdminToken(ctx context.Context, accountID, displayName string, scopes []string, expiresAt *time.Time) (AdminToken, string, error) {
	trimmedName, err := validateAdminTokenDisplayName(displayName)
	if err != nil {
		return AdminToken{}, "", err
	}
	normalizedScopes, err := normalizeAdminTokenScopes(scopes)
	if err != nil {
		return AdminToken{}, "", err
	}
	var normalizedExpiry *time.Time
	if expiresAt != nil {
		exp := expiresAt.UTC()
		if !exp.After(time.Now().UTC()) {
			return AdminToken{}, "", &FieldInputError{
				Field: "expires_at",
				Err:   fmt.Errorf("%w: expires_at must be in the future", ErrAdminInvalidInput),
			}
		}
		normalizedExpiry = &exp
	}
	if accountID == "" {
		return AdminToken{}, "", ErrAdminAccountMissing
	}

	var random [32]byte
	rand.Read(random[:]) // crypto/rand.Read always fills the buffer.
	rawToken := AdminTokenPrefix + base64.RawURLEncoding.EncodeToString(random[:])
	prefix := rawToken[:adminTokenPrefixLength]
	digest := sha256.Sum256([]byte(rawToken))

	var created AdminToken
	err = s.maintainConfig(ctx, "commit administrator token creation", []string{adminaccount.Table, admintoken.Table}, func(tx transaction) error {
		account, err := tx.AdminAccount.Get(ctx, accountID)
		if ent.IsNotFound(err) {
			return ErrAdminAccountMissing
		}
		if err != nil {
			return dbError("locate administrator token owner", err)
		}
		if !account.Enabled {
			return ErrAdminAuthentication
		}
		now := time.Now().UTC()
		if normalizedExpiry != nil && !normalizedExpiry.After(now) {
			return &FieldInputError{
				Field: "expires_at",
				Err:   fmt.Errorf("%w: expires_at must be in the future", ErrAdminInvalidInput),
			}
		}
		builder := tx.AdminToken.Create().
			SetAccountID(account.ID).
			SetDisplayName(trimmedName).
			SetTokenPrefix(prefix).
			SetTokenDigest(digest[:]).
			SetScopes(normalizedScopes).
			SetCreatedAt(now)
		if normalizedExpiry != nil {
			builder.SetExpiresAt(*normalizedExpiry)
		}
		row, err := builder.Save(ctx)
		if err != nil {
			return dbError("save administrator token", err)
		}
		created, err = adminTokenSummary(row, account.Username)
		return err
	})
	if err != nil {
		return AdminToken{}, "", err
	}
	return created, rawToken, nil
}

// AdminTokens lists all persisted management API tokens ordered by created_at DESC, id DESC.
func (s *Store) AdminTokens(ctx context.Context) ([]AdminToken, error) {
	items := make([]AdminToken, 0)
	err := s.readConfig(ctx, func(tx transaction) error {
		rows, err := tx.AdminToken.Query().
			Order(admintoken.ByCreatedAt(entsql.OrderDesc()), admintoken.ByID(entsql.OrderDesc())).
			All(ctx)
		if err != nil {
			return dbError("list administrator tokens", err)
		}
		accounts, err := tx.AdminAccount.Query().
			Select(adminaccount.FieldID, adminaccount.FieldUsername).
			All(ctx)
		if err != nil {
			return dbError("list administrator token owners", err)
		}
		usernames := make(map[string]string, len(accounts))
		for _, acct := range accounts {
			usernames[acct.ID] = acct.Username
		}
		items = make([]AdminToken, 0, len(rows))
		for _, row := range rows {
			username, ok := usernames[row.AccountID]
			if !ok {
				return fmt.Errorf("%w: stored administrator token owner is missing", ErrUnverifiedDatabase)
			}
			summary, err := adminTokenSummary(row, username)
			if err != nil {
				return err
			}
			items = append(items, summary)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return items, nil
}

// GetAdminToken returns metadata for one persisted management API token.
func (s *Store) GetAdminToken(ctx context.Context, id int64) (AdminToken, error) {
	if id <= 0 {
		return AdminToken{}, ErrAdminTokenMissing
	}
	var item AdminToken
	err := s.readConfig(ctx, func(tx transaction) error {
		row, err := tx.AdminToken.Get(ctx, id)
		if ent.IsNotFound(err) {
			return ErrAdminTokenMissing
		}
		if err != nil {
			return dbError("read administrator token", err)
		}
		account, err := tx.AdminAccount.Get(ctx, row.AccountID)
		if ent.IsNotFound(err) {
			return fmt.Errorf("%w: stored administrator token owner is missing", ErrUnverifiedDatabase)
		}
		if err != nil {
			return dbError("read administrator token owner", err)
		}
		item, err = adminTokenSummary(row, account.Username)
		return err
	})
	return item, err
}

// RevokeAdminToken irreversibly marks the token revoked. Already-revoked tokens
// succeed idempotently and return their current persisted metadata.
func (s *Store) RevokeAdminToken(ctx context.Context, id int64) (AdminToken, error) {
	if id <= 0 {
		return AdminToken{}, ErrAdminTokenMissing
	}
	var item AdminToken
	err := s.maintainConfig(ctx, "commit administrator token revocation", []string{adminaccount.Table, admintoken.Table}, func(tx transaction) error {
		row, err := tx.AdminToken.Get(ctx, id)
		if ent.IsNotFound(err) {
			return ErrAdminTokenMissing
		}
		if err != nil {
			return dbError("read administrator token for revocation", err)
		}
		account, err := tx.AdminAccount.Get(ctx, row.AccountID)
		if ent.IsNotFound(err) {
			return fmt.Errorf("%w: stored administrator token owner is missing", ErrUnverifiedDatabase)
		}
		if err != nil {
			return dbError("read administrator token owner", err)
		}
		if row.RevokedAt == nil {
			row, err = tx.AdminToken.UpdateOneID(id).SetRevokedAt(time.Now().UTC()).Save(ctx)
			if err != nil {
				return dbError("revoke administrator token", err)
			}
		}
		item, err = adminTokenSummary(row, account.Username)
		return err
	})
	return item, err
}

// DeleteAdminToken permanently removes the token record.
func (s *Store) DeleteAdminToken(ctx context.Context, id int64) error {
	if id <= 0 {
		return ErrAdminTokenMissing
	}
	return s.maintainConfig(ctx, "commit administrator token deletion", []string{admintoken.Table}, func(tx transaction) error {
		err := tx.AdminToken.DeleteOneID(id).Exec(ctx)
		if ent.IsNotFound(err) {
			return ErrAdminTokenMissing
		}
		if err != nil {
			return dbError("delete administrator token", err)
		}
		return nil
	})
}

// AuthenticateAdminToken validates rawToken by SHA-256 digest and verifies that
// the token is unrevoked, unexpired, and owned by an enabled admin account.
func (s *Store) AuthenticateAdminToken(ctx context.Context, rawToken string) (AdminAccount, AdminToken, AdminAuthorization, error) {
	if !strings.HasPrefix(rawToken, AdminTokenPrefix) || len(rawToken) != adminTokenRawLength {
		return AdminAccount{}, AdminToken{}, AdminAuthorization{}, ErrAdminAuthentication
	}
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(rawToken[len(AdminTokenPrefix):])
	if err != nil || len(decoded) != 32 {
		return AdminAccount{}, AdminToken{}, AdminAuthorization{}, ErrAdminAuthentication
	}
	digest := sha256.Sum256([]byte(rawToken))

	var (
		account AdminAccount
		token   AdminToken
		auth    AdminAuthorization
	)
	err = s.readConfig(ctx, func(tx transaction) error {
		row, err := tx.AdminToken.Query().Where(admintoken.TokenDigestEQ(digest[:])).Only(ctx)
		if ent.IsNotFound(err) {
			return ErrAdminAuthentication
		}
		if err != nil {
			return dbError("locate administrator token", err)
		}
		now := time.Now().UTC()
		if row.RevokedAt != nil || (row.ExpiresAt != nil && !now.Before(*row.ExpiresAt)) {
			return ErrAdminAuthentication
		}
		acctRow, err := tx.AdminAccount.Get(ctx, row.AccountID)
		if ent.IsNotFound(err) || (err == nil && !acctRow.Enabled) {
			return ErrAdminAuthentication
		}
		if err != nil {
			return dbError("locate administrator token owner", err)
		}
		summary, err := adminTokenSummary(row, acctRow.Username)
		if err != nil {
			return err
		}
		account = accountSummary(acctRow)
		token = summary
		auth = AdminAuthorization{
			AccountID: acctRow.ID,
			TokenID:   row.ID,
			Scopes:    summary.Scopes,
		}
		return nil
	})
	if err != nil {
		return AdminAccount{}, AdminToken{}, AdminAuthorization{}, err
	}
	return account, token, auth, nil
}

// TouchAdminTokenLastUsed updates last_used_at for an unrevoked token in a
// lightweight standalone transaction when the store is writable.
func (s *Store) TouchAdminTokenLastUsed(ctx context.Context, id int64, at time.Time) error {
	if s.readOnly || id <= 0 {
		return nil
	}
	ctx = WithoutAdminAuthorization(ctx)
	at = at.UTC()
	return s.transact(ctx, sql.TxOptions{}, "update administrator token last_used_at", func(tx transaction) error {
		if err := requireInitialized(ctx, tx); err != nil {
			return err
		}
		_, err := tx.AdminToken.Update().
			Where(admintoken.IDEQ(id), admintoken.RevokedAtIsNil()).
			SetLastUsedAt(at).
			Save(ctx)
		if err != nil {
			return dbError("update administrator token last_used_at", err)
		}
		return nil
	})
}

func revokeAccountAdminTokens(ctx context.Context, tx transaction, accountID string, at time.Time) error {
	_, err := tx.AdminToken.Update().
		Where(admintoken.AccountIDEQ(accountID), admintoken.RevokedAtIsNil()).
		SetRevokedAt(at.UTC()).
		Save(ctx)
	if err != nil {
		return dbError("revoke administrator tokens", err)
	}
	return nil
}
