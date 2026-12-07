package worker

import (
	"context"
	"log/slog"
	"math/big"
	"path/filepath"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"

	"github.com/crede-finance/elysium-contracts/keeper/internal/bindings"
	"github.com/crede-finance/elysium-contracts/keeper/internal/store"
	"github.com/crede-finance/elysium-contracts/keeper/internal/venue"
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
