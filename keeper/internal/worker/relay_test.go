package worker

import (
	"context"
	"log/slog"
	"math/big"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"

	"github.com/crede-finance/floor/keeper/internal/bindings"
	"github.com/crede-finance/floor/keeper/internal/chain"
	"github.com/crede-finance/floor/keeper/internal/store"
	"github.com/crede-finance/floor/keeper/internal/venue"
)

func TestStaticRelayPublishesHeartbeatOnIdleHead(t *testing.T) {
	t.Parallel()
	head := &types.Header{Number: big.NewInt(100), Time: 200}
	c := &idleRelay{head: head, last: bindings.IMarketViewMark{Price: big.NewInt(99), CoreTimestamp: head.Time}}
	now := time.Unix(220, 0)
	r := Relay{
		Chain: c, Source: StaticMarkSource{Price: big.NewInt(99), Now: func() time.Time { return now }},
		Simulated: venue.SimulatedVenue{Store: store.New(filepath.Join(t.TempDir(), "floor.bolt"))},
		Targets:   []common.Address{{1}}, Interval: 15 * time.Second, CallTimeout: time.Second, Logger: slog.New(slog.DiscardHandler),
	}
	if err := r.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if c.last.CoreTimestamp != 220 || c.last.CoreBlock != 0 {
		t.Fatalf("unexpected static heartbeat: %+v", c.last)
	}
	if err := r.Run(t.Context()); err != nil || c.posts != 1 {
		t.Fatalf("unchanged observation should be skipped: posts=%d err=%v", c.posts, err)
	}
}

type idleRelay struct {
	head  *types.Header
	last  bindings.IMarketViewMark
	posts int
}

func (c *idleRelay) Head(context.Context) (*types.Header, error) { return c.head, nil }

func (c *idleRelay) ReadMark(context.Context, common.Address, [32]byte, *types.Header) (bindings.IMarketViewMark, error) {
	return c.last, nil
}

func (c *idleRelay) PostMark(_ context.Context, _ common.Address, mark bindings.IMarketViewMark) error {
	c.last = mark
	c.posts++
	return nil
}

func (c *idleRelay) PostSimulatedMark(_ context.Context, _ common.Address, price *big.Int) error {
	c.head.Time += 20
	c.last = bindings.IMarketViewMark{Price: price, CoreTimestamp: c.head.Time}
	c.posts++
	return nil
}

func TestRelayPublishesToOpenIntentRelays(t *testing.T) {
	t.Parallel()
	configured := common.Address{1}
	pinned := common.Address{2}
	for _, tc := range []struct {
		name     string
		purchase Purchase
		wantPost bool
	}{
		{
			name: "open intent pins relay",
			purchase: Purchase{
				ID:       venue.PurchaseID{1},
				Venue:    venue.SimulatedVenueTag,
				Attempts: []Attempt{{Quote: venue.Quote{SettlementRelay: pinned}}},
			},
			wantPost: true,
		},
		{
			name: "superseded attempt still pins relay and ignores zero relay",
			purchase: Purchase{
				ID:    venue.PurchaseID{2},
				Venue: venue.SimulatedVenueTag,
				Attempts: []Attempt{
					{Quote: venue.Quote{SettlementRelay: pinned}, Superseded: true},
					{Quote: venue.Quote{SettlementRelay: common.Address{}}},
				},
			},
			wantPost: true,
		},
		{
			name: "unverified unfilled still pins relay",
			purchase: Purchase{
				ID:       venue.PurchaseID{3},
				Venue:    venue.SimulatedVenueTag,
				Status:   purchaseUnfilled,
				Attempts: []Attempt{{Quote: venue.Quote{SettlementRelay: pinned}}},
			},
			wantPost: true,
		},
		{
			name: "filled intent stops pinning relay",
			purchase: Purchase{
				ID:       venue.PurchaseID{4},
				Venue:    venue.SimulatedVenueTag,
				Attempts: []Attempt{{Quote: venue.Quote{SettlementRelay: pinned}}},
				Fill:     &venue.Fill{Venue: venue.SimulatedVenueTag, ExecutionID: "exec"},
			},
			wantPost: false,
		},
		{
			name: "verified unfilled stops pinning relay",
			purchase: Purchase{
				ID:               venue.PurchaseID{5},
				Venue:            venue.SimulatedVenueTag,
				Status:           purchaseUnfilled,
				UnfilledVerified: true,
				Attempts:         []Attempt{{Quote: venue.Quote{SettlementRelay: pinned}}},
			},
			wantPost: false,
		},
		{
			name: "non-simulated venue intent is ignored",
			purchase: Purchase{
				ID:       venue.PurchaseID{6},
				Venue:    venue.HypercallVenueTag,
				Attempts: []Attempt{{Quote: venue.Quote{SettlementRelay: pinned}}},
			},
			wantPost: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			db := store.New(filepath.Join(t.TempDir(), "floor.bolt"))
			const scope = "fixture"
			req := Requests{Store: db, Scope: scope}
			if err := db.Update(ctx, func(tx store.Tx) error {
				return tx.Put(req.purchaseBucket(), tc.purchase.ID.Key(), tc.purchase)
			}); err != nil {
				t.Fatal(err)
			}
			head := &types.Header{Number: big.NewInt(100), Time: 200}
			c := &multiTargetRelay{
				head: head,
				marks: map[common.Address]bindings.IMarketViewMark{
					// Configured target is already fresh so only pinned relays qualify.
					configured: {Price: big.NewInt(99), CoreTimestamp: 220},
				},
			}
			now := time.Unix(220, 0)
			r := Relay{
				Chain:       c,
				Source:      StaticMarkSource{Price: big.NewInt(99), Now: func() time.Time { return now }},
				Simulated:   venue.SimulatedVenue{Store: db, Scope: scope},
				Targets:     []common.Address{configured},
				Interval:    15 * time.Second,
				CallTimeout: time.Second,
				Logger:      slog.New(slog.DiscardHandler),
			}
			if err := r.Run(ctx); err != nil {
				t.Fatal(err)
			}
			if slices.Contains(c.readAddrs, common.Address{}) {
				t.Fatalf("relayer queried zero address: %v", c.readAddrs)
			}
			gotPost := slices.Contains(c.posted, pinned)
			if gotPost != tc.wantPost {
				t.Fatalf("posted to %s = %t (all posted: %v), want %t", pinned, gotPost, c.posted, tc.wantPost)
			}
		})
	}
}

type multiTargetRelay struct {
	head      *types.Header
	marks     map[common.Address]bindings.IMarketViewMark
	readErr   map[common.Address]error
	postErr   map[common.Address]error
	readAddrs []common.Address
	posted    []common.Address
}

func (c *multiTargetRelay) Head(context.Context) (*types.Header, error) { return c.head, nil }

func (c *multiTargetRelay) ReadMark(_ context.Context, target common.Address, _ [32]byte, _ *types.Header) (bindings.IMarketViewMark, error) {
	c.readAddrs = append(c.readAddrs, target)
	if err := c.readErr[target]; err != nil {
		return bindings.IMarketViewMark{}, err
	}
	if mark, ok := c.marks[target]; ok {
		return mark, nil
	}
	return bindings.IMarketViewMark{}, chain.ErrNoMark
}

func (c *multiTargetRelay) PostMark(_ context.Context, target common.Address, _ bindings.IMarketViewMark) error {
	if err := c.postErr[target]; err != nil {
		return err
	}
	c.posted = append(c.posted, target)
	return nil
}

func (c *multiTargetRelay) PostSimulatedMark(_ context.Context, target common.Address, _ *big.Int) error {
	if err := c.postErr[target]; err != nil {
		return err
	}
	c.posted = append(c.posted, target)
	return nil
}
