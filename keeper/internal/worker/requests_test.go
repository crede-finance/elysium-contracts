package worker

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"path/filepath"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"

	"github.com/crede-finance/elysium-contracts/keeper/internal/chain"
	"github.com/crede-finance/elysium-contracts/keeper/internal/store"
)

func TestRequestPassCatchesUpAcrossIndexAndWorkPages(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := Requests{Store: store.New(filepath.Join(t.TempDir(), "floor.bolt")), Scope: "fixture", Deployment: 1}
	last := uint64(2*chain.ScanBlocks + 10)
	head := &types.Header{Number: new(big.Int).SetUint64(last)}
	reader := &requestPageReader{MarketReader: &hedgeMarket{finalized: head}}
	if err := r.index(ctx, reader, head); err != nil {
		t.Fatal(err)
	}
	if reader.pages != 3 || reader.through != last {
		t.Fatalf("index stopped early: pages=%d through=%d", reader.pages, reader.through)
	}
	for _, kind := range []workKind{hedgeWork, settleWork} {
		work, err := store.Each[chain.RequestEvent](ctx, r.Store, r.workBucket(kind))
		if err != nil || uint64(len(work)) != last {
			t.Fatalf("%s queue contains %d requests of %d: %v", kind, len(work), last, err)
		}
	}
}

func TestEarlierScanEnqueuesNewLowerIDsAndPreservesCompletedWork(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := Requests{Store: store.New(filepath.Join(t.TempDir(), "floor.bolt")), Scope: "legacy", Deployment: 4}
	head := &types.Header{Number: big.NewInt(5)}
	reader := &requestPageReader{MarketReader: &hedgeMarket{finalized: head}}
	if err := r.index(ctx, reader, head); err != nil {
		t.Fatal(err)
	}
	completed := chain.RequestEvent{ID: big.NewInt(4)}
	if err := r.complete(ctx, hedgeWork, completed); err != nil {
		t.Fatal(err)
	}
	if err := r.Store.MigrateScope(ctx, r.Scope, "fixture", true); err != nil {
		t.Fatal(err)
	}
	r.Scope, r.Deployment = "fixture", 1
	if err := r.index(ctx, reader, head); err != nil {
		t.Fatal(err)
	}
	if err := r.complete(ctx, settleWork, chain.RequestEvent{ID: big.NewInt(3)}); err != nil {
		t.Fatal(err)
	}
	for kind, count := range map[workKind]int{hedgeWork: 4, settleWork: 4} {
		work, err := store.Each[chain.RequestEvent](ctx, r.Store, r.workBucket(kind))
		if err != nil || len(work) != count || work[0].ID.Int64() != 1 {
			t.Fatalf("%s queue after lower backfill: %+v, %v", kind, work, err)
		}
	}
}

func TestIndexRefusesBlockLookupThatDisagreesWithFinalizedTip(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"before-log-query", "after-log-query"} {
		t.Run(stage, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r := Requests{Store: store.New(filepath.Join(t.TempDir(), "floor.bolt")), Scope: "fixture", Deployment: 1}
			head := &types.Header{Number: big.NewInt(5)}
			reader := &differentTipReader{
				requestPageReader: &requestPageReader{MarketReader: &hedgeMarket{finalized: head}},
				beforeLogs:        stage == "before-log-query",
			}
			if err := r.index(ctx, reader, head); !errors.Is(err, chain.ErrRequestHistory) {
				t.Fatalf("scan accepted an inconsistent finalized view: %v", err)
			}
			if _, found, err := store.Read[uint64](ctx, r.Store, store.RequestCursorBucket, r.Scope); err != nil || found {
				t.Fatalf("inconsistent scan persisted a cursor: found=%t err=%v", found, err)
			}
			if audit, err := store.Each[chain.RequestEvent](ctx, r.Store, r.auditBucket()); err != nil || len(audit) != 0 {
				t.Fatalf("inconsistent scan indexed requests: count=%d err=%v", len(audit), err)
			}
		})
	}
}

type differentTipReader struct {
	*requestPageReader
	beforeLogs bool
}

func (r *differentTipReader) BlockHash(ctx context.Context, block uint64) (common.Hash, error) {
	if r.beforeLogs || r.pages > 0 {
		return common.Hash{31: 42}, nil
	}
	hash, err := r.requestPageReader.BlockHash(ctx, block)
	if err != nil {
		return common.Hash{}, fmt.Errorf("read fixture block: %w", err)
	}
	return hash, nil
}

type requestPageReader struct {
	MarketReader
	pages   int
	through uint64
}

func (r *requestPageReader) Requests(_ context.Context, from, through uint64) ([]chain.RequestEvent, error) {
	r.pages++
	r.through = through
	events := make([]chain.RequestEvent, 0, through-from+1)
	for block := from; block <= through; block++ {
		events = append(events, chain.RequestEvent{ID: new(big.Int).SetUint64(block), BlockNumber: block})
	}
	return events, nil
}
