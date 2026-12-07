package chain

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/accounts/abi/bind/v2"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/ethereum/go-ethereum/rpc"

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

type journalKey struct{ bucket, key string }

func (p signedCandidate) decode() (*types.Transaction, error) {
	var signed types.Transaction
	if err := signed.UnmarshalBinary(p.Raw); err != nil {
		return nil, fmt.Errorf("decode signed keeper transaction: %w", err)
	}
	return &signed, nil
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

// ResumeTransactions reconciles journaled nonces and replaces stalled transactions after revalidating their actions.
func (c *Client) ResumeTransactions(ctx context.Context, includeSigner bool) error {
	if err := VerifyRequestHistory(ctx, c.store, c.Scope, c); err != nil {
		return err
	}
	err := c.resume(ctx, c.txKey)
	if includeSigner && c.Signer != c.Sender {
		err = errors.Join(err, c.resume(ctx, c.signerKey))
	}
	return err
}

func archiveBucket(slot string) string { return "unfinalized-transactions/" + slot }

// Fixed width keeps the bucket keys in numeric nonce order.
func nonceKey(nonce uint64) string { return fmt.Sprintf("%016x", nonce) }

func (c *Client) resume(ctx context.Context, key *ecdsa.PrivateKey) error {
	if key == nil {
		return nil
	}
	from := addressOf(key)
	slot := c.txSlot(from)
	var active pendingTransaction
	var hasActive bool
	var lastArchived string
	var newestArchived pendingTransaction
	if err := c.store.View(ctx, func(tx store.Tx) error {
		var err error
		hasActive, err = tx.Get(txBucket, slot, &active)
		lastArchived = tx.LastKey(archiveBucket(slot))
		if err != nil {
			return fmt.Errorf("read active journal: %w", err)
		}
		if lastArchived != "" {
			if _, err := tx.Get(archiveBucket(slot), lastArchived, &newestArchived); err != nil {
				return fmt.Errorf("read latest archived journal entry: %w", err)
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("read keeper sender journal: %w", err)
	}
	if !hasActive && lastArchived == "" {
		return nil
	}
	head, err := c.Head(ctx)
	if err != nil {
		return err
	}
	if hasActive {
		if orphaned, err := c.quarantineIfOrphaned(ctx, head, journalKey{txBucket, slot}, active); err != nil || orphaned {
			return err
		}
	}
	if lastArchived != "" {
		loc := journalKey{archiveBucket(slot), lastArchived}
		if orphaned, err := c.quarantineIfOrphaned(ctx, head, loc, newestArchived); err != nil || orphaned {
			return err
		}
	}
	nonce, err := c.nonceAt(ctx, from, head)
	if err != nil {
		return err
	}
	var pruneErr error
	if lastArchived != "" {
		pruneErr = c.pruneFinalized(ctx, slot, from, nonce)
	}
	if hasActive {
		signed, err := active.decode()
		if err != nil {
			return errors.Join(pruneErr, err)
		}
		loc := journalKey{txBucket, slot}
		switch {
		case nonce > signed.Nonce():
			return errors.Join(pruneErr, c.archiveActive(ctx, loc, active, signed))
		case nonce == signed.Nonce():
			return errors.Join(pruneErr, c.recoverNonce(ctx, loc, head, key, active, signed))
		}
	}

	// The latest state may have rolled back past a previously included predecessor.
	loc := journalKey{archiveBucket(slot), nonceKey(nonce)}
	predecessor, found, err := store.Read[pendingTransaction](ctx, c.store, loc.bucket, loc.key)
	if err != nil {
		return errors.Join(pruneErr, err)
	}
	if !found {
		if hasActive || lastArchived > loc.key {
			return errors.Join(pruneErr, fmt.Errorf("no signed keeper transaction for missing predecessor nonce %d", nonce))
		}
		return pruneErr
	}
	if orphaned, err := c.quarantineIfOrphaned(ctx, head, loc, predecessor); err != nil || orphaned {
		return errors.Join(pruneErr, err)
	}
	signed, err := predecessor.decode()
	if err != nil {
		return errors.Join(pruneErr, err)
	}
	return errors.Join(pruneErr, c.recoverNonce(ctx, loc, head, key, predecessor, signed))
}

func (c *Client) quarantineIfOrphaned(ctx context.Context, head *types.Header, loc journalKey, entry pendingTransaction) (bool, error) {
	anchor := entry.Deployment
	parts := strings.Split(entry.Scope, "/")
	scopeMatches := len(parts) == 4 && parts[0] == c.ChainID.String() && common.IsHexAddress(parts[1]) &&
		parts[2] == c.genesis.Hex() && parts[3] == anchor.Hash.Hex()
	if entry.hasProvenance() && scopeMatches && anchor.Block <= head.Number.Uint64() {
		header, err := c.header(ctx, new(big.Int).SetUint64(anchor.Block))
		if err != nil {
			return false, err
		}
		if header.Hash() == anchor.Hash {
			if err := VerifyRequestHistory(ctx, c.store, entry.Scope, c); err != nil {
				return false, fmt.Errorf("verify journal origin %s: %w", entry.Scope, err)
			}
			return false, nil
		}
	}
	_, err := c.updateTransaction(ctx, loc, entry, func(tx store.Tx) error {
		if err := preserveOrphan(tx, loc, entry); err != nil {
			return err
		}
		return tx.Delete(loc.bucket, loc.key)
	})
	return true, err
}

func preserveOrphan(tx store.Tx, loc journalKey, entry pendingTransaction) error {
	key := fmt.Sprintf("%s/%s/%s/%d", entry.Deployment.Hash, loc.key, crypto.Keccak256Hash(entry.Raw), entry.Revision)
	if err := tx.Put("orphaned-transactions/"+loc.bucket, key, entry); err != nil {
		return fmt.Errorf("preserve orphaned keeper journal entry: %w", err)
	}
	return nil
}

func (c *Client) nonceAt(ctx context.Context, from common.Address, head *types.Header) (uint64, error) {
	call, cancel := c.bounded(ctx)
	defer cancel()
	nonce, err := c.RPC.NonceAtHash(call, from, head.Hash())
	if err != nil {
		return 0, fmt.Errorf("read sender nonce at block %s: %w", head.Number, err)
	}
	return nonce, nil
}

func (c *Client) pruneFinalized(ctx context.Context, slot string, from common.Address, latestNonce uint64) error {
	head, err := c.Finalized(ctx)
	if err != nil {
		return fmt.Errorf("read finality for keeper journal: %w", err)
	}
	nonce, err := c.nonceAt(ctx, from, head)
	if err != nil {
		return err
	}
	if nonce > latestNonce {
		return errors.New("finalized sender nonce exceeds the latest sender nonce")
	}
	if err := c.store.Update(ctx, func(tx store.Tx) error {
		archive := archiveBucket(slot)
		return tx.DeleteBefore(archive, nonceKey(nonce), func(key string) error {
			var entry pendingTransaction
			if _, err := tx.Get(archive, key, &entry); err != nil {
				return fmt.Errorf("read archived transaction before pruning: %w", err)
			}
			if !entry.hasProvenance() {
				return preserveOrphan(tx, journalKey{archive, key}, entry)
			}
			return nil
		})
	}); err != nil {
		return fmt.Errorf("prune finalized transaction history: %w", err)
	}
	return nil
}

func (c *Client) archiveActive(ctx context.Context, loc journalKey, entry pendingTransaction, signed *types.Transaction) error {
	updated, err := c.updateTransaction(ctx, loc, entry, func(tx store.Tx) error {
		if err := tx.Put(archiveBucket(loc.key), nonceKey(signed.Nonce()), entry); err != nil {
			return fmt.Errorf("retain included transaction until finality: %w", err)
		}
		return tx.Delete(loc.bucket, loc.key)
	})
	if err != nil || !updated {
		return err
	}
	// The nonce already advanced. A receipt is useful for diagnostics, but its availability
	// does not control whether the signed bytes remain recoverable.
	for _, candidate := range entry.replayCandidates() {
		decoded, err := candidate.decode()
		if err != nil {
			return err
		}
		call, cancel := c.bounded(ctx)
		receipt, err := c.RPC.TransactionReceipt(call, decoded.Hash())
		cancel()
		if errors.Is(err, ethereum.NotFound) {
			continue
		}
		if err != nil {
			return fmt.Errorf("read consumed transaction receipt: %w", err)
		}
		if receipt.Status != types.ReceiptStatusSuccessful {
			return fmt.Errorf("keeper transaction %s reverted", decoded.Hash())
		}
		return nil
	}
	return fmt.Errorf("nonce %d advanced without a receipt for a keeper candidate", signed.Nonce())
}

func (c *Client) transactionStatus(ctx context.Context, hash common.Hash) (known, pending bool, err error) {
	call, cancel := c.bounded(ctx)
	defer cancel()
	_, pending, err = c.RPC.TransactionByHash(call, hash)
	if errors.Is(err, ethereum.NotFound) {
		return false, false, nil
	}
	if err != nil {
		return false, false, fmt.Errorf("read keeper transaction %s: %w", hash, err)
	}
	return true, pending, nil
}

type pendingBid struct {
	signed   *types.Transaction
	signedAt time.Time
}

func (c *Client) findPendingBid(ctx context.Context, entry pendingTransaction, preferred *types.Transaction) (*pendingBid, bool, error) {
	known, pending, err := c.transactionStatus(ctx, preferred.Hash())
	if err != nil {
		return nil, false, err
	}
	if pending {
		return &pendingBid{preferred, entry.SignedAt}, false, nil
	}
	included := known
	for _, retained := range slices.Backward(entry.Previous) {
		signed, err := retained.decode()
		if err != nil {
			return nil, false, err
		}
		known, pending, err := c.transactionStatus(ctx, signed.Hash())
		if err != nil {
			return nil, false, err
		}
		if pending {
			return &pendingBid{signed, retained.SignedAt}, false, nil
		}
		included = included || known
	}
	return nil, included, nil
}

func (c *Client) recoverNonce(ctx context.Context, loc journalKey, head *types.Header, key *ecdsa.PrivateKey,
	entry pendingTransaction, signed *types.Transaction,
) error {
	from := addressOf(key)
	var proposal *types.Transaction
	if entry.Proposed != nil {
		var err error
		proposal, err = entry.Proposed.decode()
		if err != nil {
			return err
		}
		known, pending, err := c.transactionStatus(ctx, proposal.Hash())
		if err != nil {
			return err
		}
		if known {
			entry, err = c.promoteReplacement(ctx, loc, entry)
			if err != nil || !pending || !isCancellation(proposal, from) {
				return err
			}
			signed, proposal = proposal, nil
		}
	}
	bid, included, err := c.findPendingBid(ctx, entry, signed)
	if err != nil {
		return err
	}
	if included {
		// Inclusion may have raced the pinned nonce read.
		return nil
	}
	var pending *types.Transaction
	priced, signedAt := signed, entry.SignedAt
	if bid != nil {
		pending = bid.signed
		priced, signedAt = bid.signed, bid.signedAt
	}
	underpriced := underpricedAt(head, priced)
	replace := underpriced || time.Since(signedAt) >= replacementAfter
	canReprice := entry.canReprice(head.Number)
	resend := proposal != nil && meetsReplacementMinimum(proposal, pending)
	pendingCancellation := pending != nil && isCancellation(pending, from)
	if !resend && pending != nil && (!canReprice || (!replace && !pendingCancellation)) {
		return ErrTxPending
	}

	call, cancel := c.bounded(ctx)
	balance, err := c.RPC.BalanceAtHash(call, from, head.Hash())
	cancel()
	if err != nil {
		return fmt.Errorf("read sender balance before recovery: %w", err)
	}
	original, err := entry.originalFees()
	if err != nil {
		return err
	}
	action, approval, err := entry.actionForRecovery(signed, from)
	if err != nil {
		return err
	}
	actionValid, err := c.actionStillValid(ctx, head, from, action, approval)
	if err != nil {
		return err
	}
	var requiredGas uint64
	if actionValid {
		requiredGas, err = c.replayGas(ctx, head, from, action)
		if err != nil {
			return err
		}
		if requiredGas > action.Gas() {
			replace = true
		}
	}
	// A restored action can replace a pending cancellation as soon as the
	// chain advances. The cooldown still applies to fee-only increases.
	replace = replace || (pendingCancellation && actionValid)

	var resendErr error
	if resend && c.canReplayAt(head, proposal, balance, original) {
		valid, err := c.replayStillValid(ctx, head, from, proposal, entry.Proposed.Approval, actionValid)
		if err != nil {
			return err
		}
		if valid {
			// Resend the exact proposal after an interrupted broadcast, even on the
			// signing block. Block progress is required only to sign a new bid.
			resendErr = c.broadcast(ctx, proposal)
			if resendErr == nil {
				_, err := c.promoteReplacement(ctx, loc, entry)
				return err
			}
		}
	}
	if pending != nil && (!replace || !canReprice) {
		if resendErr != nil {
			return resendErr
		}
		return ErrTxPending
	}

	if pending == nil && actionValid && action.Gas() >= requiredGas &&
		!underpricedAt(head, action) && c.canReplayAt(head, action, balance, original) {
		// A dropped transaction can still be accepted at its original price.
		if err := c.broadcast(ctx, action); err == nil {
			return nil
		}
	}
	var replacementErr error
	if (replace || !actionValid) && canReprice {
		replacement, err := c.replace(ctx, head, key, action, original, balance, pending, actionValid, requiredGas)
		if err != nil {
			replacementErr = err
		} else {
			if !actionValid {
				approval = nil
			}
			replacementErr = c.submitReplacement(ctx, loc, entry, replacement, approval, head, original)
			if replacementErr == nil {
				return nil
			}
		}
	}
	recoveryErr := errors.Join(resendErr, replacementErr)
	if pending != nil {
		if recoveryErr != nil {
			return recoveryErr
		}
		return ErrTxPending
	}
	// The saved proposal was considered before repricing. Other retained bytes
	// can still be replayed when the nonce has no pending bid.
	entry.Proposed = nil
	replayErr := c.replayAffordable(ctx, head, from, entry, balance, original, actionValid)
	if replayErr == nil {
		return nil
	}
	if !canReprice && recoveryErr == nil {
		return ErrTxPending
	}
	return errors.Join(recoveryErr, replayErr)
}

func meetsReplacementMinimum(proposal, pending *types.Transaction) bool {
	return pending == nil || (proposal.GasFeeCap().Cmp(replacementMinimum(pending.GasFeeCap())) >= 0 &&
		proposal.GasTipCap().Cmp(replacementMinimum(pending.GasTipCap())) >= 0)
}

func (c *Client) canReplayAt(head *types.Header, signed *types.Transaction, balance *big.Int, original transactionFees) bool {
	return signed.Cost().Cmp(balance) <= 0 && withinRecoveryFeeCeilings(head, signed, original, c.recoveryTipFloor())
}

func isCancellation(signed *types.Transaction, sender common.Address) bool {
	to := signed.To()
	return to != nil && *to == sender && len(signed.Data()) == 0 && signed.Value().Sign() == 0
}

func (p pendingTransaction) actionForRecovery(preferred *types.Transaction, sender common.Address) (*types.Transaction, *payoffApproval, error) {
	if !isCancellation(preferred, sender) {
		return preferred, p.Approval, nil
	}
	// Acknowledging a cancellation can make it preferred. The journal still
	// holds the action it was signed to displace.
	for _, candidate := range p.replayCandidates() {
		signed, err := candidate.decode()
		if err != nil {
			return nil, nil, err
		}
		if !isCancellation(signed, sender) {
			return signed, candidate.Approval, nil
		}
	}
	return nil, nil, errors.New("cannot revalidate cancellation without its original keeper action")
}

func (c *Client) replayStillValid(ctx context.Context, head *types.Header, sender common.Address,
	signed *types.Transaction, approval *payoffApproval, actionValid bool,
) (bool, error) {
	if actionValid && isCancellation(signed, sender) {
		return false, nil
	}
	valid, err := c.actionStillValid(ctx, head, sender, signed, approval)
	if err != nil || !valid {
		return valid, err
	}
	gas, err := c.replayGas(ctx, head, sender, signed)
	return err == nil && signed.Gas() >= gas, err
}

func (c *Client) replayGas(ctx context.Context, head *types.Header, sender common.Address, signed *types.Transaction) (uint64, error) {
	if isCancellation(signed, sender) {
		return 21_000, nil
	}
	call, cancel := c.bounded(ctx)
	defer cancel()
	gas, err := c.RPC.EstimateGasAtBlock(call, ethereum.CallMsg{
		From: sender, To: signed.To(), Value: signed.Value(), Data: signed.Data(), AccessList: signed.AccessList(),
	}, head.Number)
	if err != nil {
		return 0, fmt.Errorf("estimate gas for journaled action at block %s: %w", head.Number, err)
	}
	return gas, nil
}

func (p pendingTransaction) canReprice(block *big.Int) bool {
	return (p.PriceBlock == nil || block.Cmp(p.PriceBlock) > 0) &&
		(p.Proposed == nil || p.Proposed.PriceBlock == nil || block.Cmp(p.Proposed.PriceBlock) > 0)
}

func (p pendingTransaction) replayCandidates() []signedCandidate {
	candidates := []signedCandidate{p.signedCandidate}
	if p.Proposed != nil {
		candidates = append(candidates, *p.Proposed)
	}
	for i := len(p.Previous) - 1; i >= 0; i-- {
		candidates = append(candidates, p.Previous[i])
	}
	return candidates
}

func (c *Client) replayAffordable(ctx context.Context, head *types.Header, sender common.Address,
	entry pendingTransaction, balance *big.Int, original transactionFees, actionValid bool,
) error {
	var result error
	for _, candidate := range entry.replayCandidates() {
		signed, err := candidate.decode()
		if err != nil {
			return err
		}
		if !c.canReplayAt(head, signed, balance, original) {
			continue
		}
		valid, err := c.replayStillValid(ctx, head, sender, signed, candidate.Approval, actionValid)
		if err != nil {
			return err
		}
		if !valid {
			continue
		}
		if err := c.broadcast(ctx, signed); err != nil {
			result = errors.Join(result, err)
			continue
		}
		return nil
	}
	return errors.Join(result, errors.New("no affordable valid signed candidate can be replayed"))
}

func (c *Client) submitReplacement(ctx context.Context, loc journalKey, entry pendingTransaction,
	signed *types.Transaction, approval *payoffApproval, head *types.Header, original transactionFees,
) error {
	candidate, err := newCandidate(signed, approval, head)
	if err != nil {
		return err
	}
	if entry.Proposed == nil || !bytes.Equal(entry.Proposed.Raw, candidate.Raw) {
		next := entry
		if next.Proposed != nil {
			next.Previous = append(next.Previous, *next.Proposed)
		}
		next.Proposed = &candidate
		next.OriginalFees = original
		entry, err = c.writeTransaction(ctx, loc, entry, next)
		if err != nil {
			return err
		}
	}
	if err := c.broadcast(ctx, signed); err != nil {
		// Keep the proposal for reconciliation after a timeout or crash, and leave the
		// previous candidate as the fee baseline until a node acknowledges the proposal.
		return err
	}
	_, err = c.promoteReplacement(ctx, loc, entry)
	return err
}

func (c *Client) promoteReplacement(ctx context.Context, loc journalKey, entry pendingTransaction) (pendingTransaction, error) {
	next := entry
	next.Previous = append(next.Previous, entry.signedCandidate)
	next.signedCandidate, next.Proposed = *entry.Proposed, nil
	return c.writeTransaction(ctx, loc, entry, next)
}

func (c *Client) writeTransaction(ctx context.Context, loc journalKey, prior, next pendingTransaction) (pendingTransaction, error) {
	next.Revision = prior.Revision + 1
	updated, err := c.updateTransaction(ctx, loc, prior, func(tx store.Tx) error {
		return tx.Put(loc.bucket, loc.key, next)
	})
	if err != nil {
		return prior, err
	}
	if !updated {
		return prior, ErrTxPending
	}
	return next, nil
}

func (c *Client) updateTransaction(ctx context.Context, loc journalKey, prior pendingTransaction, update func(store.Tx) error) (bool, error) {
	var updated bool
	err := c.store.Update(ctx, func(tx store.Tx) error {
		var current pendingTransaction
		found, err := tx.Get(loc.bucket, loc.key, &current)
		if err != nil {
			return fmt.Errorf("read outstanding journal entry: %w", err)
		}
		if !found || current.Revision != prior.Revision || !bytes.Equal(prior.Raw, current.Raw) {
			return nil
		}
		if err := update(tx); err != nil {
			return err
		}
		updated = true
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("update outstanding journal entry: %w", err)
	}
	return updated, nil
}

func underpricedAt(head *types.Header, signed *types.Transaction) bool {
	if head.BaseFee == nil {
		return false
	}
	required := head.BaseFee
	if signed.Type() == types.DynamicFeeTxType {
		required = new(big.Int).Add(required, signed.GasTipCap())
	}
	return signed.GasFeeCap().Cmp(required) < 0
}

func (c *Client) actionStillValid(ctx context.Context, head *types.Header, from common.Address, signed *types.Transaction,
	approval *payoffApproval,
) (bool, error) {
	if approval != nil {
		return c.approvalStillNeeded(ctx, head, from, signed, approval)
	}
	// Older approvals carry no loan ID. Retire them so the settlekeeper reevaluates the current payoff.
	to := signed.To()
	if to != nil && *to == c.tokenAddress && bytes.HasPrefix(signed.Data(), c.tokenABI.PackApprove(c.Market, common.Big0)[:4]) {
		return false, nil
	}
	call, cancel := c.bounded(ctx)
	defer cancel()
	_, err := c.RPC.CallContractAtHash(call, ethereum.CallMsg{
		From: from, To: to, Value: signed.Value(), Data: signed.Data(), AccessList: signed.AccessList(),
	}, head.Hash())
	if err == nil {
		return true, nil
	}
	if _, ok := revertData(err); ok {
		return false, nil
	}
	var rpcErr rpc.Error
	if strings.HasPrefix(strings.ToLower(err.Error()), "execution reverted") ||
		(errors.As(err, &rpcErr) && rpcErr.ErrorCode() == 3) {
		return false, nil
	}
	return false, fmt.Errorf("revalidate pending keeper action: %w", err)
}

var markNotNewerSelector = crypto.Keccak256([]byte("MarkNotNewer(uint64,uint64)"))[:4]

func revertData(err error) ([]byte, bool) {
	if data, ok := ethclient.RevertErrorData(err); ok {
		return data, true
	}
	// Some providers attach revert data to a server error such as -32000.
	var dataErr rpc.DataError
	if errors.As(err, &dataErr) {
		if raw, ok := dataErr.ErrorData().(string); ok {
			if data, decodeErr := hexutil.Decode(raw); decodeErr == nil && len(data) >= 4 && (len(data)-4)%32 == 0 {
				return data, true
			}
		}
	}
	return nil, false
}

func (c *Client) approvalStillNeeded(ctx context.Context, head *types.Header, from common.Address, signed *types.Transaction,
	action *payoffApproval,
) (bool, error) {
	target := signed.To()
	if target == nil || action.LoanID == nil || action.Payoff == nil || action.Payoff.Sign() <= 0 {
		return false, errors.New("invalid pending payoff approval")
	}
	market := c.marketABI.Instance(c.RPC, action.Market)
	loan, err := read(ctx, c, market, head, c.marketABI.PackGetLoan(action.LoanID), c.marketABI.UnpackGetLoan)
	if err != nil || loan.HedgeSettled || loan.Status == 0 {
		return false, err
	}
	treasury, err := read(ctx, c, market, head, c.marketABI.PackHedgeTreasury(), c.marketABI.UnpackHedgeTreasury)
	if err != nil || treasury != from {
		return false, err
	}
	token := c.tokenABI.Instance(c.RPC, *target)
	balance, err := read(ctx, c, token, head, c.tokenABI.PackBalanceOf(treasury), c.tokenABI.UnpackBalanceOf)
	if err != nil || balance.Cmp(action.Payoff) < 0 {
		return false, err
	}
	allowance, err := read(ctx, c, token, head, c.tokenABI.PackAllowance(treasury, action.Market), c.tokenABI.UnpackAllowance)
	if err != nil {
		return false, err
	}
	return allowance.Cmp(action.Payoff) < 0, nil
}

func (c *Client) broadcast(ctx context.Context, signed *types.Transaction) error {
	ctx, cancel := c.bounded(ctx)
	defer cancel()
	if err := c.RPC.SendTransaction(ctx, signed); err != nil {
		return fmt.Errorf("submit keeper transaction %s: %w", signed.Hash(), err)
	}
	return nil
}
