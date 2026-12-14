package database

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"relay-leaf/backend/internal/database/ent"
	"relay-leaf/backend/internal/database/ent/policysource"
	"relay-leaf/backend/internal/database/ent/requestprofilepolicybinding"
	"relay-leaf/backend/internal/database/ent/upstreamcredentialpolicybinding"
	"relay-leaf/backend/internal/database/ent/upstreampolicybinding"
	"relay-leaf/backend/internal/policy"
)

const MaxPolicyBindings = 8

var (
	ErrPolicyNotFound = errors.New("policy does not exist")
	ErrInvalidPolicy  = errors.New("invalid policy configuration")
)

type FieldInputError struct {
	Field string
	Err   error
}

func (e *FieldInputError) Error() string { return e.Err.Error() }
func (e *FieldInputError) Unwrap() error { return e.Err }

func prefixFieldError(prefix string, err error) error {
	if err == nil || prefix == "" {
		return err
	}
	var fieldErr *FieldInputError
	if errors.As(err, &fieldErr) {
		return &FieldInputError{Field: prefix + "." + fieldErr.Field, Err: fieldErr.Err}
	}
	return err
}

type PolicyBinding struct {
	PolicyID       string `json:"policy_id"`
	Enabled        bool   `json:"enabled"`
	RecoveryMemory bool   `json:"recovery_memory"`
}

type PolicyReference struct {
	OwnerKind      string `json:"owner_kind"`
	OwnerID        string `json:"owner_id"`
	DisplayName    string `json:"display_name,omitempty"`
	Position       int    `json:"position"`
	Enabled        bool   `json:"enabled"`
	RecoveryMemory bool   `json:"recovery_memory"`
}

type validatedPolicyBinding struct {
	policyID       int64
	enabled        bool
	recoveryMemory bool
}

type PolicySource struct {
	ID          int64   `json:"id,string"`
	DisplayName *string `json:"display_name"`
	Source      string  `json:"source,omitempty"`
}

type PolicySummary struct {
	ID                  int64   `json:"id,string"`
	DisplayName         *string `json:"display_name"`
	LineCount           int     `json:"line_count"`
	UpstreamCount       int     `json:"upstream_count"`
	CredentialCount     int     `json:"credential_count"`
	RequestProfileCount int     `json:"request_profile_count"`
}

type PolicyInput struct {
	DisplayName *string `json:"display_name"`
	Source      string  `json:"source"`
}

type PolicyEdit struct {
	DisplayName *FieldEdit[*string] `json:"display_name"`
	Source      *FieldEdit[string]  `json:"source"`
}

type PolicyInUse struct {
	Upstreams, Credentials, RequestProfiles []int64
}

func (e *PolicyInUse) Error() string { return "policy is still referenced" }

func (s *Store) DeletePolicy(ctx context.Context, id int64) error {
	tables := []string{
		policysource.Table,
		upstreampolicybinding.Table,
		upstreamcredentialpolicybinding.Table,
		requestprofilepolicybinding.Table,
	}
	return s.maintainConfig(ctx, "commit policy deletion", tables, func(tx transaction) error {
		used := &PolicyInUse{}
		if err := tx.UpstreamPolicyBinding.Query().
			Where(upstreampolicybinding.PolicyIDEQ(id)).
			Order(upstreampolicybinding.ByUpstreamID()).
			Select(upstreampolicybinding.FieldUpstreamID).
			Scan(ctx, &used.Upstreams); err != nil {
			return dbError("check upstream policy references", err)
		}
		if err := tx.UpstreamCredentialPolicyBinding.Query().
			Where(upstreamcredentialpolicybinding.PolicyIDEQ(id)).
			Order(upstreamcredentialpolicybinding.ByUpstreamCredentialID()).
			Select(upstreamcredentialpolicybinding.FieldUpstreamCredentialID).
			Scan(ctx, &used.Credentials); err != nil {
			return dbError("check credential policy references", err)
		}
		if err := tx.RequestProfilePolicyBinding.Query().
			Where(requestprofilepolicybinding.PolicyIDEQ(id)).
			Order(requestprofilepolicybinding.ByRequestProfileID()).
			Select(requestprofilepolicybinding.FieldRequestProfileID).
			Scan(ctx, &used.RequestProfiles); err != nil {
			return dbError("check request profile policy references", err)
		}
		if len(used.Upstreams)+len(used.Credentials)+len(used.RequestProfiles) > 0 {
			return used
		}
		if err := tx.PolicySource.DeleteOneID(id).Exec(ctx); ent.IsNotFound(err) {
			return ErrPolicyNotFound
		} else if err != nil {
			return dbError("delete policy", err)
		}
		return nil
	})
}

func policyView(row *ent.PolicySource) PolicySource {
	return PolicySource{ID: row.ID, DisplayName: row.DisplayName, Source: row.Source}
}

func policyLineCount(source string) int {
	if source == "" {
		return 0
	}
	return strings.Count(strings.TrimSuffix(strings.ReplaceAll(source, "\r\n", "\n"), "\n"), "\n") + 1
}

func (s *Store) ListPolicies(ctx context.Context) ([]PolicySummary, error) {
	policies := []PolicySummary{}
	err := s.readConfig(ctx, func(tx transaction) error {
		rows, err := tx.PolicySource.Query().Order(policysource.ByID()).All(ctx)
		if err != nil {
			return dbError("list policies", err)
		}
		var upstreamRefs, credentialRefs, profileRefs []int64
		if err := tx.UpstreamPolicyBinding.Query().Select(upstreampolicybinding.FieldPolicyID).Scan(ctx, &upstreamRefs); err != nil {
			return dbError("count upstream policy references", err)
		}
		if err := tx.UpstreamCredentialPolicyBinding.Query().Select(upstreamcredentialpolicybinding.FieldPolicyID).Scan(ctx, &credentialRefs); err != nil {
			return dbError("count credential policy references", err)
		}
		if err := tx.RequestProfilePolicyBinding.Query().Select(requestprofilepolicybinding.FieldPolicyID).Scan(ctx, &profileRefs); err != nil {
			return dbError("count request profile policy references", err)
		}
		upstreamCounts := make(map[int64]int, len(rows))
		for _, id := range upstreamRefs {
			upstreamCounts[id]++
		}
		credentialCounts := make(map[int64]int, len(rows))
		for _, id := range credentialRefs {
			credentialCounts[id]++
		}
		profileCounts := make(map[int64]int, len(rows))
		for _, id := range profileRefs {
			profileCounts[id]++
		}
		policies = make([]PolicySummary, 0, len(rows))
		for _, row := range rows {
			policies = append(policies, PolicySummary{
				ID:                  row.ID,
				DisplayName:         row.DisplayName,
				LineCount:           policyLineCount(row.Source),
				UpstreamCount:       upstreamCounts[row.ID],
				CredentialCount:     credentialCounts[row.ID],
				RequestProfileCount: profileCounts[row.ID],
			})
		}
		return nil
	})
	return policies, err
}

func (s *Store) GetPolicy(ctx context.Context, id int64) (PolicySource, map[string]EditMark, []PolicyReference, error) {
	var value PolicySource
	refs := []PolicyReference{}
	err := s.readConfig(ctx, func(tx transaction) error {
		row, err := tx.PolicySource.Get(ctx, id)
		if ent.IsNotFound(err) {
			return ErrPolicyNotFound
		}
		if err != nil {
			return dbError("read policy", err)
		}
		value = policyView(row)
		refs, err = readPolicyReferences(ctx, tx, id)
		return err
	})
	if err != nil {
		return PolicySource{}, nil, nil, err
	}
	return value, map[string]EditMark{
		"display_name": editSigningKey.mark("policy", id, "display_name", value.DisplayName),
		"source":       editSigningKey.mark("policy", id, "source", value.Source),
	}, refs, nil
}

func readPolicyReferences(ctx context.Context, tx transaction, policyID int64) ([]PolicyReference, error) {
	type sortableRef struct {
		ownerID int64
		ref     PolicyReference
	}
	var collected []sortableRef

	profileBindings, err := tx.RequestProfilePolicyBinding.Query().
		Where(requestprofilepolicybinding.PolicyIDEQ(policyID)).
		WithRequestProfile().
		All(ctx)
	if err != nil {
		return nil, dbError("read request profile policy references", err)
	}
	for _, b := range profileBindings {
		name := ""
		if b.Edges.RequestProfile != nil && b.Edges.RequestProfile.DisplayName != nil {
			name = *b.Edges.RequestProfile.DisplayName
		}
		collected = append(collected, sortableRef{
			ownerID: b.RequestProfileID,
			ref: PolicyReference{
				OwnerKind:      "request_profile",
				OwnerID:        strconv.FormatInt(b.RequestProfileID, 10),
				DisplayName:    name,
				Position:       b.Ordinal + 1,
				Enabled:        b.Enabled,
				RecoveryMemory: b.RecoveryMemory,
			},
		})
	}

	upstreamBindings, err := tx.UpstreamPolicyBinding.Query().
		Where(upstreampolicybinding.PolicyIDEQ(policyID)).
		WithUpstream().
		All(ctx)
	if err != nil {
		return nil, dbError("read upstream policy references", err)
	}
	for _, b := range upstreamBindings {
		name := ""
		if b.Edges.Upstream != nil && b.Edges.Upstream.DisplayName != nil {
			name = *b.Edges.Upstream.DisplayName
		}
		collected = append(collected, sortableRef{
			ownerID: b.UpstreamID,
			ref: PolicyReference{
				OwnerKind:      "upstream",
				OwnerID:        strconv.FormatInt(b.UpstreamID, 10),
				DisplayName:    name,
				Position:       b.Ordinal + 1,
				Enabled:        b.Enabled,
				RecoveryMemory: b.RecoveryMemory,
			},
		})
	}

	credentialBindings, err := tx.UpstreamCredentialPolicyBinding.Query().
		Where(upstreamcredentialpolicybinding.PolicyIDEQ(policyID)).
		WithUpstreamCredential().
		All(ctx)
	if err != nil {
		return nil, dbError("read credential policy references", err)
	}
	for _, b := range credentialBindings {
		name := ""
		if b.Edges.UpstreamCredential != nil && b.Edges.UpstreamCredential.DisplayName != nil {
			name = *b.Edges.UpstreamCredential.DisplayName
		}
		collected = append(collected, sortableRef{
			ownerID: b.UpstreamCredentialID,
			ref: PolicyReference{
				OwnerKind:      "credential",
				OwnerID:        strconv.FormatInt(b.UpstreamCredentialID, 10),
				DisplayName:    name,
				Position:       b.Ordinal + 1,
				Enabled:        b.Enabled,
				RecoveryMemory: b.RecoveryMemory,
			},
		})
	}

	slices.SortFunc(collected, func(a, b sortableRef) int {
		if c := cmp.Compare(a.ref.OwnerKind, b.ref.OwnerKind); c != 0 {
			return c
		}
		if c := cmp.Compare(a.ownerID, b.ownerID); c != 0 {
			return c
		}
		return cmp.Compare(a.ref.Position, b.ref.Position)
	})

	refs := make([]PolicyReference, len(collected))
	for i, item := range collected {
		refs[i] = item.ref
	}
	return refs, nil
}

func (s *Store) CreatePolicy(ctx context.Context, input PolicyInput) (int64, error) {
	if !validDisplayName(input.DisplayName) {
		return 0, ErrInvalidPolicy
	}
	if _, err := policy.Compile("policy.star", input.Source); err != nil {
		return 0, err
	}
	var id int64
	err := s.maintainConfig(ctx, "commit policy creation", []string{policysource.Table}, func(tx transaction) error {
		row, err := tx.PolicySource.Create().SetNillableDisplayName(input.DisplayName).SetSource(input.Source).Save(ctx)
		if err != nil {
			return dbError("save policy", err)
		}
		id = row.ID
		return nil
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

func (s *Store) UpdatePolicy(ctx context.Context, id int64, edit PolicyEdit) error {
	return s.maintainConfig(ctx, "commit policy edit", []string{policysource.Table}, func(tx transaction) error {
		row, err := tx.PolicySource.Get(ctx, id)
		if ent.IsNotFound(err) {
			return ErrPolicyNotFound
		}
		if err != nil {
			return dbError("read policy", err)
		}
		if err := checkEdit(edit.DisplayName, "policy", id, "display_name", row.DisplayName); err != nil {
			return err
		}
		if err := checkEdit(edit.Source, "policy", id, "source", row.Source); err != nil {
			return err
		}
		update := tx.PolicySource.UpdateOneID(id)
		if edit.DisplayName != nil {
			name := edit.DisplayName.Value
			if !validDisplayName(name) {
				return ErrInvalidPolicy
			}
			if name == nil {
				update.ClearDisplayName()
			} else {
				update.SetDisplayName(*name)
			}
		}
		if edit.Source != nil {
			source := edit.Source.Value
			if _, err := policy.Compile(fmt.Sprintf("policy-%d.star", id), source); err != nil {
				return err
			}
			update.SetSource(source)
		}
		if err := update.Exec(ctx); err != nil {
			return dbError("save policy", err)
		}
		return nil
	})
}

func validatePolicyBindings(ctx context.Context, tx transaction, bindings []PolicyBinding) ([]validatedPolicyBinding, error) {
	if len(bindings) > MaxPolicyBindings {
		return nil, &FieldInputError{
			Field: "policy_bindings",
			Err:   fmt.Errorf("%w: at most %d policy bindings are allowed", ErrInvalidPolicy, MaxPolicyBindings),
		}
	}
	if len(bindings) == 0 {
		return nil, nil
	}
	validated := make([]validatedPolicyBinding, 0, len(bindings))
	seen := make(map[int64]struct{}, len(bindings))
	for i, item := range bindings {
		field := fmt.Sprintf("policy_bindings.%d.policy_id", i)
		id, err := strconv.ParseInt(item.PolicyID, 10, 64)
		if err != nil || id <= 0 || strconv.FormatInt(id, 10) != item.PolicyID {
			return nil, &FieldInputError{
				Field: field,
				Err:   fmt.Errorf("%w: invalid policy_id", ErrInvalidPolicy),
			}
		}
		if _, dup := seen[id]; dup {
			return nil, &FieldInputError{
				Field: field,
				Err:   fmt.Errorf("%w: duplicate policy_id", ErrInvalidPolicy),
			}
		}
		seen[id] = struct{}{}
		row, err := tx.PolicySource.Get(ctx, id)
		if ent.IsNotFound(err) {
			return nil, &FieldInputError{
				Field: field,
				Err:   fmt.Errorf("%w: referenced policy does not exist", ErrInvalidPolicy),
			}
		}
		if err != nil {
			return nil, dbError("read attached policy source", err)
		}
		if _, err := policy.Compile(fmt.Sprintf("policy-%d.star", id), row.Source); err != nil {
			return nil, &FieldInputError{
				Field: field,
				Err:   err,
			}
		}
		validated = append(validated, validatedPolicyBinding{
			policyID:       id,
			enabled:        item.Enabled,
			recoveryMemory: item.RecoveryMemory,
		})
	}
	return validated, nil
}

func replaceRequestProfilePolicyBindings(ctx context.Context, tx transaction, profileID int64, bindings []validatedPolicyBinding) error {
	if _, err := tx.RequestProfilePolicyBinding.Delete().
		Where(requestprofilepolicybinding.RequestProfileIDEQ(profileID)).
		Exec(ctx); err != nil {
		return dbError("clear request profile policy bindings", err)
	}
	for ordinal, b := range bindings {
		if err := tx.RequestProfilePolicyBinding.Create().
			SetRequestProfileID(profileID).
			SetOrdinal(ordinal).
			SetPolicyID(b.policyID).
			SetEnabled(b.enabled).
			SetRecoveryMemory(b.recoveryMemory).
			Exec(ctx); err != nil {
			return dbError("save request profile policy binding", err)
		}
	}
	return nil
}

func replaceUpstreamPolicyBindings(ctx context.Context, tx transaction, upstreamID int64, bindings []validatedPolicyBinding) error {
	if _, err := tx.UpstreamPolicyBinding.Delete().
		Where(upstreampolicybinding.UpstreamIDEQ(upstreamID)).
		Exec(ctx); err != nil {
		return dbError("clear upstream policy bindings", err)
	}
	for ordinal, b := range bindings {
		if err := tx.UpstreamPolicyBinding.Create().
			SetUpstreamID(upstreamID).
			SetOrdinal(ordinal).
			SetPolicyID(b.policyID).
			SetEnabled(b.enabled).
			SetRecoveryMemory(b.recoveryMemory).
			Exec(ctx); err != nil {
			return dbError("save upstream policy binding", err)
		}
	}
	return nil
}

func replaceCredentialPolicyBindings(ctx context.Context, tx transaction, credentialID int64, bindings []validatedPolicyBinding) error {
	if _, err := tx.UpstreamCredentialPolicyBinding.Delete().
		Where(upstreamcredentialpolicybinding.UpstreamCredentialIDEQ(credentialID)).
		Exec(ctx); err != nil {
		return dbError("clear credential policy bindings", err)
	}
	for ordinal, b := range bindings {
		if err := tx.UpstreamCredentialPolicyBinding.Create().
			SetUpstreamCredentialID(credentialID).
			SetOrdinal(ordinal).
			SetPolicyID(b.policyID).
			SetEnabled(b.enabled).
			SetRecoveryMemory(b.recoveryMemory).
			Exec(ctx); err != nil {
			return dbError("save credential policy binding", err)
		}
	}
	return nil
}

func readRequestProfilePolicyBindings(ctx context.Context, tx transaction, profileID int64) ([]PolicyBinding, error) {
	rows, err := tx.RequestProfilePolicyBinding.Query().
		Where(requestprofilepolicybinding.RequestProfileIDEQ(profileID)).
		Order(requestprofilepolicybinding.ByOrdinal()).
		All(ctx)
	if err != nil {
		return nil, dbError("read request profile policy bindings", err)
	}
	bindings := make([]PolicyBinding, len(rows))
	for i, row := range rows {
		bindings[i] = PolicyBinding{
			PolicyID:       strconv.FormatInt(row.PolicyID, 10),
			Enabled:        row.Enabled,
			RecoveryMemory: row.RecoveryMemory,
		}
	}
	return bindings, nil
}

func readUpstreamPolicyBindings(ctx context.Context, tx transaction, upstreamID int64) ([]PolicyBinding, error) {
	rows, err := tx.UpstreamPolicyBinding.Query().
		Where(upstreampolicybinding.UpstreamIDEQ(upstreamID)).
		Order(upstreampolicybinding.ByOrdinal()).
		All(ctx)
	if err != nil {
		return nil, dbError("read upstream policy bindings", err)
	}
	bindings := make([]PolicyBinding, len(rows))
	for i, row := range rows {
		bindings[i] = PolicyBinding{
			PolicyID:       strconv.FormatInt(row.PolicyID, 10),
			Enabled:        row.Enabled,
			RecoveryMemory: row.RecoveryMemory,
		}
	}
	return bindings, nil
}

func readCredentialPolicyBindings(ctx context.Context, tx transaction, credentialID int64) ([]PolicyBinding, error) {
	rows, err := tx.UpstreamCredentialPolicyBinding.Query().
		Where(upstreamcredentialpolicybinding.UpstreamCredentialIDEQ(credentialID)).
		Order(upstreamcredentialpolicybinding.ByOrdinal()).
		All(ctx)
	if err != nil {
		return nil, dbError("read credential policy bindings", err)
	}
	bindings := make([]PolicyBinding, len(rows))
	for i, row := range rows {
		bindings[i] = PolicyBinding{
			PolicyID:       strconv.FormatInt(row.PolicyID, 10),
			Enabled:        row.Enabled,
			RecoveryMemory: row.RecoveryMemory,
		}
	}
	return bindings, nil
}
