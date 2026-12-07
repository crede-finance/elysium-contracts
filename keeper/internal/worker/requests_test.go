package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"path/filepath"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"

	"github.com/crede-finance/elysium-contracts/keeper/internal/bindings"
	"github.com/crede-finance/elysium-contracts/keeper/internal/chain"
	"github.com/crede-finance/elysium-contracts/keeper/internal/store"
	"github.com/crede-finance/elysium-contracts/keeper/internal/venue"
)

func TestRequestPassCatchesUpAcrossIndexAndWorkPages(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := Requests{Store: store.New(filepath.Join(t.TempDir(), "floor.bolt")), Scope: "fixture", Deployment: 1}
	last := uint64(2*chain.ScanBlocks + 10)
	head := &types.Header{Number: new(big.Int).SetUint64(last)}
	reader := &requestPageReader{HedgeChain: &hedgeMarket{finalized: head}}
	if err := r.index(ctx, reader, head); err != nil {
		t.Fatal(err)
	}
	if reader.pages != 3 || reader.through != last {
		t.Fatalf("index stopped early: pages=%d through=%d", reader.pages, reader.through)
	}
	if err := r.reconcileLegacyWork(ctx, reader, head, nil, common.Address{}); err != nil {
		t.Fatal(err)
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
	reader := &requestPageReader{HedgeChain: &hedgeMarket{finalized: head}}
	if err := r.index(ctx, reader, head); err != nil {
		t.Fatal(err)
	}
	if err := r.reconcileLegacyWork(ctx, reader, head, nil, common.Address{}); err != nil {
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
	if err := r.reconcileLegacyWork(ctx, reader, head, nil, common.Address{}); err != nil {
		t.Fatal(err)
	}
	for kind, count := range map[workKind]int{hedgeWork: 4, settleWork: 4} {
		work, err := store.Each[chain.RequestEvent](ctx, r.Store, r.workBucket(kind))
		if err != nil || len(work) != count || work[0].ID.Int64() != 1 {
			t.Fatalf("%s queue after lower backfill: %+v, %v", kind, work, err)
		}
	}
}

func TestLegacyBackfillRepairsPendingRequestsBelowOldCursor(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h, market, _, event, _ := hedgeFixture(t)
	head := market.finalized
	if err := h.Store.Update(ctx, func(tx store.Tx) error {
		for id := int64(1); id <= 5; id++ {
			event.ID = big.NewInt(id)
			key := requestKey(event)
			if err := tx.Put(h.auditBucket(), key, event); err != nil {
				return fmt.Errorf("seed legacy audit: %w", err)
			}
			if id >= 4 {
				for _, kind := range []workKind{hedgeWork, settleWork} {
					if err := tx.Put(h.workBucket(kind), key, event); err != nil {
						return fmt.Errorf("seed legacy queue: %w", err)
					}
				}
			}
		}
		if err := tx.Put(store.RequestCursorBucket, h.Scope, head.Number.Uint64()+1); err != nil {
			return fmt.Errorf("seed legacy request cursor: %w", err)
		}
		return tx.Put("request-work-cursors", h.Scope, requestKey(event))
	}); err != nil {
		t.Fatal(err)
	}
	handle := func(context.Context, *types.Header, chain.RequestEvent) error { return nil }
	if err := runRequests(ctx, h.Requests, market, slog.New(slog.DiscardHandler), hedgeWork, h.ChainID, h.Market, handle); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []workKind{hedgeWork, settleWork} {
		work, err := store.Each[chain.RequestEvent](ctx, h.Store, h.workBucket(kind))
		if err != nil || len(work) != 5 {
			t.Fatalf("%s queue contains %d pending requests, want 5: %v", kind, len(work), err)
		}
	}
}

func TestLegacyWorkUsesFinalizedLoansAndDurablePurchases(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h, market, _, event, _ := hedgeFixture(t)
	view := &legacyMarketView{hedgeMarket: market, statuses: map[int64]uint8{
		1: chain.RequestFunded, 2: chain.RequestRejected, 3: chain.RequestCancelled,
		4: chain.RequestPending, 5: chain.RequestFunded, 6: chain.RequestFunded,
	}}
	if err := h.Store.Update(ctx, func(tx store.Tx) error {
		for _, tc := range []struct {
			id     int64
			status string
		}{{1, purchaseFunded}, {2, purchaseTreasury}, {3, purchaseUnfilled},
			{4, ""}, {5, purchaseFunded}, {6, purchaseFunded}} {
			event.ID = big.NewInt(tc.id)
			id, err := venue.NewPurchaseID(h.ChainID, h.Market, event.ID)
			if err != nil {
				return fmt.Errorf("derive fixture purchase: %w", err)
			}
			if err := tx.Put(h.auditBucket(), requestKey(event), event); err != nil {
				return fmt.Errorf("seed purchase request: %w", err)
			}
			if tc.status != "" {
				p := Purchase{ID: id, Origin: event, Status: tc.status, UnfilledVerified: tc.status == purchaseUnfilled}
				if err := tx.Put(h.bucket(), id.Key(), p); err != nil {
					return fmt.Errorf("seed legacy purchase: %w", err)
				}
			}
			if tc.id == 6 {
				fill := venue.Fill{Venue: venue.SimulatedVenueTag, Ref: id.SimulatedSettlementRef()}
				if err := tx.Put("simulated-executions/"+h.Scope, id.Key(), struct{ Fill venue.Fill }{fill}); err != nil {
					return fmt.Errorf("seed open simulated execution: %w", err)
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := h.reconcileLegacyWork(ctx, view, market.finalized, h.ChainID, h.Market); err != nil {
			t.Fatal(err)
		}
	}
	for kind, want := range map[workKind][]int64{hedgeWork: {2, 4}, settleWork: {4, 5, 6}} {
		work, err := store.Each[chain.RequestEvent](ctx, h.Store, h.workBucket(kind))
		if err != nil || len(work) != len(want) {
			t.Fatalf("%s got %+v, want %v: %v", kind, work, want, err)
		}
		for i := range work {
			if work[i].ID.Int64() != want[i] {
				t.Fatalf("%s got %+v, want %v", kind, work, want)
			}
		}
	}
}

type legacyMarketView struct {
	*hedgeMarket
	statuses map[int64]uint8
}

func (m *legacyMarketView) Request(_ context.Context, _ *types.Header, id *big.Int) (bindings.IFloorMarketRequest, error) {
	return bindings.IFloorMarketRequest{Status: m.statuses[id.Int64()]}, nil
}

func (*legacyMarketView) Loan(_ context.Context, _ *types.Header, id *big.Int) (bindings.IFloorMarketLoan, error) {
	if id.Int64() == 5 {
		return bindings.IFloorMarketLoan{Status: chain.LoanDefaulted}, nil
	}
	return bindings.IFloorMarketLoan{Status: chain.LoanRepaid, HedgeSettled: true}, nil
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
				requestPageReader: &requestPageReader{HedgeChain: &hedgeMarket{finalized: head}},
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
	HedgeChain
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
