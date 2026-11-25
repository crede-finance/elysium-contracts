// Package chain implements the keeper's EVM boundary against the generated contract bindings.
package chain

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"math"
	"math/big"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/accounts/abi/bind/v2"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/ethereum/go-ethereum/rpc"

	"github.com/crede-finance/elysium-contracts/keeper/internal/bindings"
	"github.com/crede-finance/elysium-contracts/keeper/internal/store"
)

// Status codes mirror the Solidity request and loan enums.
const (
	RequestPending   = 1
	RequestFunded    = 2
	RequestCancelled = 3
	RequestRejected  = 4
	LoanActive       = 1
	LoanRepaid       = 2
	LoanDefaulted    = 3
	LoanResolved     = 4
)

// RequestEvent identifies the canonical event that created a request.
type RequestEvent struct {
	ID          *big.Int
	BlockNumber uint64
	BlockHash   common.Hash
	LogIndex    uint
}

// Client binds one Floor deployment and its keeper signing accounts.
type Client struct {
	RPC                 *ethclient.Client
	ChainID             *big.Int
	Market              common.Address
	Deployment          uint64
	Scope               string
	anchor              deploymentAnchor
	Underlying          string
	Ticker              [32]byte
	PriceScale          *big.Int
	Signer              common.Address
	Sender              common.Address
	RecoveryTipFloorWei uint64

	timeout       time.Duration
	genesis       common.Hash
	store         store.Store
	signerKey     *ecdsa.PrivateKey
	txKey         *ecdsa.PrivateKey
	marketABI     *bindings.FloorMarket
	attestorABI   *bindings.HedgeAttestor
	tokenABI      *bindings.IERC20
	relayABI      *bindings.RelayedView
	marketBound   *bind.BoundContract
	attestorBound *bind.BoundContract
	tokenBound    *bind.BoundContract
	tokenAddress  common.Address
	domain        common.Hash
	requestTopic  common.Hash
	fundedTopic   common.Hash
	markTopic     common.Hash
}

// New verifies the configured chain and reads immutable deployment settings.
func New(ctx context.Context, rpcClient *ethclient.Client, id *big.Int, market common.Address, deployment uint64,
	timeout time.Duration, db store.Store, signerKey, txKey *ecdsa.PrivateKey,
) (*Client, error) {
	c := &Client{
		RPC: rpcClient, ChainID: id, Market: market, Deployment: deployment, timeout: timeout, store: db,
		signerKey: signerKey, txKey: txKey,
		marketABI: bindings.NewFloorMarket(), attestorABI: bindings.NewHedgeAttestor(),
		tokenABI: bindings.NewIERC20(), relayABI: bindings.NewRelayedView(),
	}
	c.Signer = addressOf(signerKey)
	c.Sender = addressOf(txKey)
	networkCtx, cancel := c.bounded(ctx)
	defer cancel()
	remoteID, err := c.RPC.ChainID(networkCtx)
	if err != nil {
		return nil, fmt.Errorf("read RPC chain ID: %w", err)
	}
	if remoteID.Cmp(id) != 0 {
		return nil, errors.New("configured and RPC chain IDs differ")
	}
	marketABI, err := bindings.FloorMarketMetaData.ParseABI()
	if err != nil {
		return nil, fmt.Errorf("load market event signatures: %w", err)
	}
	relayABI, err := bindings.RelayedViewMetaData.ParseABI()
	if err != nil {
		return nil, fmt.Errorf("load relay event signature: %w", err)
	}
	c.requestTopic = marketABI.Events[bindings.FloorMarketLoanRequestedEventName].ID
	c.fundedTopic = marketABI.Events[bindings.FloorMarketLoanFundedEventName].ID
	c.markTopic = relayABI.Events[bindings.RelayedViewRelayedMarkPostedEventName].ID
	genesis, err := c.header(ctx, new(big.Int))
	if err != nil {
		return nil, fmt.Errorf("read chain genesis: %w", err)
	}
	c.genesis = genesis.Hash()
	if _, err := c.header(ctx, new(big.Int).SetUint64(deployment)); err != nil {
		return nil, fmt.Errorf("read market scan start: %w", err)
	}
	head, err := c.Head(ctx)
	if err != nil {
		return nil, fmt.Errorf("read market configuration block: %w", err)
	}
	// These fields are immutable. Read them at the head so that restarting an old deployment
	// does not require the RPC to retain its deployment-block state.
	c.marketBound = c.marketABI.Instance(c.RPC, market)
	if err := c.bindDeployment(ctx, head); err != nil {
		return nil, err
	}
	c.Ticker, err = read(ctx, c, c.marketBound, head, c.marketABI.PackUnderlying(), c.marketABI.UnpackUnderlying)
	if err != nil {
		return nil, fmt.Errorf("read deployed market underlying: %w", err)
	}
	c.Underlying = strings.TrimRight(string(c.Ticker[:]), "\x00")
	if c.Underlying == "" {
		return nil, errors.New("market underlying is empty")
	}
	c.PriceScale, err = read(ctx, c, c.marketBound, head, c.marketABI.PackPriceScale(), c.marketABI.UnpackPriceScale)
	if err != nil {
		return nil, fmt.Errorf("read deployed market scale: %w", err)
	}
	attestor, err := read(ctx, c, c.marketBound, head, c.marketABI.PackAttestor(), c.marketABI.UnpackAttestor)
	if err != nil {
		return nil, fmt.Errorf("read deployed attestor address: %w", err)
	}
	c.attestorBound = c.attestorABI.Instance(c.RPC, attestor)
	c.domain = crypto.Keccak256Hash(
		domainTypeHash[:], domainNameHash[:], domainVersionHash[:],
		id.FillBytes(make([]byte, 32)), common.LeftPadBytes(attestor.Bytes(), 32),
	)
	c.tokenAddress, err = read(ctx, c, c.marketBound, head, c.marketABI.PackUsdc(), c.marketABI.UnpackUsdc)
	if err != nil {
		return nil, fmt.Errorf("read deployed USDC address: %w", err)
	}
	c.tokenBound = c.tokenABI.Instance(c.RPC, c.tokenAddress)
	return c, nil
}

func addressOf(key *ecdsa.PrivateKey) common.Address {
	if key == nil {
		return common.Address{}
	}
	return crypto.PubkeyToAddress(key.PublicKey)
}

func (c *Client) bounded(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, c.timeout)
}

func read[T any](ctx context.Context, c *Client, contract *bind.BoundContract, at *types.Header,
	input []byte, unpack func([]byte) (T, error),
) (T, error) {
	ctx, cancel := c.bounded(ctx)
	defer cancel()
	opts := &bind.CallOpts{Context: ctx}
	if at != nil {
		opts.BlockHash = at.Hash()
	}
	result, err := bind.Call(contract, opts, input, unpack)
	if err != nil {
		return result, fmt.Errorf("read contract: %w", err)
	}
	return result, nil
}

func (c *Client) header(ctx context.Context, height *big.Int) (*types.Header, error) {
	ctx, cancel := c.bounded(ctx)
	defer cancel()
	head, err := c.RPC.HeaderByNumber(ctx, height)
	if err != nil {
		return nil, fmt.Errorf("read chain header: %w", err)
	}
	return head, nil
}

// Head reads the latest block for current eligibility checks.
func (c *Client) Head(ctx context.Context) (*types.Header, error) {
	return c.header(ctx, nil)
}

// Finalized requires the RPC's finalized head without a latest-block fallback.
func (c *Client) Finalized(ctx context.Context) (*types.Header, error) {
	return c.header(ctx, big.NewInt(int64(rpc.FinalizedBlockNumber)))
}

// FinalityWindow compares the market's current request timeout with the RPC's observed finality lag in seconds.
func (c *Client) FinalityWindow(ctx context.Context) (lag, window uint64, err error) {
	finalized, err := c.Finalized(ctx)
	if err != nil {
		return 0, 0, err
	}
	head, err := c.Head(ctx)
	if err != nil {
		return 0, 0, err
	}
	if head.Number.Cmp(finalized.Number) < 0 || head.Time < finalized.Time {
		return 0, 0, errors.New("RPC latest head is older than its finalized head")
	}
	params, err := read(ctx, c, c.marketBound, head, c.marketABI.PackParams(), c.marketABI.UnpackParams)
	if err != nil {
		return 0, 0, err
	}
	return head.Time - finalized.Time, params.RequestTimeout, nil
}

// Canonical verifies the exact finalized event block, including across retries of a purchase.
func (c *Client) Canonical(ctx context.Context, at *types.Header, event RequestEvent) (bool, error) {
	tip := at.Number.Uint64()
	if event.BlockNumber > tip || (event.BlockNumber == tip && event.BlockHash != at.Hash()) {
		return false, nil
	}
	header, err := c.header(ctx, new(big.Int).SetUint64(event.BlockNumber))
	if err != nil {
		return false, err
	}
	return header.Hash() == event.BlockHash, nil
}

// Request reads the request at the selected block.
func (c *Client) Request(ctx context.Context, at *types.Header, id *big.Int) (bindings.IFloorMarketRequest, error) {
	return read(ctx, c, c.marketBound, at, c.marketABI.PackGetRequest(id), c.marketABI.UnpackGetRequest)
}

// Loan reads loan state at the selected block.
func (c *Client) Loan(ctx context.Context, at *types.Header, id *big.Int) (bindings.IFloorMarketLoan, error) {
	return read(ctx, c, c.marketBound, at, c.marketABI.PackGetLoan(id), c.marketABI.UnpackGetLoan)
}

// FundingEnabled checks the pause state and configured single signer at one block.
func (c *Client) FundingEnabled(ctx context.Context, at *types.Header) (bool, error) {
	paused, err := read(ctx, c, c.marketBound, at, c.marketABI.PackPaused(), c.marketABI.UnpackPaused)
	if err != nil || paused {
		return false, err
	}
	return c.canAttest(ctx, at)
}

func (c *Client) canAttest(ctx context.Context, at *types.Header) (bool, error) {
	threshold, err := read(ctx, c, c.attestorBound, at, c.attestorABI.PackThreshold(), c.attestorABI.UnpackThreshold)
	if err != nil || threshold.Cmp(big.NewInt(1)) != 0 {
		return false, err
	}
	return read(ctx, c, c.attestorBound, at, c.attestorABI.PackIsSigner(c.Signer), c.attestorABI.UnpackIsSigner)
}

// BlockTime returns the UTC block time.
func BlockTime(h *types.Header) time.Time { return UnixTime(h.Time) }

// UnixTime converts an EVM timestamp and returns a zero time when it cannot be represented.
func UnixTime(seconds uint64) time.Time {
	if seconds > math.MaxInt64 {
		return time.Time{}
	}
	return time.Unix(int64(seconds), 0).UTC()
}

var (
	domainTypeHash    = crypto.Keccak256Hash([]byte("EIP712Domain(string name,string version,uint256 chainId,address verifyingContract)"))
	domainNameHash    = crypto.Keccak256Hash([]byte("FloorHedgeAttestor"))
	domainVersionHash = crypto.Keccak256Hash([]byte("1"))
)
