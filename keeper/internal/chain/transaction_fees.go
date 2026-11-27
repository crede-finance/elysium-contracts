package chain

import (
	"errors"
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

// DefaultRecoveryTipFloorWei keeps zero-tip transactions replaceable.
const DefaultRecoveryTipFloorWei = 1_000_000_000

func dynamicRecoveryCeilings(original transactionFees, base, tipFloor *big.Int) transactionFees {
	// A zero-tip original still needs room to replace or cancel at current fees.
	tip := maxFee(doubled(original.Tip), tipFloor)
	feeCap := maxFee(doubled(original.Cap), new(big.Int).Add(doubled(base), tip))
	return transactionFees{Cap: feeCap, Tip: tip}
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
