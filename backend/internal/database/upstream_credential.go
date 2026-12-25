package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	entsql "entgo.io/ent/dialect/sql"
	"relay-leaf/backend/internal/database/ent/upstream"
	"relay-leaf/backend/internal/database/ent/upstreamcredential"
	"relay-leaf/backend/internal/database/ent/upstreamcredentialauth"
)

var (
	ErrInvalidUpstreamCredential  = errors.New("invalid upstream credential configuration")
	ErrUpstreamCredentialNotFound = errors.New("upstream credential does not exist")
)

// UpstreamCredential describes the saved credential without its secret material.
// An interface absent from Authentication has no configured mode.
type UpstreamCredential struct {
	ConcurrencyLimit int                              `json:"concurrency_limit"`
	Weight           int                              `json:"weight"`
	Priority         int                              `json:"priority"`
	PolicyBindings   []PolicyBinding                  `json:"policy_bindings"`
	ID               int64                            `json:"id,string"`
	UpstreamID       int64                            `json:"upstream_id,string"`
	DisplayName      *string                          `json:"display_name"`
	Labels           []string                         `json:"labels"`
	Authentication   map[NativeInterface]UpstreamAuth `json:"authentication"`
	ModelAccess      map[NativeInterface]ModelAccess  `json:"model_access"`
	Enabled          bool                             `json:"enabled"`
	Generation       int64                            `json:"-"`
}

type NewUpstreamCredential struct {
	CatalogPreviews  map[NativeInterface]string       `json:"catalog_previews,omitempty"`
	ConcurrencyLimit int                              `json:"concurrency_limit"`
	Weight           int                              `json:"weight"`
	Priority         int                              `json:"priority"`
	PolicyBindings   []PolicyBinding                  `json:"policy_bindings"`
	UpstreamID       int64                            `json:"upstream_id,string"`
	DisplayName      *string                          `json:"display_name"`
	Labels           []string                         `json:"labels"`
	Authentication   map[NativeInterface]UpstreamAuth `json:"authentication"`
	ModelAccess      map[NativeInterface]ModelAccess  `json:"model_access"`
	Material         string                           `json:"-"`
}

type UpstreamAuthMode string

const (
	UpstreamAuthInherit UpstreamAuthMode = "inherit"
	UpstreamAuthBearer  UpstreamAuthMode = "bearer"
	UpstreamAuthHeader  UpstreamAuthMode = "header"
)

type UpstreamAuth struct {
	Mode       UpstreamAuthMode `json:"mode"`
	HeaderName string           `json:"header_name,omitempty"`
	Prefix     string           `json:"prefix,omitempty"`
}

type EffectiveUpstreamAuth struct {
	Inherited  bool             `json:"inherited"`
	Resolved   bool             `json:"resolved"`
	Mode       UpstreamAuthMode `json:"mode,omitempty"`
	HeaderName string           `json:"header_name,omitempty"`
	Prefix     string           `json:"prefix,omitempty"`
	Issue      string           `json:"issue,omitempty"`
}

// UpstreamCredentialView pairs the saved credential source with its
// read-only effective authentication resolved against its owning upstream
// and non-reversible material identifiers.
type UpstreamCredentialView struct {
	UpstreamCredential
	EffectiveAuthentication map[NativeInterface]EffectiveUpstreamAuth `json:"effective_authentication,omitempty"`
	MaterialHint            string                                    `json:"material_hint,omitempty"`
	MaterialFingerprint     string                                    `json:"material_fingerprint"`
}

// CreateUpstreamCredential saves the material and the explicit interface modes
// under an existing upstream in one transaction.
func (s *Store) CreateUpstreamCredential(ctx context.Context, input NewUpstreamCredential) (int64, error) {
	var id int64
	err := s.transact(ctx, sql.TxOptions{}, "commit upstream credential creation", func(tx transaction) error {
		state, err := readInitializationState(ctx, tx)
		if err != nil {
			return err
		}
		if state == Uninitialized {
			return ErrDatabaseUninitialized
		}

		id, err = s.createUpstreamCredential(ctx, tx, input)
		return err
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

// createUpstreamCredential requires an initialized schema in the caller's transaction.
func (s *Store) createUpstreamCredential(ctx context.Context, tx transaction, input NewUpstreamCredential) (int64, error) {
	if err := validateUpstreamCredential(input); err != nil {
		return 0, err
	}
	labels, err := normalizeTargetLabels(input.Labels)
	if err != nil {
		return 0, fmt.Errorf("%w: invalid labels", ErrInvalidUpstreamCredential)
	}
	exists, err := tx.Upstream.Query().Where(upstream.IDEQ(input.UpstreamID)).Exist(ctx)
	if err != nil {
		return 0, dbError("check upstream credential owner", err)
	}
	if !exists {
		return 0, ErrUpstreamNotFound
	}
	bindings, err := validatePolicyBindings(ctx, tx, input.PolicyBindings)
	if err != nil {
		return 0, err
	}
	builder := tx.UpstreamCredential.Create().SetUpstreamID(input.UpstreamID).
		SetNillableDisplayName(input.DisplayName).SetMaterial(input.Material).
		SetConcurrencyLimit(input.ConcurrencyLimit).
		SetWeight(input.Weight).SetPriority(input.Priority)
	input.ModelAccess, err = normalizeModelAccess(input.ModelAccess)
	if err != nil {
		return 0, err
	}
	if err := checkCredentialCatalogAuth(ctx, tx, input); err != nil {
		return 0, err
	}
	if len(input.CatalogPreviews) != 0 {
		snapshots, err := s.adoptCatalogPreviews(ctx, tx, UpstreamCredential{}, "", &input)
		if err != nil {
			return 0, err
		}
		builder.SetModelSnapshot(snapshots)
	}
	access, err := encodeNormalizedModelAccess(input.ModelAccess)
	if err != nil {
		return 0, err
	}
	if access != nil {
		builder.SetModelAccess(access)
	}
	if len(labels) > 0 {
		builder.SetLabels(labels)
	}
	root, err := builder.Save(ctx)
	if err != nil {
		return 0, dbError("insert upstream credential", err)
	}
	if err := replaceCredentialPolicyBindings(ctx, tx, root.ID, bindings); err != nil {
		return 0, err
	}
	for native, auth := range input.Authentication {
		if err := tx.UpstreamCredentialAuth.Create().SetCredentialID(root.ID).
			SetNativeInterface(string(native)).SetMode(upstreamcredentialauth.Mode(auth.Mode)).
			SetHeaderName(auth.HeaderName).SetPrefix(auth.Prefix).Exec(ctx); err != nil {
			return 0, dbError("insert upstream credential authentication", err)
		}
	}
	return root.ID, nil
}

// GetUpstreamCredential reports the saved ownership and authentication modes.
func (s *Store) GetUpstreamCredential(ctx context.Context, id int64) (UpstreamCredential, error) {
	var result UpstreamCredential
	err := s.readConfig(ctx, func(tx transaction) error {
		var err error
		result, err = readUpstreamCredential(ctx, tx, id, nil)
		return err
	})
	return result, err
}

// GetUpstreamCredentialView reads the saved credential and resolves its
// effective per-interface authentication against its owning upstream in one
// repeatable-read snapshot without exposing the secret material.
func (s *Store) GetUpstreamCredentialView(ctx context.Context, id int64) (UpstreamCredentialView, error) {
	var view UpstreamCredentialView
	err := s.transact(ctx, sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead}, "", func(tx transaction) error {
		if err := requireInitialized(ctx, tx); err != nil {
			return err
		}
		var material string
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
	return view, err
}

func readUpstreamCredential(ctx context.Context, tx transaction, id int64, material *string) (UpstreamCredential, error) {
	var result UpstreamCredential
	err := func() error {
		var rows []struct {
			UpstreamID       *int64  `sql:"upstream_id"`
			DisplayName      *string `sql:"display_name"`
			Labels           []byte  `sql:"labels"`
			ModelAccess      []byte  `sql:"model_access"`
			Enabled          bool    `sql:"enabled"`
			Generation       int64   `sql:"restriction_generation"`
			ConcurrencyLimit int     `sql:"concurrency_limit"`
			Weight           int     `sql:"weight"`
			Priority         int     `sql:"priority"`
			NativeInterface  *string `sql:"native_interface"`
			Mode             *string `sql:"mode"`
			HeaderName       *string `sql:"header_name"`
			Prefix           *string `sql:"prefix"`
			Material         *string `sql:"material"`
		}
		err := tx.UpstreamCredential.Query().Where(upstreamcredential.IDEQ(id)).Modify(func(root *entsql.Selector) {
			namespace := strings.TrimSuffix(schemaPrefix(tx.Dialect()), ".")
			auth := entsql.Table(upstreamcredentialauth.Table).Schema(namespace)
			owner := entsql.Table(upstream.Table).Schema(namespace)
			root.LeftJoin(auth).On(auth.C(upstreamcredentialauth.FieldCredentialID), root.C(upstreamcredential.FieldID)).
				LeftJoin(owner).On(owner.C(upstream.FieldID), root.C(upstreamcredential.FieldUpstreamID)).
				Select(root.C(upstreamcredential.FieldDisplayName), root.C(upstreamcredential.FieldLabels),
					root.C(upstreamcredential.FieldModelAccess), root.C(upstreamcredential.FieldEnabled), root.C(upstreamcredential.FieldRestrictionGeneration), root.C(upstreamcredential.FieldConcurrencyLimit), root.C(upstreamcredential.FieldWeight), root.C(upstreamcredential.FieldPriority),
					auth.C(upstreamcredentialauth.FieldNativeInterface), auth.C(upstreamcredentialauth.FieldMode),
					auth.C(upstreamcredentialauth.FieldHeaderName), auth.C(upstreamcredentialauth.FieldPrefix)).
				AppendSelectAs(owner.C(upstream.FieldID), "upstream_id")
			if material != nil {
				root.AppendSelect(root.C(upstreamcredential.FieldMaterial))
			}
		}).Scan(ctx, &rows)
		if err != nil {
			return dbError("read upstream credential", err)
		}
		if len(rows) == 0 {
			return ErrUpstreamCredentialNotFound
		}
		labels, err := decodeTargetLabels(rows[0].Labels)
		if err != nil {
			return err
		}
		if rows[0].UpstreamID == nil {
			return fmt.Errorf("%w: stored credential has no upstream", ErrUnverifiedDatabase)
		}
		access, err := decodeModelAccess(rows[0].ModelAccess)
		if err != nil {
			return err
		}
		if material != nil {
			if rows[0].Material == nil || !utf8.ValidString(*rows[0].Material) {
				return fmt.Errorf("%w: stored credential material cannot be read", ErrUnverifiedDatabase)
			}
			*material = *rows[0].Material
		}
		bindings, err := readCredentialPolicyBindings(ctx, tx, id)
		if err != nil {
			return err
		}
		result = UpstreamCredential{
			ConcurrencyLimit: rows[0].ConcurrencyLimit,
			Weight:           rows[0].Weight,
			Priority:         rows[0].Priority,
			ID:               id,
			UpstreamID:       *rows[0].UpstreamID,
			DisplayName:      rows[0].DisplayName,
			Labels:           labels,
			ModelAccess:      access,
			Enabled:          rows[0].Enabled,
			Generation:       rows[0].Generation,
			PolicyBindings:   bindings,
		}
		if result.ID <= 0 || result.UpstreamID <= 0 || !validDisplayName(result.DisplayName) {
			return fmt.Errorf("%w: stored upstream credential metadata is invalid", ErrUnverifiedDatabase)
		}
		if len(rows) == 1 && rows[0].NativeInterface == nil &&
			rows[0].Mode == nil && rows[0].HeaderName == nil && rows[0].Prefix == nil {
			return nil
		}
		result.Authentication = make(map[NativeInterface]UpstreamAuth, len(rows))
		for _, row := range rows {
			if row.NativeInterface == nil || row.Mode == nil || row.HeaderName == nil || row.Prefix == nil {
				return fmt.Errorf("%w: stored upstream credential authentication is incomplete", ErrUnverifiedDatabase)
			}
			native := NativeInterface(*row.NativeInterface)
			auth := UpstreamAuth{Mode: UpstreamAuthMode(*row.Mode), HeaderName: *row.HeaderName, Prefix: *row.Prefix}
			if _, duplicate := result.Authentication[native]; duplicate || !supportsNativeInterface(native) || !validCredentialUpstreamAuth(auth) {
				return fmt.Errorf("%w: stored upstream credential authentication is invalid", ErrUnverifiedDatabase)
			}
			result.Authentication[native] = auth
		}
		return nil
	}()
	if err != nil {
		return UpstreamCredential{}, err
	}
	return result, nil
}
