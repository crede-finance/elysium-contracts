package chain

import (
	"context"
	"errors"
	"fmt"
	"math/big"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"

	"github.com/crede-finance/elysium-contracts/keeper/internal/store"
)

// ErrRequestHistory prevents all keeper actions until the stored scan can be verified.
var ErrRequestHistory = errors.New("keeper request history cannot be verified")

// RequestCheckpoint identifies a finalized block used to verify request history.
type RequestCheckpoint struct {
	Block uint64
	Hash  common.Hash
}

type requestHistoryReader interface {
	Head(context.Context) (*types.Header, error)
	BlockHash(context.Context, uint64) (common.Hash, error)
	Canonical(context.Context, *types.Header, RequestEvent) (bool, error)
}

// BlockHash reads the canonical block hash at a given height.
func (c *Client) BlockHash(ctx context.Context, block uint64) (common.Hash, error) {
	head, err := c.header(ctx, new(big.Int).SetUint64(block))
	if err != nil {
		return common.Hash{}, err
	}
	return head.Hash(), nil
}

// Verify compares the saved block hash with the RPC's canonical block.
func (p RequestCheckpoint) Verify(ctx context.Context, reader requestHistoryReader) error {
	hash, err := reader.BlockHash(ctx, p.Block)
	if err != nil {
		return fmt.Errorf("%w at block %d: %w", ErrRequestHistory, p.Block, err)
	}
	if p.Hash == (common.Hash{}) || hash != p.Hash {
		return fmt.Errorf("%w: block %d was %s and is now %s", ErrRequestHistory, p.Block, p.Hash, hash)
	}
	return nil
}

// VerifyUnlessCovered checks a supplemental checkpoint until a verified scan checkpoint covers it.
func (p RequestCheckpoint) VerifyUnlessCovered(ctx context.Context, reader requestHistoryReader, scanned RequestCheckpoint) error {
	if p.Hash == (common.Hash{}) {
		return nil
	}
	if scanned.Hash != (common.Hash{}) && scanned.Block >= p.Block {
		if scanned.Block == p.Block && scanned.Hash != p.Hash {
			return fmt.Errorf("%w: scan and upgrade disagree at block %d (%s and %s)", ErrRequestHistory, p.Block, scanned.Hash, p.Hash)
		}
		return nil
	}
	return p.Verify(ctx, reader)
}

// FundedPurchaseUpgradeTip reads the finalized anchor committed with the purchase upgrade's progress.
func FundedPurchaseUpgradeTip(tx store.Tx, scope string) (RequestCheckpoint, error) {
	var progress struct{ Tip RequestCheckpoint }
	if _, err := tx.Get(store.FundedPurchaseUpgradeBucket, scope, &progress); err != nil {
		return RequestCheckpoint{}, fmt.Errorf("%w: read funded purchase upgrade checkpoint: %w", ErrRequestHistory, err)
	}
	return progress.Tip, nil
}

// VerifyRequestHistory checks the saved chain identity before doing work. Old
// databases have only block numbers, so verify their known origins while the
// index rescans to establish a checkpoint.
func VerifyRequestHistory(ctx context.Context, db store.Store, scope string, reader requestHistoryReader) error {
	var checkpoint, upgradeTip RequestCheckpoint
	var found bool
	if err := db.View(ctx, func(tx store.Tx) error {
		var err error
		found, err = tx.Get(store.RequestCheckpointBucket, scope, &checkpoint)
		if err != nil {
			return fmt.Errorf("read request scan position: %w", err)
		}
		upgradeTip, err = FundedPurchaseUpgradeTip(tx, scope)
		return err
	}); err != nil {
		return fmt.Errorf("%w: read scan checkpoint: %w", ErrRequestHistory, err)
	}
	if found {
		if err := checkpoint.Verify(ctx, reader); err != nil {
			return err
		}
	}
	if err := upgradeTip.VerifyUnlessCovered(ctx, reader, checkpoint); err != nil {
		return fmt.Errorf("verify funded purchase upgrade checkpoint: %w", err)
	}
	if found {
		return nil
	}
	origins, err := requestOrigins(ctx, db, scope)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrRequestHistory, err)
	}
	if len(origins) == 0 {
		return nil
	}
	head, err := reader.Head(ctx)
	if err != nil {
		return fmt.Errorf("%w: read head for legacy origins: %w", ErrRequestHistory, err)
	}
	verified := make(map[RequestCheckpoint]bool)
	var newest RequestCheckpoint
	for _, origin := range origins {
		block := RequestCheckpoint{Block: origin.BlockNumber, Hash: origin.BlockHash}
		if verified[block] {
			continue
		}
		canonical, err := reader.Canonical(ctx, head, origin)
		if err != nil {
			return fmt.Errorf("%w: verify legacy request block %d: %w", ErrRequestHistory, block.Block, err)
		}
		if !canonical {
			return fmt.Errorf("%w: legacy request block %d is outside canonical history", ErrRequestHistory, block.Block)
		}
		verified[block] = true
		if newest.Hash == (common.Hash{}) || block.Block > newest.Block {
			newest = block
		}
	}
	// Anchor any later audit records during the rescan of an earlier range.
	// A height-only legacy cursor cannot establish where to resume scanning.
	if err := db.Update(ctx, func(tx store.Tx) error {
		found, err := tx.Get(store.RequestCheckpointBucket, scope, &checkpoint)
		if err != nil {
			return fmt.Errorf("read concurrently established checkpoint: %w", err)
		}
		if found {
			return nil
		}
		checkpoint = newest
		if err := tx.Put(store.RequestCheckpointBucket, scope, checkpoint); err != nil {
			return fmt.Errorf("anchor legacy request history: %w", err)
		}
		return tx.Delete(store.RequestCursorBucket, scope)
	}); err != nil {
		return fmt.Errorf("%w: %w", ErrRequestHistory, err)
	}
	return checkpoint.Verify(ctx, reader)
}

func requestOrigins(ctx context.Context, db store.Store, scope string) ([]RequestEvent, error) {
	events, err := store.Each[RequestEvent](ctx, db, "finalized-requests/"+scope)
	if err != nil {
		return nil, fmt.Errorf("read request origins: %w", err)
	}
	purchases, err := store.Each[struct{ Origin RequestEvent }](ctx, db, "hedge-purchases/"+scope)
	if err != nil {
		return nil, fmt.Errorf("read purchase origins: %w", err)
	}
	for _, purchase := range purchases {
		events = append(events, purchase.Origin)
	}
	return events, nil
}
