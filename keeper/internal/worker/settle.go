package worker

import (
	"context"
	"fmt"
	"math/big"
	"time"

	"github.com/ethereum/go-ethereum/core/types"

	"github.com/crede-finance/elysium-contracts/keeper/internal/chain"
	"github.com/crede-finance/elysium-contracts/keeper/internal/venue"
)

func finishedLoan(status uint8) bool {
	return status == chain.LoanRepaid || status == chain.LoanResolved
}

const maxHostLead = 60

func signatureBase(head *types.Header, now func() time.Time) (uint64, error) {
	if now == nil {
		now = time.Now
	}
	host := nonnegativeSeconds(now().Unix())
	if host > head.Time && host-head.Time > maxHostLead {
		return 0, fmt.Errorf("host clock is %d seconds ahead of the chain head (limit %d)", host-head.Time, maxHostLead)
	}
	return max(head.Time, host), nil
}

func nonnegativeSeconds(seconds int64) uint64 {
	if seconds < 0 {
		return 0
	}
	return uint64(seconds)
}

func validSettlementPrice(s venue.Settlement) bool {
	return validUint(s.Price) && (s.Price.Sign() > 0 || s.VerifiedZero)
}

func scanSettlement(ctx context.Context, source venue.HedgeVenue, ref string) (venue.Settlement, error) {
	// A historical scan performs many independently timed RPC calls, including
	// two timestamp searches. Budget the complete scan separately from one call.
	call, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	observation, err := source.Settlement(call, ref)
	if err != nil {
		return venue.Settlement{}, fmt.Errorf("settlement observation for %s: %w", ref, err)
	}
	return observation, nil
}

func putPayoff(size, strike, price, scale *big.Int) *big.Int {
	if strike.Cmp(price) <= 0 {
		return new(big.Int)
	}
	return positivePayoff(size, strike, price, scale)
}

func positivePayoff(size, high, low, scale *big.Int) *big.Int {
	value := new(big.Int).Sub(high, low)
	value.Mul(size, value)
	// Match FloorMath.payoff by rounding down in USDC base units.
	return value.Quo(value, scale)
}

func validUint(n *big.Int) bool { return n != nil && n.Sign() >= 0 && n.BitLen() <= 256 }
