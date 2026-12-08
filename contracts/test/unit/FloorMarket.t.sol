// SPDX-License-Identifier: BUSL-1.1
pragma solidity 0.8.39;

import {FloorMarket} from "../../src/FloorMarket.sol";
import {IFloorMarket} from "../../src/interfaces/IFloorMarket.sol";
import {IFloorVault} from "../../src/interfaces/IFloorVault.sol";
import {IHedgeAttestor} from "../../src/interfaces/IHedgeAttestor.sol";
import {IMarketView} from "../../src/interfaces/IMarketView.sol";
import {FloorMath} from "../../src/libraries/FloorMath.sol";
import {MockTokenizedStock} from "../../src/mocks/MockTokenizedStock.sol";
import {MockUSDC} from "../../src/mocks/MockUSDC.sol";
import {PrecompileView} from "../../src/views/PrecompileView.sol";
import {FloorFixture} from "../helpers/FloorFixture.sol";
import {FloorDeployment} from "../invariant/FloorHandler.sol";
import {Ownable} from "@openzeppelin/contracts/access/Ownable.sol";
import {IERC20Metadata} from "@openzeppelin/contracts/token/ERC20/extensions/IERC20Metadata.sol";
import {Pausable} from "@openzeppelin/contracts/utils/Pausable.sol";
import {Vm} from "forge-std/Vm.sol";

contract FloorMarketTest is FloorFixture {
    uint256 private constant COLLATERAL = 100e18;
    uint256 private constant STRIKE = 90e18;
    uint256 private constant PRINCIPAL = 8500 * UNIT;
    uint256 private constant MAX_PREMIUM = 125 * UNIT;

    FloorDeployment private _deployment;
    IFloorMarket private _market;
    IFloorVault private _vault;
    MockUSDC private _usdc;
    MockTokenizedStock private _stock;
    address private _borrower;

    function setUp() public {
        vm.warp(10 days);
        _deployment = deployFloor();
        _market = _deployment.market;
        _vault = _deployment.vault;
        _borrower = makeAddr("borrower");
        _usdc = MockUSDC(address(_market.usdc()));
        _stock = MockTokenizedStock(address(_market.collateralToken()));
        _usdc.mint(address(this), 30_000 * UNIT);
        _usdc.approve(address(_vault), type(uint256).max);
        _usdc.approve(address(_market), type(uint256).max);
        _vault.deposit(25_000 * UNIT, address(this));

        _stock.mint(_borrower, 3 * COLLATERAL);
        vm.prank(_borrower);
        _stock.approve(address(_market), type(uint256).max);
        vm.prank(_deployment.relayer);
        _deployment.relayedView.postMark(TICKER, 100e18, 1, uint64(vm.getBlockTimestamp()));
    }

    function test_requestRejectsInvalidTermsCollateralAndCaps() public {
        uint64 expiry = _expiry();
        vm.expectRevert(IFloorMarket.ZeroAmount.selector);
        _market.requestLoan(0, STRIKE, expiry, PRINCIPAL, MAX_PREMIUM);
        vm.expectRevert(IFloorMarket.ZeroAmount.selector);
        _market.requestLoan(COLLATERAL, STRIKE, expiry, 0, MAX_PREMIUM);
        vm.expectPartialRevert(IFloorMarket.TermOutOfBounds.selector);
        _market.requestLoan(COLLATERAL, STRIKE, uint64(vm.getBlockTimestamp()), PRINCIPAL, MAX_PREMIUM);
        vm.expectPartialRevert(IFloorMarket.TermOutOfBounds.selector);
        _market.requestLoan(COLLATERAL, STRIKE, expiry + 10 days, PRINCIPAL, MAX_PREMIUM);
        vm.expectPartialRevert(IFloorMarket.StrikeOutOfBounds.selector);
        _market.requestLoan(COLLATERAL, 69e18, expiry, PRINCIPAL, MAX_PREMIUM);
        vm.expectPartialRevert(IFloorMarket.StrikeOutOfBounds.selector);
        _market.requestLoan(COLLATERAL, 96e18, expiry, PRINCIPAL, MAX_PREMIUM);
        vm.expectPartialRevert(IFloorMarket.PerLoanCapExceeded.selector);
        _market.requestLoan(COLLATERAL, STRIKE, expiry, 10_001 * UNIT, MAX_PREMIUM);
        vm.expectPartialRevert(IFloorMarket.RepaymentAboveCap.selector);
        _market.requestLoan(COLLATERAL, STRIKE, expiry, 8550 * UNIT, MAX_PREMIUM);

        _request(MAX_PREMIUM);
        IFloorMarket.Params memory p = _market.params();
        p.borrowCap = p.perLoanCap;
        _market.setParams(p);
        vm.expectPartialRevert(IFloorMarket.BorrowCapExceeded.selector);
        _market.requestLoan(COLLATERAL, STRIKE, expiry, PRINCIPAL, MAX_PREMIUM);
    }

    function test_requestRejectsStaleFutureAndUnavailableMarks() public {
        vm.warp(vm.getBlockTimestamp() + 61);
        uint64 expiry = _expiry();
        vm.expectPartialRevert(IFloorMarket.StaleMark.selector);
        _market.requestLoan(COLLATERAL, STRIKE, expiry, PRINCIPAL, MAX_PREMIUM);
        vm.mockCall(
            address(_deployment.relayedView),
            abi.encodeCall(IMarketView.mark, (TICKER)),
            abi.encode(IMarketView.Mark(100e18, 2, uint64(vm.getBlockTimestamp() + 1)))
        );
        vm.expectPartialRevert(IFloorMarket.MarkAheadOfBlock.selector);
        _market.requestLoan(COLLATERAL, STRIKE, expiry, PRINCIPAL, MAX_PREMIUM);
        vm.clearMockedCalls();

        _market.setMarketView(new PrecompileView());
        vm.expectRevert(IMarketView.NotAvailable.selector);
        _market.requestLoan(COLLATERAL, STRIKE, expiry, PRINCIPAL, MAX_PREMIUM);
    }

    function test_configurationAndPausePermissions() public {
        address outsider = makeAddr("outsider");
        vm.expectPartialRevert(IFloorMarket.NotGuardian.selector);
        vm.prank(outsider);
        _market.pause();
        vm.expectPartialRevert(Ownable.OwnableUnauthorizedAccount.selector);
        vm.prank(outsider);
        _market.setGuardian(outsider);
        vm.expectRevert(IFloorMarket.ZeroAddress.selector);
        _market.setMarketView(IMarketView(address(0)));

        IFloorMarket.Params memory p = _market.params();
        p.minTerm = 1 hours;
        p.requestTimeout = 1 hours;
        vm.expectRevert(IFloorMarket.InvalidParams.selector);
        _market.setParams(p);

        _market.proposeHedgeTreasury(outsider);
        _market.proposeHedgeTreasury(address(0));
        vm.expectPartialRevert(IFloorMarket.NotPendingHedgeTreasury.selector);
        vm.prank(outsider);
        _market.acceptHedgeTreasury();

        uint256 id = _request(MAX_PREMIUM);
        IHedgeAttestor.Fill memory fill = _fill(id);
        bytes[] memory signatures = _sign(_deployment.attestor.fillDigest(fill));
        vm.prank(_deployment.guardian);
        _market.pause();
        uint64 expiry = _expiry();
        vm.expectRevert(Pausable.EnforcedPause.selector);
        _market.requestLoan(COLLATERAL, STRIKE, expiry, PRINCIPAL, MAX_PREMIUM);
        vm.expectRevert(Pausable.EnforcedPause.selector);
        _market.fundLoan(id, fill, signatures);
        vm.expectPartialRevert(Ownable.OwnableUnauthorizedAccount.selector);
        vm.prank(_deployment.guardian);
        _market.unpause();
        _market.unpause();

        _market.setGuardian(outsider);
        vm.prank(outsider);
        _market.pause();
        assertTrue(_market.paused());
    }

    function test_fillChecksAndReplayAtFundingCutoff() public {
        uint256 id = _request(MAX_PREMIUM);
        IHedgeAttestor.Fill memory fill = _fill(id);
        fill.requestId = id + 1;
        _expectFillError(id, fill, IFloorMarket.FillMismatch.selector);
        fill = _fill(id);
        fill.quantity--;
        _expectFillError(id, fill, IFloorMarket.FillQuantityTooLow.selector);
        fill = _fill(id);
        fill.premium++;
        _expectFillError(id, fill, IFloorMarket.PremiumAboveMax.selector);
        fill = _fill(id);
        fill.executionId = bytes32(0);
        _expectFillError(id, fill, IFloorMarket.MissingExecutionId.selector);
        fill = _fill(id);
        fill.validUntil = uint64(vm.getBlockTimestamp() - 1);
        _expectFillError(id, fill, IFloorMarket.AttestationExpired.selector);

        fill = _fill(id);
        fill.quantity += 1;
        uint256 cutoff = vm.getBlockTimestamp() + _market.params().requestTimeout;
        vm.warp(cutoff);
        bytes32 digest = _deployment.attestor.fillDigest(fill);
        bytes[] memory signatures = _sign(digest);
        _market.fundLoan(id, fill, signatures);
        vm.expectRevert(abi.encodeWithSelector(IFloorMarket.FillAlreadyUsed.selector, digest));
        _market.fundLoan(id, fill, signatures);
    }

    function test_rejectOnlyCurrentSignerAndNeverFundAfterTimeout() public {
        uint256 first = _request(PRINCIPAL);
        uint256 second = _request(MAX_PREMIUM);
        IHedgeAttestor.Fill memory fill = _fill(first);
        fill.premium = PRINCIPAL;
        _expectFillError(first, fill, IFloorMarket.PremiumNotBelowPrincipal.selector);

        vm.expectPartialRevert(IFloorMarket.NotAttestorSigner.selector);
        _market.rejectRequest(first);
        address signer = vm.addr(_deployment.signerKeys[0]);
        vm.prank(signer);
        _market.rejectRequest(first);
        _expectFillError(first, _fill(first), IFloorMarket.RequestNotPending.selector);
        assertEq(_vault.reserved(), PRINCIPAL);
        assertEq(_stock.balanceOf(_borrower), COLLATERAL);
        assertEq(_market.claimableCollateral(_borrower), COLLATERAL);

        vm.warp(vm.getBlockTimestamp() + _market.params().requestTimeout + 1);
        _expectFillError(second, _fill(second), IFloorMarket.RequestTimedOut.selector);
        _market.cancelRequest(second);
        assertEq(_vault.reserved(), 0);
        assertEq(_market.claimableCollateral(_borrower), 2 * COLLATERAL);
        vm.prank(_borrower);
        assertEq(_market.claimCollateral(), 2 * COLLATERAL);
    }

    function test_refundTransferFailureDoesNotBlockReservationRelease() public {
        uint256 rejected = _request(MAX_PREMIUM);
        uint256 expired = _request(MAX_PREMIUM);
        vm.mockCallRevert(
            address(_stock), abi.encodeCall(_stock.transfer, (_borrower, COLLATERAL)), bytes("borrower frozen")
        );
        vm.prank(vm.addr(_deployment.signerKeys[0]));
        _market.rejectRequest(rejected);
        vm.warp(vm.getBlockTimestamp() + _market.params().requestTimeout + 1);
        _market.cancelRequest(expired);
        assertEq(_vault.reserved(), 0);
        assertEq(_market.claimableCollateral(_borrower), 2 * COLLATERAL);

        vm.mockCallRevert(
            address(_stock), abi.encodeCall(_stock.transfer, (_borrower, 2 * COLLATERAL)), bytes("borrower frozen")
        );
        vm.prank(_borrower);
        vm.expectRevert(bytes("borrower frozen"));
        _market.claimCollateral();
        assertEq(_market.claimableCollateral(_borrower), 2 * COLLATERAL);

        vm.clearMockedCalls();
        vm.prank(_borrower);
        assertEq(_market.claimCollateral(), 2 * COLLATERAL);
        assertEq(_market.claimableCollateral(_borrower), 0);
        assertEq(_stock.balanceOf(_borrower), 3 * COLLATERAL);
    }

    function test_rejectsInvalidDeploymentAndTreasuryAddresses() public {
        address treasury = _market.hedgeTreasury();
        vm.expectRevert(IFloorMarket.CollateralIsVaultAsset.selector);
        _deployMarket(_usdc, TICKER, treasury);
        vm.expectRevert(IFloorMarket.EmptyUnderlying.selector);
        _deployMarket(_stock, bytes32(0), treasury);
        vm.expectRevert(abi.encodeWithSelector(IFloorMarket.InvalidHedgeTreasury.selector, address(_vault)));
        _deployMarket(_stock, TICKER, address(_vault));
        address predicted = vm.computeCreateAddress(address(this), vm.getNonce(address(this)));
        vm.expectRevert(abi.encodeWithSelector(IFloorMarket.InvalidHedgeTreasury.selector, predicted));
        _deployMarket(_stock, TICKER, predicted);
        vm.expectPartialRevert(IFloorMarket.InvalidHedgeTreasury.selector);
        _market.proposeHedgeTreasury(address(_market));
        vm.expectPartialRevert(IFloorMarket.InvalidHedgeTreasury.selector);
        _market.proposeHedgeTreasury(address(_vault));
    }

    function test_zeroSettlementRequiresAttestationAndPaysFullFloor() public {
        uint256 id = _request(MAX_PREMIUM);
        _fund(id);
        IFloorMarket.Request memory r = _market.getRequest(id);
        vm.warp(r.expiry);
        IHedgeAttestor.Settlement memory zero = _settlement(id, 0);
        vm.expectPartialRevert(IHedgeAttestor.NotEnoughSignatures.selector);
        _market.settleHedge(id, zero, new bytes[](0));
        assertFalse(_market.getLoan(id).hedgeSettled);

        _settle(id, 0);
        assertEq(_market.getLoan(id).payoff, 9000 * UNIT);
        vm.warp(uint256(r.expiry) + r.terms.gracePeriod + 1);
        _market.startAuction(id);
        assertEq(_market.auctionPrice(id), 0);
        _market.buy(id);
        _market.resolve(id);
        assertEq(_market.getLoan(id).vaultReceived, _market.getLoan(id).repayment);
        assertEq(_market.claimable(_borrower), 9000 * UNIT - _market.getLoan(id).repayment);
    }

    function test_zeroPayoffAfterResolutionEmitsSettlementOnly() public {
        uint256 id = _request(MAX_PREMIUM);
        _fund(id);
        IFloorMarket.Request memory r = _market.getRequest(id);
        vm.warp(uint256(r.expiry) + r.terms.settlementDeadline + 1);
        _market.startAuction(id);
        vm.warp(vm.getBlockTimestamp() + r.terms.auctionDuration);
        _market.buy(id);
        _market.resolve(id);
        uint256 received = _market.getLoan(id).vaultReceived;

        vm.recordLogs();
        _settle(id, STRIKE);
        Vm.Log[] memory logs = vm.getRecordedLogs();
        assertEq(logs.length, 1);
        assertEq(logs[0].topics[0], IFloorMarket.HedgeSettled.selector);
        assertTrue(_market.getLoan(id).hedgeSettled);
        assertEq(_market.getLoan(id).vaultReceived, received);
    }

    function _deployMarket(IERC20Metadata stock, bytes32 ticker, address treasury) private {
        new FloorMarket(
            address(this),
            _deployment.guardian,
            treasury,
            stock,
            ticker,
            _vault,
            _deployment.attestor,
            _deployment.relayedView,
            defaultParams()
        );
    }

    function test_thirdPartyRepaymentSucceedsWhenBorrowerCannotReceiveCollateral() public {
        uint256 id = _request(MAX_PREMIUM);
        _fund(id);
        uint256 repayment = _market.getLoan(id).repayment;
        uint256 vaultBefore = _usdc.balanceOf(address(_vault));
        _usdc.mint(address(this), repayment);
        bytes memory transfer = abi.encodeCall(_stock.transfer, (_borrower, COLLATERAL));
        vm.mockCallRevert(address(_stock), transfer, bytes("borrower frozen"));

        _market.repay(id);
        assertEq(uint256(_market.getLoan(id).status), uint256(IFloorMarket.LoanStatus.Repaid));
        assertEq(_usdc.balanceOf(address(_vault)), vaultBefore + repayment);
        assertEq(_vault.outstandingPrincipal(), 0);
        assertEq(_market.claimableCollateral(_borrower), COLLATERAL);
        assertEq(_market.claimableCollateral(address(this)), 0);

        vm.prank(_borrower);
        vm.expectRevert(bytes("borrower frozen"));
        _market.claimCollateral();
        assertEq(_market.claimableCollateral(_borrower), COLLATERAL);

        vm.clearMockedCalls();
        vm.prank(_borrower);
        assertEq(_market.claimCollateral(), COLLATERAL);
        assertEq(_stock.balanceOf(_borrower), 3 * COLLATERAL);
    }

    function test_repayAtGraceEndUsesSnapshotAndCreditsHeldSettlement() public {
        uint256 id = _request(MAX_PREMIUM);
        IFloorMarket.Request memory request = _market.getRequest(id);
        IFloorMarket.Params memory p = _market.params();
        p.gracePeriod = 1 hours;
        p.borrowRateBps = 0;
        p.borrowCap = 0;
        p.perLoanCap = 0;
        _market.setParams(p);
        _fund(id);
        uint256 repayment = _market.getLoan(id).repayment;
        assertEq(repayment, FloorMath.repayment(PRINCIPAL, request.terms.borrowRateBps, 7 days));

        vm.warp(uint256(request.expiry) + request.terms.gracePeriod);
        _settle(id, 80e18);
        assertEq(_market.claimable(_borrower), 0);
        _market.pause();
        _market.setMarketView(new PrecompileView());
        _deployment.attestor.setSigners(new address[](0), 1);
        _usdc.mint(address(this), repayment);
        _market.repay(id);
        assertEq(_vault.outstandingPrincipal(), 0);
        assertEq(_market.claimableCollateral(_borrower), COLLATERAL);
        vm.prank(_borrower);
        assertEq(_market.claimCollateral(), COLLATERAL);
        assertEq(_stock.balanceOf(_borrower), 3 * COLLATERAL);
        assertEq(_market.claimable(_borrower), 1000 * UNIT);
        vm.prank(_borrower);
        assertEq(_market.claim(), 1000 * UNIT);
        vm.expectPartialRevert(IFloorMarket.NothingToClaim.selector);
        vm.prank(_borrower);
        _market.claim();
    }

    function test_settlementWindowsAndSingleUse() public {
        uint256 id = _request(MAX_PREMIUM);
        IHedgeAttestor.Settlement memory settlement = _settlement(id, 90e18);
        _expectSettlementError(id, settlement, IFloorMarket.LoanNotFunded.selector);
        _fund(id);
        _expectSettlementError(id, settlement, IFloorMarket.NotExpired.selector);

        vm.warp(settlement.settledAt);
        settlement = _settlement(id, 90e18);
        settlement.settledAt--;
        _expectSettlementError(id, settlement, IFloorMarket.SettlementMismatch.selector);
        settlement = _settlement(id, 90e18);
        settlement.settledAt++;
        _expectSettlementError(id, settlement, IFloorMarket.SettlementMismatch.selector);
        settlement = _settlement(id, 90e18);
        settlement.validUntil = uint64(vm.getBlockTimestamp() - 1);
        _expectSettlementError(id, settlement, IFloorMarket.AttestationExpired.selector);
        _settle(id, 90e18);
        assertEq(_market.getLoan(id).payoff, 0);
        _expectSettlementError(id, _settlement(id, 90e18), IFloorMarket.HedgeAlreadySettled.selector);
    }

    function test_repaidLoanCreditsSettlementFromAcceptedTreasury() public {
        uint256 id = _request(MAX_PREMIUM);
        _fund(id);
        _usdc.mint(address(this), PRINCIPAL);
        _market.repay(id);

        address replacement = makeAddr("replacement");
        _market.proposeHedgeTreasury(replacement);
        vm.prank(replacement);
        _market.acceptHedgeTreasury();
        vm.warp(_market.getRequest(id).expiry);
        _settle(id, 80e18);
        assertEq(_market.claimable(_borrower), 1000 * UNIT);
        assertEq(_usdc.balanceOf(replacement), 0);
        assertEq(_usdc.balanceOf(makeAddr("treasury")), MAX_PREMIUM);
    }

    function test_auctionRequiresDefaultAndSaleAndCreditsSurplus() public {
        vm.expectPartialRevert(IFloorMarket.LoanNotActive.selector);
        _market.repay(99);
        vm.expectPartialRevert(IFloorMarket.LoanNotDefaulted.selector);
        _market.auctionPrice(99);

        uint256 id = _request(MAX_PREMIUM);
        _fund(id);
        IFloorMarket.Request memory r = _market.getRequest(id);
        vm.warp(uint256(r.expiry) + r.terms.settlementDeadline + 1);
        vm.expectPartialRevert(IFloorMarket.RepayWindowClosed.selector);
        _market.repay(id);
        _market.startAuction(id);

        vm.expectPartialRevert(IFloorMarket.NotSold.selector);
        _market.resolve(id);
        uint256 price = _market.auctionPrice(id);
        _usdc.mint(address(this), price);
        assertEq(_market.buy(id), price);
        vm.expectPartialRevert(IFloorMarket.AlreadySold.selector);
        _market.buy(id);
        _market.resolve(id);
        uint256 repayment = _market.getLoan(id).repayment;
        assertEq(_market.claimable(_borrower), price - repayment);

        _settle(id, 80e18);
        assertEq(_market.getLoan(id).vaultReceived, repayment);
        assertEq(_market.claimable(_borrower), price - repayment + 1000 * UNIT);
    }

    function _expiry() private view returns (uint64) {
        return uint64(vm.getBlockTimestamp() + 7 days);
    }

    function _request(uint256 maxPremium) private returns (uint256 id) {
        uint64 expiry = _expiry();
        vm.prank(_borrower);
        return _market.requestLoan(COLLATERAL, STRIKE, expiry, PRINCIPAL, maxPremium);
    }

    function _fund(uint256 id) private {
        IHedgeAttestor.Fill memory fill = _fill(id);
        _market.fundLoan(id, fill, _sign(_deployment.attestor.fillDigest(fill)));
    }

    function _fill(uint256 id) private view returns (IHedgeAttestor.Fill memory) {
        return IHedgeAttestor.Fill({
            market: address(_market),
            requestId: id,
            venue: "SIM",
            underlying: TICKER,
            strike: STRIKE,
            expiry: _market.getRequest(id).expiry,
            quantity: COLLATERAL,
            premium: MAX_PREMIUM,
            venueRef: bytes32(id),
            executionId: bytes32(id),
            validUntil: uint64(vm.getBlockTimestamp() + 1 hours),
            signerSetEpoch: _deployment.attestor.signerSetEpoch()
        });
    }

    function _settle(uint256 id, uint256 price) private {
        IHedgeAttestor.Settlement memory settlement = _settlement(id, price);
        uint256 payoff = FloorMath.payoff(COLLATERAL, STRIKE, price, _market.priceScale());
        if (payoff != 0) {
            address treasury = _market.hedgeTreasury();
            _usdc.mint(treasury, payoff);
            vm.prank(treasury);
            _usdc.approve(address(_market), payoff);
        }
        _market.settleHedge(id, settlement, _sign(_deployment.attestor.settlementDigest(settlement)));
    }

    function _settlement(uint256 id, uint256 price) private view returns (IHedgeAttestor.Settlement memory) {
        return IHedgeAttestor.Settlement({
            market: address(_market),
            loanId: id,
            settlementPrice: price,
            settledAt: _market.getRequest(id).expiry,
            validUntil: uint64(vm.getBlockTimestamp() + 1 hours),
            signerSetEpoch: _deployment.attestor.signerSetEpoch()
        });
    }

    function _expectFillError(uint256 id, IHedgeAttestor.Fill memory fill, bytes4 errorSelector) private {
        bytes[] memory signatures = _sign(_deployment.attestor.fillDigest(fill));
        vm.expectPartialRevert(errorSelector);
        _market.fundLoan(id, fill, signatures);
    }

    function _expectSettlementError(uint256 id, IHedgeAttestor.Settlement memory settlement, bytes4 errorSelector)
        private
    {
        bytes[] memory signatures = _sign(_deployment.attestor.settlementDigest(settlement));
        vm.expectPartialRevert(errorSelector);
        _market.settleHedge(id, settlement, signatures);
    }

    function _sign(bytes32 digest) private view returns (bytes[] memory signatures) {
        (uint8 v, bytes32 r, bytes32 s) = vm.sign(_deployment.signerKeys[0], digest);
        signatures = new bytes[](1);
        signatures[0] = abi.encodePacked(r, s, v);
    }
}
