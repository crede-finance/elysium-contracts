package worker

import (
	"cmp"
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
	"github.com/crede-finance/floor/keeper/internal/venue"
)

// MarkSource returns a timestamped price observation for the collateral.
type MarkSource interface {
	Observe(context.Context, string, *types.Header) (bindings.IMarketViewMark, error)
}

const staticMarkClockMargin = 2 * time.Second

// StaticMarkSource supplies a fixed test price and continues observing while the chain is idle.
type StaticMarkSource struct {
	Price *big.Int
	Now   func() time.Time
}

// Observe returns a scheduling timestamp for a simulated heartbeat. The relay
// contract supplies the published timestamp from the inclusion block.
func (s StaticMarkSource) Observe(_ context.Context, _ string, head *types.Header) (bindings.IMarketViewMark, error) {
	base, err := signatureBase(head, s.Now)
	if err != nil {
		return bindings.IMarketViewMark{}, err
	}
	margin := uint64(staticMarkClockMargin / time.Second)
	return bindings.IMarketViewMark{Price: s.Price, CoreTimestamp: base - min(base-head.Time, margin)}, nil
}

func (StaticMarkSource) simulated() {}

// HyperliquidMarkSource is disabled pending the required feed documentation.
type HyperliquidMarkSource struct{}

// Observe reports that the Hyperliquid mark source is disabled.
func (HyperliquidMarkSource) Observe(context.Context, string, *types.Header) (bindings.IMarketViewMark, error) {
	return bindings.IMarketViewMark{}, venue.ErrNotConfigured
}

// RelayChain provides mark reads and publication.
type RelayChain interface {
	Head(context.Context) (*types.Header, error)
	ReadMark(context.Context, common.Address, [32]byte, *types.Header) (bindings.IMarketViewMark, error)
	PostMark(context.Context, common.Address, bindings.IMarketViewMark) error
	PostSimulatedMark(context.Context, common.Address, *big.Int) error
}

// Relay publishes the mark to configured and still-pinned relay contracts.
type Relay struct {
	Chain       RelayChain
	Source      MarkSource
	Simulated   venue.SimulatedVenue
	Targets     []common.Address
	Underlying  string
	Ticker      [32]byte
	Interval    time.Duration
	MoveBPS     uint64
	CallTimeout time.Duration
	Logger      *slog.Logger
}

// Run posts the next eligible observation, starting with the oldest relay.
func (r Relay) Run(ctx context.Context) error {
	head, err := r.Chain.Head(ctx)
	if err != nil {
		return fmt.Errorf("read head for mark observation: %w", err)
	}
	sourceCtx, cancel := context.WithTimeout(ctx, r.CallTimeout)
	mark, err := r.Source.Observe(sourceCtx, r.Underlying, head)
	cancel()
	if err != nil {
		return fmt.Errorf("observe collateral mark: %w", err)
	}
	_, simulated := r.Source.(interface{ simulated() })
	sourceLabel := fmt.Sprintf("%T", r.Source)
	if simulated {
		sourceLabel = "static TESTNET mark"
	}
	if !validUint(mark.Price) || mark.Price.Sign() == 0 || mark.CoreTimestamp == 0 ||
		(!simulated && mark.CoreTimestamp > head.Time) {
		return errors.New("mark source returned an invalid observation")
	}
	pinned, err := r.Simulated.OpenRelays(ctx)
	if err != nil {
		return fmt.Errorf("list pinned relay views: %w", err)
	}
	intentRelays, err := (Requests{Store: r.Simulated.Store, Scope: r.Simulated.Scope}).OpenIntentRelays(ctx)
	if err != nil {
		return fmt.Errorf("list open intent relay views: %w", err)
	}
	addresses := append(slices.Clone(r.Targets), pinned...)
	addresses = append(addresses, intentRelays...)
	slices.SortFunc(addresses, common.Address.Cmp)
	var result error
	type candidate struct {
		address   common.Address
		timestamp uint64
	}
	var targets []candidate
	for _, target := range slices.Compact(addresses) {
		previous, err := r.Chain.ReadMark(ctx, target, r.Ticker, head)
		switch {
		case err == nil:
			if !r.shouldPost(mark, previous) {
				continue
			}
		case !errors.Is(err, chain.ErrNoMark):
			result = errors.Join(result, err)
			continue
		}
		// One transaction can be in flight per sender. Give the oldest eligible relay priority.
		targets = append(targets, candidate{address: target, timestamp: previous.CoreTimestamp})
	}
	slices.SortStableFunc(targets, func(a, b candidate) int { return cmp.Compare(a.timestamp, b.timestamp) })
	for _, target := range targets {
		var err error
		if simulated {
			err = r.Chain.PostSimulatedMark(ctx, target.address, mark.Price)
		} else {
			err = r.Chain.PostMark(ctx, target.address, mark)
		}
		if err == nil {
			r.Logger.InfoContext(ctx, "relayed mark submitted", "target", target.address, "source", sourceLabel)
			break
		}
		if errors.Is(err, chain.ErrTxPending) {
			break
		}
		result = errors.Join(result, fmt.Errorf("submit mark to %s: %w", target.address, err))
	}
	return result
}

func (r Relay) shouldPost(mark, previous bindings.IMarketViewMark) bool {
	if mark.CoreTimestamp <= previous.CoreTimestamp {
		return false
	}
	if mark.CoreTimestamp-previous.CoreTimestamp >= nonnegativeSeconds(int64(r.Interval/time.Second)) {
		return true
	}
	if r.MoveBPS == 0 {
		return false
	}
	delta := new(big.Int).Sub(mark.Price, previous.Price)
	delta.Abs(delta)
	delta.Mul(delta, big.NewInt(10_000))
	threshold := new(big.Int).Mul(previous.Price, new(big.Int).SetUint64(r.MoveBPS))
	return delta.Cmp(threshold) >= 0
}
