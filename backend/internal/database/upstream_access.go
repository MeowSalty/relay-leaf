package database

import (
	"context"
	"database/sql"
	"errors"

	"relay-leaf/backend/internal/database/ent/requestprofile"
	"relay-leaf/backend/internal/database/ent/upstreamcredential"
)

type UpstreamAccessIDs struct {
	UpstreamID   int64 `json:"upstream_id,string"`
	CredentialID int64 `json:"credential_id,string"`
}

func (s *Store) CreateUpstreamAccess(ctx context.Context, upstream UpstreamConfig, credential NewUpstreamCredential) (UpstreamAccessIDs, error) {
	if err := validateUpstream(upstream); err != nil {
		return UpstreamAccessIDs{}, err
	}
	var ids UpstreamAccessIDs
	err := s.transact(ctx, sql.TxOptions{}, "commit upstream access creation", func(tx transaction) error {
		if err := requireInitialized(ctx, tx); err != nil {
			return err
		}
		var err error
		ids, err = createUpstreamAccess(ctx, tx, upstream, credential)
		return err
	})
	if err != nil {
		return UpstreamAccessIDs{}, err
	}
	return ids, nil
}

func createUpstreamAccess(ctx context.Context, tx transaction, upstream UpstreamConfig, credential NewUpstreamCredential) (UpstreamAccessIDs, error) {
	upstreamID, err := createUpstream(ctx, tx, upstream)
	if err != nil {
		return UpstreamAccessIDs{}, err
	}
	credential.UpstreamID = upstreamID
	credentialID, err := createUpstreamCredential(ctx, tx, credential)
	if err != nil {
		return UpstreamAccessIDs{}, err
	}
	return UpstreamAccessIDs{UpstreamID: upstreamID, CredentialID: credentialID}, nil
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

type RequestProfileReference struct {
	ID          int64   `json:"id,string"`
	DisplayName *string `json:"display_name"`
}

type UpstreamAccessGap struct {
	Native NativeInterface `json:"native_interface"`
	Kind   string          `json:"kind"`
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
		result.Gaps = accessGaps(upstream, credential.UpstreamCredential)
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

func accessGaps(upstream Upstream, credential UpstreamCredential) []UpstreamAccessGap {
	gaps := []UpstreamAccessGap{}
	empty := len(upstream.Connections) == 0 && len(credential.Authentication) == 0 && len(credential.ModelAccess) == 0
	for _, native := range nativeInterfaces {
		conn, connected := upstream.Connections[native]
		_, authenticated := credential.Authentication[native]
		access, hasAccess := credential.ModelAccess[native]
		if !empty && !connected && !authenticated && !hasAccess {
			continue
		}
		if len(conn.Endpoints) == 0 {
			gaps = append(gaps, UpstreamAccessGap{native, "endpoint"})
		}
		if !authenticated {
			gaps = append(gaps, UpstreamAccessGap{native, "authentication"})
		}
		if access.Mode != ModelAccessUnrestricted && len(access.Models) == 0 {
			gaps = append(gaps, UpstreamAccessGap{native, "model_range"})
		}
	}
	return gaps
}
