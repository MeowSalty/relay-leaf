package database

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

type ModelAccess struct {
	ResponseScope   string             `json:"response_scope,omitempty"`
	Models          []string           `json:"models"`
	CatalogPath     string             `json:"catalog_path,omitempty"`
	CatalogHeaders  []CatalogParameter `json:"catalog_headers,omitempty"`
	CatalogQuery    []CatalogParameter `json:"catalog_query,omitempty"`
	CatalogFilter   *CatalogFilter     `json:"catalog_filter,omitempty"`
	CatalogExclude  []string           `json:"catalog_exclude,omitempty"`
	AutoUpdate      bool               `json:"auto_update,omitempty"`
	catalogRevision string
}

// CatalogParameter is a non-secret, literal value used only when listing upstream models.
type CatalogParameter struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type storedModelAccess struct {
	ModelAccess
	CatalogRevision string `json:"catalog_revision,omitempty"`
}

type CatalogFilter struct {
	Mode     string   `json:"mode"`
	Selected []string `json:"selected,omitempty"`
	Include  string   `json:"include,omitempty"`
	Exclude  string   `json:"exclude,omitempty"`
}

func (access ModelAccess) AdoptsCatalog() bool {
	return access.CatalogFilter != nil
}

func (access ModelAccess) UpdatesCatalogAutomatically() bool {
	return access.AutoUpdate && access.AdoptsCatalog()
}

// SameCatalogIntent also distinguishes successive adoptions of the same source.
func (access ModelAccess) SameCatalogIntent(other ModelAccess) bool {
	return access.catalogRevision == other.catalogRevision
}

func normalizeModelAccess(access map[NativeInterface]ModelAccess) (map[NativeInterface]ModelAccess, error) {
	if len(access) == 0 {
		return nil, nil
	}
	result := make(map[NativeInterface]ModelAccess, len(access))
	for native, declaration := range access {
		declaration, err := normalizeModelDeclaration(native, declaration)
		if err != nil {
			return nil, err
		}
		result[native] = declaration
	}
	return result, nil
}

func normalizeModelDeclaration(native NativeInterface, declaration ModelAccess) (ModelAccess, error) {
	if len(declaration.ResponseScope) > 128 || !utf8.ValidString(declaration.ResponseScope) || strings.TrimSpace(declaration.ResponseScope) != declaration.ResponseScope || (declaration.ResponseScope != "" && native != NativeOpenAI) {
		return ModelAccess{}, fmt.Errorf("%w: invalid shared Responses scope", ErrInvalidUpstreamCredential)
	}
	if !supportsNativeInterface(native) {
		return ModelAccess{}, fmt.Errorf("%w: invalid model access declaration", ErrInvalidUpstreamCredential)
	}
	if err := validateCatalogParameters("model_access."+string(native)+".", declaration.CatalogHeaders, declaration.CatalogQuery); err != nil {
		return ModelAccess{}, err
	}
	// Empty optional lists are omitted in storage and read back as nil.
	declaration.CatalogHeaders = append([]CatalogParameter(nil), declaration.CatalogHeaders...)
	declaration.CatalogQuery = append([]CatalogParameter(nil), declaration.CatalogQuery...)
	if (!declaration.AdoptsCatalog() && (declaration.AutoUpdate || len(declaration.CatalogExclude) != 0)) ||
		(declaration.CatalogPath != "" && !validUpstreamEndpointPath(declaration.CatalogPath, false)) {
		return ModelAccess{}, fmt.Errorf("%w: invalid model source policy", ErrInvalidUpstreamCredential)
	}
	for _, list := range []*[]string{&declaration.Models, &declaration.CatalogExclude} {
		models, err := normalizeModels(*list)
		if err != nil {
			return ModelAccess{}, err
		}
		*list = models
	}
	if len(declaration.Models) == 0 {
		declaration.Models = []string{}
	}
	if len(declaration.CatalogExclude) == 0 {
		declaration.CatalogExclude = nil
	}
	if declaration.CatalogFilter != nil {
		filter := *declaration.CatalogFilter
		selected, err := normalizeModels(filter.Selected)
		if err != nil {
			return ModelAccess{}, err
		}
		if len(selected) == 0 {
			selected = nil
		}
		filter.Selected = selected
		if _, _, err := filter.compile(); err != nil {
			return ModelAccess{}, err
		}
		declaration.CatalogFilter = &filter
	}
	return declaration, nil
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

func (filter *CatalogFilter) compile() (include, exclude *regexp.Regexp, err error) {
	if filter == nil {
		return nil, nil, nil
	}
	switch filter.Mode {
	case "all", "selected":
		if filter.Include == "" && filter.Exclude == "" && (filter.Mode == "selected" || len(filter.Selected) == 0) {
			return nil, nil, nil
		}
	case "regex":
		if len(filter.Selected) != 0 {
			break
		}
		if filter.Include != "" {
			include, err = regexp.Compile(filter.Include)
			if err != nil {
				return nil, nil, fmt.Errorf("%w: invalid include expression: %v", ErrInvalidUpstreamCredential, err)
			}
		}
		if filter.Exclude != "" {
			exclude, err = regexp.Compile(filter.Exclude)
			if err != nil {
				return nil, nil, fmt.Errorf("%w: invalid exclude expression: %v", ErrInvalidUpstreamCredential, err)
			}
		}
		return include, exclude, nil
	}
	return nil, nil, fmt.Errorf("%w: invalid catalog filter declaration", ErrInvalidUpstreamCredential)
}

func (filter *CatalogFilter) matchingModels(snapshot []string) ([]string, error) {
	include, exclude, err := filter.compile()
	if err != nil {
		return nil, err
	}
	if filter == nil || filter.Mode == "all" {
		return snapshot, nil
	}
	matched := []string{}
	if filter.Mode == "selected" {
		for _, model := range snapshot {
			if _, chosen := slices.BinarySearch(filter.Selected, model); chosen {
				matched = append(matched, model)
			}
		}
		return matched, nil
	}
	for _, model := range snapshot {
		if (include != nil && !include.MatchString(model)) || (exclude != nil && exclude.MatchString(model)) {
			continue
		}
		matched = append(matched, model)
	}
	return matched, nil
}

func (access ModelAccess) Effective(snapshot []string) (ModelAccess, error) {
	if !access.AdoptsCatalog() {
		return access, nil
	}
	matched, err := access.catalogModels(snapshot)
	if err != nil {
		return ModelAccess{}, err
	}
	access.Models = access.effectiveModels(matched)
	return access, nil
}

func (access ModelAccess) catalogModels(snapshot []string) ([]string, error) {
	if !access.AdoptsCatalog() {
		return []string{}, nil
	}
	matched, err := access.CatalogFilter.matchingModels(snapshot)
	if err != nil || len(access.CatalogExclude) == 0 {
		return matched, err
	}
	return slices.DeleteFunc(slices.Clone(matched), func(model string) bool {
		_, excluded := slices.BinarySearch(access.CatalogExclude, model)
		return excluded
	}), nil
}

func (access ModelAccess) effectiveModels(matched []string) []string {
	models := make([]string, 0, len(access.Models)+len(matched))
	models = append(models, access.Models...)
	models = append(models, matched...)
	slices.Sort(models)
	return slices.Compact(models)
}

func encodeNormalizedModelAccess(normalized map[NativeInterface]ModelAccess) (map[string]json.RawMessage, error) {
	if len(normalized) == 0 {
		return nil, nil
	}
	result := make(map[string]json.RawMessage, len(normalized))
	for native, declaration := range normalized {
		encoded, err := json.Marshal(storedModelAccess{declaration, declaration.catalogRevision})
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
	var stored map[NativeInterface]storedModelAccess
	reader := json.NewDecoder(bytes.NewReader(encoded))
	reader.DisallowUnknownFields()
	if !utf8.Valid(encoded) || reader.Decode(&stored) != nil {
		return nil, fmt.Errorf("%w: unsupported stored model access", ErrIncompatibleSchema)
	}
	result := make(map[NativeInterface]ModelAccess, len(stored))
	for native, record := range stored {
		record.ModelAccess.catalogRevision = record.CatalogRevision
		result[native] = record.ModelAccess
	}
	result, err := normalizeModelAccess(result)
	if err != nil {
		return nil, fmt.Errorf("%w: unsupported stored model access", ErrIncompatibleSchema)
	}
	return result, nil
}
