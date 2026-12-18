package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	entsql "entgo.io/ent/dialect/sql"
	"github.com/jackc/pgx/v5/pgconn"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
	"relay-leaf/backend/internal/database/ent/requestprofile"
	"relay-leaf/backend/internal/database/ent/requestprofilecondition"
	"relay-leaf/backend/internal/database/ent/requestprofileconditionobject"
	"relay-leaf/backend/internal/database/ent/upstream"
	"relay-leaf/backend/internal/database/ent/upstreamcredential"
)

// CreateRequestProfile saves the target selection and its owned conditions in one transaction.
func (s *Store) CreateRequestProfile(ctx context.Context, input NewRequestProfile) (int64, error) {
	var id int64
	err := s.transact(ctx, sql.TxOptions{}, "commit request profile creation", func(tx transaction) error {
		state, err := readInitializationState(ctx, tx)
		if err != nil {
			return err
		}
		if state == Uninitialized {
			return ErrDatabaseUninitialized
		}
		id, err = createRequestProfile(ctx, tx, input)
		return err
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

func createRequestProfile(ctx context.Context, tx transaction, input NewRequestProfile) (int64, error) {
	if input.TargetSelection == nil {
		return 0, fmt.Errorf("%w: target selection declaration is required", ErrInvalidRequestProfile)
	}
	if !validDisplayName(input.DisplayName) {
		return 0, fmt.Errorf("%w: display name must be valid UTF-8 without NUL bytes", ErrInvalidRequestProfile)
	}
	upstream, err := normalizeTargetRange(input.TargetSelection.Upstream, false)
	if err != nil {
		return 0, fmt.Errorf("upstream range: %w", err)
	}
	credential, err := normalizeTargetRange(input.TargetSelection.Credential, true)
	if err != nil {
		return 0, fmt.Errorf("credential range: %w", err)
	}
	bindings, err := validatePolicyBindings(ctx, tx, input.PolicyBindings)
	if err != nil {
		return 0, err
	}
	passthroughMode, err := normalizeNativePassthroughMode(input.NativePassthroughMode)
	if err != nil {
		return 0, err
	}
	routing, err := encodeRouting(input.Routing)
	if err != nil {
		return 0, err
	}
	root, err := tx.RequestProfile.Create().SetNillableDisplayName(input.DisplayName).
		SetRouting(routing).
		SetNativePassthroughMode(requestprofile.NativePassthroughMode(passthroughMode)).
		SetUpstreamAllowMode(requestprofile.UpstreamAllowMode(upstream.AllowMode)).
		SetCredentialAllowMode(requestprofile.CredentialAllowMode(credential.AllowMode)).Save(ctx)
	if err != nil {
		return 0, dbError("insert request profile", err)
	}
	if err := replaceRequestProfilePolicyBindings(ctx, tx, root.ID, bindings); err != nil {
		return 0, err
	}
	for _, group := range []struct {
		dimension  requestprofilecondition.Dimension
		effect     requestprofilecondition.Effect
		conditions []TargetConditionInput
	}{
		{requestprofilecondition.DimensionUpstream, requestprofilecondition.EffectAllow, upstream.Allow},
		{requestprofilecondition.DimensionUpstream, requestprofilecondition.EffectExclude, upstream.Exclude},
		{requestprofilecondition.DimensionCredential, requestprofilecondition.EffectAllow, credential.Allow},
		{requestprofilecondition.DimensionCredential, requestprofilecondition.EffectExclude, credential.Exclude},
	} {
		for _, condition := range group.conditions {
			if _, err := saveTargetCondition(ctx, tx, root.ID, group.dimension, group.effect, condition); err != nil {
				return 0, fmt.Errorf("%s %s condition: %w", group.dimension, group.effect, err)
			}
		}
	}
	return root.ID, nil
}

func saveTargetCondition(ctx context.Context, tx transaction, profileID int64, dimension requestprofilecondition.Dimension,
	effect requestprofilecondition.Effect, condition TargetConditionInput,
) (int64, error) {
	labelMode, labels := storedConditionLabels(condition.Labels)
	row, err := tx.RequestProfileCondition.Create().SetRequestProfileID(profileID).
		SetDimension(dimension).SetEffect(effect).SetObjectMode(requestprofilecondition.ObjectMode(condition.ObjectMode)).
		SetLabelMode(labelMode).SetLabels(labels).Save(ctx)
	if err != nil {
		return 0, dbError("insert request profile condition", err)
	}
	if err := saveConditionObjects(ctx, tx, row.ID, dimension, condition); err != nil {
		return 0, err
	}
	return row.ID, nil
}

func storedConditionLabels(input *TargetLabelInput) (requestprofilecondition.LabelMode, []string) {
	if input == nil {
		return requestprofilecondition.LabelModeNone, []string{}
	}
	return requestprofilecondition.LabelMode(input.Mode), input.Values
}

func saveConditionObjects(ctx context.Context, tx transaction, conditionID int64, dimension requestprofilecondition.Dimension, condition TargetConditionInput) error {
	for _, objectID := range condition.ObjectIDs {
		object := tx.RequestProfileConditionObject.Create().SetConditionID(conditionID)
		upstream := dimension == requestprofilecondition.DimensionUpstream || condition.ObjectMode == TargetObjectByUpstream
		if upstream {
			object.SetUpstreamID(objectID)
		} else {
			object.SetCredentialID(objectID)
		}
		if err := object.Exec(ctx); err != nil {
			if isTargetForeignKeyViolation(err) {
				if upstream {
					return fmt.Errorf("%w: %w", ErrInvalidRequestProfile, ErrUpstreamNotFound)
				}
				return fmt.Errorf("%w: %w", ErrInvalidRequestProfile, ErrUpstreamCredentialNotFound)
			}
			return dbError("insert request profile condition object", err)
		}
	}
	return nil
}

func isTargetForeignKeyViolation(err error) bool {
	var pg *pgconn.PgError
	var sq *sqlite.Error
	return (errors.As(err, &pg) && pg.Code == "23503") ||
		(errors.As(err, &sq) && sq.Code() == sqlite3.SQLITE_CONSTRAINT_FOREIGNKEY)
}

// GetRequestProfile reads the complete declaration in one statement snapshot.
// Conditions are returned by stable ID. Set members carry no priority.
func (s *Store) GetRequestProfile(ctx context.Context, id int64) (RequestProfile, error) {
	var result RequestProfile
	err := s.readConfig(ctx, func(tx transaction) error {
		var err error
		result, err = readRequestProfile(ctx, tx, id)
		return err
	})
	if err != nil {
		return RequestProfile{}, err
	}
	return result, nil
}

type requestProfileRow struct {
	Routing               []byte  `sql:"routing"`
	DisplayName           *string `sql:"display_name"`
	NativePassthroughMode string  `sql:"native_passthrough_mode"`
	UpstreamAllowMode     string  `sql:"upstream_allow_mode"`
	CredentialAllowMode   string  `sql:"credential_allow_mode"`
	ConditionID            *int64  `sql:"condition_id"`
	Dimension              *string `sql:"dimension"`
	Effect                 *string `sql:"effect"`
	ObjectMode             *string `sql:"object_mode"`
	LabelMode              *string `sql:"label_mode"`
	Labels                 []byte  `sql:"labels"`
	MemberID               *int64  `sql:"member_id"`
	UpstreamID             *int64  `sql:"upstream_id"`
	CredentialID           *int64  `sql:"credential_id"`
	FoundUpstreamID        *int64  `sql:"found_upstream_id"`
	CredentialOwnerID      *int64  `sql:"credential_owner_id"`
}

func readRequestProfile(ctx context.Context, tx transaction, id int64) (RequestProfile, error) {
	var rows []requestProfileRow
	err := tx.RequestProfile.Query().Where(requestprofile.IDEQ(id)).Modify(func(root *entsql.Selector) {
		namespace := strings.TrimSuffix(schemaPrefix(tx.Dialect()), ".")
		condition := entsql.Table(requestprofilecondition.Table).Schema(namespace)
		object := entsql.Table(requestprofileconditionobject.Table).Schema(namespace)
		upstreamTarget := entsql.Table(upstream.Table).Schema(namespace)
		credentialTarget := entsql.Table(upstreamcredential.Table).Schema(namespace)
		credentialOwner := entsql.Table(upstream.Table).Schema(namespace).As("credential_owner")
		root.LeftJoin(condition).On(condition.C(requestprofilecondition.FieldRequestProfileID), root.C(requestprofile.FieldID)).
			LeftJoin(object).On(object.C(requestprofileconditionobject.FieldConditionID), condition.C(requestprofilecondition.FieldID)).
			LeftJoin(upstreamTarget).On(upstreamTarget.C(upstream.FieldID), object.C(requestprofileconditionobject.FieldUpstreamID)).
			LeftJoin(credentialTarget).On(credentialTarget.C(upstreamcredential.FieldID), object.C(requestprofileconditionobject.FieldCredentialID)).
			LeftJoin(credentialOwner).On(credentialOwner.C(upstream.FieldID), credentialTarget.C(upstreamcredential.FieldUpstreamID)).
			Select(root.C(requestprofile.FieldDisplayName), root.C(requestprofile.FieldRouting), root.C(requestprofile.FieldNativePassthroughMode), root.C(requestprofile.FieldUpstreamAllowMode),
				root.C(requestprofile.FieldCredentialAllowMode), condition.C(requestprofilecondition.FieldDimension),
				condition.C(requestprofilecondition.FieldEffect), condition.C(requestprofilecondition.FieldObjectMode),
				condition.C(requestprofilecondition.FieldLabelMode), condition.C(requestprofilecondition.FieldLabels),
				object.C(requestprofileconditionobject.FieldUpstreamID), object.C(requestprofileconditionobject.FieldCredentialID)).
			AppendSelectAs(condition.C(requestprofilecondition.FieldID), "condition_id").
			AppendSelectAs(object.C(requestprofileconditionobject.FieldID), "member_id").
			AppendSelectAs(upstreamTarget.C(upstream.FieldID), "found_upstream_id").
			AppendSelectAs(credentialOwner.C(upstream.FieldID), "credential_owner_id").
			OrderBy(condition.C(requestprofilecondition.FieldID))
	}).Scan(ctx, &rows)
	if err != nil {
		return RequestProfile{}, dbError("read request profile", err)
	}
	if len(rows) == 0 {
		return RequestProfile{}, ErrRequestProfileNotFound
	}
	upstreamMode := TargetAllowMode(rows[0].UpstreamAllowMode)
	credentialMode := TargetAllowMode(rows[0].CredentialAllowMode)
	passthroughMode := NativePassthroughMode(rows[0].NativePassthroughMode)
	if !validTargetAllowMode(upstreamMode) || !validTargetAllowMode(credentialMode) || !validNativePassthroughMode(passthroughMode) || !validDisplayName(rows[0].DisplayName) {
		return RequestProfile{}, fmt.Errorf("%w: stored request profile is invalid", ErrUnverifiedDatabase)
	}
	routing, err := decodeRouting(rows[0].Routing)
	if err != nil {
		return RequestProfile{}, err
	}
	bindings, err := readRequestProfilePolicyBindings(ctx, tx, id)
	if err != nil {
		return RequestProfile{}, err
	}
	result := RequestProfile{
		Routing:        routing,
		PolicyBindings: bindings,
		ID:             id, DisplayName: rows[0].DisplayName, NativePassthroughMode: passthroughMode,
		TargetSelection: TargetSelection{
			Upstream: TargetRange{AllowMode: upstreamMode}, Credential: TargetRange{AllowMode: credentialMode},
		},
	}
	if rows[0].ConditionID == nil {
		return result, nil
	}
	for len(rows) != 0 {
		last := 1
		for last < len(rows) && rows[last].ConditionID != nil && *rows[last].ConditionID == *rows[0].ConditionID {
			last++
		}
		if err := appendStoredTargetCondition(&result.TargetSelection, rows[:last]); err != nil {
			return RequestProfile{}, err
		}
		rows = rows[last:]
	}
	return result, nil
}

func appendStoredTargetCondition(selection *TargetSelection, rows []requestProfileRow) error {
	invalid := fmt.Errorf("%w: stored request profile condition is invalid", ErrUnverifiedDatabase)
	first := rows[0]
	if first.ConditionID == nil || *first.ConditionID <= 0 || first.Dimension == nil || first.Effect == nil ||
		first.ObjectMode == nil || *first.ObjectMode == "" || first.LabelMode == nil || first.Labels == nil {
		return invalid
	}
	credential := *first.Dimension == string(requestprofilecondition.DimensionCredential)
	if !credential && *first.Dimension != string(requestprofilecondition.DimensionUpstream) {
		return invalid
	}
	input := TargetConditionInput{ObjectMode: TargetObjectMode(*first.ObjectMode)}
	labels, err := decodeTargetLabels(first.Labels)
	if err != nil {
		return err
	}
	switch mode := TargetLabelMode(*first.LabelMode); mode {
	case TargetLabelMode(requestprofilecondition.LabelModeNone):
		if len(labels) != 0 {
			return invalid
		}
	case TargetLabelAll, TargetLabelAny:
		input.Labels = &TargetLabelInput{Mode: mode, Values: labels}
	default:
		return invalid
	}
	for _, row := range rows {
		if row.MemberID == nil {
			continue
		}
		targetID, upstreamID, unexpectedID := row.UpstreamID, row.FoundUpstreamID, row.CredentialID
		if credential && input.ObjectMode == TargetObjectIDs {
			// The owner join succeeds only when both the credential and its upstream exist.
			targetID, upstreamID, unexpectedID = row.CredentialID, row.CredentialOwnerID, row.UpstreamID
		}
		if *row.MemberID <= 0 || targetID == nil || upstreamID == nil || *upstreamID <= 0 || unexpectedID != nil {
			return invalid
		}
		input.ObjectIDs = append(input.ObjectIDs, *targetID)
	}
	input, err = normalizeTargetCondition(input, credential)
	if err != nil {
		return invalid
	}
	condition := TargetCondition{ID: *first.ConditionID, TargetConditionInput: input}
	rangeValue := &selection.Upstream
	if credential {
		rangeValue = &selection.Credential
	}
	switch requestprofilecondition.Effect(*first.Effect) {
	case requestprofilecondition.EffectAllow:
		rangeValue.Allow = append(rangeValue.Allow, condition)
	case requestprofilecondition.EffectExclude:
		rangeValue.Exclude = append(rangeValue.Exclude, condition)
	default:
		return invalid
	}
	return nil
}
