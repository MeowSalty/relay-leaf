package database

import (
	"context"
	"database/sql"
	"errors"

	"relay-leaf/backend/internal/database/ent"
	"relay-leaf/backend/internal/database/ent/gatewaykey"
	"relay-leaf/backend/internal/database/ent/upstream"
	"relay-leaf/backend/internal/database/ent/upstreamcredential"
)

type RestrictionKind string

const (
	RestrictKey        RestrictionKind = "key"
	RestrictUpstream   RestrictionKind = "upstream"
	RestrictCredential RestrictionKind = "credential"
)

type Restriction struct {
	Kind     RestrictionKind
	ID       int64
	Baseline EditMark
}

var ErrInvalidRestriction = errors.New("invalid security restriction")

// SetRestriction calls beforeCommit only after the target and effect have been
// checked in the enclosing transaction. Callers install a local guard there.
func (s *Store) SetRestriction(ctx context.Context, target Restriction, enabled bool, beforeCommit func()) error {
	var table string
	switch target.Kind {
	case RestrictKey:
		table = gatewaykey.Table
	case RestrictUpstream:
		table = upstream.Table
	case RestrictCredential:
		table = upstreamcredential.Table
	default:
		return ErrInvalidRestriction
	}
	if target.ID <= 0 {
		return ErrInvalidRestriction
	}
	return s.maintainConfig(ctx, "commit security restriction", []string{table}, func(tx transaction) error {
		err := setRestriction(ctx, tx, target, enabled)
		if err == nil && beforeCommit != nil {
			beforeCommit()
		}
		return err
	})
}

func setRestriction(ctx context.Context, tx transaction, target Restriction, enabled bool) error {
	var err error
	switch target.Kind {
	case RestrictKey:
		current, readErr := tx.GatewayKey.Get(ctx, target.ID)
		if ent.IsNotFound(readErr) {
			return ErrGatewayKeyNotFound
		}
		if readErr != nil {
			return dbError("check key restriction", readErr)
		}
		if target.Baseline != "" {
			if err := checkEdit(&FieldEdit[bool]{Baseline: target.Baseline, Value: enabled}, "gateway_key", target.ID, "enabled", current.Enabled); err != nil {
				return err
			}
		}
		if current.Enabled != enabled {
			update := tx.GatewayKey.UpdateOneID(target.ID).SetEnabled(enabled)
			if !enabled {
				update.AddRestrictionGeneration(1)
			}
			err = update.Exec(ctx)
		}
	case RestrictUpstream:
		current, readErr := tx.Upstream.Get(ctx, target.ID)
		if ent.IsNotFound(readErr) {
			return ErrUpstreamNotFound
		}
		if readErr != nil {
			return dbError("check upstream restriction", readErr)
		}
		if target.Baseline != "" {
			if err := checkEdit(&FieldEdit[bool]{Baseline: target.Baseline, Value: enabled}, "upstream", target.ID, "enabled", current.Enabled); err != nil {
				return err
			}
		}
		if current.Enabled != enabled {
			update := tx.Upstream.UpdateOneID(target.ID).SetEnabled(enabled)
			if !enabled {
				update.AddRestrictionGeneration(1)
			}
			err = update.Exec(ctx)
		}
	case RestrictCredential:
		current, readErr := tx.UpstreamCredential.Get(ctx, target.ID)
		if ent.IsNotFound(readErr) {
			return ErrUpstreamCredentialNotFound
		}
		if readErr != nil {
			return dbError("check credential restriction", readErr)
		}
		if target.Baseline != "" {
			if err := checkEdit(&FieldEdit[bool]{Baseline: target.Baseline, Value: enabled}, "credential", target.ID, "enabled", current.Enabled); err != nil {
				return err
			}
		}
		if current.Enabled != enabled {
			update := tx.UpstreamCredential.UpdateOneID(target.ID).SetEnabled(enabled)
			if !enabled {
				update.AddRestrictionGeneration(1)
			}
			err = update.Exec(ctx)
		}
	}
	if err != nil {
		return dbError("save security restriction", err)
	}
	return nil
}

func (s *Store) GatewayKeyMaterial(ctx context.Context, id int64) (string, error) {
	var material string
	err := s.readConfig(ctx, func(tx transaction) error {
		value, err := tx.GatewayKey.Query().Where(gatewaykey.IDEQ(id)).Select(gatewaykey.FieldMaterial).String(ctx)
		if ent.IsNotFound(err) {
			return ErrGatewayKeyNotFound
		}
		if err != nil {
			return dbError("read key material", err)
		}
		material = value
		return nil
	})
	return material, err
}

func (s *Store) UpstreamCredentialMaterial(ctx context.Context, id int64) (string, error) {
	var material string
	err := s.readConfig(ctx, func(tx transaction) error {
		_, err := readUpstreamCredential(ctx, tx, id, &material)
		return err
	})
	return material, err
}

func (s *Store) InitializedResourceIDs(ctx context.Context, kind string) ([]int64, error) {
	var ids []int64
	err := s.transact(ctx, sql.TxOptions{ReadOnly: true}, "", func(tx transaction) error {
		if err := requireInitialized(ctx, tx); err != nil {
			return err
		}
		var err error
		switch kind {
		case "upstreams":
			ids, err = tx.Upstream.Query().Order(upstream.ByID()).IDs(ctx)
		case "credentials":
			ids, err = tx.UpstreamCredential.Query().Order(upstreamcredential.ByID()).IDs(ctx)
		case "request-profiles":
			ids, err = tx.RequestProfile.Query().IDs(ctx)
		case "gateway-keys":
			ids, err = tx.GatewayKey.Query().Order(gatewaykey.ByID()).IDs(ctx)
		default:
			return errors.New("unknown configuration resource")
		}
		if err != nil {
			return dbError("list configuration resource", err)
		}
		return nil
	})
	return ids, err
}
