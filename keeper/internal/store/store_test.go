package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestViewOfMissingStoreIsEmptyAndDoesNotCreateFile(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "floor.bolt")
	db := New(path)
	if _, found, err := Read[int](t.Context(), db, "bucket", "key"); found || err != nil {
		t.Fatalf("missing record: found=%t err=%v", found, err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("view changed the database path: %v", err)
	}
}

func TestReadersShareLockAndWriterHonorsDeadline(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := New(filepath.Join(t.TempDir(), "floor.bolt"))
	if err := db.Update(ctx, func(tx Tx) error { return tx.Put("bucket", "key", 5) }); err != nil {
		t.Fatal(err)
	}
	locked, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	defer close(release)
	go func() {
		done <- db.View(ctx, func(Tx) error {
			close(locked)
			<-release
			return nil
		})
	}()
	select {
	case <-locked:
	case err := <-done:
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	got, found, err := Read[int](short, db, "bucket", "key")
	if err != nil || !found || got != 5 {
		t.Fatalf("concurrent reader: got %d, found=%t err=%v", got, found, err)
	}
	if err := db.Update(short, func(Tx) error { return errors.New("writer entered while reader held lock") }); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("contended writer: %v", err)
	}
}

func TestLegacyScopeMigrationPreservesPurchasesAndCursors(t *testing.T) {
	t.Parallel()
	db := New(filepath.Join(t.TempDir(), "floor.bolt"))
	ctx := t.Context()
	const legacy, current = "test/market/deployment", "test/market/genesis"
	if err := db.Update(ctx, func(tx Tx) error {
		if err := tx.Put("hedge-purchases/"+legacy, "purchase", 7); err != nil {
			return err
		}
		return tx.Put("request-cursors", legacy, 10)
	}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := db.MigrateScope(ctx, legacy, current, false); err != nil {
			t.Fatal(err)
		}
	}
	got, found, err := Read[int](ctx, db, "hedge-purchases/"+current, "purchase")
	if got != 7 || !found || err != nil {
		t.Fatalf("migrated purchase: got %d found=%t err=%v", got, found, err)
	}
	cursor, found, err := Read[int](ctx, db, "request-cursors", current)
	if cursor != 10 || !found || err != nil {
		t.Fatalf("migrated cursor: got %d found=%t err=%v", cursor, found, err)
	}
	scopes, err := db.Scopes(ctx, "test/market/")
	if err != nil || len(scopes) != 1 || scopes[0] != current {
		t.Fatalf("scopes after migration: %v, %v", scopes, err)
	}
}
