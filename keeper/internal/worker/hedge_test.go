package worker

import (
	"context"

	"math/big"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"

	"github.com/crede-finance/elysium-contracts/keeper/internal/bindings"
	"github.com/crede-finance/elysium-contracts/keeper/internal/chain"
)

type hedgeMarket struct {
	MarketReader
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
func (m *hedgeMarket) Fund(context.Context, *types.Header, bindings.IHedgeAttestorFill) error {
	m.funds++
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
