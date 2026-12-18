package database

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestAdminTokensLifecycleAndInvalidation(t *testing.T) {
	testMaintenanceDatabases(t, func(t *testing.T, config Config) {
		ctx := t.Context()
		store := openTestStore(t, ctx, config, ReadWriteCreate)
		if err := store.Initialize(ctx, "root", []byte("root-secret-pass")); err != nil {
			t.Fatal(err)
		}
		rootAcct, rootSessionAuth, err := store.AuthenticateAdmin(ctx, "root", []byte("root-secret-pass"), time.Now().Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		secondID, err := store.CreateAdmin(ctx, "operator", []byte("operator-secret-pass"))
		if err != nil {
			t.Fatal(err)
		}
		_, opSessionAuth, err := store.AuthenticateAdmin(ctx, "operator", []byte("operator-secret-pass"), time.Now().Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}

		// Input validation checks.
		past := time.Now().Add(-time.Minute)
		for _, tc := range []struct {
			name      string
			disp      string
			scopes    []string
			expiresAt *time.Time
			wantField string
		}{
			{"empty display_name", "   ", []string{AdminTokenScopeRead}, nil, "display_name"},
			{"too long display_name", strings.Repeat("a", 129), []string{AdminTokenScopeRead}, nil, "display_name"},
			{"control char display_name", "ci\nbot", []string{AdminTokenScopeRead}, nil, "display_name"},
			{"empty scopes", "ci", nil, nil, "scopes"},
			{"duplicate scope", "ci", []string{AdminTokenScopeRead, AdminTokenScopeRead}, nil, "scopes"},
			{"unknown scope", "ci", []string{"admin:all"}, nil, "scopes"},
			{"past expiry", "ci", []string{AdminTokenScopeRead}, &past, "expires_at"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, _, err := store.CreateAdminToken(ctx, rootAcct.ID, tc.disp, tc.scopes, tc.expiresAt)
				var fieldErr *FieldInputError
				if !errors.Is(err, ErrAdminInvalidInput) || !errors.As(err, &fieldErr) || fieldErr.Field != tc.wantField {
					t.Fatalf("CreateAdminToken(%s) = %v, want FieldInputError(%q, ErrAdminInvalidInput)", tc.name, err, tc.wantField)
				}
			})
		}

		// Create tokens with scope normalization and optional expiry.
		future := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
		tok1, raw1, err := store.CreateAdminToken(ctx, rootAcct.ID, "  CI Bot  ", []string{AdminTokenScopeConfigWrite, AdminTokenScopeRead}, &future)
		if err != nil {
			t.Fatal(err)
		}
		if tok1.ID <= 0 || tok1.AccountID != rootAcct.ID || tok1.AccountUsername != "root" ||
			tok1.DisplayName != "CI Bot" || tok1.TokenPrefix != raw1[:12] ||
			len(tok1.Scopes) != 2 || tok1.Scopes[0] != AdminTokenScopeRead || tok1.Scopes[1] != AdminTokenScopeConfigWrite ||
			tok1.ExpiresAt == nil || !tok1.ExpiresAt.Equal(future) || tok1.RevokedAt != nil || tok1.LastUsedAt != nil {
			t.Fatalf("unexpected created token: %+v", tok1)
		}
		if !strings.HasPrefix(raw1, AdminTokenPrefix) || len(raw1) != 47 {
			t.Fatalf("raw token format invalid: len=%d prefix=%q", len(raw1), raw1[:4])
		}
		decoded, err := base64.RawURLEncoding.Strict().DecodeString(strings.TrimPrefix(raw1, AdminTokenPrefix))
		if err != nil || len(decoded) != 32 {
			t.Fatalf("raw token random part invalid: len=%d err=%v", len(decoded), err)
		}
		// Ensure JSON serialization never contains raw token and DB only stores SHA-256 digest.
		encoded, err := json.Marshal(tok1)
		if err != nil || strings.Contains(string(encoded), raw1) {
			t.Fatalf("token JSON leaked raw token: %s, %v", encoded, err)
		}
		var storedDigest []byte
		prefix := schemaPrefix(store.driver.Dialect())
		if err := store.driver.DB().QueryRowContext(ctx, "SELECT token_digest FROM "+prefix+"relay_admin_tokens WHERE id = $1", tok1.ID).Scan(&storedDigest); err != nil {
			// SQLite accepts $1 too, verify digest matches sha256(raw1).
			t.Fatal(err)
		}
		wantDigest := sha256.Sum256([]byte(raw1))
		if !bytes.Equal(storedDigest, wantDigest[:]) {
			t.Fatal("stored token_digest does not match SHA-256 of raw token")
		}

		// Create second token for root and third token for operator.
		tok2, raw2, err := store.CreateAdminToken(ctx, rootAcct.ID, "Reader", []string{AdminTokenScopeRead}, nil)
		if err != nil {
			t.Fatal(err)
		}
		opTok1, opRaw1, err := store.CreateAdminToken(ctx, secondID, "Operator Sync", []string{AdminTokenScopeConfigWrite}, nil)
		if err != nil {
			t.Fatal(err)
		}

		// List ordering: created_at DESC, id DESC.
		listed, err := store.AdminTokens(ctx)
		if err != nil || len(listed) != 3 {
			t.Fatalf("AdminTokens = %d, %v", len(listed), err)
		}
		if listed[0].ID != opTok1.ID || listed[0].AccountUsername != "operator" ||
			listed[1].ID != tok2.ID || listed[2].ID != tok1.ID {
			t.Fatalf("AdminTokens unexpected order: %+v", listed)
		}

		// Authenticate valid and invalid tokens.
		acct, meta, auth1, err := store.AuthenticateAdminToken(ctx, raw1)
		if err != nil || acct.ID != rootAcct.ID || meta.ID != tok1.ID ||
			!auth1.IsToken() || auth1.TokenID != tok1.ID || !auth1.HasScope(AdminTokenScopeRead) || !auth1.HasScope(AdminTokenScopeConfigWrite) {
			t.Fatalf("AuthenticateAdminToken valid = %+v %+v %+v %v", acct, meta, auth1, err)
		}
		for _, bad := range []string{
			"",
			"not_a_token",
			AdminTokenPrefix + "short",
			"xxx_" + strings.TrimPrefix(raw1, AdminTokenPrefix),
			AdminTokenPrefix + strings.Repeat("A", 43),
		} {
			if _, _, _, err := store.AuthenticateAdminToken(ctx, bad); !errors.Is(err, ErrAdminAuthentication) {
				t.Fatalf("AuthenticateAdminToken(%q) = %v, want ErrAdminAuthentication", bad, err)
			}
		}

		// Touch last_used_at.
		usedAt := time.Now().UTC().Truncate(time.Second)
		if err := store.TouchAdminTokenLastUsed(ctx, tok1.ID, usedAt); err != nil {
			t.Fatal(err)
		}
		got1, err := store.GetAdminToken(ctx, tok1.ID)
		if err != nil || got1.LastUsedAt == nil || !got1.LastUsedAt.Equal(usedAt) {
			t.Fatalf("GetAdminToken after touch = %+v, %v", got1, err)
		}

		// Revoke token: idempotent and immediately invalidates AuthenticateAdminToken & DeliverAdmin.
		revoked1, err := store.RevokeAdminToken(ctx, tok1.ID)
		if err != nil || revoked1.RevokedAt == nil {
			t.Fatalf("RevokeAdminToken = %+v, %v", revoked1, err)
		}
		revokedAgain, err := store.RevokeAdminToken(ctx, tok1.ID)
		if err != nil || revokedAgain.RevokedAt == nil || !revokedAgain.RevokedAt.Equal(*revoked1.RevokedAt) {
			t.Fatalf("idempotent RevokeAdminToken = %+v, %v", revokedAgain, err)
		}
		if _, _, _, err := store.AuthenticateAdminToken(ctx, raw1); !errors.Is(err, ErrAdminAuthentication) {
			t.Fatalf("revoked token AuthenticateAdminToken = %v", err)
		}
		if err := store.DeliverAdmin(ctx, auth1, func(AdminAccount) error { return nil }); !errors.Is(err, ErrAdminAuthentication) {
			t.Fatalf("revoked token DeliverAdmin = %v", err)
		}
		// Touch on revoked token must not overwrite or fail.
		if err := store.TouchAdminTokenLastUsed(ctx, tok1.ID, usedAt.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}

		// Missing token operations return ErrAdminTokenMissing.
		if _, err := store.GetAdminToken(ctx, 999999); !errors.Is(err, ErrAdminTokenMissing) {
			t.Fatalf("GetAdminToken(missing) = %v", err)
		}
		if _, err := store.RevokeAdminToken(ctx, 999999); !errors.Is(err, ErrAdminTokenMissing) {
			t.Fatalf("RevokeAdminToken(missing) = %v", err)
		}
		if err := store.DeleteAdminToken(ctx, 999999); !errors.Is(err, ErrAdminTokenMissing) {
			t.Fatalf("DeleteAdminToken(missing) = %v", err)
		}

		// Delete token immediately invalidates auth.
		_, _, auth2, err := store.AuthenticateAdminToken(ctx, raw2)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.DeleteAdminToken(ctx, tok2.ID); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := store.AuthenticateAdminToken(ctx, raw2); !errors.Is(err, ErrAdminAuthentication) {
			t.Fatalf("deleted token AuthenticateAdminToken = %v", err)
		}
		if err := store.DeliverAdmin(ctx, auth2, func(AdminAccount) error { return nil }); !errors.Is(err, ErrAdminAuthentication) {
			t.Fatalf("deleted token DeliverAdmin = %v", err)
		}

		// Expired token immediately fails authentication and DeliverAdmin.
		expTok, expRaw, err := store.CreateAdminToken(ctx, rootAcct.ID, "Expiring", []string{AdminTokenScopeRead}, &future)
		if err != nil {
			t.Fatal(err)
		}
		_, _, expAuth, err := store.AuthenticateAdminToken(ctx, expRaw)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.driver.DB().ExecContext(ctx, "UPDATE "+prefix+"relay_admin_tokens SET expires_at = $1 WHERE id = $2", time.Now().UTC().Add(-time.Second), expTok.ID); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := store.AuthenticateAdminToken(ctx, expRaw); !errors.Is(err, ErrAdminAuthentication) {
			t.Fatalf("expired token AuthenticateAdminToken = %v", err)
		}
		if err := store.DeliverAdmin(ctx, expAuth, func(AdminAccount) error { return nil }); !errors.Is(err, ErrAdminAuthentication) {
			t.Fatalf("expired token DeliverAdmin = %v", err)
		}

		// Password change: default preserves tokens; revokeTokens=true revokes only that account's tokens.
		rootActive, rootActiveRaw, err := store.CreateAdminToken(ctx, rootAcct.ID, "Root Keep", []string{AdminTokenScopeRead}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.ChangeAdminPasswordWithOptions(ctx, rootSessionAuth, []byte("root-secret-pass"), []byte("root-secret-pass-2"), false); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := store.AuthenticateAdminToken(ctx, rootActiveRaw); err != nil {
			t.Fatalf("password change without revoke_tokens unexpectedly invalidated token: %v", err)
		}
		_, rootSessionAuth2, err := store.AuthenticateAdmin(ctx, "root", []byte("root-secret-pass-2"), time.Now().Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if err := store.ChangeAdminPasswordWithOptions(ctx, rootSessionAuth2, []byte("root-secret-pass-2"), []byte("root-secret-pass-3"), true); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := store.AuthenticateAdminToken(ctx, rootActiveRaw); !errors.Is(err, ErrAdminAuthentication) {
			t.Fatalf("password change with revoke_tokens=true did not revoke token: %v", err)
		}
		gotRootActive, err := store.GetAdminToken(ctx, rootActive.ID)
		if err != nil || gotRootActive.RevokedAt == nil {
			t.Fatalf("expected revoked_at on root token after revoke_tokens=true: %+v, %v", gotRootActive, err)
		}
		// Operator's token must still be valid!
		_, _, opAuth1, err := store.AuthenticateAdminToken(ctx, opRaw1)
		if err != nil {
			t.Fatalf("other account token should remain valid: %v", err)
		}

		// Disabling operator account revokes its tokens and re-enabling MUST NOT resurrect them.
		_ = opSessionAuth
		if err := store.SetAdminEnabled(ctx, secondID, false); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := store.AuthenticateAdminToken(ctx, opRaw1); !errors.Is(err, ErrAdminAuthentication) {
			t.Fatalf("disabled account token AuthenticateAdminToken = %v", err)
		}
		if err := store.DeliverAdmin(ctx, opAuth1, func(AdminAccount) error { return nil }); !errors.Is(err, ErrAdminAuthentication) {
			t.Fatalf("disabled account token DeliverAdmin = %v", err)
		}
		gotOpTok, err := store.GetAdminToken(ctx, opTok1.ID)
		if err != nil || gotOpTok.RevokedAt == nil {
			t.Fatalf("expected revoked_at set on disabled account token: %+v, %v", gotOpTok, err)
		}
		if err := store.SetAdminEnabled(ctx, secondID, true); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := store.AuthenticateAdminToken(ctx, opRaw1); !errors.Is(err, ErrAdminAuthentication) {
			t.Fatalf("re-enabled account resurrected old token: %v", err)
		}
		if err := store.DeliverAdmin(ctx, opAuth1, func(AdminAccount) error { return nil }); !errors.Is(err, ErrAdminAuthentication) {
			t.Fatalf("re-enabled account DeliverAdmin resurrected old token: %v", err)
		}
	})
}

func TestAdminTokenDeliverAdminOrdering(t *testing.T) {
	testMaintenanceDatabases(t, func(t *testing.T, config Config) {
		ctx := t.Context()
		primary := openTestStore(t, ctx, config, ReadWriteCreate)
		if err := primary.Initialize(ctx, "fixture", []byte("original fixture password")); err != nil {
			t.Fatal(err)
		}
		if primary.driver.Dialect() == "sqlite" {
			if _, err := primary.driver.DB().ExecContext(ctx, "PRAGMA journal_mode = WAL"); err != nil {
				t.Fatal(err)
			}
		}
		secondary := openTestStore(t, ctx, config, ReadWrite)
		acct, _, err := primary.AuthenticateAdmin(ctx, "fixture", []byte("original fixture password"), time.Now().Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		tok, raw, err := primary.CreateAdminToken(ctx, acct.ID, "Concurrent Reader", []string{AdminTokenScopeRead}, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, _, auth, err := primary.AuthenticateAdminToken(ctx, raw)
		if err != nil {
			t.Fatal(err)
		}

		entered := make(chan struct{})
		release := make(chan struct{})
		delivered := make(chan error, 1)
		go func() {
			delivered <- primary.DeliverAdmin(ctx, auth, func(AdminAccount) error {
				close(entered)
				<-release
				return nil
			})
		}()
		select {
		case <-entered:
		case err := <-delivered:
			t.Fatalf("delivery failed before boundary: %v", err)
		}
		probeErr := checkRecoveryBlocked(t, secondary)
		close(release)
		if err := <-delivered; err != nil {
			t.Fatal(err)
		}
		if probeErr != nil {
			t.Fatal(probeErr)
		}
		if _, err := secondary.RevokeAdminToken(ctx, tok.ID); err != nil {
			t.Fatal(err)
		}
		if err := primary.DeliverAdmin(ctx, auth, func(AdminAccount) error {
			t.Error("revoked admin token entered delivery")
			return nil
		}); !errors.Is(err, ErrAdminAuthentication) {
			t.Fatalf("revoked token DeliverAdmin = %v", err)
		}
	})
}
