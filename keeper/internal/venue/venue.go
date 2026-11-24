// Package venue defines the purchase and settlement boundary for option venues.
package venue

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"time"

	"github.com/ethereum/go-ethereum/common"
)

// SimulatedVenueTag is the venue tag carried by every simulated fill, so that simulation stays visible on chain.
const SimulatedVenueTag = "SIM"

// HypercallVenueTag is the venue tag carried by fills from the Hypercall venue.
const HypercallVenueTag = "HYPERCALL"

// ErrNotConfigured is returned by a venue that has no implementation or credentials yet.
var ErrNotConfigured = errors.New("venue not configured")

// ErrPurchaseNotFound means the venue authoritatively has no order or execution for the purchase ID.
var ErrPurchaseNotFound = errors.New("purchase not found")

// ErrPurchasePending means the venue has the order but its final outcome is not yet known.
var ErrPurchasePending = errors.New("purchase pending")

// ErrPurchaseUnfilled means the order has ended and executed no quantity.
var ErrPurchaseUnfilled = errors.New("purchase ended without a fill")

// ErrQuoteExpired means the quote expired before the venue accepted an order.
var ErrQuoteExpired = errors.New("purchase quote expired before execution")

// ErrExpiryNotListed is returned by Quote and Buy when the venue lists no option that expires at PutSpec.Expiry.
//
// The contract lets a borrower pick any expiry, because the venue's listing calendar is not something a contract
// can know. Alignment is therefore enforced here: the hedge keeper turns this error into rejectRequest, which
// returns the borrower's collateral. A simulated venue must apply the listing rule of the venue it stands in for
// and return this error too, otherwise testnet would fund loans that no real venue could hedge.
var ErrExpiryNotListed = errors.New("venue lists no option at the requested expiry")

// PurchaseID is the client order key for one on-chain request. It is independent of quote and instrument details.
type PurchaseID [32]byte

// NewPurchaseID derives the same key for a finalized request across restarts. Both integers use uint256 encoding.
// The keeper must verify that the originating LoanRequested is finalized before submitting to the venue.
func NewPurchaseID(chainID *big.Int, market [20]byte, requestID *big.Int) (PurchaseID, error) {
	if chainID == nil || chainID.Sign() <= 0 || chainID.BitLen() > 256 {
		return PurchaseID{}, errors.New("chain ID must be a positive uint256")
	}
	if market == ([20]byte{}) {
		return PurchaseID{}, errors.New("market address must be nonzero")
	}
	if requestID == nil || requestID.Sign() <= 0 || requestID.BitLen() > 256 {
		return PurchaseID{}, errors.New("request ID must be a positive uint256")
	}
	const domain = "elysium/floor/purchase/v1"
	var payload [len(domain) + 32 + 20 + 32]byte
	copy(payload[:], domain)
	fields := payload[len(domain):]
	chainID.FillBytes(fields[:32])
	copy(fields[32:52], market[:])
	requestID.FillBytes(fields[52:])
	return sha256.Sum256(payload[:]), nil
}

// SimulatedSettlementRef identifies one simulated purchase and its pinned settlement source.
// The reference is lowercase hex for the raw purchase ID carried in the on-chain venueRef.
func (id PurchaseID) SimulatedSettlementRef() string {
	return id.Key()
}

// Key encodes the durable client order key.
func (id PurchaseID) Key() string {
	return hex.EncodeToString(id[:])
}

// PutSpec identifies the put that hedges one loan request.
type PutSpec struct {
	Underlying string
	// Strike is USD per one whole collateral token, 1e18 fixed point.
	Strike *big.Int
	Expiry time.Time
	// Quantity is in collateral base units.
	Quantity *big.Int
}

// Quote is a venue's offer to sell the put described by a PutSpec.
type Quote struct {
	// Premium is the total ask in USDC base units and the maximum Buy is allowed to spend.
	Premium *big.Int
	// ValidUntil is the last moment the venue will honour the quote.
	ValidUntil time.Time
	// Ref is the venue's quote id; empty when the venue has none.
	Ref string
	// SettlementRelay binds a simulated quote to its expiry relay, including CSV quotes.
	SettlementRelay common.Address
}

// CheckPremium checks the quote against the same premium bounds as fundLoan.
func (q Quote) CheckPremium(principal, maxPremium *big.Int) error {
	if q.Premium == nil || q.Premium.Sign() < 0 || principal == nil || principal.Sign() <= 0 ||
		maxPremium == nil || maxPremium.Sign() < 0 {
		return errors.New("invalid premium or loan limits")
	}
	if q.Premium.Cmp(maxPremium) > 0 {
		return fmt.Errorf("premium %s exceeds maximum %s", q.Premium, maxPremium)
	}
	if q.Premium.Cmp(principal) >= 0 {
		return fmt.Errorf("premium %s must be below principal %s", q.Premium, principal)
	}
	return nil
}

// ExecutionDeadline returns the exclusive deadline for this quote and funding window.
func (q Quote) ExecutionDeadline(now, fundingCutoff time.Time) (time.Time, error) {
	if q.ValidUntil.IsZero() || fundingCutoff.IsZero() {
		return time.Time{}, errors.New("quote expiry and funding cutoff are required")
	}
	deadline := fundingCutoff
	if q.ValidUntil.Before(deadline) {
		deadline = q.ValidUntil
	}
	if !now.Before(deadline) {
		return time.Time{}, errors.New("purchase execution window has closed")
	}
	return deadline, nil
}

// OptionType is the type of the executed option reported by the venue.
type OptionType string

const (
	// OptionTypePut identifies a put option.
	OptionTypePut OptionType = "put"
	// OptionTypeCall identifies a call option.
	OptionTypeCall OptionType = "call"
)

// Fill is the execution of a terminal purchase with positive filled quantity. Its terms come from the venue's
// executed instrument record. The keeper verifies those terms before using them in the on-chain attestation.
type Fill struct {
	// Venue is the venue tag written into the attestation.
	Venue string
	// ExecutionID identifies this completed purchase uniquely within the venue, even across venue accounts.
	// Reconciliation must return the same nonempty ID. Its SHA-256 hash is executionId in the attestation.
	ExecutionID string
	// Ref is the reference used for settlement lookup. Simulated fills always use the purchase-specific
	// SimulatedSettlementRef. A live venue can share a reference across purchases with the same settlement.
	Ref string
	// SettlementRelay is the pinned source for a simulated execution.
	SettlementRelay common.Address
	// OptionType comes from the executed instrument. Missing or unrecognized types cannot back a loan.
	OptionType OptionType
	// Underlying, Strike and Expiry describe the executed option, in the same units as PutSpec.
	Underlying string
	Strike     *big.Int
	Expiry     time.Time
	// Premium is the total paid in USDC base units.
	Premium *big.Int
	// Quantity is the actual coverage in collateral base units. A terminal partial fill may cover less than requested.
	Quantity *big.Int
	FilledAt time.Time
	// SettlementCredit is the finalized cash credit in USDC base units attributable to this execution.
	// LookupPurchase populates it when the venue can confirm it. Nil means unconfirmed; zero is a confirmed zero credit.
	SettlementCredit *big.Int
}

// AttestationIdentity is the on-chain encoding of a terminal venue execution.
type AttestationIdentity struct {
	Venue       [32]byte
	Ref         [32]byte
	ExecutionID [32]byte
}

// AttestationIdentity binds the venue's settlement reference and unique execution ID.
// Canonical hex references preserve their raw bytes. Other references use a domain-separated hash.
func (f Fill) AttestationIdentity() (AttestationIdentity, error) {
	var result AttestationIdentity
	if f.Venue == "" || len(f.Venue) > len(result.Venue) || f.Ref == "" || f.ExecutionID == "" {
		return result, errors.New("execution venue, settlement reference or ID is invalid")
	}
	copy(result.Venue[:], f.Venue)
	if raw, err := hex.DecodeString(f.Ref); err == nil && len(raw) == len(result.Ref) {
		copy(result.Ref[:], raw)
	} else {
		result.Ref = sha256.Sum256([]byte("elysium/floor/venue-reference/v1/" + f.Ref))
	}
	result.ExecutionID = sha256.Sum256([]byte(f.ExecutionID))
	return result, nil
}

// PurchaseIdentity applies venue-specific reference rules before encoding an execution.
func (f Fill) PurchaseIdentity(id PurchaseID) (AttestationIdentity, error) {
	if f.Venue == SimulatedVenueTag {
		if err := validateSimulatedFill(id.SimulatedSettlementRef(), f); err != nil {
			return AttestationIdentity{}, err
		}
	}
	return f.AttestationIdentity()
}

// CheckCoverage verifies the executed put's terms and minimum coverage against the original purchase intent.
func (f Fill) CheckCoverage(spec PutSpec) error {
	if f.OptionType != OptionTypePut {
		return fmt.Errorf("executed option type %q does not provide put coverage", f.OptionType)
	}
	if spec.Underlying == "" || f.Underlying != spec.Underlying {
		return errors.New("executed put underlying does not match the intent")
	}
	if spec.Strike == nil || spec.Strike.Sign() <= 0 || f.Strike == nil || f.Strike.Cmp(spec.Strike) != 0 {
		return errors.New("executed put strike does not match the intent")
	}
	if spec.Expiry.IsZero() || !f.Expiry.Equal(spec.Expiry) {
		return errors.New("executed put expiry does not match the intent")
	}
	if spec.Quantity == nil || spec.Quantity.Sign() <= 0 || f.Quantity == nil || f.Quantity.Cmp(spec.Quantity) < 0 {
		return errors.New("executed put does not cover the requested quantity")
	}
	return nil
}

// Settlement is the venue's record of how a put settled at expiry. It holds a price and never an amount: the
// contract computes the payoff itself from the price and the loan's own collateral and strike. The on-chain
// Settlement attestation adds the loan id and a validUntil chosen by the signer; a settlement delivered after
// that moment is signed again, not reused.
// For an unverified option type, treasury accounting keeps the position open and uses LookupPurchase to obtain
// verified instrument terms or this execution's confirmed SettlementCredit.
type Settlement struct {
	// Price is the settlement price in USD per one whole collateral token, 1e18 fixed point.
	Price     *big.Int
	SettledAt time.Time
	// VerifiedZero records affirmative venue evidence that the underlying settled at zero.
	VerifiedZero bool
}

// HedgeVenue buys a put once and reports how it settled. It deliberately has no sell method: an option is
// bought once and held to expiry. Leaving the method out of the interface means a keeper cannot close a hedge
// early by mistake, and a test fails if one is ever added.
//
// The keeper verifies finality and persists the intent, then rechecks eligibility immediately before Buy.
// The venue durably recognizes the purchase ID so repeated or concurrent submissions cannot execute twice.
// The venue must enforce the quote's price cap and the earlier of q.ValidUntil and executeBefore as a hard,
// exclusive deadline for every fill, including partial fills of an accepted order. An adapter that cannot
// enforce this deadline on the venue side stays disabled.
//
// After an ambiguous outcome the keeper calls LookupPurchase before considering a retry. Only an authoritative
// ErrPurchaseNotFound permits retrying the same ID, subject to the request and quote still being eligible.
// LookupPurchase remains available after either deadline to reconcile executions that may already exist.
// ErrQuoteExpired means no order was accepted for this quote. The keeper still reconciles the purchase
// ID before issuing a fresh quote. ErrPurchasePending and transport errors require reconciliation too.
// ErrPurchaseUnfilled closes the
// intent without a purchase. Buy and LookupPurchase return the actual instrument type, terms and quantity
// for any terminal purchase with an execution, including partial or mismatched fills.
// LookupPurchase can enrich the same execution with verified terms or an execution-specific settlement credit
// as evidence becomes available.
type HedgeVenue interface {
	Quote(ctx context.Context, spec PutSpec) (Quote, error)
	Buy(ctx context.Context, id PurchaseID, spec PutSpec, q Quote, executeBefore time.Time) (Fill, error)
	LookupPurchase(ctx context.Context, id PurchaseID) (Fill, error)
	Settlement(ctx context.Context, ref string) (Settlement, error)
}
