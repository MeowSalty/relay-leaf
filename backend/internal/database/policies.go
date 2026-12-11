package database

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"relay-leaf/backend/internal/database/ent"
	"relay-leaf/backend/internal/database/ent/policysource"
	"relay-leaf/backend/internal/database/ent/requestprofile"
	"relay-leaf/backend/internal/database/ent/upstream"
	"relay-leaf/backend/internal/database/ent/upstreamcredential"
	"relay-leaf/backend/internal/policy"
)

var (
	ErrPolicyNotFound = errors.New("policy does not exist")
	ErrInvalidPolicy  = errors.New("invalid policy configuration")
)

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
	tables := []string{policysource.Table, upstream.Table, upstreamcredential.Table, requestprofile.Table}
	return s.maintainConfig(ctx, "commit policy deletion", tables, func(tx transaction) error {
		used := &PolicyInUse{}
		var err error
		used.Upstreams, err = tx.Upstream.Query().Where(upstream.PolicyIDEQ(id)).IDs(ctx)
		if err != nil {
			return dbError("check upstream policy references", err)
		}
		used.Credentials, err = tx.UpstreamCredential.Query().Where(upstreamcredential.PolicyIDEQ(id)).IDs(ctx)
		if err != nil {
			return dbError("check credential policy references", err)
		}
		used.RequestProfiles, err = tx.RequestProfile.Query().Where(requestprofile.PolicyIDEQ(id)).IDs(ctx)
		if err != nil {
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
		if err := tx.Upstream.Query().Where(upstream.PolicyIDNotNil()).Select(upstream.FieldPolicyID).Scan(ctx, &upstreamRefs); err != nil {
			return dbError("count upstream policy references", err)
		}
		if err := tx.UpstreamCredential.Query().Where(upstreamcredential.PolicyIDNotNil()).Select(upstreamcredential.FieldPolicyID).Scan(ctx, &credentialRefs); err != nil {
			return dbError("count credential policy references", err)
		}
		if err := tx.RequestProfile.Query().Where(requestprofile.PolicyIDNotNil()).Select(requestprofile.FieldPolicyID).Scan(ctx, &profileRefs); err != nil {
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

func (s *Store) GetPolicy(ctx context.Context, id int64) (PolicySource, map[string]EditMark, error) {
	var value PolicySource
	err := s.readConfig(ctx, func(tx transaction) error {
		row, err := tx.PolicySource.Get(ctx, id)
		if ent.IsNotFound(err) {
			return ErrPolicyNotFound
		}
		if err != nil {
			return dbError("read policy", err)
		}
		value = policyView(row)
		return nil
	})
	if err != nil {
		return PolicySource{}, nil, err
	}
	return value, map[string]EditMark{
		"display_name": editSigningKey.mark("policy", id, "display_name", value.DisplayName),
		"source":       editSigningKey.mark("policy", id, "source", value.Source),
	}, nil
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

func validatePolicyReference(ctx context.Context, tx transaction, id *int64) error {
	if id == nil {
		return nil
	}
	if *id <= 0 {
		return ErrInvalidPolicy
	}
	row, err := tx.PolicySource.Get(ctx, *id)
	if ent.IsNotFound(err) {
		return ErrPolicyNotFound
	}
	if err != nil {
		return dbError("read attached policy source", err)
	}
	_, err = policy.Compile(fmt.Sprintf("policy-%d.star", *id), row.Source)
	return err
}

func checkedPolicyID(ctx context.Context, tx transaction, text *string) (*int64, error) {
	if text == nil {
		return nil, nil
	}
	id, err := strconv.ParseInt(*text, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != *text {
		return nil, ErrInvalidPolicy
	}
	if err := validatePolicyReference(ctx, tx, &id); err != nil {
		return nil, err
	}
	return &id, nil
}

func stringID(id *int64) *string {
	if id == nil {
		return nil
	}
	text := strconv.FormatInt(*id, 10)
	return &text
}
