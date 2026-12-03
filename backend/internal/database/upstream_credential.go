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
	ID             int64
	UpstreamID     int64
	DisplayName    *string
	Labels         []string
	Authentication map[NativeInterface]UpstreamAuth
}

type NewUpstreamCredential struct {
	UpstreamID     int64
	DisplayName    *string
	Labels         []string
	Authentication map[NativeInterface]UpstreamAuth
	Material       string `json:"-"`
}

type UpstreamAuthMode string

const (
	UpstreamAuthBearer UpstreamAuthMode = "bearer"
	UpstreamAuthHeader UpstreamAuthMode = "header"
)

type UpstreamAuth struct {
	Mode       UpstreamAuthMode
	HeaderName string
	Prefix     string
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

		id, err = createUpstreamCredential(ctx, tx, input)
		return err
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

// createUpstreamCredential requires an initialized schema in the caller's transaction.
func createUpstreamCredential(ctx context.Context, tx transaction, input NewUpstreamCredential) (int64, error) {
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
	builder := tx.UpstreamCredential.Create().SetUpstreamID(input.UpstreamID).
		SetNillableDisplayName(input.DisplayName).SetMaterial(input.Material)
	if len(labels) > 0 {
		builder.SetLabels(labels)
	}
	root, err := builder.Save(ctx)
	if err != nil {
		return 0, dbError("insert upstream credential", err)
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

func readUpstreamCredential(ctx context.Context, tx transaction, id int64, material *string) (UpstreamCredential, error) {
	var result UpstreamCredential
	err := func() error {
		var rows []struct {
			UpstreamID      *int64  `sql:"upstream_id"`
			DisplayName     *string `sql:"display_name"`
			Labels          []byte  `sql:"labels"`
			NativeInterface *string `sql:"native_interface"`
			Mode            *string `sql:"mode"`
			HeaderName      *string `sql:"header_name"`
			Prefix          *string `sql:"prefix"`
			Material        *string `sql:"material"`
		}
		err := tx.UpstreamCredential.Query().Where(upstreamcredential.IDEQ(id)).Modify(func(root *entsql.Selector) {
			namespace := strings.TrimSuffix(schemaPrefix(tx.Dialect()), ".")
			auth := entsql.Table(upstreamcredentialauth.Table).Schema(namespace)
			owner := entsql.Table(upstream.Table).Schema(namespace)
			root.LeftJoin(auth).On(auth.C(upstreamcredentialauth.FieldCredentialID), root.C(upstreamcredential.FieldID)).
				LeftJoin(owner).On(owner.C(upstream.FieldID), root.C(upstreamcredential.FieldUpstreamID)).
				Select(root.C(upstreamcredential.FieldDisplayName), root.C(upstreamcredential.FieldLabels),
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
		if material != nil {
			if rows[0].Material == nil || !utf8.ValidString(*rows[0].Material) {
				return fmt.Errorf("%w: stored credential material cannot be read", ErrUnverifiedDatabase)
			}
			*material = *rows[0].Material
		}
		result = UpstreamCredential{
			ID:          id,
			UpstreamID:  *rows[0].UpstreamID,
			DisplayName: rows[0].DisplayName,
			Labels:      labels,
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
			if _, duplicate := result.Authentication[native]; duplicate || !supportsNativeInterface(native) || !validUpstreamAuth(auth) {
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
