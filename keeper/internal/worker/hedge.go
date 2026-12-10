package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"slices"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"

	"github.com/crede-finance/floor/keeper/internal/bindings"
	"github.com/crede-finance/floor/keeper/internal/chain"
	"github.com/crede-finance/floor/keeper/internal/store"
	"github.com/crede-finance/floor/keeper/internal/venue"
)

const (
	purchaseUnfilled = "unfilled"
	purchaseFunded   = "funded"
	purchaseTreasury = "treasury"
	purchaseClosed   = "treasury-settled"
)

// HedgeChain provides the chain operations used to fund or release a request.
type HedgeChain interface {
	MarketReader
	FundingEnabled(context.Context, *types.Header) (bool, error)
	Fund(context.Context, *types.Header, bindings.IHedgeAttestorFill) error
	Reject(context.Context, *big.Int) error
	Cancel(context.Context, *big.Int) error
}

// Attempt stores one immutable quote and the exclusive venue execution deadline.
type Attempt struct {
	Quote      venue.Quote
	Opened     time.Time
	Deadline   time.Time
	Superseded bool
}

// Purchase is the durable intent, execution and treasury accounting for one request.
type Purchase struct {
	ID               venue.PurchaseID
	Origin           chain.RequestEvent
	Spec             venue.PutSpec
	Venue            string
	Account          string
	Attempts         []Attempt
	Fill             *venue.Fill
	Status           string
	UnfilledVerified bool
	Reason           string
	Credit           *big.Int
	Settlement       *venue.Settlement
	Evidence         *venue.Fill
}

// Hedge reconciles, buys and attests venue executions for finalized requests.
type Hedge struct {
	Requests
	Chain        HedgeChain
	Venue        venue.HedgeVenue
	VenueTag     string
	Account      string
	Market       common.Address
	ChainID      *big.Int
	Ticker       [32]byte
	Underlying   string
	PriceScale   *big.Int
	CallTimeout  time.Duration
	SignatureTTL time.Duration
	Now          func() time.Time
	Logger       *slog.Logger
}

// Run processes one pass over finalized requests and treasury positions.
func (h Hedge) Run(ctx context.Context) error {
	return runRequests(ctx, h.Requests, h.Chain, h.Logger, hedgeWork, h.ChainID, h.Market, h.handle)
}

func (r Requests) purchaseBucket() string { return "hedge-purchases/" + r.Scope }

func (p Purchase) awaitingReconciliation() bool {
	return p.Fill == nil && (p.Status != purchaseUnfilled || !p.UnfilledVerified)
}

// OpenIntentRelays returns relays pinned by unreconciled simulated purchase intents.
func (r Requests) OpenIntentRelays(ctx context.Context) ([]common.Address, error) {
	purchases, err := store.Each[Purchase](ctx, r.Store, r.purchaseBucket())
	if err != nil {
		return nil, fmt.Errorf("read simulated purchase intents: %w", err)
	}
	var relays []common.Address
	for _, p := range purchases {
		if p.Venue != venue.SimulatedVenueTag || !p.awaitingReconciliation() {
			continue
		}
		for _, attempt := range p.Attempts {
			if attempt.Quote.SettlementRelay != (common.Address{}) {
				relays = append(relays, attempt.Quote.SettlementRelay)
			}
		}
	}
	return relays, nil
}

func (h Hedge) bucket() string { return h.purchaseBucket() }

func (h Hedge) handle(ctx context.Context, finalized *types.Header, event chain.RequestEvent) error {
	id, err := venue.NewPurchaseID(h.ChainID, h.Market, event.ID)
	if err != nil {
		return fmt.Errorf("derive purchase identity: %w", err)
	}
	ref := id.Key()
	p, found, err := store.Read[Purchase](ctx, h.Store, h.bucket(), ref)
	if err != nil {
		return err
	}
	if err := checkOrigin(ctx, h.Chain, finalized, event); err != nil {
		return err
	}
	if found && (p.Venue != h.VenueTag || p.Account != h.Account ||
		p.ID != id || !sameRequestOrigin(p.Origin, event)) {
		return errors.New("purchase origin, venue or account differs from the persisted intent")
	}
	finalRequest, stateErr := h.Chain.Request(ctx, finalized, event.ID)
	if p.Status == purchaseFunded {
		if stateErr != nil {
			return fmt.Errorf("read finalized request for saved funding: %w", stateErr)
		}
		if p.Fill == nil {
			p, _, err = h.lookup(ctx, p)
			if err != nil {
				return err
			}
		}
		if p.Status == purchaseFunded {
			p, err = h.reconcileSavedFunding(ctx, finalized, finalRequest, p)
			if err != nil {
				return err
			}
		}
	}

	var absentAt time.Time
	var lookupErr error
	if found && p.awaitingReconciliation() {
		p, absentAt, lookupErr = h.lookup(ctx, p)
	}
	var classificationErr error
	if stateErr == nil && p.Fill != nil && p.Status == "" {
		p.Status, classificationErr = h.classify(ctx, finalized, event, finalRequest, p)
	}
	result := errors.Join(lookupErr, stateErr, classificationErr)
	if stateErr == nil && terminalRequest(finalRequest.Status) {
		if result != nil {
			return result
		}
		switch p.Status {
		case purchaseTreasury:
			head, err := h.Chain.Head(ctx)
			if err != nil {
				return fmt.Errorf("read chain time for treasury recovery: %w", err)
			}
			return h.recoverTreasury(ctx, p, chain.BlockTime(head))
		case purchaseFunded:
			return h.retireFundedPurchase(ctx, p)
		case purchaseClosed:
			return h.complete(ctx, hedgeWork, event)
		case purchaseUnfilled:
			if p.UnfilledVerified {
				return h.complete(ctx, hedgeWork, event)
			}
		}
		if !found {
			return h.complete(ctx, hedgeWork, event)
		}
		if p.Fill == nil && confirmedAbsentAfterAttempts(p, absentAt) {
			retired, err := h.recordConfirmedUnfilled(ctx, p, absentAt)
			if err != nil || !retired {
				return err
			}
			return h.complete(ctx, hedgeWork, event)
		}
		return nil
	}

	head, err := h.Chain.Head(ctx)
	if err != nil {
		return errors.Join(result, err)
	}
	current, err := h.Chain.Request(ctx, head, event.ID)
	if err != nil {
		return errors.Join(result, err)
	}
	cutoff := current.RequestedAt + current.Terms.RequestTimeout
	timedOut := current.Status == chain.RequestPending && head.Time > cutoff
	if timedOut {
		result = errors.Join(result, h.Chain.Cancel(ctx, event.ID))
	}
	if p.Status == purchaseTreasury {
		return errors.Join(result, h.recoverTreasury(ctx, p, chain.BlockTime(head)))
	}
	if result != nil || timedOut || current.Status != chain.RequestPending || p.Status == purchaseClosed {
		return result
	}
	if p.Status == purchaseUnfilled {
		if p.UnfilledVerified {
			return h.reject(ctx, event.ID)
		}
		return nil
	}
	if p.Fill != nil {
		if err := p.fundable(current.Principal, current.MaxPremium); err != nil {
			if err := h.recordRejectionReason(ctx, p, err.Error()); err != nil {
				return err
			}
			return h.reject(ctx, event.ID)
		}
	}
	enabled, err := h.Chain.FundingEnabled(ctx, head)
	if err != nil {
		return fmt.Errorf("check funding status: %w", err)
	}
	if !enabled {
		return nil
	}
	if p.Fill != nil {
		return h.fund(ctx, head, p, current.Expiry, cutoff)
	}
	buyCutoff := chain.UnixTime(cutoff)
	if finalityTooSlow(head, finalized, current.Terms.RequestTimeout) || head.Time >= cutoff || !h.Now().Before(buyCutoff) {
		return nil
	}
	if _, err := signatureBase(head, h.Now); err != nil {
		return err
	}
	if !found {
		p = Purchase{
			ID: id, Origin: event, Venue: h.VenueTag, Account: h.Account,
			Spec: venue.PutSpec{Underlying: h.Underlying, Strike: current.Strike,
				Expiry: chain.UnixTime(current.Expiry), Quantity: current.Collateral},
		}
	}
	if len(p.Attempts) > 0 {
		attempt := p.Attempts[len(p.Attempts)-1]
		if h.Now().Before(attempt.Deadline) && !absentAt.IsZero() {
			if p.Venue == venue.SimulatedVenueTag && attempt.Quote.SettlementRelay == (common.Address{}) {
				return h.purchase(ctx, p, current, buyCutoff, absentAt)
			}
			// Reuse the same authorization. Concurrent submits remain idempotent at the venue.
			return h.submitPurchase(ctx, p, attempt)
		}
		if !confirmedAbsentAfterAttempt(p, absentAt) {
			return nil
		}
	}
	return h.purchase(ctx, p, current, buyCutoff, absentAt)
}

func finalityTooSlow(head, finalized *types.Header, window uint64) bool {
	return head.Number.Cmp(finalized.Number) < 0 || head.Time < finalized.Time || head.Time-finalized.Time >= window
}

// HedgeExecutionBudget returns the post-finality sizing budget for requestTimeout:
// discovery pass, Venue.Quote call, quote validity before Venue.Buy, Venue.Buy call,
// funding pass, and Fill attestation validity for on-chain inclusion.
func HedgeExecutionBudget(pollInterval, callTimeout, quoteTTL, signatureTTL time.Duration) time.Duration {
	return pollInterval + callTimeout + quoteTTL + callTimeout + pollInterval + signatureTTL
}

func confirmedAbsentAfterAttempt(p Purchase, absentAt time.Time) bool {
	return len(p.Attempts) > 0 && !absentAt.IsZero() && !absentAt.Before(p.Attempts[len(p.Attempts)-1].Deadline)
}

func confirmedAbsentAfterAttempts(p Purchase, absentAt time.Time) bool {
	return confirmedAbsentAfterAttempt(p, absentAt) &&
		!slices.ContainsFunc(p.Attempts, func(a Attempt) bool { return absentAt.Before(a.Deadline) })
}

func (h Hedge) lookup(ctx context.Context, p Purchase) (Purchase, time.Time, error) {
	// A lookup started before the deadline may report absence just before another submit executes.
	checkedAt := h.Now()
	call, cancel := context.WithTimeout(ctx, h.CallTimeout)
	fill, err := h.Venue.LookupPurchase(call, p.ID)
	cancel()
	if err != nil && p.Status == purchaseFunded {
		return p, time.Time{}, fmt.Errorf("recover missing execution for saved funding: %w", err)
	}
	switch {
	case errors.Is(err, venue.ErrPurchaseNotFound):
		// Legacy 'unfilled' records could have been written after a pre-deadline lookup.
		if p.Status == purchaseUnfilled && (len(p.Attempts) == 0 || confirmedAbsentAfterAttempts(p, checkedAt)) {
			recorded, err := h.recordOutcome(ctx, p.ID, nil, purchaseUnfilled)
			return recorded, checkedAt, err
		}
		return p, checkedAt, nil
	case errors.Is(err, venue.ErrPurchaseUnfilled):
		recorded, err := h.recordOutcome(ctx, p.ID, nil, purchaseUnfilled)
		return recorded, time.Time{}, err
	case errors.Is(err, venue.ErrPurchasePending):
		return p, time.Time{}, fmt.Errorf("purchase is still in flight: %w", err)
	case err != nil:
		return p, time.Time{}, fmt.Errorf("reconcile purchase: %w", err)
	default:
		if _, err := fill.PurchaseIdentity(p.ID); err != nil {
			return p, time.Time{}, fmt.Errorf("verify reconciled execution: %w", err)
		}
		status := ""
		if p.Status == purchaseFunded {
			status = purchaseFunded
		}
		recorded, err := h.recordOutcome(ctx, p.ID, &fill, status)
		return recorded, time.Time{}, err
	}
}

func (h Hedge) purchase(ctx context.Context, p Purchase, request bindings.IFloorMarketRequest, cutoff time.Time,
	absentAt time.Time,
) error {
	priorMayExecute := len(p.Attempts) > 0 && !confirmedAbsentAfterAttempts(p, absentAt)
	replacingUnboundQuote := priorMayExecute && p.Venue == venue.SimulatedVenueTag &&
		p.Attempts[len(p.Attempts)-1].Quote.SettlementRelay == (common.Address{})
	call, cancel := context.WithTimeout(ctx, h.CallTimeout)
	quote, err := h.Venue.Quote(call, p.Spec)
	cancel()
	if errors.Is(err, venue.ErrExpiryNotListed) {
		if priorMayExecute {
			return nil
		}
		return h.rejectWithoutExecution(ctx, p, cutoff)
	}
	if err != nil {
		return fmt.Errorf("quote hedge: %w", err)
	}
	if err := quote.CheckPremium(request.Principal, request.MaxPremium); err != nil {
		// A pre-deadline lookup is insufficient to reject if an older version could
		// still be submitting the old quote.
		if priorMayExecute {
			return nil
		}
		return h.rejectWithoutExecution(ctx, p, cutoff)
	}
	if replacingUnboundQuote && quote.SettlementRelay == (common.Address{}) {
		return errors.New("fresh simulated quote must name its settlement relay")
	}
	now := h.Now()
	deadline, err := quote.ExecutionDeadline(now, cutoff)
	if err != nil {
		return nil
	}
	newAttempt := Attempt{Quote: quote, Opened: now, Deadline: deadline}
	if replacingUnboundQuote {
		p.Attempts[len(p.Attempts)-1].Superseded = true
	}
	reserved, err := h.reserve(ctx, p, newAttempt)
	if err != nil || !reserved {
		return err
	}
	return h.submitPurchase(ctx, p, newAttempt)
}

func (h Hedge) submitPurchase(ctx context.Context, p Purchase, attempt Attempt) error {
	finalized, err := h.Chain.Finalized(ctx)
	if err != nil {
		return fmt.Errorf("refresh finality before purchase: %w", err)
	}
	if err := checkOrigin(ctx, h.Chain, finalized, p.Origin); err != nil {
		return err
	}
	head, err := h.Chain.Head(ctx)
	if err != nil {
		return fmt.Errorf("refresh chain head before purchase: %w", err)
	}
	current, err := h.Chain.Request(ctx, head, p.Origin.ID)
	if err != nil {
		return fmt.Errorf("refresh request before purchase: %w", err)
	}
	enabled, err := h.Chain.FundingEnabled(ctx, head)
	if err != nil {
		return fmt.Errorf("refresh funding eligibility before purchase: %w", err)
	}
	// Compare finality lag with the snapshotted funding window on the configured network.
	// The exact finalized request must still leave usable time on both clocks.
	if !enabled || current.Status != chain.RequestPending ||
		head.Time >= current.RequestedAt+current.Terms.RequestTimeout || finalityTooSlow(head, finalized, current.Terms.RequestTimeout) {
		return nil
	}
	if _, err := signatureBase(head, h.Now); err != nil {
		return err
	}
	if err := attempt.Quote.CheckPremium(current.Principal, current.MaxPremium); err != nil {
		return fmt.Errorf("recheck authorized quote before purchase: %w", err)
	}
	cutoff := chain.UnixTime(current.RequestedAt + current.Terms.RequestTimeout)
	quote := attempt.Quote
	if attempt.Deadline.Before(quote.ValidUntil) {
		quote.ValidUntil = attempt.Deadline
	}
	if _, err := quote.ExecutionDeadline(h.Now(), cutoff); err != nil {
		return nil
	}
	call, cancel := context.WithTimeout(ctx, h.CallTimeout)
	fill, err := h.Venue.Buy(call, p.ID, p.Spec, quote, cutoff)
	cancel()
	switch {
	case errors.Is(err, venue.ErrQuoteExpired):
		// The next pass reconciles the purchase before opening a fresh attempt.
		return nil
	case errors.Is(err, venue.ErrPurchaseUnfilled):
		_, err = h.recordOutcome(ctx, p.ID, nil, purchaseUnfilled)
		return err
	case err != nil:
		return fmt.Errorf("submit purchase %s: %w", p.ID.Key(), err)
	default:
		if _, err := fill.PurchaseIdentity(p.ID); err != nil {
			return fmt.Errorf("verify submitted execution: %w", err)
		}
		_, err := h.recordOutcome(ctx, p.ID, &fill, "")
		return err
	}
}

func (h Hedge) rejectWithoutExecution(ctx context.Context, p Purchase, cutoff time.Time) error {
	if !h.Now().Before(cutoff) {
		return nil
	}
	// Persist a terminal no-execution decision with the same CAS as purchase attempts.
	// This fences out a concurrent valid quote before sending rejectRequest.
	var changed bool
	err := h.Store.Update(ctx, func(tx store.Tx) error {
		key := p.ID.Key()
		var current Purchase
		found, err := tx.Get(h.bucket(), key, &current)
		if err != nil {
			return fmt.Errorf("read intent before rejecting: %w", err)
		}
		if found && (current.Status != "" || current.Fill != nil || len(current.Attempts) != len(p.Attempts)) {
			return nil
		}
		p.Status = purchaseUnfilled
		p.UnfilledVerified = true
		changed = true
		return tx.Put(h.bucket(), key, p)
	})
	if err != nil {
		return fmt.Errorf("store hedge rejection: %w", err)
	}
	if !changed {
		return nil
	}
	return h.reject(ctx, p.Origin.ID)
}

func (h Hedge) recordConfirmedUnfilled(ctx context.Context, p Purchase, absentAt time.Time) (bool, error) {
	var retired bool
	err := h.Store.Update(ctx, func(tx store.Tx) error {
		key := p.ID.Key()
		var current Purchase
		found, err := tx.Get(h.bucket(), key, &current)
		if err != nil {
			return fmt.Errorf("read intent before retiring unfilled purchase: %w", err)
		}
		if !found {
			retired = true
			return nil
		}
		if current.Fill != nil {
			return nil
		}
		if current.Status == purchaseUnfilled && current.UnfilledVerified {
			retired = true
			return nil
		}
		if current.Status != "" || !confirmedAbsentAfterAttempts(current, absentAt) {
			return nil
		}
		current.Status = purchaseUnfilled
		current.UnfilledVerified = true
		retired = true
		return tx.Put(h.bucket(), key, current)
	})
	if err != nil {
		return false, fmt.Errorf("store confirmed unfilled purchase: %w", err)
	}
	return retired, nil
}

func (h Hedge) reject(ctx context.Context, id *big.Int) error {
	if err := h.Chain.Reject(ctx, id); err != nil {
		return fmt.Errorf("reject request %s: %w", id, err)
	}
	return nil
}

func (h Hedge) reserve(ctx context.Context, p Purchase, attempt Attempt) (bool, error) {
	key := p.ID.Key()
	var reserved bool
	err := h.Store.Update(ctx, func(tx store.Tx) error {
		var current Purchase
		found, err := tx.Get(h.bucket(), key, &current)
		if err != nil {
			return fmt.Errorf("read purchase intent before reservation: %w", err)
		}
		if found && (current.Status != "" || current.Fill != nil || len(current.Attempts) != len(p.Attempts)) {
			return nil
		}
		p.Attempts = append(p.Attempts, attempt)
		reserved = true
		return tx.Put(h.bucket(), key, p)
	})
	if err != nil {
		return false, fmt.Errorf("reserve purchase attempt: %w", err)
	}
	return reserved, nil
}

func (h Hedge) recordOutcome(ctx context.Context, id venue.PurchaseID, fill *venue.Fill, status string) (Purchase, error) {
	ref := id.Key()
	var p Purchase
	var recorded bool
	err := h.Store.Update(ctx, func(tx store.Tx) error {
		found, err := tx.Get(h.bucket(), ref, &p)
		if err != nil {
			return fmt.Errorf("read intent for purchase outcome: %w", err)
		}
		if !found {
			return errors.New("purchase intent is missing")
		}
		if p.Fill != nil {
			if fill != nil && (p.Fill.ExecutionID != fill.ExecutionID || p.Fill.Venue != fill.Venue || p.Fill.Ref != fill.Ref) {
				return errors.New("venue changed the identity of a terminal execution")
			}
			return nil
		}
		p.Fill, p.Status = fill, status
		p.UnfilledVerified = status == purchaseUnfilled
		recorded = fill != nil
		return tx.Put(h.bucket(), ref, p)
	})
	if err != nil {
		return p, fmt.Errorf("store purchase outcome: %w", err)
	}
	if recorded {
		h.Logger.InfoContext(ctx, "hedge execution recorded", "venue", fill.Venue, "purchase", ref)
	}
	return p, nil
}

func (h Hedge) recordRejectionReason(ctx context.Context, p Purchase, reason string) error {
	err := h.Store.Update(ctx, func(tx store.Tx) error {
		var current Purchase
		found, err := tx.Get(h.bucket(), p.ID.Key(), &current)
		if err != nil {
			return fmt.Errorf("read position before recording rejection reason: %w", err)
		}
		if !found || current.Status != "" || current.Reason != "" {
			return nil
		}
		current.Reason = reason
		return tx.Put(h.bucket(), p.ID.Key(), current)
	})
	if err != nil {
		return fmt.Errorf("persist rejection reason: %w", err)
	}
	return nil
}

func (p Purchase) fundable(principal, maxPremium *big.Int) error {
	f := *p.Fill
	if _, err := f.PurchaseIdentity(p.ID); err != nil {
		return fmt.Errorf("verify purchase identity: %w", err)
	}
	if f.Venue != p.Venue || !validUint(f.Quantity) {
		return errors.New("execution venue or quantity is invalid")
	}
	if err := f.CheckCoverage(p.Spec); err != nil {
		return fmt.Errorf("verify execution coverage: %w", err)
	}
	if err := (venue.Quote{Premium: f.Premium}).CheckPremium(principal, maxPremium); err != nil {
		return fmt.Errorf("verify executed premium: %w", err)
	}
	// Old stored fills predate the relay field. A fill racing an early requote
	// must have a known relay so it can be tied to the new authorization.
	hasRelay := f.SettlementRelay != (common.Address{})
	if !hasRelay && slices.ContainsFunc(p.Attempts, func(a Attempt) bool { return a.Superseded }) {
		return errors.New("execution has no pinned relay after requoting a legacy attempt")
	}
	for _, attempt := range p.Attempts {
		relay := attempt.Quote.SettlementRelay
		if attempt.Superseded || (hasRelay && relay != (common.Address{}) && relay != f.SettlementRelay) {
			continue
		}
		if !f.FilledAt.Before(attempt.Opened) && f.FilledAt.Before(attempt.Deadline) &&
			f.Premium.Cmp(attempt.Quote.Premium) <= 0 {
			return nil
		}
	}
	return errors.New("execution did not match an authorized ask and execution window")
}

func (h Hedge) fund(ctx context.Context, head *types.Header, p Purchase, expiry, cutoff uint64) error {
	f := p.Fill
	identity, err := f.PurchaseIdentity(p.ID)
	if err != nil {
		return fmt.Errorf("encode funding execution identity: %w", err)
	}
	base, err := signatureBase(head, h.Now)
	if err != nil {
		return err
	}
	fill := bindings.IHedgeAttestorFill{
		Market: h.Market, RequestId: p.Origin.ID, Venue: identity.Venue, Underlying: h.Ticker, Strike: f.Strike,
		Expiry: expiry, Quantity: f.Quantity, Premium: f.Premium, VenueRef: identity.Ref,
		ExecutionId: identity.ExecutionID, ValidUntil: min(cutoff, base+nonnegativeSeconds(int64(h.SignatureTTL/time.Second))),
	}
	if err := h.Chain.Fund(ctx, head, fill); err != nil {
		return fmt.Errorf("submit funding for purchase %s: %w", p.ID.Key(), err)
	}
	return nil
}

func (h Hedge) classify(ctx context.Context, finalized *types.Header, event chain.RequestEvent,
	request bindings.IFloorMarketRequest, p Purchase,
) (string, error) {
	outcome, err := classifyFunding(ctx, h.Chain, finalized, event, request, p)
	if err != nil || outcome.status == "" {
		return "", err
	}
	if err := h.markTreasuryOrFunded(ctx, p, outcome.status, outcome.reason); err != nil {
		return "", err
	}
	return outcome.status, nil
}

type fundingOutcome struct {
	status, reason string
}

func classifyFunding(ctx context.Context, market MarketReader, finalized *types.Header, event chain.RequestEvent,
	request bindings.IFloorMarketRequest, p Purchase,
) (fundingOutcome, error) {
	var outcome fundingOutcome
	switch request.Status {
	case chain.RequestFunded:
		funded, err := market.Funded(ctx, event, finalized, request.RequestedAt+request.Terms.RequestTimeout)
		if err != nil {
			return fundingOutcome{}, fmt.Errorf("reconcile finalized funding: %w", err)
		}
		if funded == nil {
			return fundingOutcome{}, errors.New("finalized funded request has no funding event")
		}
		if matchesFunding(funded, p.ID, *p.Fill) {
			outcome.status = purchaseFunded
		} else {
			outcome.status, outcome.reason = purchaseTreasury, "request funded by a different execution"
		}
	case chain.RequestCancelled, chain.RequestRejected:
		outcome.status, outcome.reason = purchaseTreasury, "request was cancelled or rejected"
	case chain.RequestPending:
		if finalized.Time > request.RequestedAt+request.Terms.RequestTimeout {
			outcome.status, outcome.reason = purchaseTreasury, "funding window closed on the finalized chain"
		}
	}
	if outcome.status == purchaseTreasury && request.Status != chain.RequestFunded && p.Reason == "" {
		if mismatch := p.fundable(request.Principal, request.MaxPremium); mismatch != nil {
			outcome.reason = mismatch.Error()
		}
	}
	return outcome, nil
}

func matchesFunding(funded *bindings.FloorMarketLoanFunded, id venue.PurchaseID, fill venue.Fill) bool {
	identity, err := fill.PurchaseIdentity(id)
	return err == nil && funded != nil && funded.Venue == identity.Venue && funded.VenueRef == identity.Ref &&
		funded.ExecutionId == identity.ExecutionID
}

func (h Hedge) markTreasuryOrFunded(ctx context.Context, p Purchase, status, reason string) error {
	changed := false
	ref := p.ID.Key()
	err := h.Store.Update(ctx, func(tx store.Tx) error {
		var current Purchase
		found, err := tx.Get(h.bucket(), ref, &current)
		if err != nil {
			return fmt.Errorf("read position for funding outcome: %w", err)
		}
		if !found || current.Status != "" {
			return nil
		}
		current.Status = status
		if current.Reason == "" || status != purchaseTreasury {
			current.Reason = reason
		}
		reason = current.Reason
		changed = true
		return tx.Put(h.bucket(), ref, current)
	})
	if err != nil {
		return fmt.Errorf("store funding outcome: %w", err)
	}
	if changed {
		h.Logger.InfoContext(ctx, "hedge funding outcome recorded", "venue", p.Fill.Venue, "purchase", ref, "outcome", status, "reason", reason)
	}
	return nil
}
