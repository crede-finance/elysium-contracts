package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"

	"github.com/crede-finance/floor/keeper/internal/store"

	"math/big"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"

	"github.com/crede-finance/floor/keeper/internal/bindings"
	"github.com/crede-finance/floor/keeper/internal/chain"

	"github.com/crede-finance/floor/keeper/internal/venue"
)

// A late, partial, or mismatched execution is a position, but cannot be attested for funding.
func TestFundingValidatesActualFill(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	intent := Purchase{
		ID:       venue.PurchaseID{1},
		Venue:    venue.SimulatedVenueTag,
		Spec:     venue.PutSpec{Underlying: "NVDA", Strike: big.NewInt(90), Expiry: now.Add(time.Hour), Quantity: big.NewInt(10)},
		Attempts: []Attempt{{Opened: now, Deadline: now.Add(time.Minute), Quote: venue.Quote{Premium: big.NewInt(9)}}},
	}
	base := venue.Fill{
		Venue: venue.SimulatedVenueTag, Ref: intent.ID.SimulatedSettlementRef(), ExecutionID: "execution",
		FilledAt: now, OptionType: venue.OptionTypePut, Underlying: intent.Spec.Underlying, Strike: intent.Spec.Strike,
		Expiry: intent.Spec.Expiry, Quantity: intent.Spec.Quantity, Premium: big.NewInt(9),
	}
	for _, tc := range []struct {
		name string
		edit func(*venue.Fill)
		ok   bool
	}{
		{"exact ask and borrower cap", func(*venue.Fill) {}, true},
		{"at principal", func(f *venue.Fill) { f.Premium = big.NewInt(10) }, false},
		{"another purchase's reference", func(f *venue.Fill) { f.Ref = (venue.PurchaseID{2}).Key() }, false},
		{"partial", func(f *venue.Fill) { f.Quantity = big.NewInt(9) }, false},
		{"call", func(f *venue.Fill) { f.OptionType = venue.OptionTypeCall }, false},
		{"unknown type", func(f *venue.Fill) { f.OptionType = "" }, false},
		{"late", func(f *venue.Fill) { f.FilledAt = intent.Attempts[0].Deadline }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := intent
			f := base
			tc.edit(&f)
			p.Fill = &f
			if err := p.fundable(big.NewInt(10), big.NewInt(9)); (err == nil) != tc.ok {
				t.Fatalf("fundable = %v", err)
			}
		})
	}
}

// A price by itself cannot close an unverified option. A verified call or an execution credit can.
func TestTreasuryRecoveryNeedsVerifiedTermsOrCredit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		option venue.OptionType
		credit *big.Int
		want   *big.Int
	}{
		{"unknown", "", nil, nil},
		{"verified call", venue.OptionTypeCall, nil, big.NewInt(20)},
		{"partial quantity put", venue.OptionTypePut, nil, big.NewInt(20)},
		{"confirmed zero", "", big.NewInt(0), big.NewInt(0)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			now := time.Now().UTC()
			fill := venue.Fill{
				Venue: venue.SimulatedVenueTag, Ref: (venue.PurchaseID{1}).SimulatedSettlementRef(), ExecutionID: "execution",
				Expiry: now.Add(-time.Minute), Premium: big.NewInt(3),
			}
			executed := fill
			executed.OptionType, executed.SettlementCredit = tc.option, tc.credit
			executed.Underlying, executed.Strike, executed.Quantity = "NVDA", big.NewInt(90), big.NewInt(2)
			price := int64(100)
			if tc.option == venue.OptionTypePut {
				price = 80
			}
			src := &testVenue{
				fill:       executed,
				settlement: venue.Settlement{Price: big.NewInt(price), SettledAt: now},
			}
			h := Hedge{
				Requests: Requests{Store: store.New(filepath.Join(t.TempDir(), "floor.bolt")), Scope: "fixture"},
				Venue:    src, VenueTag: venue.SimulatedVenueTag, PriceScale: big.NewInt(1),
				Now:         func() time.Time { return now },
				CallTimeout: time.Second, Logger: slog.New(slog.DiscardHandler),
			}
			p := Purchase{ID: venue.PurchaseID{1}, Venue: h.VenueTag, Status: purchaseTreasury, Fill: &fill}
			ref := p.ID.SimulatedSettlementRef()
			if err := h.Store.Update(ctx, func(tx store.Tx) error { return tx.Put(h.bucket(), ref, p) }); err != nil {
				t.Fatal(err)
			}
			if err := h.recoverTreasury(ctx, p, now); err != nil {
				t.Fatal(err)
			}
			got, _, err := store.Read[Purchase](ctx, h.Store, h.bucket(), ref)
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == nil {
				if got.Status != purchaseTreasury || got.Credit != nil {
					t.Fatalf("unknown option was closed: %+v", got)
				}
			} else if got.Status != purchaseClosed || got.Credit == nil || got.Credit.Cmp(tc.want) != 0 ||
				got.Evidence == nil || got.Evidence.ExecutionID != executed.ExecutionID {
				t.Fatalf("treasury outcome = %+v, want settled with credit %v", got, tc.want)
			}
		})
	}
}

type testVenue struct {
	venue.HedgeVenue
	fill       venue.Fill
	settlement venue.Settlement
}

func (v *testVenue) LookupPurchase(context.Context, venue.PurchaseID) (venue.Fill, error) {
	return v.fill, nil
}

func (v *testVenue) Settlement(context.Context, string) (venue.Settlement, error) {
	return v.settlement, nil
}

func TestUnfundableExecutionIsRejectedWhilePausedAndSettlesToTreasury(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		option venue.OptionType
		size   int64
		price  int64
		credit int64
		reason string
	}{
		{"partial put", venue.OptionTypePut, 4, 80, 40, "requested quantity"},
		{"call", venue.OptionTypeCall, 10, 95, 50, "does not provide put coverage"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, market, trade, event, _ := hedgeFixture(t)
			h.PriceScale = big.NewInt(1)
			ctx := t.Context()
			trade.buyErr = venue.ErrPurchasePending
			if err := h.handle(ctx, market.finalized, event); !errors.Is(err, venue.ErrPurchasePending) {
				t.Fatalf("place order: %v", err)
			}
			trade.fill.OptionType, trade.fill.Quantity = tc.option, big.NewInt(tc.size)
			market.enabled = false
			if err := h.handle(ctx, market.finalized, event); err != nil {
				t.Fatal(err)
			}
			intent := lookupIntent(t, h, event)
			if market.rejections != 1 || market.funds != 0 || !strings.Contains(intent.Reason, tc.reason) {
				t.Fatalf("unfundable execution: rejects=%d funds=%d reason=%q", market.rejections, market.funds, intent.Reason)
			}
			if err := h.handle(ctx, market.finalized, event); err != nil {
				t.Fatal(err)
			}
			treasury := lookupIntent(t, h, event)
			if treasury.Status != purchaseTreasury || treasury.Reason != intent.Reason {
				t.Fatalf("finalized rejection lost treasury position or reason: %+v", treasury)
			}
			market.head.Time = market.request.Expiry + 1
			h.Venue = &testVenue{fill: trade.fill,
				settlement: venue.Settlement{Price: big.NewInt(tc.price), SettledAt: chain.UnixTime(market.request.Expiry)}}
			if err := h.handle(ctx, market.finalized, event); err != nil {
				t.Fatal(err)
			}
			closed := lookupIntent(t, h, event)
			if closed.Status != purchaseClosed || closed.Credit == nil || closed.Credit.Int64() != tc.credit ||
				closed.Reason != intent.Reason {
				t.Fatalf("treasury recovery after chain time advanced: %+v", closed)
			}
		})
	}
}

func TestSavedFundedPurchaseCannotRetireReusedRequestID(t *testing.T) {
	t.Parallel()
	h, market, trade, event, _ := hedgeFixture(t)
	ctx := t.Context()
	id, err := venue.NewPurchaseID(h.ChainID, h.Market, event.ID)
	if err != nil {
		t.Fatal(err)
	}
	old := event
	old.BlockHash = common.Hash{99}
	stale := Purchase{ID: id, Origin: old, Venue: h.VenueTag, Account: h.Account, Status: purchaseFunded}
	if err := h.Store.Update(ctx, func(tx store.Tx) error {
		if err := tx.Put(h.bucket(), id.Key(), stale); err != nil {
			return fmt.Errorf("seed retired purchase: %w", err)
		}
		return tx.Put(h.workBucket(hedgeWork), requestKey(event), event)
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.handle(ctx, market.finalized, event); err == nil {
		t.Fatal("a different request origin reused the saved funded purchase")
	}
	if _, found, err := store.Read[chain.RequestEvent](ctx, h.Store, h.workBucket(hedgeWork), requestKey(event)); err != nil || !found {
		t.Fatalf("new request was removed: found=%t err=%v", found, err)
	}
	if trade.buys != 0 {
		t.Fatalf("unexpected venue orders: %d", trade.buys)
	}
}

// A venue fill remains recoverable until the finalized funding event proves it was used.
func TestUpgradeRestoresRetiredFundedPurchases(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		state uint8
		want  string
		funds int
	}{
		{"pending", chain.RequestPending, "", 1},
		{"cancelled", chain.RequestCancelled, purchaseTreasury, 0},
		{"rejected", chain.RequestRejected, purchaseTreasury, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, market, trade, event, _ := hedgeFixture(t)
			ctx := t.Context()
			p := seedRetiredFundedPurchase(t, h, market, event)
			market.request.Status = tc.state
			market.funds, trade.buys = 0, 0
			if err := h.Run(ctx); err != nil {
				t.Fatal(err)
			}
			got := lookupIntent(t, h, event)
			if got.Status != tc.want || got.Fill == nil || got.Fill.ExecutionID != p.Fill.ExecutionID {
				t.Fatalf("upgraded purchase status = %q, fill = %+v", got.Status, got.Fill)
			}
			work, err := store.Each[chain.RequestEvent](ctx, h.Store, h.workBucket(hedgeWork))
			if err != nil || len(work) != 1 || !sameRequestOrigin(work[0], event) {
				t.Fatalf("recoverable purchase not queued: %+v, %v", work, err)
			}
			if market.funds != tc.funds || trade.buys != 0 {
				t.Fatalf("funding calls = %d, new buys = %d", market.funds, trade.buys)
			}
			if tc.funds == 1 {
				assertFillAttestation(t, h, market, event, got, market.head.Time+nonnegativeSeconds(int64(h.SignatureTTL/time.Second)))
			}
			_, settleQueued, err := store.Read[chain.RequestEvent](ctx, h.Store, h.workBucket(settleWork), requestKey(event))
			if err != nil || settleQueued != (tc.state == chain.RequestPending) {
				t.Fatalf("settlement queued = %t, err = %v", settleQueued, err)
			}
		})
	}
}

func TestHedgeChecksSavedFundedExecutionBeforeRetiringWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		replace bool
		want    string
	}{
		{"matching", false, purchaseFunded},
		{"replacement", true, purchaseTreasury},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, market, _, event, _ := hedgeFixture(t)
			ctx := t.Context()
			p := seedRetiredFundedPurchase(t, h, market, event)
			setFinalizedFunding(t, market, p, tc.replace)
			market.loan = &bindings.IFloorMarketLoan{Status: chain.LoanActive}
			if err := h.Store.Update(ctx, func(tx store.Tx) error {
				return tx.Put(h.workBucket(hedgeWork), requestKey(event), event)
			}); err != nil {
				t.Fatal(err)
			}
			if err := h.handle(ctx, market.finalized, event); err != nil {
				t.Fatal(err)
			}
			got := lookupIntent(t, h, event)
			if market.fundedReads != 1 || got.Status != tc.want {
				t.Fatalf("funding reads = %d, status = %q, want %q", market.fundedReads, got.Status, tc.want)
			}
			_, queued, err := store.Read[chain.RequestEvent](ctx, h.Store, h.workBucket(hedgeWork), requestKey(event))
			if err != nil || queued != tc.replace {
				t.Fatalf("queued = %t, err = %v", queued, err)
			}
			work, settleQueued, err := store.Read[chain.RequestEvent](ctx, h.Store, h.workBucket(settleWork), requestKey(event))
			if err != nil || !settleQueued || !sameRequestOrigin(work, event) {
				t.Fatalf("settlement work after hedge recovery: queued = %t, work = %+v, err = %v", settleQueued, work, err)
			}
		})
	}
}

func TestFundedPurchaseUpgradeRetriesMissingFundingEvidence(t *testing.T) {
	t.Parallel()
	h, market, _, event, _ := hedgeFixture(t)
	ctx := t.Context()
	p := seedRetiredFundedPurchase(t, h, market, event)
	market.request.Status = chain.RequestFunded
	missing := errors.New("funding event temporarily unavailable")
	market.fundedErr = missing
	if err := h.UpgradeState(ctx, market, h.ChainID, h.Market); !errors.Is(err, missing) {
		t.Fatalf("upgrade accepted missing evidence: %v", err)
	}
	if _, found, err := store.Read[fundedPurchaseUpgrade](ctx, h.Store, store.FundedPurchaseUpgradeBucket, h.Scope); err != nil || found {
		t.Fatalf("upgrade advanced without evidence: found = %t, err = %v", found, err)
	}
	market.fundedErr = nil
	setFinalizedFunding(t, market, p, false)
	market.loan = &bindings.IFloorMarketLoan{Status: chain.LoanRepaid, HedgeSettled: true}
	for range 2 {
		if err := h.UpgradeState(ctx, market, h.ChainID, h.Market); err != nil {
			t.Fatal(err)
		}
	}
	if got := lookupIntent(t, h, event); got.Status != purchaseFunded || market.fundedReads != 2 {
		t.Fatalf("confirmed funding was changed or rechecked after upgrade: status = %q, reads = %d", got.Status, market.fundedReads)
	}
	if _, found, err := store.Read[chain.RequestEvent](ctx, h.Store, h.workBucket(hedgeWork), requestKey(event)); err != nil || found {
		t.Fatalf("completed work was restored: found = %t, err = %v", found, err)
	}
}

func seedRetiredFundedPurchase(t *testing.T, h Hedge, market *hedgeMarket, event chain.RequestEvent) Purchase {
	t.Helper()
	ctx := t.Context()
	if err := h.handle(ctx, market.finalized, event); err != nil {
		t.Fatal(err)
	}
	p := lookupIntent(t, h, event)
	if p.Fill == nil {
		t.Fatal("fixture did not record a fill")
	}
	p.Status = purchaseFunded
	if err := h.Store.Update(ctx, func(tx store.Tx) error {
		if err := h.indexRequest(tx, event); err != nil {
			return err
		}
		if err := tx.Delete(h.workBucket(hedgeWork), requestKey(event)); err != nil {
			return fmt.Errorf("retire legacy hedge work: %w", err)
		}
		if err := tx.Delete(h.workBucket(settleWork), requestKey(event)); err != nil {
			return fmt.Errorf("retire legacy settlement work: %w", err)
		}
		if err := tx.Put(store.RequestReconciliationCursorBucket, h.Scope, requestKey(event)); err != nil {
			return fmt.Errorf("seed legacy reconciliation cursor: %w", err)
		}
		return tx.Put(h.bucket(), p.ID.Key(), p)
	}); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestHedgeDoesNotBuyWhileHostClockPreventsSigning(t *testing.T) {
	t.Parallel()
	h, market, trade, event, now := hedgeFixture(t)
	*now = chain.UnixTime(market.head.Time + 61)
	if err := h.handle(t.Context(), market.finalized, event); err == nil {
		t.Fatal("fast host could open a position it could not sign for")
	}
	if trade.buys != 0 {
		t.Fatalf("fast host placed %d buys", trade.buys)
	}
}

func TestDelayedQuoteCannotAuthorizeBuy(t *testing.T) {
	t.Parallel()
	h, market, trade, event, now := hedgeFixture(t)
	trade.onQuote = func() { *now = chain.UnixTime(market.cutoff() + 1) }
	if err := h.handle(t.Context(), market.finalized, event); err != nil {
		t.Fatal(err)
	}
	if trade.buys != 0 || market.rejections != 0 {
		t.Fatalf("expired quote produced %d buys and %d rejections", trade.buys, market.rejections)
	}
	market.head.Time = market.cutoff() + 1
	if err := h.handle(t.Context(), market.finalized, event); err != nil {
		t.Fatal(err)
	}
	if market.cancels != 1 {
		t.Fatalf("reservation cancellations = %d", market.cancels)
	}
}

func TestPendingPurchaseReconcilesAfterFundingWindow(t *testing.T) {
	t.Parallel()
	h, market, trade, event, now := hedgeFixture(t)
	trade.buyErr = venue.ErrPurchasePending
	ctx := t.Context()
	if err := h.handle(ctx, market.finalized, event); !errors.Is(err, venue.ErrPurchasePending) {
		t.Fatalf("initial purchase = %v", err)
	}
	cutoff := market.cutoff()
	if trade.buys != 1 || !trade.deadline.Equal(chain.UnixTime(cutoff)) {
		t.Fatalf("venue order deadline = %v, buys = %d", trade.deadline, trade.buys)
	}
	market.head.Time = cutoff + 1
	*now = chain.UnixTime(cutoff + 1)
	trade.lookupErr = errors.New("venue temporarily unavailable")
	if err := h.handle(ctx, market.finalized, event); !errors.Is(err, trade.lookupErr) {
		t.Fatalf("reconcile while venue is down = %v", err)
	}
	if market.cancels != 1 {
		t.Fatal("failed reconciliation blocked cancellation")
	}

	// The last execution belongs to this request even though it was reported after the deadline.
	trade.lookupErr = nil
	trade.fill.FilledAt = trade.deadline.Add(-time.Second)
	market.finalized.Time = cutoff + 1
	if err := h.handle(ctx, market.finalized, event); err != nil {
		t.Fatal(err)
	}
	p := lookupIntent(t, h, event)
	if market.funds != 0 || trade.buys != 1 || p.Status != purchaseTreasury || p.Fill.ExecutionID != trade.fill.ExecutionID {
		t.Fatalf("late reconciliation: funds %d, buys %d, position %+v", market.funds, trade.buys, p)
	}
}

func TestPausePreservesFillUntilFundingCanResume(t *testing.T) {
	t.Parallel()
	h, market, trade, event, _ := hedgeFixture(t)
	ctx := t.Context()
	if err := h.handle(ctx, market.finalized, event); err != nil {
		t.Fatal(err)
	}
	market.enabled = false
	if err := h.handle(ctx, market.finalized, event); err != nil {
		t.Fatal(err)
	}
	if p := lookupIntent(t, h, event); p.Fill == nil || market.funds != 0 {
		t.Fatalf("paused funding changed position: %+v", p)
	}
	market.enabled = true
	if err := h.handle(ctx, market.finalized, event); err != nil {
		t.Fatal(err)
	}
	if market.funds != 1 || trade.buys != 1 {
		t.Fatalf("funds %d, buys %d after unpause", market.funds, trade.buys)
	}
	assertFillAttestation(t, h, market, event, lookupIntent(t, h, event), market.head.Time+nonnegativeSeconds(int64(h.SignatureTTL/time.Second)))
}

func hedgeFixture(t *testing.T) (Hedge, *hedgeMarket, *hedgeVenue, chain.RequestEvent, *time.Time) {
	t.Helper()
	now := time.Date(2026, 11, 20, 19, 0, 0, 0, time.UTC)
	const seconds uint64 = 1_795_201_200
	var ticker [32]byte
	copy(ticker[:], "NVDA")
	market := &hedgeMarket{
		head:      &types.Header{Number: big.NewInt(3), Time: seconds},
		finalized: &types.Header{Number: big.NewInt(2), Time: seconds - 1},
		enabled:   true,
		request: bindings.IFloorMarketRequest{
			Status: chain.RequestPending, RequestedAt: seconds - 10, Expiry: seconds + 3600,
			Strike: big.NewInt(90), Collateral: big.NewInt(10), Principal: big.NewInt(10), MaxPremium: big.NewInt(9),
			Terms: bindings.IFloorMarketTerms{RequestTimeout: 120},
		},
	}
	trade := &hedgeVenue{now: &now}
	h := Hedge{
		Requests: Requests{Store: store.New(filepath.Join(t.TempDir(), "floor.bolt")), Scope: "fixture"},
		Chain:    market, Venue: trade, VenueTag: venue.SimulatedVenueTag, Account: "test",
		ChainID: big.NewInt(31337), Market: common.Address{1}, Ticker: ticker, Underlying: "NVDA",
		CallTimeout: time.Second, SignatureTTL: 30 * time.Second,
		Now: func() time.Time { return now }, Logger: slog.New(slog.DiscardHandler),
	}
	return h, market, trade, chain.RequestEvent{ID: big.NewInt(1), BlockNumber: 2, BlockHash: market.finalized.Hash()}, &now
}

func assertFillAttestation(t *testing.T, h Hedge, market *hedgeMarket, event chain.RequestEvent, p Purchase, wantValidUntil uint64) {
	t.Helper()
	if p.Fill == nil {
		t.Fatal("cannot assert attestation without a recorded fill")
	}
	identity, err := p.Fill.PurchaseIdentity(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	got := market.lastFill
	if got.Market != h.Market || got.RequestId == nil || got.RequestId.Cmp(event.ID) != 0 {
		t.Fatalf("fill market/request = (%s, %v), want (%s, %v)", got.Market, got.RequestId, h.Market, event.ID)
	}
	if got.Venue == ([32]byte{}) || got.Venue != identity.Venue {
		t.Fatalf("fill venue = %x, want %x", got.Venue, identity.Venue)
	}
	if got.Underlying == ([32]byte{}) || got.Underlying != h.Ticker {
		t.Fatalf("fill underlying = %x, want %x", got.Underlying, h.Ticker)
	}
	if got.Strike == nil || got.Strike.Cmp(p.Fill.Strike) != 0 || got.Expiry != market.request.Expiry {
		t.Fatalf("fill strike/expiry = (%v, %d), want (%v, %d)", got.Strike, got.Expiry, p.Fill.Strike, market.request.Expiry)
	}
	if got.Quantity == nil || got.Quantity.Cmp(p.Fill.Quantity) != 0 || got.Premium == nil || got.Premium.Cmp(p.Fill.Premium) != 0 {
		t.Fatalf("fill quantity/premium = (%v, %v), want (%v, %v)", got.Quantity, got.Premium, p.Fill.Quantity, p.Fill.Premium)
	}
	if got.VenueRef != identity.Ref || got.ExecutionId != identity.ExecutionID {
		t.Fatalf("fill ref/exec = (%x, %x), want (%x, %x)", got.VenueRef, got.ExecutionId, identity.Ref, identity.ExecutionID)
	}
	if got.ValidUntil != wantValidUntil {
		t.Fatalf("fill validUntil = %d, want %d", got.ValidUntil, wantValidUntil)
	}
}

func lookupIntent(t *testing.T, h Hedge, event chain.RequestEvent) Purchase {
	t.Helper()
	id, err := venue.NewPurchaseID(h.ChainID, h.Market, event.ID)
	if err != nil {
		t.Fatal(err)
	}
	p, found, err := store.Read[Purchase](t.Context(), h.Store, h.bucket(), id.SimulatedSettlementRef())
	if err != nil || !found {
		t.Fatalf("read purchase: %+v, %v", p, err)
	}
	return p
}

type hedgeMarket struct {
	HedgeChain
	head, finalized                    *types.Header
	request                            bindings.IFloorMarketRequest
	loan                               *bindings.IFloorMarketLoan
	loanErr                            error
	funded                             *bindings.FloorMarketLoanFunded
	seenBlocks                         map[uint64]common.Hash
	enabled                            bool
	cancelErr, discoveryErr, fundedErr error
	events                             []chain.RequestEvent
	requestReads, fundedReads          int
	cancels, rejections, funds         int
	lastFill                           bindings.IHedgeAttestorFill
}

func (m *hedgeMarket) Head(context.Context) (*types.Header, error)      { return m.head, nil }
func (m *hedgeMarket) Finalized(context.Context) (*types.Header, error) { return m.finalized, nil }
func (m *hedgeMarket) BlockHash(_ context.Context, block uint64) (common.Hash, error) {
	if m.finalized != nil && m.finalized.Number.Uint64() == block {
		if m.seenBlocks == nil {
			m.seenBlocks = make(map[uint64]common.Hash)
		}
		hash := m.finalized.Hash()
		m.seenBlocks[block] = hash
		return hash, nil
	}
	if hash, ok := m.seenBlocks[block]; ok {
		return hash, nil
	}
	return common.BigToHash(new(big.Int).SetUint64(block + 1)), nil
}
func (m *hedgeMarket) Canonical(context.Context, *types.Header, chain.RequestEvent) (bool, error) {
	return true, nil
}
func (m *hedgeMarket) Request(context.Context, *types.Header, *big.Int) (bindings.IFloorMarketRequest, error) {
	m.requestReads++
	return m.request, nil
}
func (m *hedgeMarket) Funded(context.Context, chain.RequestEvent, *types.Header, uint64) (*bindings.FloorMarketLoanFunded, error) {
	m.fundedReads++
	return m.funded, m.fundedErr
}
func (m *hedgeMarket) Loan(context.Context, *types.Header, *big.Int) (bindings.IFloorMarketLoan, error) {
	if m.loanErr != nil {
		return bindings.IFloorMarketLoan{}, m.loanErr
	}
	if m.loan == nil {
		panic("unexpected loan read")
	}
	return *m.loan, nil
}

func (m *hedgeMarket) Requests(context.Context, uint64, uint64) ([]chain.RequestEvent, error) {
	return m.events, m.discoveryErr
}
func (m *hedgeMarket) FundingEnabled(context.Context, *types.Header) (bool, error) {
	return m.enabled, nil
}
func (m *hedgeMarket) Fund(_ context.Context, _ *types.Header, fill bindings.IHedgeAttestorFill) error {
	m.funds++
	m.lastFill = fill
	return nil
}
func (m *hedgeMarket) Reject(context.Context, *big.Int) error {
	m.rejections++
	m.request.Status = chain.RequestRejected
	return nil
}
func (m *hedgeMarket) Cancel(context.Context, *big.Int) error {
	m.cancels++
	if m.cancelErr != nil {
		return m.cancelErr
	}
	m.request.Status = chain.RequestCancelled
	return nil
}
func (m *hedgeMarket) cutoff() uint64 { return m.request.RequestedAt + m.request.Terms.RequestTimeout }

type hedgeVenue struct {
	venue.HedgeVenue
	now               *time.Time
	onQuote, onLookup func()
	quoteTTL          time.Duration
	premium           *big.Int
	quoteErr          error
	buys              int
	deadline          time.Time
	buyErr, lookupErr error
	fill              venue.Fill
}

func (v *hedgeVenue) Quote(context.Context, venue.PutSpec) (venue.Quote, error) {
	if v.onQuote != nil {
		v.onQuote()
	}
	if v.quoteErr != nil {
		return venue.Quote{}, v.quoteErr
	}
	ttl, premium := v.quoteTTL, v.premium
	if ttl == 0 {
		ttl = 5 * time.Minute
	}
	if premium == nil {
		premium = big.NewInt(9)
	}
	return venue.Quote{Premium: premium, ValidUntil: v.now.Add(ttl), SettlementRelay: common.Address{1}}, nil
}

func (v *hedgeVenue) Buy(_ context.Context, id venue.PurchaseID, spec venue.PutSpec, q venue.Quote,
	deadline time.Time,
) (venue.Fill, error) {
	v.buys++
	v.deadline = deadline
	if q.ValidUntil.Before(deadline) {
		v.deadline = q.ValidUntil
	}
	v.fill = venue.Fill{
		Venue: venue.SimulatedVenueTag, Ref: id.SimulatedSettlementRef(), ExecutionID: "execution",
		FilledAt: *v.now, SettlementRelay: q.SettlementRelay, OptionType: venue.OptionTypePut, Underlying: spec.Underlying,
		Strike: spec.Strike, Expiry: spec.Expiry, Quantity: spec.Quantity, Premium: q.Premium,
	}
	return v.fill, v.buyErr
}

func (v *hedgeVenue) LookupPurchase(context.Context, venue.PurchaseID) (venue.Fill, error) {
	if v.onLookup != nil {
		v.onLookup()
	}
	return v.fill, v.lookupErr
}

func TestAbsentPurchaseRetriesPersistedQuoteBeforeCutoff(t *testing.T) {
	t.Parallel()
	h, market, trade, event, now := hedgeFixture(t)
	trade.buyErr = context.DeadlineExceeded
	if err := h.handle(t.Context(), market.finalized, event); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("first buy: %v", err)
	}
	trade.buyErr, trade.lookupErr = nil, venue.ErrPurchaseNotFound
	trade.onQuote = func() { t.Fatal("still-valid quote was replaced") }
	*now = now.Add(time.Second)
	if err := h.handle(t.Context(), market.finalized, event); err != nil {
		t.Fatal(err)
	}
	p := lookupIntent(t, h, event)
	if trade.buys != 2 || len(p.Attempts) != 1 || p.Fill == nil {
		t.Fatalf("persisted attempt was not retried: buys=%d purchase=%+v", trade.buys, p)
	}
}

func TestAbsenceBeforeDeadlineCannotDiscardExecution(t *testing.T) {
	t.Parallel()
	h, market, trade, event, now := hedgeFixture(t)
	trade.quoteTTL = time.Second
	trade.buyErr = context.DeadlineExceeded
	if err := h.handle(t.Context(), market.finalized, event); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("first buy: %v", err)
	}
	// Another process observed absence, then the first submission executed and crashed.
	trade.lookupErr = venue.ErrPurchaseNotFound
	trade.onLookup = func() { *now = trade.deadline }
	trade.premium = big.NewInt(10)
	if err := h.handle(t.Context(), market.finalized, event); err != nil {
		t.Fatal(err)
	}
	if market.rejections != 0 {
		t.Fatal("absence observed before the deadline caused a terminal rejection")
	}
	trade.onLookup, trade.lookupErr = nil, nil
	if err := h.handle(t.Context(), market.finalized, event); err != nil {
		t.Fatal(err)
	}
	if p := lookupIntent(t, h, event); p.Fill == nil || market.funds != 1 || trade.buys != 1 {
		t.Fatalf("execution was not recovered: %+v, funds=%d buys=%d", p, market.funds, trade.buys)
	}
}

func TestExistingFillFundsAtOnchainCutoff(t *testing.T) {
	t.Parallel()
	h, market, _, event, now := hedgeFixture(t)
	if err := h.handle(t.Context(), market.finalized, event); err != nil {
		t.Fatal(err)
	}
	market.head.Time = market.cutoff()
	*now = chain.UnixTime(market.cutoff() + 1)
	if err := h.handle(t.Context(), market.finalized, event); err != nil {
		t.Fatal(err)
	}
	if market.funds != 1 {
		t.Fatal("onchain funding cutoff is inclusive for a completed fill")
	}
	assertFillAttestation(t, h, market, event, lookupIntent(t, h, event), market.cutoff())
}

func TestTreasuryAccountingWhileCancelPending(t *testing.T) {
	t.Parallel()
	h, market, _, event, now := hedgeFixture(t)
	if err := h.handle(t.Context(), market.finalized, event); err != nil {
		t.Fatal(err)
	}
	*now = chain.UnixTime(market.cutoff() + 1)
	market.head.Time, market.finalized.Time = market.cutoff()+1, market.cutoff()+1
	market.cancelErr = chain.ErrTxPending
	for range 2 {
		if err := h.handle(t.Context(), market.finalized, event); !errors.Is(err, chain.ErrTxPending) {
			t.Fatalf("pending cancellation: %v", err)
		}
	}
	if p := lookupIntent(t, h, event); p.Status != purchaseTreasury || market.cancels != 2 {
		t.Fatalf("treasury position not booked or reservation release stopped: %+v, cancels=%d", p, market.cancels)
	}
}

func TestTerminalRequestsLeaveEachWorkQueue(t *testing.T) {
	t.Parallel()
	h, market, _, first, _ := hedgeFixture(t)
	second := first
	second.ID = big.NewInt(2)
	market.request.Status = chain.RequestCancelled
	market.events = []chain.RequestEvent{first, second}
	s := Settle{Requests: h.Requests, Chain: readOnlySettlementMarket{market}, ChainID: h.ChainID, Market: h.Market, Logger: h.Logger}
	for range 2 {
		if err := h.Run(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := s.Run(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if want := 4; market.requestReads != want {
		t.Fatalf("finalized cancellations were reread: got %d request reads, want %d", market.requestReads, want)
	}
	audit, err := store.Each[chain.RequestEvent](t.Context(), h.Store, "finalized-requests/"+h.Scope)
	if err != nil || len(audit) != 2 {
		t.Fatalf("finalized audit history lost: %v, %v", audit, err)
	}
}

type readOnlySettlementMarket struct{ *hedgeMarket }

func (readOnlySettlementMarket) Loan(context.Context, *types.Header, *big.Int) (bindings.IFloorMarketLoan, error) {
	panic("unexpected loan read")
}
func (readOnlySettlementMarket) Settle(context.Context, *types.Header, bindings.IHedgeAttestorSettlement, *big.Int) error {
	panic("unexpected settlement")
}
func (readOnlySettlementMarket) StartAuction(context.Context, *big.Int) error {
	panic("unexpected auction")
}
func (readOnlySettlementMarket) Resolve(context.Context, *big.Int) error {
	panic("unexpected resolve")
}

func TestLegacyUnfilledRecordCanRecoverTreasuryExecution(t *testing.T) {
	t.Parallel()
	h, market, trade, event, now := hedgeFixture(t)
	trade.buyErr = context.DeadlineExceeded
	if err := h.handle(t.Context(), market.finalized, event); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("lost buy response: %v", err)
	}
	p := lookupIntent(t, h, event)
	p.Status = purchaseUnfilled
	if err := h.Store.Update(t.Context(), func(tx store.Tx) error {
		return tx.Put(h.bucket(), p.ID.SimulatedSettlementRef(), p)
	}); err != nil {
		t.Fatal(err)
	}
	market.request.Status = chain.RequestRejected
	*now = chain.UnixTime(market.cutoff() + 1)
	if err := h.handle(t.Context(), market.finalized, event); err != nil {
		t.Fatal(err)
	}
	if p := lookupIntent(t, h, event); p.Fill == nil || p.Status != purchaseTreasury {
		t.Fatalf("legacy record hid the original fill: %+v", p)
	}
}

func TestConfirmedAbsenceAfterDeadlineAllowsFreshQuote(t *testing.T) {
	t.Parallel()
	h, market, trade, event, now := hedgeFixture(t)
	trade.buyErr, trade.quoteTTL = context.DeadlineExceeded, time.Second
	if err := h.handle(t.Context(), market.finalized, event); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("first buy: %v", err)
	}
	*now = trade.deadline
	trade.buyErr, trade.lookupErr = nil, venue.ErrPurchaseNotFound
	trade.premium = big.NewInt(8)
	if err := h.handle(t.Context(), market.finalized, event); err != nil {
		t.Fatal(err)
	}
	p := lookupIntent(t, h, event)
	if len(p.Attempts) != 2 || p.Fill == nil || p.Fill.Premium.Cmp(trade.premium) != 0 {
		t.Fatalf("fresh quote not recorded after post-deadline lookup: %+v", p)
	}
}

func TestWorkQueuesBackfillExistingCursor(t *testing.T) {
	t.Parallel()
	h, market, _, event, _ := hedgeFixture(t)
	ctx := t.Context()
	if err := h.Store.Update(ctx, func(tx store.Tx) error {
		if err := tx.Put(h.auditBucket(), requestKey(event), event); err != nil {
			return fmt.Errorf("seed legacy audit record: %w", err)
		}
		return tx.Put("request-cursors", h.Scope, market.finalized.Number.Uint64()+1)
	}); err != nil {
		t.Fatal(err)
	}
	market.request.Status = chain.RequestRejected
	s := Settle{Requests: h.Requests, Chain: readOnlySettlementMarket{market}, ChainID: h.ChainID, Market: h.Market, Logger: h.Logger}
	for range 2 {
		if err := s.Run(ctx); err != nil {
			t.Fatal(err)
		}
		if err := h.Run(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if market.requestReads != 1 {
		t.Fatalf("expected one reconciliation read for the completed legacy request, got %d", market.requestReads)
	}
}

func TestBothQueuesPickUpAnOlderKeepersAuditWrite(t *testing.T) {
	t.Parallel()
	h, market, _, event, _ := hedgeFixture(t)
	ctx := t.Context()
	market.request.Status = chain.RequestRejected
	s := Settle{Requests: h.Requests, Chain: readOnlySettlementMarket{market}, ChainID: h.ChainID, Market: h.Market, Logger: h.Logger}
	if err := h.Run(ctx); err != nil {
		t.Fatal(err)
	}
	// An older keeper only writes finalized audit records and the shared discovery cursor.
	if err := h.Store.Update(ctx, func(tx store.Tx) error {
		if err := tx.Put(h.auditBucket(), requestKey(event), event); err != nil {
			return fmt.Errorf("store older keeper audit entry: %w", err)
		}
		return tx.Put("request-cursors", h.Scope, market.finalized.Number.Uint64()+1)
	}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := h.Run(ctx); err != nil {
			t.Fatal(err)
		}
		if err := s.Run(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if market.requestReads != 1 {
		t.Fatalf("legacy terminal audit should be reconciled once without reopening work, got %d reads", market.requestReads)
	}
}

func TestQueuedPurchaseFundsDuringLogDiscoveryFailure(t *testing.T) {
	t.Parallel()
	h, market, _, event, _ := hedgeFixture(t)
	market.events = []chain.RequestEvent{event}
	if err := h.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if p := lookupIntent(t, h, event); p.Fill == nil {
		t.Fatal("fixture did not persist a completed fill")
	}
	market.finalized.Number = new(big.Int).Set(market.head.Number)
	market.discoveryErr = errors.New("loan request log query unavailable")
	if err := h.Run(t.Context()); !errors.Is(err, market.discoveryErr) {
		t.Fatalf("discovery outage should remain visible: %v", err)
	}
	if market.funds != 1 {
		t.Fatal("log discovery blocked funding an already queued fill")
	}
}

func TestLegacyQuoteIsRepricedBeforeFundingCutoff(t *testing.T) {
	t.Parallel()
	h, market, trade, event, now := hedgeFixture(t)
	trade.buyErr = context.DeadlineExceeded
	if err := h.handle(t.Context(), market.finalized, event); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("persist legacy attempt: %v", err)
	}
	p := lookupIntent(t, h, event)
	p.Attempts[0].Quote.SettlementRelay = common.Address{}
	if !p.Attempts[0].Deadline.Equal(chain.UnixTime(market.cutoff())) {
		t.Fatal("fixture must use the full funding window")
	}
	if err := h.Store.Update(t.Context(), func(tx store.Tx) error {
		return tx.Put(h.bucket(), p.ID.SimulatedSettlementRef(), p)
	}); err != nil {
		t.Fatal(err)
	}
	trade.lookupErr, trade.buyErr = venue.ErrPurchaseNotFound, nil
	trade.premium = big.NewInt(10)
	*now = now.Add(time.Second)
	if err := h.handle(t.Context(), market.finalized, event); err != nil {
		t.Fatal(err)
	}
	if market.rejections != 0 || trade.buys != 1 {
		t.Fatal("unaffordable early requote closed or resubmitted a potentially executing legacy attempt")
	}
	trade.premium = big.NewInt(8)
	if err := h.handle(t.Context(), market.finalized, event); err != nil {
		t.Fatal(err)
	}
	p = lookupIntent(t, h, event)
	if len(p.Attempts) != 2 || p.Fill == nil || p.Fill.Premium.Cmp(trade.premium) != 0 ||
		p.Attempts[1].Quote.SettlementRelay == (common.Address{}) {
		t.Fatalf("legacy attempt did not recover using a fresh bound quote: %+v", p)
	}
	if err := p.fundable(market.request.Principal, market.request.MaxPremium); err != nil {
		t.Fatalf("fresh bound fill was not fundable: %v", err)
	}
	p.Fill.SettlementRelay = common.Address{2}
	if err := p.fundable(market.request.Principal, market.request.MaxPremium); err == nil {
		t.Fatal("fill from the wrong relay matched the migrated quote")
	}
}

func TestRejectWithoutExecution(t *testing.T) {
	t.Parallel()
	type failureCase struct {
		name  string
		setup func(*hedgeMarket, *hedgeVenue)
	}
	failures := []failureCase{
		{
			name: "unlisted expiry",
			setup: func(_ *hedgeMarket, trade *hedgeVenue) {
				trade.quoteErr = venue.ErrExpiryNotListed
			},
		},
		{
			name: "premium exceeds maxPremium",
			setup: func(market *hedgeMarket, trade *hedgeVenue) {
				market.request.Principal = big.NewInt(12)
				market.request.MaxPremium = big.NewInt(9)
				trade.premium = big.NewInt(10)
			},
		},
		{
			name: "premium at principal",
			setup: func(market *hedgeMarket, trade *hedgeVenue) {
				// Isolate the principal bound by keeping MaxPremium >= Principal.
				market.request.Principal = big.NewInt(10)
				market.request.MaxPremium = big.NewInt(10)
				trade.premium = big.NewInt(10)
			},
		},
	}

	for _, fc := range failures {
		t.Run(fc.name, func(t *testing.T) {
			t.Parallel()
			t.Run("no prior attempt rejects", func(t *testing.T) {
				t.Parallel()
				h, market, trade, event, _ := hedgeFixture(t)
				fc.setup(market, trade)
				if err := h.handle(t.Context(), market.finalized, event); err != nil {
					t.Fatal(err)
				}
				if market.rejections != 1 || trade.buys != 0 {
					t.Fatalf("rejections = %d, buys = %d; want 1, 0", market.rejections, trade.buys)
				}
				p := lookupIntent(t, h, event)
				if p.Status != purchaseUnfilled || !p.UnfilledVerified {
					t.Fatalf("rejected intent = %+v, want verified unfilled", p)
				}
			})

			t.Run("legacy unbound prior attempt suppresses rejection", func(t *testing.T) {
				t.Parallel()
				h, market, trade, event, now := hedgeFixture(t)
				id, err := venue.NewPurchaseID(h.ChainID, h.Market, event.ID)
				if err != nil {
					t.Fatal(err)
				}
				prior := Purchase{
					ID: id, Origin: event, Venue: h.VenueTag, Account: h.Account,
					Spec: venue.PutSpec{
						Underlying: h.Underlying, Strike: market.request.Strike,
						Expiry: chain.UnixTime(market.request.Expiry), Quantity: market.request.Collateral,
					},
					Attempts: []Attempt{{
						Opened:   *now,
						Deadline: chain.UnixTime(market.cutoff()),
						Quote:    venue.Quote{Premium: big.NewInt(9), ValidUntil: chain.UnixTime(market.cutoff())},
					}},
				}
				if err := h.Store.Update(t.Context(), func(tx store.Tx) error {
					return tx.Put(h.bucket(), id.Key(), prior)
				}); err != nil {
					t.Fatal(err)
				}
				trade.lookupErr = venue.ErrPurchaseNotFound
				fc.setup(market, trade)
				*now = now.Add(time.Second)
				if err := h.handle(t.Context(), market.finalized, event); err != nil {
					t.Fatal(err)
				}
				if market.rejections != 0 || trade.buys != 0 {
					t.Fatalf("rejections = %d, buys = %d; want 0, 0", market.rejections, trade.buys)
				}
				if got := lookupIntent(t, h, event); got.Status != "" {
					t.Fatalf("prior attempt was unexpectedly closed: %+v", got)
				}
			})

			t.Run("earlier live attempt suppresses rejection", func(t *testing.T) {
				t.Parallel()
				h, market, trade, event, now := hedgeFixture(t)
				id, err := venue.NewPurchaseID(h.ChainID, h.Market, event.ID)
				if err != nil {
					t.Fatal(err)
				}
				prior := Purchase{
					ID: id, Origin: event, Venue: h.VenueTag, Account: h.Account,
					Spec: venue.PutSpec{
						Underlying: h.Underlying, Strike: market.request.Strike,
						Expiry: chain.UnixTime(market.request.Expiry), Quantity: market.request.Collateral,
					},
					Attempts: []Attempt{
						{
							Opened:   *now,
							Deadline: now.Add(10 * time.Second),
							Quote:    venue.Quote{Premium: big.NewInt(9), ValidUntil: now.Add(10 * time.Second), SettlementRelay: common.Address{1}},
						},
						{
							Opened:   *now,
							Deadline: now.Add(time.Second),
							Quote:    venue.Quote{Premium: big.NewInt(9), ValidUntil: now.Add(time.Second), SettlementRelay: common.Address{1}},
						},
					},
				}
				if err := h.Store.Update(t.Context(), func(tx store.Tx) error {
					return tx.Put(h.bucket(), id.Key(), prior)
				}); err != nil {
					t.Fatal(err)
				}
				trade.lookupErr = venue.ErrPurchaseNotFound
				fc.setup(market, trade)
				// Last attempt's deadline has passed, but the earlier attempt may still execute.
				*now = now.Add(2 * time.Second)
				if err := h.handle(t.Context(), market.finalized, event); err != nil {
					t.Fatal(err)
				}
				if market.rejections != 0 || trade.buys != 0 {
					t.Fatalf("rejections = %d, buys = %d; want 0, 0", market.rejections, trade.buys)
				}
				if got := lookupIntent(t, h, event); got.Status != "" {
					t.Fatalf("earlier live attempt was closed: %+v", got)
				}
			})

			t.Run("at cutoff does not reject", func(t *testing.T) {
				t.Parallel()
				h, market, trade, event, now := hedgeFixture(t)
				fc.setup(market, trade)
				// Advance inside onQuote so handle passes the entry guard and hits rejectWithoutExecution's cutoff check.
				trade.onQuote = func() { *now = chain.UnixTime(market.cutoff()) }
				if err := h.handle(t.Context(), market.finalized, event); err != nil {
					t.Fatal(err)
				}
				if market.rejections != 0 || trade.buys != 0 {
					t.Fatalf("rejections = %d, buys = %d; want 0, 0", market.rejections, trade.buys)
				}
				id, err := venue.NewPurchaseID(h.ChainID, h.Market, event.ID)
				if err != nil {
					t.Fatal(err)
				}
				if got, found, err := store.Read[Purchase](t.Context(), h.Store, h.bucket(), id.Key()); err != nil || found {
					t.Fatalf("at-cutoff quote persisted intent: found=%t got=%+v err=%v", found, got, err)
				}
			})
		})
	}
}

func TestConfirmedAbsentTerminalRequestReleasesIntentRelay(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h, market, trade, event, now := hedgeFixture(t)
	trade.quoteTTL = time.Second
	trade.buyErr = context.DeadlineExceeded
	if err := h.Store.Update(ctx, func(tx store.Tx) error {
		return tx.Put(h.workBucket(hedgeWork), requestKey(event), event)
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.handle(ctx, market.finalized, event); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("seed attempt: %v", err)
	}
	market.request.Status = chain.RequestCancelled
	trade.buyErr = nil

	// Pre-deadline absence must keep the intent open and its relay pinned.
	trade.lookupErr = venue.ErrPurchaseNotFound
	if err := h.handle(ctx, market.finalized, event); err != nil {
		t.Fatal(err)
	}
	relays, err := h.OpenIntentRelays(ctx)
	if err != nil || len(relays) != 1 || relays[0] != (common.Address{1}) {
		t.Fatalf("pre-deadline relays = %v, err = %v; want [0x01...]", relays, err)
	}

	// Post-deadline pending lookup must still keep the relay pinned.
	*now = trade.deadline
	trade.lookupErr = venue.ErrPurchasePending
	if err := h.handle(ctx, market.finalized, event); !errors.Is(err, venue.ErrPurchasePending) {
		t.Fatalf("pending lookup: %v", err)
	}
	relays, err = h.OpenIntentRelays(ctx)
	if err != nil || len(relays) != 1 {
		t.Fatalf("pending lookup relays = %v, err = %v; want 1", relays, err)
	}

	// Post-deadline confirmed absence persists verified unfilled, retires work, and releases the relay.
	trade.lookupErr = venue.ErrPurchaseNotFound
	if err := h.handle(ctx, market.finalized, event); err != nil {
		t.Fatal(err)
	}
	p := lookupIntent(t, h, event)
	if p.Status != purchaseUnfilled || !p.UnfilledVerified {
		t.Fatalf("retired intent = %+v, want verified unfilled", p)
	}
	relays, err = h.OpenIntentRelays(ctx)
	if err != nil || len(relays) != 0 {
		t.Fatalf("relays after retirement = %v, err = %v; want empty", relays, err)
	}
	if _, queued, err := store.Read[chain.RequestEvent](ctx, h.Store, h.workBucket(hedgeWork), requestKey(event)); err != nil || queued {
		t.Fatalf("hedge work after retirement: queued=%t err=%v", queued, err)
	}
}

func TestHedgeExecutionBudget(t *testing.T) {
	t.Parallel()
	if got := HedgeExecutionBudget(time.Second, 10*time.Second, 15*time.Second, 30*time.Second); got != 67*time.Second {
		t.Fatalf("default HedgeExecutionBudget = %s, want 67s", got)
	}
	for _, tc := range []struct {
		name         string
		poll         time.Duration
		callTimeout  time.Duration
		quoteTTL     time.Duration
		signatureTTL time.Duration
		want         time.Duration
	}{
		{"poll contributes twice", 3 * time.Second, 10 * time.Second, 15 * time.Second, 30 * time.Second, 71 * time.Second},
		{"call timeout contributes twice", time.Second, 12 * time.Second, 15 * time.Second, 30 * time.Second, 71 * time.Second},
		{"quote ttl contributes once", time.Second, 10 * time.Second, 20 * time.Second, 30 * time.Second, 72 * time.Second},
		{"signature ttl contributes once", time.Second, 10 * time.Second, 15 * time.Second, 45 * time.Second, 82 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := HedgeExecutionBudget(tc.poll, tc.callTimeout, tc.quoteTTL, tc.signatureTTL); got != tc.want {
				t.Fatalf("HedgeExecutionBudget(%s, %s, %s, %s) = %s, want %s",
					tc.poll, tc.callTimeout, tc.quoteTTL, tc.signatureTTL, got, tc.want)
			}
		})
	}
}
