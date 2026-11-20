package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	bolt "go.etcd.io/bbolt"
)

var scopedStateBuckets = []string{
	"hedge-purchases/", "simulated-executions/", "finalized-requests/",
	"request-work/hedge/", "request-work/settle/", "finalized-fundings/", "request-enrollments/",
}

// RequestCursorBucket stores the next height to scan.
const RequestCursorBucket = "request-cursors"

// RequestCheckpointBucket stores the hash and height of verified scan history.
const RequestCheckpointBucket = "request-checkpoints"

// RequestReconciliationCursorBucket tracks the legacy audit reconciliation pass.
const RequestReconciliationCursorBucket = "request-reconciliation-cursors"

// FundedPurchaseUpgradeBucket tracks the one-time review of saved funding outcomes.
const FundedPurchaseUpgradeBucket = "funded-purchase-upgrades"

var scopeCursorBuckets = []string{
	RequestCursorBucket, "request-work-cursors", RequestCheckpointBucket, RequestReconciliationCursorBucket,
	FundedPurchaseUpgradeBucket,
}

// Scopes lists namespaces that can contain records for a chain ID and market.
func (s Store) Scopes(ctx context.Context, prefix string) ([]string, error) {
	seen := make(map[string]struct{})
	err := s.View(ctx, func(tx Tx) error {
		if tx.tx == nil {
			return nil
		}
		err := tx.tx.ForEach(func(raw []byte, _ *bolt.Bucket) error {
			for _, bucket := range scopedStateBuckets {
				if scope, ok := strings.CutPrefix(string(raw), bucket); ok && strings.HasPrefix(scope, prefix) {
					seen[scope] = struct{}{}
				}
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("list market state buckets: %w", err)
		}
		for _, bucket := range scopeCursorBuckets {
			if b := tx.bucket(bucket); b != nil {
				cursor := b.Cursor()
				for key, _ := cursor.Seek([]byte(prefix)); key != nil && strings.HasPrefix(string(key), prefix); key, _ = cursor.Next() {
					seen[string(key)] = struct{}{}
				}
			}
		}
		return nil
	})
	var scopes []string
	for scope := range seen {
		scopes = append(scopes, scope)
	}
	return scopes, err
}

// MigrateScope atomically moves legacy deployment state before the workers start.
func (s Store) MigrateScope(ctx context.Context, legacy, current string, rebuildIndex bool) error {
	if legacy == current {
		return nil
	}
	return s.Update(ctx, func(tx Tx) error {
		for _, prefix := range scopedStateBuckets {
			old := tx.bucket(prefix + legacy)
			if old == nil {
				continue
			}
			next, err := tx.tx.CreateBucketIfNotExists([]byte(prefix + current))
			if err != nil {
				return fmt.Errorf("create migrated %s bucket: %w", prefix, err)
			}
			if err := old.ForEach(func(key, value []byte) error {
				if err := ctx.Err(); err != nil {
					return fmt.Errorf("stop migrating %s: %w", prefix, err)
				}
				if value == nil || next.Get(key) != nil {
					return fmt.Errorf("conflicting legacy record in %s", prefix)
				}
				if err := next.Put(key, value); err != nil {
					return fmt.Errorf("write migrated record: %w", err)
				}
				return nil
			}); err != nil {
				return fmt.Errorf("migrate %s records: %w", prefix, err)
			}
			if err := tx.tx.DeleteBucket([]byte(prefix + legacy)); err != nil {
				return fmt.Errorf("remove legacy %s bucket: %w", prefix, err)
			}
		}
		for _, name := range scopeCursorBuckets {
			b := tx.bucket(name)
			if b == nil {
				continue
			}
			if value := b.Get([]byte(legacy)); value != nil {
				if b.Get([]byte(current)) != nil {
					return errors.New("legacy and current deployment both have request cursors")
				}
				if !rebuildIndex || name != RequestCursorBucket {
					if err := b.Put([]byte(current), value); err != nil {
						return fmt.Errorf("move %s cursor: %w", name, err)
					}
				}
				if err := b.Delete([]byte(legacy)); err != nil {
					return fmt.Errorf("remove legacy %s cursor: %w", name, err)
				}
			}
		}
		return nil
	})
}
