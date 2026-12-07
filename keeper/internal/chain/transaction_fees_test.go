package chain

import (
	"math/big"
	"testing"
)

func TestPendingReplacementFitsNodeMinimumAndBalance(t *testing.T) {
	t.Parallel()
	prior := transactionFees{Cap: big.NewInt(100), Tip: big.NewInt(10)}
	fees, err := dynamicRecoveryFees(prior, prior, big.NewInt(105), big.NewInt(10), big.NewInt(110), big.NewInt(DefaultRecoveryTipFloorWei), true)
	if err != nil || fees.Cap.Int64() != 110 || fees.Tip.Int64() != 11 {
		t.Fatalf("expected the pool minimum within the available fee cap: %+v, %v", fees, err)
	}
	if _, err := dynamicRecoveryFees(prior, prior, big.NewInt(105), big.NewInt(10), big.NewInt(109), big.NewInt(DefaultRecoveryTipFloorWei), true); err == nil {
		t.Fatal("signed a replacement below the pool's minimum or above the available balance")
	}
}

func TestRecoveryFeeCeilingSurvivesRepeatedRepricing(t *testing.T) {
	t.Parallel()
	const gwei = int64(1_000_000_000)
	original := transactionFees{Cap: big.NewInt(210 * gwei), Tip: big.NewInt(10 * gwei)}
	last := original
	for range 40 {
		fees, err := dynamicRecoveryFees(last, original, big.NewInt(100*gwei), big.NewInt(10*gwei), big.NewInt(10_000*gwei), big.NewInt(DefaultRecoveryTipFloorWei), true)
		if err != nil {
			return
		}
		if fees.Tip.Int64() > 20*gwei || fees.Cap.Int64() > 420*gwei {
			t.Fatalf("replacement exceeded the fee ceiling: %+v", fees)
		}
		last = fees
	}
	t.Fatal("repeated repricing should exhaust the fee ceiling")
}

func TestZeroTipRecoveryCanFollowMarketAndReplaceAgain(t *testing.T) {
	t.Parallel()
	base := big.NewInt(100_000_000)
	original := transactionFees{Cap: doubled(base), Tip: big.NewInt(0)}
	bid := original
	for range 3 {
		next, err := dynamicRecoveryFees(bid, original, base, big.NewInt(50_000_000), big.NewInt(2_000_000_000), big.NewInt(DefaultRecoveryTipFloorWei), true)
		if err != nil || next.Tip.Cmp(replacementMinimum(bid.Tip)) < 0 || next.Tip.Int64() < 50_000_000 {
			t.Fatalf("Orbit zero-tip replacement could not recover: %+v, %v", next, err)
		}
		bid = next
	}
}
