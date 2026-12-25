package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

const DefaultSQLitePath = "relay-leaf.db"

var (
	ErrDatabaseMissing      = errors.New("SQLite database file does not exist")
	ErrDatabaseReadOnly     = errors.New("database is open read-only")
	ErrCommitRejected       = errors.New("database rejected commit")
	ErrCommitOutcomeUnknown = errors.New("database commit outcome unknown")
)

type Config struct {
	Engine      string
	SQLitePath  string
	PostgresURL string
	CatalogDir  string
}

type Store struct {
	driver     *entsql.Driver
	readOnly   bool
	sqlitePath string
	compactMu  sync.Mutex
	directory  modelDirectory
	previews   catalogPreviewCache
	obsCountMu sync.Mutex
	obsCount   int
	obsKnown   bool
}

type OpenMode uint8

const (
	ReadOnly OpenMode = iota
	ReadWrite
	ReadWriteCreate
)

// Open opens exactly the configured database. Writable modes verify the
// database state. ReadWriteCreate also permits creating a missing SQLite file.
func Open(ctx context.Context, config Config, mode OpenMode) (*Store, error) {
	var db *sql.DB
	var err error
	var sqlitePath string
	engine := config.Engine
	switch config.Engine {
	case "", "sqlite":
		if config.PostgresURL != "" {
			return nil, errors.New("RELAY_LEAF_POSTGRES_DSN requires the postgres database engine")
		}
		db, sqlitePath, err = openSQLite(config.SQLitePath, mode)
		engine = dialect.SQLite
	case dialect.Postgres:
		if config.SQLitePath != "" {
			return nil, errors.New("RELAY_LEAF_SQLITE_PATH requires the sqlite database engine")
		}
		db, err = openPostgres(config.PostgresURL)
	default:
		return nil, errors.New("invalid database engine; use sqlite or postgres")
	}
	if err != nil {
		return nil, err
	}
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, dbError("connect to database", err)
	}
	store := &Store{driver: entsql.OpenDB(engine, db), readOnly: mode == ReadOnly, sqlitePath: sqlitePath}
	store.directory.dir = config.CatalogDir
	if store.directory.dir == "" {
		store.directory.dir = "relay-leaf.catalog"
		if engine == dialect.SQLite {
			path := config.SQLitePath
			if path == "" {
				path = DefaultSQLitePath
			}
			store.directory.dir = path + ".catalog"
		}
	}
	if !store.readOnly {
		if _, err := store.InitializationStatus(ctx); err != nil {
			_ = store.Close()
			return nil, err
		}
	}
	return store, nil
}

func (s *Store) Close() error {
	return s.driver.Close()
}

// Engine returns the canonical database engine name ("sqlite" or "postgres").
func (s *Store) Engine() string {
	if s != nil && s.driver != nil && s.driver.Dialect() == dialect.Postgres {
		return dialect.Postgres
	}
	return "sqlite"
}

func openSQLite(path string, mode OpenMode) (*sql.DB, string, error) {
	if path == "" {
		path = DefaultSQLitePath
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, "", dbError("resolve SQLite database path", err)
	}
	canonicalPath := path
	info, err := os.Lstat(path)
	if err == nil && info.Mode()&os.ModeSymlink != 0 {
		info, err = os.Stat(path)
		if err != nil {
			return nil, "", dbError("resolve SQLite database link", err)
		}
	}
	switch {
	case err == nil:
		if !info.Mode().IsRegular() {
			return nil, "", errors.New("SQLite database path must be a regular file")
		}
	case errors.Is(err, os.ErrNotExist):
		if mode != ReadWriteCreate {
			return nil, "", ErrDatabaseMissing
		}
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err == nil {
			if err := file.Close(); err != nil {
				return nil, "", dbError("close newly created SQLite file", err)
			}
		} else if errors.Is(err, os.ErrExist) {
			// Another initializer may have created the file after Lstat.
			info, err := os.Stat(path)
			if err != nil || !info.Mode().IsRegular() {
				return nil, "", errors.New("SQLite database path must be a regular file")
			}
		} else {
			return nil, "", dbError("create SQLite database file", err)
		}
	default:
		return nil, "", dbError("inspect SQLite database path", err)
	}
	fileMode := "rw"
	if mode == ReadOnly {
		fileMode = "ro"
	}
	query := url.Values{
		"mode":         {fileMode},
		"_pragma":      {"busy_timeout(10000)", "foreign_keys(ON)", "synchronous(FULL)"},
		"_txlock":      {"immediate"},
		"_timezone":    {"UTC"},
		"_time_format": {"sqlite"},
	}
	path = filepath.ToSlash(path)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	uri := url.URL{Scheme: "file", Path: path, RawQuery: query.Encode()}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil, "", dbError("configure SQLite database", err)
	}
	return db, canonicalPath, nil
}

func openPostgres(dsn string) (*sql.DB, error) {
	uri, err := url.Parse(dsn)
	if err != nil || uri == nil || (uri.Scheme != "postgres" && uri.Scheme != "postgresql") ||
		uri.Hostname() == "" || strings.Contains(uri.Hostname(), ",") || strings.Trim(uri.Path, "/") == "" {
		return nil, errors.New("RELAY_LEAF_POSTGRES_DSN must be a PostgreSQL URL with a single host and database")
	}
	port := 5432
	if uri.Port() != "" {
		port, err = strconv.Atoi(uri.Port())
		if err != nil || port < 1 || port > 65535 {
			return nil, errors.New("invalid PostgreSQL URL port")
		}
	}
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, errors.New("invalid PostgreSQL connection settings")
	}
	if config.Database != strings.TrimPrefix(uri.Path, "/") || config.Host != uri.Hostname() || int(config.Port) != port {
		return nil, errors.New("PostgreSQL connection settings must use the URL host, port, and database")
	}
	for _, fallback := range config.Fallbacks {
		if fallback.Host != config.Host || fallback.Port != config.Port {
			return nil, errors.New("PostgreSQL connection fallbacks must use the URL host and port")
		}
	}
	return stdlib.OpenDB(*config), nil
}

// Driver errors can contain connection credentials, SQL values, or paths.
func dbError(operation string, cause error) error {
	var pg *pgconn.PgError
	var sq *sqlite.Error
	switch {
	case errors.Is(cause, context.DeadlineExceeded):
		return fmt.Errorf("%s: timed out", operation)
	case errors.Is(cause, context.Canceled):
		return fmt.Errorf("%s: canceled", operation)
	case errors.As(cause, &pg):
		return fmt.Errorf("%s: PostgreSQL SQLSTATE %s", operation, pg.Code)
	case errors.As(cause, &sq):
		return fmt.Errorf("%s: SQLite error %d", operation, sq.Code())
	default:
		return errors.New(operation + " failed")
	}
}

func commitError(operation string, cause error) error {
	var pg *pgconn.PgError
	var sq *sqlite.Error
	switch {
	case errors.Is(cause, pgx.ErrTxCommitRollback),
		errors.As(cause, &pg) && strings.HasPrefix(pg.Code, "23"),
		errors.As(cause, &sq) && sq.Code()&0xff == sqlite3.SQLITE_CONSTRAINT:
		return fmt.Errorf("%w: %w", ErrCommitRejected, dbError(operation, cause))
	default:
		return fmt.Errorf("%w: %w", ErrCommitOutcomeUnknown, dbError(operation, cause))
	}
}
