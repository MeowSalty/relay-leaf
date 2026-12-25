package database

import (
	"context"
	"crypto/rand"
	"database/sql"
	"fmt"
	"maps"
	"reflect"

	"relay-leaf/backend/internal/database/ent/policysource"
	"relay-leaf/backend/internal/database/ent/upstream"
	"relay-leaf/backend/internal/database/ent/upstreamcredential"
	"relay-leaf/backend/internal/database/ent/upstreamcredentialauth"
	"relay-leaf/backend/internal/database/ent/upstreamcredentialpolicybinding"
)

type UpstreamCredentialEditMarks struct {
	Enabled          EditMark                     `json:"enabled"`
	ConcurrencyLimit EditMark                     `json:"concurrency_limit"`
	Weight           EditMark                     `json:"weight"`
	Priority         EditMark                     `json:"priority"`
	PolicyBindings   EditMark                     `json:"policy_bindings"`
	DisplayName      EditMark                     `json:"display_name"`
	Labels           EditMark                     `json:"labels"`
	Material         EditMark                     `json:"material"`
	ModelAccess      EditMark                     `json:"model_access"`
	Authentication   map[NativeInterface]EditMark `json:"authentication"`
}

// A nil authentication Value removes the configuration for that interface.
type UpstreamCredentialEdit struct {
	CatalogPreviews  map[NativeInterface]string                   `json:"catalog_previews,omitempty"`
	ConcurrencyLimit *FieldEdit[int]                              `json:"concurrency_limit"`
	Weight           *FieldEdit[int]                              `json:"weight"`
	Priority         *FieldEdit[int]                              `json:"priority"`
	PolicyBindings   *FieldEdit[[]PolicyBinding]                  `json:"policy_bindings"`
	DisplayName      *FieldEdit[*string]                          `json:"display_name"`
	Labels           *FieldEdit[[]string]                         `json:"labels"`
	Material         *FieldEdit[string]                           `json:"-"`
	Authentication   map[NativeInterface]FieldEdit[*UpstreamAuth] `json:"authentication"`
	ModelAccess      *FieldEdit[map[NativeInterface]ModelAccess]  `json:"model_access"`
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
	return current, buildUpstreamCredentialEditMarks(current, material), nil
}

// GetUpstreamCredentialViewForEdit reads the credential, its edit marks (signed
// strictly against the credential's own declared fields), and its read-only
// effective authentication resolved against its owning upstream in one snapshot.
func (s *Store) GetUpstreamCredentialViewForEdit(ctx context.Context, id int64) (UpstreamCredentialView, UpstreamCredentialEditMarks, error) {
	var view UpstreamCredentialView
	var material string
	err := s.transact(ctx, sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead}, "", func(tx transaction) error {
		if err := requireInitialized(ctx, tx); err != nil {
			return err
		}
		credential, err := readUpstreamCredential(ctx, tx, id, &material)
		if err != nil {
			return err
		}
		owner, err := readUpstream(ctx, tx, credential.UpstreamID)
		if err != nil {
			return err
		}
		view = UpstreamCredentialView{
			UpstreamCredential:      credential,
			EffectiveAuthentication: ResolveCredentialAuthentication(owner.UpstreamConfig, material, credential.Authentication),
			MaterialHint:            SecretHint(material),
			MaterialFingerprint:     SecretFingerprint(material),
		}
		return nil
	})
	if err != nil {
		return UpstreamCredentialView{}, UpstreamCredentialEditMarks{}, err
	}
	return view, buildUpstreamCredentialEditMarks(view.UpstreamCredential, material), nil
}

func buildUpstreamCredentialEditMarks(current UpstreamCredential, material string) UpstreamCredentialEditMarks {
	id := current.ID
	marks := UpstreamCredentialEditMarks{
		Enabled:          editSigningKey.mark("credential", id, "enabled", current.Enabled),
		ConcurrencyLimit: editSigningKey.mark("credential", id, "concurrency_limit", current.ConcurrencyLimit),
		Weight:           editSigningKey.mark("credential", id, "weight", current.Weight),
		Priority:         editSigningKey.mark("credential", id, "priority", current.Priority),
		PolicyBindings:   editSigningKey.mark("credential", id, "policy_bindings", current.PolicyBindings),
		DisplayName:      editSigningKey.mark("credential", id, "display_name", current.DisplayName),
		Labels:           editSigningKey.mark("credential", id, "labels", current.Labels),
		Material:         editSigningKey.mark("credential", id, "material", material),
		ModelAccess:      editSigningKey.mark("credential", id, "model_access", current.ModelAccess),
		Authentication:   make(map[NativeInterface]EditMark, len(nativeInterfaces)),
	}
	for _, native := range nativeInterfaces {
		auth, present := current.Authentication[native]
		marks.Authentication[native] = editSigningKey.mark("credential", id, "authentication/"+string(native), configuredValue(auth, present))
	}
	return marks
}

func (s *Store) UpdateUpstreamCredential(ctx context.Context, id int64, edit UpstreamCredentialEdit) error {
	tables := []string{upstream.Table, upstreamcredential.Table, upstreamcredentialauth.Table, upstreamcredentialpolicybinding.Table, policysource.Table}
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
		if edit.ModelAccess != nil || len(edit.Authentication) > 0 {
			if err := checkCredentialCatalogAuth(ctx, tx, after); err != nil {
				return err
			}
		}
		if err := checkEdit(edit.PolicyBindings, "credential", id, "policy_bindings", current.PolicyBindings); err != nil {
			return err
		}
		if err := checkEdit(edit.ConcurrencyLimit, "credential", id, "concurrency_limit", current.ConcurrencyLimit); err != nil {
			return err
		}
		if err := checkEdit(edit.Weight, "credential", id, "weight", current.Weight); err != nil {
			return err
		}
		if err := checkEdit(edit.Priority, "credential", id, "priority", current.Priority); err != nil {
			return err
		}
		if edit.PolicyBindings != nil {
			if edit.PolicyBindings.Value == nil {
				return &FieldInputError{Field: "policy_bindings", Err: fmt.Errorf("%w: policy_bindings cannot be null", ErrInvalidPolicy)}
			}
			bindings, err := validatePolicyBindings(ctx, tx, edit.PolicyBindings.Value)
			if err != nil {
				return err
			}
			if err := replaceCredentialPolicyBindings(ctx, tx, id, bindings); err != nil {
				return err
			}
		}
		if edit.DisplayName != nil || edit.Labels != nil || edit.Material != nil || edit.ModelAccess != nil || edit.ConcurrencyLimit != nil || edit.Weight != nil || edit.Priority != nil || len(edit.CatalogPreviews) != 0 {
			update := tx.UpstreamCredential.UpdateOneID(id)
			if edit.ConcurrencyLimit != nil {
				if !validConcurrencyLimit(edit.ConcurrencyLimit.Value) {
					return ErrInvalidUpstreamCredential
				}
				update.SetConcurrencyLimit(edit.ConcurrencyLimit.Value)
			}
			if edit.Weight != nil {
				if !validDefaultWeight(edit.Weight.Value) {
					return fmt.Errorf("%w: invalid weight", ErrInvalidUpstreamCredential)
				}
				update.SetWeight(edit.Weight.Value)
			}
			if edit.Priority != nil {
				if !validSelectionPriority(edit.Priority.Value) {
					return fmt.Errorf("%w: invalid priority", ErrInvalidUpstreamCredential)
				}
				update.SetPriority(edit.Priority.Value)
			}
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
			if len(edit.CatalogPreviews) != 0 {
				snapshots, err := s.adoptCatalogPreviews(ctx, tx, current, material, &after)
				if err != nil {
					return err
				}
				update.SetModelSnapshot(snapshots)
			}
			if edit.ModelAccess != nil || len(edit.CatalogPreviews) != 0 {
				access, err := encodeNormalizedModelAccess(after.ModelAccess)
				if err != nil {
					return err
				}
				if access == nil {
					update.ClearModelAccess()
				} else {
					update.SetModelAccess(access)
				}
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
	if err := checkEdit(edit.ModelAccess, "credential", id, "model_access", current.ModelAccess); err != nil {
		return NewUpstreamCredential{}, err
	}
	after := NewUpstreamCredential{
		UpstreamID: current.UpstreamID, DisplayName: current.DisplayName, Labels: current.Labels, Material: material,
		Authentication:  make(map[NativeInterface]UpstreamAuth, len(current.Authentication)),
		ModelAccess:     current.ModelAccess,
		CatalogPreviews: edit.CatalogPreviews,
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
	if edit.ModelAccess != nil {
		access, err := normalizeModelAccess(edit.ModelAccess.Value)
		if err != nil {
			return NewUpstreamCredential{}, err
		}
		// Edits carry the entire map without internal revisions. Only invalidate
		// a refresh on the affected interface, even across a pause and restart.
		for native, declaration := range access {
			previous, exists := current.ModelAccess[native]
			declaration.catalogRevision = previous.catalogRevision
			if !exists || !reflect.DeepEqual(previous, declaration) {
				declaration.catalogRevision = rand.Text()
			}
			access[native] = declaration
		}
		after.ModelAccess = access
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
