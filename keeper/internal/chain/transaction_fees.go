package chain

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"math/big"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
)

type transactionFees struct {
	Cap *big.Int
	Tip *big.Int
}

func feesOf(signed *types.Transaction) transactionFees {
	return transactionFees{Cap: signed.GasFeeCap(), Tip: signed.GasTipCap()}
}

func (p pendingTransaction) originalFees() (transactionFees, error) {
	if p.OriginalFees.Cap != nil && p.OriginalFees.Tip != nil {
		return p.OriginalFees, nil
	}
	// Older journal entries did not persist the initial fee baseline. Recover the
	// lowest fees from their surviving signed candidates.
	var original transactionFees
	for _, candidate := range p.replayCandidates() {
		signed, err := candidate.decode()
		if err != nil {
			return transactionFees{}, err
		}
		if original.Cap == nil {
			original = feesOf(signed)
			continue
		}
		original.Cap = minFee(original.Cap, signed.GasFeeCap())
		original.Tip = minFee(original.Tip, signed.GasTipCap())
	}
	return original, nil
}

func (c *Client) replace(ctx context.Context, head *types.Header, key *ecdsa.PrivateKey,
	action *types.Transaction, original transactionFees, balance *big.Int, pending *types.Transaction, valid bool, requiredGas uint64,
) (*types.Transaction, error) {
	to, gas, value, data, list := action.To(), action.Gas(), action.Value(), action.Data(), action.AccessList()
	if !valid {
		// Consume the same nonce with a zero-value self-transfer when the action is obsolete.
		self := addressOf(key)
		to, gas, value, data, list = &self, 21_000, new(big.Int), nil, nil
	}
	if valid {
		gas = max(gas, bufferedGas(requiredGas, head.GasLimit))
	}
	remaining := new(big.Int).Sub(balance, value)
	if gas == 0 || remaining.Sign() < 0 {
		return nil, errors.New("insufficient balance for the recovery transaction")
	}
	// Round down so the signed gas cap can never reserve more than the balance.
	budget := remaining.Quo(remaining, new(big.Int).SetUint64(gas))
	base := baseFeeAt(head)
	call, cancel := c.bounded(ctx)
	defer cancel()

	var bid transactionFees
	if pending != nil {
		bid = feesOf(pending)
	}
	var replacement *types.Transaction
	switch action.Type() {
	case types.DynamicFeeTxType:
		tip, err := c.RPC.SuggestGasTipCap(call)
		if err != nil {
			return nil, fmt.Errorf("price replacement priority fee: %w", err)
		}
		fees, err := dynamicRecoveryFees(bid, original, base, tip, budget, c.recoveryTipFloor(), pending != nil)
		if err != nil {
			return nil, err
		}
		replacement = types.NewTx(&types.DynamicFeeTx{
			ChainID: c.ChainID, Nonce: action.Nonce(), To: to, Gas: gas, Value: value, Data: data, AccessList: list,
			GasTipCap: fees.Tip, GasFeeCap: fees.Cap,
		})
	case types.LegacyTxType:
		price, err := c.RPC.SuggestGasPrice(call)
		if err != nil {
			return nil, fmt.Errorf("price replacement gas: %w", err)
		}
		price, err = legacyRecoveryPrice(bid.Cap, original.Cap, base, price, budget, pending != nil)
		if err != nil {
			return nil, err
		}
		replacement = types.NewTx(&types.LegacyTx{
			Nonce: action.Nonce(), To: to, Gas: gas, Value: value, Data: data, GasPrice: price,
		})
	default:
		return nil, errors.New("unsupported keeper transaction type")
	}
	signed, err := types.SignTx(replacement, types.LatestSignerForChainID(c.ChainID), key)
	if err != nil {
		return nil, fmt.Errorf("sign replacement transaction: %w", err)
	}
	return signed, nil
}

func baseFeeAt(head *types.Header) *big.Int {
	if head.BaseFee == nil {
		return common.Big0
	}
	return head.BaseFee
}

// DefaultRecoveryTipFloorWei keeps zero-tip transactions replaceable.
const DefaultRecoveryTipFloorWei = 1_000_000_000

func (c *Client) recoveryTipFloor() *big.Int {
	floor := c.RecoveryTipFloorWei
	if floor == 0 {
		floor = DefaultRecoveryTipFloorWei
	}
	return new(big.Int).SetUint64(floor)
}

func dynamicRecoveryCeilings(original transactionFees, base, tipFloor *big.Int) transactionFees {
	// A zero-tip original still needs room to replace or cancel at current fees.
	tip := maxFee(doubled(original.Tip), tipFloor)
	feeCap := maxFee(doubled(original.Cap), new(big.Int).Add(doubled(base), tip))
	return transactionFees{Cap: feeCap, Tip: tip}
}

func legacyRecoveryCeiling(original, base *big.Int) *big.Int {
	return new(big.Int).Add(base, doubled(maxFee(original, common.Big1)))
}

func withinRecoveryFeeCeilings(head *types.Header, signed *types.Transaction, original transactionFees, tipFloor *big.Int) bool {
	base := baseFeeAt(head)
	feeCap := signed.GasFeeCap()
	if feeCap.Cmp(base) < 0 {
		return false
	}
	switch signed.Type() {
	case types.DynamicFeeTxType:
		ceiling := dynamicRecoveryCeilings(original, base, tipFloor)
		return feeCap.Cmp(ceiling.Cap) <= 0 && signed.GasTipCap().Cmp(ceiling.Tip) <= 0
	case types.LegacyTxType:
		return feeCap.Cmp(legacyRecoveryCeiling(original.Cap, base)) <= 0
	default:
		return false
	}
}

func dynamicRecoveryFees(previous, original transactionFees, base, suggestedTip, budget, tipFloor *big.Int,
	pending bool,
) (transactionFees, error) {
	// Anchor the ceilings to the original signed bid. The total cap can also
	// accommodate a higher base fee without allowing compounding priority fees.
	ceiling := dynamicRecoveryCeilings(original, base, tipFloor)
	tipCeiling := ceiling.Tip
	capCeiling := minFee(budget, ceiling.Cap)
	effectiveTipBudget := maxFee(common.Big0, new(big.Int).Sub(capCeiling, base))
	tip, minCap := minFee(suggestedTip, minFee(tipCeiling, effectiveTipBudget)), base
	if pending {
		tip = maxFee(tip, replacementMinimum(previous.Tip))
		minCap = maxFee(minCap, replacementMinimum(previous.Cap))
	}
	// A pending replacement can require a higher signed tip than the affordable
	// effective tip. The total fee cap still bounds the amount paid.
	minCap = maxFee(minCap, tip)
	if tip.Cmp(tipCeiling) > 0 || minCap.Cmp(capCeiling) > 0 {
		return transactionFees{}, errors.New("required replacement fees exceed the balance or recovery fee ceiling")
	}
	desired := new(big.Int).Add(doubled(base), tip)
	feeCap := minFee(capCeiling, maxFee(minCap, desired))
	return transactionFees{Cap: feeCap, Tip: tip}, nil
}

func legacyRecoveryPrice(previous, original, base, suggested, budget *big.Int, pending bool) (*big.Int, error) {
	ceiling := minFee(budget, legacyRecoveryCeiling(original, base))
	minimum := base
	if pending {
		minimum = maxFee(minimum, replacementMinimum(previous))
	}
	if minimum.Cmp(ceiling) > 0 {
		return nil, errors.New("required replacement price exceeds the balance or recovery fee ceiling")
	}
	return minFee(ceiling, maxFee(minimum, suggested)), nil
}

func replacementMinimum(fee *big.Int) *big.Int {
	// Match the default txpool's 10% integer floor and require a strict increase.
	increase := maxFee(new(big.Int).Quo(fee, big.NewInt(10)), common.Big1)
	return new(big.Int).Add(fee, increase)
}

func doubled(n *big.Int) *big.Int { return new(big.Int).Lsh(n, 1) }

func minFee(a, b *big.Int) *big.Int {
	if a.Cmp(b) < 0 {
		return a
	}
	return b
}

func maxFee(a, b *big.Int) *big.Int {
	if a.Cmp(b) > 0 {
		return a
	}
	return b
}
