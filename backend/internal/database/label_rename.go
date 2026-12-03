package database

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	entsql "entgo.io/ent/dialect/sql"
	"relay-leaf/backend/internal/database/ent/requestprofilecondition"
	"relay-leaf/backend/internal/database/ent/upstream"
	"relay-leaf/backend/internal/database/ent/upstreamcredential"
)

var (
	ErrInvalidLabelRename     = errors.New("invalid target label rename")
	ErrLabelRenameTargetInUse = errors.New("target label is already used in the selected dimensions")
)

type LabelRenameScope uint8

const (
	RenameUpstreamLabels LabelRenameScope = 1 << iota
	RenameCredentialLabels
)

type LabelRename struct {
	Scope          LabelRenameScope
	Source, Target string
}

type LabelRenamePreview struct {
	Baseline EditMark
	Uses     []LabelUse
}

// LabelUse identifies an object or a condition within the selected dimension.
type LabelUse struct {
	Dimension TargetDimension
	ID        int64
	ProfileID int64
	Condition bool
}

type labelSet struct {
	LabelUse
	Mode   TargetLabelMode
	Values []string
}

func normalizeLabelRename(rename LabelRename) (LabelRename, error) {
	if rename.Scope == 0 || rename.Scope & ^(RenameUpstreamLabels|RenameCredentialLabels) != 0 {
		return LabelRename{}, fmt.Errorf("%w: choose one or both label dimensions", ErrInvalidLabelRename)
	}
	source, err := normalizeTargetLabels([]string{rename.Source})
	if err != nil {
		return LabelRename{}, fmt.Errorf("%w: invalid source label", ErrInvalidLabelRename)
	}
	target, err := normalizeTargetLabels([]string{rename.Target})
	if err != nil {
		return LabelRename{}, fmt.Errorf("%w: invalid target label", ErrInvalidLabelRename)
	}
	rename.Source, rename.Target = source[0], target[0]
	return rename, nil
}

func (s *Store) PreviewLabelRename(ctx context.Context, rename LabelRename) (LabelRenamePreview, error) {
	rename, err := normalizeLabelRename(rename)
	if err != nil {
		return LabelRenamePreview{}, err
	}
	var preview LabelRenamePreview
	err = s.readConfig(ctx, func(tx transaction) error {
		sources, targetUsed, err := readLabelRenameScope(ctx, tx, rename)
		if err != nil {
			return err
		}
		if len(sources) != 0 && targetUsed {
			return ErrLabelRenameTargetInUse
		}
		preview.Baseline = labelRenameMark(rename, sources)
		for _, set := range sources {
			preview.Uses = append(preview.Uses, set.LabelUse)
		}
		return nil
	})
	return preview, err
}

func (s *Store) RenameTargetLabel(ctx context.Context, rename LabelRename, baseline EditMark) error {
	_, err := s.RenameTargetLabelWithUses(ctx, rename, baseline)
	return err
}

func (s *Store) RenameTargetLabelWithUses(ctx context.Context, rename LabelRename, baseline EditMark) ([]LabelUse, error) {
	rename, err := normalizeLabelRename(rename)
	if err != nil {
		return nil, err
	}
	tables := []string{requestprofilecondition.Table}
	if rename.Scope&RenameUpstreamLabels != 0 {
		tables = append(tables, upstream.Table)
	}
	if rename.Scope&RenameCredentialLabels != 0 {
		tables = append(tables, upstreamcredential.Table)
	}
	var uses []LabelUse
	err = s.maintainConfig(ctx, "commit target label rename", tables, func(tx transaction) error {
		sources, targetUsed, err := readLabelRenameScope(ctx, tx, rename)
		if err != nil {
			return err
		}
		if !sameEditMark(baseline, labelRenameMark(rename, sources)) {
			return ErrEditBaseline
		}
		if len(sources) == 0 {
			return nil
		}
		if targetUsed {
			return ErrLabelRenameTargetInUse
		}
		for _, set := range sources {
			if err := renameLabelInSet(ctx, tx, rename, set); err != nil {
				return err
			}
			uses = append(uses, set.LabelUse)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return uses, nil
}

func labelRenameMark(rename LabelRename, sources []labelSet) EditMark {
	return editSigningKey.mark("label_rename", 0, "scope", struct {
		Rename  LabelRename
		Sources []labelSet
	}{rename, sources})
}

func readLabelRenameScope(ctx context.Context, tx transaction, rename LabelRename) ([]labelSet, bool, error) {
	if rename.Source == rename.Target {
		return nil, false, nil
	}
	// One statement gives the preview a single snapshot even if direct SQL
	// changes the database while it is being read.
	prefix := schemaPrefix(tx.Dialect())
	var selects []string
	if rename.Scope&RenameUpstreamLabels != 0 {
		selects = append(selects,
			"SELECT id, 'upstream' AS dimension, '' AS label_mode, labels, FALSE AS is_condition, 0 AS profile_id FROM "+prefix+upstream.Table,
			"SELECT id, dimension, label_mode, labels, TRUE, request_profile_id FROM "+prefix+requestprofilecondition.Table+" WHERE dimension = 'upstream'")
	}
	if rename.Scope&RenameCredentialLabels != 0 {
		selects = append(selects,
			"SELECT id, 'credential' AS dimension, '' AS label_mode, labels, FALSE AS is_condition, 0 AS profile_id FROM "+prefix+upstreamcredential.Table,
			"SELECT id, dimension, label_mode, labels, TRUE, request_profile_id FROM "+prefix+requestprofilecondition.Table+" WHERE dimension = 'credential'")
	}
	var rows entsql.Rows
	query := strings.Join(selects, " UNION ALL ") + " ORDER BY is_condition, dimension, id"
	if err := tx.Query(ctx, query, []any{}, &rows); err != nil {
		return nil, false, dbError("read target label rename scope", err)
	}
	defer rows.Close()
	var sources []labelSet
	targetUsed := false
	for rows.Next() {
		var set labelSet
		var data []byte
		if err := rows.Scan(&set.ID, &set.Dimension, &set.Mode, &data, &set.Condition, &set.ProfileID); err != nil {
			return nil, false, dbError("read target label set", err)
		}
		labels, err := decodeTargetLabels(data)
		if err != nil {
			return nil, false, err
		}
		if set.Condition && (data == nil || set.Mode != TargetLabelAny && set.Mode != TargetLabelAll &&
			(set.Mode != TargetLabelMode(requestprofilecondition.LabelModeNone) || len(labels) != 0)) {
			return nil, false, fmt.Errorf("%w: stored target condition label input is invalid", ErrUnverifiedDatabase)
		}
		if slices.Contains(labels, rename.Source) {
			set.Values = labels
			sources = append(sources, set)
		}
		targetUsed = targetUsed || slices.Contains(labels, rename.Target)
	}
	if err := rows.Err(); err != nil {
		return nil, false, dbError("scan target label rename scope", err)
	}
	return sources, targetUsed, nil
}

func renameLabelInSet(ctx context.Context, tx transaction, rename LabelRename, set labelSet) error {
	set.Values[slices.Index(set.Values, rename.Source)] = rename.Target
	slices.Sort(set.Values)
	var err error
	switch {
	case set.Condition:
		err = tx.RequestProfileCondition.UpdateOneID(set.ID).SetLabels(set.Values).Exec(ctx)
	case set.Dimension == TargetUpstream:
		err = tx.Upstream.UpdateOneID(set.ID).SetLabels(set.Values).Exec(ctx)
	default:
		err = tx.UpstreamCredential.UpdateOneID(set.ID).SetLabels(set.Values).Exec(ctx)
	}
	if err != nil {
		return dbError("rename target label set", err)
	}
	return nil
}
