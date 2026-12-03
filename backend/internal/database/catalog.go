package database

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"relay-leaf/backend/internal/catalog"
	"relay-leaf/backend/internal/database/ent"
	"relay-leaf/backend/internal/database/ent/directorysnapshot"
	"relay-leaf/backend/internal/database/ent/publicmodel"
	"relay-leaf/backend/internal/database/ent/upstreamcredential"
	"slices"
)

const modelsDev = "models.dev"

var ErrCatalogChanged = errors.New("model catalog source changed during refresh")

func currentCatalogMembers(ctx context.Context, tx transaction, id *string) ([]string, error) {
	if id == nil {
		return nil, nil
	}
	row, err := tx.DirectorySnapshot.Get(ctx, modelsDev)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, dbError("read model directory for adoption", err)
	}
	snapshot, err := catalog.ParseModelsDev(row.Payload)
	if err != nil {
		return nil, err
	}
	members, _ := snapshot.Members(*id)
	return members, nil
}

func (s *Store) Catalog(ctx context.Context) (catalog.Snapshot, error) {
	var result catalog.Snapshot
	err := s.readConfig(ctx, func(tx transaction) error {
		row, err := tx.DirectorySnapshot.Get(ctx, modelsDev)
		if ent.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return dbError("read model directory", err)
		}
		result, err = catalog.ParseModelsDev(row.Payload)
		result.FetchedAt = row.FetchedAt
		return err
	})
	return result, err
}

func (s *Store) SaveCatalog(ctx context.Context, snapshot catalog.Snapshot) error {
	return s.maintainConfig(ctx, "commit model directory and adopted members", []string{directorysnapshot.Table, publicmodel.Table}, func(tx transaction) error {
		previous, err := tx.DirectorySnapshot.Get(ctx, modelsDev)
		switch {
		case ent.IsNotFound(err):
			if err := tx.DirectorySnapshot.Create().SetID(modelsDev).SetFetchedAt(snapshot.FetchedAt).SetPayload(snapshot.Raw).Exec(ctx); err != nil {
				return dbError("save model directory", err)
			}
		case err != nil:
			return dbError("read previous model directory", err)
		case !snapshot.FetchedAt.After(previous.FetchedAt):
			return ErrCatalogChanged
		default:
			if err := tx.DirectorySnapshot.UpdateOneID(modelsDev).SetFetchedAt(snapshot.FetchedAt).SetPayload(snapshot.Raw).Exec(ctx); err != nil {
				return dbError("save refreshed directory", err)
			}
		}
		models, err := tx.PublicModel.Query().Where(publicmodel.FollowCatalogEQ(true)).All(ctx)
		if err != nil {
			return dbError("find directory-following models", err)
		}
		for _, model := range models {
			if model.CatalogID == nil {
				continue
			}
			members, found := snapshot.Members(*model.CatalogID)
			if !found {
				continue
			}
			if err := tx.PublicModel.UpdateOneID(model.ID).SetCatalogMembers(members).Exec(ctx); err != nil {
				return dbError("save adopted directory members", err)
			}
		}
		return nil
	})
}

type UpstreamCatalogSource struct {
	ID             int64
	Native         NativeInterface
	BaseURL        string
	Material       string
	Authentication UpstreamAuth
	Declaration    ModelAccess
}

func readUpstreamCatalogSource(ctx context.Context, tx transaction, id int64, native NativeInterface) (UpstreamCatalogSource, error) {
	var material string
	credential, err := readUpstreamCredential(ctx, tx, id, &material)
	if err != nil {
		return UpstreamCatalogSource{}, err
	}
	upstream, err := readUpstream(ctx, tx, credential.UpstreamID)
	if err != nil {
		return UpstreamCatalogSource{}, err
	}
	connection, connected := upstream.Connections[native]
	auth, authenticated := credential.Authentication[native]
	if !upstream.Enabled || !credential.Enabled || !connected || !authenticated {
		return UpstreamCatalogSource{}, ErrInvalidUpstreamCredential
	}
	return UpstreamCatalogSource{ID: id, Native: native, BaseURL: connection.BaseURL, Material: material,
		Authentication: auth, Declaration: credential.ModelAccess[native]}, nil
}

func (s *Store) UpstreamCatalogSource(ctx context.Context, id int64, native NativeInterface) (UpstreamCatalogSource, error) {
	var source UpstreamCatalogSource
	err := s.readConfig(ctx, func(tx transaction) error {
		var err error
		source, err = readUpstreamCatalogSource(ctx, tx, id, native)
		return err
	})
	return source, err
}

func (s *Store) SaveUpstreamCatalog(ctx context.Context, source UpstreamCatalogSource, models []string) error {
	models, err := normalizeModels(models)
	if err != nil {
		return err
	}
	return s.maintainConfig(ctx, "commit upstream directory snapshot", []string{upstreamcredential.Table}, func(tx transaction) error {
		current, err := readUpstreamCatalogSource(ctx, tx, source.ID, source.Native)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(current, source) || (current.Declaration.Source != "follow" && current.Declaration.Source != "augment") {
			return ErrCatalogChanged
		}
		row, err := tx.UpstreamCredential.Get(ctx, source.ID)
		if err != nil {
			return dbError("read upstream directory snapshots", err)
		}
		if row.ModelSnapshot == nil {
			row.ModelSnapshot = make(map[string][]string)
		}
		if models == nil {
			models = []string{}
		}
		row.ModelSnapshot[string(source.Native)] = models
		if err := tx.UpstreamCredential.UpdateOneID(row.ID).SetModelSnapshot(row.ModelSnapshot).Exec(ctx); err != nil {
			return dbError("save upstream directory snapshot", err)
		}
		return nil
	})
}

// CatalogCandidate is a directory wire ID with exact current range matches.
// Matching is discovery evidence, not a promise that an upstream call succeeds.
type CatalogCandidate struct {
	WireID  string         `json:"wire_id"`
	Matches []CatalogMatch `json:"matches"`
}
type CatalogMatch struct {
	CredentialID int64           `json:"credential_id,string"`
	UpstreamID   int64           `json:"upstream_id,string"`
	Native       NativeInterface `json:"native_interface"`
}

func (s *Store) CatalogCandidates(ctx context.Context, members []string) ([]CatalogCandidate, error) {
	result := make([]CatalogCandidate, 0, len(members))
	err := s.readConfig(ctx, func(tx transaction) error {
		rows, err := tx.UpstreamCredential.Query().All(ctx)
		if err != nil {
			return dbError("read credential catalog ranges", err)
		}
		for _, member := range members {
			candidate := CatalogCandidate{WireID: member, Matches: []CatalogMatch{}}
			for _, row := range rows {
				encoded, err := json.Marshal(row.ModelAccess)
				if err != nil {
					return err
				}
				access, err := decodeModelAccess(encoded)
				if err != nil {
					return err
				}
				for _, native := range nativeInterfaces {
					declaration, found := access[native]
					if found && slices.Contains(declaration.Effective(row.ModelSnapshot[string(native)]).Models, member) {
						candidate.Matches = append(candidate.Matches, CatalogMatch{CredentialID: row.ID, UpstreamID: row.UpstreamID, Native: native})
					}
				}
			}
			result = append(result, candidate)
		}
		return nil
	})
	return result, err
}
