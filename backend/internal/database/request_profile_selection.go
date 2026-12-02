package database

import (
	"fmt"
	"slices"
)

// TargetMatcher holds a validated copy of the declaration for repeated matching.
type TargetMatcher struct {
	upstream   TargetRange
	credential TargetRange
}

// Matcher validates the declaration and copies its conditions and set members.
func (selection TargetSelection) Matcher() (TargetMatcher, error) {
	upstream, err := normalizeMatcherRange(selection.Upstream, false)
	if err != nil {
		return TargetMatcher{}, fmt.Errorf("upstream range: %w", err)
	}
	credential, err := normalizeMatcherRange(selection.Credential, true)
	if err != nil {
		return TargetMatcher{}, fmt.Errorf("credential range: %w", err)
	}
	return TargetMatcher{upstream: upstream, credential: credential}, nil
}

func normalizeMatcherRange(input TargetRange, credential bool) (TargetRange, error) {
	if !validTargetAllowMode(input.AllowMode) {
		return TargetRange{}, fmt.Errorf("%w: unknown allow mode", ErrInvalidRequestProfile)
	}
	result := TargetRange{AllowMode: input.AllowMode}
	for _, group := range []struct {
		name       string
		conditions []TargetCondition
		output     *[]TargetCondition
	}{
		{"allow", input.Allow, &result.Allow},
		{"exclude", input.Exclude, &result.Exclude},
	} {
		for _, condition := range group.conditions {
			value, err := normalizeTargetCondition(condition.TargetConditionInput, credential)
			if err != nil {
				return TargetRange{}, fmt.Errorf("%s condition %d: %w", group.name, condition.ID, err)
			}
			*group.output = append(*group.output, TargetCondition{ID: condition.ID, TargetConditionInput: value})
		}
	}
	return result, nil
}

// Matches reports whether the declaration accepts the upstream and its credential.
// Apply it to candidates that already satisfy the other eligibility rules.
func (m TargetMatcher) Matches(upstream Upstream, credential UpstreamCredential) bool {
	return upstream.ID > 0 && credential.ID > 0 && credential.UpstreamID == upstream.ID &&
		m.upstream.matches(upstream.ID, 0, upstream.Labels) &&
		m.credential.matches(credential.ID, credential.UpstreamID, credential.Labels)
}

func (r TargetRange) matches(id, upstreamID int64, labels []string) bool {
	for _, condition := range r.Exclude {
		if condition.matches(id, upstreamID, labels) {
			return false
		}
	}
	switch r.AllowMode {
	case TargetAllowAll:
		return true
	case TargetAllowMatching:
		for _, condition := range r.Allow {
			if condition.matches(id, upstreamID, labels) {
				return true
			}
		}
	}
	return false
}

func (condition TargetCondition) matches(id, upstreamID int64, labels []string) bool {
	switch condition.ObjectMode {
	case TargetObjectNone:
		// The label input supplies this condition's restriction.
	case TargetObjectIDs:
		if !slices.Contains(condition.ObjectIDs, id) {
			return false
		}
	case TargetObjectByUpstream:
		if !slices.Contains(condition.ObjectIDs, upstreamID) {
			return false
		}
	default:
		return false
	}
	filter := condition.Labels
	if filter == nil {
		return condition.ObjectMode != TargetObjectNone
	}
	if len(filter.Values) == 0 {
		return false
	}
	switch filter.Mode {
	case TargetLabelAll:
		for _, label := range filter.Values {
			if !slices.Contains(labels, label) {
				return false
			}
		}
		return true
	case TargetLabelAny:
		for _, label := range filter.Values {
			if slices.Contains(labels, label) {
				return true
			}
		}
	}
	return false
}
