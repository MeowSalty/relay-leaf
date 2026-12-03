package database

import (
	"context"
	"fmt"
	"maps"

	"relay-leaf/backend/internal/database/ent/upstream"
	"relay-leaf/backend/internal/database/ent/upstreamcredential"
	"relay-leaf/backend/internal/database/ent/upstreamcredentialauth"
)

type UpstreamCredentialEditMarks struct {
	DisplayName, Labels, Material EditMark
	Authentication                map[NativeInterface]EditMark
}

// A nil authentication Value removes the configuration for that interface.
type UpstreamCredentialEdit struct {
	DisplayName    *FieldEdit[*string]
	Labels         *FieldEdit[[]string]
	Material       *FieldEdit[string] `json:"-"`
	Authentication map[NativeInterface]FieldEdit[*UpstreamAuth]
}

func (s *Store) GetUpstreamCredentialForEdit(ctx context.Context, id int64) (UpstreamCredential, UpstreamCredentialEditMarks, error) {
	var current UpstreamCredential
	var material string
	err := s.readConfig(ctx, func(tx transaction) error {
		var err error
		current, err = readUpstreamCredential(ctx, tx, id, &material)
		return err
	})
	if err != nil {
		return UpstreamCredential{}, UpstreamCredentialEditMarks{}, err
	}
	marks := UpstreamCredentialEditMarks{
		DisplayName:    editSigningKey.mark("credential", id, "display_name", current.DisplayName),
		Labels:         editSigningKey.mark("credential", id, "labels", current.Labels),
		Material:       editSigningKey.mark("credential", id, "material", material),
		Authentication: make(map[NativeInterface]EditMark, len(nativeInterfaces)),
	}
	for _, native := range nativeInterfaces {
		auth, present := current.Authentication[native]
		marks.Authentication[native] = editSigningKey.mark("credential", id, "authentication/"+string(native), configuredValue(auth, present))
	}
	return current, marks, nil
}

func (s *Store) UpdateUpstreamCredential(ctx context.Context, id int64, edit UpstreamCredentialEdit) error {
	tables := []string{upstream.Table, upstreamcredential.Table, upstreamcredentialauth.Table}
	return s.maintainConfig(ctx, "commit upstream credential edit", tables, func(tx transaction) error {
		var material string
		current, err := readUpstreamCredential(ctx, tx, id, &material)
		if err != nil {
			return err
		}
		after, err := applyCredentialEdit(current, material, edit)
		if err != nil {
			return err
		}
		if edit.DisplayName != nil || edit.Labels != nil || edit.Material != nil {
			update := tx.UpstreamCredential.UpdateOneID(id)
			if edit.DisplayName != nil {
				if after.DisplayName == nil {
					update.ClearDisplayName()
				} else {
					update.SetDisplayName(*after.DisplayName)
				}
			}
			if edit.Labels != nil {
				update.SetLabels(after.Labels)
			}
			if edit.Material != nil {
				update.SetMaterial(after.Material)
			}
			if err := update.Exec(ctx); err != nil {
				return dbError("edit upstream credential fields", err)
			}
		}
		for native, field := range edit.Authentication {
			if err := writeCredentialAuthEdit(ctx, tx, id, native, field.Value); err != nil {
				return err
			}
		}
		return nil
	})
}

func applyCredentialEdit(current UpstreamCredential, material string, edit UpstreamCredentialEdit) (NewUpstreamCredential, error) {
	id := current.ID
	if err := checkEdit(edit.DisplayName, "credential", id, "display_name", current.DisplayName); err != nil {
		return NewUpstreamCredential{}, err
	}
	if err := checkEdit(edit.Labels, "credential", id, "labels", current.Labels); err != nil {
		return NewUpstreamCredential{}, err
	}
	if err := checkEdit(edit.Material, "credential", id, "material", material); err != nil {
		return NewUpstreamCredential{}, err
	}
	after := NewUpstreamCredential{
		UpstreamID: current.UpstreamID, DisplayName: current.DisplayName, Labels: current.Labels, Material: material,
		Authentication: make(map[NativeInterface]UpstreamAuth, len(current.Authentication)),
	}
	maps.Copy(after.Authentication, current.Authentication)
	if edit.DisplayName != nil {
		after.DisplayName = edit.DisplayName.Value
	}
	if edit.Labels != nil {
		labels, err := normalizeEditedLabels(edit.Labels.Value, ErrInvalidUpstreamCredential)
		if err != nil {
			return NewUpstreamCredential{}, err
		}
		after.Labels = labels
	}
	if edit.Material != nil {
		after.Material = edit.Material.Value
	}
	for native, field := range edit.Authentication {
		if !supportsNativeInterface(native) {
			return NewUpstreamCredential{}, fmt.Errorf("%w: unsupported native interface", ErrInvalidUpstreamCredential)
		}
		old, present := current.Authentication[native]
		if err := checkEdit(&field, "credential", id, "authentication/"+string(native), configuredValue(old, present)); err != nil {
			return NewUpstreamCredential{}, err
		}
		if field.Value == nil {
			delete(after.Authentication, native)
		} else {
			after.Authentication[native] = *field.Value
		}
	}
	return after, validateUpstreamCredential(after)
}

func writeCredentialAuthEdit(ctx context.Context, tx transaction, id int64, native NativeInterface, auth *UpstreamAuth) error {
	byCredential := upstreamcredentialauth.CredentialIDEQ(id)
	byInterface := upstreamcredentialauth.NativeInterfaceEQ(string(native))
	if auth == nil {
		_, err := tx.UpstreamCredentialAuth.Delete().Where(byCredential, byInterface).Exec(ctx)
		if err != nil {
			return dbError("clear upstream credential authentication", err)
		}
		return nil
	}
	mode := upstreamcredentialauth.Mode(auth.Mode)
	n, err := tx.UpstreamCredentialAuth.Update().Where(byCredential, byInterface).
		SetMode(mode).SetHeaderName(auth.HeaderName).SetPrefix(auth.Prefix).Save(ctx)
	if err == nil && n == 0 {
		err = tx.UpstreamCredentialAuth.Create().SetCredentialID(id).SetNativeInterface(string(native)).
			SetMode(mode).SetHeaderName(auth.HeaderName).SetPrefix(auth.Prefix).Exec(ctx)
	}
	if err != nil {
		return dbError("edit upstream credential authentication", err)
	}
	return nil
}
