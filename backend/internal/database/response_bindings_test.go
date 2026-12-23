package database

import (
	"errors"
	"testing"
	"time"

	"relay-leaf/backend/internal/database/ent/responsebinding"
)

func TestResponseBindingSources(t *testing.T) {
	testMaintenanceDatabases(t, func(t *testing.T, config Config) {
		ctx, store := maintenanceStore(t, config)
		const caller = 17
		const ref = "duplicate-id"
		now := time.Now().UTC().Truncate(time.Microsecond)
		expiry := now.Add(time.Hour)
		first := ResponseBinding{UpstreamID: 2, CredentialID: 5, Source: "project-a"}
		second := ResponseBinding{UpstreamID: 2, CredentialID: 5, Source: "project-b"}
		both := map[ResponseAccess]bool{first.Access(): true, second.Access(): true}
		if _, err := store.EstablishResponse(ctx, caller, ref, first, expiry, both); err != nil {
			t.Fatal(err)
		}
		if _, err := store.EstablishResponse(ctx, caller, ref, second, expiry, both); !errors.Is(err, ErrResponseAmbiguous) {
			t.Fatalf("indistinguishable second delivery: %v", err)
		}
		if records, err := store.ResponseBindings(ctx, caller, ref, now); err != nil || len(records) != 1 {
			t.Fatalf("refused delivery changed the first binding: %+v %v", records, err)
		}
		secondOnly := map[ResponseAccess]bool{second.Access(): true}
		if _, err := store.EstablishResponse(ctx, caller, ref, second, expiry, secondOnly); err != nil {
			t.Fatal(err)
		}
		reader := openTestStore(t, ctx, config, ReadWrite)
		if records, err := reader.ResponseBindings(ctx, caller+1, ref, now); err != nil || len(records) != 0 {
			t.Fatalf("another caller inherited evidence: %+v %v", records, err)
		}
		load := func() map[ResponseAccess]ResponseBinding {
			t.Helper()
			records, err := reader.ResponseBindings(ctx, caller, ref, now)
			if err != nil || len(records) != 2 {
				t.Fatalf("durable sources: %+v %v", records, err)
			}
			byScope := make(map[ResponseAccess]ResponseBinding)
			for _, record := range records {
				byScope[record.Access()] = record
			}
			return byScope
		}
		persisted := load()
		firstLease := persisted[first.Access()]
		if !firstLease.ExpiresAt.Equal(expiry) || !persisted[second.Access()].ExpiresAt.Equal(expiry) {
			t.Fatalf("wrong original lifetimes: %+v", persisted)
		}
		stale := firstLease
		stale.ExpiresAt = expiry.Add(-time.Hour)
		if err := reader.InvalidateResponse(ctx, caller, ref, stale); err != nil || load()[first.Access()].Invalid {
			t.Fatalf("late event from an older lease corrupted current evidence: %v", err)
		}
		if err := reader.InvalidateResponse(ctx, caller, ref, firstLease); err != nil {
			t.Fatal(err)
		}
		persisted = load()
		if !persisted[first.Access()].Invalid || persisted[second.Access()].Invalid {
			t.Fatalf("source invalidation spread: %+v", persisted)
		}
		if err := store.RememberResponse(ctx, caller, ref, first, expiry.Add(time.Hour)); !errors.Is(err, ErrResponseAmbiguous) {
			t.Fatalf("invalid source reappeared: %v", err)
		}
		if _, err := store.EstablishResponse(ctx, caller, ref, second, expiry.Add(time.Hour), secondOnly); err != nil {
			t.Fatal(err)
		}
		if !load()[second.Access()].ExpiresAt.Equal(expiry) {
			t.Fatal("idempotent redelivery extended the original lease")
		}
		if err := store.maintainConfig(ctx, "seed UTC expiration fixtures", []string{responsebinding.Table}, func(tx transaction) error {
			for i, expiresAt := range []time.Time{now.Add(-time.Minute), now, now.Add(time.Minute)} {
				if err := tx.ResponseBinding.Create().SetCallerID(50 + int64(i)).SetResponseID(ref).SetSource(first.Source).
					SetUpstreamID(first.UpstreamID).SetCredentialID(first.CredentialID).SetExpiresAt(expiresAt.UTC()).Exec(ctx); err != nil {
					return err
				}
			}
			return removeExpiredResponseBindings(ctx, tx, now)
		}); err != nil {
			t.Fatal(err)
		}
		if records, err := reader.ResponseBindings(ctx, 50, ref, now.Add(-time.Hour)); err != nil || len(records) != 0 {
			t.Fatalf("expired UTC row was not reclaimed: %+v %v", records, err)
		}
		if records, err := reader.ResponseBindings(ctx, 51, ref, now.Add(-time.Hour)); err != nil || len(records) != 0 {
			t.Fatalf("boundary-expired UTC row was not reclaimed: %+v %v", records, err)
		}
		if records, err := reader.ResponseBindings(ctx, 52, ref, now); err != nil || len(records) != 1 {
			t.Fatalf("active UTC row was not preserved: %+v %v", records, err)
		}
	})
}
