package database

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"relay-leaf/backend/internal/database/ent/gatewaykey"
	"relay-leaf/backend/internal/database/ent/outboundproxy"
	"relay-leaf/backend/internal/database/ent/upstream"
	"relay-leaf/backend/internal/database/ent/upstreamcredential"
)

type ExecutionConfig struct {
	Proxies        []ExecutionOutboundProxy
	Upstreams      []Upstream
	Credentials    []ExecutionCredential
	Profiles       []RequestProfile
	ProfileErrors  map[int64]error
	ProfileTargets map[int64][]Restriction
	TargetErrors   map[Restriction]error
	Restrictions   map[Restriction]ExecutionRestriction
	Keys           []ExecutionKey
	Models         []PublicModel
	Policies       []PolicySource
}

type ExecutionRestriction struct {
	Enabled    bool
	Generation int64
}

type executionTargetRoot struct {
	ID         int64  `sql:"id"`
	UpstreamID int64  `sql:"upstream_id"`
	Labels     []byte `sql:"labels"`
	Enabled    bool   `sql:"enabled"`
	Generation int64  `sql:"restriction_generation"`
}

type ExecutionCredential struct {
	UpstreamCredential
	Material string `json:"-"`
}

type ExecutionKey struct {
	GatewayKey
	Digest [sha256.Size]byte `json:"-"`
}

// ReadExecutionConfig uses a single database view even when direct SQL clients
// do not cooperate with the application's write lock.
func (s *Store) ReadExecutionConfig(ctx context.Context) (ExecutionConfig, error) {
	var result ExecutionConfig
	result.ProfileErrors = make(map[int64]error)
	result.ProfileTargets = make(map[int64][]Restriction)
	result.TargetErrors = make(map[Restriction]error)
	result.Restrictions = make(map[Restriction]ExecutionRestriction)
	err := s.transact(ctx, sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead}, "", func(tx transaction) error {
		state, err := readInitializationState(ctx, tx)
		if err != nil || state == Uninitialized {
			return err
		}
		result.Models, err = readPublicModels(ctx, tx)
		if err != nil {
			return err
		}
		policies, err := tx.PolicySource.Query().All(ctx)
		if err != nil {
			return dbError("read execution policies", err)
		}
		for _, row := range policies {
			result.Policies = append(result.Policies, policyView(row))
		}
		proxyRows, err := tx.OutboundProxy.Query().Order(outboundproxy.ByID()).All(ctx)
		if err != nil {
			return dbError("read execution outbound proxies", err)
		}
		validProxies := make(map[int64]struct{}, len(proxyRows))
		for _, row := range proxyRows {
			proxy, err := executionOutboundProxyFromRow(row)
			if errors.Is(err, ErrUnverifiedDatabase) {
				continue
			}
			if err != nil {
				return err
			}
			validProxies[proxy.ID] = struct{}{}
			result.Proxies = append(result.Proxies, proxy)
		}
		var upstreamRoots []executionTargetRoot
		err = tx.Upstream.Query().Order(upstream.ByID()).Select(upstream.FieldID, upstream.FieldLabels, upstream.FieldEnabled,
			upstream.FieldRestrictionGeneration).Scan(ctx, &upstreamRoots)
		if err != nil {
			return dbError("read execution upstreams", err)
		}
		for _, root := range upstreamRoots {
			id := Restriction{Kind: RestrictUpstream, ID: root.ID}
			result.Restrictions[id] = ExecutionRestriction{root.Enabled && root.Generation >= 0, root.Generation}
			upstream, err := readUpstream(ctx, tx, root.ID)
			if errors.Is(err, ErrUnverifiedDatabase) || root.ID <= 0 || root.Generation < 0 {
				result.TargetErrors[id] = ErrUnverifiedDatabase
				continue
			}
			if err != nil {
				return err
			}
			if proxyID, ok, err := upstream.OutboundProxyID(); err != nil {
				result.TargetErrors[id] = ErrUnverifiedDatabase
				continue
			} else if ok {
				if _, exists := validProxies[proxyID]; !exists {
					result.TargetErrors[id] = ErrUnverifiedDatabase
					continue
				}
			}
			result.Upstreams = append(result.Upstreams, upstream)
		}
		var credentialRoots []executionTargetRoot
		err = tx.UpstreamCredential.Query().Order(upstreamcredential.ByID()).Select(upstreamcredential.FieldID,
			upstreamcredential.FieldUpstreamID, upstreamcredential.FieldLabels, upstreamcredential.FieldEnabled,
			upstreamcredential.FieldRestrictionGeneration).Scan(ctx, &credentialRoots)
		if err != nil {
			return dbError("read execution credentials", err)
		}
		for _, root := range credentialRoots {
			id := Restriction{Kind: RestrictCredential, ID: root.ID}
			result.Restrictions[id] = ExecutionRestriction{root.Enabled && root.Generation >= 0, root.Generation}
			credential, err := readExecutionCredential(ctx, tx, root.ID)
			if errors.Is(err, ErrUnverifiedDatabase) || root.ID <= 0 || root.Generation < 0 {
				result.TargetErrors[id] = ErrUnverifiedDatabase
				continue
			}
			if err != nil {
				return err
			}
			result.Credentials = append(result.Credentials, credential)
		}
		broken := brokenExecutionTargets(upstreamRoots, credentialRoots, result.TargetErrors)
		profileIDs, err := tx.RequestProfile.Query().IDs(ctx)
		if err != nil {
			return dbError("read execution profiles", err)
		}
		for _, id := range profileIDs {
			profile, err := readRequestProfile(ctx, tx, id)
			if errors.Is(err, ErrUnverifiedDatabase) {
				result.ProfileErrors[id] = err
				continue
			}
			if err != nil {
				return err
			}
			matcher, err := profile.TargetSelection.Matcher()
			if err != nil {
				result.ProfileErrors[id] = err
				continue
			}
			for _, target := range broken {
				if matcher.mayUseBrokenTarget(target) {
					result.ProfileErrors[id] = fmt.Errorf("%w: profile selects an invalid execution target", ErrUnverifiedDatabase)
					result.ProfileTargets[id] = append(result.ProfileTargets[id], Restriction{Kind: RestrictUpstream, ID: target.upstream.ID},
						Restriction{Kind: RestrictCredential, ID: target.credential.ID})
				}
			}
			result.Profiles = append(result.Profiles, profile)
		}
		keys, err := tx.GatewayKey.Query().Order(gatewaykey.ByID()).Select(gatewaykey.FieldRequestProfileID, gatewaykey.FieldDisplayName,
			gatewaykey.FieldMaterialDigest, gatewaykey.FieldEnabled, gatewaykey.FieldRestrictionGeneration).All(ctx)
		if err != nil {
			return dbError("read execution keys", err)
		}
		for _, row := range keys {
			if row.ID <= 0 || row.RequestProfileID <= 0 || len(row.MaterialDigest) != sha256.Size || row.RestrictionGeneration < 0 {
				continue
			}
			key := GatewayKey{ID: row.ID, RequestProfileID: row.RequestProfileID, DisplayName: row.DisplayName,
				Enabled: row.Enabled, Generation: row.RestrictionGeneration}
			result.Keys = append(result.Keys, ExecutionKey{key, [sha256.Size]byte(row.MaterialDigest)})
		}
		return nil
	})
	return result, err
}

func readExecutionCredential(ctx context.Context, tx transaction, id int64) (ExecutionCredential, error) {
	var material string
	credential, err := readUpstreamCredential(ctx, tx, id, &material)
	if err != nil {
		return ExecutionCredential{}, err
	}
	if err := validateUpstreamCredential(NewUpstreamCredential{UpstreamID: credential.UpstreamID, DisplayName: credential.DisplayName,
		Authentication: credential.Authentication, Material: material, ConcurrencyLimit: credential.ConcurrencyLimit,
		Weight: credential.Weight, Priority: credential.Priority}); err != nil {
		return ExecutionCredential{}, fmt.Errorf("%w: invalid execution credential", ErrUnverifiedDatabase)
	}
	var rows []struct {
		Snapshot []byte `sql:"model_snapshot"`
	}
	if err := tx.UpstreamCredential.Query().Where(upstreamcredential.IDEQ(id)).Select(upstreamcredential.FieldModelSnapshot).Scan(ctx, &rows); err != nil {
		return ExecutionCredential{}, dbError("read execution model snapshot", err)
	}
	var snapshot map[NativeInterface][]string
	if len(rows) != 1 || (rows[0].Snapshot != nil && json.Unmarshal(rows[0].Snapshot, &snapshot) != nil) {
		return ExecutionCredential{}, fmt.Errorf("%w: invalid execution model snapshot", ErrUnverifiedDatabase)
	}
	for native, access := range credential.ModelAccess {
		models, err := normalizeModels(snapshot[native])
		if err != nil {
			return ExecutionCredential{}, fmt.Errorf("%w: invalid snapshot model", ErrUnverifiedDatabase)
		}
		effective, err := access.Effective(models)
		if err != nil {
			return ExecutionCredential{}, fmt.Errorf("%w: invalid snapshot filter", ErrUnverifiedDatabase)
		}
		credential.ModelAccess[native] = effective
	}
	return ExecutionCredential{credential, material}, nil
}

type brokenExecutionTarget struct{ upstream, credential executionTargetRoot }

func brokenExecutionTargets(upstreams, credentials []executionTargetRoot, invalid map[Restriction]error) []brokenExecutionTarget {
	if len(invalid) == 0 {
		return nil
	}
	byID := make(map[int64]executionTargetRoot, len(upstreams))
	for _, upstream := range upstreams {
		byID[upstream.ID] = upstream
	}
	var broken []brokenExecutionTarget
	for _, credential := range credentials {
		upstream, exists := byID[credential.UpstreamID]
		if !exists {
			upstream.ID = credential.UpstreamID
		}
		if invalid[Restriction{Kind: RestrictUpstream, ID: upstream.ID}] != nil || invalid[Restriction{Kind: RestrictCredential, ID: credential.ID}] != nil {
			broken = append(broken, brokenExecutionTarget{upstream, credential})
		}
	}
	return broken
}

func (matcher TargetMatcher) mayUseBrokenTarget(target brokenExecutionTarget) bool {
	return matcher.upstream.mayMatchBroken(target.upstream) && matcher.credential.mayMatchBroken(target.credential)
}

func (r TargetRange) mayMatchBroken(target executionTargetRoot) bool {
	labels, err := decodeTargetLabels(target.Labels)
	if err == nil {
		return r.matches(target.ID, target.UpstreamID, labels)
	}
	// Unknown labels cannot prove an exclusion. Stable IDs and owner references
	// still exclude profiles whose selection is demonstrably disjoint.
	for _, condition := range r.Exclude {
		if condition.Labels == nil && condition.matches(target.ID, target.UpstreamID, nil) {
			return false
		}
	}
	if r.AllowMode == TargetAllowAll {
		return true
	}
	for _, condition := range r.Allow {
		if condition.Labels == nil {
			if condition.matches(target.ID, target.UpstreamID, nil) {
				return true
			}
			continue
		}
		if len(condition.Labels.Values) != 0 && condition.matches(target.ID, target.UpstreamID, condition.Labels.Values) {
			return true
		}
	}
	return false
}
