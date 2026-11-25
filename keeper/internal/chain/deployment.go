package chain

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"strings"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/ethereum/go-ethereum/rpc"

	"github.com/crede-finance/elysium-contracts/keeper/internal/store"
)

const deploymentBucket = "deployment-anchors"

type deploymentAnchor struct {
	Block uint64
	Hash  common.Hash
}

func (c *Client) bindDeployment(ctx context.Context, head *types.Header) error {
	block, err := read(ctx, c, c.marketBound, head, c.marketABI.PackDeploymentBlock(), c.marketABI.UnpackDeploymentBlock)
	if err != nil {
		// Earlier non-upgradeable Floor markets had no creation-height getter.
		// A successful history search can still establish their creation block.
		if _, reverted := revertData(err); !reverted && !strings.Contains(err.Error(), "execution reverted") {
			return fmt.Errorf("read market creation height: %w", err)
		}
		block, err = c.legacyCreationBlock(ctx, head.Number.Uint64())
		if err != nil {
			return err
		}
	}
	if !block.IsUint64() || block.Cmp(head.Number) > 0 {
		return errors.New("invalid market creation height")
	}
	header, err := c.header(ctx, block)
	if err != nil {
		return fmt.Errorf("read market creation block: %w", err)
	}
	c.anchor = deploymentAnchor{Block: block.Uint64(), Hash: header.Hash()}
	c.Scope = c.scopePrefix() + c.genesis.Hex() + "/" + c.anchor.Hash.Hex()
	c.Deployment = max(c.Deployment, c.anchor.Block)
	return nil
}

func (c *Client) legacyCreationBlock(ctx context.Context, high uint64) (*big.Int, error) {
	var low uint64
	for low < high {
		mid := low + (high-low)/2
		call, cancel := c.bounded(ctx)
		code, err := c.RPC.CodeAt(call, c.Market, new(big.Int).SetUint64(mid))
		cancel()
		if err != nil {
			return nil, fmt.Errorf("read historical market code for creation anchor: %w", err)
		}
		if len(code) == 0 {
			low = mid + 1
		} else {
			high = mid
		}
	}
	return new(big.Int).SetUint64(low), nil
}

func (c *Client) scopePrefix() string { return fmt.Sprintf("%s/%s/", c.ChainID, c.Market) }

// VerifyDeployment checks that the running client still points to the same market creation.
func (c *Client) VerifyDeployment(ctx context.Context) error {
	header, err := c.header(ctx, new(big.Int).SetUint64(c.anchor.Block))
	if err != nil {
		return fmt.Errorf("verify market creation block: %w", err)
	}
	if header.Hash() != c.anchor.Hash {
		return errors.New("market creation block is no longer canonical; reconnect to identify the deployment")
	}
	return nil
}

// MigrateState adopts legacy records whose request origins still match this deployment.
func (c *Client) MigrateState(ctx context.Context) error {
	anchor, found, err := store.Read[deploymentAnchor](ctx, c.store, deploymentBucket, c.Scope)
	if err != nil {
		return fmt.Errorf("read persisted market creation anchor: %w", err)
	}
	if found {
		if anchor != c.anchor {
			return errors.New("persisted market creation anchor differs from the canonical deployment")
		}
		return nil
	}
	scopes, err := c.store.Scopes(ctx, c.scopePrefix())
	if err != nil {
		return fmt.Errorf("list keeper state namespaces: %w", err)
	}
	var legacy string
	for _, scope := range scopes {
		ok, err := c.verifyLegacyScope(ctx, scope)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		if legacy != "" {
			return errors.New("multiple legacy namespaces match this deployment")
		}
		legacy = scope
	}
	if legacy != "" {
		if err := c.store.MigrateScope(ctx, legacy, c.Scope, true); err != nil {
			return fmt.Errorf("move verified legacy market state: %w", err)
		}
	}
	if err := c.store.Update(ctx, func(tx store.Tx) error { return tx.Put(deploymentBucket, c.Scope, c.anchor) }); err != nil {
		return fmt.Errorf("record market creation anchor: %w", err)
	}
	return nil
}

func (c *Client) verifyLegacyScope(ctx context.Context, scope string) (bool, error) {
	suffix := strings.TrimPrefix(scope, c.scopePrefix())
	if strings.Contains(suffix, "/") {
		return false, nil // Creation-anchored namespaces belong to their own deployment.
	}
	raw, err := hexutil.Decode(suffix)
	if err != nil || len(raw) != common.HashLength {
		return false, errors.New("invalid legacy keeper namespace")
	}
	if hash := common.BytesToHash(raw); hash != c.genesis {
		call, cancel := c.bounded(ctx)
		start, err := c.RPC.HeaderByHash(call, hash)
		cancel()
		if errors.Is(err, ethereum.NotFound) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("identify legacy scan start: %w", err)
		}
		current, err := c.header(ctx, start.Number)
		if err != nil {
			return false, err
		}
		if current.Hash() != hash {
			return false, nil
		}
	}

	events, err := requestOrigins(ctx, c.store, scope)
	if err != nil {
		return false, err
	}
	if len(events) == 0 {
		return false, nil // A cursor alone cannot identify an old deployment.
	}
	head, err := c.Head(ctx)
	if err != nil {
		return false, err
	}
	blocks := make(map[uint64]*types.Header)
	var matches int
	for _, event := range events {
		if event.BlockNumber < c.anchor.Block || event.BlockNumber > head.Number.Uint64() {
			continue
		}
		header, err := c.cachedHeader(ctx, blocks, event.BlockNumber)
		if err != nil {
			return false, err
		}
		if event.BlockHash == header.Hash() {
			matches++
		}
	}
	if matches == 0 {
		return false, nil
	}
	if matches != len(events) {
		return false, errors.New("legacy keeper state mixes canonical and noncanonical request origins")
	}
	return true, nil
}

func revertData(err error) ([]byte, bool) {
	if data, ok := ethclient.RevertErrorData(err); ok {
		return data, true
	}
	// Some providers attach revert data to a server error such as -32000.
	var dataErr rpc.DataError
	if errors.As(err, &dataErr) {
		if raw, ok := dataErr.ErrorData().(string); ok {
			if data, decodeErr := hexutil.Decode(raw); decodeErr == nil && len(data) >= 4 && (len(data)-4)%32 == 0 {
				return data, true
			}
		}
	}
	return nil, false
}
