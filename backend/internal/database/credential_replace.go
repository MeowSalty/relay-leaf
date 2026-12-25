package database

import (
	"context"
	"fmt"
	"slices"

	"relay-leaf/backend/internal/database/ent"
	"relay-leaf/backend/internal/database/ent/policysource"
	"relay-leaf/backend/internal/database/ent/requestprofile"
	"relay-leaf/backend/internal/database/ent/requestprofilecondition"
	"relay-leaf/backend/internal/database/ent/requestprofileconditionobject"
	"relay-leaf/backend/internal/database/ent/upstream"
	"relay-leaf/backend/internal/database/ent/upstreamcredential"
	"relay-leaf/backend/internal/database/ent/upstreamcredentialauth"
	"relay-leaf/backend/internal/database/ent/upstreamcredentialpolicybinding"
)

// CredentialReference selects the old credential's explicit membership in
// one condition, using that condition's current object-input mark.
type CredentialReference struct {
	ProfileID, ConditionID int64
	Objects                EditMark
}

// CreateUpstreamCredentialAndReplace creates a credential under the same
// upstream and replaces the selected references in one database transaction.
func (s *Store) CreateUpstreamCredentialAndReplace(ctx context.Context, oldID int64, input NewUpstreamCredential, selected []CredentialReference) (int64, error) {
	if len(selected) == 0 {
		return 0, fmt.Errorf("%w: select at least one explicit credential reference", ErrInvalidUpstreamCredential)
	}
	tables := []string{upstream.Table, upstreamcredential.Table, upstreamcredentialauth.Table, upstreamcredentialpolicybinding.Table,
		policysource.Table, requestprofile.Table, requestprofilecondition.Table, requestprofileconditionobject.Table}
	var newID int64
	err := s.maintainConfig(ctx, "commit credential creation and reference replacement", tables, func(tx transaction) error {
		old, err := tx.UpstreamCredential.Query().Where(upstreamcredential.IDEQ(oldID)).
			Select(upstreamcredential.FieldUpstreamID).Only(ctx)
		if ent.IsNotFound(err) {
			return ErrUpstreamCredentialNotFound
		}
		if err != nil {
			return dbError("read old credential owner", err)
		}
		if input.UpstreamID != old.UpstreamID {
			return fmt.Errorf("%w: replacement requires the same owning upstream", ErrInvalidUpstreamCredential)
		}
		if err := checkCredentialReferences(ctx, tx, oldID, selected); err != nil {
			return err
		}
		newID, err = s.createUpstreamCredential(ctx, tx, input)
		if err != nil {
			return prefixFieldError("credential", err)
		}
		for _, ref := range selected {
			if _, err := tx.RequestProfileConditionObject.Delete().Where(requestprofileconditionobject.ConditionIDEQ(ref.ConditionID),
				requestprofileconditionobject.CredentialIDEQ(oldID)).Exec(ctx); err != nil {
				return dbError("remove selected credential member", err)
			}
			member := TargetConditionInput{ObjectMode: TargetObjectIDs, ObjectIDs: []int64{newID}}
			if err := saveConditionObjects(ctx, tx, ref.ConditionID, requestprofilecondition.DimensionCredential, member); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return newID, nil
}

func checkCredentialReferences(ctx context.Context, tx transaction, oldID int64, selected []CredentialReference) error {
	profiles := make(map[int64]map[int64]profileCondition)
	seen := make(map[int64]struct{}, len(selected))
	for _, ref := range selected {
		if _, duplicate := seen[ref.ConditionID]; duplicate {
			return fmt.Errorf("%w: duplicate selected condition", ErrInvalidRequestProfile)
		}
		seen[ref.ConditionID] = struct{}{}
		conditions, loaded := profiles[ref.ProfileID]
		if !loaded {
			profile, err := readRequestProfile(ctx, tx, ref.ProfileID)
			if err != nil {
				return err
			}
			conditions = profileConditions(profile)
			profiles[ref.ProfileID] = conditions
		}
		condition, exists := conditions[ref.ConditionID]
		if !exists || condition.dimension != requestprofilecondition.DimensionCredential ||
			condition.ObjectMode != TargetObjectIDs || !slices.Contains(condition.ObjectIDs, oldID) {
			return ErrEditBaseline
		}
		mark := editSigningKey.mark("condition", ref.ConditionID, "objects", conditionObjects(condition.TargetCondition))
		if !sameEditMark(ref.Objects, mark) {
			return ErrEditBaseline
		}
	}
	return nil
}
