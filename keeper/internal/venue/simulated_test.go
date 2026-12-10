package venue

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"math"
	"math/big"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"

	"github.com/crede-finance/floor/keeper/internal/pricing"
	"github.com/crede-finance/floor/keeper/internal/store"
)

type relayHistory struct {
	observations map[common.Address][]Observation
	err          error
	spot         *big.Int
	spotErr      error
}

func (h relayHistory) History(_ context.Context, relay common.Address, _ string, _, _ time.Time) ([]Observation, error) {
	return h.observations[relay], h.err
}

func (h relayHistory) Spot(_ context.Context, _ common.Address, _ string) (*big.Int, error) {
	if h.spotErr != nil {
		return nil, h.spotErr
	}
	if h.spot != nil {
		return h.spot, nil
	}
	return big.NewInt(100), nil
}

// One durable execution and one pinned observation per purchase, even with identical terms and empty quote IDs.
func TestSimulatedExecutionAndPinnedSettlement(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	expiry := time.Date(2026, 11, 20, 20, 0, 0, 0, time.UTC)
	now := expiry.Add(-time.Hour)
	first, second := common.Address{1}, common.Address{2}
	history := &relayHistory{observations: map[common.Address][]Observation{
		first: {
			{Price: big.NewInt(70), Timestamp: expiry.Add(-time.Minute), IncludedAt: expiry},
			{Price: big.NewInt(30), Timestamp: expiry, IncludedAt: expiry.Add(time.Second)},
		},
		second: {{Price: big.NewInt(77), Timestamp: expiry.Add(-time.Minute - time.Second), IncludedAt: expiry}},
	}}
	db := store.New(filepath.Join(t.TempDir(), "floor.bolt"))
	spec := PutSpec{"NVDA", big.NewInt(90), expiry, big.NewInt(10)}
	q := Quote{Premium: big.NewInt(1), ValidUntil: now.Add(time.Minute), SettlementRelay: first}
	deadline := now.Add(time.Second)
	v := SimulatedVenue{Store: db, Relay: first, Marks: history, Now: func() time.Time { return now }}
	id1, id2, id3 := PurchaseID{1}, PurchaseID{2}, PurchaseID{3}

	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if fill, err := v.Buy(ctx, id1, spec, q, deadline); err != nil || fill.ExecutionID != id1.SimulatedSettlementRef() {
				t.Errorf("concurrent buy: %+v, %v", fill, err)
			}
		})
	}
	wg.Wait()

	restarted := v
	restarted.Relay = second
	q.SettlementRelay = second
	fill2, err := restarted.Buy(ctx, id2, spec, q, deadline)
	if err != nil || fill2.Ref == id1.SimulatedSettlementRef() {
		t.Fatalf("second buy: %+v, %v", fill2, err)
	}
	missing := restarted
	missing.Relay = common.Address{3}
	q.SettlementRelay = missing.Relay
	fill3, err := missing.Buy(ctx, id3, spec, q, deadline)
	if err != nil {
		t.Fatal(err)
	}
	now = deadline
	if _, err := restarted.Buy(ctx, PurchaseID{4}, spec, q, deadline); !errors.Is(err, ErrPurchaseUnfilled) {
		t.Fatalf("buy at exclusive deadline: %v", err)
	}
	fill1, err := restarted.LookupPurchase(ctx, id1)
	if err != nil || fill1.Ref != id1.SimulatedSettlementRef() {
		t.Fatalf("reconcile after deadline: %+v, %v", fill1, err)
	}

	history.err = errors.New("incomplete history")
	if _, err := restarted.Settlement(ctx, fill1.Ref); err == nil {
		t.Fatal("incomplete history settled a position")
	}
	history.err = nil
	for ref, want := range map[string]int64{fill1.Ref: 70, fill2.Ref: 90, fill3.Ref: 90} {
		got, err := restarted.Settlement(ctx, ref)
		if err != nil || got.Price.Int64() != want || !got.SettledAt.Equal(expiry) {
			t.Fatalf("settlement %s: %+v, %v; want %d", ref, got, err, want)
		}
	}
	delete(history.observations, first)
	got, err := restarted.Settlement(ctx, fill1.Ref)
	if err != nil || got.Price.Int64() != 70 {
		t.Fatalf("persisted settlement changed: %+v, %v", got, err)
	}
}

func TestSimulatedInFlightOrderExpiresBeforeDurableExecution(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	expiry := time.Date(2026, 11, 20, 20, 0, 0, 0, time.UTC)
	deadline := expiry.Add(-time.Hour)
	var expired atomic.Bool
	db := store.New(filepath.Join(t.TempDir(), "floor.bolt"))
	v := SimulatedVenue{Store: db, Relay: common.Address{1}, Now: func() time.Time {
		if expired.Load() {
			return deadline
		}
		return deadline.Add(-time.Second)
	}}
	locked, release := make(chan struct{}), make(chan struct{})
	lockDone := make(chan error, 1)
	go func() {
		lockDone <- db.Update(ctx, func(store.Tx) error {
			close(locked)
			<-release
			return nil
		})
	}()
	<-locked
	started := make(chan struct{})
	outcome := make(chan error, 1)
	id := PurchaseID{1}
	go func() {
		close(started)
		spec := PutSpec{"NVDA", big.NewInt(90), expiry, big.NewInt(10)}
		q := Quote{Premium: big.NewInt(1), ValidUntil: expiry, SettlementRelay: v.Relay}
		_, err := v.Buy(ctx, id, spec, q, deadline)
		outcome <- err
	}()
	<-started
	expired.Store(true)
	close(release)
	if err := <-lockDone; err != nil {
		t.Fatal(err)
	}
	if err := <-outcome; !errors.Is(err, ErrPurchaseUnfilled) {
		t.Fatalf("in-flight buy at cutoff: %v", err)
	}
	restarted := v
	if _, err := restarted.LookupPurchase(ctx, id); !errors.Is(err, ErrPurchaseUnfilled) {
		t.Fatalf("expired order lost its terminal outcome: %v", err)
	}
	spec := PutSpec{"NVDA", big.NewInt(90), expiry, big.NewInt(10)}
	quote := Quote{Premium: big.NewInt(1), ValidUntil: expiry, SettlementRelay: v.Relay}
	if _, err := restarted.Buy(ctx, id, spec, quote, expiry); !errors.Is(err, ErrPurchaseUnfilled) {
		t.Fatalf("fresh quote reopened a terminal order: %v", err)
	}
}

func TestSimulatedVenueRejectsStoredFillForAnotherPurchase(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := store.New(filepath.Join(t.TempDir(), "floor.bolt"))
	v := SimulatedVenue{Store: db, Scope: "fixture"}
	id, other := PurchaseID{1}, PurchaseID{2}
	execution := simulatedExecution{Fill: Fill{Venue: SimulatedVenueTag, Ref: other.Key(), ExecutionID: "execution"},
		Settlement: &Settlement{Price: big.NewInt(70)}}
	if err := db.Update(ctx, func(tx store.Tx) error { return tx.Put(v.bucket(), id.Key(), execution) }); err != nil {
		t.Fatal(err)
	}
	if _, err := v.LookupPurchase(ctx, id); err == nil {
		t.Fatal("recovered a fill carrying a foreign reference")
	}
	if _, err := v.Settlement(ctx, id.Key()); err == nil {
		t.Fatal("accepted a stored settlement for a foreign reference")
	}
}

func TestExpiredQuoteDoesNotTombstonePurchaseBeforeFundingCutoff(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	expiry := time.Date(2026, 11, 20, 20, 0, 0, 0, time.UTC)
	now := expiry.Add(-time.Hour)
	cutoff := now.Add(time.Minute)
	id := PurchaseID{1}
	v := SimulatedVenue{Store: store.New(filepath.Join(t.TempDir(), "floor.bolt")), Now: func() time.Time { return now }}
	spec := PutSpec{"NVDA", big.NewInt(90), expiry, big.NewInt(10)}
	q := Quote{Premium: big.NewInt(1), ValidUntil: now, SettlementRelay: common.Address{1}}
	if _, err := v.Buy(ctx, id, spec, q, cutoff); !errors.Is(err, ErrQuoteExpired) {
		t.Fatalf("expired quote: %v", err)
	}
	if _, err := v.LookupPurchase(ctx, id); !errors.Is(err, ErrPurchaseNotFound) {
		t.Fatalf("expired quote wrote a purchase record: %v", err)
	}
	q.ValidUntil = now.Add(5 * time.Second)
	if _, err := v.Buy(ctx, id, spec, q, cutoff); err != nil {
		t.Fatalf("could not execute fresh quote for the same request: %v", err)
	}
}

func TestRetriedQuoteKeepsPricingRelayAfterRestart(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	expiry := time.Date(2026, 11, 20, 20, 0, 0, 0, time.UTC)
	now := expiry.Add(-time.Hour)
	first, second := common.Address{1}, common.Address{2}
	spec := PutSpec{"NVDA", big.NewInt(90), expiry, big.NewInt(10)}
	v := SimulatedVenue{
		Store: store.New(filepath.Join(t.TempDir(), "floor.bolt")), Relay: first, Now: func() time.Time { return now },
		QuoteTTL: time.Minute, Quotes: QuoteBook{quoteKey(spec): big.NewInt(1)},
		Marks: relayHistory{observations: map[common.Address][]Observation{
			first:  {{Price: big.NewInt(68), Timestamp: expiry, IncludedAt: expiry}},
			second: {{Price: big.NewInt(99), Timestamp: expiry, IncludedAt: expiry}},
		}},
	}
	q, err := v.Quote(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	// Serialize the quote as the keeper does before a purchase attempt.
	if err := v.Store.Update(ctx, func(tx store.Tx) error { return tx.Put("test-quotes", "saved", q) }); err != nil {
		t.Fatal(err)
	}
	restarted := v
	restarted.Relay = second
	saved, found, err := store.Read[Quote](ctx, restarted.Store, "test-quotes", "saved")
	if err != nil || !found {
		t.Fatalf("read saved quote: %v", err)
	}
	fill, err := restarted.Buy(ctx, PurchaseID{1}, spec, saved, saved.ValidUntil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := restarted.Settlement(ctx, fill.Ref)
	if err != nil || got.Price.Cmp(big.NewInt(68)) != 0 {
		t.Fatalf("saved quote settled using a different relay: %+v, %v", got, err)
	}
}

func TestSimulatedQuoteBlackScholesPricing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	expiry := time.Date(2026, 11, 27, 20, 0, 0, 0, time.UTC)
	now := expiry.Add(-7 * 24 * time.Hour)
	e18 := new(big.Int).Exp(big.NewInt(10), big.NewInt(18), nil)
	scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(30), nil)
	spot := new(big.Int).Mul(big.NewInt(100), e18)
	strike := new(big.Int).Mul(big.NewInt(90), e18)
	qty := new(big.Int).Mul(big.NewInt(1), e18)
	spec := PutSpec{Underlying: "NVDA", Strike: strike, Expiry: expiry, Quantity: qty}
	relay := common.Address{9}

	const vol = 0.6
	const spreadBPS uint64 = 250
	v := SimulatedVenue{
		Store:      store.New(filepath.Join(t.TempDir(), "floor.bolt")),
		Relay:      relay,
		Marks:      relayHistory{spot: spot},
		PriceScale: scale,
		Volatility: vol,
		SpreadBPS:  spreadBPS,
		QuoteTTL:   15 * time.Second,
		Now:        func() time.Time { return now },
	}
	q, err := v.Quote(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	rawPut, err := pricing.Put(float64Of(spot), float64Of(strike), expiry.Sub(now), vol)
	if err != nil {
		t.Fatal(err)
	}
	exactAsk := rawPut * (1 + float64(spreadBPS)/10_000) * float64Of(qty) / float64Of(scale)
	if exactAsk == math.Floor(exactAsk) {
		t.Fatalf("test inputs produced an integer ask (%f), cannot verify ceiling rounding", exactAsk)
	}
	wantPremium, _ := new(big.Float).SetFloat64(math.Ceil(exactAsk)).Int(nil)
	if q.Premium.Cmp(wantPremium) != 0 {
		t.Fatalf("premium = %s, want %s", q.Premium, wantPremium)
	}
	if q.SettlementRelay != relay {
		t.Fatalf("settlement relay = %s, want %s", q.SettlementRelay, relay)
	}
	if !q.ValidUntil.Equal(now.Add(v.QuoteTTL)) {
		t.Fatalf("validUntil = %v, want %v", q.ValidUntil, now.Add(v.QuoteTTL))
	}

	// When QuoteTTL reaches past expiry, ValidUntil caps at expiry.
	nearExpiry := v
	nearExpiry.Now = func() time.Time { return expiry.Add(-5 * time.Second) }
	qNear, err := nearExpiry.Quote(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if !qNear.ValidUntil.Equal(expiry) {
		t.Fatalf("near-expiry validUntil = %v, want %v", qNear.ValidUntil, expiry)
	}

	for _, tc := range []struct {
		name  string
		scale *big.Int
	}{
		{"nil price scale", nil},
		{"zero price scale", big.NewInt(0)},
		{"negative price scale", big.NewInt(-1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bad := v
			bad.PriceScale = tc.scale
			if _, err := bad.Quote(ctx, spec); err == nil {
				t.Fatalf("accepted %s", tc.name)
			}
		})
	}

	spotFail := v
	spotErr := errors.New("relay spot unavailable")
	spotFail.Marks = relayHistory{spotErr: spotErr}
	if _, err := spotFail.Quote(ctx, spec); !errors.Is(err, spotErr) {
		t.Fatalf("spot error = %v, want %v", err, spotErr)
	}
}

func TestSimulatedVenueRejectsUnlistedExpiries(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	base := time.Date(2026, 11, 20, 20, 0, 0, 0, time.UTC)
	now := base.Add(-2 * time.Hour)
	v := SimulatedVenue{
		Store:      store.New(filepath.Join(t.TempDir(), "floor.bolt")),
		Relay:      common.Address{1},
		Marks:      relayHistory{},
		PriceScale: big.NewInt(1),
		Volatility: 0.6,
		QuoteTTL:   time.Minute,
		Now:        func() time.Time { return now },
	}
	q := Quote{Premium: big.NewInt(1), ValidUntil: now.Add(time.Minute), SettlementRelay: v.Relay}
	for _, tc := range []struct {
		name   string
		expiry time.Time
	}{
		{"wrong hour", time.Date(2026, 11, 20, 19, 0, 0, 0, time.UTC)},
		{"nonzero minute", time.Date(2026, 11, 20, 20, 1, 0, 0, time.UTC)},
		{"nonzero second", time.Date(2026, 11, 20, 20, 0, 1, 0, time.UTC)},
		{"nonzero nanosecond", time.Date(2026, 11, 20, 20, 0, 0, 1, time.UTC)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spec := PutSpec{Underlying: "NVDA", Strike: big.NewInt(90), Expiry: tc.expiry, Quantity: big.NewInt(10)}
			if _, err := v.Quote(ctx, spec); !errors.Is(err, ErrExpiryNotListed) {
				t.Fatalf("Quote(%s) err = %v, want ErrExpiryNotListed", tc.name, err)
			}
			if _, err := v.Buy(ctx, PurchaseID{1}, spec, q, now.Add(time.Minute)); !errors.Is(err, ErrExpiryNotListed) {
				t.Fatalf("Buy(%s) err = %v, want ErrExpiryNotListed", tc.name, err)
			}
		})
	}
}

func TestSimulatedSettlementTieBreaksEqualTimestamps(t *testing.T) {
	t.Parallel()
	expiry := time.Date(2026, 11, 20, 20, 0, 0, 0, time.UTC)
	ts := expiry.Add(-10 * time.Second)
	relay := common.Address{1}
	for _, tc := range []struct {
		name string
		obs  []Observation
		want int64
	}{
		{
			name: "higher block wins ascending",
			obs: []Observation{
				{Price: big.NewInt(70), Timestamp: ts, IncludedAt: expiry, BlockNumber: 10, LogIndex: 5},
				{Price: big.NewInt(80), Timestamp: ts, IncludedAt: expiry, BlockNumber: 11, LogIndex: 1},
			},
			want: 80,
		},
		{
			name: "higher block wins descending",
			obs: []Observation{
				{Price: big.NewInt(80), Timestamp: ts, IncludedAt: expiry, BlockNumber: 11, LogIndex: 1},
				{Price: big.NewInt(70), Timestamp: ts, IncludedAt: expiry, BlockNumber: 10, LogIndex: 5},
			},
			want: 80,
		},
		{
			name: "higher log index wins ascending",
			obs: []Observation{
				{Price: big.NewInt(70), Timestamp: ts, IncludedAt: expiry, BlockNumber: 10, LogIndex: 2},
				{Price: big.NewInt(82), Timestamp: ts, IncludedAt: expiry, BlockNumber: 10, LogIndex: 7},
			},
			want: 82,
		},
		{
			name: "higher log index wins descending",
			obs: []Observation{
				{Price: big.NewInt(82), Timestamp: ts, IncludedAt: expiry, BlockNumber: 10, LogIndex: 7},
				{Price: big.NewInt(70), Timestamp: ts, IncludedAt: expiry, BlockNumber: 10, LogIndex: 2},
			},
			want: 82,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			now := expiry.Add(-time.Hour)
			v := SimulatedVenue{
				Store: store.New(filepath.Join(t.TempDir(), "floor.bolt")),
				Relay: relay,
				Marks: relayHistory{observations: map[common.Address][]Observation{relay: tc.obs}},
				Now:   func() time.Time { return now },
			}
			spec := PutSpec{Underlying: "NVDA", Strike: big.NewInt(90), Expiry: expiry, Quantity: big.NewInt(10)}
			q := Quote{Premium: big.NewInt(1), ValidUntil: expiry, SettlementRelay: relay}
			fill, err := v.Buy(ctx, PurchaseID{1}, spec, q, expiry)
			if err != nil {
				t.Fatal(err)
			}
			got, err := v.Settlement(ctx, fill.Ref)
			if err != nil || got.Price.Int64() != tc.want {
				t.Fatalf("settlement = %+v, err = %v; want price %d", got, err, tc.want)
			}
		})
	}
}

func TestSimulatedSettlementStrikeFallbackLogsOnce(t *testing.T) {
	t.Parallel()
	expiry := time.Date(2026, 11, 20, 20, 0, 0, 0, time.UTC)
	relay := common.Address{1}
	for _, tc := range []struct {
		name string
		obs  []Observation
	}{
		{"missing history", nil},
		{"stale mark", []Observation{{Price: big.NewInt(60), Timestamp: expiry.Add(-61 * time.Second), IncludedAt: expiry}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			now := expiry.Add(-time.Hour)
			var logs bytes.Buffer
			v := SimulatedVenue{
				Store:  store.New(filepath.Join(t.TempDir(), "floor.bolt")),
				Relay:  relay,
				Marks:  relayHistory{observations: map[common.Address][]Observation{relay: tc.obs}},
				Now:    func() time.Time { return now },
				Logger: slog.New(slog.NewTextHandler(&logs, nil)),
			}
			spec := PutSpec{Underlying: "NVDA", Strike: big.NewInt(90), Expiry: expiry, Quantity: big.NewInt(10)}
			q := Quote{Premium: big.NewInt(1), ValidUntil: expiry, SettlementRelay: relay}
			fill, err := v.Buy(ctx, PurchaseID{1}, spec, q, expiry)
			if err != nil {
				t.Fatal(err)
			}
			first, err := v.Settlement(ctx, fill.Ref)
			if err != nil || first.Price.Cmp(spec.Strike) != 0 || !first.SettledAt.Equal(expiry) {
				t.Fatalf("first settlement = %+v, err = %v; want strike %s", first, err, spec.Strike)
			}
			if count := strings.Count(logs.String(), "SIM settlement used strike"); count != 1 {
				t.Fatalf("warning count after first read = %d, want 1; logs:\n%s", count, logs.String())
			}
			beforeSecond := logs.String()
			second, err := v.Settlement(ctx, fill.Ref)
			if err != nil || second.Price.Cmp(spec.Strike) != 0 || !second.SettledAt.Equal(expiry) {
				t.Fatalf("second settlement = %+v, err = %v", second, err)
			}
			if logs.String() != beforeSecond {
				t.Fatalf("second read logged again:\n%s", logs.String())
			}
		})
	}
}

func TestSimulatedVenueOpenRelays(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	expiry := time.Date(2026, 11, 20, 20, 0, 0, 0, time.UTC)
	now := expiry.Add(-time.Hour)
	relayOpen1 := common.Address{1}
	relayOpen2 := common.Address{2}
	relaySettled := common.Address{3}
	relayUnfilled := common.Address{4}

	db := store.New(filepath.Join(t.TempDir(), "floor.bolt"))
	v := SimulatedVenue{
		Store: db,
		Scope: "fixture",
		Marks: relayHistory{observations: map[common.Address][]Observation{
			relaySettled: {{Price: big.NewInt(75), Timestamp: expiry, IncludedAt: expiry}},
		}},
		Now: func() time.Time { return now },
	}
	spec := PutSpec{Underlying: "NVDA", Strike: big.NewInt(90), Expiry: expiry, Quantity: big.NewInt(10)}
	deadline := now.Add(time.Minute)

	for i, relay := range []common.Address{relayOpen1, relayOpen2, relaySettled} {
		q := Quote{Premium: big.NewInt(1), ValidUntil: deadline, SettlementRelay: relay}
		fill, err := v.Buy(ctx, PurchaseID{byte(i + 1)}, spec, q, deadline)
		if err != nil {
			t.Fatal(err)
		}
		if relay == relaySettled {
			if _, err := v.Settlement(ctx, fill.Ref); err != nil {
				t.Fatal(err)
			}
		}
	}

	// Unfilled execution at the exclusive deadline.
	expiredVenue := v
	expiredVenue.Now = func() time.Time { return deadline }
	qUnfilled := Quote{Premium: big.NewInt(1), ValidUntil: expiry, SettlementRelay: relayUnfilled}
	if _, err := expiredVenue.Buy(ctx, PurchaseID{4}, spec, qUnfilled, deadline); !errors.Is(err, ErrPurchaseUnfilled) {
		t.Fatalf("expected unfilled purchase, got %v", err)
	}

	// Open execution with zero relay should be ignored.
	zeroID := PurchaseID{5}
	if err := db.Update(ctx, func(tx store.Tx) error {
		return tx.Put(v.bucket(), zeroID.SimulatedSettlementRef(), simulatedExecution{
			Fill: Fill{Venue: SimulatedVenueTag, Ref: zeroID.SimulatedSettlementRef(), ExecutionID: zeroID.Key()},
		})
	}); err != nil {
		t.Fatal(err)
	}

	got, err := v.OpenRelays(ctx)
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(got, common.Address.Cmp)
	want := []common.Address{relayOpen1, relayOpen2}
	if !slices.Equal(got, want) {
		t.Fatalf("OpenRelays = %v, want %v", got, want)
	}
}
