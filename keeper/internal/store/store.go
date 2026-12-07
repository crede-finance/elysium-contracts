// Package store provides short, durable transactions on the shared keeper state file.
package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	bolt "go.etcd.io/bbolt"
	bolterrors "go.etcd.io/bbolt/errors"
)

// Store opens the database for each transaction so independent keeper processes can share it.
type Store struct {
	path string
}

// New points a store at the shared bbolt file.
func New(path string) Store {
	return Store{path: path}
}

func (s Store) transact(ctx context.Context, write bool, action func(Tx) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("open keeper store: %w", err)
	}
	const lockTimeout = 5 * time.Second
	lockCtx, cancel := context.WithTimeout(ctx, lockTimeout)
	defer cancel()
	var db *bolt.DB
	for {
		var err error
		// Try the OS lock once. Waiting here keeps cancellation responsive even
		// when the caller has no explicit deadline.
		db, err = bolt.Open(s.path, 0600, &bolt.Options{ReadOnly: !write, Timeout: time.Nanosecond})
		if err == nil {
			break
		}
		if !write && errors.Is(err, os.ErrNotExist) {
			if err := action(Tx{}); err != nil {
				return fmt.Errorf("keeper store transaction: %w", err)
			}
			return nil
		}
		if !errors.Is(err, bolterrors.ErrTimeout) {
			return fmt.Errorf("open keeper store: %w", err)
		}
		timer := time.NewTimer(25 * time.Millisecond)
		select {
		case <-lockCtx.Done():
			timer.Stop()
			if err := ctx.Err(); err != nil {
				return fmt.Errorf("open keeper store: %w", err)
			}
			return fmt.Errorf("open keeper store: %w", bolterrors.ErrTimeout)
		case <-timer.C:
		}
	}
	defer func() { _ = db.Close() }()
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("open keeper store: %w", err)
	}
	run := db.View
	if write {
		run = db.Update
	}
	if err := run(func(tx *bolt.Tx) error { return action(Tx{tx}) }); err != nil {
		return fmt.Errorf("keeper store transaction: %w", err)
	}
	return nil
}

// View reads a consistent database snapshot.
func (s Store) View(ctx context.Context, action func(Tx) error) error {
	return s.transact(ctx, false, action)
}

// Update commits all changes from the callback atomically.
func (s Store) Update(ctx context.Context, action func(Tx) error) error {
	return s.transact(ctx, true, action)
}

// Tx is valid only during the store callback.
type Tx struct {
	tx *bolt.Tx
}

func (t Tx) bucket(name string) *bolt.Bucket {
	if t.tx == nil {
		return nil
	}
	return t.tx.Bucket([]byte(name))
}

// Get decodes a record and reports whether it exists.
func (t Tx) Get(bucket, key string, dst any) (bool, error) {
	b := t.bucket(bucket)
	if b == nil || b.Get([]byte(key)) == nil {
		return false, nil
	}
	if err := json.Unmarshal(b.Get([]byte(key)), dst); err != nil {
		return false, fmt.Errorf("decode %s: %w", bucket, err)
	}
	return true, nil
}

// Has reports whether the current transaction contains a record.
func (t Tx) Has(bucket, key string) bool {
	b := t.bucket(bucket)
	return b != nil && b.Get([]byte(key)) != nil
}

// Put writes a record in the current transaction.
func (t Tx) Put(bucket, key string, value any) error {
	if t.tx == nil {
		return bolterrors.ErrTxNotWritable
	}
	b, err := t.tx.CreateBucketIfNotExists([]byte(bucket))
	if err != nil {
		return fmt.Errorf("create %s: %w", bucket, err)
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("encode %s: %w", bucket, err)
	}
	if err := b.Put([]byte(key), raw); err != nil {
		return fmt.Errorf("write %s: %w", bucket, err)
	}
	return nil
}

// Delete removes a record if present.
func (t Tx) Delete(bucket, key string) error {
	b := t.bucket(bucket)
	if b == nil {
		return nil
	}
	if err := b.Delete([]byte(key)); err != nil {
		return fmt.Errorf("delete from %s: %w", bucket, err)
	}
	return nil
}

// Read retrieves one decoded record in a read transaction.
func Read[T any](ctx context.Context, s Store, bucket, key string) (T, bool, error) {
	var value T
	var found bool
	err := s.View(ctx, func(tx Tx) error {
		var err error
		found, err = tx.Get(bucket, key, &value)
		return err
	})
	return value, found, err
}

// Each returns a snapshot so callers can act without holding the file lock.
func Each[T any](ctx context.Context, s Store, bucket string) ([]T, error) {
	var values []T
	err := s.View(ctx, func(tx Tx) error {
		b := tx.bucket(bucket)
		if b == nil {
			return nil
		}
		err := b.ForEach(func(_, raw []byte) error {
			if raw == nil {
				return errors.New("unexpected nested bucket")
			}
			var value T
			if err := json.Unmarshal(raw, &value); err != nil {
				return fmt.Errorf("decode %s: %w", bucket, err)
			}
			values = append(values, value)
			return nil
		})
		if err != nil {
			return fmt.Errorf("iterate %s: %w", bucket, err)
		}
		return nil
	})
	return values, err
}

// KeysAfter returns at most limit record keys after an exclusive cursor.
func (t Tx) KeysAfter(bucket, after string, limit int) []string {
	b := t.bucket(bucket)
	if b == nil {
		return nil
	}
	cursor := b.Cursor()
	key, _ := cursor.Seek([]byte(after))
	if key != nil && string(key) == after {
		key, _ = cursor.Next()
	}
	var keys []string
	for key != nil && len(keys) < limit {
		keys = append(keys, string(key))
		key, _ = cursor.Next()
	}
	return keys
}

// LastKey returns the greatest record key or an empty string for an empty bucket.
func (t Tx) LastKey(bucket string) string {
	b := t.bucket(bucket)
	if b == nil {
		return ""
	}
	key, _ := b.Cursor().Last()
	return string(key)
}

// DeleteBefore visits and removes records with keys strictly below the supplied key.
func (t Tx) DeleteBefore(bucket, before string, visit func(string) error) error {
	b := t.bucket(bucket)
	if b == nil {
		return nil
	}
	cursor := b.Cursor()
	for key, _ := cursor.First(); key != nil && string(key) < before; key, _ = cursor.First() {
		if err := visit(string(key)); err != nil {
			return err
		}
		if err := cursor.Delete(); err != nil {
			return fmt.Errorf("prune %s: %w", bucket, err)
		}
	}
	return nil
}
