package worker

import (
	"math/big"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/core/types"

	"github.com/crede-finance/elysium-contracts/keeper/internal/venue"
)

func TestSignatureBaseUsesLaterClock(t *testing.T) {
	t.Parallel()
	head := &types.Header{Time: 100}
	if got, err := signatureBase(head, func() time.Time { return time.Unix(160, 0) }); err != nil || got != 160 {
		t.Fatalf("idle-chain signature base = %d, want 160", got)
	}
	if got, err := signatureBase(head, func() time.Time { return time.Unix(80, 0) }); err != nil || got != 100 {
		t.Fatalf("advanced-chain signature base = %d, want 100", got)
	}
	if _, err := signatureBase(head, func() time.Time { return time.Unix(161, 0) }); err == nil {
		t.Fatal("fast host could extend the signing horizon past its limit")
	}
}

func TestZeroSettlementRequiresAffirmativeVenueEvidence(t *testing.T) {
	t.Parallel()
	zero := venue.Settlement{Price: new(big.Int)}
	if validSettlementPrice(zero) {
		t.Fatal("an unexplained zero price was accepted")
	}
	zero.VerifiedZero = true
	if !validSettlementPrice(zero) {
		t.Fatal("a confirmed zero price was rejected")
	}
	zero.Price = nil
	if validSettlementPrice(zero) {
		t.Fatal("confirmation was accepted without a price")
	}
}
