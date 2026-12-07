package venue

import (
	"context"
	"errors"
	"math/big"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"

	"github.com/crede-finance/elysium-contracts/keeper/internal/store"
)

type relayHistory struct {
	observations map[common.Address][]Observation
	err          error
}

func (h relayHistory) History(_ context.Context, relay common.Address, _ string, _, _ time.Time) ([]Observation, error) {
	return h.observations[relay], h.err
}

func (h relayHistory) Spot(_ context.Context, _ common.Address, _ string) (*big.Int, error) {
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
