package worker

import (
	"context"
	"crypto/sha256"
	"errors"
	"math/big"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/core/types"

	"github.com/crede-finance/elysium-contracts/keeper/internal/bindings"
	"github.com/crede-finance/elysium-contracts/keeper/internal/chain"
	"github.com/crede-finance/elysium-contracts/keeper/internal/store"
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

func TestSettlementRequiresFundingExecutionAndSeparateHistoryBudget(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		wrongExecution bool
		wrongReference bool
	}{
		{"matching execution", false, false},
		{"different execution with the same purchase reference", true, false},
		{"matching execution with another purchase's reference", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, m, _, event, _ := hedgeFixture(t)
			purchase, err := venue.NewPurchaseID(h.ChainID, h.Market, event.ID)
			if err != nil {
				t.Fatal(err)
			}
			m.head.Time = m.request.Expiry + 20
			ref := purchase.SimulatedSettlementRef()
			funded := &bindings.FloorMarketLoanFunded{
				VenueRef: purchase, ExecutionId: sha256.Sum256([]byte("matched execution")),
			}
			copy(funded.Venue[:], venue.SimulatedVenueTag)
			if tc.wrongExecution {
				funded.ExecutionId = sha256.Sum256([]byte("different execution"))
			}
			if tc.wrongReference {
				other := venue.PurchaseID{42}
				funded.VenueRef = other
				ref = other.SimulatedSettlementRef()
			}
			source := &settlementVenue{
				testVenue: testVenue{
					fill:       venue.Fill{Venue: venue.SimulatedVenueTag, Ref: ref, ExecutionID: "matched execution"},
					settlement: venue.Settlement{Price: big.NewInt(75), SettledAt: chain.UnixTime(m.request.Expiry)},
				},
			}
			market := &settlementMarket{readOnlySettlementMarket: readOnlySettlementMarket{m}, funded: funded}
			s := Settle{Chain: market, Market: h.Market, ChainID: h.ChainID, Venue: source, VenueTag: venue.SimulatedVenueTag, PriceScale: big.NewInt(1),
				CallTimeout: time.Second, SignatureTTL: h.SignatureTTL, Now: h.Now}
			err = s.settle(t.Context(), m.finalized, event, m.request)
			if tc.wrongExecution || tc.wrongReference {
				if err == nil || source.settlements != 0 || market.submissions != 0 {
					t.Fatalf("settlement used a different execution: observations=%d submissions=%d err=%v",
						source.settlements, market.submissions, err)
				}
			} else if err != nil || market.submissions != 1 || source.budget < 15*time.Second {
				t.Fatalf("matching execution did not get a separate scan budget: %v, submissions=%d, err=%v",
					source.budget, market.submissions, err)
			}
		})
	}
}

type settlementVenue struct {
	testVenue
	settlements   int
	budget        time.Duration
	settlementErr error
}

func (v *settlementVenue) Settlement(ctx context.Context, ref string) (venue.Settlement, error) {
	v.settlements++
	deadline, _ := ctx.Deadline()
	v.budget = time.Until(deadline)
	if v.settlementErr != nil {
		return venue.Settlement{}, v.settlementErr
	}
	return v.testVenue.Settlement(ctx, ref)
}

type settlementMarket struct {
	readOnlySettlementMarket
	funded      *bindings.FloorMarketLoanFunded
	loan        bindings.IFloorMarketLoan
	submissions int
}

func (m *settlementMarket) Funded(context.Context, chain.RequestEvent, *types.Header, uint64) (*bindings.FloorMarketLoanFunded, error) {
	return m.funded, nil
}

func (m *settlementMarket) Loan(context.Context, *types.Header, *big.Int) (bindings.IFloorMarketLoan, error) {
	return m.loan, nil
}

func (m *settlementMarket) Settle(context.Context, *types.Header, bindings.IHedgeAttestorSettlement, *big.Int) error {
	m.submissions++
	return nil
}

func TestExternallySettledLoanRecordsLocalObservationBeforeRetirement(t *testing.T) {
	t.Parallel()
	h, m, _, event, _ := hedgeFixture(t)
	m.events = []chain.RequestEvent{event}
	m.request.Status = chain.RequestFunded
	m.head.Time, m.finalized.Time = m.request.Expiry+30, m.request.Expiry+20
	id, err := venue.NewPurchaseID(h.ChainID, h.Market, event.ID)
	if err != nil {
		t.Fatal(err)
	}
	retryable := errors.New("relay history unavailable")
	source := &settlementVenue{
		testVenue:     testVenue{fill: venue.Fill{Venue: venue.SimulatedVenueTag, Ref: id.SimulatedSettlementRef(), ExecutionID: "local"}},
		settlementErr: retryable,
	}
	market := &settlementMarket{readOnlySettlementMarket: readOnlySettlementMarket{m},
		loan: bindings.IFloorMarketLoan{Status: chain.LoanRepaid, HedgeSettled: true}}
	s := Settle{Requests: h.Requests, Chain: market, Venue: source, VenueTag: venue.SimulatedVenueTag, Market: h.Market, ChainID: h.ChainID,
		CallTimeout: h.CallTimeout, Logger: h.Logger}
	var failures *WorkFailures
	if err := s.Run(t.Context()); !errors.As(err, &failures) || failures.Count != 1 {
		t.Fatalf("expected the pass to report the failing settlement: %v", err)
	}
	work, err := store.Each[chain.RequestEvent](t.Context(), h.Store, h.workBucket(settleWork))
	if err != nil || len(work) != 1 {
		t.Fatalf("failed local observation should keep settlement work queued: %+v, %v", work, err)
	}
	source.settlementErr = nil
	if err := s.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	work, err = store.Each[chain.RequestEvent](t.Context(), h.Store, h.workBucket(settleWork))
	if err != nil || len(work) != 0 || source.settlements != 2 || market.submissions != 0 {
		t.Fatalf("terminal loan: queue=%+v observations=%d submissions=%d err=%v", work, source.settlements, market.submissions, err)
	}
}

func TestFinalizedSettledDefaultRecordsObservationBeforeSale(t *testing.T) {
	t.Parallel()
	h, m, _, event, _ := hedgeFixture(t)
	m.events = []chain.RequestEvent{event}
	m.request.Status = chain.RequestFunded
	m.head.Time, m.finalized.Time = m.request.Expiry+30, m.request.Expiry+20
	id, err := venue.NewPurchaseID(h.ChainID, h.Market, event.ID)
	if err != nil {
		t.Fatal(err)
	}
	source := &settlementVenue{testVenue: testVenue{
		fill: venue.Fill{Venue: venue.SimulatedVenueTag, Ref: id.SimulatedSettlementRef(), ExecutionID: "local"},
	}}
	market := &settlementMarket{readOnlySettlementMarket: readOnlySettlementMarket{m},
		loan: bindings.IFloorMarketLoan{Status: chain.LoanDefaulted, HedgeSettled: true}}
	s := Settle{Requests: h.Requests, Chain: market, Venue: source, VenueTag: venue.SimulatedVenueTag, Market: h.Market, ChainID: h.ChainID,
		CallTimeout: h.CallTimeout, Logger: h.Logger}
	if err := s.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	work, err := store.Each[chain.RequestEvent](t.Context(), h.Store, h.workBucket(settleWork))
	if err != nil || len(work) != 1 || source.settlements != 1 || market.submissions != 0 {
		t.Fatalf("settled default: queue=%+v observations=%d submissions=%d err=%v", work, source.settlements, market.submissions, err)
	}
}
