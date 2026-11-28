package chain

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/big"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient"

	"github.com/crede-finance/elysium-contracts/keeper/internal/bindings"
	"github.com/crede-finance/elysium-contracts/keeper/internal/store"
	"github.com/crede-finance/elysium-contracts/keeper/internal/venue"
)

// ScanBlocks caps each log query's block range.
const ScanBlocks = 512

// ErrNoMark identifies RelayedView's missing-mark error.
var ErrNoMark = errors.New("relay has no mark for the underlying")

func (c *Client) filter(ctx context.Context, address common.Address, from, to uint64, topics ...[]common.Hash) ([]types.Log, error) {
	ctx, cancel := c.bounded(ctx)
	defer cancel()
	if from > to {
		return nil, nil
	}
	logs, err := c.RPC.FilterLogs(ctx, ethereum.FilterQuery{
		Addresses: []common.Address{address}, Topics: topics,
		FromBlock: new(big.Int).SetUint64(from), ToBlock: new(big.Int).SetUint64(to),
	})
	if err != nil {
		return nil, fmt.Errorf("filter contract logs: %w", err)
	}
	return logs, nil
}

// Requests reads request events for a finalized block range.
func (c *Client) Requests(ctx context.Context, from, to uint64) ([]RequestEvent, error) {
	logs, err := c.filter(ctx, c.Market, from, to, []common.Hash{c.requestTopic})
	if err != nil {
		return nil, err
	}
	events := make([]RequestEvent, 0, len(logs))
	for _, log := range logs {
		if log.Removed {
			return nil, errors.New("removed request in finalized history")
		}
		event, err := c.marketABI.UnpackLoanRequestedEvent(&log)
		if err != nil {
			return nil, fmt.Errorf("decode request event: %w", err)
		}
		events = append(events, RequestEvent{event.RequestId, log.BlockNumber, log.BlockHash, log.Index})
	}
	return events, nil
}

// SubscribeRequests is a wakeup signal. Only polling the finalized history admits events for work.
func (c *Client) SubscribeRequests(ctx context.Context, logs chan<- types.Log) (ethereum.Subscription, error) {
	ctx, cancel := c.bounded(ctx)
	defer cancel()
	sub, err := c.RPC.SubscribeFilterLogs(ctx, ethereum.FilterQuery{
		Addresses: []common.Address{c.Market}, Topics: [][]common.Hash{{c.requestTopic}},
	}, logs)
	if err != nil {
		return nil, fmt.Errorf("subscribe to requests: %w", err)
	}
	return sub, nil
}

// Funded retrieves the finalized funding event tied to one request.
func (c *Client) Funded(ctx context.Context, event RequestEvent, finalized *types.Header, cutoff uint64) (*bindings.FloorMarketLoanFunded, error) {
	through := finalized.Number.Uint64()
	if event.BlockNumber > through {
		return nil, errors.New("request is outside finalized history")
	}
	tip := RequestCheckpoint{Block: through, Hash: finalized.Hash()}
	if err := tip.Verify(ctx, c); err != nil {
		return nil, fmt.Errorf("verify finalized funding tip: %w", err)
	}
	bucket := "finalized-fundings/" + c.Scope
	key := event.BlockHash.Hex() + "/" + common.BigToHash(event.ID).Hex()
	cached, found, err := store.Read[bindings.FloorMarketLoanFunded](ctx, c.store, bucket, key)
	if err != nil {
		return nil, err
	}
	if found && cached.Raw != nil && !cached.Raw.Removed && cached.Raw.Address == c.Market &&
		cached.RequestId != nil && cached.RequestId.Cmp(event.ID) == 0 &&
		cached.Raw.BlockNumber >= event.BlockNumber && cached.Raw.BlockNumber <= through {
		current, err := c.BlockHash(ctx, cached.Raw.BlockNumber)
		if err != nil {
			return nil, fmt.Errorf("verify cached funding block: %w", err)
		}
		if current == cached.Raw.BlockHash {
			if err := tip.Verify(ctx, c); err != nil {
				return nil, fmt.Errorf("recheck finalized funding tip: %w", err)
			}
			return &cached, nil
		}
		// The request origin can survive a rollback that replaces its fill.
		// Rescan the bounded funding window before using an execution identity.
	}
	if finalized.Time > cutoff {
		headers := map[uint64]*types.Header{through: finalized}
		end, err := c.endOfWindow(ctx, headers, event.BlockNumber, through, UnixTime(cutoff).Add(time.Second))
		if err != nil {
			return nil, err
		}
		if end <= event.BlockNumber {
			return nil, errors.New("funding window ends before the request block")
		}
		through = end - 1
	}
	for from := event.BlockNumber; from <= through; {
		to := min(from+ScanBlocks-1, through)
		logs, err := c.filter(ctx, c.Market, from, to, []common.Hash{c.fundedTopic},
			[]common.Hash{common.BigToHash(event.ID)})
		if err != nil {
			return nil, err
		}
		for _, log := range logs {
			if log.Removed {
				return nil, errors.New("removed funding event in finalized history")
			}
			header, err := c.header(ctx, new(big.Int).SetUint64(log.BlockNumber))
			if err != nil {
				return nil, err
			}
			if header.Hash() != log.BlockHash {
				return nil, errors.New("noncanonical funding event in finalized history")
			}
			ev, err := c.marketABI.UnpackLoanFundedEvent(&log)
			if err != nil {
				return nil, fmt.Errorf("decode funding event: %w", err)
			}
			if err := tip.Verify(ctx, c); err != nil {
				return nil, fmt.Errorf("recheck finalized funding tip: %w", err)
			}
			if err := c.store.Update(ctx, func(tx store.Tx) error {
				return tx.Put(bucket, key, ev)
			}); err != nil {
				return nil, fmt.Errorf("cache finalized funding: %w", err)
			}
			return ev, nil
		}
		from = to + 1
	}
	return nil, errors.New("funded request missing finalized LoanFunded event")
}

// ReadMark reads the observation at a specified relay and block.
func (c *Client) ReadMark(ctx context.Context, relay common.Address, ticker [32]byte,
	head *types.Header,
) (bindings.IMarketViewMark, error) {
	mark, err := read(ctx, c, c.relayABI.Instance(c.RPC, relay), head, c.relayABI.PackMark(ticker), c.relayABI.UnpackMark)
	if data, ok := ethclient.RevertErrorData(err); ok && len(data) >= 4 &&
		bytes.Equal(data[:4], crypto.Keccak256([]byte("NoMark(bytes32)"))[:4]) {
		return mark, ErrNoMark
	}
	return mark, err
}

// PostMark submits a mark to an allow-listed testnet relay.
func (c *Client) PostMark(ctx context.Context, relay common.Address, mark bindings.IMarketViewMark) error {
	return c.send(ctx, c.txKey, relay, c.relayABI.PackPostMark(c.Ticker, mark.Price, mark.CoreBlock, mark.CoreTimestamp))
}

// PostSimulatedMark asks the testnet relay to stamp the heartbeat at inclusion.
func (c *Client) PostSimulatedMark(ctx context.Context, relay common.Address, price *big.Int) error {
	err := c.PostMark(ctx, relay, bindings.IMarketViewMark{Price: price})
	// Older pinned relays reject the simulated timestamp sentinel. Use an
	// observed canonical block timestamp when one is available for them.
	data, ok := revertData(err)
	if !ok || len(data) != 68 || !bytes.HasPrefix(data, markNotNewerSelector) ||
		new(big.Int).SetBytes(data[4:36]).Sign() != 0 {
		return err
	}
	head, err := c.Head(ctx)
	if err != nil {
		return err
	}
	if new(big.Int).SetUint64(head.Time).Cmp(new(big.Int).SetBytes(data[36:])) <= 0 {
		return nil
	}
	return c.PostMark(ctx, relay, bindings.IMarketViewMark{Price: price, CoreTimestamp: head.Time})
}

// Spot supplies a fresh mark for simulated quotes.
func (c *Client) Spot(ctx context.Context, relay common.Address, underlying string) (*big.Int, error) {
	head, err := c.Head(ctx)
	if err != nil {
		return nil, err
	}
	mark, err := c.ReadMark(ctx, relay, ticker(underlying), head)
	if err != nil {
		return nil, err
	}
	params, err := read(ctx, c, c.marketBound, head, c.marketABI.PackParams(), c.marketABI.UnpackParams)
	if err != nil {
		return nil, fmt.Errorf("read market mark age: %w", err)
	}
	if mark.CoreTimestamp > head.Time || head.Time-mark.CoreTimestamp > params.MaxMarkAge {
		return nil, errors.New("simulated quote relay mark is stale or ahead of the chain")
	}
	return mark.Price, nil
}

func ticker(underlying string) [32]byte {
	var name [32]byte
	copy(name[:], underlying)
	return name
}

// History scans a complete finalized inclusion window for relay observations.
func (c *Client) History(ctx context.Context, relay common.Address, underlying string, start, expiry time.Time) ([]venue.Observation, error) {
	head, err := c.Finalized(ctx)
	if err != nil {
		return nil, err
	}
	// A block at expiry can still be followed by another block with the same timestamp.
	if !BlockTime(head).After(expiry) {
		return nil, errors.New("finalized history has not passed expiry")
	}
	tip := head.Number.Uint64()
	headers := map[uint64]*types.Header{tip: head}
	// Probe a recent block first. Most expiry scans are near the finalized
	// tip, but the timestamp comparison also preserves older pinned history.
	probe := tip - min(tip, 8*ScanBlocks)
	recent, err := c.cachedHeader(ctx, headers, probe)
	if err != nil {
		return nil, err
	}
	low, high := uint64(0), tip
	if BlockTime(recent).Before(start) {
		low = probe + 1
	} else {
		high = probe
	}
	from, err := c.firstBlockAt(ctx, headers, low, high, start)
	if err != nil {
		return nil, err
	}
	end, err := c.endOfWindow(ctx, headers, from, tip, expiry.Add(time.Second))
	if err != nil {
		return nil, err
	}
	var observations []venue.Observation
	name := ticker(underlying)
	for from < end {
		to := min(from+ScanBlocks-1, end-1)
		logs, err := c.filter(ctx, relay, from, to, []common.Hash{c.markTopic}, []common.Hash{name})
		if err != nil {
			return nil, err
		}
		for _, log := range logs {
			ev, err := c.relayABI.UnpackRelayedMarkPostedEvent(&log)
			if err != nil {
				return nil, fmt.Errorf("decode finalized relay mark: %w", err)
			}
			block, err := c.cachedHeader(ctx, headers, log.BlockNumber)
			if err != nil {
				return nil, err
			}
			if log.Removed || block.Hash() != log.BlockHash {
				return nil, errors.New("noncanonical mark in finalized history")
			}
			observations = append(observations, venue.Observation{
				Price: ev.Price, Timestamp: UnixTime(ev.CoreTimestamp),
				IncludedAt: BlockTime(block), BlockHash: log.BlockHash, BlockNumber: log.BlockNumber, LogIndex: log.Index,
			})
		}
		from = to + 1
	}
	return observations, nil
}

// endOfWindow searches forward exponentially to bracket the end of a short,
// known window before doing a binary search. high must be at or after timestamp.
func (c *Client) endOfWindow(ctx context.Context, headers map[uint64]*types.Header, low, high uint64, timestamp time.Time) (uint64, error) {
	for width := uint64(64); low < high; {
		probe := low + min(width, high-low)
		header, err := c.cachedHeader(ctx, headers, probe)
		if err != nil {
			return 0, err
		}
		if !BlockTime(header).Before(timestamp) {
			return c.firstBlockAt(ctx, headers, low, probe, timestamp)
		}
		low = probe + 1
		width += min(width, high-low)
	}
	return low, nil
}

func (c *Client) cachedHeader(ctx context.Context, headers map[uint64]*types.Header, number uint64) (*types.Header, error) {
	if header := headers[number]; header != nil {
		return header, nil
	}
	header, err := c.header(ctx, new(big.Int).SetUint64(number))
	if err == nil {
		headers[number] = header
	}
	return header, err
}

func (c *Client) firstBlockAt(ctx context.Context, headers map[uint64]*types.Header, low, high uint64, timestamp time.Time) (uint64, error) {
	for low < high {
		mid := low + (high-low)/2
		header, err := c.cachedHeader(ctx, headers, mid)
		if err != nil {
			return 0, err
		}
		if BlockTime(header).Before(timestamp) {
			low = mid + 1
		} else {
			high = mid
		}
	}
	return low, nil
}
