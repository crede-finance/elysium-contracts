package venue

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/big"
	"time"

	"github.com/ethereum/go-ethereum/common"

	"github.com/crede-finance/elysium-contracts/keeper/internal/pricing"
	"github.com/crede-finance/elysium-contracts/keeper/internal/store"
)

// Observation identifies a finalized relay event and its inclusion time.
type Observation struct {
	Price       *big.Int
	Timestamp   time.Time
	IncludedAt  time.Time
	BlockHash   common.Hash
	BlockNumber uint64
	LogIndex    uint
}

// RelayHistory returns complete finalized event history for the requested inclusion window.
// It returns an error when finality has not reached the end of the window.
type RelayHistory interface {
	Spot(context.Context, common.Address, string) (*big.Int, error)
	History(context.Context, common.Address, string, time.Time, time.Time) ([]Observation, error)
}

type simulatedExecution struct {
	Unfilled    bool
	Fill        Fill
	Relay       common.Address
	Settlement  *Settlement
	Observation *Observation
}

// SimulatedVenue executes virtual puts and settles them from pinned relay history.
type SimulatedVenue struct {
	Store      store.Store
	Scope      string
	Relay      common.Address
	Marks      RelayHistory
	PriceScale *big.Int
	Volatility float64
	SpreadBPS  uint64
	QuoteTTL   time.Duration
	Quotes     QuoteBook
	Now        func() time.Time
	Logger     *slog.Logger
}

var _ HedgeVenue = SimulatedVenue{}

func (v SimulatedVenue) bucket() string { return "simulated-executions/" + v.Scope }

func checkPut(spec PutSpec) error {
	hour, minute, second := spec.Expiry.UTC().Clock()
	if hour != 20 || minute != 0 || second != 0 || spec.Expiry.Nanosecond() != 0 {
		return ErrExpiryNotListed
	}
	if spec.Underlying == "" || spec.Strike == nil || spec.Strike.Sign() <= 0 ||
		spec.Quantity == nil || spec.Quantity.Sign() <= 0 {
		return errors.New("invalid simulated put terms")
	}
	return nil
}

// Quote uses an exact CSV match or prices the put from a fresh relay mark.
func (v SimulatedVenue) Quote(ctx context.Context, spec PutSpec) (Quote, error) {
	if err := checkPut(spec); err != nil {
		return Quote{}, err
	}
	now := v.Now()
	q := Quote{ValidUntil: minTime(now.Add(v.QuoteTTL), spec.Expiry), SettlementRelay: v.Relay}
	if premium, found := v.Quotes[quoteKey(spec)]; found {
		q.Premium = new(big.Int).Set(premium)
		return q, nil
	}
	if v.PriceScale == nil || v.PriceScale.Sign() <= 0 {
		return Quote{}, errors.New("invalid simulated quote price scale")
	}
	spot, err := v.Marks.Spot(ctx, v.Relay, spec.Underlying)
	if err != nil {
		return Quote{}, fmt.Errorf("read simulated quote spot: %w", err)
	}
	price, err := pricing.Put(float64Of(spot), float64Of(spec.Strike), spec.Expiry.Sub(now), v.Volatility)
	if err != nil {
		return Quote{}, fmt.Errorf("price simulated put: %w", err)
	}
	ask := price * (1 + float64(v.SpreadBPS)/10_000) * float64Of(spec.Quantity) / float64Of(v.PriceScale)
	if math.IsNaN(ask) || math.IsInf(ask, 0) {
		return Quote{}, errors.New("simulated premium outside pricing range")
	}
	// Round the total ask up to a whole USDC base unit.
	q.Premium, _ = new(big.Float).SetFloat64(math.Ceil(ask)).Int(nil)
	if q.Premium.BitLen() > 256 {
		return Quote{}, errors.New("simulated premium does not fit uint256")
	}
	return q, nil
}

func float64Of(n *big.Int) float64 {
	value, _ := n.Float64()
	return value
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// Buy records at most one execution for a purchase ID before its deadline.
func (v SimulatedVenue) Buy(ctx context.Context, id PurchaseID, spec PutSpec, q Quote, executeBefore time.Time) (Fill, error) {
	if err := checkPut(spec); err != nil {
		return Fill{}, err
	}
	if id == (PurchaseID{}) || q.Premium == nil || q.Premium.Sign() < 0 || q.Premium.BitLen() > 256 {
		return Fill{}, errors.New("invalid simulated order")
	}
	ref := id.SimulatedSettlementRef()
	var execution simulatedExecution
	err := v.Store.Update(ctx, func(tx store.Tx) error {
		found, err := tx.Get(v.bucket(), ref, &execution)
		if err != nil {
			return fmt.Errorf("read simulated execution: %w", err)
		}
		if found {
			return nil
		}
		if q.SettlementRelay == (common.Address{}) {
			// Legacy saved quotes cannot safely be retried against an unknown relay.
			return errors.New("simulated quote is missing its settlement relay")
		}
		// The simulator enforces the cutoff while it holds the durable execution lock.
		now := v.Now()
		if executeBefore.IsZero() || q.ValidUntil.IsZero() {
			return errors.New("simulated quote expiry and funding cutoff are required")
		}
		if !now.Before(executeBefore) || !now.Before(spec.Expiry) {
			execution.Unfilled = true
			return tx.Put(v.bucket(), ref, execution)
		}
		if !now.Before(q.ValidUntil) {
			return ErrQuoteExpired
		}
		execution = simulatedExecution{Relay: q.SettlementRelay, Fill: Fill{
			Venue: SimulatedVenueTag, ExecutionID: ref, Ref: ref, OptionType: OptionTypePut,
			Underlying: spec.Underlying, Strike: spec.Strike, Expiry: spec.Expiry,
			Premium: q.Premium, Quantity: spec.Quantity, FilledAt: now,
		}}
		return tx.Put(v.bucket(), ref, execution)
	})
	if err != nil {
		return Fill{}, fmt.Errorf("record simulated purchase: %w", err)
	}
	if execution.Unfilled {
		return Fill{}, ErrPurchaseUnfilled
	}
	if err := validateSimulatedFill(ref, execution.Fill); err != nil {
		return Fill{}, err
	}
	execution.Fill.SettlementRelay = execution.Relay
	return execution.Fill, nil
}

func validateSimulatedFill(ref string, fill Fill) error {
	if fill.Venue != SimulatedVenueTag || fill.Ref != ref {
		return errors.New("simulated fill belongs to a different settlement reference")
	}
	return nil
}

// LookupPurchase retrieves the durable simulated execution.
func (v SimulatedVenue) LookupPurchase(ctx context.Context, id PurchaseID) (Fill, error) {
	execution, found, err := store.Read[simulatedExecution](ctx, v.Store, v.bucket(), id.SimulatedSettlementRef())
	if err == nil {
		switch {
		case !found:
			err = ErrPurchaseNotFound
		case execution.Unfilled:
			err = ErrPurchaseUnfilled
		default:
			err = validateSimulatedFill(id.SimulatedSettlementRef(), execution.Fill)
		}
	}
	execution.Fill.SettlementRelay = execution.Relay
	return execution.Fill, err
}

// NeedsSettlement reports whether the durable execution still needs an expiry observation.
func (v SimulatedVenue) NeedsSettlement(ctx context.Context, id PurchaseID) (bool, error) {
	ref := id.SimulatedSettlementRef()
	execution, found, err := store.Read[simulatedExecution](ctx, v.Store, v.bucket(), ref)
	if err != nil {
		return false, fmt.Errorf("read simulated execution: %w", err)
	}
	if !found || execution.Unfilled {
		return false, nil
	}
	if err := validateSimulatedFill(ref, execution.Fill); err != nil {
		return false, err
	}
	return execution.Settlement == nil, nil
}

// Settlement selects and stores the first complete expiry result for a purchase.
func (v SimulatedVenue) Settlement(ctx context.Context, ref string) (Settlement, error) {
	execution, found, err := store.Read[simulatedExecution](ctx, v.Store, v.bucket(), ref)
	if err != nil {
		return Settlement{}, err
	}
	if !found {
		return Settlement{}, ErrPurchaseNotFound
	}
	if execution.Unfilled {
		return Settlement{}, ErrPurchaseUnfilled
	}
	if err := validateSimulatedFill(ref, execution.Fill); err != nil {
		return Settlement{}, err
	}
	if execution.Settlement != nil {
		if execution.Settlement.Price == nil || execution.Settlement.Price.Sign() <= 0 {
			return Settlement{}, errors.New("invalid saved simulated settlement price")
		}
		return *execution.Settlement, nil
	}
	expiry := execution.Fill.Expiry
	earliest := expiry.Add(-time.Minute)
	history, err := v.Marks.History(ctx, execution.Relay, execution.Fill.Underlying, earliest, expiry)
	if err != nil {
		return Settlement{}, fmt.Errorf("read finalized simulated settlement history: %w", err)
	}
	for _, observation := range history {
		if observation.Price == nil || observation.Price.Sign() <= 0 ||
			observation.Timestamp.Before(earliest) || observation.Timestamp.After(expiry) ||
			observation.IncludedAt.After(expiry) {
			continue
		}
		if prior := execution.Observation; prior == nil || observation.Timestamp.After(prior.Timestamp) ||
			(observation.Timestamp.Equal(prior.Timestamp) && (observation.BlockNumber > prior.BlockNumber ||
				(observation.BlockNumber == prior.BlockNumber && observation.LogIndex > prior.LogIndex))) {
			execution.Observation = &observation
		}
	}
	result := Settlement{Price: execution.Fill.Strike, SettledAt: expiry}
	if execution.Observation != nil {
		result.Price = execution.Observation.Price
	}
	execution.Settlement = &result
	wrote := false
	if err := v.Store.Update(ctx, func(tx store.Tx) error {
		var current simulatedExecution
		found, err := tx.Get(v.bucket(), ref, &current)
		if err != nil {
			return fmt.Errorf("reload simulated execution: %w", err)
		}
		if !found {
			return ErrPurchaseNotFound
		}
		if current.Settlement != nil {
			result = *current.Settlement
			return nil
		}
		wrote = true
		return tx.Put(v.bucket(), ref, execution)
	}); err != nil {
		return Settlement{}, fmt.Errorf("store simulated expiry result: %w", err)
	}
	if wrote && execution.Observation == nil && v.Logger != nil {
		v.Logger.Warn("SIM settlement used strike because finalized relay history had no fresh mark", "purchase", ref)
	}
	return result, nil
}

// HypercallVenue stays disabled until the venue documents the required purchase guarantees.
type HypercallVenue struct{}

var _ HedgeVenue = HypercallVenue{}

// Quote reports that Hypercall pricing is disabled.
func (HypercallVenue) Quote(context.Context, PutSpec) (Quote, error) {
	return Quote{}, ErrNotConfigured
}

// Buy reports that Hypercall execution is disabled.
func (HypercallVenue) Buy(context.Context, PurchaseID, PutSpec, Quote, time.Time) (Fill, error) {
	return Fill{}, ErrNotConfigured
}

// LookupPurchase reports that Hypercall reconciliation is disabled.
func (HypercallVenue) LookupPurchase(context.Context, PurchaseID) (Fill, error) {
	return Fill{}, ErrNotConfigured
}

// Settlement reports that Hypercall settlement is disabled.
func (HypercallVenue) Settlement(context.Context, string) (Settlement, error) {
	return Settlement{}, ErrNotConfigured
}

// OpenRelays returns all pins whose simulated positions still need finalized history.
func (v SimulatedVenue) OpenRelays(ctx context.Context) ([]common.Address, error) {
	executions, err := store.Each[simulatedExecution](ctx, v.Store, v.bucket())
	if err != nil {
		return nil, err
	}
	var relays []common.Address
	for _, execution := range executions {
		if !execution.Unfilled && execution.Settlement == nil && execution.Relay != (common.Address{}) {
			relays = append(relays, execution.Relay)
		}
	}
	return relays, nil
}
