package database

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"relay-leaf/backend/internal/database/ent"
	"relay-leaf/backend/internal/database/ent/responsebinding"
)

var ErrResponseCapacity = errors.New("Responses binding capacity exhausted")
var ErrResponseAmbiguous = errors.New("Responses binding conflicts with a previous source")

const invalidResponseSource = "!invalid"
const invalidResponsePrefix = invalidResponseSource + ":"

const maxResponseBindings = 100_000

type ResponseBinding struct {
	UpstreamID, CredentialID int64
	Source                   string
	ExpiresAt                time.Time
	Invalid                  bool
}

func (binding ResponseBinding) SameAccess(other ResponseBinding) bool {
	return binding.Access() == other.Access()
}

type ResponseAccess struct {
	UpstreamID, CredentialID int64
	Source                   string
}

func (binding ResponseBinding) Access() ResponseAccess {
	return ResponseAccess{binding.UpstreamID, binding.CredentialID, binding.Source}
}

func readResponseBindings(ctx context.Context, tx transaction, callerID int64, responseID string, now time.Time) ([]ResponseBinding, error) {
	query := tx.ResponseBinding.Query().Where(responsebinding.CallerIDEQ(callerID), responsebinding.ResponseIDEQ(responseID))
	if tx.Dialect() != dialect.SQLite {
		query.Where(responsebinding.ExpiresAtGT(now.UTC()))
	}
	rows, err := query.All(ctx)
	if err != nil {
		return nil, dbError("read Responses continuation binding", err)
	}
	var result []ResponseBinding
	for _, row := range rows {
		if !row.ExpiresAt.After(now) {
			continue
		}
		if row.Source == invalidResponseSource {
			// The prior format recorded no source fingerprint.
			return nil, ErrResponseAmbiguous
		}
		source, invalid := strings.CutPrefix(row.Source, invalidResponsePrefix)
		result = append(result, ResponseBinding{UpstreamID: row.UpstreamID, CredentialID: row.CredentialID, Source: source, ExpiresAt: row.ExpiresAt, Invalid: invalid})
	}
	return result, nil
}

func removeExpiredResponseBindings(ctx context.Context, tx transaction, now time.Time) error {
	remove := tx.ResponseBinding.Delete()
	if tx.Dialect() == dialect.SQLite {
		// SQLite's driver stored old bindings with local zone offsets and names.
		// Convert the datetime plus its numeric offset to a SQLite time value.
		// Allow for SQLite's fractional precision when reclaiming expired rows.
		remove.Where(func(s *entsql.Selector) {
			column := s.C(responsebinding.FieldExpiresAt)
			zone := fmt.Sprintf("(instr(substr(%s, 12), ' ') + 11)", column)
			datetime := fmt.Sprintf("substr(%[1]s, 1, %[2]s - 1) || substr(%[1]s, %[2]s + 1, 3) || ':' || substr(%[1]s, %[2]s + 4, 2)", column, zone)
			s.Where(entsql.ExprP("julianday("+datetime+") < julianday(?)", now.Add(-time.Millisecond).UTC().Format(time.RFC3339Nano)))
		})
	} else {
		remove.Where(responsebinding.ExpiresAtLTE(now))
	}
	_, err := remove.Exec(ctx)
	if err != nil {
		return dbError("reclaim expired response bindings", err)
	}
	return nil
}

func (s *Store) ResponseBindings(ctx context.Context, callerID int64, responseID string, now time.Time) ([]ResponseBinding, error) {
	var result []ResponseBinding
	err := s.readConfig(ctx, func(tx transaction) error {
		var err error
		result, err = readResponseBindings(ctx, tx, callerID, responseID, now)
		return err
	})
	return result, err
}

func (s *Store) InvalidateResponse(ctx context.Context, callerID int64, responseID string, binding ResponseBinding) error {
	return s.maintainConfig(ctx, "invalidate conflicting response binding", []string{responsebinding.Table}, func(tx transaction) error {
		current, err := tx.ResponseBinding.Query().Where(responsebinding.CallerIDEQ(callerID), responsebinding.ResponseIDEQ(responseID),
			responsebinding.UpstreamIDEQ(binding.UpstreamID), responsebinding.CredentialIDEQ(binding.CredentialID), responsebinding.SourceEQ(binding.Source)).Only(ctx)
		if ent.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return dbError("invalidate conflicting response binding", err)
		}
		if !current.ExpiresAt.Equal(binding.ExpiresAt) || !current.ExpiresAt.After(time.Now()) {
			return nil
		}
		if err := tx.ResponseBinding.DeleteOneID(current.ID).Exec(ctx); err != nil {
			return dbError("retire conflicting response binding", err)
		}
		if err := tx.ResponseBinding.Create().SetCallerID(callerID).SetResponseID(responseID).SetSource(invalidResponsePrefix + binding.Source).
			SetUpstreamID(binding.UpstreamID).SetCredentialID(binding.CredentialID).SetExpiresAt(current.ExpiresAt).Exec(ctx); err != nil {
			return dbError("record conflicting response binding", err)
		}
		return nil
	})
}

func (s *Store) RememberResponse(ctx context.Context, callerID int64, responseID string, binding ResponseBinding, expiresAt time.Time) error {
	_, err := s.EstablishResponse(ctx, callerID, responseID, binding, expiresAt, nil)
	return err
}

// EstablishResponse atomically checks whether the returned ID can identify the selected
// source among the request's candidate access scopes, and saves its durable evidence.
// A nil candidates map is for storing evidence without a delivery decision.
func (s *Store) EstablishResponse(ctx context.Context, callerID int64, responseID string, binding ResponseBinding, expiresAt time.Time, candidates map[ResponseAccess]bool) ([]ResponseBinding, error) {
	var bindings []ResponseBinding
	err := s.maintainConfig(ctx, "persist Responses continuation binding", []string{responsebinding.Table}, func(tx transaction) error {
		now := time.Now().UTC()
		if !expiresAt.After(now) || (candidates != nil && !candidates[binding.Access()]) {
			return ErrResponseAmbiguous
		}
		rows, err := readResponseBindings(ctx, tx, callerID, responseID, now)
		if err != nil {
			return err
		}
		found := false
		for _, row := range rows {
			if row.SameAccess(binding) {
				if row.Invalid {
					return ErrResponseAmbiguous
				}
				found = true
			} else if candidates[row.Access()] {
				return ErrResponseAmbiguous
			}
		}
		if found {
			bindings = rows
			return nil
		}
		// No live lease for this source remains. Reclaim its previous row before
		// inserting so even an expiry at the current SQLite millisecond can rebind.
		if _, err := tx.ResponseBinding.Delete().Where(responsebinding.CallerIDEQ(callerID), responsebinding.ResponseIDEQ(responseID),
			responsebinding.UpstreamIDEQ(binding.UpstreamID), responsebinding.CredentialIDEQ(binding.CredentialID),
			responsebinding.SourceIn(binding.Source, invalidResponsePrefix+binding.Source)).Exec(ctx); err != nil {
			return dbError("reclaim expired response source", err)
		}
		settings, err := readSystemSettings(ctx, tx)
		if err != nil {
			return err
		}
		maxEntries := settings.Lifetimes.ResponseBindingMaxEntries
		if maxEntries <= 0 {
			maxEntries = maxResponseBindings
		}
		count, err := tx.ResponseBinding.Query().Count(ctx)
		if err != nil {
			return dbError("check Responses binding capacity", err)
		}
		if count >= maxEntries {
			if err := removeExpiredResponseBindings(ctx, tx, now); err != nil {
				return err
			}
			count, err = tx.ResponseBinding.Query().Count(ctx)
			if err != nil {
				return dbError("check Responses binding capacity", err)
			}
			if count >= maxEntries {
				return ErrResponseCapacity
			}
		}
		created, err := tx.ResponseBinding.Create().SetCallerID(callerID).SetResponseID(responseID).SetSource(binding.Source).
			SetUpstreamID(binding.UpstreamID).SetCredentialID(binding.CredentialID).SetExpiresAt(expiresAt.UTC()).Save(ctx)
		if err != nil {
			return dbError("save Responses continuation binding", err)
		}
		// Read the stored timestamp because PostgreSQL persists microsecond precision.
		created, err = tx.ResponseBinding.Get(ctx, created.ID)
		if err != nil {
			return dbError("read persisted Responses continuation binding", err)
		}
		binding.ExpiresAt = created.ExpiresAt
		bindings = append(rows, binding)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return bindings, nil
}
