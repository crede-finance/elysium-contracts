// SPDX-License-Identifier: BUSL-1.1
pragma solidity 0.8.39;

import {FloorMarket} from "../../src/FloorMarket.sol";
import {FloorVault} from "../../src/FloorVault.sol";
import {IFloorMarket} from "../../src/interfaces/IFloorMarket.sol";
import {IFloorVault} from "../../src/interfaces/IFloorVault.sol";
import {IHedgeAttestor} from "../../src/interfaces/IHedgeAttestor.sol";
import {IMarketView} from "../../src/interfaces/IMarketView.sol";
import {IRelayedView} from "../../src/interfaces/IRelayedView.sol";
import {MockUSDC} from "../../src/mocks/MockUSDC.sol";
import {PrecompileView} from "../../src/views/PrecompileView.sol";
import {FloorFixture} from "../helpers/FloorFixture.sol";
import {FloorDeployment} from "../invariant/FloorHandler.sol";
import {Ownable} from "@openzeppelin/contracts/access/Ownable.sol";
import {ERC20} from "@openzeppelin/contracts/token/ERC20/ERC20.sol";
import {ERC4626} from "@openzeppelin/contracts/token/ERC20/extensions/ERC4626.sol";
import {Arrays} from "@openzeppelin/contracts/utils/Arrays.sol";
import {ECDSA} from "@openzeppelin/contracts/utils/cryptography/ECDSA.sol";

contract TransferFeeToken is ERC20 {
    enum Fee {
        None,
        Recipient,
        Sender
    }

    Fee private _fee;

    constructor() ERC20("Fee Test Token", "FEE") {
        _mint(msg.sender, 10_000e18);
    }

    function setFee(Fee fee) external {
        _fee = fee;
    }

    function _update(address from, address to, uint256 amount) internal override {
        bool chargeFee = _fee != Fee.None && from != address(0) && to != address(0) && amount > 0;
        if (chargeFee && _fee == Fee.Recipient) {
            amount -= 1;
        }
        super._update(from, to, amount);
        if (chargeFee) super._update(from, address(0), 1);
    }
}

contract FloorComponentsTest is FloorFixture {
    FloorDeployment internal d;

    function setUp() public {
        vm.warp(10_000);
        d = deployFloor();
    }

    /// I6: both ERC-4626 exit methods leave a pending borrower's cash reserved.
    function test_vaultExitLimitsLeaveReservationIntact() public {
        MockUSDC token = MockUSDC(address(d.market.usdc()));
        token.mint(address(this), 10_000 * UNIT);
        token.approve(address(d.vault), type(uint256).max);
        uint256 shares = d.vault.deposit(10_000 * UNIT, address(this));
        assertGt(shares, 10_000 * UNIT);

        vm.prank(address(d.market));
        d.vault.reserve(6000 * UNIT);
        assertEq(d.vault.maxWithdraw(address(this)), 4000 * UNIT);
        uint256 maxRedeem = d.vault.maxRedeem(address(this));
        assertEq(d.vault.previewRedeem(maxRedeem), 4000 * UNIT);
        assertEq(maxRedeem, d.vault.previewWithdraw(4000 * UNIT));
        vm.expectPartialRevert(ERC4626.ERC4626ExceededMaxRedeem.selector);
        d.vault.redeem(maxRedeem + 1, address(this), address(this));
        vm.expectPartialRevert(ERC4626.ERC4626ExceededMaxWithdraw.selector);
        d.vault.withdraw(4000 * UNIT + 1, address(this), address(this));
        d.vault.withdraw(4000 * UNIT, address(this), address(this));
        assertEq(d.vault.available(), 0);
        assertEq(d.vault.idle(), d.vault.reserved());
        assertEq(d.vault.maxRedeem(address(this)), 0);
    }

    function test_vaultRejectsZeroAssetRedemptionAndSelfMarket() public {
        MockUSDC token = MockUSDC(address(d.market.usdc()));
        FloorVault vault = new FloorVault(address(this), token, 1000 * UNIT);
        vm.expectPartialRevert(IFloorVault.InvalidMarket.selector);
        vault.setMarket(address(vault));
        token.mint(address(this), UNIT);
        token.approve(address(vault), UNIT);
        uint256 shares = vault.deposit(UNIT, address(this));
        vm.expectRevert(abi.encodeWithSelector(IFloorVault.RedeemRoundsToZeroAssets.selector, 999));
        vault.redeem(999, address(this), address(this));
        assertEq(vault.balanceOf(address(this)), shares);
    }

    function test_marketRejectsFeeOnTransferCollateralAndRollsBackReservation() public {
        TransferFeeToken stock = new TransferFeeToken();
        MockUSDC token = MockUSDC(address(d.market.usdc()));
        FloorVault vault = new FloorVault(address(this), token, 100_000 * UNIT);
        FloorMarket market = new FloorMarket(
            address(this),
            d.guardian,
            d.market.hedgeTreasury(),
            stock,
            TICKER,
            vault,
            d.attestor,
            d.relayedView,
            defaultParams()
        );
        vault.setMarket(address(market));
        token.mint(address(this), 10_000 * UNIT);
        token.approve(address(vault), 10_000 * UNIT);
        vault.deposit(10_000 * UNIT, address(this));
        vm.prank(d.relayer);
        d.relayedView.postMark(TICKER, 100e18, 1, uint64(vm.getBlockTimestamp()));

        stock.approve(address(market), 100e18);
        stock.setFee(TransferFeeToken.Fee.Recipient);
        vm.expectRevert(abi.encodeWithSelector(IFloorMarket.TransferAmountMismatch.selector, 100e18, 100e18 - 1));
        market.requestLoan(100e18, 90e18, uint64(vm.getBlockTimestamp() + 7 days), 8000 * UNIT, 125 * UNIT);
        assertEq(market.nextRequestId(), 1);
        assertEq(stock.balanceOf(address(market)), 0);
        assertEq(vault.reserved(), 0);
    }

    function test_vaultOwnershipRequiresAcceptance() public {
        FloorVault vault = FloorVault(address(d.vault));
        address successor = makeAddr("successor");
        vault.transferOwnership(successor);
        assertEq(vault.owner(), address(this));
        assertEq(vault.pendingOwner(), successor);
        vm.prank(successor);
        vm.expectPartialRevert(Ownable.OwnableUnauthorizedAccount.selector);
        vault.setSupplyCap(0);
        vm.prank(successor);
        vault.acceptOwnership();
        assertEq(vault.owner(), successor);
        assertEq(vault.pendingOwner(), address(0));
    }

    function test_relayOrderingAndStub() public {
        vm.expectRevert(abi.encodeWithSelector(IMarketView.NoMark.selector, TICKER));
        d.relayedView.mark(TICKER);
        vm.prank(d.relayer);
        vm.expectPartialRevert(IRelayedView.MarkFromFuture.selector);
        d.relayedView.postMark(TICKER, 100e18, 1, 10_001);
        vm.prank(d.relayer);
        d.relayedView.postMark(TICKER, 100e18, 1, 10_000);
        vm.prank(d.relayer);
        vm.expectPartialRevert(IRelayedView.MarkNotNewer.selector);
        d.relayedView.postMark(TICKER, 101e18, 2, 10_000);
        assertEq(d.relayedView.mark(TICKER).price, 100e18);

        PrecompileView stub = new PrecompileView();
        vm.expectRevert(IMarketView.NotAvailable.selector);
        stub.mark(TICKER);
    }

    function test_vaultCallerAndAccountingLimits() public {
        IFloorVault vault = d.vault;
        address market = address(d.market);
        MockUSDC token = MockUSDC(address(d.market.usdc()));
        address outsider = makeAddr("outsider");
        FloorVault unbound = new FloorVault(address(this), token, 100_000 * UNIT);

        vm.expectRevert(IFloorVault.MarketAlreadySet.selector);
        vault.setMarket(outsider);
        vm.expectRevert(IFloorVault.ZeroAddress.selector);
        unbound.setMarket(address(0));
        vm.expectRevert(IFloorVault.ZeroAddress.selector);
        new FloorVault(address(this), ERC20(address(0)), 0);
        vm.expectPartialRevert(Ownable.OwnableUnauthorizedAccount.selector);
        vm.prank(outsider);
        vault.setSupplyCap(0);

        vm.expectPartialRevert(IFloorVault.NotMarket.selector);
        vault.reserve(1);
        vm.expectRevert(abi.encodeWithSelector(IFloorVault.InsufficientIdle.selector, 1, 0));
        vm.prank(market);
        vault.reserve(1);
        vm.expectRevert(abi.encodeWithSelector(IFloorVault.ReservationExceeded.selector, 1, 0));
        vm.prank(market);
        vault.release(1);
        vm.expectPartialRevert(IFloorVault.OutstandingExceeded.selector);
        vm.prank(market);
        vault.onRepaid(1, 0);
        vm.expectPartialRevert(IFloorVault.NoLoss.selector);
        vm.prank(market);
        vault.onLoss(1, 1);
        vm.expectPartialRevert(IFloorVault.PremiumNotBelowPrincipal.selector);
        vm.prank(market);
        vault.disburse(outsider, market, 1, 1);
    }

    function test_supplyCapLimitsMintAndDepositButLeavesExitsOpen() public {
        IFloorVault vault = d.vault;
        MockUSDC token = MockUSDC(address(d.market.usdc()));
        token.mint(address(this), 100 * UNIT);
        token.approve(address(vault), type(uint256).max);
        vault.setSupplyCap(50 * UNIT);
        uint256 mintLimit = vault.maxMint(address(this));
        vm.expectPartialRevert(ERC4626.ERC4626ExceededMaxMint.selector);
        vault.mint(mintLimit + 1, address(this));
        assertEq(vault.mint(mintLimit, address(this)), 50 * UNIT);

        vault.setSupplyCap(0);
        assertEq(vault.maxMint(address(this)), 0);
        assertEq(vault.maxDeposit(address(this)), 0);
        vm.expectPartialRevert(ERC4626.ERC4626ExceededMaxDeposit.selector);
        vault.deposit(1, address(this));
        assertEq(vault.redeem(mintLimit, address(this), address(this)), 50 * UNIT);
    }

    function test_maxSupplyCapKeepsMintUsable() public {
        IFloorVault vault = d.vault;
        MockUSDC token = MockUSDC(address(d.market.usdc()));
        vault.setSupplyCap(type(uint256).max);
        uint256 initialShares = vault.previewDeposit(1);
        uint256 maxShares = type(uint256).max - initialShares;
        assertEq(vault.maxMint(address(this)), maxShares);
        assertEq(vault.maxDeposit(address(this)), maxShares / initialShares);

        token.mint(address(this), 1);
        token.approve(address(vault), 1);
        assertEq(vault.mint(initialShares, address(this)), 1);
    }

    function test_vaultRejectsZeroShareDepositAfterDirectTransfer() public {
        IFloorVault vault = d.vault;
        MockUSDC token = MockUSDC(address(d.market.usdc()));
        token.mint(address(this), 2 * UNIT);
        token.transfer(address(vault), UNIT);
        token.approve(address(vault), UNIT);

        uint256 minimum = vault.previewMint(1);
        assertEq(vault.previewDeposit(minimum - 1), 0);
        vm.expectRevert(abi.encodeWithSelector(IFloorVault.DepositRoundsToZeroShares.selector, minimum - 1));
        vault.deposit(minimum - 1, address(this));
        assertEq(token.balanceOf(address(this)), UNIT);
        assertEq(vault.idle(), UNIT);
        assertEq(vault.totalSupply(), 0);

        vault.setSupplyCap(UNIT + minimum - 1);
        assertEq(vault.maxDeposit(address(this)), 0);
        assertEq(vault.maxMint(address(this)), 0);
        vault.setSupplyCap(UNIT + minimum);
        assertEq(vault.maxDeposit(address(this)), minimum);
        assertEq(vault.deposit(0, address(this)), 0);
        assertEq(vault.deposit(minimum, address(this)), 1);
    }

    function test_vaultRejectsZeroShareDepositAfterLateRecovery() public {
        IFloorVault vault = d.vault;
        MockUSDC token = MockUSDC(address(d.market.usdc()));
        address market = address(d.market);
        token.mint(market, UNIT);
        vm.startPrank(market);
        token.approve(address(vault), UNIT);
        vault.onRepaid(0, UNIT);
        vm.stopPrank();

        token.mint(address(this), 1);
        token.approve(address(vault), 1);
        assertEq(vault.previewDeposit(1), 0);
        vm.expectRevert(abi.encodeWithSelector(IFloorVault.DepositRoundsToZeroShares.selector, 1));
        vault.deposit(1, address(this));
        assertEq(vault.idle(), UNIT);
        assertEq(token.balanceOf(address(this)), 1);
    }

    function test_vaultRejectsTransferFeeAndRollsBackAccounting() public {
        TransferFeeToken token = new TransferFeeToken();
        FloorVault vault = new FloorVault(address(this), token, 100_000e18);
        vault.setMarket(address(this));
        token.approve(address(vault), type(uint256).max);
        vault.deposit(1000e18, address(this));
        vault.reserve(500e18);

        token.setFee(TransferFeeToken.Fee.Recipient);
        vm.expectPartialRevert(IFloorVault.TransferAmountMismatch.selector);
        vault.deposit(1e18, address(this));
        vm.expectPartialRevert(IFloorVault.TransferAmountMismatch.selector);
        vault.disburse(makeAddr("borrower"), makeAddr("hedge treasury"), 500e18, 0);
        vm.expectPartialRevert(IFloorVault.TransferAmountMismatch.selector);
        vault.withdraw(500e18, address(this), address(this));
        assertEq(vault.reserved(), 500e18);
        assertEq(vault.idle(), 1000e18);
        assertEq(vault.outstandingPrincipal(), 0);
    }

    function test_vaultRejectsSenderFeeWithoutSpendingReservedCash() public {
        TransferFeeToken token = new TransferFeeToken();
        FloorVault vault = new FloorVault(address(this), token, 100_000e18);
        vault.setMarket(address(this));
        token.approve(address(vault), type(uint256).max);
        uint256 shares = vault.deposit(1000e18, address(this));
        vault.reserve(500e18);

        token.setFee(TransferFeeToken.Fee.Sender);
        uint256 available = vault.maxWithdraw(address(this));
        vm.expectRevert(abi.encodeWithSelector(IFloorVault.TransferAmountMismatch.selector, available, available + 1));
        vault.withdraw(available, address(this), address(this));
        assertEq(vault.available(), available);
        assertEq(vault.reserved(), 500e18);
        assertEq(vault.balanceOf(address(this)), shares);
    }

    function test_vaultRejectsSenderFeeWhenPullingMarketRecovery() public {
        TransferFeeToken token = new TransferFeeToken();
        FloorVault vault = new FloorVault(address(this), token, 100_000e18);
        vault.setMarket(address(this));
        token.approve(address(vault), type(uint256).max);
        token.setFee(TransferFeeToken.Fee.Sender);

        uint256 marketBalance = token.balanceOf(address(this));
        vm.expectRevert(abi.encodeWithSelector(IFloorVault.TransferAmountMismatch.selector, 1e18, 1e18 + 1));
        vault.onRepaid(0, 1e18);
        assertEq(token.balanceOf(address(this)), marketBalance);
        assertEq(vault.idle(), 0);
    }

    function test_relayerAllowlistAndZeroPrice() public {
        vm.expectPartialRevert(IRelayedView.NotRelayer.selector);
        d.relayedView.postMark(TICKER, 100e18, 1, 10_000);
        vm.expectRevert(IRelayedView.ZeroAddress.selector);
        d.relayedView.setRelayer(address(0), true);
        vm.expectRevert(IRelayedView.ZeroPrice.selector);
        vm.prank(d.relayer);
        d.relayedView.postMark(TICKER, 0, 1, 10_000);
        d.relayedView.setRelayer(d.relayer, false);
        assertFalse(d.relayedView.isRelayer(d.relayer));
        vm.expectPartialRevert(IRelayedView.NotRelayer.selector);
        vm.prank(d.relayer);
        d.relayedView.postMark(TICKER, 100e18, 1, 10_000);
    }

    function test_signerSetBoundsMembershipAndSignatureOrdering() public {
        IHedgeAttestor attestor = d.attestor;
        uint256 max = attestor.maxSigners();
        vm.expectPartialRevert(IHedgeAttestor.TooManySigners.selector);
        attestor.setSigners(new address[](max + 1), 1);
        address[] memory initialSigners = attestor.signers();
        vm.expectPartialRevert(IHedgeAttestor.InvalidThreshold.selector);
        attestor.setSigners(initialSigners, 0);
        vm.expectPartialRevert(IHedgeAttestor.InvalidThreshold.selector);
        attestor.setSigners(initialSigners, 2);
        vm.expectPartialRevert(IHedgeAttestor.InvalidThreshold.selector);
        attestor.setSigners(new address[](0), 0);

        (uint256 firstKey, uint256 secondKey) = (d.signerKeys[0], d.signerKeys[1]);
        if (vm.addr(firstKey) > vm.addr(secondKey)) (firstKey, secondKey) = (secondKey, firstKey);
        address[] memory signers = new address[](3);
        signers[0] = vm.addr(secondKey);
        signers[1] = vm.addr(firstKey);
        signers[2] = vm.addr(d.signerKeys[2]);
        vm.expectRevert(IHedgeAttestor.SignersNotAscending.selector);
        attestor.setSigners(signers, 2);
        attestor.setSigners(Arrays.sort(signers), 2);

        IHedgeAttestor.Settlement memory settlement =
            IHedgeAttestor.Settlement(address(d.market), 1, 80e18, 10_000, 10_001, attestor.signerSetEpoch());
        bytes32 digest = attestor.settlementDigest(settlement);
        vm.expectPartialRevert(IHedgeAttestor.NotEnoughSignatures.selector);
        attestor.verifySettlement(settlement, new bytes[](1));
        vm.expectPartialRevert(IHedgeAttestor.TooManySigners.selector);
        attestor.verifySettlement(settlement, new bytes[](max + 1));

        bytes[] memory signatures = new bytes[](2);
        signatures[0] = _signature(firstKey, digest);
        vm.expectPartialRevert(ECDSA.ECDSAInvalidSignatureLength.selector);
        attestor.verifySettlement(settlement, signatures);
        signatures[1] = signatures[0];
        vm.expectRevert(IHedgeAttestor.SignersNotAscending.selector);
        attestor.verifySettlement(settlement, signatures);
        signatures[1] = _signature(secondKey, digest);
        assertEq(attestor.verifySettlement(settlement, signatures), digest);
        (signatures[0], signatures[1]) = (signatures[1], signatures[0]);
        vm.expectRevert(IHedgeAttestor.SignersNotAscending.selector);
        attestor.verifySettlement(settlement, signatures);

        uint256 oldEpoch = settlement.signerSetEpoch;
        attestor.setSigners(new address[](0), 2);
        assertEq(attestor.threshold(), 2);
        assertEq(attestor.signers().length, 0);
        assertFalse(attestor.isSigner(signers[0]));
        assertFalse(attestor.isSigner(signers[1]));
        assertFalse(attestor.isSigner(signers[2]));
        assertEq(attestor.signerSetEpoch(), oldEpoch + 1);
        vm.expectPartialRevert(IHedgeAttestor.WrongSignerSetEpoch.selector);
        attestor.verifySettlement(settlement, signatures);

        settlement.signerSetEpoch = attestor.signerSetEpoch();
        digest = attestor.settlementDigest(settlement);
        signatures[0] = _signature(firstKey, digest);
        signatures[1] = _signature(secondKey, digest);
        vm.expectPartialRevert(IHedgeAttestor.NotASigner.selector);
        attestor.verifySettlement(settlement, signatures);
    }

    function test_emptySignerSetAcceptsThresholdAboveSignerLimit() public {
        d.attestor.setSigners(new address[](0), type(uint256).max);
        assertEq(d.attestor.threshold(), type(uint256).max);
        assertEq(d.attestor.signers().length, 0);
    }

    /// I3: typed signatures cannot cross chains or be interpreted as a signature for another message.
    function testFuzz_fillSignatureBindsChainAndExecution(bytes32 executionId, uint64 otherChain) public {
        vm.assume(otherChain != block.chainid);
        IHedgeAttestor.Fill memory fill = IHedgeAttestor.Fill({
            market: address(d.market),
            requestId: 1,
            venue: "SIM",
            underlying: TICKER,
            strike: 90e18,
            expiry: 20_000,
            quantity: 100e18,
            premium: 125 * UNIT,
            venueRef: bytes32(uint256(1)),
            executionId: executionId,
            validUntil: 10_001,
            signerSetEpoch: 1
        });
        bytes32 digest = d.attestor.fillDigest(fill);
        bytes[] memory signatures = new bytes[](1);
        signatures[0] = _signature(d.signerKeys[0], digest);
        assertEq(d.attestor.verifyFill(fill, signatures), digest);

        fill.executionId = ~executionId;
        vm.expectPartialRevert(IHedgeAttestor.NotASigner.selector);
        d.attestor.verifyFill(fill, signatures);
        fill.executionId = executionId;
        vm.chainId(otherChain);
        vm.expectPartialRevert(IHedgeAttestor.NotASigner.selector);
        d.attestor.verifyFill(fill, signatures);
    }

    function testFuzz_settlementBindsChainAndPriceAtThreshold(uint256 settlementPrice, uint64 otherChain, uint8 count)
        public
    {
        vm.assume(otherChain != block.chainid);
        uint256 threshold = bound(count, 2, 3);
        uint256[] memory keys = d.signerKeys;
        address[] memory signers = new address[](keys.length);
        for (uint256 i = 0; i < keys.length; ++i) {
            for (uint256 j = i; j > 0 && vm.addr(keys[j - 1]) > vm.addr(keys[j]); --j) {
                (keys[j - 1], keys[j]) = (keys[j], keys[j - 1]);
            }
        }
        for (uint256 i = 0; i < keys.length; ++i) {
            signers[i] = vm.addr(keys[i]);
        }
        d.attestor.setSigners(signers, threshold);
        IHedgeAttestor.Settlement memory settlement = IHedgeAttestor.Settlement({
            market: address(d.market),
            loanId: 1,
            settlementPrice: settlementPrice,
            settledAt: 10_000,
            validUntil: 10_001,
            signerSetEpoch: d.attestor.signerSetEpoch()
        });
        bytes32 digest = d.attestor.settlementDigest(settlement);
        bytes[] memory signatures = new bytes[](threshold);
        bytes[] memory insufficient = new bytes[](threshold - 1);
        for (uint256 i = 0; i < threshold; ++i) {
            signatures[i] = _signature(keys[i], digest);
            if (i < insufficient.length) insufficient[i] = signatures[i];
        }
        vm.expectPartialRevert(IHedgeAttestor.NotEnoughSignatures.selector);
        d.attestor.verifySettlement(settlement, insufficient);
        assertEq(d.attestor.verifySettlement(settlement, signatures), digest);

        settlement.settlementPrice = ~settlementPrice;
        vm.expectPartialRevert(IHedgeAttestor.NotASigner.selector);
        d.attestor.verifySettlement(settlement, signatures);
        settlement.settlementPrice = settlementPrice;
        vm.chainId(otherChain);
        vm.expectPartialRevert(IHedgeAttestor.NotASigner.selector);
        d.attestor.verifySettlement(settlement, signatures);
    }

    function _signature(uint256 key, bytes32 digest) private pure returns (bytes memory) {
        (uint8 v, bytes32 r, bytes32 s) = vm.sign(key, digest);
        return abi.encodePacked(r, s, v);
    }
}
