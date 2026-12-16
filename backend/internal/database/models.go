package database

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"relay-leaf/backend/internal/database/ent"
	"relay-leaf/backend/internal/database/ent/modelrule"
	"relay-leaf/backend/internal/database/ent/publicmodel"
)

var (
	ErrModelMissing   = errors.New("public model or rule does not exist")
	ErrModelInvalid   = errors.New("invalid public model or rule")
	ErrModelNameTaken = errors.New("public model request name is already registered")
)

type PublicModel struct {
	ID             int64       `json:"id,string"`
	RequestName    string      `json:"request_name"`
	DisplayName    *string     `json:"display_name"`
	CatalogID      *string     `json:"catalog_id"`
	FollowCatalog  bool        `json:"follow_catalog"`
	CatalogMembers []string    `json:"-"`
	Rules          []ModelRule `json:"rules"`
}

type ModelRule struct {
	ID int64 `json:"id,string,omitempty"`
	ModelMatch
	Enabled bool `json:"enabled"`
}

type ModelMatch struct {
	Mode       string `json:"mode"`
	Pattern    string `json:"pattern"`
	IgnoreCase bool   `json:"ignore_case"`
}

type NewModelRule struct {
	ModelMatch
	Enabled *bool `json:"enabled"`
}

type NewPublicModel struct {
	RequestName   string         `json:"request_name"`
	DisplayName   *string        `json:"display_name"`
	CatalogID     *string        `json:"catalog_id"`
	FollowCatalog bool           `json:"follow_catalog"`
	Rules         []NewModelRule `json:"rules"`
}

type ModelRuleMarks struct {
	Match   EditMark `json:"match"`
	Enabled EditMark `json:"enabled"`
}

type PublicModelMarks struct {
	RequestName   EditMark                 `json:"request_name"`
	DisplayName   EditMark                 `json:"display_name"`
	CatalogID     EditMark                 `json:"catalog_id"`
	FollowCatalog EditMark                 `json:"follow_catalog"`
	Rules         map[int64]ModelRuleMarks `json:"rules"`
}

type ModelEdit struct {
	RequestName   *FieldEdit[string]  `json:"request_name"`
	DisplayName   *FieldEdit[*string] `json:"display_name"`
	CatalogID     *FieldEdit[*string] `json:"catalog_id"`
	FollowCatalog *FieldEdit[bool]    `json:"follow_catalog"`
}

type ModelRuleEdit struct {
	Match   *FieldEdit[ModelMatch] `json:"match"`
	Enabled *FieldEdit[bool]       `json:"enabled"`
}

func (match ModelMatch) Compile() (func(string) bool, error) {
	if match.Pattern == "" || !utf8.ValidString(match.Pattern) || strings.ContainsRune(match.Pattern, 0) {
		return nil, fmt.Errorf("%w: pattern must contain valid text", ErrModelInvalid)
	}
	pattern := match.Pattern
	switch match.Mode {
	case "exact":
		if match.IgnoreCase {
			return func(value string) bool { return strings.EqualFold(value, pattern) }, nil
		}
		return func(value string) bool { return value == pattern }, nil
	case "contains":
		if !match.IgnoreCase {
			return func(value string) bool { return strings.Contains(value, pattern) }, nil
		}
		pattern = regexp.QuoteMeta(pattern)
	case "regex":
	default:
		return nil, fmt.Errorf("%w: unknown match mode", ErrModelInvalid)
	}
	if match.IgnoreCase {
		pattern = "(?i:" + pattern + ")"
	}
	compiled, err := regexp.Compile(pattern)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrModelInvalid, err)
	}
	return compiled.MatchString, nil
}

func validPublicName(name string) bool {
	return name != "" && strings.TrimSpace(name) == name && utf8.ValidString(name) && !strings.ContainsRune(name, 0)
}

func readPublicModels(ctx context.Context, tx transaction) ([]PublicModel, error) {
	models, err := tx.PublicModel.Query().Order(publicmodel.ByID()).All(ctx)
	if err != nil {
		return nil, dbError("read public models", err)
	}
	rules, err := tx.ModelRule.Query().Order(modelrule.ByID()).All(ctx)
	if err != nil {
		return nil, dbError("read public model rules", err)
	}
	byModel := make(map[int64][]ModelRule)
	for _, rule := range rules {
		byModel[rule.PublicModelID] = append(byModel[rule.PublicModelID], modelRuleView(rule))
	}
	result := make([]PublicModel, 0, len(models))
	for _, model := range models {
		result = append(result, modelView(model, byModel[model.ID]))
	}
	return result, nil
}

func modelView(model *ent.PublicModel, rules []ModelRule) PublicModel {
	if rules == nil {
		rules = []ModelRule{}
	}
	return PublicModel{ID: model.ID, RequestName: model.RequestName, DisplayName: model.DisplayName, CatalogID: model.CatalogID,
		FollowCatalog: model.FollowCatalog, CatalogMembers: model.CatalogMembers, Rules: rules}
}

func modelRuleView(rule *ent.ModelRule) ModelRule {
	return ModelRule{ID: rule.ID, Enabled: rule.Enabled, ModelMatch: ModelMatch{Mode: string(rule.Mode), Pattern: rule.Pattern, IgnoreCase: rule.IgnoreCase}}
}

func (s *Store) PublicModels(ctx context.Context) ([]PublicModel, error) {
	var models []PublicModel
	err := s.readConfig(ctx, func(tx transaction) error {
		var err error
		models, err = readPublicModels(ctx, tx)
		return err
	})
	return models, err
}

func (s *Store) PublicModel(ctx context.Context, id int64) (PublicModel, PublicModelMarks, error) {
	var item PublicModel
	err := s.readConfig(ctx, func(tx transaction) error {
		row, err := tx.PublicModel.Get(ctx, id)
		if ent.IsNotFound(err) {
			return ErrModelMissing
		}
		if err != nil {
			return dbError("read public model", err)
		}
		rules, err := tx.ModelRule.Query().Where(modelrule.PublicModelIDEQ(id)).Order(modelrule.ByID()).All(ctx)
		if err != nil {
			return dbError("read public model rules", err)
		}
		views := make([]ModelRule, 0, len(rules))
		for _, rule := range rules {
			views = append(views, modelRuleView(rule))
		}
		item = modelView(row, views)
		return nil
	})
	if err != nil {
		return PublicModel{}, PublicModelMarks{}, err
	}
	marks := PublicModelMarks{
		RequestName:   editSigningKey.mark("model", id, "request_name", item.RequestName),
		DisplayName:   editSigningKey.mark("model", id, "display_name", item.DisplayName),
		CatalogID:     editSigningKey.mark("model", id, "catalog_id", item.CatalogID),
		FollowCatalog: editSigningKey.mark("model", id, "follow_catalog", item.FollowCatalog),
		Rules:         make(map[int64]ModelRuleMarks, len(item.Rules)),
	}
	for _, rule := range item.Rules {
		marks.Rules[rule.ID] = ModelRuleMarks{Match: editSigningKey.mark("model-rule", rule.ID, "match", rule.ModelMatch),
			Enabled: editSigningKey.mark("model-rule", rule.ID, "enabled", rule.Enabled)}
	}
	return item, marks, nil
}

func validateModelDetails(name string, display, catalog *string, follow bool) error {
	if !validPublicName(name) || !validDisplayName(display) || (catalog != nil && !validPublicName(*catalog)) || (follow && catalog == nil) {
		return ErrModelInvalid
	}
	return nil
}

func (s *Store) CreatePublicModel(ctx context.Context, input NewPublicModel) (int64, error) {
	if err := validateModelDetails(input.RequestName, input.DisplayName, input.CatalogID, input.FollowCatalog); err != nil {
		return 0, err
	}
	var id int64
	err := s.maintainConfig(ctx, "commit public model creation", []string{publicmodel.Table, modelrule.Table}, func(tx transaction) error {
		create := tx.PublicModel.Create().SetRequestName(input.RequestName).SetNillableDisplayName(input.DisplayName).
			SetNillableCatalogID(input.CatalogID).SetFollowCatalog(input.FollowCatalog)
		if input.FollowCatalog {
			members, err := s.currentCatalogMembers(ctx, tx, input.CatalogID)
			if err != nil {
				return err
			}
			if members != nil {
				create.SetCatalogMembers(members)
			}
		}
		row, err := create.Save(ctx)
		if ent.IsConstraintError(err) {
			return ErrModelNameTaken
		}
		if err != nil {
			return dbError("save public model", err)
		}
		id = row.ID
		for _, rule := range input.Rules {
			if _, err := createRule(ctx, tx, id, rule); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

func (s *Store) UpdatePublicModel(ctx context.Context, id int64, edit ModelEdit) error {
	return s.maintainConfig(ctx, "commit public model edit", []string{publicmodel.Table}, func(tx transaction) error {
		current, err := tx.PublicModel.Get(ctx, id)
		if ent.IsNotFound(err) {
			return ErrModelMissing
		}
		if err != nil {
			return dbError("read current public model", err)
		}
		name, err := modelValue(current.RequestName, edit.RequestName, id, "request_name")
		if err != nil {
			return err
		}
		display, err := modelValue(current.DisplayName, edit.DisplayName, id, "display_name")
		if err != nil {
			return err
		}
		catalog, err := modelValue(current.CatalogID, edit.CatalogID, id, "catalog_id")
		if err != nil {
			return err
		}
		follow, err := modelValue(current.FollowCatalog, edit.FollowCatalog, id, "follow_catalog")
		if err != nil {
			return err
		}
		update := tx.PublicModel.UpdateOneID(id).SetRequestName(name)
		if display == nil {
			update.ClearDisplayName()
		} else {
			update.SetDisplayName(*display)
		}
		changedCatalog := !sameString(current.CatalogID, catalog)
		if changedCatalog && current.FollowCatalog && catalog != nil && edit.FollowCatalog == nil {
			return fmt.Errorf("%w: specify whether to follow the new catalog baseline", ErrModelInvalid)
		}
		if catalog == nil {
			if changedCatalog {
				follow = false
			}
			update.ClearCatalogID()
		} else {
			update.SetCatalogID(*catalog)
		}
		if err := validateModelDetails(name, display, catalog, follow); err != nil {
			return err
		}
		if changedCatalog || !follow {
			update.ClearCatalogMembers()
		}
		if follow && (changedCatalog || !current.FollowCatalog) {
			members, err := s.currentCatalogMembers(ctx, tx, catalog)
			if err != nil {
				return err
			}
			if members != nil {
				update.SetCatalogMembers(members)
			}
		}
		if err := update.SetFollowCatalog(follow).Exec(ctx); err != nil {
			if ent.IsConstraintError(err) {
				return ErrModelNameTaken
			}
			return dbError("save public model", err)
		}
		return nil
	})
}

func (s *Store) DeletePublicModel(ctx context.Context, id int64) error {
	return s.maintainConfig(ctx, "commit public model deletion", []string{publicmodel.Table, modelrule.Table}, func(tx transaction) error {
		present, err := tx.PublicModel.Query().Where(publicmodel.IDEQ(id)).Exist(ctx)
		if err != nil {
			return dbError("check public model", err)
		}
		if !present {
			return ErrModelMissing
		}
		if _, err := tx.ModelRule.Delete().Where(modelrule.PublicModelIDEQ(id)).Exec(ctx); err != nil {
			return dbError("delete public model rules", err)
		}
		if err := tx.PublicModel.DeleteOneID(id).Exec(ctx); ent.IsNotFound(err) {
			return ErrModelMissing
		} else if err != nil {
			return dbError("delete public model", err)
		}
		return nil
	})
}

func sameString(a, b *string) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && *a == *b)
}

func modelValue[T any](old T, edit *FieldEdit[T], id int64, field string) (T, error) {
	if edit == nil {
		return old, nil
	}
	if err := checkEdit(edit, "model", id, field, old); err != nil {
		return old, err
	}
	return edit.Value, nil
}

func createRule(ctx context.Context, tx transaction, modelID int64, rule NewModelRule) (int64, error) {
	if _, err := rule.ModelMatch.Compile(); err != nil {
		return 0, err
	}
	row, err := tx.ModelRule.Create().SetPublicModelID(modelID).SetMode(modelrule.Mode(rule.Mode)).SetPattern(rule.Pattern).
		SetIgnoreCase(rule.IgnoreCase).SetNillableEnabled(rule.Enabled).Save(ctx)
	if err != nil {
		return 0, dbError("save model rule", err)
	}
	return row.ID, nil
}

func (s *Store) AddModelRule(ctx context.Context, modelID int64, rule NewModelRule) (int64, error) {
	var id int64
	err := s.maintainConfig(ctx, "commit public model rule creation", []string{publicmodel.Table, modelrule.Table}, func(tx transaction) error {
		present, err := tx.PublicModel.Query().Where(publicmodel.IDEQ(modelID)).Exist(ctx)
		if err != nil {
			return dbError("check rule's public model", err)
		}
		if !present {
			return ErrModelMissing
		}
		id, err = createRule(ctx, tx, modelID, rule)
		return err
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

func (s *Store) EditModelRule(ctx context.Context, modelID, id int64, edit *ModelRuleEdit) error {
	return s.maintainConfig(ctx, "commit model rule maintenance", []string{modelrule.Table}, func(tx transaction) error {
		row, err := tx.ModelRule.Get(ctx, id)
		if ent.IsNotFound(err) || (err == nil && row.PublicModelID != modelID) {
			return ErrModelMissing
		}
		if err != nil {
			return dbError("read model rule", err)
		}
		if edit == nil {
			if err := tx.ModelRule.DeleteOneID(id).Exec(ctx); err != nil {
				return dbError("delete model rule", err)
			}
			return nil
		}
		current := modelRuleView(row)
		if err := checkEdit(edit.Match, "model-rule", id, "match", current.ModelMatch); err != nil {
			return err
		}
		if err := checkEdit(edit.Enabled, "model-rule", id, "enabled", current.Enabled); err != nil {
			return err
		}
		update := tx.ModelRule.UpdateOneID(id)
		if edit.Match != nil {
			match := edit.Match.Value
			if _, err := match.Compile(); err != nil {
				return err
			}
			update.SetMode(modelrule.Mode(match.Mode)).SetPattern(match.Pattern).SetIgnoreCase(match.IgnoreCase)
		}
		if edit.Enabled != nil {
			update.SetEnabled(edit.Enabled.Value)
		}
		if err := update.Exec(ctx); err != nil {
			return dbError("save model rule", err)
		}
		return nil
	})
}
