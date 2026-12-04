package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"

	"github.com/crede-finance/elysium-contracts/keeper/internal/bindings"
	"github.com/crede-finance/elysium-contracts/keeper/internal/chain"
	"github.com/crede-finance/elysium-contracts/keeper/internal/venue"
)

// SettlementChain provides loan reads, settlement, auction and resolution.
type SettlementChain interface {
	MarketReader
	Settle(context.Context, *types.Header, bindings.IHedgeAttestorSettlement, *big.Int) error
	StartAuction(context.Context, *big.Int) error
	Resolve(context.Context, *big.Int) error
}

// Settle delivers expiry payoffs and advances eligible defaulted loans.
type Settle struct {
	Requests
	Chain        SettlementChain
	Venue        venue.HedgeVenue
	VenueTag     string
	Market       common.Address
	ChainID      *big.Int
	PriceScale   *big.Int
	CallTimeout  time.Duration
	SignatureTTL time.Duration
	Now          func() time.Time
	Logger       *slog.Logger
}

// Run processes one pass of settlement, auctions and resolution.
func (s Settle) Run(ctx context.Context) error {
	return runRequests(ctx, s.Requests, s.Chain, s.Logger, settleWork, s.ChainID, s.Market, s.handle)
}

func (s Settle) handle(ctx context.Context, finalized *types.Header, event chain.RequestEvent) error {
	request, err := s.Chain.Request(ctx, finalized, event.ID)
	if err != nil {
		return fmt.Errorf("read finalized loan request: %w", err)
	}
	if request.Status != chain.RequestFunded {
		if terminalRequest(request.Status) {
			return s.complete(ctx, settleWork, event)
		}
		return nil
	}
	head, err := s.Chain.Head(ctx)
	if err != nil {
		return fmt.Errorf("read chain head for settlement: %w", err)
	}
	loan, err := s.Chain.Loan(ctx, head, event.ID)
	if err != nil {
		return fmt.Errorf("read latest loan state: %w", err)
	}
	var settlementErr error
	if loan.HedgeSettled {
		confirmed, err := s.Chain.Loan(ctx, finalized, event.ID)
		if err != nil {
			settlementErr = fmt.Errorf("confirm hedge settlement: %w", err)
		} else if confirmed.HedgeSettled {
			settlementErr = s.recordLocalObservation(ctx, event)
			if settlementErr == nil && finishedLoan(confirmed.Status) {
				return s.complete(ctx, settleWork, event)
			}
		}
	} else if head.Time >= request.Expiry {
		settlementErr = s.settle(ctx, finalized, event, request)
	}
	// Keeper outages and failed settlements cannot hold an eligible auction or resolution open.
	switch {
	case loan.Status == chain.LoanActive && head.Time > request.Expiry+request.Terms.GracePeriod &&
		(loan.HedgeSettled || head.Time > request.Expiry+request.Terms.SettlementDeadline):
		return errors.Join(settlementErr, s.Chain.StartAuction(ctx, event.ID))
	case loan.Status == chain.LoanDefaulted && loan.Sold:
		return errors.Join(settlementErr, s.Chain.Resolve(ctx, event.ID))
	default:
		return settlementErr
	}
}

// An external settlement does not record the simulator's observation or release its relay pin.
func (s Settle) recordLocalObservation(ctx context.Context, event chain.RequestEvent) error {
	id, err := venue.NewPurchaseID(s.ChainID, s.Market, event.ID)
	if err != nil {
		return fmt.Errorf("derive local purchase key: %w", err)
	}
	call, cancel := context.WithTimeout(ctx, s.CallTimeout)
	defer cancel()
	fill, err := s.Venue.LookupPurchase(call, id)
	if errors.Is(err, venue.ErrPurchaseNotFound) || errors.Is(err, venue.ErrPurchaseUnfilled) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("look up local execution for settled loan: %w", err)
	}
	if _, err := fill.PurchaseIdentity(id); err != nil || fill.Venue != s.VenueTag {
		return errors.New("local execution has invalid settlement identity")
	}
	_, err = scanSettlement(ctx, s.Venue, fill.Ref)
	return err
}

func finishedLoan(status uint8) bool {
	return status == chain.LoanRepaid || status == chain.LoanResolved
}

func (s Settle) settle(ctx context.Context, finalized *types.Header, event chain.RequestEvent,
	request bindings.IFloorMarketRequest,
) error {
	funded, err := s.Chain.Funded(ctx, event, finalized, request.RequestedAt+request.Terms.RequestTimeout)
	if err != nil {
		return fmt.Errorf("identify execution for settlement: %w", err)
	}
	var tag [32]byte
	copy(tag[:], s.VenueTag)
	if funded.Venue != tag {
		return venue.ErrNotConfigured
	}
	purchase, err := venue.NewPurchaseID(s.ChainID, s.Market, event.ID)
	if err != nil {
		return fmt.Errorf("derive settlement purchase key: %w", err)
	}
	call, cancel := context.WithTimeout(ctx, s.CallTimeout)
	fill, err := s.Venue.LookupPurchase(call, purchase)
	cancel()
	if err != nil {
		return fmt.Errorf("recover execution for settlement: %w", err)
	}
	if !matchesFunding(funded, purchase, fill) {
		return errors.New("finalized loan execution does not match the venue fill")
	}
	settlement, err := scanSettlement(ctx, s.Venue, fill.Ref)
	if err != nil {
		return err
	}
	head, err := s.Chain.Head(ctx)
	if err != nil {
		return fmt.Errorf("refresh chain head after settlement scan: %w", err)
	}
	loan, err := s.Chain.Loan(ctx, head, event.ID)
	if err != nil {
		return fmt.Errorf("refresh loan after settlement scan: %w", err)
	}
	if loan.HedgeSettled {
		return nil
	}
	settledAt := settlement.SettledAt.Unix()
	if !validSettlementPrice(settlement) || settledAt <= 0 || settlement.SettledAt.Before(chain.UnixTime(request.Expiry)) ||
		settlement.SettledAt.After(chain.BlockTime(head)) {
		return errors.New("venue returned an invalid settlement")
	}
	base, err := signatureBase(head, s.Now)
	if err != nil {
		return err
	}
	message := bindings.IHedgeAttestorSettlement{
		Market: s.Market, LoanId: event.ID, SettlementPrice: settlement.Price,
		SettledAt: uint64(settledAt), ValidUntil: base + nonnegativeSeconds(int64(s.SignatureTTL/time.Second)),
	}
	payoff := putPayoff(request.Collateral, request.Strike, settlement.Price, s.PriceScale)
	if err := s.Chain.Settle(ctx, head, message, payoff); err != nil {
		return fmt.Errorf("submit payoff for loan %s: %w", event.ID, err)
	}
	return nil
}

// maxHostLead permits idle-block recovery with a short bound on the host-derived time.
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
