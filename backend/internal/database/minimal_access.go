package database

import (
	"context"
	"database/sql"
	"errors"
)

var ErrMinimalAccessMissingEndpoint = errors.New("minimal access requires an endpoint and credential authentication for the same native interface")

type NewMinimalAccess struct {
	Upstream                  UpstreamConfig
	Credential                NewMinimalAccessCredential
	RequestProfileDisplayName *string
	GatewayKeyDisplayName     *string
	NativePassthroughMode     NativePassthroughMode
}

type NewMinimalAccessCredential struct {
	CatalogPreviews  map[NativeInterface]string
	PolicyBindings   []PolicyBinding
	ConcurrencyLimit int
	Weight           int
	Priority         int
	DisplayName      *string
	Labels           []string
	Authentication   map[NativeInterface]UpstreamAuth
	ModelAccess      map[NativeInterface]ModelAccess
	Material         string `json:"-"`
}

type MinimalAccessIDs struct {
	UpstreamID           int64
	UpstreamCredentialID int64
	RequestProfileID     int64
	GatewayKeyID         int64
}

// CreateMinimalAccess saves the upstream, its credential, a request profile
// allowing exactly that pair, and a gateway key bound to the profile.
// The identifiers and generated key material are returned after commit.
func (s *Store) CreateMinimalAccess(ctx context.Context, input NewMinimalAccess) (MinimalAccessIDs, string, error) {
	if err := validateUpstream(input.Upstream); err != nil {
		return MinimalAccessIDs{}, "", prefixFieldError("upstream", err)
	}
	if !hasAuthenticatedEndpoint(input.Upstream, input.Credential) {
		return MinimalAccessIDs{}, "", ErrMinimalAccessMissingEndpoint
	}
	var ids MinimalAccessIDs
	var material string
	err := s.transact(ctx, sql.TxOptions{}, "commit minimal access creation", func(tx transaction) error {
		state, err := readInitializationState(ctx, tx)
		if err != nil {
			return err
		}
		if state == Uninitialized {
			return ErrDatabaseUninitialized
		}

		ids.UpstreamID, err = createUpstream(ctx, tx, input.Upstream)
		if err != nil {
			return prefixFieldError("upstream", err)
		}
		ids.UpstreamCredentialID, err = s.createUpstreamCredential(ctx, tx, NewUpstreamCredential{
			UpstreamID:       ids.UpstreamID,
			DisplayName:      input.Credential.DisplayName,
			Labels:           input.Credential.Labels,
			Authentication:   input.Credential.Authentication,
			ModelAccess:      input.Credential.ModelAccess,
			PolicyBindings:   input.Credential.PolicyBindings,
			ConcurrencyLimit: input.Credential.ConcurrencyLimit,
			Weight:           input.Credential.Weight,
			Priority:         input.Credential.Priority,
			Material:         input.Credential.Material,
			CatalogPreviews:  input.Credential.CatalogPreviews,
		})
		if err != nil {
			return prefixFieldError("credential", err)
		}
		ids.RequestProfileID, err = createRequestProfile(ctx, tx, NewRequestProfile{
			DisplayName:           input.RequestProfileDisplayName,
			NativePassthroughMode: input.NativePassthroughMode,
			TargetSelection: &NewTargetSelection{
				Upstream:   allowOnlyTarget(ids.UpstreamID),
				Credential: allowOnlyTarget(ids.UpstreamCredentialID),
			},
		})
		if err != nil {
			return err
		}
		ids.GatewayKeyID, material, err = createGatewayKey(ctx, tx, NewGatewayKey{
			RequestProfileID: ids.RequestProfileID,
			DisplayName:      input.GatewayKeyDisplayName,
		})
		return err
	})
	if err != nil {
		return MinimalAccessIDs{}, "", err
	}
	return ids, material, nil
}

func hasAuthenticatedEndpoint(upstream UpstreamConfig, credential NewMinimalAccessCredential) bool {
	effective := ResolveCredentialAuthentication(upstream, credential.Material, credential.Authentication)
	for native, connection := range upstream.Connections {
		if !effective[native].Resolved {
			continue
		}
		for _, path := range connection.Endpoints {
			if path != "" {
				return true
			}
		}
	}
	return false
}

func allowOnlyTarget(id int64) NewTargetRange {
	return NewTargetRange{
		AllowMode: TargetAllowMatching,
		Allow:     []TargetConditionInput{{ObjectMode: TargetObjectIDs, ObjectIDs: []int64{id}}},
	}
}
