package worker

import (
	"context"
	"errors"
	"fmt"
	"math/big"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"

	"github.com/crede-finance/elysium-contracts/keeper/internal/chain"
	"github.com/crede-finance/elysium-contracts/keeper/internal/store"
	"github.com/crede-finance/elysium-contracts/keeper/internal/venue"
)

type legacyRequestWork struct {
	key                       string
	event                     chain.RequestEvent
	hedgeQueued, settleQueued bool
	hedgeNeeded, settleNeeded bool
}

// Reconcile all unmarked audit records independently of the old queue cursor.
func (r Requests) reconcileLegacyWork(ctx context.Context, market MarketReader, finalized *types.Header,
	chainID *big.Int, marketAddress common.Address,
) error {
	const pageSize = 64
	bucket := store.RequestReconciliationCursorBucket
	var after string
	var keys []string
	var records []legacyRequestWork
	if err := r.Store.View(ctx, func(tx store.Tx) error {
		if _, err := tx.Get(bucket, r.Scope, &after); err != nil {
			return fmt.Errorf("read request reconciliation cursor: %w", err)
		}
		keys = tx.KeysAfter(r.auditBucket(), after, pageSize)
		for _, key := range keys {
			if tx.Has(r.enrollmentBucket(), key) {
				continue
			}
			item := legacyRequestWork{
				key: key, hedgeQueued: tx.Has(r.workBucket(hedgeWork), key), settleQueued: tx.Has(r.workBucket(settleWork), key),
			}
			if _, err := tx.Get(r.auditBucket(), key, &item.event); err != nil {
				return fmt.Errorf("read legacy request: %w", err)
			}
			records = append(records, item)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("read legacy request work page: %w", err)
	}
	if len(keys) == 0 {
		return nil
	}
	for i := range records {
		item := &records[i]
		if item.hedgeQueued && item.settleQueued {
			continue
		}
		if err := r.legacyWorkNeeded(ctx, market, finalized, chainID, marketAddress, item); err != nil {
			return fmt.Errorf("reconcile request %s: %w", item.key, err)
		}
	}
	if len(records) != 0 {
		tip := chain.RequestCheckpoint{Block: finalized.Number.Uint64(), Hash: finalized.Hash()}
		if err := tip.Verify(ctx, market); err != nil {
			return fmt.Errorf("verify finalized legacy request page: %w", err)
		}
	}
	if err := r.Store.Update(ctx, func(tx store.Tx) error {
		var current string
		if _, err := tx.Get(bucket, r.Scope, &current); err != nil {
			return fmt.Errorf("recheck request reconciliation cursor: %w", err)
		}
		if current != after {
			return nil
		}
		for _, item := range records {
			if err := r.enrollLegacyWork(tx, item); err != nil {
				return err
			}
		}
		return tx.Put(bucket, r.Scope, keys[len(keys)-1])
	}); err != nil {
		return fmt.Errorf("persist reconciled request work: %w", err)
	}
	return nil
}

func (r Requests) legacyWorkNeeded(ctx context.Context, market MarketReader, finalized *types.Header,
	chainID *big.Int, marketAddress common.Address, item *legacyRequestWork,
) error {
	if item.event.ID == nil || item.event.ID.Sign() <= 0 {
		return errors.New("legacy audit record has no request ID")
	}
	if err := checkOrigin(ctx, market, finalized, item.event); err != nil {
		return fmt.Errorf("%w: %w", chain.ErrRequestHistory, err)
	}
	request, err := market.Request(ctx, finalized, item.event.ID)
	if err != nil {
		return fmt.Errorf("read finalized request: %w", err)
	}
	if request.Status == chain.RequestPending {
		item.hedgeNeeded, item.settleNeeded = !item.hedgeQueued, !item.settleQueued
		return nil
	}
	if !terminalRequest(request.Status) {
		return fmt.Errorf("%w: unknown finalized request status %d", chain.ErrRequestHistory, request.Status)
	}
	id, err := venue.NewPurchaseID(chainID, marketAddress, item.event.ID)
	if err != nil {
		return fmt.Errorf("derive legacy purchase key: %w", err)
	}
	if !item.hedgeQueued {
		purchase, found, err := store.Read[Purchase](ctx, r.Store, r.purchaseBucket(), id.Key())
		if err != nil {
			return fmt.Errorf("read legacy purchase: %w", err)
		}
		if found {
			if purchase.ID != id || !sameRequestOrigin(purchase.Origin, item.event) {
				return fmt.Errorf("%w: legacy purchase refers to another request origin", chain.ErrRequestHistory)
			}
			item.hedgeNeeded = purchase.Status != purchaseFunded && purchase.Status != purchaseClosed &&
				(purchase.Status != purchaseUnfilled || !purchase.UnfilledVerified)
		}
	}
	if item.settleQueued || request.Status != chain.RequestFunded {
		return nil
	}
	item.settleNeeded, err = r.fundedLoanNeedsSettlement(ctx, market, finalized, item.event.ID, id)
	return err
}

func (r Requests) fundedLoanNeedsSettlement(ctx context.Context, market MarketReader, finalized *types.Header,
	requestID *big.Int, purchaseID venue.PurchaseID,
) (bool, error) {
	loan, err := market.Loan(ctx, finalized, requestID)
	if err != nil {
		return false, fmt.Errorf("read finalized loan: %w", err)
	}
	if !loan.HedgeSettled || !finishedLoan(loan.Status) {
		return true, nil
	}
	sim := venue.SimulatedVenue{Store: r.Store, Scope: r.Scope}
	needed, err := sim.NeedsSettlement(ctx, purchaseID)
	if err != nil {
		return false, fmt.Errorf("read saved simulated settlement: %w", err)
	}
	return needed, nil
}

func (r Requests) enrollLegacyWork(tx store.Tx, item legacyRequestWork) error {
	if tx.Has(r.enrollmentBucket(), item.key) {
		return nil
	}
	if err := r.restoreRequestWork(tx, item.event, item.hedgeNeeded, item.settleNeeded); err != nil {
		return err
	}
	if err := tx.Put(r.enrollmentBucket(), item.key, true); err != nil {
		return fmt.Errorf("record reconciled request: %w", err)
	}
	return nil
}

func (r Requests) restoreRequestWork(tx store.Tx, event chain.RequestEvent, hedgeNeeded, settleNeeded bool) error {
	for _, work := range []struct {
		kind   workKind
		needed bool
	}{{hedgeWork, hedgeNeeded}, {settleWork, settleNeeded}} {
		if work.needed {
			bucket, key := r.workBucket(work.kind), requestKey(event)
			var queued chain.RequestEvent
			found, err := tx.Get(bucket, key, &queued)
			if err != nil {
				return fmt.Errorf("read %s request work: %w", work.kind, err)
			}
			if found {
				if !sameRequestOrigin(queued, event) {
					return fmt.Errorf("%w: queued %s request %s has a different origin", chain.ErrRequestHistory, work.kind, event.ID)
				}
				continue
			}
			if err := tx.Put(bucket, key, event); err != nil {
				return fmt.Errorf("restore %s request work: %w", work.kind, err)
			}
		}
	}
	return nil
}
