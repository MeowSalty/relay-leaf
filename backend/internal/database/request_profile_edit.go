package database

import (
	"context"
	"errors"
	"fmt"

	"relay-leaf/backend/internal/database/ent/policysource"
	"relay-leaf/backend/internal/database/ent/requestprofile"
	"relay-leaf/backend/internal/database/ent/requestprofilecondition"
	"relay-leaf/backend/internal/database/ent/requestprofileconditionobject"
	"relay-leaf/backend/internal/database/ent/requestprofilepolicybinding"
	"relay-leaf/backend/internal/database/ent/upstream"
	"relay-leaf/backend/internal/database/ent/upstreamcredential"
)

var ErrTargetConditionNotFound = errors.New("target condition does not exist in the request profile")

type TargetDimension string

const (
	TargetUpstream   TargetDimension = "upstream"
	TargetCredential TargetDimension = "credential"
)

type TargetEffect string

const (
	TargetAllow   TargetEffect = "allow"
	TargetExclude TargetEffect = "exclude"
)

type RequestProfileEditMarks struct {
	Routing               EditMark                       `json:"routing"`
	PolicyBindings        EditMark                       `json:"policy_bindings"`
	DisplayName           EditMark                       `json:"display_name"`
	UpstreamAllowMode     EditMark                       `json:"upstream_allow_mode"`
	CredentialAllowMode   EditMark                       `json:"credential_allow_mode"`
	NativePassthroughMode EditMark                       `json:"native_passthrough_mode"`
	Conditions            map[int64]TargetConditionMarks `json:"conditions"`
}

type TargetConditionMarks struct {
	Objects EditMark `json:"objects"`
	Labels  EditMark `json:"labels"`
}

type RequestProfileEdit struct {
	Routing               *FieldEdit[Routing]
	PolicyBindings        *FieldEdit[[]PolicyBinding]
	DisplayName           *FieldEdit[*string]
	UpstreamAllowMode     *FieldEdit[TargetAllowMode]
	CredentialAllowMode   *FieldEdit[TargetAllowMode]
	NativePassthroughMode *FieldEdit[NativePassthroughMode]
	AddConditions         []NewTargetCondition
	EditConditions        map[int64]TargetConditionEdit
	DeleteConditions      []int64
}

type NewTargetCondition struct {
	Dimension TargetDimension
	Effect    TargetEffect
	Input     TargetConditionInput
}

type TargetConditionEdit struct {
	Objects *FieldEdit[TargetObjectInput]
	Labels  *FieldEdit[*TargetLabelInput]
}

type TargetObjectInput struct {
	Mode TargetObjectMode
	IDs  []int64
}

func conditionObjects(condition TargetCondition) TargetObjectInput {
	return TargetObjectInput{Mode: condition.ObjectMode, IDs: condition.ObjectIDs}
}

func profileConditions(profile RequestProfile) map[int64]profileCondition {
	selection := profile.TargetSelection
	conditions := make(map[int64]profileCondition)
	for _, group := range []struct {
		dimension requestprofilecondition.Dimension
		members   []TargetCondition
	}{
		{requestprofilecondition.DimensionUpstream, selection.Upstream.Allow},
		{requestprofilecondition.DimensionUpstream, selection.Upstream.Exclude},
		{requestprofilecondition.DimensionCredential, selection.Credential.Allow},
		{requestprofilecondition.DimensionCredential, selection.Credential.Exclude},
	} {
		for _, member := range group.members {
			conditions[member.ID] = profileCondition{dimension: group.dimension, TargetCondition: member}
		}
	}
	return conditions
}

type profileCondition struct {
	dimension requestprofilecondition.Dimension
	TargetCondition
}

func (s *Store) GetRequestProfileForEdit(ctx context.Context, id int64) (RequestProfile, RequestProfileEditMarks, error) {
	current, err := s.GetRequestProfile(ctx, id)
	if err != nil {
		return RequestProfile{}, RequestProfileEditMarks{}, err
	}
	marks := RequestProfileEditMarks{
		Routing:                editSigningKey.mark("profile", id, "routing", current.Routing),
		PolicyBindings:         editSigningKey.mark("profile", id, "policy_bindings", current.PolicyBindings),
		DisplayName:            editSigningKey.mark("profile", id, "display_name", current.DisplayName),
		UpstreamAllowMode:      editSigningKey.mark("profile", id, "upstream_allow_mode", current.TargetSelection.Upstream.AllowMode),
		CredentialAllowMode:    editSigningKey.mark("profile", id, "credential_allow_mode", current.TargetSelection.Credential.AllowMode),
		NativePassthroughMode: editSigningKey.mark("profile", id, "native_passthrough_mode", current.NativePassthroughMode),
		Conditions:             make(map[int64]TargetConditionMarks),
	}
	for id, condition := range profileConditions(current) {
		marks.Conditions[id] = TargetConditionMarks{
			Objects: editSigningKey.mark("condition", id, "objects", conditionObjects(condition.TargetCondition)),
			Labels:  editSigningKey.mark("condition", id, "labels", condition.Labels),
		}
	}
	return current, marks, nil
}

// UpdateRequestProfile saves the requested root fields and owned conditions in
// one transaction. It returns new condition IDs in AddConditions order.
func (s *Store) UpdateRequestProfile(ctx context.Context, id int64, edit RequestProfileEdit) ([]int64, error) {
	tables := []string{requestprofile.Table, requestprofilecondition.Table, requestprofileconditionobject.Table,
		requestprofilepolicybinding.Table, policysource.Table, upstream.Table, upstreamcredential.Table}
	var added []int64
	err := s.maintainConfig(ctx, "commit request profile edit", tables, func(tx transaction) error {
		current, err := readRequestProfile(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := updateProfileFields(ctx, tx, current, edit); err != nil {
			return err
		}
		conditions := profileConditions(current)
		for conditionID, patch := range edit.EditConditions {
			condition, exists := conditions[conditionID]
			if !exists {
				return ErrTargetConditionNotFound
			}
			if err := updateTargetCondition(ctx, tx, condition, patch); err != nil {
				return err
			}
		}
		for _, conditionID := range edit.DeleteConditions {
			if _, edited := edit.EditConditions[conditionID]; edited {
				return fmt.Errorf("%w: cannot edit and delete the same condition", ErrInvalidRequestProfile)
			}
			if _, exists := conditions[conditionID]; !exists {
				return ErrTargetConditionNotFound
			}
			if err := deleteCondition(ctx, tx, conditionID); err != nil {
				return err
			}
			delete(conditions, conditionID)
		}
		for _, input := range edit.AddConditions {
			dimension := requestprofilecondition.Dimension(input.Dimension)
			effect := requestprofilecondition.Effect(input.Effect)
			if requestprofilecondition.DimensionValidator(dimension) != nil || requestprofilecondition.EffectValidator(effect) != nil {
				return fmt.Errorf("%w: unsupported condition dimension or effect", ErrInvalidRequestProfile)
			}
			condition, err := normalizeTargetCondition(input.Input, input.Dimension == TargetCredential)
			if err != nil {
				return err
			}
			newID, err := saveTargetCondition(ctx, tx, id, dimension, effect, condition)
			if err != nil {
				return err
			}
			added = append(added, newID)
		}
		_, err = readRequestProfile(ctx, tx, id)
		return err
	})
	if err != nil {
		return nil, err
	}
	return added, nil
}

func updateProfileFields(ctx context.Context, tx transaction, current RequestProfile, edit RequestProfileEdit) error {
	id := current.ID
	if err := checkEdit(edit.DisplayName, "profile", id, "display_name", current.DisplayName); err != nil {
		return err
	}
	if err := checkEdit(edit.UpstreamAllowMode, "profile", id, "upstream_allow_mode", current.TargetSelection.Upstream.AllowMode); err != nil {
		return err
	}
	if err := checkEdit(edit.CredentialAllowMode, "profile", id, "credential_allow_mode", current.TargetSelection.Credential.AllowMode); err != nil {
		return err
	}
	if err := checkEdit(edit.NativePassthroughMode, "profile", id, "native_passthrough_mode", current.NativePassthroughMode); err != nil {
		return err
	}
	if err := checkEdit(edit.PolicyBindings, "profile", id, "policy_bindings", current.PolicyBindings); err != nil {
		return err
	}
	if err := checkEdit(edit.Routing, "profile", id, "routing", current.Routing); err != nil {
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
		if err := replaceRequestProfilePolicyBindings(ctx, tx, id, bindings); err != nil {
			return err
		}
	}
	if edit.DisplayName == nil && edit.UpstreamAllowMode == nil && edit.CredentialAllowMode == nil && edit.NativePassthroughMode == nil && edit.Routing == nil {
		return nil
	}
	update := tx.RequestProfile.UpdateOneID(id)
	if edit.Routing != nil {
		routing, err := encodeRouting(edit.Routing.Value)
		if err != nil {
			return err
		}
		update.SetRouting(routing)
	}
	if edit.NativePassthroughMode != nil {
		if !validNativePassthroughMode(edit.NativePassthroughMode.Value) {
			return &FieldInputError{Field: "native_passthrough_mode", Err: fmt.Errorf("%w: invalid native passthrough mode", ErrInvalidRequestProfile)}
		}
		update.SetNativePassthroughMode(requestprofile.NativePassthroughMode(edit.NativePassthroughMode.Value))
	}
	if edit.DisplayName != nil {
		if !validDisplayName(edit.DisplayName.Value) {
			return fmt.Errorf("%w: invalid display name", ErrInvalidRequestProfile)
		}
		if edit.DisplayName.Value == nil {
			update.ClearDisplayName()
		} else {
			update.SetDisplayName(*edit.DisplayName.Value)
		}
	}
	if edit.UpstreamAllowMode != nil {
		if !validTargetAllowMode(edit.UpstreamAllowMode.Value) {
			return fmt.Errorf("%w: invalid upstream allow mode", ErrInvalidRequestProfile)
		}
		update.SetUpstreamAllowMode(requestprofile.UpstreamAllowMode(edit.UpstreamAllowMode.Value))
	}
	if edit.CredentialAllowMode != nil {
		if !validTargetAllowMode(edit.CredentialAllowMode.Value) {
			return fmt.Errorf("%w: invalid credential allow mode", ErrInvalidRequestProfile)
		}
		update.SetCredentialAllowMode(requestprofile.CredentialAllowMode(edit.CredentialAllowMode.Value))
	}
	if err := update.Exec(ctx); err != nil {
		return dbError("edit request profile fields", err)
	}
	return nil
}

func updateTargetCondition(ctx context.Context, tx transaction, current profileCondition, edit TargetConditionEdit) error {
	id := current.ID
	if err := checkEdit(edit.Objects, "condition", id, "objects", conditionObjects(current.TargetCondition)); err != nil {
		return err
	}
	if err := checkEdit(edit.Labels, "condition", id, "labels", current.Labels); err != nil {
		return err
	}
	if edit.Objects == nil && edit.Labels == nil {
		return nil
	}
	input := current.TargetConditionInput
	if edit.Objects != nil {
		value := edit.Objects.Value
		if value.Mode == "" || (value.Mode != TargetObjectNone && value.IDs == nil) {
			return fmt.Errorf("%w: submit the complete object input", ErrInvalidRequestProfile)
		}
		input.ObjectMode, input.ObjectIDs = value.Mode, value.IDs
	}
	if edit.Labels != nil {
		if value := edit.Labels.Value; value != nil && (value.Mode == "" || value.Values == nil) {
			return fmt.Errorf("%w: submit the complete label input", ErrInvalidRequestProfile)
		}
		input.Labels = edit.Labels.Value
	}
	after, err := normalizeTargetCondition(input, current.dimension == requestprofilecondition.DimensionCredential)
	if err != nil {
		return err
	}
	update := tx.RequestProfileCondition.UpdateOneID(id)
	if edit.Objects != nil {
		update.SetObjectMode(requestprofilecondition.ObjectMode(after.ObjectMode))
	}
	if edit.Labels != nil {
		mode, labels := storedConditionLabels(after.Labels)
		update.SetLabelMode(mode).SetLabels(labels)
	}
	if err := update.Exec(ctx); err != nil {
		return dbError("edit request profile condition fields", err)
	}
	if edit.Objects != nil {
		if err := deleteConditionObjects(ctx, tx, id); err != nil {
			return err
		}
		return saveConditionObjects(ctx, tx, id, current.dimension, after)
	}
	return nil
}

func deleteConditionObjects(ctx context.Context, tx transaction, id int64) error {
	if _, err := tx.RequestProfileConditionObject.Delete().Where(requestprofileconditionobject.ConditionIDEQ(id)).Exec(ctx); err != nil {
		return dbError("delete request profile condition members", err)
	}
	return nil
}

func deleteCondition(ctx context.Context, tx transaction, id int64) error {
	if err := deleteConditionObjects(ctx, tx, id); err != nil {
		return err
	}
	if err := tx.RequestProfileCondition.DeleteOneID(id).Exec(ctx); err != nil {
		return dbError("delete request profile condition", err)
	}
	return nil
}
