package chain

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/accounts/abi/bind/v2"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/ethclient"

	"github.com/crede-finance/elysium-contracts/keeper/internal/store"
)

// ErrTxPending means the account has a durable outstanding transaction.
var ErrTxPending = errors.New("sender has a keeper transaction awaiting inclusion")

// OnlyTxPending reports whether every cause in err signals nonce contention.
func OnlyTxPending(err error) bool {
	var joined interface{ Unwrap() []error }
	if errors.As(err, &joined) {
		causes := joined.Unwrap()
		return len(causes) > 0 && !slices.ContainsFunc(causes, func(cause error) bool { return !OnlyTxPending(cause) })
	}
	return errors.Is(err, ErrTxPending)
}

const (
	txBucket         = "pending-transactions"
	txSequenceBucket = "transaction-sequences"
	replacementAfter = 15 * time.Second
)

type payoffApproval struct {
	Market common.Address
	LoanID *big.Int
	Payoff *big.Int
}

type signedCandidate struct {
	Raw        []byte
	SignedAt   time.Time
	PriceBlock *big.Int
	Approval   *payoffApproval
}

// Keep the preferred candidate and its signed predecessors until the nonce is finalized.
type pendingTransaction struct {
	signedCandidate
	Previous     []signedCandidate
	Proposed     *signedCandidate
	Revision     uint64
	OriginalFees transactionFees
	Deployment   deploymentAnchor
	Scope        string
}

func (p pendingTransaction) hasProvenance() bool {
	return p.Scope != "" && p.Deployment.Hash != (common.Hash{})
}

func newCandidate(signed *types.Transaction, approval *payoffApproval, head *types.Header) (signedCandidate, error) {
	raw, err := signed.MarshalBinary()
	if err != nil {
		return signedCandidate{}, fmt.Errorf("encode keeper transaction: %w", err)
	}
	return signedCandidate{Raw: raw, SignedAt: time.Now().UTC(), PriceBlock: head.Number, Approval: approval}, nil
}

// UnmarshalJSON also reads entries written when the journal stored only signed bytes.
func (p *pendingTransaction) UnmarshalJSON(raw []byte) error {
	if len(raw) > 0 && raw[0] == '"' {
		if err := json.Unmarshal(raw, &p.Raw); err != nil {
			return fmt.Errorf("decode legacy transaction: %w", err)
		}
		return nil
	}
	type current pendingTransaction
	if err := json.Unmarshal(raw, (*current)(p)); err != nil {
		return fmt.Errorf("decode transaction journal entry: %w", err)
	}
	return nil
}

func (c *Client) send(ctx context.Context, key *ecdsa.PrivateKey, target common.Address, data []byte) error {
	return c.sendAction(ctx, key, target, data, nil)
}

// sendAction commits the signed bytes and any approval context before submission.
func (c *Client) sendAction(ctx context.Context, key *ecdsa.PrivateKey, target common.Address, data []byte,
	approval *payoffApproval,
) error {
	if key == nil {
		return errors.New("transaction key is unavailable")
	}
	if err := VerifyRequestHistory(ctx, c.store, c.Scope, c); err != nil {
		return err
	}
	opts := bind.NewKeyedTransactor(key, c.ChainID)
	slot := c.txSlot(opts.From)
	var sequence uint64
	if err := c.store.View(ctx, func(tx store.Tx) error {
		if tx.Has(txBucket, slot) {
			return ErrTxPending
		}
		if _, err := tx.Get(txSequenceBucket, slot, &sequence); err != nil {
			return fmt.Errorf("read sender transaction sequence: %w", err)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("check transaction journal: %w", err)
	}

	head, err := c.Head(ctx)
	if err != nil {
		return err
	}
	nonce, err := c.nonceAt(ctx, opts.From, head)
	if err != nil {
		return err
	}
	archive := archiveBucket(slot)
	var firstJournaled uint64
	if err := c.store.View(ctx, func(tx store.Tx) error {
		if tx.Has(txBucket, slot) || tx.LastKey(archive) >= nonceKey(nonce) {
			return ErrTxPending
		}
		var err error
		firstJournaled, err = firstJournaledNonce(tx, archive, nonce)
		return err
	}); err != nil {
		return fmt.Errorf("check transaction predecessors: %w", err)
	}
	confirmedNonce, err := c.checkPredecessors(ctx, opts.From, nonce, firstJournaled, head)
	if err != nil {
		return err
	}

	rpcCtx, cancel := c.bounded(ctx)
	defer cancel()
	pendingNonce, err := c.RPC.PendingNonceAt(rpcCtx, opts.From)
	if err != nil {
		return fmt.Errorf("read pending sender nonce: %w", err)
	}
	if pendingNonce != nonce {
		return ErrTxPending
	}
	opts.Nonce = new(big.Int).SetUint64(nonce)
	opts.Context = rpcCtx
	opts.NoSend = true
	backend := bufferedEstimator{Client: c.RPC, gasLimit: head.GasLimit}
	bound := bind.NewBoundContract(target, abi.ABI{}, c.RPC, backend, c.RPC)
	signed, err := bind.Transact(bound, opts, data)
	if err != nil {
		return fmt.Errorf("prepare keeper transaction: %w", err)
	}
	candidate, err := newCandidate(signed, approval, head)
	if err != nil {
		return err
	}

	err = c.store.Update(ctx, func(tx store.Tx) error {
		var current uint64
		if _, err := tx.Get(txSequenceBucket, slot, &current); err != nil {
			return fmt.Errorf("recheck sender transaction sequence: %w", err)
		}
		// The sequence also detects a competing signer whose transaction was
		// journaled, mined and pruned while this transaction was being prepared.
		if current != sequence || tx.Has(txBucket, slot) || tx.LastKey(archive) >= nonceKey(nonce) {
			return ErrTxPending
		}
		firstJournaled, err := firstJournaledNonce(tx, archive, nonce)
		if err != nil {
			return err
		}
		if firstJournaled > confirmedNonce {
			return ErrTxPending
		}
		if err := tx.Put(txSequenceBucket, slot, sequence+1); err != nil {
			return fmt.Errorf("advance sender transaction sequence: %w", err)
		}
		return tx.Put(txBucket, slot, pendingTransaction{
			signedCandidate: candidate, OriginalFees: feesOf(signed), Deployment: c.anchor, Scope: c.Scope,
		})
	})
	if err != nil {
		return fmt.Errorf("journal keeper transaction: %w", err)
	}
	return c.broadcast(ctx, signed)
}

type bufferedEstimator struct {
	*ethclient.Client
	gasLimit uint64
}

func (b bufferedEstimator) EstimateGas(ctx context.Context, msg ethereum.CallMsg) (uint64, error) {
	limit, err := b.Client.EstimateGas(ctx, msg)
	if err != nil {
		return 0, fmt.Errorf("estimate keeper gas: %w", err)
	}
	return bufferedGas(limit, b.gasLimit), nil
}

func bufferedGas(estimate, blockLimit uint64) uint64 {
	// Round the 20% buffer up, then cap the buffer at the block gas limit.
	if estimate >= blockLimit {
		return estimate
	}
	extra := estimate / 5
	if estimate%5 != 0 {
		extra++
	}
	return estimate + min(extra, blockLimit-estimate)
}

func firstJournaledNonce(tx store.Tx, archive string, nonce uint64) (uint64, error) {
	for nonce > 0 {
		var entry pendingTransaction
		found, err := tx.Get(archive, nonceKey(nonce-1), &entry)
		if err != nil {
			return 0, fmt.Errorf("read journaled predecessor: %w", err)
		}
		if !found || !entry.hasProvenance() {
			break
		}
		nonce--
	}
	return nonce, nil
}

func (c *Client) checkPredecessors(ctx context.Context, sender common.Address, nonce, firstJournaled uint64,
	head *types.Header,
) (uint64, error) {
	// A finalized nonce above the highest missing predecessor proves all earlier
	// predecessors are finalized too.
	if firstJournaled == 0 {
		return 0, nil
	}
	finalized, err := c.Finalized(ctx)
	if err != nil {
		return 0, fmt.Errorf("read finality before signing: %w", err)
	}
	if finalized.Number.Cmp(head.Number) > 0 {
		return 0, ErrTxPending
	}
	first, err := c.nonceAt(ctx, sender, finalized)
	if err != nil {
		return 0, err
	}
	if first > nonce {
		return 0, ErrTxPending
	}
	if first < firstJournaled {
		return 0, fmt.Errorf("waiting for external nonce %d to finalize: %w", firstJournaled-1, ErrTxPending)
	}
	return first, nil
}

func (c *Client) txSlot(from common.Address) string {
	// The account nonce is global on this chain. All commands for one deployment share a state file.
	return c.ChainID.String() + "/" + c.genesis.Hex() + "/" + from.Hex()
}

func archiveBucket(slot string) string { return "unfinalized-transactions/" + slot }

// Fixed width keeps the bucket keys in numeric nonce order.
func nonceKey(nonce uint64) string { return fmt.Sprintf("%016x", nonce) }

func (c *Client) nonceAt(ctx context.Context, from common.Address, head *types.Header) (uint64, error) {
	call, cancel := c.bounded(ctx)
	defer cancel()
	nonce, err := c.RPC.NonceAtHash(call, from, head.Hash())
	if err != nil {
		return 0, fmt.Errorf("read sender nonce at block %s: %w", head.Number, err)
	}
	return nonce, nil
}

func (c *Client) broadcast(ctx context.Context, signed *types.Transaction) error {
	ctx, cancel := c.bounded(ctx)
	defer cancel()
	if err := c.RPC.SendTransaction(ctx, signed); err != nil {
		return fmt.Errorf("submit keeper transaction %s: %w", signed.Hash(), err)
	}
	return nil
}
