package management

import (
	"net/http"
	"relay-leaf/backend/internal/database"
)

type conditionInput struct {
	ID         int64                      `json:"id,string,omitempty"`
	ObjectMode database.TargetObjectMode  `json:"object_mode"`
	ObjectIDs  []string                   `json:"object_ids"`
	Labels     *database.TargetLabelInput `json:"labels"`
}

type targetRange struct {
	AllowMode database.TargetAllowMode `json:"allow_mode"`
	Allow     []conditionInput         `json:"allow"`
	Exclude   []conditionInput         `json:"exclude"`
}

type selectionInput struct {
	Upstream   targetRange `json:"upstream"`
	Credential targetRange `json:"credential"`
}

func idsFromStrings(ids []string) ([]int64, error) {
	if ids == nil {
		return nil, nil
	}
	result := make([]int64, len(ids))
	for i, id := range ids {
		value, err := parseID(id)
		if err != nil {
			return nil, err
		}
		result[i] = value
	}
	return result, nil
}

func (input conditionInput) declaration() (database.TargetConditionInput, error) {
	ids, err := idsFromStrings(input.ObjectIDs)
	return database.TargetConditionInput{ObjectMode: input.ObjectMode, ObjectIDs: ids, Labels: input.Labels}, err
}

func (input targetRange) declaration() (database.NewTargetRange, error) {
	result := database.NewTargetRange{AllowMode: input.AllowMode}
	for _, entry := range []struct {
		from []conditionInput
		to   *[]database.TargetConditionInput
	}{{input.Allow, &result.Allow}, {input.Exclude, &result.Exclude}} {
		for _, field := range entry.from {
			condition, err := field.declaration()
			if err != nil {
				return database.NewTargetRange{}, err
			}
			*entry.to = append(*entry.to, condition)
		}
	}
	return result, nil
}

func readNewProfile(w http.ResponseWriter, req *http.Request) (database.NewRequestProfile, error) {
	var input struct {
		PolicyBindings         []database.PolicyBinding `json:"policy_bindings"`
		Routing                database.Routing         `json:"routing"`
		DisplayName            *string                  `json:"display_name"`
		TargetSelection        *selectionInput          `json:"target_selection"`
		NativePassthroughMode database.NativePassthroughMode `json:"native_passthrough_mode"`
	}
	if err := decode(w, req, &input); err != nil {
		return database.NewRequestProfile{}, err
	}
	if input.TargetSelection == nil {
		return database.NewRequestProfile{}, errInvalidInput
	}
	upstream, err := input.TargetSelection.Upstream.declaration()
	if err != nil {
		return database.NewRequestProfile{}, err
	}
	credential, err := input.TargetSelection.Credential.declaration()
	if err != nil {
		return database.NewRequestProfile{}, err
	}
	return database.NewRequestProfile{Routing: input.Routing, PolicyBindings: input.PolicyBindings, DisplayName: input.DisplayName, NativePassthroughMode: input.NativePassthroughMode,
		TargetSelection: &database.NewTargetSelection{Upstream: upstream, Credential: credential}}, nil
}

func readProfileEdit(w http.ResponseWriter, req *http.Request) (database.RequestProfileEdit, error) {
	var input struct {
		PolicyBindings         *database.FieldEdit[[]database.PolicyBinding] `json:"policy_bindings"`
		Routing                *database.FieldEdit[database.Routing]         `json:"routing"`
		DisplayName            *database.FieldEdit[*string]                  `json:"display_name"`
		UpstreamAllowMode      *database.FieldEdit[database.TargetAllowMode] `json:"upstream_allow_mode"`
		CredentialAllowMode    *database.FieldEdit[database.TargetAllowMode] `json:"credential_allow_mode"`
		NativePassthroughMode *database.FieldEdit[database.NativePassthroughMode] `json:"native_passthrough_mode"`
		AddConditions          []struct {
			Dimension database.TargetDimension `json:"dimension"`
			Effect    database.TargetEffect    `json:"effect"`
			Input     conditionInput           `json:"input"`
		} `json:"add_conditions"`
		EditConditions map[int64]struct {
			Labels  *database.FieldEdit[*database.TargetLabelInput] `json:"labels"`
			Objects *database.FieldEdit[struct {
				Mode database.TargetObjectMode `json:"mode"`
				IDs  []string                  `json:"ids"`
			}] `json:"objects"`
		} `json:"edit_conditions"`
		DeleteConditions []string `json:"delete_conditions"`
	}
	if err := decode(w, req, &input); err != nil {
		return database.RequestProfileEdit{}, err
	}
	deleted, err := idsFromStrings(input.DeleteConditions)
	if err != nil {
		return database.RequestProfileEdit{}, err
	}
	result := database.RequestProfileEdit{Routing: input.Routing, PolicyBindings: input.PolicyBindings, DisplayName: input.DisplayName, UpstreamAllowMode: input.UpstreamAllowMode,
		CredentialAllowMode: input.CredentialAllowMode, NativePassthroughMode: input.NativePassthroughMode, DeleteConditions: deleted}
	for _, addition := range input.AddConditions {
		value, err := addition.Input.declaration()
		if err != nil {
			return database.RequestProfileEdit{}, err
		}
		result.AddConditions = append(result.AddConditions, database.NewTargetCondition{Dimension: addition.Dimension, Effect: addition.Effect, Input: value})
	}
	result.EditConditions = make(map[int64]database.TargetConditionEdit, len(input.EditConditions))
	for id, edit := range input.EditConditions {
		change := database.TargetConditionEdit{Labels: edit.Labels}
		if edit.Objects != nil {
			ids, err := idsFromStrings(edit.Objects.Value.IDs)
			if err != nil {
				return database.RequestProfileEdit{}, err
			}
			change.Objects = &database.FieldEdit[database.TargetObjectInput]{Baseline: edit.Objects.Baseline,
				Value: database.TargetObjectInput{Mode: edit.Objects.Value.Mode, IDs: ids}}
		}
		result.EditConditions[id] = change
	}
	return result, nil
}

func profileItem(profile database.RequestProfile) any {
	return struct {
		PolicyBindings         []database.PolicyBinding `json:"policy_bindings"`
		Routing                database.Routing         `json:"routing"`
		ID                     int64                    `json:"id,string"`
		DisplayName            *string                  `json:"display_name"`
		TargetSelection        selectionInput           `json:"target_selection"`
		NativePassthroughMode database.NativePassthroughMode `json:"native_passthrough_mode"`
	}{profile.PolicyBindings, profile.Routing, profile.ID, profile.DisplayName, selectionInput{
		Upstream: rangeView(profile.TargetSelection.Upstream), Credential: rangeView(profile.TargetSelection.Credential),
	}, profile.NativePassthroughMode}
}

func rangeView(value database.TargetRange) targetRange {
	result := targetRange{AllowMode: value.AllowMode}
	for _, entry := range []struct {
		from []database.TargetCondition
		to   *[]conditionInput
	}{{value.Allow, &result.Allow}, {value.Exclude, &result.Exclude}} {
		*entry.to = make([]conditionInput, 0, len(entry.from))
		for _, condition := range entry.from {
			*entry.to = append(*entry.to, conditionInput{ID: condition.ID, ObjectMode: condition.ObjectMode,
				ObjectIDs: stringsOfIDs(condition.ObjectIDs), Labels: condition.Labels})
		}
	}
	return result
}
