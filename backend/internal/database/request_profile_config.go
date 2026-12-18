package database

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	ErrInvalidRequestProfile  = errors.New("invalid request profile configuration")
	ErrRequestProfileNotFound = errors.New("request profile does not exist")
)

type NewRequestProfile struct {
	Routing               Routing
	PolicyBindings        []PolicyBinding
	DisplayName           *string
	TargetSelection       *NewTargetSelection
	NativePassthroughMode NativePassthroughMode
}

type NewTargetSelection struct {
	Upstream   NewTargetRange
	Credential NewTargetRange
}

type NewTargetRange struct {
	AllowMode      TargetAllowMode
	Allow, Exclude []TargetConditionInput
}

type RequestProfile struct {
	Routing               Routing               `json:"routing"`
	PolicyBindings        []PolicyBinding       `json:"policy_bindings"`
	ID                    int64                 `json:"id,string"`
	DisplayName           *string               `json:"display_name"`
	TargetSelection       TargetSelection       `json:"target_selection"`
	NativePassthroughMode NativePassthroughMode `json:"native_passthrough_mode"`
}

type NativePassthroughMode string

const (
	NativePassthroughDisabled         NativePassthroughMode = "disabled"
	NativePassthroughCredentialModels NativePassthroughMode = "credential_models"
	NativePassthroughAny              NativePassthroughMode = "any"
)

func validNativePassthroughMode(mode NativePassthroughMode) bool {
	return mode == NativePassthroughDisabled || mode == NativePassthroughCredentialModels || mode == NativePassthroughAny
}

func normalizeNativePassthroughMode(mode NativePassthroughMode) (NativePassthroughMode, error) {
	if mode == "" {
		return NativePassthroughDisabled, nil
	}
	if !validNativePassthroughMode(mode) {
		return "", &FieldInputError{Field: "native_passthrough_mode", Err: fmt.Errorf("%w: invalid native passthrough mode", ErrInvalidRequestProfile)}
	}
	return mode, nil
}

func (mode NativePassthroughMode) Effective() NativePassthroughMode {
	if mode == "" {
		return NativePassthroughDisabled
	}
	return mode
}

func (mode NativePassthroughMode) AllowsPassthrough() bool {
	return mode == NativePassthroughCredentialModels || mode == NativePassthroughAny
}

type TargetSelection struct {
	Upstream   TargetRange `json:"upstream"`
	Credential TargetRange `json:"credential"`
}

type TargetRange struct {
	AllowMode TargetAllowMode   `json:"allow_mode"`
	Allow     []TargetCondition `json:"allow"`
	Exclude   []TargetCondition `json:"exclude"`
}

type TargetAllowMode string

const (
	TargetAllowAll      TargetAllowMode = "all"
	TargetAllowMatching TargetAllowMode = "matching"
)

type TargetCondition struct {
	ID int64 `json:"id,string"`
	TargetConditionInput
}

// ObjectMode describes what ObjectIDs select. In a credential condition,
// TargetObjectByUpstream selects every eligible credential of those upstreams.
// A nil Labels leaves the labels unrestricted. An explicitly limited empty
// set of objects or labels matches nothing.
type TargetConditionInput struct {
	ObjectMode TargetObjectMode
	ObjectIDs  []int64
	Labels     *TargetLabelInput
}

type TargetObjectMode string

const (
	TargetObjectNone       TargetObjectMode = "none"
	TargetObjectIDs        TargetObjectMode = "ids"
	TargetObjectByUpstream TargetObjectMode = "by_upstream"
)

type TargetLabelInput struct {
	Mode   TargetLabelMode `json:"mode"`
	Values []string        `json:"values"`
}

type TargetLabelMode string

const (
	TargetLabelAll TargetLabelMode = "all"
	TargetLabelAny TargetLabelMode = "any"
)

func normalizeTargetRange(input NewTargetRange, credential bool) (NewTargetRange, error) {
	if input.AllowMode == "" {
		input.AllowMode = TargetAllowAll
	}
	if !validTargetAllowMode(input.AllowMode) {
		return NewTargetRange{}, fmt.Errorf("%w: unknown allow mode", ErrInvalidRequestProfile)
	}
	result := NewTargetRange{AllowMode: input.AllowMode}
	for _, group := range []struct {
		name       string
		conditions []TargetConditionInput
		output     *[]TargetConditionInput
	}{
		{"allow", input.Allow, &result.Allow},
		{"exclude", input.Exclude, &result.Exclude},
	} {
		for i, condition := range group.conditions {
			value, err := normalizeTargetCondition(condition, credential)
			if err != nil {
				return NewTargetRange{}, fmt.Errorf("%s condition %d: %w", group.name, i+1, err)
			}
			*group.output = append(*group.output, value)
		}
	}
	return result, nil
}

func validTargetAllowMode(mode TargetAllowMode) bool {
	return mode == TargetAllowAll || mode == TargetAllowMatching
}

func normalizeTargetCondition(input TargetConditionInput, credential bool) (TargetConditionInput, error) {
	if input.ObjectMode == "" {
		input.ObjectMode = TargetObjectNone
	}
	switch input.ObjectMode {
	case TargetObjectNone:
		if len(input.ObjectIDs) != 0 || input.Labels == nil {
			return TargetConditionInput{}, fmt.Errorf("%w: condition requires an explicit object or label restriction", ErrInvalidRequestProfile)
		}
		input.ObjectIDs = nil
	case TargetObjectByUpstream:
		if !credential {
			return TargetConditionInput{}, fmt.Errorf("%w: selection by owning upstream applies to credentials", ErrInvalidRequestProfile)
		}
		fallthrough
	case TargetObjectIDs:
		for _, id := range input.ObjectIDs {
			if id <= 0 {
				return TargetConditionInput{}, fmt.Errorf("%w: object IDs must be positive", ErrInvalidRequestProfile)
			}
		}
		ids := append(make([]int64, 0, len(input.ObjectIDs)), input.ObjectIDs...)
		slices.Sort(ids)
		input.ObjectIDs = slices.Compact(ids)
	default:
		return TargetConditionInput{}, fmt.Errorf("%w: unknown object mode", ErrInvalidRequestProfile)
	}
	if input.Labels != nil {
		mode := input.Labels.Mode
		if mode == "" {
			mode = TargetLabelAll
		}
		if mode != TargetLabelAll && mode != TargetLabelAny {
			return TargetConditionInput{}, fmt.Errorf("%w: unknown label mode", ErrInvalidRequestProfile)
		}
		labels, err := normalizeTargetLabels(input.Labels.Values)
		if err != nil {
			return TargetConditionInput{}, fmt.Errorf("%w: %w", ErrInvalidRequestProfile, err)
		}
		input.Labels = &TargetLabelInput{Mode: mode, Values: labels}
	}
	return input, nil
}

func normalizeTargetLabels(values []string) ([]string, error) {
	labels := make([]string, 0, len(values))
	for _, value := range values {
		if !utf8.ValidString(value) || strings.ContainsFunc(value, unicode.IsControl) {
			return nil, errors.New("labels must be valid UTF-8 without control characters")
		}
		value = strings.TrimSpace(value)
		if value == "" {
			return nil, errors.New("labels must be nonempty after trimming")
		}
		labels = append(labels, value)
	}
	slices.Sort(labels)
	return slices.Compact(labels), nil
}
