package database

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

type ModelAccess struct {
	ResponseScope string   `json:"response_scope,omitempty"`
	Mode          string   `json:"mode"`
	Models        []string `json:"models"`
	Source        string   `json:"source,omitempty"`
	Allow         []string `json:"allow,omitempty"`
	Deny          []string `json:"deny,omitempty"`
	CatalogPath   string   `json:"catalog_path,omitempty"`
}

const (
	ModelAccessRange        = "range"
	ModelAccessUnrestricted = "unrestricted"
)

func (access ModelAccess) AllowsNative(model string, usable bool) bool {
	if access.Mode == ModelAccessUnrestricted {
		return true
	}
	return access.Mode == ModelAccessRange && usable && slices.Contains(access.Models, model)
}

func normalizeModelAccess(access map[NativeInterface]ModelAccess) (map[NativeInterface]ModelAccess, error) {
	if len(access) == 0 {
		return nil, nil
	}
	result := make(map[NativeInterface]ModelAccess, len(access))
	for native, declaration := range access {
		if len(declaration.ResponseScope) > 128 || !utf8.ValidString(declaration.ResponseScope) || strings.TrimSpace(declaration.ResponseScope) != declaration.ResponseScope || (declaration.ResponseScope != "" && native != NativeResponses) {
			return nil, fmt.Errorf("%w: invalid shared Responses scope", ErrInvalidUpstreamCredential)
		}
		if !supportsNativeInterface(native) || (declaration.Mode != ModelAccessRange && declaration.Mode != ModelAccessUnrestricted) {
			return nil, fmt.Errorf("%w: invalid model access declaration", ErrInvalidUpstreamCredential)
		}
		if declaration.Source == "" {
			declaration.Source = "manual"
		}
		if (declaration.Source != "manual" && declaration.Source != "follow" && declaration.Source != "augment") ||
			(declaration.CatalogPath != "" && !validUpstreamEndpointPath(declaration.CatalogPath, false)) ||
			(declaration.Mode == ModelAccessUnrestricted && len(declaration.Deny) > 0) {
			return nil, fmt.Errorf("%w: invalid model source policy", ErrInvalidUpstreamCredential)
		}
		for _, list := range []*[]string{&declaration.Models, &declaration.Allow, &declaration.Deny} {
			models, err := normalizeModels(*list)
			if err != nil {
				return nil, err
			}
			*list = models
		}
		for _, model := range declaration.Allow {
			if slices.Contains(declaration.Deny, model) {
				return nil, fmt.Errorf("%w: a model cannot be both allowed and denied", ErrInvalidUpstreamCredential)
			}
		}
		if len(declaration.Models) == 0 {
			declaration.Models = []string{}
		}
		result[native] = declaration
	}
	return result, nil
}

func normalizeModels(models []string) ([]string, error) {
	models = slices.Clone(models)
	for _, model := range models {
		if model == "" || !utf8.ValidString(model) || strings.ContainsRune(model, 0) {
			return nil, fmt.Errorf("%w: invalid model identifier", ErrInvalidUpstreamCredential)
		}
	}
	slices.Sort(models)
	return slices.Compact(models), nil
}

func (access ModelAccess) Effective(snapshot []string) ModelAccess {
	if access.Source == "manual" || access.Source == "" {
		return access
	}
	models := slices.Clone(access.Allow)
	models = append(models, snapshot...)
	if access.Source == "augment" {
		models = append(models, access.Models...)
	}
	slices.Sort(models)
	access.Models = slices.DeleteFunc(slices.Compact(models), func(model string) bool { return slices.Contains(access.Deny, model) })
	return access
}

func encodeModelAccess(access map[NativeInterface]ModelAccess) (map[string]json.RawMessage, error) {
	normalized, err := normalizeModelAccess(access)
	if err != nil || len(normalized) == 0 {
		return nil, err
	}
	result := make(map[string]json.RawMessage, len(normalized))
	for native, declaration := range normalized {
		encoded, err := json.Marshal(declaration)
		if err != nil {
			return nil, err
		}
		result[string(native)] = encoded
	}
	return result, nil
}

func decodeModelAccess(encoded []byte) (map[NativeInterface]ModelAccess, error) {
	if encoded == nil {
		return nil, nil
	}
	var result map[NativeInterface]ModelAccess
	if !utf8.Valid(encoded) || json.Unmarshal(encoded, &result) != nil {
		return nil, fmt.Errorf("%w: invalid stored model access", ErrUnverifiedDatabase)
	}
	result, err := normalizeModelAccess(result)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid stored model access", ErrUnverifiedDatabase)
	}
	return result, nil
}
