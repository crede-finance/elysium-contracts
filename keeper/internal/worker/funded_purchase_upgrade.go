package worker

import (
	"context"
	"errors"
	"fmt"
	"math/big"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"

	"github.com/crede-finance/elysium-contracts/keeper/internal/bindings"
	"github.com/crede-finance/elysium-contracts/keeper/internal/chain"
	"github.com/crede-finance/elysium-contracts/keeper/internal/store"
	"github.com/crede-finance/elysium-contracts/keeper/internal/venue"
)

type fundedPurchaseUpgrade struct {
	After string
	Tip   chain.RequestCheckpoint
	Done  bool
}

type fundedPurchaseRepair struct {
	purchase                   Purchase
	outcome                    fundingOutcome
	settleQueued, settleNeeded bool
}

// UpgradeState verifies and updates the deployment's database using finalized chain reads.
func (r Requests) UpgradeState(ctx context.Context, market MarketReader, chainID *big.Int, marketAddress common.Address) error {
	if err := chain.VerifyRequestHistory(ctx, r.Store, r.Scope, market); err != nil {
		return fmt.Errorf("verify request history for state upgrade: %w", err)
	}
	finalized, err := market.Finalized(ctx)
	if err != nil {
		return fmt.Errorf("read finalized head for state upgrade: %w", err)
	}
	if err := r.index(ctx, market, finalized); err != nil {
		return err
	}
	return r.upgradeFundedPurchases(ctx, market, finalized, chainID, marketAddress)
}

// Check saved funding outcomes even when legacy enrollment is complete.
func (r Requests) upgradeFundedPurchases(ctx context.Context, market MarketReader, finalized *types.Header,
	chainID *big.Int, marketAddress common.Address,
) error {
	const pageSize = 64
	const bucket = store.FundedPurchaseUpgradeBucket
	tip := chain.RequestCheckpoint{Block: finalized.Number.Uint64(), Hash: finalized.Hash()}
	for {
		var progress fundedPurchaseUpgrade
		var scanCheckpoint chain.RequestCheckpoint
		var last string
		var repairs []fundedPurchaseRepair
		if err := r.Store.View(ctx, func(tx store.Tx) error {
			if _, err := tx.Get(bucket, r.Scope, &progress); err != nil {
				return fmt.Errorf("read upgrade cursor: %w", err)
			}
			if progress.Done {
				if _, err := tx.Get(store.RequestCheckpointBucket, r.Scope, &scanCheckpoint); err != nil {
					return fmt.Errorf("%w: read scan checkpoint for completed upgrade: %w", chain.ErrRequestHistory, err)
				}
				return nil
			}
			for _, key := range tx.KeysAfter(r.purchaseBucket(), progress.After, pageSize) {
				last = key
				var p Purchase
				if _, err := tx.Get(r.purchaseBucket(), key, &p); err != nil {
					return fmt.Errorf("read purchase %s: %w", key, err)
				}
				if p.Status != purchaseFunded {
					continue
				}
				id, err := venue.NewPurchaseID(chainID, marketAddress, p.Origin.ID)
				if err != nil || p.ID != id || key != id.Key() {
					return fmt.Errorf("%w: saved funded purchase %s has an invalid request identity", chain.ErrRequestHistory, key)
				}
				repairs = append(repairs, fundedPurchaseRepair{
					purchase: p, settleQueued: tx.Has(r.workBucket(settleWork), requestKey(p.Origin)),
				})
			}
			return nil
		}); err != nil {
			return fmt.Errorf("read funded purchase upgrade page: %w", err)
		}
		if progress.Done {
			if err := progress.Tip.VerifyUnlessCovered(ctx, market, scanCheckpoint); err != nil {
				return fmt.Errorf("verify completed funded purchase upgrade: %w", err)
			}
			return nil
		}
		if progress.Tip.Block > tip.Block {
			return fmt.Errorf("%w: finalized tip %d is behind funded purchase upgrade at %d", chain.ErrRequestHistory, tip.Block, progress.Tip.Block)
		}
		for i := range repairs {
			repair := &repairs[i]
			p := repair.purchase
			if err := checkOrigin(ctx, market, finalized, p.Origin); err != nil {
				return fmt.Errorf("%w: verify saved funded purchase %s: %w", chain.ErrRequestHistory, p.ID.Key(), err)
			}
			request, err := market.Request(ctx, finalized, p.Origin.ID)
			if err != nil {
				return fmt.Errorf("read finalized request for purchase %s: %w", p.ID.Key(), err)
			}
			repair.outcome, err = savedFundingOutcome(ctx, market, finalized, request, p)
			if err != nil {
				return fmt.Errorf("reconcile saved funded purchase %s: %w", p.ID.Key(), err)
			}
			repair.settleNeeded = request.Status == chain.RequestPending
			if request.Status == chain.RequestFunded && !repair.settleQueued {
				repair.settleNeeded, err = r.fundedLoanNeedsSettlement(ctx, market, finalized, p.Origin.ID, p.ID)
				if err != nil {
					return fmt.Errorf("reconcile settlement for purchase %s: %w", p.ID.Key(), err)
				}
			}
		}
		if progress.Tip.Hash != (common.Hash{}) && progress.Tip != tip {
			if err := progress.Tip.Verify(ctx, market); err != nil {
				return fmt.Errorf("verify previous funded purchase upgrade page: %w", err)
			}
		}
		if err := tip.Verify(ctx, market); err != nil {
			return fmt.Errorf("verify funded purchase upgrade page: %w", err)
		}
		if err := r.Store.Update(ctx, func(tx store.Tx) error {
			var current fundedPurchaseUpgrade
			if _, err := tx.Get(bucket, r.Scope, &current); err != nil {
				return fmt.Errorf("recheck upgrade cursor: %w", err)
			}
			if current != progress {
				return nil
			}
			for _, repair := range repairs {
				if repair.outcome.status == purchaseFunded && !repair.settleNeeded {
					continue
				}
				if _, err := r.restoreFundedPurchase(tx, repair.purchase, repair.outcome, repair.settleNeeded); err != nil {
					return err
				}
			}
			return tx.Put(bucket, r.Scope, fundedPurchaseUpgrade{After: last, Tip: tip, Done: last == ""})
		}); err != nil {
			return fmt.Errorf("persist funded purchase upgrade: %w", err)
		}
	}
}

func savedFundingOutcome(ctx context.Context, market MarketReader, finalized *types.Header,
	request bindings.IFloorMarketRequest, p Purchase,
) (fundingOutcome, error) {
	if request.Status != chain.RequestPending && !terminalRequest(request.Status) {
		return fundingOutcome{}, fmt.Errorf("%w: unknown finalized request status %d", chain.ErrRequestHistory, request.Status)
	}
	if p.Fill == nil {
		// Keep the record funded until the hedge worker can retrieve its execution from the venue.
		return fundingOutcome{}, nil
	}
	if _, err := p.Fill.PurchaseIdentity(p.ID); err != nil || p.Fill.Venue != p.Venue {
		return fundingOutcome{}, errors.New("saved funded purchase has an invalid execution identity")
	}
	return classifyFunding(ctx, market, finalized, p.Origin, request, p)
}

func (h Hedge) reconcileSavedFunding(ctx context.Context, finalized *types.Header,
	request bindings.IFloorMarketRequest, p Purchase,
) (Purchase, error) {
	outcome, err := savedFundingOutcome(ctx, h.Chain, finalized, request, p)
	if err != nil {
		return p, err
	}
	settleNeeded := request.Status == chain.RequestPending
	if request.Status == chain.RequestFunded {
		queued, found, err := store.Read[chain.RequestEvent](ctx, h.Store, h.workBucket(settleWork), requestKey(p.Origin))
		if err != nil {
			return p, fmt.Errorf("read settlement work for saved funding: %w", err)
		}
		if found && !sameRequestOrigin(queued, p.Origin) {
			return p, fmt.Errorf("%w: settlement work for saved funding has a different request origin", chain.ErrRequestHistory)
		}
		if !found {
			settleNeeded, err = h.fundedLoanNeedsSettlement(ctx, h.Chain, finalized, p.Origin.ID, p.ID)
			if err != nil {
				return p, fmt.Errorf("reconcile settlement for saved funding: %w", err)
			}
		}
	}
	tip := chain.RequestCheckpoint{Block: finalized.Number.Uint64(), Hash: finalized.Hash()}
	if err := tip.Verify(ctx, h.Chain); err != nil {
		return p, fmt.Errorf("verify finalized tip for saved funding: %w", err)
	}
	if outcome.status == purchaseFunded && !settleNeeded {
		return p, nil
	}
	if err := h.Store.Update(ctx, func(tx store.Tx) error {
		var err error
		p, err = h.restoreFundedPurchase(tx, p, outcome, settleNeeded)
		return err
	}); err != nil {
		return p, fmt.Errorf("save reclassified funding outcome: %w", err)
	}
	return p, nil
}

func (r Requests) restoreFundedPurchase(tx store.Tx, saved Purchase, outcome fundingOutcome, settleNeeded bool) (Purchase, error) {
	var p Purchase
	found, err := tx.Get(r.purchaseBucket(), saved.ID.Key(), &p)
	if err != nil {
		return p, fmt.Errorf("read current funded purchase: %w", err)
	}
	if !found || p.ID != saved.ID || !sameRequestOrigin(p.Origin, saved.Origin) {
		return p, fmt.Errorf("%w: funded purchase origin changed during reconciliation", chain.ErrRequestHistory)
	}
	hedgeNeeded := p.Status == purchaseFunded && outcome.status != purchaseFunded
	if hedgeNeeded && saved.Fill != nil {
		p.Status, p.Reason = outcome.status, outcome.reason
		if err := tx.Put(r.purchaseBucket(), p.ID.Key(), p); err != nil {
			return p, fmt.Errorf("write reclassified purchase: %w", err)
		}
	}
	return p, r.restoreRequestWork(tx, p.Origin, hedgeNeeded, settleNeeded)
}

func (h Hedge) retireFundedPurchase(ctx context.Context, p Purchase) error {
	if err := h.Store.Update(ctx, func(tx store.Tx) error {
		var current Purchase
		found, err := tx.Get(h.purchaseBucket(), p.ID.Key(), &current)
		if err != nil {
			return fmt.Errorf("read funded purchase before retiring work: %w", err)
		}
		if !found || current.Status != purchaseFunded {
			return nil
		}
		if current.ID != p.ID || !sameRequestOrigin(current.Origin, p.Origin) {
			return fmt.Errorf("%w: funded purchase origin changed before retiring work", chain.ErrRequestHistory)
		}
		return tx.Delete(h.workBucket(hedgeWork), requestKey(p.Origin))
	}); err != nil {
		return fmt.Errorf("retire funded purchase work: %w", err)
	}
	return nil
}
