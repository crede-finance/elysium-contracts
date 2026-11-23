// Code generated via abigen V2 - DO NOT EDIT.
// This file is a generated binding and any manual changes will be lost.

package bindings

import (
	"bytes"
	"errors"
	"math/big"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/accounts/abi/bind/v2"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
)

// Reference imports to suppress errors if they are not otherwise used.
var (
	_ = bytes.Equal
	_ = errors.New
	_ = big.NewInt
	_ = common.Big1
	_ = types.BloomLookup
	_ = abi.ConvertType
)

// IFloorMarketLoan is an auto generated low-level Go binding around an user-defined struct.
type IFloorMarketLoan struct {
	Status           uint8
	HedgeSettled     bool
	Sold             bool
	FundedAt         uint64
	AuctionStartedAt uint64
	Premium          *big.Int
	Repayment        *big.Int
	SettlementPrice  *big.Int
	Payoff           *big.Int
	ReferencePrice   *big.Int
	SaleProceeds     *big.Int
	VaultReceived    *big.Int
	FillDigest       [32]byte
}

// IFloorMarketParams is an auto generated low-level Go binding around an user-defined struct.
type IFloorMarketParams struct {
	MinTerm            uint64
	MaxTerm            uint64
	RequestTimeout     uint64
	GracePeriod        uint64
	SettlementDeadline uint64
	AuctionDuration    uint64
	MaxMarkAge         uint64
	MinStrikeBps       uint16
	MaxStrikeBps       uint16
	BufferBps          uint16
	BorrowRateBps      uint16
	AuctionStartBps    uint16
	AuctionFloorBps    uint16
	BorrowCap          *big.Int
	PerLoanCap         *big.Int
}

// IFloorMarketRequest is an auto generated low-level Go binding around an user-defined struct.
type IFloorMarketRequest struct {
	Borrower    common.Address
	Status      uint8
	RequestedAt uint64
	Expiry      uint64
	Collateral  *big.Int
	Strike      *big.Int
	Principal   *big.Int
	MaxPremium  *big.Int
	Terms       IFloorMarketTerms
}

// IFloorMarketTerms is an auto generated low-level Go binding around an user-defined struct.
type IFloorMarketTerms struct {
	RequestTimeout     uint64
	GracePeriod        uint64
	SettlementDeadline uint64
	AuctionDuration    uint64
	BufferBps          uint16
	BorrowRateBps      uint16
	AuctionStartBps    uint16
	AuctionFloorBps    uint16
}

// IHedgeAttestorFill is an auto generated low-level Go binding around an user-defined struct.
type IHedgeAttestorFill struct {
	Market         common.Address
	RequestId      *big.Int
	Venue          [32]byte
	Underlying     [32]byte
	Strike         *big.Int
	Expiry         uint64
	Quantity       *big.Int
	Premium        *big.Int
	VenueRef       [32]byte
	ExecutionId    [32]byte
	ValidUntil     uint64
	SignerSetEpoch *big.Int
}

// IHedgeAttestorSettlement is an auto generated low-level Go binding around an user-defined struct.
type IHedgeAttestorSettlement struct {
	Market          common.Address
	LoanId          *big.Int
	SettlementPrice *big.Int
	SettledAt       uint64
	ValidUntil      uint64
	SignerSetEpoch  *big.Int
}

// IMarketViewMark is an auto generated low-level Go binding around an user-defined struct.
type IMarketViewMark struct {
	Price         *big.Int
	CoreBlock     uint64
	CoreTimestamp uint64
}

// FloorMarketMetaData contains all meta data concerning the FloorMarket contract.
var FloorMarketMetaData = bind.MetaData{
	ABI: "[{\"inputs\":[{\"internalType\":\"address\",\"name\":\"owner_\",\"type\":\"address\"},{\"internalType\":\"address\",\"name\":\"guardian_\",\"type\":\"address\"},{\"internalType\":\"address\",\"name\":\"treasury_\",\"type\":\"address\"},{\"internalType\":\"contractIERC20Metadata\",\"name\":\"collateral_\",\"type\":\"address\"},{\"internalType\":\"bytes32\",\"name\":\"underlying_\",\"type\":\"bytes32\"},{\"internalType\":\"contractIFloorVault\",\"name\":\"vault_\",\"type\":\"address\"},{\"internalType\":\"contractIHedgeAttestor\",\"name\":\"attestor_\",\"type\":\"address\"},{\"internalType\":\"contractIMarketView\",\"name\":\"view_\",\"type\":\"address\"},{\"components\":[{\"internalType\":\"uint64\",\"name\":\"minTerm\",\"type\":\"uint64\"},{\"internalType\":\"uint64\",\"name\":\"maxTerm\",\"type\":\"uint64\"},{\"internalType\":\"uint64\",\"name\":\"requestTimeout\",\"type\":\"uint64\"},{\"internalType\":\"uint64\",\"name\":\"gracePeriod\",\"type\":\"uint64\"},{\"internalType\":\"uint64\",\"name\":\"settlementDeadline\",\"type\":\"uint64\"},{\"internalType\":\"uint64\",\"name\":\"auctionDuration\",\"type\":\"uint64\"},{\"internalType\":\"uint64\",\"name\":\"maxMarkAge\",\"type\":\"uint64\"},{\"internalType\":\"uint16\",\"name\":\"minStrikeBps\",\"type\":\"uint16\"},{\"internalType\":\"uint16\",\"name\":\"maxStrikeBps\",\"type\":\"uint16\"},{\"internalType\":\"uint16\",\"name\":\"bufferBps\",\"type\":\"uint16\"},{\"internalType\":\"uint16\",\"name\":\"borrowRateBps\",\"type\":\"uint16\"},{\"internalType\":\"uint16\",\"name\":\"auctionStartBps\",\"type\":\"uint16\"},{\"internalType\":\"uint16\",\"name\":\"auctionFloorBps\",\"type\":\"uint16\"},{\"internalType\":\"uint256\",\"name\":\"borrowCap\",\"type\":\"uint256\"},{\"internalType\":\"uint256\",\"name\":\"perLoanCap\",\"type\":\"uint256\"}],\"internalType\":\"structIFloorMarket.Params\",\"name\":\"params_\",\"type\":\"tuple\"}],\"stateMutability\":\"nonpayable\",\"type\":\"constructor\"},{\"inputs\":[],\"name\":\"attestor\",\"outputs\":[{\"internalType\":\"contractIHedgeAttestor\",\"name\":\"\",\"type\":\"address\"}],\"stateMutability\":\"view\",\"type\":\"function\"},{\"inputs\":[{\"internalType\":\"uint256\",\"name\":\"loanId\",\"type\":\"uint256\"}],\"name\":\"buy\",\"outputs\":[{\"internalType\":\"uint256\",\"name\":\"price\",\"type\":\"uint256\"}],\"stateMutability\":\"nonpayable\",\"type\":\"function\"},{\"inputs\":[{\"internalType\":\"uint256\",\"name\":\"requestId\",\"type\":\"uint256\"}],\"name\":\"cancelRequest\",\"outputs\":[],\"stateMutability\":\"nonpayable\",\"type\":\"function\"},{\"inputs\":[],\"name\":\"claimCollateral\",\"outputs\":[{\"internalType\":\"uint256\",\"name\":\"amount\",\"type\":\"uint256\"}],\"stateMutability\":\"nonpayable\",\"type\":\"function\"},{\"inputs\":[{\"internalType\":\"address\",\"name\":\"account\",\"type\":\"address\"}],\"name\":\"claimableCollateral\",\"outputs\":[{\"internalType\":\"uint256\",\"name\":\"amount\",\"type\":\"uint256\"}],\"stateMutability\":\"view\",\"type\":\"function\"},{\"inputs\":[],\"name\":\"deploymentBlock\",\"outputs\":[{\"internalType\":\"uint256\",\"name\":\"\",\"type\":\"uint256\"}],\"stateMutability\":\"view\",\"type\":\"function\"},{\"inputs\":[{\"internalType\":\"uint256\",\"name\":\"requestId\",\"type\":\"uint256\"},{\"components\":[{\"internalType\":\"address\",\"name\":\"market\",\"type\":\"address\"},{\"internalType\":\"uint256\",\"name\":\"requestId\",\"type\":\"uint256\"},{\"internalType\":\"bytes32\",\"name\":\"venue\",\"type\":\"bytes32\"},{\"internalType\":\"bytes32\",\"name\":\"underlying\",\"type\":\"bytes32\"},{\"internalType\":\"uint256\",\"name\":\"strike\",\"type\":\"uint256\"},{\"internalType\":\"uint64\",\"name\":\"expiry\",\"type\":\"uint64\"},{\"internalType\":\"uint256\",\"name\":\"quantity\",\"type\":\"uint256\"},{\"internalType\":\"uint256\",\"name\":\"premium\",\"type\":\"uint256\"},{\"internalType\":\"bytes32\",\"name\":\"venueRef\",\"type\":\"bytes32\"},{\"internalType\":\"bytes32\",\"name\":\"executionId\",\"type\":\"bytes32\"},{\"internalType\":\"uint64\",\"name\":\"validUntil\",\"type\":\"uint64\"},{\"internalType\":\"uint256\",\"name\":\"signerSetEpoch\",\"type\":\"uint256\"}],\"internalType\":\"structIHedgeAttestor.Fill\",\"name\":\"fill\",\"type\":\"tuple\"},{\"internalType\":\"bytes[]\",\"name\":\"signatures\",\"type\":\"bytes[]\"}],\"name\":\"fundLoan\",\"outputs\":[],\"stateMutability\":\"nonpayable\",\"type\":\"function\"},{\"inputs\":[{\"internalType\":\"uint256\",\"name\":\"loanId\",\"type\":\"uint256\"}],\"name\":\"getLoan\",\"outputs\":[{\"components\":[{\"internalType\":\"enumIFloorMarket.LoanStatus\",\"name\":\"status\",\"type\":\"uint8\"},{\"internalType\":\"bool\",\"name\":\"hedgeSettled\",\"type\":\"bool\"},{\"internalType\":\"bool\",\"name\":\"sold\",\"type\":\"bool\"},{\"internalType\":\"uint64\",\"name\":\"fundedAt\",\"type\":\"uint64\"},{\"internalType\":\"uint64\",\"name\":\"auctionStartedAt\",\"type\":\"uint64\"},{\"internalType\":\"uint256\",\"name\":\"premium\",\"type\":\"uint256\"},{\"internalType\":\"uint256\",\"name\":\"repayment\",\"type\":\"uint256\"},{\"internalType\":\"uint256\",\"name\":\"settlementPrice\",\"type\":\"uint256\"},{\"internalType\":\"uint256\",\"name\":\"payoff\",\"type\":\"uint256\"},{\"internalType\":\"uint256\",\"name\":\"referencePrice\",\"type\":\"uint256\"},{\"internalType\":\"uint256\",\"name\":\"saleProceeds\",\"type\":\"uint256\"},{\"internalType\":\"uint256\",\"name\":\"vaultReceived\",\"type\":\"uint256\"},{\"internalType\":\"bytes32\",\"name\":\"fillDigest\",\"type\":\"bytes32\"}],\"internalType\":\"structIFloorMarket.Loan\",\"name\":\"\",\"type\":\"tuple\"}],\"stateMutability\":\"view\",\"type\":\"function\"},{\"inputs\":[{\"internalType\":\"uint256\",\"name\":\"requestId\",\"type\":\"uint256\"}],\"name\":\"getRequest\",\"outputs\":[{\"components\":[{\"internalType\":\"address\",\"name\":\"borrower\",\"type\":\"address\"},{\"internalType\":\"enumIFloorMarket.RequestStatus\",\"name\":\"status\",\"type\":\"uint8\"},{\"internalType\":\"uint64\",\"name\":\"requestedAt\",\"type\":\"uint64\"},{\"internalType\":\"uint64\",\"name\":\"expiry\",\"type\":\"uint64\"},{\"internalType\":\"uint256\",\"name\":\"collateral\",\"type\":\"uint256\"},{\"internalType\":\"uint256\",\"name\":\"strike\",\"type\":\"uint256\"},{\"internalType\":\"uint256\",\"name\":\"principal\",\"type\":\"uint256\"},{\"internalType\":\"uint256\",\"name\":\"maxPremium\",\"type\":\"uint256\"},{\"components\":[{\"internalType\":\"uint64\",\"name\":\"requestTimeout\",\"type\":\"uint64\"},{\"internalType\":\"uint64\",\"name\":\"gracePeriod\",\"type\":\"uint64\"},{\"internalType\":\"uint64\",\"name\":\"settlementDeadline\",\"type\":\"uint64\"},{\"internalType\":\"uint64\",\"name\":\"auctionDuration\",\"type\":\"uint64\"},{\"internalType\":\"uint16\",\"name\":\"bufferBps\",\"type\":\"uint16\"},{\"internalType\":\"uint16\",\"name\":\"borrowRateBps\",\"type\":\"uint16\"},{\"internalType\":\"uint16\",\"name\":\"auctionStartBps\",\"type\":\"uint16\"},{\"internalType\":\"uint16\",\"name\":\"auctionFloorBps\",\"type\":\"uint16\"}],\"internalType\":\"structIFloorMarket.Terms\",\"name\":\"terms\",\"type\":\"tuple\"}],\"internalType\":\"structIFloorMarket.Request\",\"name\":\"\",\"type\":\"tuple\"}],\"stateMutability\":\"view\",\"type\":\"function\"},{\"inputs\":[],\"name\":\"hedgeTreasury\",\"outputs\":[{\"internalType\":\"address\",\"name\":\"\",\"type\":\"address\"}],\"stateMutability\":\"view\",\"type\":\"function\"},{\"inputs\":[],\"name\":\"params\",\"outputs\":[{\"components\":[{\"internalType\":\"uint64\",\"name\":\"minTerm\",\"type\":\"uint64\"},{\"internalType\":\"uint64\",\"name\":\"maxTerm\",\"type\":\"uint64\"},{\"internalType\":\"uint64\",\"name\":\"requestTimeout\",\"type\":\"uint64\"},{\"internalType\":\"uint64\",\"name\":\"gracePeriod\",\"type\":\"uint64\"},{\"internalType\":\"uint64\",\"name\":\"settlementDeadline\",\"type\":\"uint64\"},{\"internalType\":\"uint64\",\"name\":\"auctionDuration\",\"type\":\"uint64\"},{\"internalType\":\"uint64\",\"name\":\"maxMarkAge\",\"type\":\"uint64\"},{\"internalType\":\"uint16\",\"name\":\"minStrikeBps\",\"type\":\"uint16\"},{\"internalType\":\"uint16\",\"name\":\"maxStrikeBps\",\"type\":\"uint16\"},{\"internalType\":\"uint16\",\"name\":\"bufferBps\",\"type\":\"uint16\"},{\"internalType\":\"uint16\",\"name\":\"borrowRateBps\",\"type\":\"uint16\"},{\"internalType\":\"uint16\",\"name\":\"auctionStartBps\",\"type\":\"uint16\"},{\"internalType\":\"uint16\",\"name\":\"auctionFloorBps\",\"type\":\"uint16\"},{\"internalType\":\"uint256\",\"name\":\"borrowCap\",\"type\":\"uint256\"},{\"internalType\":\"uint256\",\"name\":\"perLoanCap\",\"type\":\"uint256\"}],\"internalType\":\"structIFloorMarket.Params\",\"name\":\"\",\"type\":\"tuple\"}],\"stateMutability\":\"view\",\"type\":\"function\"},{\"inputs\":[],\"name\":\"paused\",\"outputs\":[{\"internalType\":\"bool\",\"name\":\"\",\"type\":\"bool\"}],\"stateMutability\":\"view\",\"type\":\"function\"},{\"inputs\":[],\"name\":\"priceScale\",\"outputs\":[{\"internalType\":\"uint256\",\"name\":\"\",\"type\":\"uint256\"}],\"stateMutability\":\"view\",\"type\":\"function\"},{\"inputs\":[{\"internalType\":\"uint256\",\"name\":\"requestId\",\"type\":\"uint256\"}],\"name\":\"rejectRequest\",\"outputs\":[],\"stateMutability\":\"nonpayable\",\"type\":\"function\"},{\"inputs\":[{\"internalType\":\"uint256\",\"name\":\"loanId\",\"type\":\"uint256\"}],\"name\":\"repay\",\"outputs\":[],\"stateMutability\":\"nonpayable\",\"type\":\"function\"},{\"inputs\":[{\"internalType\":\"uint256\",\"name\":\"collateral\",\"type\":\"uint256\"},{\"internalType\":\"uint256\",\"name\":\"strike\",\"type\":\"uint256\"},{\"internalType\":\"uint64\",\"name\":\"expiry\",\"type\":\"uint64\"},{\"internalType\":\"uint256\",\"name\":\"principal\",\"type\":\"uint256\"},{\"internalType\":\"uint256\",\"name\":\"maxPremium\",\"type\":\"uint256\"}],\"name\":\"requestLoan\",\"outputs\":[{\"internalType\":\"uint256\",\"name\":\"requestId\",\"type\":\"uint256\"}],\"stateMutability\":\"nonpayable\",\"type\":\"function\"},{\"inputs\":[{\"internalType\":\"uint256\",\"name\":\"loanId\",\"type\":\"uint256\"}],\"name\":\"resolve\",\"outputs\":[],\"stateMutability\":\"nonpayable\",\"type\":\"function\"},{\"inputs\":[{\"internalType\":\"uint256\",\"name\":\"loanId\",\"type\":\"uint256\"},{\"components\":[{\"internalType\":\"address\",\"name\":\"market\",\"type\":\"address\"},{\"internalType\":\"uint256\",\"name\":\"loanId\",\"type\":\"uint256\"},{\"internalType\":\"uint256\",\"name\":\"settlementPrice\",\"type\":\"uint256\"},{\"internalType\":\"uint64\",\"name\":\"settledAt\",\"type\":\"uint64\"},{\"internalType\":\"uint64\",\"name\":\"validUntil\",\"type\":\"uint64\"},{\"internalType\":\"uint256\",\"name\":\"signerSetEpoch\",\"type\":\"uint256\"}],\"internalType\":\"structIHedgeAttestor.Settlement\",\"name\":\"settlement\",\"type\":\"tuple\"},{\"internalType\":\"bytes[]\",\"name\":\"signatures\",\"type\":\"bytes[]\"}],\"name\":\"settleHedge\",\"outputs\":[],\"stateMutability\":\"nonpayable\",\"type\":\"function\"},{\"inputs\":[{\"internalType\":\"uint256\",\"name\":\"loanId\",\"type\":\"uint256\"}],\"name\":\"startAuction\",\"outputs\":[],\"stateMutability\":\"nonpayable\",\"type\":\"function\"},{\"inputs\":[],\"name\":\"underlying\",\"outputs\":[{\"internalType\":\"bytes32\",\"name\":\"\",\"type\":\"bytes32\"}],\"stateMutability\":\"view\",\"type\":\"function\"},{\"inputs\":[],\"name\":\"usdc\",\"outputs\":[{\"internalType\":\"contractIERC20\",\"name\":\"\",\"type\":\"address\"}],\"stateMutability\":\"view\",\"type\":\"function\"},{\"anonymous\":false,\"inputs\":[{\"indexed\":true,\"internalType\":\"address\",\"name\":\"account\",\"type\":\"address\"},{\"indexed\":true,\"internalType\":\"uint256\",\"name\":\"requestId\",\"type\":\"uint256\"},{\"indexed\":false,\"internalType\":\"uint256\",\"name\":\"amount\",\"type\":\"uint256\"}],\"name\":\"CollateralClaimableCredited\",\"type\":\"event\"},{\"anonymous\":false,\"inputs\":[{\"indexed\":true,\"internalType\":\"address\",\"name\":\"account\",\"type\":\"address\"},{\"indexed\":false,\"internalType\":\"uint256\",\"name\":\"amount\",\"type\":\"uint256\"}],\"name\":\"CollateralClaimed\",\"type\":\"event\"},{\"anonymous\":false,\"inputs\":[{\"indexed\":true,\"internalType\":\"uint256\",\"name\":\"requestId\",\"type\":\"uint256\"},{\"indexed\":true,\"internalType\":\"bytes32\",\"name\":\"fillDigest\",\"type\":\"bytes32\"},{\"indexed\":true,\"internalType\":\"bytes32\",\"name\":\"venue\",\"type\":\"bytes32\"},{\"indexed\":false,\"internalType\":\"bytes32\",\"name\":\"executionId\",\"type\":\"bytes32\"},{\"indexed\":false,\"internalType\":\"bytes32\",\"name\":\"venueRef\",\"type\":\"bytes32\"},{\"indexed\":false,\"internalType\":\"uint256\",\"name\":\"premium\",\"type\":\"uint256\"},{\"indexed\":false,\"internalType\":\"uint256\",\"name\":\"repayment\",\"type\":\"uint256\"}],\"name\":\"LoanFunded\",\"type\":\"event\"},{\"anonymous\":false,\"inputs\":[{\"indexed\":true,\"internalType\":\"uint256\",\"name\":\"requestId\",\"type\":\"uint256\"},{\"indexed\":true,\"internalType\":\"address\",\"name\":\"borrower\",\"type\":\"address\"},{\"indexed\":false,\"internalType\":\"uint256\",\"name\":\"collateral\",\"type\":\"uint256\"},{\"indexed\":false,\"internalType\":\"uint256\",\"name\":\"strike\",\"type\":\"uint256\"},{\"indexed\":false,\"internalType\":\"uint64\",\"name\":\"expiry\",\"type\":\"uint64\"},{\"indexed\":false,\"internalType\":\"uint256\",\"name\":\"principal\",\"type\":\"uint256\"},{\"indexed\":false,\"internalType\":\"uint256\",\"name\":\"maxPremium\",\"type\":\"uint256\"}],\"name\":\"LoanRequested\",\"type\":\"event\"}]",
	ID:  "2f2c0665251cc9f0b2bd7c8abce9a056be",
}

// FloorMarket is an auto generated Go binding around an Ethereum contract.
type FloorMarket struct {
	abi abi.ABI
}

// NewFloorMarket creates a new instance of FloorMarket.
func NewFloorMarket() *FloorMarket {
	parsed, err := FloorMarketMetaData.ParseABI()
	if err != nil {
		panic(errors.New("invalid ABI: " + err.Error()))
	}
	return &FloorMarket{abi: *parsed}
}

// Instance creates a wrapper for a deployed contract instance at the given address.
// Use this to create the instance object passed to abigen v2 library functions Call, Transact, etc.
func (c *FloorMarket) Instance(backend bind.ContractBackend, addr common.Address) *bind.BoundContract {
	return bind.NewBoundContract(addr, c.abi, backend, backend, backend)
}

// PackConstructor is the Go binding used to pack the parameters required for
// contract deployment.
//
// Solidity: constructor(address owner_, address guardian_, address treasury_, address collateral_, bytes32 underlying_, address vault_, address attestor_, address view_, (uint64,uint64,uint64,uint64,uint64,uint64,uint64,uint16,uint16,uint16,uint16,uint16,uint16,uint256,uint256) params_) returns()
func (floorMarket *FloorMarket) PackConstructor(owner_ common.Address, guardian_ common.Address, treasury_ common.Address, collateral_ common.Address, underlying_ [32]byte, vault_ common.Address, attestor_ common.Address, view_ common.Address, params_ IFloorMarketParams) []byte {
	enc, err := floorMarket.abi.Pack("", owner_, guardian_, treasury_, collateral_, underlying_, vault_, attestor_, view_, params_)
	if err != nil {
		panic(err)
	}
	return enc
}

// PackAttestor is the Go binding used to pack the parameters required for calling
// the contract method with ID 0xcada25c2.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function attestor() view returns(address)
func (floorMarket *FloorMarket) PackAttestor() []byte {
	enc, err := floorMarket.abi.Pack("attestor")
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackAttestor is the Go binding used to pack the parameters required for calling
// the contract method with ID 0xcada25c2.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function attestor() view returns(address)
func (floorMarket *FloorMarket) TryPackAttestor() ([]byte, error) {
	return floorMarket.abi.Pack("attestor")
}

// UnpackAttestor is the Go binding that unpacks the parameters returned
// from invoking the contract method with ID 0xcada25c2.
//
// Solidity: function attestor() view returns(address)
func (floorMarket *FloorMarket) UnpackAttestor(data []byte) (common.Address, error) {
	out, err := floorMarket.abi.Unpack("attestor", data)
	if err != nil {
		return *new(common.Address), err
	}
	out0 := *abi.ConvertType(out[0], new(common.Address)).(*common.Address)
	return out0, nil
}

// PackBuy is the Go binding used to pack the parameters required for calling
// the contract method with ID 0xd96a094a.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function buy(uint256 loanId) returns(uint256 price)
func (floorMarket *FloorMarket) PackBuy(loanId *big.Int) []byte {
	enc, err := floorMarket.abi.Pack("buy", loanId)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackBuy is the Go binding used to pack the parameters required for calling
// the contract method with ID 0xd96a094a.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function buy(uint256 loanId) returns(uint256 price)
func (floorMarket *FloorMarket) TryPackBuy(loanId *big.Int) ([]byte, error) {
	return floorMarket.abi.Pack("buy", loanId)
}

// UnpackBuy is the Go binding that unpacks the parameters returned
// from invoking the contract method with ID 0xd96a094a.
//
// Solidity: function buy(uint256 loanId) returns(uint256 price)
func (floorMarket *FloorMarket) UnpackBuy(data []byte) (*big.Int, error) {
	out, err := floorMarket.abi.Unpack("buy", data)
	if err != nil {
		return new(big.Int), err
	}
	out0 := abi.ConvertType(out[0], new(big.Int)).(*big.Int)
	return out0, nil
}

// PackCancelRequest is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x3015394c.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function cancelRequest(uint256 requestId) returns()
func (floorMarket *FloorMarket) PackCancelRequest(requestId *big.Int) []byte {
	enc, err := floorMarket.abi.Pack("cancelRequest", requestId)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackCancelRequest is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x3015394c.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function cancelRequest(uint256 requestId) returns()
func (floorMarket *FloorMarket) TryPackCancelRequest(requestId *big.Int) ([]byte, error) {
	return floorMarket.abi.Pack("cancelRequest", requestId)
}

// PackClaimCollateral is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x6f0b0c1c.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function claimCollateral() returns(uint256 amount)
func (floorMarket *FloorMarket) PackClaimCollateral() []byte {
	enc, err := floorMarket.abi.Pack("claimCollateral")
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackClaimCollateral is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x6f0b0c1c.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function claimCollateral() returns(uint256 amount)
func (floorMarket *FloorMarket) TryPackClaimCollateral() ([]byte, error) {
	return floorMarket.abi.Pack("claimCollateral")
}

// UnpackClaimCollateral is the Go binding that unpacks the parameters returned
// from invoking the contract method with ID 0x6f0b0c1c.
//
// Solidity: function claimCollateral() returns(uint256 amount)
func (floorMarket *FloorMarket) UnpackClaimCollateral(data []byte) (*big.Int, error) {
	out, err := floorMarket.abi.Unpack("claimCollateral", data)
	if err != nil {
		return new(big.Int), err
	}
	out0 := abi.ConvertType(out[0], new(big.Int)).(*big.Int)
	return out0, nil
}

// PackClaimableCollateral is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x21bc1c7c.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function claimableCollateral(address account) view returns(uint256 amount)
func (floorMarket *FloorMarket) PackClaimableCollateral(account common.Address) []byte {
	enc, err := floorMarket.abi.Pack("claimableCollateral", account)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackClaimableCollateral is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x21bc1c7c.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function claimableCollateral(address account) view returns(uint256 amount)
func (floorMarket *FloorMarket) TryPackClaimableCollateral(account common.Address) ([]byte, error) {
	return floorMarket.abi.Pack("claimableCollateral", account)
}

// UnpackClaimableCollateral is the Go binding that unpacks the parameters returned
// from invoking the contract method with ID 0x21bc1c7c.
//
// Solidity: function claimableCollateral(address account) view returns(uint256 amount)
func (floorMarket *FloorMarket) UnpackClaimableCollateral(data []byte) (*big.Int, error) {
	out, err := floorMarket.abi.Unpack("claimableCollateral", data)
	if err != nil {
		return new(big.Int), err
	}
	out0 := abi.ConvertType(out[0], new(big.Int)).(*big.Int)
	return out0, nil
}

// PackDeploymentBlock is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x82100e3f.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function deploymentBlock() view returns(uint256)
func (floorMarket *FloorMarket) PackDeploymentBlock() []byte {
	enc, err := floorMarket.abi.Pack("deploymentBlock")
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackDeploymentBlock is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x82100e3f.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function deploymentBlock() view returns(uint256)
func (floorMarket *FloorMarket) TryPackDeploymentBlock() ([]byte, error) {
	return floorMarket.abi.Pack("deploymentBlock")
}

// UnpackDeploymentBlock is the Go binding that unpacks the parameters returned
// from invoking the contract method with ID 0x82100e3f.
//
// Solidity: function deploymentBlock() view returns(uint256)
func (floorMarket *FloorMarket) UnpackDeploymentBlock(data []byte) (*big.Int, error) {
	out, err := floorMarket.abi.Unpack("deploymentBlock", data)
	if err != nil {
		return new(big.Int), err
	}
	out0 := abi.ConvertType(out[0], new(big.Int)).(*big.Int)
	return out0, nil
}

// PackFundLoan is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x61d9bbca.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function fundLoan(uint256 requestId, (address,uint256,bytes32,bytes32,uint256,uint64,uint256,uint256,bytes32,bytes32,uint64,uint256) fill, bytes[] signatures) returns()
func (floorMarket *FloorMarket) PackFundLoan(requestId *big.Int, fill IHedgeAttestorFill, signatures [][]byte) []byte {
	enc, err := floorMarket.abi.Pack("fundLoan", requestId, fill, signatures)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackFundLoan is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x61d9bbca.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function fundLoan(uint256 requestId, (address,uint256,bytes32,bytes32,uint256,uint64,uint256,uint256,bytes32,bytes32,uint64,uint256) fill, bytes[] signatures) returns()
func (floorMarket *FloorMarket) TryPackFundLoan(requestId *big.Int, fill IHedgeAttestorFill, signatures [][]byte) ([]byte, error) {
	return floorMarket.abi.Pack("fundLoan", requestId, fill, signatures)
}

// PackGetLoan is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x504006ca.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function getLoan(uint256 loanId) view returns((uint8,bool,bool,uint64,uint64,uint256,uint256,uint256,uint256,uint256,uint256,uint256,bytes32))
func (floorMarket *FloorMarket) PackGetLoan(loanId *big.Int) []byte {
	enc, err := floorMarket.abi.Pack("getLoan", loanId)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackGetLoan is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x504006ca.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function getLoan(uint256 loanId) view returns((uint8,bool,bool,uint64,uint64,uint256,uint256,uint256,uint256,uint256,uint256,uint256,bytes32))
func (floorMarket *FloorMarket) TryPackGetLoan(loanId *big.Int) ([]byte, error) {
	return floorMarket.abi.Pack("getLoan", loanId)
}

// UnpackGetLoan is the Go binding that unpacks the parameters returned
// from invoking the contract method with ID 0x504006ca.
//
// Solidity: function getLoan(uint256 loanId) view returns((uint8,bool,bool,uint64,uint64,uint256,uint256,uint256,uint256,uint256,uint256,uint256,bytes32))
func (floorMarket *FloorMarket) UnpackGetLoan(data []byte) (IFloorMarketLoan, error) {
	out, err := floorMarket.abi.Unpack("getLoan", data)
	if err != nil {
		return *new(IFloorMarketLoan), err
	}
	out0 := *abi.ConvertType(out[0], new(IFloorMarketLoan)).(*IFloorMarketLoan)
	return out0, nil
}

// PackGetRequest is the Go binding used to pack the parameters required for calling
// the contract method with ID 0xc58343ef.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function getRequest(uint256 requestId) view returns((address,uint8,uint64,uint64,uint256,uint256,uint256,uint256,(uint64,uint64,uint64,uint64,uint16,uint16,uint16,uint16)))
func (floorMarket *FloorMarket) PackGetRequest(requestId *big.Int) []byte {
	enc, err := floorMarket.abi.Pack("getRequest", requestId)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackGetRequest is the Go binding used to pack the parameters required for calling
// the contract method with ID 0xc58343ef.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function getRequest(uint256 requestId) view returns((address,uint8,uint64,uint64,uint256,uint256,uint256,uint256,(uint64,uint64,uint64,uint64,uint16,uint16,uint16,uint16)))
func (floorMarket *FloorMarket) TryPackGetRequest(requestId *big.Int) ([]byte, error) {
	return floorMarket.abi.Pack("getRequest", requestId)
}

// UnpackGetRequest is the Go binding that unpacks the parameters returned
// from invoking the contract method with ID 0xc58343ef.
//
// Solidity: function getRequest(uint256 requestId) view returns((address,uint8,uint64,uint64,uint256,uint256,uint256,uint256,(uint64,uint64,uint64,uint64,uint16,uint16,uint16,uint16)))
func (floorMarket *FloorMarket) UnpackGetRequest(data []byte) (IFloorMarketRequest, error) {
	out, err := floorMarket.abi.Unpack("getRequest", data)
	if err != nil {
		return *new(IFloorMarketRequest), err
	}
	out0 := *abi.ConvertType(out[0], new(IFloorMarketRequest)).(*IFloorMarketRequest)
	return out0, nil
}

// PackHedgeTreasury is the Go binding used to pack the parameters required for calling
// the contract method with ID 0xcc80ddd8.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function hedgeTreasury() view returns(address)
func (floorMarket *FloorMarket) PackHedgeTreasury() []byte {
	enc, err := floorMarket.abi.Pack("hedgeTreasury")
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackHedgeTreasury is the Go binding used to pack the parameters required for calling
// the contract method with ID 0xcc80ddd8.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function hedgeTreasury() view returns(address)
func (floorMarket *FloorMarket) TryPackHedgeTreasury() ([]byte, error) {
	return floorMarket.abi.Pack("hedgeTreasury")
}

// UnpackHedgeTreasury is the Go binding that unpacks the parameters returned
// from invoking the contract method with ID 0xcc80ddd8.
//
// Solidity: function hedgeTreasury() view returns(address)
func (floorMarket *FloorMarket) UnpackHedgeTreasury(data []byte) (common.Address, error) {
	out, err := floorMarket.abi.Unpack("hedgeTreasury", data)
	if err != nil {
		return *new(common.Address), err
	}
	out0 := *abi.ConvertType(out[0], new(common.Address)).(*common.Address)
	return out0, nil
}

// PackParams is the Go binding used to pack the parameters required for calling
// the contract method with ID 0xcff0ab96.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function params() view returns((uint64,uint64,uint64,uint64,uint64,uint64,uint64,uint16,uint16,uint16,uint16,uint16,uint16,uint256,uint256))
func (floorMarket *FloorMarket) PackParams() []byte {
	enc, err := floorMarket.abi.Pack("params")
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackParams is the Go binding used to pack the parameters required for calling
// the contract method with ID 0xcff0ab96.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function params() view returns((uint64,uint64,uint64,uint64,uint64,uint64,uint64,uint16,uint16,uint16,uint16,uint16,uint16,uint256,uint256))
func (floorMarket *FloorMarket) TryPackParams() ([]byte, error) {
	return floorMarket.abi.Pack("params")
}

// UnpackParams is the Go binding that unpacks the parameters returned
// from invoking the contract method with ID 0xcff0ab96.
//
// Solidity: function params() view returns((uint64,uint64,uint64,uint64,uint64,uint64,uint64,uint16,uint16,uint16,uint16,uint16,uint16,uint256,uint256))
func (floorMarket *FloorMarket) UnpackParams(data []byte) (IFloorMarketParams, error) {
	out, err := floorMarket.abi.Unpack("params", data)
	if err != nil {
		return *new(IFloorMarketParams), err
	}
	out0 := *abi.ConvertType(out[0], new(IFloorMarketParams)).(*IFloorMarketParams)
	return out0, nil
}

// PackPaused is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x5c975abb.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function paused() view returns(bool)
func (floorMarket *FloorMarket) PackPaused() []byte {
	enc, err := floorMarket.abi.Pack("paused")
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackPaused is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x5c975abb.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function paused() view returns(bool)
func (floorMarket *FloorMarket) TryPackPaused() ([]byte, error) {
	return floorMarket.abi.Pack("paused")
}

// UnpackPaused is the Go binding that unpacks the parameters returned
// from invoking the contract method with ID 0x5c975abb.
//
// Solidity: function paused() view returns(bool)
func (floorMarket *FloorMarket) UnpackPaused(data []byte) (bool, error) {
	out, err := floorMarket.abi.Unpack("paused", data)
	if err != nil {
		return *new(bool), err
	}
	out0 := *abi.ConvertType(out[0], new(bool)).(*bool)
	return out0, nil
}

// PackPriceScale is the Go binding used to pack the parameters required for calling
// the contract method with ID 0xa0fbddaf.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function priceScale() view returns(uint256)
func (floorMarket *FloorMarket) PackPriceScale() []byte {
	enc, err := floorMarket.abi.Pack("priceScale")
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackPriceScale is the Go binding used to pack the parameters required for calling
// the contract method with ID 0xa0fbddaf.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function priceScale() view returns(uint256)
func (floorMarket *FloorMarket) TryPackPriceScale() ([]byte, error) {
	return floorMarket.abi.Pack("priceScale")
}

// UnpackPriceScale is the Go binding that unpacks the parameters returned
// from invoking the contract method with ID 0xa0fbddaf.
//
// Solidity: function priceScale() view returns(uint256)
func (floorMarket *FloorMarket) UnpackPriceScale(data []byte) (*big.Int, error) {
	out, err := floorMarket.abi.Unpack("priceScale", data)
	if err != nil {
		return new(big.Int), err
	}
	out0 := abi.ConvertType(out[0], new(big.Int)).(*big.Int)
	return out0, nil
}

// PackRejectRequest is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x2d7788db.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function rejectRequest(uint256 requestId) returns()
func (floorMarket *FloorMarket) PackRejectRequest(requestId *big.Int) []byte {
	enc, err := floorMarket.abi.Pack("rejectRequest", requestId)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackRejectRequest is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x2d7788db.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function rejectRequest(uint256 requestId) returns()
func (floorMarket *FloorMarket) TryPackRejectRequest(requestId *big.Int) ([]byte, error) {
	return floorMarket.abi.Pack("rejectRequest", requestId)
}

// PackRepay is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x371fd8e6.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function repay(uint256 loanId) returns()
func (floorMarket *FloorMarket) PackRepay(loanId *big.Int) []byte {
	enc, err := floorMarket.abi.Pack("repay", loanId)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackRepay is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x371fd8e6.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function repay(uint256 loanId) returns()
func (floorMarket *FloorMarket) TryPackRepay(loanId *big.Int) ([]byte, error) {
	return floorMarket.abi.Pack("repay", loanId)
}

// PackRequestLoan is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x337117dc.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function requestLoan(uint256 collateral, uint256 strike, uint64 expiry, uint256 principal, uint256 maxPremium) returns(uint256 requestId)
func (floorMarket *FloorMarket) PackRequestLoan(collateral *big.Int, strike *big.Int, expiry uint64, principal *big.Int, maxPremium *big.Int) []byte {
	enc, err := floorMarket.abi.Pack("requestLoan", collateral, strike, expiry, principal, maxPremium)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackRequestLoan is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x337117dc.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function requestLoan(uint256 collateral, uint256 strike, uint64 expiry, uint256 principal, uint256 maxPremium) returns(uint256 requestId)
func (floorMarket *FloorMarket) TryPackRequestLoan(collateral *big.Int, strike *big.Int, expiry uint64, principal *big.Int, maxPremium *big.Int) ([]byte, error) {
	return floorMarket.abi.Pack("requestLoan", collateral, strike, expiry, principal, maxPremium)
}

// UnpackRequestLoan is the Go binding that unpacks the parameters returned
// from invoking the contract method with ID 0x337117dc.
//
// Solidity: function requestLoan(uint256 collateral, uint256 strike, uint64 expiry, uint256 principal, uint256 maxPremium) returns(uint256 requestId)
func (floorMarket *FloorMarket) UnpackRequestLoan(data []byte) (*big.Int, error) {
	out, err := floorMarket.abi.Unpack("requestLoan", data)
	if err != nil {
		return new(big.Int), err
	}
	out0 := abi.ConvertType(out[0], new(big.Int)).(*big.Int)
	return out0, nil
}

// PackResolve is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x4f896d4f.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function resolve(uint256 loanId) returns()
func (floorMarket *FloorMarket) PackResolve(loanId *big.Int) []byte {
	enc, err := floorMarket.abi.Pack("resolve", loanId)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackResolve is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x4f896d4f.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function resolve(uint256 loanId) returns()
func (floorMarket *FloorMarket) TryPackResolve(loanId *big.Int) ([]byte, error) {
	return floorMarket.abi.Pack("resolve", loanId)
}

// PackSettleHedge is the Go binding used to pack the parameters required for calling
// the contract method with ID 0xb9d058c7.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function settleHedge(uint256 loanId, (address,uint256,uint256,uint64,uint64,uint256) settlement, bytes[] signatures) returns()
func (floorMarket *FloorMarket) PackSettleHedge(loanId *big.Int, settlement IHedgeAttestorSettlement, signatures [][]byte) []byte {
	enc, err := floorMarket.abi.Pack("settleHedge", loanId, settlement, signatures)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackSettleHedge is the Go binding used to pack the parameters required for calling
// the contract method with ID 0xb9d058c7.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function settleHedge(uint256 loanId, (address,uint256,uint256,uint64,uint64,uint256) settlement, bytes[] signatures) returns()
func (floorMarket *FloorMarket) TryPackSettleHedge(loanId *big.Int, settlement IHedgeAttestorSettlement, signatures [][]byte) ([]byte, error) {
	return floorMarket.abi.Pack("settleHedge", loanId, settlement, signatures)
}

// PackStartAuction is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x065de74c.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function startAuction(uint256 loanId) returns()
func (floorMarket *FloorMarket) PackStartAuction(loanId *big.Int) []byte {
	enc, err := floorMarket.abi.Pack("startAuction", loanId)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackStartAuction is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x065de74c.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function startAuction(uint256 loanId) returns()
func (floorMarket *FloorMarket) TryPackStartAuction(loanId *big.Int) ([]byte, error) {
	return floorMarket.abi.Pack("startAuction", loanId)
}

// PackUnderlying is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x6f307dc3.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function underlying() view returns(bytes32)
func (floorMarket *FloorMarket) PackUnderlying() []byte {
	enc, err := floorMarket.abi.Pack("underlying")
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackUnderlying is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x6f307dc3.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function underlying() view returns(bytes32)
func (floorMarket *FloorMarket) TryPackUnderlying() ([]byte, error) {
	return floorMarket.abi.Pack("underlying")
}

// UnpackUnderlying is the Go binding that unpacks the parameters returned
// from invoking the contract method with ID 0x6f307dc3.
//
// Solidity: function underlying() view returns(bytes32)
func (floorMarket *FloorMarket) UnpackUnderlying(data []byte) ([32]byte, error) {
	out, err := floorMarket.abi.Unpack("underlying", data)
	if err != nil {
		return *new([32]byte), err
	}
	out0 := *abi.ConvertType(out[0], new([32]byte)).(*[32]byte)
	return out0, nil
}

// PackUsdc is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x3e413bee.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function usdc() view returns(address)
func (floorMarket *FloorMarket) PackUsdc() []byte {
	enc, err := floorMarket.abi.Pack("usdc")
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackUsdc is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x3e413bee.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function usdc() view returns(address)
func (floorMarket *FloorMarket) TryPackUsdc() ([]byte, error) {
	return floorMarket.abi.Pack("usdc")
}

// UnpackUsdc is the Go binding that unpacks the parameters returned
// from invoking the contract method with ID 0x3e413bee.
//
// Solidity: function usdc() view returns(address)
func (floorMarket *FloorMarket) UnpackUsdc(data []byte) (common.Address, error) {
	out, err := floorMarket.abi.Unpack("usdc", data)
	if err != nil {
		return *new(common.Address), err
	}
	out0 := *abi.ConvertType(out[0], new(common.Address)).(*common.Address)
	return out0, nil
}

// FloorMarketCollateralClaimableCredited represents a CollateralClaimableCredited event raised by the FloorMarket contract.
type FloorMarketCollateralClaimableCredited struct {
	Account   common.Address
	RequestId *big.Int
	Amount    *big.Int
	Raw       *types.Log // Blockchain specific contextual infos
}

const FloorMarketCollateralClaimableCreditedEventName = "CollateralClaimableCredited"

// ContractEventName returns the user-defined event name.
func (FloorMarketCollateralClaimableCredited) ContractEventName() string {
	return FloorMarketCollateralClaimableCreditedEventName
}

// UnpackCollateralClaimableCreditedEvent is the Go binding that unpacks the event data emitted
// by contract.
//
// Solidity: event CollateralClaimableCredited(address indexed account, uint256 indexed requestId, uint256 amount)
func (floorMarket *FloorMarket) UnpackCollateralClaimableCreditedEvent(log *types.Log) (*FloorMarketCollateralClaimableCredited, error) {
	event := "CollateralClaimableCredited"
	if len(log.Topics) == 0 || log.Topics[0] != floorMarket.abi.Events[event].ID {
		return nil, errors.New("event signature mismatch")
	}
	out := new(FloorMarketCollateralClaimableCredited)
	if len(log.Data) > 0 {
		if err := floorMarket.abi.UnpackIntoInterface(out, event, log.Data); err != nil {
			return nil, err
		}
	}
	var indexed abi.Arguments
	for _, arg := range floorMarket.abi.Events[event].Inputs {
		if arg.Indexed {
			indexed = append(indexed, arg)
		}
	}
	if err := abi.ParseTopics(out, indexed, log.Topics[1:]); err != nil {
		return nil, err
	}
	out.Raw = log
	return out, nil
}

// FloorMarketCollateralClaimed represents a CollateralClaimed event raised by the FloorMarket contract.
type FloorMarketCollateralClaimed struct {
	Account common.Address
	Amount  *big.Int
	Raw     *types.Log // Blockchain specific contextual infos
}

const FloorMarketCollateralClaimedEventName = "CollateralClaimed"

// ContractEventName returns the user-defined event name.
func (FloorMarketCollateralClaimed) ContractEventName() string {
	return FloorMarketCollateralClaimedEventName
}

// UnpackCollateralClaimedEvent is the Go binding that unpacks the event data emitted
// by contract.
//
// Solidity: event CollateralClaimed(address indexed account, uint256 amount)
func (floorMarket *FloorMarket) UnpackCollateralClaimedEvent(log *types.Log) (*FloorMarketCollateralClaimed, error) {
	event := "CollateralClaimed"
	if len(log.Topics) == 0 || log.Topics[0] != floorMarket.abi.Events[event].ID {
		return nil, errors.New("event signature mismatch")
	}
	out := new(FloorMarketCollateralClaimed)
	if len(log.Data) > 0 {
		if err := floorMarket.abi.UnpackIntoInterface(out, event, log.Data); err != nil {
			return nil, err
		}
	}
	var indexed abi.Arguments
	for _, arg := range floorMarket.abi.Events[event].Inputs {
		if arg.Indexed {
			indexed = append(indexed, arg)
		}
	}
	if err := abi.ParseTopics(out, indexed, log.Topics[1:]); err != nil {
		return nil, err
	}
	out.Raw = log
	return out, nil
}

// FloorMarketLoanFunded represents a LoanFunded event raised by the FloorMarket contract.
type FloorMarketLoanFunded struct {
	RequestId   *big.Int
	FillDigest  [32]byte
	Venue       [32]byte
	ExecutionId [32]byte
	VenueRef    [32]byte
	Premium     *big.Int
	Repayment   *big.Int
	Raw         *types.Log // Blockchain specific contextual infos
}

const FloorMarketLoanFundedEventName = "LoanFunded"

// ContractEventName returns the user-defined event name.
func (FloorMarketLoanFunded) ContractEventName() string {
	return FloorMarketLoanFundedEventName
}

// UnpackLoanFundedEvent is the Go binding that unpacks the event data emitted
// by contract.
//
// Solidity: event LoanFunded(uint256 indexed requestId, bytes32 indexed fillDigest, bytes32 indexed venue, bytes32 executionId, bytes32 venueRef, uint256 premium, uint256 repayment)
func (floorMarket *FloorMarket) UnpackLoanFundedEvent(log *types.Log) (*FloorMarketLoanFunded, error) {
	event := "LoanFunded"
	if len(log.Topics) == 0 || log.Topics[0] != floorMarket.abi.Events[event].ID {
		return nil, errors.New("event signature mismatch")
	}
	out := new(FloorMarketLoanFunded)
	if len(log.Data) > 0 {
		if err := floorMarket.abi.UnpackIntoInterface(out, event, log.Data); err != nil {
			return nil, err
		}
	}
	var indexed abi.Arguments
	for _, arg := range floorMarket.abi.Events[event].Inputs {
		if arg.Indexed {
			indexed = append(indexed, arg)
		}
	}
	if err := abi.ParseTopics(out, indexed, log.Topics[1:]); err != nil {
		return nil, err
	}
	out.Raw = log
	return out, nil
}

// FloorMarketLoanRequested represents a LoanRequested event raised by the FloorMarket contract.
type FloorMarketLoanRequested struct {
	RequestId  *big.Int
	Borrower   common.Address
	Collateral *big.Int
	Strike     *big.Int
	Expiry     uint64
	Principal  *big.Int
	MaxPremium *big.Int
	Raw        *types.Log // Blockchain specific contextual infos
}

const FloorMarketLoanRequestedEventName = "LoanRequested"

// ContractEventName returns the user-defined event name.
func (FloorMarketLoanRequested) ContractEventName() string {
	return FloorMarketLoanRequestedEventName
}

// UnpackLoanRequestedEvent is the Go binding that unpacks the event data emitted
// by contract.
//
// Solidity: event LoanRequested(uint256 indexed requestId, address indexed borrower, uint256 collateral, uint256 strike, uint64 expiry, uint256 principal, uint256 maxPremium)
func (floorMarket *FloorMarket) UnpackLoanRequestedEvent(log *types.Log) (*FloorMarketLoanRequested, error) {
	event := "LoanRequested"
	if len(log.Topics) == 0 || log.Topics[0] != floorMarket.abi.Events[event].ID {
		return nil, errors.New("event signature mismatch")
	}
	out := new(FloorMarketLoanRequested)
	if len(log.Data) > 0 {
		if err := floorMarket.abi.UnpackIntoInterface(out, event, log.Data); err != nil {
			return nil, err
		}
	}
	var indexed abi.Arguments
	for _, arg := range floorMarket.abi.Events[event].Inputs {
		if arg.Indexed {
			indexed = append(indexed, arg)
		}
	}
	if err := abi.ParseTopics(out, indexed, log.Topics[1:]); err != nil {
		return nil, err
	}
	out.Raw = log
	return out, nil
}

// HedgeAttestorMetaData contains all meta data concerning the HedgeAttestor contract.
var HedgeAttestorMetaData = bind.MetaData{
	ABI: "[{\"inputs\":[{\"internalType\":\"address\",\"name\":\"owner_\",\"type\":\"address\"},{\"internalType\":\"address[]\",\"name\":\"initialSigners\",\"type\":\"address[]\"},{\"internalType\":\"uint256\",\"name\":\"initialThreshold\",\"type\":\"uint256\"}],\"stateMutability\":\"nonpayable\",\"type\":\"constructor\"},{\"inputs\":[{\"components\":[{\"internalType\":\"address\",\"name\":\"market\",\"type\":\"address\"},{\"internalType\":\"uint256\",\"name\":\"requestId\",\"type\":\"uint256\"},{\"internalType\":\"bytes32\",\"name\":\"venue\",\"type\":\"bytes32\"},{\"internalType\":\"bytes32\",\"name\":\"underlying\",\"type\":\"bytes32\"},{\"internalType\":\"uint256\",\"name\":\"strike\",\"type\":\"uint256\"},{\"internalType\":\"uint64\",\"name\":\"expiry\",\"type\":\"uint64\"},{\"internalType\":\"uint256\",\"name\":\"quantity\",\"type\":\"uint256\"},{\"internalType\":\"uint256\",\"name\":\"premium\",\"type\":\"uint256\"},{\"internalType\":\"bytes32\",\"name\":\"venueRef\",\"type\":\"bytes32\"},{\"internalType\":\"bytes32\",\"name\":\"executionId\",\"type\":\"bytes32\"},{\"internalType\":\"uint64\",\"name\":\"validUntil\",\"type\":\"uint64\"},{\"internalType\":\"uint256\",\"name\":\"signerSetEpoch\",\"type\":\"uint256\"}],\"internalType\":\"structIHedgeAttestor.Fill\",\"name\":\"fill\",\"type\":\"tuple\"}],\"name\":\"fillDigest\",\"outputs\":[{\"internalType\":\"bytes32\",\"name\":\"\",\"type\":\"bytes32\"}],\"stateMutability\":\"view\",\"type\":\"function\"},{\"inputs\":[{\"internalType\":\"address\",\"name\":\"account\",\"type\":\"address\"}],\"name\":\"isSigner\",\"outputs\":[{\"internalType\":\"bool\",\"name\":\"allowed\",\"type\":\"bool\"}],\"stateMutability\":\"view\",\"type\":\"function\"},{\"inputs\":[{\"components\":[{\"internalType\":\"address\",\"name\":\"market\",\"type\":\"address\"},{\"internalType\":\"uint256\",\"name\":\"loanId\",\"type\":\"uint256\"},{\"internalType\":\"uint256\",\"name\":\"settlementPrice\",\"type\":\"uint256\"},{\"internalType\":\"uint64\",\"name\":\"settledAt\",\"type\":\"uint64\"},{\"internalType\":\"uint64\",\"name\":\"validUntil\",\"type\":\"uint64\"},{\"internalType\":\"uint256\",\"name\":\"signerSetEpoch\",\"type\":\"uint256\"}],\"internalType\":\"structIHedgeAttestor.Settlement\",\"name\":\"settlement\",\"type\":\"tuple\"}],\"name\":\"settlementDigest\",\"outputs\":[{\"internalType\":\"bytes32\",\"name\":\"\",\"type\":\"bytes32\"}],\"stateMutability\":\"view\",\"type\":\"function\"},{\"inputs\":[],\"name\":\"signerSetEpoch\",\"outputs\":[{\"internalType\":\"uint256\",\"name\":\"\",\"type\":\"uint256\"}],\"stateMutability\":\"view\",\"type\":\"function\"},{\"inputs\":[],\"name\":\"threshold\",\"outputs\":[{\"internalType\":\"uint256\",\"name\":\"\",\"type\":\"uint256\"}],\"stateMutability\":\"view\",\"type\":\"function\"}]",
	ID:  "02535dbf9c419c61c2b47db6cff2ee5453",
}

// HedgeAttestor is an auto generated Go binding around an Ethereum contract.
type HedgeAttestor struct {
	abi abi.ABI
}

// NewHedgeAttestor creates a new instance of HedgeAttestor.
func NewHedgeAttestor() *HedgeAttestor {
	parsed, err := HedgeAttestorMetaData.ParseABI()
	if err != nil {
		panic(errors.New("invalid ABI: " + err.Error()))
	}
	return &HedgeAttestor{abi: *parsed}
}

// Instance creates a wrapper for a deployed contract instance at the given address.
// Use this to create the instance object passed to abigen v2 library functions Call, Transact, etc.
func (c *HedgeAttestor) Instance(backend bind.ContractBackend, addr common.Address) *bind.BoundContract {
	return bind.NewBoundContract(addr, c.abi, backend, backend, backend)
}

// PackConstructor is the Go binding used to pack the parameters required for
// contract deployment.
//
// Solidity: constructor(address owner_, address[] initialSigners, uint256 initialThreshold) returns()
func (hedgeAttestor *HedgeAttestor) PackConstructor(owner_ common.Address, initialSigners []common.Address, initialThreshold *big.Int) []byte {
	enc, err := hedgeAttestor.abi.Pack("", owner_, initialSigners, initialThreshold)
	if err != nil {
		panic(err)
	}
	return enc
}

// PackFillDigest is the Go binding used to pack the parameters required for calling
// the contract method with ID 0xe20e1288.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function fillDigest((address,uint256,bytes32,bytes32,uint256,uint64,uint256,uint256,bytes32,bytes32,uint64,uint256) fill) view returns(bytes32)
func (hedgeAttestor *HedgeAttestor) PackFillDigest(fill IHedgeAttestorFill) []byte {
	enc, err := hedgeAttestor.abi.Pack("fillDigest", fill)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackFillDigest is the Go binding used to pack the parameters required for calling
// the contract method with ID 0xe20e1288.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function fillDigest((address,uint256,bytes32,bytes32,uint256,uint64,uint256,uint256,bytes32,bytes32,uint64,uint256) fill) view returns(bytes32)
func (hedgeAttestor *HedgeAttestor) TryPackFillDigest(fill IHedgeAttestorFill) ([]byte, error) {
	return hedgeAttestor.abi.Pack("fillDigest", fill)
}

// UnpackFillDigest is the Go binding that unpacks the parameters returned
// from invoking the contract method with ID 0xe20e1288.
//
// Solidity: function fillDigest((address,uint256,bytes32,bytes32,uint256,uint64,uint256,uint256,bytes32,bytes32,uint64,uint256) fill) view returns(bytes32)
func (hedgeAttestor *HedgeAttestor) UnpackFillDigest(data []byte) ([32]byte, error) {
	out, err := hedgeAttestor.abi.Unpack("fillDigest", data)
	if err != nil {
		return *new([32]byte), err
	}
	out0 := *abi.ConvertType(out[0], new([32]byte)).(*[32]byte)
	return out0, nil
}

// PackIsSigner is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x7df73e27.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function isSigner(address account) view returns(bool allowed)
func (hedgeAttestor *HedgeAttestor) PackIsSigner(account common.Address) []byte {
	enc, err := hedgeAttestor.abi.Pack("isSigner", account)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackIsSigner is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x7df73e27.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function isSigner(address account) view returns(bool allowed)
func (hedgeAttestor *HedgeAttestor) TryPackIsSigner(account common.Address) ([]byte, error) {
	return hedgeAttestor.abi.Pack("isSigner", account)
}

// UnpackIsSigner is the Go binding that unpacks the parameters returned
// from invoking the contract method with ID 0x7df73e27.
//
// Solidity: function isSigner(address account) view returns(bool allowed)
func (hedgeAttestor *HedgeAttestor) UnpackIsSigner(data []byte) (bool, error) {
	out, err := hedgeAttestor.abi.Unpack("isSigner", data)
	if err != nil {
		return *new(bool), err
	}
	out0 := *abi.ConvertType(out[0], new(bool)).(*bool)
	return out0, nil
}

// PackSettlementDigest is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x3e9e9e40.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function settlementDigest((address,uint256,uint256,uint64,uint64,uint256) settlement) view returns(bytes32)
func (hedgeAttestor *HedgeAttestor) PackSettlementDigest(settlement IHedgeAttestorSettlement) []byte {
	enc, err := hedgeAttestor.abi.Pack("settlementDigest", settlement)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackSettlementDigest is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x3e9e9e40.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function settlementDigest((address,uint256,uint256,uint64,uint64,uint256) settlement) view returns(bytes32)
func (hedgeAttestor *HedgeAttestor) TryPackSettlementDigest(settlement IHedgeAttestorSettlement) ([]byte, error) {
	return hedgeAttestor.abi.Pack("settlementDigest", settlement)
}

// UnpackSettlementDigest is the Go binding that unpacks the parameters returned
// from invoking the contract method with ID 0x3e9e9e40.
//
// Solidity: function settlementDigest((address,uint256,uint256,uint64,uint64,uint256) settlement) view returns(bytes32)
func (hedgeAttestor *HedgeAttestor) UnpackSettlementDigest(data []byte) ([32]byte, error) {
	out, err := hedgeAttestor.abi.Unpack("settlementDigest", data)
	if err != nil {
		return *new([32]byte), err
	}
	out0 := *abi.ConvertType(out[0], new([32]byte)).(*[32]byte)
	return out0, nil
}

// PackSignerSetEpoch is the Go binding used to pack the parameters required for calling
// the contract method with ID 0xb7508a38.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function signerSetEpoch() view returns(uint256)
func (hedgeAttestor *HedgeAttestor) PackSignerSetEpoch() []byte {
	enc, err := hedgeAttestor.abi.Pack("signerSetEpoch")
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackSignerSetEpoch is the Go binding used to pack the parameters required for calling
// the contract method with ID 0xb7508a38.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function signerSetEpoch() view returns(uint256)
func (hedgeAttestor *HedgeAttestor) TryPackSignerSetEpoch() ([]byte, error) {
	return hedgeAttestor.abi.Pack("signerSetEpoch")
}

// UnpackSignerSetEpoch is the Go binding that unpacks the parameters returned
// from invoking the contract method with ID 0xb7508a38.
//
// Solidity: function signerSetEpoch() view returns(uint256)
func (hedgeAttestor *HedgeAttestor) UnpackSignerSetEpoch(data []byte) (*big.Int, error) {
	out, err := hedgeAttestor.abi.Unpack("signerSetEpoch", data)
	if err != nil {
		return new(big.Int), err
	}
	out0 := abi.ConvertType(out[0], new(big.Int)).(*big.Int)
	return out0, nil
}

// PackThreshold is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x42cde4e8.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function threshold() view returns(uint256)
func (hedgeAttestor *HedgeAttestor) PackThreshold() []byte {
	enc, err := hedgeAttestor.abi.Pack("threshold")
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackThreshold is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x42cde4e8.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function threshold() view returns(uint256)
func (hedgeAttestor *HedgeAttestor) TryPackThreshold() ([]byte, error) {
	return hedgeAttestor.abi.Pack("threshold")
}

// UnpackThreshold is the Go binding that unpacks the parameters returned
// from invoking the contract method with ID 0x42cde4e8.
//
// Solidity: function threshold() view returns(uint256)
func (hedgeAttestor *HedgeAttestor) UnpackThreshold(data []byte) (*big.Int, error) {
	out, err := hedgeAttestor.abi.Unpack("threshold", data)
	if err != nil {
		return new(big.Int), err
	}
	out0 := abi.ConvertType(out[0], new(big.Int)).(*big.Int)
	return out0, nil
}

// IERC20MetaData contains all meta data concerning the IERC20 contract.
var IERC20MetaData = bind.MetaData{
	ABI: "[{\"inputs\":[{\"internalType\":\"address\",\"name\":\"owner\",\"type\":\"address\"},{\"internalType\":\"address\",\"name\":\"spender\",\"type\":\"address\"}],\"name\":\"allowance\",\"outputs\":[{\"internalType\":\"uint256\",\"name\":\"\",\"type\":\"uint256\"}],\"stateMutability\":\"view\",\"type\":\"function\"},{\"inputs\":[{\"internalType\":\"address\",\"name\":\"spender\",\"type\":\"address\"},{\"internalType\":\"uint256\",\"name\":\"value\",\"type\":\"uint256\"}],\"name\":\"approve\",\"outputs\":[{\"internalType\":\"bool\",\"name\":\"\",\"type\":\"bool\"}],\"stateMutability\":\"nonpayable\",\"type\":\"function\"},{\"inputs\":[{\"internalType\":\"address\",\"name\":\"account\",\"type\":\"address\"}],\"name\":\"balanceOf\",\"outputs\":[{\"internalType\":\"uint256\",\"name\":\"\",\"type\":\"uint256\"}],\"stateMutability\":\"view\",\"type\":\"function\"}]",
	ID:  "62686fac176769bc8898358438a63291a7",
}

// IERC20 is an auto generated Go binding around an Ethereum contract.
type IERC20 struct {
	abi abi.ABI
}

// NewIERC20 creates a new instance of IERC20.
func NewIERC20() *IERC20 {
	parsed, err := IERC20MetaData.ParseABI()
	if err != nil {
		panic(errors.New("invalid ABI: " + err.Error()))
	}
	return &IERC20{abi: *parsed}
}

// Instance creates a wrapper for a deployed contract instance at the given address.
// Use this to create the instance object passed to abigen v2 library functions Call, Transact, etc.
func (c *IERC20) Instance(backend bind.ContractBackend, addr common.Address) *bind.BoundContract {
	return bind.NewBoundContract(addr, c.abi, backend, backend, backend)
}

// PackAllowance is the Go binding used to pack the parameters required for calling
// the contract method with ID 0xdd62ed3e.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function allowance(address owner, address spender) view returns(uint256)
func (iERC20 *IERC20) PackAllowance(owner common.Address, spender common.Address) []byte {
	enc, err := iERC20.abi.Pack("allowance", owner, spender)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackAllowance is the Go binding used to pack the parameters required for calling
// the contract method with ID 0xdd62ed3e.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function allowance(address owner, address spender) view returns(uint256)
func (iERC20 *IERC20) TryPackAllowance(owner common.Address, spender common.Address) ([]byte, error) {
	return iERC20.abi.Pack("allowance", owner, spender)
}

// UnpackAllowance is the Go binding that unpacks the parameters returned
// from invoking the contract method with ID 0xdd62ed3e.
//
// Solidity: function allowance(address owner, address spender) view returns(uint256)
func (iERC20 *IERC20) UnpackAllowance(data []byte) (*big.Int, error) {
	out, err := iERC20.abi.Unpack("allowance", data)
	if err != nil {
		return new(big.Int), err
	}
	out0 := abi.ConvertType(out[0], new(big.Int)).(*big.Int)
	return out0, nil
}

// PackApprove is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x095ea7b3.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function approve(address spender, uint256 value) returns(bool)
func (iERC20 *IERC20) PackApprove(spender common.Address, value *big.Int) []byte {
	enc, err := iERC20.abi.Pack("approve", spender, value)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackApprove is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x095ea7b3.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function approve(address spender, uint256 value) returns(bool)
func (iERC20 *IERC20) TryPackApprove(spender common.Address, value *big.Int) ([]byte, error) {
	return iERC20.abi.Pack("approve", spender, value)
}

// UnpackApprove is the Go binding that unpacks the parameters returned
// from invoking the contract method with ID 0x095ea7b3.
//
// Solidity: function approve(address spender, uint256 value) returns(bool)
func (iERC20 *IERC20) UnpackApprove(data []byte) (bool, error) {
	out, err := iERC20.abi.Unpack("approve", data)
	if err != nil {
		return *new(bool), err
	}
	out0 := *abi.ConvertType(out[0], new(bool)).(*bool)
	return out0, nil
}

// PackBalanceOf is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x70a08231.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function balanceOf(address account) view returns(uint256)
func (iERC20 *IERC20) PackBalanceOf(account common.Address) []byte {
	enc, err := iERC20.abi.Pack("balanceOf", account)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackBalanceOf is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x70a08231.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function balanceOf(address account) view returns(uint256)
func (iERC20 *IERC20) TryPackBalanceOf(account common.Address) ([]byte, error) {
	return iERC20.abi.Pack("balanceOf", account)
}

// UnpackBalanceOf is the Go binding that unpacks the parameters returned
// from invoking the contract method with ID 0x70a08231.
//
// Solidity: function balanceOf(address account) view returns(uint256)
func (iERC20 *IERC20) UnpackBalanceOf(data []byte) (*big.Int, error) {
	out, err := iERC20.abi.Unpack("balanceOf", data)
	if err != nil {
		return new(big.Int), err
	}
	out0 := abi.ConvertType(out[0], new(big.Int)).(*big.Int)
	return out0, nil
}

// RelayedViewMetaData contains all meta data concerning the RelayedView contract.
var RelayedViewMetaData = bind.MetaData{
	ABI: "[{\"inputs\":[{\"internalType\":\"address\",\"name\":\"owner_\",\"type\":\"address\"}],\"stateMutability\":\"nonpayable\",\"type\":\"constructor\"},{\"inputs\":[{\"internalType\":\"address\",\"name\":\"relayer\",\"type\":\"address\"}],\"name\":\"isRelayer\",\"outputs\":[{\"internalType\":\"bool\",\"name\":\"allowed\",\"type\":\"bool\"}],\"stateMutability\":\"view\",\"type\":\"function\"},{\"inputs\":[{\"internalType\":\"bytes32\",\"name\":\"underlying\",\"type\":\"bytes32\"}],\"name\":\"mark\",\"outputs\":[{\"components\":[{\"internalType\":\"uint256\",\"name\":\"price\",\"type\":\"uint256\"},{\"internalType\":\"uint64\",\"name\":\"coreBlock\",\"type\":\"uint64\"},{\"internalType\":\"uint64\",\"name\":\"coreTimestamp\",\"type\":\"uint64\"}],\"internalType\":\"structIMarketView.Mark\",\"name\":\"observation\",\"type\":\"tuple\"}],\"stateMutability\":\"view\",\"type\":\"function\"},{\"inputs\":[{\"internalType\":\"bytes32\",\"name\":\"underlying\",\"type\":\"bytes32\"},{\"internalType\":\"uint256\",\"name\":\"price\",\"type\":\"uint256\"},{\"internalType\":\"uint64\",\"name\":\"coreBlock\",\"type\":\"uint64\"},{\"internalType\":\"uint64\",\"name\":\"coreTimestamp\",\"type\":\"uint64\"}],\"name\":\"postMark\",\"outputs\":[],\"stateMutability\":\"nonpayable\",\"type\":\"function\"},{\"inputs\":[{\"internalType\":\"address\",\"name\":\"relayer\",\"type\":\"address\"},{\"internalType\":\"bool\",\"name\":\"allowed\",\"type\":\"bool\"}],\"name\":\"setRelayer\",\"outputs\":[],\"stateMutability\":\"nonpayable\",\"type\":\"function\"},{\"anonymous\":false,\"inputs\":[{\"indexed\":true,\"internalType\":\"bytes32\",\"name\":\"underlying\",\"type\":\"bytes32\"},{\"indexed\":false,\"internalType\":\"uint256\",\"name\":\"price\",\"type\":\"uint256\"},{\"indexed\":false,\"internalType\":\"uint64\",\"name\":\"coreBlock\",\"type\":\"uint64\"},{\"indexed\":false,\"internalType\":\"uint64\",\"name\":\"coreTimestamp\",\"type\":\"uint64\"},{\"indexed\":true,\"internalType\":\"address\",\"name\":\"relayer\",\"type\":\"address\"}],\"name\":\"RelayedMarkPosted\",\"type\":\"event\"}]",
	ID:  "d6245c90bf81d0515226713f1acb4ed964",
}

// RelayedView is an auto generated Go binding around an Ethereum contract.
type RelayedView struct {
	abi abi.ABI
}

// NewRelayedView creates a new instance of RelayedView.
func NewRelayedView() *RelayedView {
	parsed, err := RelayedViewMetaData.ParseABI()
	if err != nil {
		panic(errors.New("invalid ABI: " + err.Error()))
	}
	return &RelayedView{abi: *parsed}
}

// Instance creates a wrapper for a deployed contract instance at the given address.
// Use this to create the instance object passed to abigen v2 library functions Call, Transact, etc.
func (c *RelayedView) Instance(backend bind.ContractBackend, addr common.Address) *bind.BoundContract {
	return bind.NewBoundContract(addr, c.abi, backend, backend, backend)
}

// PackConstructor is the Go binding used to pack the parameters required for
// contract deployment.
//
// Solidity: constructor(address owner_) returns()
func (relayedView *RelayedView) PackConstructor(owner_ common.Address) []byte {
	enc, err := relayedView.abi.Pack("", owner_)
	if err != nil {
		panic(err)
	}
	return enc
}

// PackIsRelayer is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x541d5548.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function isRelayer(address relayer) view returns(bool allowed)
func (relayedView *RelayedView) PackIsRelayer(relayer common.Address) []byte {
	enc, err := relayedView.abi.Pack("isRelayer", relayer)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackIsRelayer is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x541d5548.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function isRelayer(address relayer) view returns(bool allowed)
func (relayedView *RelayedView) TryPackIsRelayer(relayer common.Address) ([]byte, error) {
	return relayedView.abi.Pack("isRelayer", relayer)
}

// UnpackIsRelayer is the Go binding that unpacks the parameters returned
// from invoking the contract method with ID 0x541d5548.
//
// Solidity: function isRelayer(address relayer) view returns(bool allowed)
func (relayedView *RelayedView) UnpackIsRelayer(data []byte) (bool, error) {
	out, err := relayedView.abi.Unpack("isRelayer", data)
	if err != nil {
		return *new(bool), err
	}
	out0 := *abi.ConvertType(out[0], new(bool)).(*bool)
	return out0, nil
}

// PackMark is the Go binding used to pack the parameters required for calling
// the contract method with ID 0xee02438e.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function mark(bytes32 underlying) view returns((uint256,uint64,uint64) observation)
func (relayedView *RelayedView) PackMark(underlying [32]byte) []byte {
	enc, err := relayedView.abi.Pack("mark", underlying)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackMark is the Go binding used to pack the parameters required for calling
// the contract method with ID 0xee02438e.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function mark(bytes32 underlying) view returns((uint256,uint64,uint64) observation)
func (relayedView *RelayedView) TryPackMark(underlying [32]byte) ([]byte, error) {
	return relayedView.abi.Pack("mark", underlying)
}

// UnpackMark is the Go binding that unpacks the parameters returned
// from invoking the contract method with ID 0xee02438e.
//
// Solidity: function mark(bytes32 underlying) view returns((uint256,uint64,uint64) observation)
func (relayedView *RelayedView) UnpackMark(data []byte) (IMarketViewMark, error) {
	out, err := relayedView.abi.Unpack("mark", data)
	if err != nil {
		return *new(IMarketViewMark), err
	}
	out0 := *abi.ConvertType(out[0], new(IMarketViewMark)).(*IMarketViewMark)
	return out0, nil
}

// PackPostMark is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x9c85a56c.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function postMark(bytes32 underlying, uint256 price, uint64 coreBlock, uint64 coreTimestamp) returns()
func (relayedView *RelayedView) PackPostMark(underlying [32]byte, price *big.Int, coreBlock uint64, coreTimestamp uint64) []byte {
	enc, err := relayedView.abi.Pack("postMark", underlying, price, coreBlock, coreTimestamp)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackPostMark is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x9c85a56c.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function postMark(bytes32 underlying, uint256 price, uint64 coreBlock, uint64 coreTimestamp) returns()
func (relayedView *RelayedView) TryPackPostMark(underlying [32]byte, price *big.Int, coreBlock uint64, coreTimestamp uint64) ([]byte, error) {
	return relayedView.abi.Pack("postMark", underlying, price, coreBlock, coreTimestamp)
}

// PackSetRelayer is the Go binding used to pack the parameters required for calling
// the contract method with ID 0xecd8dc3a.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function setRelayer(address relayer, bool allowed) returns()
func (relayedView *RelayedView) PackSetRelayer(relayer common.Address, allowed bool) []byte {
	enc, err := relayedView.abi.Pack("setRelayer", relayer, allowed)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackSetRelayer is the Go binding used to pack the parameters required for calling
// the contract method with ID 0xecd8dc3a.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function setRelayer(address relayer, bool allowed) returns()
func (relayedView *RelayedView) TryPackSetRelayer(relayer common.Address, allowed bool) ([]byte, error) {
	return relayedView.abi.Pack("setRelayer", relayer, allowed)
}

// RelayedViewRelayedMarkPosted represents a RelayedMarkPosted event raised by the RelayedView contract.
type RelayedViewRelayedMarkPosted struct {
	Underlying    [32]byte
	Price         *big.Int
	CoreBlock     uint64
	CoreTimestamp uint64
	Relayer       common.Address
	Raw           *types.Log // Blockchain specific contextual infos
}

const RelayedViewRelayedMarkPostedEventName = "RelayedMarkPosted"

// ContractEventName returns the user-defined event name.
func (RelayedViewRelayedMarkPosted) ContractEventName() string {
	return RelayedViewRelayedMarkPostedEventName
}

// UnpackRelayedMarkPostedEvent is the Go binding that unpacks the event data emitted
// by contract.
//
// Solidity: event RelayedMarkPosted(bytes32 indexed underlying, uint256 price, uint64 coreBlock, uint64 coreTimestamp, address indexed relayer)
func (relayedView *RelayedView) UnpackRelayedMarkPostedEvent(log *types.Log) (*RelayedViewRelayedMarkPosted, error) {
	event := "RelayedMarkPosted"
	if len(log.Topics) == 0 || log.Topics[0] != relayedView.abi.Events[event].ID {
		return nil, errors.New("event signature mismatch")
	}
	out := new(RelayedViewRelayedMarkPosted)
	if len(log.Data) > 0 {
		if err := relayedView.abi.UnpackIntoInterface(out, event, log.Data); err != nil {
			return nil, err
		}
	}
	var indexed abi.Arguments
	for _, arg := range relayedView.abi.Events[event].Inputs {
		if arg.Indexed {
			indexed = append(indexed, arg)
		}
	}
	if err := abi.ParseTopics(out, indexed, log.Topics[1:]); err != nil {
		return nil, err
	}
	out.Raw = log
	return out, nil
}
