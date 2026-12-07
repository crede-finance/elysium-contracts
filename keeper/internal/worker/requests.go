// Package worker runs independently retryable passes over finalized Floor requests and loans.
package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/big"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"

	"github.com/crede-finance/elysium-contracts/keeper/internal/bindings"
	"github.com/crede-finance/elysium-contracts/keeper/internal/chain"
	"github.com/crede-finance/elysium-contracts/keeper/internal/store"
)

// MarketReader exposes the market state and finalized event history needed by the keepers.
type MarketReader interface {
	Head(context.Context) (*types.Header, error)
	Finalized(context.Context) (*types.Header, error)
	BlockHash(context.Context, uint64) (common.Hash, error)
	Canonical(context.Context, *types.Header, chain.RequestEvent) (bool, error)
	Requests(context.Context, uint64, uint64) ([]chain.RequestEvent, error)
	Request(context.Context, *types.Header, *big.Int) (bindings.IFloorMarketRequest, error)
	Loan(context.Context, *types.Header, *big.Int) (bindings.IFloorMarketLoan, error)
	Funded(context.Context, chain.RequestEvent, *types.Header, uint64) (*bindings.FloorMarketLoanFunded, error)
}

// Requests holds the persistent scan cursor and request records for one deployment.
type Requests struct {
	Store      store.Store
	Scope      string
	Deployment uint64
}

type workKind string

const (
	maxPagesPerPass          = 64
	hedgeWork       workKind = "hedge"
	settleWork      workKind = "settle"
)

func (r Requests) auditBucket() string { return "finalized-requests/" + r.Scope }

func (r Requests) enrollmentBucket() string { return "request-enrollments/" + r.Scope }

func (r Requests) workBucket(kind workKind) string {
	return "request-work/" + string(kind) + "/" + r.Scope
}

func requestKey(event chain.RequestEvent) string { return common.BigToHash(event.ID).Hex() }

func (r Requests) complete(ctx context.Context, kind workKind, event chain.RequestEvent) error {
	if err := r.Store.Update(ctx, func(tx store.Tx) error {
		return tx.Delete(r.workBucket(kind), requestKey(event))
	}); err != nil {
		return fmt.Errorf("complete %s work for request %s: %w", kind, event.ID, err)
	}
	return nil
}

type scanPosition struct {
	next          uint64
	hasCursor     bool
	checkpoint    chain.RequestCheckpoint
	hasCheckpoint bool
	upgradeTip    chain.RequestCheckpoint
}

func (r Requests) position(tx store.Tx) (scanPosition, error) {
	var p scanPosition
	var err error
	p.hasCursor, err = tx.Get(store.RequestCursorBucket, r.Scope, &p.next)
	if err != nil {
		return p, fmt.Errorf("read request scan cursor: %w", err)
	}
	p.hasCheckpoint, err = tx.Get(store.RequestCheckpointBucket, r.Scope, &p.checkpoint)
	if err != nil {
		return p, fmt.Errorf("%w: read scan checkpoint: %w", chain.ErrRequestHistory, err)
	}
	p.upgradeTip, err = chain.FundedPurchaseUpgradeTip(tx, r.Scope)
	if err != nil {
		return p, fmt.Errorf("read upgrade checkpoint for request scan: %w", err)
	}
	return p, nil
}

func (r Requests) index(ctx context.Context, market MarketReader, head *types.Header) error {
	tip := chain.RequestCheckpoint{Block: head.Number.Uint64(), Hash: head.Hash()}
	if err := tip.Verify(ctx, market); err != nil {
		return fmt.Errorf("verify finalized request tip: %w", err)
	}
	for range maxPagesPerPass {
		var saved scanPosition
		if err := r.Store.View(ctx, func(tx store.Tx) error {
			var err error
			saved, err = r.position(tx)
			return err
		}); err != nil {
			return fmt.Errorf("read request scan position: %w", err)
		}
		next := r.Deployment
		if saved.hasCheckpoint {
			if err := saved.checkpoint.Verify(ctx, market); err != nil {
				return fmt.Errorf("resume finalized request scan: %w", err)
			}
			if saved.hasCursor {
				next = min(saved.next, saved.checkpoint.Block+1)
			}
		}
		if next > tip.Block {
			break
		}
		end := min(next+chain.ScanBlocks-1, tip.Block)
		scanned := tip
		if end < tip.Block {
			hash, err := market.BlockHash(ctx, end)
			if err != nil {
				return fmt.Errorf("%w: read scan end at block %d: %w", chain.ErrRequestHistory, end, err)
			}
			scanned = chain.RequestCheckpoint{Block: end, Hash: hash}
		}
		events, err := market.Requests(ctx, next, end)
		if err != nil {
			return fmt.Errorf("scan finalized requests: %w", err)
		}
		for _, event := range events {
			ok, err := market.Canonical(ctx, head, event)
			if err != nil || !ok {
				return errors.Join(fmt.Errorf("%w: index returned a nonfinalized log", chain.ErrRequestHistory), err)
			}
		}
		if scanned != tip {
			if err := scanned.Verify(ctx, market); err != nil {
				return fmt.Errorf("verify finalized request page: %w", err)
			}
		}
		if saved.hasCheckpoint {
			if err := saved.checkpoint.Verify(ctx, market); err != nil {
				return fmt.Errorf("recheck request checkpoint before indexing: %w", err)
			}
		}
		if scanned.Block >= saved.upgradeTip.Block {
			// The scan can take over verification only after checking the upgrade's history.
			verified := saved.checkpoint
			if scanned.Block == saved.upgradeTip.Block {
				verified = scanned
			}
			if err := saved.upgradeTip.VerifyUnlessCovered(ctx, market, verified); err != nil {
				return fmt.Errorf("verify funded purchase upgrade before advancing scan: %w", err)
			}
		}
		if err := tip.Verify(ctx, market); err != nil {
			return fmt.Errorf("recheck finalized request tip before indexing: %w", err)
		}
		if err := r.Store.Update(ctx, func(tx store.Tx) error {
			current, err := r.position(tx)
			if err != nil {
				return err
			}
			if current != saved {
				return nil
			}
			for _, event := range events {
				if err := r.indexRequest(tx, event); err != nil {
					return err
				}
			}
			if !saved.hasCheckpoint || scanned.Block >= saved.checkpoint.Block {
				if err := tx.Put(store.RequestCheckpointBucket, r.Scope, scanned); err != nil {
					return fmt.Errorf("save finalized scan checkpoint: %w", err)
				}
			}
			return tx.Put(store.RequestCursorBucket, r.Scope, end+1)
		}); err != nil {
			return fmt.Errorf("persist finalized request index: %w", err)
		}
	}
	return nil
}

func (r Requests) indexRequest(tx store.Tx, event chain.RequestEvent) error {
	key := requestKey(event)
	var prior chain.RequestEvent
	found, err := tx.Get(r.auditBucket(), key, &prior)
	if err != nil {
		return fmt.Errorf("read indexed request: %w", err)
	}
	if found {
		if !sameRequestOrigin(prior, event) {
			return fmt.Errorf("%w: request %s has a different indexed origin", chain.ErrRequestHistory, event.ID)
		}
		return nil
	}
	if err := tx.Put(r.auditBucket(), key, event); err != nil {
		return fmt.Errorf("index finalized request: %w", err)
	}
	for _, kind := range []workKind{hedgeWork, settleWork} {
		if err := tx.Put(r.workBucket(kind), key, event); err != nil {
			return fmt.Errorf("enqueue %s work: %w", kind, err)
		}
	}
	if err := tx.Put(r.enrollmentBucket(), key, true); err != nil {
		return fmt.Errorf("record request queue enrollment: %w", err)
	}
	return nil
}

// WorkFailures counts failed request handlers in a pass.
type WorkFailures struct{ Count uint64 }

func (e *WorkFailures) Error() string {
	return fmt.Sprintf("%d request actions failed", e.Count)
}

func runRequests(ctx context.Context, source Requests, market MarketReader, logger *slog.Logger, kind workKind,
	chainID *big.Int, marketAddress common.Address, handle func(context.Context, *types.Header, chain.RequestEvent) error,
) error {
	if err := chain.VerifyRequestHistory(ctx, source.Store, source.Scope, market); err != nil {
		return fmt.Errorf("open finalized request pass: %w", err)
	}
	finalized, err := market.Finalized(ctx)
	if err != nil {
		return fmt.Errorf("open finalized request pass: %w", err)
	}
	discoveryErr := source.index(ctx, market, finalized)
	if errors.Is(discoveryErr, chain.ErrRequestHistory) {
		return discoveryErr
	}
	var upgradeErr error
	if kind == hedgeWork {
		upgradeErr = source.upgradeFundedPurchases(ctx, market, finalized, chainID, marketAddress)
		if errors.Is(upgradeErr, chain.ErrRequestHistory) {
			return upgradeErr
		}
	}
	populationErr := source.reconcileLegacyWork(ctx, market, finalized, chainID, marketAddress)
	if errors.Is(populationErr, chain.ErrRequestHistory) {
		return populationErr
	}
	populationErr = errors.Join(upgradeErr, populationErr)
	events, err := store.Each[chain.RequestEvent](ctx, source.Store, source.workBucket(kind))
	if err != nil {
		return errors.Join(discoveryErr, populationErr, fmt.Errorf("read %s work queue: %w", kind, err))
	}
	workFailures := &WorkFailures{}
	var halted error
	for _, event := range events {
		if err := ctx.Err(); err != nil {
			halted = fmt.Errorf("stop finalized request pass: %w", err)
			break
		}
		if err := handle(ctx, finalized, event); err != nil && !chain.OnlyTxPending(err) {
			workFailures.Count++
			logger.WarnContext(ctx, "request action will retry", "request", event.ID.String(), "error", err)
		}
	}
	if workFailures.Count != 0 {
		return errors.Join(discoveryErr, populationErr, halted, workFailures)
	}
	return errors.Join(discoveryErr, populationErr, halted)
}

func checkOrigin(ctx context.Context, reader MarketReader, head *types.Header, event chain.RequestEvent) error {
	canonical, err := reader.Canonical(ctx, head, event)
	if err != nil {
		return fmt.Errorf("verify request origin: %w", err)
	}
	if !canonical {
		return fmt.Errorf("request %s is outside canonical finalized history", event.ID)
	}
	return nil
}

func sameRequestOrigin(a, b chain.RequestEvent) bool {
	return a.ID != nil && b.ID != nil && a.ID.Cmp(b.ID) == 0 &&
		a.BlockNumber == b.BlockNumber && a.BlockHash == b.BlockHash && a.LogIndex == b.LogIndex
}

func terminalRequest(status uint8) bool {
	return status == chain.RequestFunded || status == chain.RequestRejected || status == chain.RequestCancelled
}
