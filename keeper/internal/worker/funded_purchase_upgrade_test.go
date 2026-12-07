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
	bolt "go.etcd.io/bbolt"
	bolterrors "go.etcd.io/bbolt/errors"

	"github.com/crede-finance/elysium-contracts/keeper/internal/bindings"
	"github.com/crede-finance/elysium-contracts/keeper/internal/chain"
	"github.com/crede-finance/elysium-contracts/keeper/internal/store"
)

// Settlement work follows the finalized loan even when a different fill funded it.
func TestFundedPurchaseUpgradeRestoresSettlementWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		replacement bool
		loan        bindings.IFloorMarketLoan
		wantSettle  bool
	}{
		{"matching", false, bindings.IFloorMarketLoan{Status: chain.LoanActive}, true},
		{"replacement", true, bindings.IFloorMarketLoan{Status: chain.LoanActive}, true},
		{"completed", false, bindings.IFloorMarketLoan{Status: chain.LoanRepaid, HedgeSettled: true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, market, _, event, _ := hedgeFixture(t)
			ctx := t.Context()
			p := seedRetiredFundedPurchase(t, h, market, event)
			setFinalizedFunding(t, market, p, tc.replacement)
			market.loan = &tc.loan
			if err := h.UpgradeState(ctx, market, h.ChainID, h.Market); err != nil {
				t.Fatal(err)
			}
			if err := h.Run(ctx); err != nil {
				t.Fatal(err)
			}
			wantStatus := purchaseFunded
			if tc.replacement {
				wantStatus = purchaseTreasury
			}
			if got := lookupIntent(t, h, event); got.Status != wantStatus {
				t.Fatalf("saved purchase status = %q, want %q", got.Status, wantStatus)
			}
			_, queued, err := store.Read[chain.RequestEvent](ctx, h.Store, h.workBucket(settleWork), requestKey(event))
			if err != nil || queued != tc.wantSettle {
				t.Fatalf("settlement queued = %t, want %t, err = %v", queued, tc.wantSettle, err)
			}
		})
	}
}

// A failed loan read must leave hedge work eligible for recovery on the next pass.
func TestFundedPurchaseUpgradeRetriesSettlementAfterLoanReadFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		replacement bool
		wantStatus  string
	}{
		{"matching", false, purchaseFunded},
		{"replacement", true, purchaseTreasury},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, market, _, event, _ := hedgeFixture(t)
			ctx := t.Context()
			p := seedRetiredFundedPurchase(t, h, market, event)
			setFinalizedFunding(t, market, p, tc.replacement)
			market.loan = &bindings.IFloorMarketLoan{Status: chain.LoanActive}
			if err := h.Store.Update(ctx, func(tx store.Tx) error {
				return tx.Put(h.workBucket(hedgeWork), requestKey(event), event)
			}); err != nil {
				t.Fatal(err)
			}

			rpcErr := errors.New("finalized loan read temporarily unavailable")
			market.loanErr = rpcErr
			if err := h.Run(ctx); !errors.Is(err, rpcErr) {
				t.Fatalf("first pass error = %v, want %v", err, rpcErr)
			}
			if got := lookupIntent(t, h, event); got.Status != purchaseFunded {
				t.Errorf("purchase status after failed loan read = %q, want %q", got.Status, purchaseFunded)
			}
			if _, queued, err := store.Read[chain.RequestEvent](ctx, h.Store, h.workBucket(hedgeWork), requestKey(event)); err != nil || !queued {
				t.Errorf("hedge work after failed loan read: queued = %t, err = %v", queued, err)
			}
			if _, queued, err := store.Read[chain.RequestEvent](ctx, h.Store, h.workBucket(settleWork), requestKey(event)); err != nil || queued {
				t.Errorf("settlement work after failed loan read: queued = %t, err = %v", queued, err)
			}

			market.loanErr = nil
			if err := h.Run(ctx); err != nil {
				t.Fatal(err)
			}
			if got := lookupIntent(t, h, event); got.Status != tc.wantStatus {
				t.Fatalf("purchase status after retry = %q, want %q", got.Status, tc.wantStatus)
			}
			work, queued, err := store.Read[chain.RequestEvent](ctx, h.Store, h.workBucket(settleWork), requestKey(event))
			if err != nil || !queued || !sameRequestOrigin(work, event) {
				t.Fatalf("settlement work after retry: queued = %t, work = %+v, err = %v", queued, work, err)
			}
		})
	}
}

func TestHedgeRollsBackTreasuryReclassificationOnSettlementQueueWriteFailure(t *testing.T) {
	t.Parallel()
	h, market, _, event, _ := hedgeFixture(t)
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "floor.bolt")
	h.Store = store.New(path)
	p := seedRetiredFundedPurchase(t, h, market, event)
	setFinalizedFunding(t, market, p, true)
	market.loan = &bindings.IFloorMarketLoan{Status: chain.LoanActive}
	key := requestKey(event)
	if err := h.Store.Update(ctx, func(tx store.Tx) error {
		return tx.Put(h.workBucket(hedgeWork), key, event)
	}); err != nil {
		t.Fatal(err)
	}

	// A nested bucket at the queue key reads as absent and rejects the eventual Put.
	db, err := bolt.Open(path, 0600, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = db.Update(func(tx *bolt.Tx) error {
		queue, err := tx.CreateBucketIfNotExists([]byte(h.workBucket(settleWork)))
		if err != nil {
			return fmt.Errorf("create settlement queue fixture: %w", err)
		}
		if _, err := queue.CreateBucket([]byte(key)); err != nil {
			return fmt.Errorf("create settlement queue write blocker: %w", err)
		}
		return nil
	})
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}

	if err := h.handle(ctx, market.finalized, event); !errors.Is(err, bolterrors.ErrIncompatibleValue) {
		t.Fatalf("hedge handler error = %v, want a failed queue write", err)
	}
	if got := lookupIntent(t, h, event); got.Status != purchaseFunded || got.Fill == nil || got.Fill.ExecutionID != p.Fill.ExecutionID {
		t.Fatalf("failed queue write changed the saved purchase: %+v", got)
	}
	work, queued, err := store.Read[chain.RequestEvent](ctx, h.Store, h.workBucket(hedgeWork), key)
	if err != nil || !queued || !sameRequestOrigin(work, event) {
		t.Fatalf("hedge work after failed queue write: queued = %t, work = %+v, err = %v", queued, work, err)
	}
}

// The upgrade's finalized anchor remains binding until the scanner has covered it.
func TestCompletedFundedPurchaseUpgradeRefusesRollbackAheadOfScan(t *testing.T) {
	t.Parallel()
	for _, role := range []string{"upgrade", "hedge", "settle"} {
		t.Run(role, func(t *testing.T) {
			t.Parallel()
			h, market, checkpoint := completeUpgradeAheadOfScan(t)
			ctx := t.Context()
			market.finalized = types.CopyHeader(market.finalized)
			market.finalized.Extra = []byte("replacement chain")
			market.request.Status = chain.RequestPending
			var err error
			switch role {
			case "upgrade":
				err = h.UpgradeState(ctx, market, h.ChainID, h.Market)
			case "hedge":
				err = h.Run(ctx)
			case "settle":
				err = runRequests(ctx, h.Requests, market, h.Logger, settleWork, h.ChainID, h.Market,
					func(context.Context, *types.Header, chain.RequestEvent) error { return nil })
			}
			if !errors.Is(err, chain.ErrRequestHistory) {
				t.Fatalf("%s accepted replacement of the upgrade checkpoint: %v", role, err)
			}
			if got := readScanCheckpoint(t, h); got != checkpoint {
				t.Fatalf("%s advanced the scanner on replacement history: %+v", role, got)
			}
		})
	}
}

func TestRequestScanVerifiesUpgradeCheckpointBeforeTakingOver(t *testing.T) {
	t.Parallel()
	h, market, checkpoint := completeUpgradeAheadOfScan(t)
	upgradeBlock := market.finalized.Number.Uint64()
	market.finalized = types.CopyHeader(market.finalized)
	market.finalized.Number.SetUint64(upgradeBlock + 1)
	h.Chain = upgradeHandoffReader{hedgeMarket: market, onScan: func() {
		// The first history check succeeded. The block changed while the scanner fetched logs.
		market.seenBlocks[upgradeBlock] = common.Hash{1}
	}}
	if err := h.Run(t.Context()); !errors.Is(err, chain.ErrRequestHistory) {
		t.Fatalf("scanner accepted a replaced upgrade checkpoint: %v", err)
	}
	if got := readScanCheckpoint(t, h); got != checkpoint {
		t.Fatalf("scanner advanced on replacement history: %+v", got)
	}
}

type upgradeHandoffReader struct {
	*hedgeMarket
	onScan func()
}

func (m upgradeHandoffReader) Requests(ctx context.Context, from, to uint64) ([]chain.RequestEvent, error) {
	m.onScan()
	return m.hedgeMarket.Requests(ctx, from, to)
}

func completeUpgradeAheadOfScan(t *testing.T) (Hedge, *hedgeMarket, chain.RequestCheckpoint) {
	t.Helper()
	h, market, _, event, _ := hedgeFixture(t)
	p := seedRetiredFundedPurchase(t, h, market, event)
	setFinalizedFunding(t, market, p, false)
	market.loan = &bindings.IFloorMarketLoan{Status: chain.LoanActive}
	if _, err := market.BlockHash(t.Context(), event.BlockNumber); err != nil {
		t.Fatal(err)
	}
	const upgradeHeight = maxPagesPerPass*chain.ScanBlocks + 1
	market.finalized = &types.Header{Number: big.NewInt(upgradeHeight), Time: market.finalized.Time}
	if err := h.UpgradeState(t.Context(), market, h.ChainID, h.Market); err != nil {
		t.Fatal(err)
	}
	checkpoint := readScanCheckpoint(t, h)
	if checkpoint.Block >= upgradeHeight {
		t.Fatalf("fixture did not leave the scanner behind the upgrade: %+v", checkpoint)
	}
	return h, market, checkpoint
}

func readScanCheckpoint(t *testing.T, h Hedge) chain.RequestCheckpoint {
	t.Helper()
	checkpoint, found, err := store.Read[chain.RequestCheckpoint](t.Context(), h.Store, store.RequestCheckpointBucket, h.Scope)
	if err != nil || !found {
		t.Fatalf("read request scan checkpoint: found=%t, err=%v", found, err)
	}
	return checkpoint
}

func setFinalizedFunding(t *testing.T, market *hedgeMarket, p Purchase, replace bool) {
	t.Helper()
	identity, err := p.Fill.PurchaseIdentity(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	market.request.Status = chain.RequestFunded
	market.funded = &bindings.FloorMarketLoanFunded{Venue: identity.Venue, VenueRef: identity.Ref, ExecutionId: identity.ExecutionID}
	if replace {
		market.funded.ExecutionId[0] ^= 1
	}
}
