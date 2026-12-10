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
	livePosts int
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
	c.livePosts++
	return nil
}

func (c *multiTargetRelay) PostSimulatedMark(_ context.Context, target common.Address, _ *big.Int) error {
	if err := c.postErr[target]; err != nil {
		return err
	}
	c.posted = append(c.posted, target)
	return nil
}

func TestRelayShouldPost(t *testing.T) {
	t.Parallel()
	prev := bindings.IMarketViewMark{Price: big.NewInt(10_000), CoreTimestamp: 100}
	for _, tc := range []struct {
		name     string
		interval time.Duration
		moveBPS  uint64
		mark     bindings.IMarketViewMark
		want     bool
	}{
		{
			name:     "equal timestamp",
			interval: 15 * time.Second,
			moveBPS:  100,
			mark:     bindings.IMarketViewMark{Price: big.NewInt(12_000), CoreTimestamp: 100},
			want:     false,
		},
		{
			name:     "older timestamp",
			interval: 15 * time.Second,
			moveBPS:  100,
			mark:     bindings.IMarketViewMark{Price: big.NewInt(12_000), CoreTimestamp: 99},
			want:     false,
		},
		{
			name:     "interval elapsed",
			interval: 15 * time.Second,
			moveBPS:  100,
			mark:     bindings.IMarketViewMark{Price: big.NewInt(10_000), CoreTimestamp: 115},
			want:     true,
		},
		{
			name:     "moveBPS zero within interval",
			interval: 15 * time.Second,
			moveBPS:  0,
			mark:     bindings.IMarketViewMark{Price: big.NewInt(20_000), CoreTimestamp: 105},
			want:     false,
		},
		{
			name:     "upward move at exact threshold",
			interval: 15 * time.Second,
			moveBPS:  100,
			mark:     bindings.IMarketViewMark{Price: big.NewInt(10_100), CoreTimestamp: 105},
			want:     true,
		},
		{
			name:     "downward move at exact threshold",
			interval: 15 * time.Second,
			moveBPS:  100,
			mark:     bindings.IMarketViewMark{Price: big.NewInt(9_900), CoreTimestamp: 105},
			want:     true,
		},
		{
			name:     "upward move just below threshold",
			interval: 15 * time.Second,
			moveBPS:  100,
			mark:     bindings.IMarketViewMark{Price: big.NewInt(10_099), CoreTimestamp: 105},
			want:     false,
		},
		{
			name:     "downward move just below threshold",
			interval: 15 * time.Second,
			moveBPS:  100,
			mark:     bindings.IMarketViewMark{Price: big.NewInt(9_901), CoreTimestamp: 105},
			want:     false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := Relay{Interval: tc.interval, MoveBPS: tc.moveBPS}
			if got := r.shouldPost(tc.mark, prev); got != tc.want {
				t.Fatalf("shouldPost = %t, want %t", got, tc.want)
			}
		})
	}
}

type liveMarkSource struct {
	mark bindings.IMarketViewMark
}

func (s liveMarkSource) Observe(context.Context, string, *types.Header) (bindings.IMarketViewMark, error) {
	return s.mark, nil
}

func TestRelayRunSchedulesMultipleTargets(t *testing.T) {
	t.Parallel()
	a, b, c := common.Address{1}, common.Address{2}, common.Address{3}
	head := &types.Header{Number: big.NewInt(50), Time: 200}
	// Non-simulated sources require CoreTimestamp <= head.Time.
	source := liveMarkSource{mark: bindings.IMarketViewMark{Price: big.NewInt(100), CoreTimestamp: 200}}

	newRelay := func(t *testing.T, chainMock *multiTargetRelay, targets []common.Address) Relay {
		t.Helper()
		return Relay{
			Chain:       chainMock,
			Source:      source,
			Simulated:   venue.SimulatedVenue{Store: store.New(filepath.Join(t.TempDir(), "floor.bolt")), Scope: "fixture"},
			Targets:     targets,
			Interval:    15 * time.Second,
			CallTimeout: time.Second,
			Logger:      slog.New(slog.DiscardHandler),
		}
	}

	t.Run("oldest mark posted first and one post per pass", func(t *testing.T) {
		t.Parallel()
		mock := &multiTargetRelay{
			head: head,
			marks: map[common.Address]bindings.IMarketViewMark{
				a: {Price: big.NewInt(100), CoreTimestamp: 180},
				b: {Price: big.NewInt(100), CoreTimestamp: 140},
				c: {Price: big.NewInt(100), CoreTimestamp: 160},
			},
		}
		if err := newRelay(t, mock, []common.Address{a, b, c}).Run(t.Context()); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(mock.posted, []common.Address{b}) || mock.livePosts != 1 {
			t.Fatalf("posted = %v (livePosts=%d), want [%s]", mock.posted, mock.livePosts, b)
		}
	})

	t.Run("ErrNoMark target goes ahead of positive timestamps", func(t *testing.T) {
		t.Parallel()
		mock := &multiTargetRelay{
			head: head,
			marks: map[common.Address]bindings.IMarketViewMark{
				a: {Price: big.NewInt(100), CoreTimestamp: 140},
				c: {Price: big.NewInt(100), CoreTimestamp: 100},
			},
		}
		if err := newRelay(t, mock, []common.Address{a, b, c}).Run(t.Context()); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(mock.posted, []common.Address{b}) {
			t.Fatalf("posted = %v, want [%s] (ErrNoMark)", mock.posted, b)
		}
	})

	t.Run("ErrTxPending stops the pass without error", func(t *testing.T) {
		t.Parallel()
		mock := &multiTargetRelay{
			head: head,
			marks: map[common.Address]bindings.IMarketViewMark{
				a: {Price: big.NewInt(100), CoreTimestamp: 100},
				b: {Price: big.NewInt(100), CoreTimestamp: 150},
			},
			postErr: map[common.Address]error{
				a: chain.ErrTxPending,
			},
		}
		if err := newRelay(t, mock, []common.Address{a, b}).Run(t.Context()); err != nil {
			t.Fatalf("ErrTxPending returned error: %v", err)
		}
		if len(mock.posted) != 0 {
			t.Fatalf("continued posting after ErrTxPending: %v", mock.posted)
		}
	})
}
