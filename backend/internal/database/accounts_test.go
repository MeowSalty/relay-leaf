package database

import (
	"errors"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
	"testing"
	"time"
)

func TestAdminRecoveryDeliveryOrder(t *testing.T) {
	testMaintenanceDatabases(t, func(t *testing.T, config Config) {
		ctx := t.Context()
		primary := openTestStore(t, ctx, config, ReadWriteCreate)
		if err := primary.Initialize(ctx, "fixture", []byte("original fixture password")); err != nil {
			t.Fatal(err)
		}
		if primary.driver.Dialect() == "sqlite" {
			if _, err := primary.driver.DB().ExecContext(ctx, "PRAGMA journal_mode = WAL"); err != nil {
				t.Fatal(err)
			}
		}
		secondary := openTestStore(t, ctx, config, ReadWrite)
		_, auth, err := primary.AuthenticateAdmin(ctx, "fixture", []byte("original fixture password"), time.Now().Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		entered := make(chan struct{})
		release := make(chan struct{})
		delivered := make(chan error, 1)
		go func() {
			delivered <- primary.DeliverAdmin(ctx, auth, func(AdminAccount) error {
				close(entered)
				<-release
				return nil
			})
		}()
		select {
		case <-entered:
		case err := <-delivered:
			t.Fatalf("delivery failed before boundary: %v", err)
		}
		probeErr := checkRecoveryBlocked(t, secondary)
		close(release)
		if err := <-delivered; err != nil {
			t.Fatal(err)
		}
		if probeErr != nil {
			t.Fatal(probeErr)
		}
		if err := secondary.RecoverAdmin(ctx, "fixture", []byte("replacement fixture password"), false); err != nil {
			t.Fatal(err)
		}
		if err := primary.DeliverAdmin(ctx, auth, func(AdminAccount) error {
			t.Error("old administrator session entered delivery")
			return nil
		}); !errors.Is(err, ErrAdminAuthentication) {
			t.Fatalf("old session result = %v", err)
		}
	})
}

func checkRecoveryBlocked(t *testing.T, store *Store) error {
	ctx := t.Context()
	connection, err := store.driver.DB().Conn(ctx)
	if err != nil {
		return err
	}
	defer connection.Close()
	if store.driver.Dialect() == "postgres" {
		var got bool
		if err := connection.QueryRowContext(ctx, "SELECT pg_catalog.pg_try_advisory_xact_lock(1818583398, 1)").Scan(&got); err != nil {
			return err
		}
		if got {
			return errors.New("recovery lock was available during authorized response start")
		}
		return nil
	}
	if _, err := connection.ExecContext(ctx, "PRAGMA busy_timeout = 0"); err != nil {
		return err
	}
	defer connection.ExecContext(ctx, "PRAGMA busy_timeout = 10000")
	if _, err := connection.ExecContext(ctx, "BEGIN IMMEDIATE"); err == nil {
		_, _ = connection.ExecContext(ctx, "ROLLBACK")
		return errors.New("SQLite writer acquired authorization lock during response start")
	} else {
		var busy *sqlite.Error
		if !errors.As(err, &busy) || busy.Code()&0xff != sqlite3.SQLITE_BUSY {
			return err
		}
	}
	return nil
}
