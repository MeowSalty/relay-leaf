package database

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"entgo.io/ent/dialect"
)

var ErrEditBaseline = errors.New("edit baseline does not match or has expired; read the current values and resubmit")

// EditMark identifies the current source content of one field in this process.
type EditMark string

// FieldEdit requests a new value conditional on the mark from a prior read.
// An absent *FieldEdit leaves the field alone.
type FieldEdit[T any] struct {
	Baseline EditMark `json:"baseline"`
	Value    T        `json:"value"`
}

var editSigningKey = newEditSigningKey()

type editSigningKeyValue [32]byte

func newEditSigningKey() (key editSigningKeyValue) {
	rand.Read(key[:])
	return key
}

func (key editSigningKeyValue) mark(object string, id int64, field string, value any) EditMark {
	message, err := json.Marshal([]any{object, id, field, value})
	if err != nil {
		// Only types defined by the Store's edit fields are signed.
		panic(err)
	}
	mac := hmac.New(sha256.New, key[:])
	mac.Write(message)
	return EditMark(base64.RawURLEncoding.EncodeToString(mac.Sum(nil)))
}

func sameEditMark(baseline, current EditMark) bool {
	return hmac.Equal([]byte(baseline), []byte(current))
}

func checkEdit[T any](edit *FieldEdit[T], object string, id int64, field string, current T) error {
	if edit != nil && !sameEditMark(edit.Baseline, editSigningKey.mark(object, id, field, current)) {
		return ErrEditBaseline
	}
	return nil
}

func configuredValue[T any](value T, present bool) *T {
	if !present {
		return nil
	}
	return &value
}

func normalizeEditedLabels(values []string, invalid error) ([]string, error) {
	if values == nil {
		return nil, fmt.Errorf("%w: labels cannot be null", invalid)
	}
	labels, err := normalizeTargetLabels(values)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid labels", invalid)
	}
	return labels, nil
}

func (s *Store) readConfig(ctx context.Context, action func(transaction) error) error {
	return s.transact(ctx, sql.TxOptions{ReadOnly: true}, "", func(tx transaction) error {
		if err := requireInitialized(ctx, tx); err != nil {
			return err
		}
		return action(tx)
	})
}

func (s *Store) maintainConfig(ctx context.Context, commit string, tables []string, action func(transaction) error) error {
	return s.transact(ctx, sql.TxOptions{}, commit, func(tx transaction) error {
		if err := requireInitialized(ctx, tx); err != nil {
			return err
		}
		if err := lockConfigTables(ctx, tx, tables); err != nil {
			return err
		}
		return action(tx)
	})
}

func requireInitialized(ctx context.Context, tx transaction) error {
	state, err := readInitializationState(ctx, tx)
	if err != nil {
		return err
	}
	if state == Uninitialized {
		return ErrDatabaseUninitialized
	}
	return nil
}

// SQLite begins write transactions with IMMEDIATE. PostgreSQL's existing
// advisory lock covers Store callers. These table locks also keep direct SQL
// writes from intervening between a current read and its dependent mutation.
// Each caller supplies only generated table names.
func lockConfigTables(ctx context.Context, tx transaction, tables []string) error {
	if tx.Dialect() != dialect.Postgres {
		return nil
	}
	tables = slices.Clone(tables)
	slices.Sort(tables)
	tables = slices.Compact(tables)
	for i, table := range tables {
		tables[i] = "public." + table
	}
	query := "LOCK TABLE " + strings.Join(tables, ", ") + " IN SHARE ROW EXCLUSIVE MODE"
	if err := tx.Exec(ctx, query, []any{}, nil); err != nil {
		return dbError("lock configuration dependencies", err)
	}
	return nil
}
