// SPDX-License-Identifier: BUSL-1.1
pragma solidity 0.8.39;

import {IFloorMarket} from "../../src/interfaces/IFloorMarket.sol";
import {IFloorVault} from "../../src/interfaces/IFloorVault.sol";
import {IHedgeAttestor} from "../../src/interfaces/IHedgeAttestor.sol";
import {IRelayedView} from "../../src/interfaces/IRelayedView.sol";
import {FloorMath} from "../../src/libraries/FloorMath.sol";
import {FloorDeployment, FloorHandler, simulatedPurchaseId} from "./FloorHandler.sol";
import {IERC20Metadata} from "@openzeppelin/contracts/token/ERC20/extensions/IERC20Metadata.sol";
import {SafeERC20} from "@openzeppelin/contracts/token/ERC20/utils/SafeERC20.sol";
import {Test} from "forge-std/Test.sol";

/// Floor lifecycle invariants written against the public interfaces. A concrete subclass supplies `_deploy()`
/// so Forge can run the invariant functions.
///
/// Writing against interfaces is what lets the invariants exist before the contracts do, and it keeps them
/// independent of the implementation: sums are rebuilt here from per-id views and compared with the contracts'
/// own running totals, so a counter that drifts from the positions it summarises is caught.
///
/// Only the handler is a fuzz target. Forge would otherwise call the system's functions directly with random
/// senders and arguments, nearly all of which revert at the first check and explore nothing.
abstract contract FloorInvariants is Test {
    using SafeERC20 for IERC20Metadata;

    FloorHandler internal handler;
    IFloorMarket internal market;
    IFloorVault internal vault;
    IERC20Metadata internal usdc;
    IERC20Metadata internal collateral;
    IHedgeAttestor internal attestor;
    uint256 internal signerKey;

    /// Deploys the full system on the test chain and returns its addresses and test keys.
    function _deploy() internal virtual returns (FloorDeployment memory);

    function setUp() public virtual {
        FloorDeployment memory d = _deploy();
        handler = new FloorHandler(d);
        market = d.market;
        vault = d.vault;
        usdc = handler.USDC();
        collateral = handler.COLLATERAL();
        attestor = d.attestor;
        signerKey = d.signerKeys[0];
        targetContract(address(handler));
    }

    function invariant_I1_vaultAccounting() public view {
        uint256 outstanding;
        uint256[] memory ids = handler.ids();
        for (uint256 i = 0; i < ids.length; ++i) {
            IFloorMarket.LoanStatus status = market.getLoan(ids[i]).status;
            if (status == IFloorMarket.LoanStatus.Active || status == IFloorMarket.LoanStatus.Defaulted) {
                outstanding += market.getRequest(ids[i]).principal;
            }
        }
        assertEq(vault.totalAssets(), usdc.balanceOf(address(vault)) + vault.outstandingPrincipal(), "I1 totalAssets");
        assertEq(vault.outstandingPrincipal(), outstanding, "I1 vault outstanding");
        assertEq(market.outstandingPrincipal(), outstanding, "I1 market outstanding");
    }

    function invariant_I2_collateralCustody() public view {
        uint256 held;
        uint256[] memory ids = handler.ids();
        for (uint256 i = 0; i < ids.length; ++i) {
            IFloorMarket.Request memory r = market.getRequest(ids[i]);
            IFloorMarket.Loan memory loan = market.getLoan(ids[i]);
            bool inCustody = r.status == IFloorMarket.RequestStatus.Pending
                || loan.status == IFloorMarket.LoanStatus.Active
                || (loan.status == IFloorMarket.LoanStatus.Defaulted && !loan.sold);
            if (inCustody) held += r.collateral;
        }
        address[] memory actors = handler.actors();
        for (uint256 i = 0; i < actors.length; ++i) {
            held += market.claimableCollateral(actors[i]);
        }
        assertEq(collateral.balanceOf(address(market)), held + handler.unsolicitedCollateral(), "I2 collateral");
        assertFalse(handler.collateralMovementMismatch(), "I2 unexpected collateral movement");
    }

    function invariant_I3_singleUse() public view {
        assertFalse(handler.requestFundedTwice(), "I3 request funded twice");
        assertFalse(handler.fillUsedTwice(), "I3 fill digest used twice");
        assertFalse(handler.executionUsedTwice(), "I3 venue execution used twice");
        assertFalse(handler.invalidFillAccepted(), "I3 invalid fill accepted");
    }

    function invariant_I4_repaymentWithinCap() public view {
        uint256[] memory ids = handler.ids();
        for (uint256 i = 0; i < ids.length; ++i) {
            IFloorMarket.Loan memory loan = market.getLoan(ids[i]);
            if (loan.status == IFloorMarket.LoanStatus.None) continue;
            assertLe(loan.repayment, handler.repaymentCap(ids[i]), "I4 repayment above cap");
        }
    }

    function invariant_I5_repayNeverBlocked() public view {
        assertFalse(handler.repayReverted(), "I5 repay reverted inside the window");
        assertFalse(handler.lateRepayAccepted(), "I5 repay accepted after the window");
        assertFalse(handler.ineligibleAuctionStarted(), "I5 auction started before eligibility");
    }

    function invariant_I6_reservations() public view {
        uint256 pending;
        uint256[] memory ids = handler.ids();
        for (uint256 i = 0; i < ids.length; ++i) {
            IFloorMarket.Request memory r = market.getRequest(ids[i]);
            if (r.status == IFloorMarket.RequestStatus.Pending) pending += r.principal;
        }
        assertEq(vault.reserved(), pending, "I6 vault reserved");
        assertEq(market.reservedPrincipal(), pending, "I6 market reserved");
        assertLe(vault.reserved(), usdc.balanceOf(address(vault)), "I6 reserved above idle");
    }

    // Read literally, I7 fails the moment the owner lowers the cap below what is already lent, and a cap change
    // applies to new requests only. The property tested is the one the cap can actually guarantee: no request
    // is admitted above the cap in force (checked by the handler at each request), and outstanding plus reserved
    // principal never exceeds the larger of the cap in force and the total when the cap last changed. That
    // ceiling is tighter than "the highest cap ever set" and still fails if a request slips past a lowered cap.
    function invariant_I7_borrowCap() public view {
        assertFalse(handler.borrowCapBreached(), "I7 request admitted above the cap in force");
        assertLe(
            market.outstandingPrincipal() + market.reservedPrincipal(),
            handler.borrowCeiling(),
            "I7 outstanding plus reserved above the ceiling"
        );
    }

    function invariant_I8_premiumBounds() public view {
        assertFalse(handler.premiumBoundBroken(), "I8 premium paid above bound");
        uint256[] memory ids = handler.ids();
        for (uint256 i = 0; i < ids.length; ++i) {
            IFloorMarket.Loan memory loan = market.getLoan(ids[i]);
            if (loan.status == IFloorMarket.LoanStatus.None) continue;
            IFloorMarket.Request memory r = market.getRequest(ids[i]);
            assertLe(loan.premium, r.maxPremium, "I8 premium above maxPremium");
            assertLt(loan.premium, r.principal, "I8 premium not below principal");
        }
    }

    function invariant_I9_terminalStatesAndSingleExit() public view {
        assertFalse(handler.illegalTransition(), "I9 illegal state transition");
        uint256[] memory ids = handler.ids();
        for (uint256 i = 0; i < ids.length; ++i) {
            IFloorMarket.Request memory r = market.getRequest(ids[i]);
            IFloorMarket.Loan memory loan = market.getLoan(ids[i]);
            bool left = r.status == IFloorMarket.RequestStatus.Cancelled
                || r.status == IFloorMarket.RequestStatus.Rejected || loan.status == IFloorMarket.LoanStatus.Repaid
                || loan.sold;
            assertEq(handler.collateralExits(ids[i]), left ? 1 : 0, "I9 collateral exit count");
        }
    }

    function invariant_I10_sharePrice() public view {
        assertFalse(handler.sharePriceFellWithoutBadDebt(), "I10 share price fell without BadDebt");
    }

    // Exit paths from the security rules that the numbered invariants do not cover.
    function invariant_exitPathsNeverBlocked() public view {
        assertFalse(handler.withdrawReverted(), "withdrawal within maxWithdraw reverted");
        assertFalse(handler.claimReverted(), "claim of a positive balance reverted");
        assertFalse(handler.expiryReverted(), "expiring a timed-out pending request reverted");
        assertFalse(handler.earlyExpiryAccepted(), "request expired before the funding window closed");
        uint256 owed;
        address[] memory actors = handler.actors();
        for (uint256 i = 0; i < actors.length; ++i) {
            owed += market.claimable(actors[i]);
        }
        uint256[] memory ids = handler.ids();
        for (uint256 i = 0; i < ids.length; ++i) {
            IFloorMarket.Loan memory loan = market.getLoan(ids[i]);
            if (loan.status == IFloorMarket.LoanStatus.Active || loan.status == IFloorMarket.LoanStatus.Defaulted) {
                owed += loan.payoff;
            }
            if (loan.status == IFloorMarket.LoanStatus.Defaulted && loan.sold) owed += loan.saleProceeds;
        }
        assertLe(owed, usdc.balanceOf(address(market)), "market USDC liabilities are underfunded");
    }

    // The settlement counterpart of I3: a settlement must be well formed, unexpired and signed by the current
    // set, and a loan accepts exactly one.
    function invariant_settlementsValidAndSingleUse() public view {
        assertFalse(handler.invalidSettlementAccepted(), "invalid settlement accepted");
        assertFalse(handler.hedgeSettledTwice(), "loan settled twice");
        uint256[] memory ids = handler.ids();
        for (uint256 i = 0; i < ids.length; ++i) {
            bool settled = market.getLoan(ids[i]).hedgeSettled;
            assertEq(handler.settledCount(ids[i]), settled ? 1 : 0, "settlement count");
        }
    }

    // The market pulls payoffs from the hedge treasury, so the role may only move to an account that the owner
    // proposed and that then accepted for itself.
    function invariant_hedgeTreasuryHandover() public view {
        assertFalse(handler.treasuryHandoverBroken(), "hedge treasury changed without proposal and acceptance");
    }

    // `requestTimeout < minTerm` is what guarantees a positive term at funding. Checked from both ends: the
    // parameter pair that breaks it is never accepted, and no loan exists that was funded at or after expiry.
    function invariant_fundedBeforeExpiry() public view {
        assertFalse(handler.incoherentParamsAccepted(), "requestTimeout not below minTerm accepted");
        uint256[] memory ids = handler.ids();
        for (uint256 i = 0; i < ids.length; ++i) {
            IFloorMarket.Loan memory loan = market.getLoan(ids[i]);
            if (loan.status == IFloorMarket.LoanStatus.None) continue;
            assertLt(loan.fundedAt, market.getRequest(ids[i]).expiry, "loan funded at or after expiry");
        }
    }

    // The handler derives the scale from the tokens on its own; the market must hold the same value for good.
    function invariant_priceScaleFixed() public view {
        assertEq(market.priceScale(), handler.SCALE(), "price scale changed or wrong");
    }

    function test_expiryReleasesReservationThroughUnrelatedCaller() public {
        uint64 expiry = _prepareLifecycle();
        address borrower = makeAddr("borrower");
        uint256 id = _openRequest(borrower, expiry);
        IFloorMarket.Request memory r = market.getRequest(id);
        uint256 cutoff = uint256(r.requestedAt) + r.terms.requestTimeout;
        uint256 availableBefore = vault.available();

        address owner = handler.OWNER();
        vm.prank(owner);
        market.pause();
        _replaceSigners(new address[](0));
        vm.warp(cutoff);
        vm.expectRevert(abi.encodeWithSelector(IFloorMarket.RequestNotTimedOut.selector, id, cutoff));
        market.cancelRequest(id);

        vm.warp(cutoff + 1);
        address caller = makeAddr("expiry caller");
        uint256 borrowerBefore = collateral.balanceOf(borrower);
        vm.prank(caller);
        market.cancelRequest(id);
        assertEq(uint256(market.getRequest(id).status), uint256(IFloorMarket.RequestStatus.Cancelled));
        assertEq(vault.available(), availableBefore + r.principal);
        assertEq(vault.reserved(), 0);
        assertEq(market.reservedPrincipal(), 0);
        assertEq(collateral.balanceOf(borrower), borrowerBefore);
        assertEq(market.claimableCollateral(borrower), r.collateral);
        vm.prank(borrower);
        assertEq(market.claimCollateral(), r.collateral);
        assertEq(collateral.balanceOf(borrower), borrowerBefore + r.collateral);
        assertEq(collateral.balanceOf(caller), 0);
        vm.expectRevert(
            abi.encodeWithSelector(IFloorMarket.RequestNotPending.selector, id, IFloorMarket.RequestStatus.Cancelled)
        );
        market.cancelRequest(id);
    }

    function test_newDigestCannotReuseVenueExecution() public {
        uint64 expiry = _prepareLifecycle();
        address borrower = makeAddr("borrower");
        uint256 first = _openRequest(borrower, expiry);
        uint256 second = _openRequest(borrower, expiry);
        IHedgeAttestor.Fill memory f = _fill(first, bytes32("execution 1"));
        f.venue = bytes32("HYPERCALL");
        f.venueRef = bytes32("shared settlement ref");
        bytes32 firstDigest = attestor.fillDigest(f);
        market.fundLoan(first, f, _signature(firstDigest));
        assertTrue(market.executionUsed(f.venue, f.executionId));

        f.requestId = second;
        bytes32 secondDigest = attestor.fillDigest(f);
        assertNotEq(firstDigest, secondDigest);
        bytes[] memory signatures = _signature(secondDigest);
        vm.expectRevert(abi.encodeWithSelector(IFloorMarket.ExecutionAlreadyUsed.selector, f.venue, f.executionId));
        market.fundLoan(second, f, signatures);
        assertFalse(market.fillUsed(secondDigest));
        assertEq(uint256(market.getRequest(second).status), uint256(IFloorMarket.RequestStatus.Pending));

        // A live venue can share a settlement reference across distinct executions.
        f.executionId = bytes32("execution 2");
        market.fundLoan(second, f, _signature(attestor.fillDigest(f)));
        assertTrue(market.executionUsed(f.venue, f.executionId));
    }

    function test_signerEpochRevokesBothAttestationsAcrossRotations() public {
        uint64 expiry = _prepareLifecycle();
        uint256 id = _openRequest(makeAddr("borrower"), expiry);
        IHedgeAttestor.Fill memory f = _fill(id, bytes32("execution 1"));
        IHedgeAttestor.Settlement memory s = _settlement(id, expiry);
        bytes[] memory fillSigs = _signature(attestor.fillDigest(f));
        bytes[] memory settlementSigs = _signature(attestor.settlementDigest(s));
        address[] memory originalSigners = attestor.signers();
        attestor.verifyFill(f, fillSigs);
        attestor.verifySettlement(s, settlementSigs);

        // A retained signer at the same threshold cannot keep an old signature valid.
        _replaceSigners(originalSigners);
        assertEq(attestor.signerSetEpoch(), f.signerSetEpoch + 1);
        _assertRevoked(f, s, fillSigs, settlementSigs);

        // Removing and re-adding that signer cannot revive the same signature.
        _replaceSigners(new address[](0));
        _replaceSigners(originalSigners);
        assertEq(attestor.signerSetEpoch(), f.signerSetEpoch + 3);
        _assertRevoked(f, s, fillSigs, settlementSigs);

        f.signerSetEpoch = attestor.signerSetEpoch();
        s.signerSetEpoch = f.signerSetEpoch;
        vm.expectRevert();
        attestor.verifyFill(f, fillSigs);
        vm.expectRevert();
        attestor.verifySettlement(s, settlementSigs);
        attestor.verifyFill(f, _signature(attestor.fillDigest(f)));
        attestor.verifySettlement(s, _signature(attestor.settlementDigest(s)));
    }

    function test_fillIsBoundToConsumingMarket() public {
        uint64 expiry = _prepareLifecycle();
        uint256 id = _openRequest(makeAddr("borrower"), expiry);
        IHedgeAttestor.Fill memory f = _fill(id, bytes32("execution 1"));
        bytes32 localDigest = attestor.fillDigest(f);
        f.market = makeAddr("other market");
        bytes32 foreignDigest = attestor.fillDigest(f);
        assertNotEq(localDigest, foreignDigest);
        bytes[] memory foreignSigs = _signature(foreignDigest);
        attestor.verifyFill(f, foreignSigs);
        vm.expectRevert(abi.encodeWithSelector(IFloorMarket.AttestationMarketMismatch.selector, f.market));
        market.fundLoan(id, f, foreignSigs);

        f.market = address(market);
        vm.expectRevert();
        market.fundLoan(id, f, foreignSigs);
        market.fundLoan(id, f, _signature(localDigest));
        assertEq(uint256(market.getLoan(id).status), uint256(IFloorMarket.LoanStatus.Active));
    }

    function test_settlementIsBoundToConsumingMarket() public {
        uint64 expiry = _prepareLifecycle();
        uint256 id = _openRequest(makeAddr("borrower"), expiry);
        IHedgeAttestor.Fill memory f = _fill(id, bytes32("execution 1"));
        market.fundLoan(id, f, _signature(attestor.fillDigest(f)));
        vm.warp(expiry);
        _approvePayoff(1000 * handler.USDC_UNIT());

        IHedgeAttestor.Settlement memory s = _settlement(id, expiry);
        bytes32 localDigest = attestor.settlementDigest(s);
        s.market = makeAddr("other market");
        bytes32 foreignDigest = attestor.settlementDigest(s);
        assertNotEq(localDigest, foreignDigest);
        bytes[] memory foreignSigs = _signature(foreignDigest);
        attestor.verifySettlement(s, foreignSigs);
        vm.expectRevert(abi.encodeWithSelector(IFloorMarket.AttestationMarketMismatch.selector, s.market));
        market.settleHedge(id, s, foreignSigs);

        s.market = address(market);
        vm.expectRevert();
        market.settleHedge(id, s, foreignSigs);
        market.settleHedge(id, s, _signature(localDigest));
        assertTrue(market.getLoan(id).hedgeSettled);
    }

    function test_auctionPathsUseDifferentReferencesAndRealizedProceeds() public {
        uint64 expiry = _prepareLifecycle();
        address borrower = makeAddr("borrower");
        uint256 onTime = _openRequest(borrower, expiry);
        uint256 delayed = _openRequest(borrower, expiry);
        bytes32 onTimeRef = _fundSimulatedLoan(onTime, bytes32("execution 1"));
        assertNotEq(_fundSimulatedLoan(delayed, bytes32("execution 2")), onTimeRef);

        uint256 unit = handler.USDC_UNIT();
        IFloorMarket.Terms memory terms = market.getRequest(onTime).terms;
        uint256 graceEnd = uint256(expiry) + terms.gracePeriod;
        vm.warp(graceEnd);
        _settle(onTime, expiry, 1000 * unit);
        assertEq(uint256(market.getLoan(onTime).status), uint256(IFloorMarket.LoanStatus.Active));
        vm.expectPartialRevert(IFloorMarket.GracePeriodNotOver.selector);
        market.startAuction(onTime);
        vm.warp(graceEnd + 1);
        market.startAuction(onTime);
        assertEq(market.getLoan(onTime).referencePrice, 80e18);
        assertEq(uint256(market.getLoan(delayed).status), uint256(IFloorMarket.LoanStatus.Active));
        vm.warp(graceEnd + 1 + terms.auctionDuration / 2);
        _buyAndResolve(onTime, 6200 * unit); // 100 tokens at $80, at 77.5% of reference.
        assertEq(market.getLoan(onTime).vaultReceived, 7200 * unit);

        uint256 deadline = uint256(expiry) + terms.settlementDeadline;
        vm.warp(deadline);
        vm.expectPartialRevert(IFloorMarket.NoReferencePrice.selector);
        market.startAuction(delayed);
        vm.warp(deadline + 1);
        market.startAuction(delayed);
        assertEq(market.getLoan(delayed).referencePrice, 90e18);
        vm.warp(deadline + 1 + terms.auctionDuration / 2);
        _buyAndResolve(delayed, 6975 * unit); // Same point on the curve, with the $90 strike as reference.
        assertEq(market.getLoan(delayed).vaultReceived, 6975 * unit);
        _settle(delayed, expiry, 1000 * unit);
        assertEq(market.getLoan(delayed).referencePrice, 90e18);
        assertEq(market.getLoan(delayed).vaultReceived, 7975 * unit);
        assertEq(usdc.balanceOf(address(vault)), 19_175 * unit);
        assertEq(market.claimable(borrower), 0);
    }

    function _prepareLifecycle() private returns (uint64 expiry) {
        uint256 unit = handler.USDC_UNIT();
        IFloorMarket.Params memory p = IFloorMarket.Params({
            minTerm: 3 days,
            maxTerm: 10 days,
            requestTimeout: 120,
            gracePeriod: 6 hours,
            settlementDeadline: 24 hours,
            auctionDuration: 6 hours,
            maxMarkAge: 60,
            minStrikeBps: 7000,
            maxStrikeBps: 9500,
            bufferBps: 500,
            borrowRateBps: 1000,
            auctionStartBps: 10_500,
            auctionFloorBps: 5000,
            borrowCap: 20_000 * unit,
            perLoanCap: 10_000 * unit
        });
        address owner = handler.OWNER();
        vm.startPrank(owner);
        market.setParams(p);
        vault.setSupplyCap(20_000 * unit);
        vm.stopPrank();
        deal(address(usdc), address(this), 20_000 * unit);
        usdc.forceApprove(address(vault), 20_000 * unit);
        vault.deposit(20_000 * unit, address(this));

        IRelayedView view_ = handler.RELAYED_VIEW();
        bytes32 underlying = market.underlying();
        address relayer = handler.RELAYER();
        uint64 timestamp = uint64(vm.getBlockTimestamp() + 1);
        uint64 height = uint64(vm.getBlockNumber() + 1);
        vm.warp(timestamp);
        vm.roll(height);
        vm.prank(relayer);
        view_.postMark(underlying, 100e18, height, timestamp);
        return timestamp + p.minTerm;
    }

    function _openRequest(address borrower, uint64 expiry) private returns (uint256 id) {
        uint256 amount = 100 * 10 ** collateral.decimals();
        uint256 unit = handler.USDC_UNIT();
        deal(address(collateral), borrower, amount);
        vm.startPrank(borrower);
        collateral.forceApprove(address(market), amount);
        id = market.requestLoan(amount, 90e18, expiry, 8000 * unit, 20 * unit);
        vm.stopPrank();
    }

    function _fill(uint256 id, bytes32 executionId) private view returns (IHedgeAttestor.Fill memory) {
        IFloorMarket.Request memory r = market.getRequest(id);
        return IHedgeAttestor.Fill({
            market: address(market),
            requestId: id,
            venue: bytes32("SIM"),
            underlying: market.underlying(),
            strike: r.strike,
            expiry: r.expiry,
            quantity: r.collateral,
            premium: 10 * handler.USDC_UNIT(),
            venueRef: simulatedPurchaseId(address(market), id),
            executionId: executionId,
            validUntil: uint64(vm.getBlockTimestamp() + 60),
            signerSetEpoch: attestor.signerSetEpoch()
        });
    }

    function _fundSimulatedLoan(uint256 id, bytes32 executionId) private returns (bytes32) {
        IHedgeAttestor.Fill memory f = _fill(id, executionId);
        IFloorMarket.Request memory r = market.getRequest(id);
        uint256 repayment = FloorMath.repayment(r.principal, r.terms.borrowRateBps, r.expiry - vm.getBlockTimestamp());
        bytes32 digest = attestor.fillDigest(f);
        bytes[] memory signatures = _signature(digest);
        vm.expectEmit(true, true, true, true, address(market));
        emit IFloorMarket.LoanFunded(id, digest, f.venue, f.executionId, f.venueRef, f.premium, repayment);
        market.fundLoan(id, f, signatures);
        return f.venueRef;
    }

    function _settlement(uint256 id, uint64 expiry) private view returns (IHedgeAttestor.Settlement memory) {
        return IHedgeAttestor.Settlement({
            market: address(market),
            loanId: id,
            settlementPrice: 80e18,
            settledAt: expiry,
            validUntil: uint64(vm.getBlockTimestamp() + 60),
            signerSetEpoch: attestor.signerSetEpoch()
        });
    }

    function _settle(uint256 id, uint64 expiry, uint256 payoff) private {
        _approvePayoff(payoff);
        IHedgeAttestor.Settlement memory s = _settlement(id, expiry);
        market.settleHedge(id, s, _signature(attestor.settlementDigest(s)));
    }

    function _approvePayoff(uint256 payoff) private {
        address treasury = market.hedgeTreasury();
        deal(address(usdc), treasury, payoff);
        vm.prank(treasury);
        usdc.forceApprove(address(market), payoff);
    }

    function _buyAndResolve(uint256 id, uint256 sale) private {
        uint256 amount = market.getRequest(id).collateral;
        uint256 balanceBefore = collateral.balanceOf(address(this));
        assertEq(market.auctionPrice(id), sale);
        deal(address(usdc), address(this), sale);
        usdc.forceApprove(address(market), sale);
        assertEq(market.buy(id), sale);
        assertEq(collateral.balanceOf(address(this)), balanceBefore + amount);
        market.resolve(id);
        assertEq(uint256(market.getLoan(id).status), uint256(IFloorMarket.LoanStatus.Resolved));
        assertEq(market.getLoan(id).saleProceeds, sale);
    }

    function _signature(bytes32 digest) private view returns (bytes[] memory signatures) {
        (uint8 v, bytes32 r, bytes32 s) = vm.sign(signerKey, digest);
        signatures = new bytes[](1);
        signatures[0] = abi.encodePacked(r, s, v);
    }

    function _replaceSigners(address[] memory signers) private {
        address owner = handler.OWNER();
        vm.prank(owner);
        attestor.setSigners(signers, 1);
    }

    function _assertRevoked(
        IHedgeAttestor.Fill memory f,
        IHedgeAttestor.Settlement memory s,
        bytes[] memory fillSigs,
        bytes[] memory settlementSigs
    ) private {
        bytes memory err = abi.encodeWithSelector(
            IHedgeAttestor.WrongSignerSetEpoch.selector, f.signerSetEpoch, attestor.signerSetEpoch()
        );
        vm.expectRevert(err);
        attestor.verifyFill(f, fillSigs);
        vm.expectRevert(err);
        attestor.verifySettlement(s, settlementSigs);
    }
}
