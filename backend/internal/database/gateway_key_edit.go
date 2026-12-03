package database

import (
	"context"
	"fmt"

	"relay-leaf/backend/internal/database/ent"
	"relay-leaf/backend/internal/database/ent/gatewaykey"
	"relay-leaf/backend/internal/database/ent/requestprofile"
	"relay-leaf/backend/internal/database/ent/requestprofilecondition"
	"relay-leaf/backend/internal/database/ent/requestprofileconditionobject"
	"relay-leaf/backend/internal/database/ent/upstream"
	"relay-leaf/backend/internal/database/ent/upstreamcredential"
)

type GatewayKeyEditMarks struct {
	Enabled          EditMark `json:"enabled"`
	DisplayName      EditMark `json:"display_name"`
	RequestProfileID EditMark `json:"request_profile_id"`
}

type GatewayKeyEdit struct {
	DisplayName      *FieldEdit[*string]
	RequestProfileID *FieldEdit[int64]
}

func (s *Store) GetGatewayKeyForEdit(ctx context.Context, id int64) (GatewayKey, GatewayKeyEditMarks, error) {
	current, err := s.GetGatewayKey(ctx, id)
	if err != nil {
		return GatewayKey{}, GatewayKeyEditMarks{}, err
	}
	return current, GatewayKeyEditMarks{
		Enabled:          editSigningKey.mark("gateway_key", id, "enabled", current.Enabled),
		DisplayName:      editSigningKey.mark("gateway_key", id, "display_name", current.DisplayName),
		RequestProfileID: editSigningKey.mark("gateway_key", id, "request_profile_id", current.RequestProfileID),
	}, nil
}

func (s *Store) UpdateGatewayKey(ctx context.Context, id int64, edit GatewayKeyEdit) error {
	tables := []string{gatewaykey.Table, requestprofile.Table}
	if edit.RequestProfileID != nil {
		tables = append(tables, requestprofilecondition.Table, requestprofileconditionobject.Table, upstream.Table, upstreamcredential.Table)
	}
	return s.maintainConfig(ctx, "commit gateway key edit", tables, func(tx transaction) error {
		current, err := readGatewayKey(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := checkEdit(edit.DisplayName, "gateway_key", id, "display_name", current.DisplayName); err != nil {
			return err
		}
		if err := checkEdit(edit.RequestProfileID, "gateway_key", id, "request_profile_id", current.RequestProfileID); err != nil {
			return err
		}
		if edit.DisplayName == nil && edit.RequestProfileID == nil {
			return nil
		}
		update := tx.GatewayKey.UpdateOneID(id)
		if edit.DisplayName != nil {
			if !validDisplayName(edit.DisplayName.Value) {
				return fmt.Errorf("%w: invalid display name", ErrInvalidGatewayKey)
			}
			if edit.DisplayName.Value == nil {
				update.ClearDisplayName()
			} else {
				update.SetDisplayName(*edit.DisplayName.Value)
			}
		}
		if edit.RequestProfileID != nil {
			if edit.RequestProfileID.Value <= 0 {
				return fmt.Errorf("%w: request profile ID must be positive", ErrInvalidGatewayKey)
			}
			if _, err := readRequestProfile(ctx, tx, edit.RequestProfileID.Value); err != nil {
				return err
			}
			update.SetRequestProfileID(edit.RequestProfileID.Value)
		}
		if err := update.Exec(ctx); err != nil {
			return dbError("edit gateway key fields", err)
		}
		return nil
	})
}

// DeleteGatewayKey removes the persisted binding and key by their stable ID.
func (s *Store) DeleteGatewayKey(ctx context.Context, id int64) error {
	return s.DeleteKeyRestricted(ctx, id, nil)
}

func (s *Store) DeleteKeyRestricted(ctx context.Context, id int64, guard func()) error {
	return s.maintainConfig(ctx, "commit gateway key deletion", []string{gatewaykey.Table}, func(tx transaction) error {
		if guard != nil {
			exists, err := tx.GatewayKey.Query().Where(gatewaykey.IDEQ(id)).Exist(ctx)
			if err != nil {
				return dbError("check key identity", err)
			}
			if !exists {
				return ErrGatewayKeyNotFound
			}
			guard()
		}
		err := tx.GatewayKey.DeleteOneID(id).Exec(ctx)
		if ent.IsNotFound(err) {
			return ErrGatewayKeyNotFound
		}
		if err != nil {
			return dbError("delete gateway key", err)
		}
		return nil
	})
}
