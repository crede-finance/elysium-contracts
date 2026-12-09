package worker

import (
	"context"
	"crypto/sha256"
	"errors"
	"math/big"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/core/types"

	"github.com/crede-finance/floor/keeper/internal/bindings"
	"github.com/crede-finance/floor/keeper/internal/chain"
	"github.com/crede-finance/floor/keeper/internal/store"
	"github.com/crede-finance/floor/keeper/internal/venue"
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
		price          int64
		wantPayoff     int64
		wrongExecution bool
		wrongReference bool
	}{
		// Collateral=10, Strike=90, Scale=4: floor(10*(90-75)/4) = floor(150/4) = 37 (rounds down from 37.5).
		{"matching execution in the money", 75, 37, false, false},
		{"matching execution at the money", 90, 0, false, false},
		{"matching execution out of the money", 105, 0, false, false},
		{"different execution with the same purchase reference", 75, 0, true, false},
		{"matching execution with another purchase's reference", 75, 0, false, true},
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
					settlement: venue.Settlement{Price: big.NewInt(tc.price), SettledAt: chain.UnixTime(m.request.Expiry)},
				},
			}
			market := &settlementMarket{readOnlySettlementMarket: readOnlySettlementMarket{m}, funded: funded}
			s := Settle{Chain: market, Market: h.Market, ChainID: h.ChainID, Venue: source, VenueTag: venue.SimulatedVenueTag, PriceScale: big.NewInt(4),
				CallTimeout: time.Second, SignatureTTL: h.SignatureTTL, Now: h.Now}
			err = s.settle(t.Context(), m.finalized, event, m.request)
			if tc.wrongExecution || tc.wrongReference {
				if err == nil || source.settlements != 0 || market.submissions != 0 {
					t.Fatalf("settlement used a different execution: observations=%d submissions=%d err=%v",
						source.settlements, market.submissions, err)
				}
				return
			}
			if err != nil || market.submissions != 1 || source.budget < 15*time.Second {
				t.Fatalf("matching execution did not get a separate scan budget: %v, submissions=%d, err=%v",
					source.budget, market.submissions, err)
			}
			got := market.lastSettlement
			wantValidUntil := m.head.Time + nonnegativeSeconds(int64(h.SignatureTTL/time.Second))
			if got.Market != h.Market || got.LoanId == nil || got.LoanId.Cmp(event.ID) != 0 {
				t.Fatalf("settlement market/loan = (%s, %v), want (%s, %v)", got.Market, got.LoanId, h.Market, event.ID)
			}
			if got.SettlementPrice == nil || got.SettlementPrice.Int64() != tc.price || got.SettledAt != m.request.Expiry {
				t.Fatalf("settlement price/time = (%v, %d), want (%d, %d)", got.SettlementPrice, got.SettledAt, tc.price, m.request.Expiry)
			}
			if got.ValidUntil != wantValidUntil {
				t.Fatalf("settlement validUntil = %d, want %d", got.ValidUntil, wantValidUntil)
			}
			if market.lastPayoff == nil || market.lastPayoff.Int64() != tc.wantPayoff {
				t.Fatalf("settlement payoff = %v, want %d", market.lastPayoff, tc.wantPayoff)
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
	funded         *bindings.FloorMarketLoanFunded
	loan           bindings.IFloorMarketLoan
	submissions    int
	auctions       int
	resolves       int
	lastSettlement bindings.IHedgeAttestorSettlement
	lastPayoff     *big.Int
}

func (m *settlementMarket) Funded(context.Context, chain.RequestEvent, *types.Header, uint64) (*bindings.FloorMarketLoanFunded, error) {
	return m.funded, nil
}

func (m *settlementMarket) Loan(context.Context, *types.Header, *big.Int) (bindings.IFloorMarketLoan, error) {
	return m.loan, nil
}

func (m *settlementMarket) Settle(_ context.Context, _ *types.Header, msg bindings.IHedgeAttestorSettlement, payoff *big.Int) error {
	m.submissions++
	m.lastSettlement = msg
	if payoff != nil {
		m.lastPayoff = new(big.Int).Set(payoff)
	}
	return nil
}

func (m *settlementMarket) StartAuction(context.Context, *big.Int) error {
	m.auctions++
	return nil
}

func (m *settlementMarket) Resolve(context.Context, *big.Int) error {
	m.resolves++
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

func TestSettleAuctionsResolutionAndLateSettlement(t *testing.T) {
	t.Parallel()
	const (
		grace    uint64 = 3600
		deadline uint64 = 7200
	)
	retryable := errors.New("settlement history unavailable")

	newFixture := func(t *testing.T, loan bindings.IFloorMarketLoan, headOffset uint64, settleErr error) (Settle, *settlementMarket, *hedgeMarket, chain.RequestEvent) {
		t.Helper()
		h, m, _, event, now := hedgeFixture(t)
		m.request.Status = chain.RequestFunded
		m.request.Terms.GracePeriod = grace
		m.request.Terms.SettlementDeadline = deadline
		m.head.Time = m.request.Expiry + headOffset
		m.finalized.Time = m.request.Expiry + headOffset
		*now = chain.UnixTime(m.head.Time)
		purchase, err := venue.NewPurchaseID(h.ChainID, h.Market, event.ID)
		if err != nil {
			t.Fatal(err)
		}
		funded := &bindings.FloorMarketLoanFunded{
			VenueRef:    purchase,
			ExecutionId: sha256.Sum256([]byte("matched execution")),
		}
		copy(funded.Venue[:], venue.SimulatedVenueTag)
		source := &settlementVenue{
			testVenue: testVenue{
				fill:       venue.Fill{Venue: venue.SimulatedVenueTag, Ref: purchase.SimulatedSettlementRef(), ExecutionID: "matched execution"},
				settlement: venue.Settlement{Price: big.NewInt(75), SettledAt: chain.UnixTime(m.request.Expiry)},
			},
			settlementErr: settleErr,
		}
		market := &settlementMarket{
			readOnlySettlementMarket: readOnlySettlementMarket{m},
			funded:                   funded,
			loan:                     loan,
		}
		s := Settle{
			Requests:     h.Requests,
			Chain:        market,
			Venue:        source,
			VenueTag:     venue.SimulatedVenueTag,
			Market:       h.Market,
			ChainID:      h.ChainID,
			PriceScale:   big.NewInt(1),
			CallTimeout:  h.CallTimeout,
			SignatureTTL: h.SignatureTTL,
			Now:          h.Now,
			Logger:       h.Logger,
		}
		return s, market, m, event
	}

	t.Run("settled active loan at exact grace boundary does not start auction", func(t *testing.T) {
		t.Parallel()
		s, market, m, event := newFixture(t, bindings.IFloorMarketLoan{Status: chain.LoanActive, HedgeSettled: true}, grace, nil)
		if err := s.handle(t.Context(), m.finalized, event); err != nil {
			t.Fatal(err)
		}
		if market.auctions != 0 {
			t.Fatalf("auctions = %d, want 0 at exact grace boundary", market.auctions)
		}
	})

	t.Run("settled active loan after grace starts auction", func(t *testing.T) {
		t.Parallel()
		s, market, m, event := newFixture(t, bindings.IFloorMarketLoan{Status: chain.LoanActive, HedgeSettled: true}, grace+1, nil)
		if err := s.handle(t.Context(), m.finalized, event); err != nil {
			t.Fatal(err)
		}
		if market.auctions != 1 || market.resolves != 0 {
			t.Fatalf("auctions = %d, resolves = %d; want 1, 0", market.auctions, market.resolves)
		}
	})

	t.Run("unsettled active loan past grace before deadline does not start auction", func(t *testing.T) {
		t.Parallel()
		// Past gracePeriod and at exact settlementDeadline so only the deadline guard blocks the auction.
		s, market, m, event := newFixture(t, bindings.IFloorMarketLoan{Status: chain.LoanActive, HedgeSettled: false}, deadline, retryable)
		err := s.handle(t.Context(), m.finalized, event)
		if !errors.Is(err, retryable) {
			t.Fatalf("err = %v, want %v", err, retryable)
		}
		if market.auctions != 0 {
			t.Fatalf("auctions = %d, want 0 before settlementDeadline", market.auctions)
		}
	})

	t.Run("unsettled active loan past deadline starts auction despite settlement failure", func(t *testing.T) {
		t.Parallel()
		s, market, m, event := newFixture(t, bindings.IFloorMarketLoan{Status: chain.LoanActive, HedgeSettled: false}, deadline+1, retryable)
		err := s.handle(t.Context(), m.finalized, event)
		if !errors.Is(err, retryable) {
			t.Fatalf("err = %v, want joined %v", err, retryable)
		}
		if market.auctions != 1 {
			t.Fatalf("auctions = %d, want 1 past settlementDeadline", market.auctions)
		}
	})

	t.Run("defaulted sold loan resolves when settled", func(t *testing.T) {
		t.Parallel()
		s, market, m, event := newFixture(t, bindings.IFloorMarketLoan{Status: chain.LoanDefaulted, Sold: true, HedgeSettled: true}, grace+10, nil)
		if err := s.handle(t.Context(), m.finalized, event); err != nil {
			t.Fatal(err)
		}
		if market.resolves != 1 || market.auctions != 0 {
			t.Fatalf("resolves = %d, auctions = %d; want 1, 0", market.resolves, market.auctions)
		}
	})

	t.Run("defaulted sold loan resolves while unsettled", func(t *testing.T) {
		t.Parallel()
		s, market, m, event := newFixture(t, bindings.IFloorMarketLoan{Status: chain.LoanDefaulted, Sold: true, HedgeSettled: false}, deadline+10, retryable)
		err := s.handle(t.Context(), m.finalized, event)
		if !errors.Is(err, retryable) {
			t.Fatalf("err = %v, want joined %v", err, retryable)
		}
		if market.resolves != 1 || market.auctions != 0 {
			t.Fatalf("resolves = %d, auctions = %d; want 1, 0", market.resolves, market.auctions)
		}
	})

	t.Run("resolved loan without settlement still submits late settle", func(t *testing.T) {
		t.Parallel()
		s, market, m, event := newFixture(t, bindings.IFloorMarketLoan{Status: chain.LoanResolved, HedgeSettled: false}, deadline+100, nil)
		if err := s.handle(t.Context(), m.finalized, event); err != nil {
			t.Fatal(err)
		}
		if market.submissions != 1 || market.auctions != 0 || market.resolves != 0 {
			t.Fatalf("submissions = %d, auctions = %d, resolves = %d; want 1, 0, 0", market.submissions, market.auctions, market.resolves)
		}
	})
}
