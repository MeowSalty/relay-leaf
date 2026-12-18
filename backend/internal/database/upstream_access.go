package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"relay-leaf/backend/internal/database/ent/requestprofile"
	"relay-leaf/backend/internal/database/ent/upstreamcredential"
)

type UpstreamAccessIDs struct {
	UpstreamID   int64 `json:"upstream_id,string"`
	CredentialID int64 `json:"credential_id,string"`
}

type UpstreamAccessGroup struct {
	UpstreamID    int64
	CredentialIDs []int64
}

type UpstreamAccessInputError struct {
	Field string
	Err   error
}

func (err *UpstreamAccessInputError) Error() string { return err.Err.Error() }
func (err *UpstreamAccessInputError) Unwrap() error { return err.Err }

func (s *Store) CreateUpstreamAccess(ctx context.Context, upstream UpstreamConfig, credential NewUpstreamCredential) (UpstreamAccessIDs, error) {
	group, err := s.CreateUpstreamAccessGroup(ctx, upstream, []NewUpstreamCredential{credential})
	if err != nil {
		return UpstreamAccessIDs{}, err
	}
	return UpstreamAccessIDs{group.UpstreamID, group.CredentialIDs[0]}, nil
}

func (s *Store) CreateUpstreamAccessGroup(ctx context.Context, upstream UpstreamConfig, credentials []NewUpstreamCredential) (UpstreamAccessGroup, error) {
	if err := validateUpstream(upstream); err != nil {
		return UpstreamAccessGroup{}, wrapUpstreamAccessError("upstream", err)
	}
	var group UpstreamAccessGroup
	err := s.transact(ctx, sql.TxOptions{}, "commit upstream access creation", func(tx transaction) error {
		if err := requireInitialized(ctx, tx); err != nil {
			return err
		}
		var err error
		group, err = createUpstreamAccessGroup(ctx, tx, upstream, credentials)
		return err
	})
	if err != nil {
		return UpstreamAccessGroup{}, err
	}
	return group, nil
}

func createUpstreamAccess(ctx context.Context, tx transaction, upstream UpstreamConfig, credential NewUpstreamCredential) (UpstreamAccessIDs, error) {
	group, err := createUpstreamAccessGroup(ctx, tx, upstream, []NewUpstreamCredential{credential})
	if err != nil {
		return UpstreamAccessIDs{}, err
	}
	return UpstreamAccessIDs{group.UpstreamID, group.CredentialIDs[0]}, nil
}

func wrapUpstreamAccessError(prefix string, err error) error {
	var fieldErr *FieldInputError
	if errors.As(err, &fieldErr) {
		return &UpstreamAccessInputError{Field: prefix + "." + fieldErr.Field, Err: fieldErr.Err}
	}
	return &UpstreamAccessInputError{Field: prefix, Err: err}
}

func createUpstreamAccessGroup(ctx context.Context, tx transaction, upstream UpstreamConfig, credentials []NewUpstreamCredential) (UpstreamAccessGroup, error) {
	upstreamID, err := createUpstream(ctx, tx, upstream)
	if err != nil {
		return UpstreamAccessGroup{}, wrapUpstreamAccessError("upstream", err)
	}
	ids := make([]int64, 0, len(credentials))
	for index, credential := range credentials {
		if credential.UpstreamID != 0 {
			err := fmt.Errorf("%w: credential owner is assigned by the combined operation", ErrInvalidUpstreamCredential)
			return UpstreamAccessGroup{}, &UpstreamAccessInputError{Field: fmt.Sprintf("credentials.%d", index), Err: err}
		}
		credential.UpstreamID = upstreamID
		credentialID, err := createUpstreamCredential(ctx, tx, credential)
		if err != nil {
			return UpstreamAccessGroup{}, wrapUpstreamAccessError(fmt.Sprintf("credentials.%d", index), err)
		}
		ids = append(ids, credentialID)
	}
	return UpstreamAccessGroup{upstreamID, ids}, nil
}

func (s *Store) UpstreamCredentials(ctx context.Context, upstreamID int64) ([]UpstreamCredential, error) {
	items := []UpstreamCredential{}
	err := s.transact(ctx, sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead}, "", func(tx transaction) error {
		if err := requireInitialized(ctx, tx); err != nil {
			return err
		}
		if _, err := readUpstream(ctx, tx, upstreamID); err != nil {
			return err
		}
		ids, err := tx.UpstreamCredential.Query().Where(upstreamcredential.UpstreamIDEQ(upstreamID)).Order(upstreamcredential.ByID()).IDs(ctx)
		if err != nil {
			return dbError("list upstream credentials", err)
		}
		for _, id := range ids {
			item, err := readUpstreamCredential(ctx, tx, id, nil)
			if err != nil {
				return err
			}
			items = append(items, item)
		}
		return nil
	})
	return items, err
}

// UpstreamCredentialViews lists all credentials belonging to upstreamID along
// with their read-only effective authentication resolved against the same
// repeatable-read snapshot of the owning upstream.
func (s *Store) UpstreamCredentialViews(ctx context.Context, upstreamID int64) ([]UpstreamCredentialView, error) {
	items := []UpstreamCredentialView{}
	err := s.transact(ctx, sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead}, "", func(tx transaction) error {
		if err := requireInitialized(ctx, tx); err != nil {
			return err
		}
		owner, err := readUpstream(ctx, tx, upstreamID)
		if err != nil {
			return err
		}
		ids, err := tx.UpstreamCredential.Query().Where(upstreamcredential.UpstreamIDEQ(upstreamID)).Order(upstreamcredential.ByID()).IDs(ctx)
		if err != nil {
			return dbError("list upstream credentials", err)
		}
		for _, id := range ids {
			var material string
			item, err := readUpstreamCredential(ctx, tx, id, &material)
			if err != nil {
				return err
			}
			items = append(items, UpstreamCredentialView{
				UpstreamCredential:      item,
				EffectiveAuthentication: ResolveCredentialAuthentication(owner.UpstreamConfig, material, item.Authentication),
				MaterialHint:            SecretHint(material),
				MaterialFingerprint:     SecretFingerprint(material),
			})
		}
		return nil
	})
	return items, err
}

type RequestProfileReference struct {
	ID          int64   `json:"id,string"`
	DisplayName *string `json:"display_name"`
}

type UpstreamAccessGap struct {
	Native NativeInterface `json:"native_interface"`
	Kind   string          `json:"kind"`
	Reason string          `json:"reason,omitempty"`
}

type UpstreamAccessQualification struct {
	State           string                    `json:"state"`
	RequestProfiles []RequestProfileReference `json:"request_profiles"`
	Gaps            []UpstreamAccessGap       `json:"gaps"`
}

func (s *Store) UpstreamAccessQualification(ctx context.Context, credentialID int64) (UpstreamAccessQualification, error) {
	result := UpstreamAccessQualification{State: "known", RequestProfiles: []RequestProfileReference{}, Gaps: []UpstreamAccessGap{}}
	err := s.transact(ctx, sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead}, "", func(tx transaction) error {
		if err := requireInitialized(ctx, tx); err != nil {
			return err
		}
		credential, err := readExecutionCredential(ctx, tx, credentialID)
		if err != nil {
			return err
		}
		upstream, err := readUpstream(ctx, tx, credential.UpstreamID)
		if err != nil {
			return err
		}
		result.Gaps = accessGaps(upstream, credential.Material, credential.UpstreamCredential)
		ids, err := tx.RequestProfile.Query().Order(requestprofile.ByID()).IDs(ctx)
		if err != nil {
			return dbError("list request profile qualification", err)
		}
		for _, id := range ids {
			profile, err := readRequestProfile(ctx, tx, id)
			if errors.Is(err, ErrUnverifiedDatabase) {
				result.State = "unknown"
				continue
			}
			if err != nil {
				return err
			}
			matcher, err := profile.TargetSelection.Matcher()
			if err != nil {
				result.State = "unknown"
				continue
			}
			if matcher.Matches(upstream, credential.UpstreamCredential) {
				result.RequestProfiles = append(result.RequestProfiles, RequestProfileReference{id, profile.DisplayName})
			}
		}
		return nil
	})
	return result, err
}

func accessGaps(upstream Upstream, material string, credential UpstreamCredential) []UpstreamAccessGap {
	gaps := []UpstreamAccessGap{}
	empty := len(upstream.Connections) == 0 && len(credential.Authentication) == 0 && len(credential.ModelAccess) == 0
	effective := ResolveCredentialAuthentication(upstream.UpstreamConfig, material, credential.Authentication)
	for _, native := range nativeInterfaces {
		conn, connected := upstream.Connections[native]
		_, bound := credential.Authentication[native]
		_, hasAccess := credential.ModelAccess[native]
		if !empty && !connected && !bound && !hasAccess {
			continue
		}
		if len(conn.Endpoints) == 0 {
			gaps = append(gaps, UpstreamAccessGap{Native: native, Kind: "endpoint"})
		}
		if !bound {
			gaps = append(gaps, UpstreamAccessGap{Native: native, Kind: "authentication", Reason: "unbound"})
		} else if eff := effective[native]; !eff.Resolved {
			reason := eff.Issue
			if reason == "missing_upstream_connection" {
				reason = "missing_upstream_default"
			}
			gaps = append(gaps, UpstreamAccessGap{Native: native, Kind: "authentication", Reason: reason})
		}
	}
	return gaps
}
