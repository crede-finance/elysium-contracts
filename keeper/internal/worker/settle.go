package worker

import (
	"fmt"
	"math/big"
	"time"

	"github.com/ethereum/go-ethereum/core/types"

	"github.com/crede-finance/elysium-contracts/keeper/internal/venue"
)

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

func validUint(n *big.Int) bool { return n != nil && n.Sign() >= 0 && n.BitLen() <= 256 }
