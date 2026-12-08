// SPDX-License-Identifier: BUSL-1.1
pragma solidity 0.8.39;

import {IFloorMarket} from "../../src/interfaces/IFloorMarket.sol";
import {IFloorVault} from "../../src/interfaces/IFloorVault.sol";
import {IHedgeAttestor} from "../../src/interfaces/IHedgeAttestor.sol";
import {IRelayedView} from "../../src/interfaces/IRelayedView.sol";
import {FloorMath} from "../../src/libraries/FloorMath.sol";
import {IERC20Metadata} from "@openzeppelin/contracts/token/ERC20/extensions/IERC20Metadata.sol";
import {SafeERC20} from "@openzeppelin/contracts/token/ERC20/utils/SafeERC20.sol";
import {Test} from "forge-std/Test.sol";
import {Vm} from "forge-std/Vm.sol";

/// Contracts and configuration the invariant suite needs from a concrete deployment.
/// The attestor must start with `signerKeys[0]` as its only signer and a threshold of one.
struct FloorDeployment {
    IFloorMarket market;
    IFloorVault vault;
    IHedgeAttestor attestor;
    IRelayedView relayedView;
    address owner;
    address guardian;
    address relayer;
    uint256[] signerKeys;
}

/// Raw purchase id carried by a simulated fill's venueRef. Mirrors keeper/internal/venue.NewPurchaseID.
function simulatedPurchaseId(address market, uint256 requestId) view returns (bytes32) {
    return sha256(abi.encodePacked("elysium/floor/purchase/v1", block.chainid, market, requestId));
}

/// Drives the system through every action the plan lists and records, at the moment they happen, the
/// violations that a state-only invariant cannot see.
///
/// Two kinds of check are split between this contract and `FloorInvariants`. A property of the current state
/// ("collateral held equals the sum over open positions") is asserted there, after every call. A property of a
/// transition ("this call must not have succeeded", "the share price fell without a BadDebt event") leaves no
/// trace in state, so the handler detects it inside the call and latches a boolean flag that the suite then
/// asserts is still false. The flags are ghost state: they exist only in the test.
///
/// Every action runs under `tracked`, which snapshots the share price and the market's collateral balance,
/// records logs, and after the action compares them and re-reads every id's status. That gives one place where
/// I9 (legal transitions, one collateral exit per id) and I10 (share price) are enforced for all actions,
/// including ones added later.
///
/// Calls into the system are wrapped in try/catch and the suite runs with `fail_on_revert = false`, because most
/// random calls are expected to revert. Where a revert is itself the bug (an exit path), or a success is (an
/// invalid attestation), the catch or the success branch sets the flag.
///
/// Invalid inputs are generated on purpose. Each attestation is built valid and then, for the higher variant
/// numbers, broken in exactly one field, so a failure points at the one check that is missing.
contract FloorHandler is Test {
    using SafeERC20 for IERC20Metadata;

    uint256 internal constant BPS = 10_000;
    uint256 internal constant ACTOR_COUNT = 4;
    uint256 internal constant TREASURY_COUNT = 3;
    uint256 internal constant SIGNER_KEY_COUNT = 3;
    uint256 internal constant UNKNOWN_SIGNER_KEY = 0xBADC0DE;
    uint256 internal constant VALID_FILL_VARIANTS = 6;
    uint256 internal constant FILL_VARIANTS = 18;
    uint256 internal constant VALID_SETTLEMENT_VARIANTS = 4;
    uint256 internal constant SETTLEMENT_VARIANTS = 12;

    IFloorMarket public immutable MARKET;
    IFloorVault public immutable VAULT;
    IHedgeAttestor public immutable ATTESTOR;
    IRelayedView public immutable RELAYED_VIEW;
    IERC20Metadata public immutable USDC;
    IERC20Metadata public immutable COLLATERAL;
    address public immutable OWNER;
    address public immutable GUARDIAN;
    address public immutable RELAYER;
    bytes32 public immutable UNDERLYING;
    uint256 public immutable SCALE;
    uint256 public immutable USDC_UNIT;

    address[] internal _actors;
    // Candidate hedge treasuries are kept apart from the actors. I8 measures the premium as the treasury's
    // balance change across fundLoan; a treasury that was also the borrower would receive the loan proceeds in
    // the same call and make that measurement wrong.
    address[] internal _treasuries;
    // The treasury that last took the role with its own consent: the deployed one, then each acceptor.
    address internal _acceptedTreasury;
    // The owner's standing proposal as the handler last saw it accepted by the market; zero when none.
    address internal _proposedTreasury;
    // The live signer set is always the first `_signerCount` of these; `_keys[0]` is the deployed signer.
    uint256[SIGNER_KEY_COUNT] internal _keys;
    uint256 internal _signerCount = 1;
    uint256 internal _threshold = 1;

    uint256[] internal _ids;
    mapping(uint256 id => IFloorMarket.RequestStatus status) internal _lastRequestStatus;
    mapping(uint256 id => IFloorMarket.LoanStatus status) internal _lastLoanStatus;
    mapping(uint256 id => uint256 count) public fundedCount;
    mapping(bytes32 digest => uint256 count) public fillFundedCount;
    mapping(bytes32 venue => mapping(bytes32 executionId => uint256 count)) public executionFundedCount;
    mapping(uint256 id => uint256 count) public settledCount;
    mapping(uint256 id => uint256 count) public collateralExits;
    mapping(bytes32 action => uint256 count) public calls;

    IHedgeAttestor.Fill internal _lastFill;
    bool internal _hasLastFill;
    uint256 internal _executionNonce;
    uint256 internal _markPrice;
    uint256 internal _markPostedAt;
    uint256 internal _collateralIn;
    uint256 internal _collateralOut;
    // The only loan allowed to enter Defaulted during the current tracked action. Request ids start at one.
    uint256 internal _eligibleAuctionId;

    uint256 public unsolicitedCollateral;
    // I3
    bool public requestFundedTwice;
    bool public fillUsedTwice;
    bool public executionUsedTwice;
    bool public invalidFillAccepted;
    // I5
    bool public repayReverted;
    bool public lateRepayAccepted;
    bool public ineligibleAuctionStarted;
    // I7. Outstanding plus reserved principal grows only through requestLoan, which is checked against the cap
    // in force. Lowering the cap leaves existing positions above it, so the tightest bound that always holds is
    // the larger of the cap in force and the total at the moment the cap last changed.
    bool public borrowCapBreached;
    uint256 public borrowCeiling;
    // I8
    bool public premiumBoundBroken;
    // I9
    bool public illegalTransition;
    bool public collateralMovementMismatch;
    // I10
    bool public sharePriceFellWithoutBadDebt;
    // Exit paths that must never be blocked
    bool public withdrawReverted;
    bool public claimReverted;
    bool public expiryReverted;
    bool public earlyExpiryAccepted;
    // Settlement attestations: valid, unexpired, once per loan
    bool public invalidSettlementAccepted;
    bool public hedgeSettledTwice;
    // The hedge treasury changes only when the owner proposed an account and that account accepted
    bool public treasuryHandoverBroken;
    // Parameters whose funding window reaches the shortest term
    bool public incoherentParamsAccepted;

    constructor(FloorDeployment memory d) {
        MARKET = d.market;
        VAULT = d.vault;
        ATTESTOR = d.attestor;
        RELAYED_VIEW = d.relayedView;
        USDC = IERC20Metadata(address(d.market.usdc()));
        COLLATERAL = IERC20Metadata(address(d.market.collateralToken()));
        OWNER = d.owner;
        GUARDIAN = d.guardian;
        RELAYER = d.relayer;
        UNDERLYING = d.market.underlying();
        SCALE = FloorMath.priceScale(COLLATERAL.decimals(), USDC.decimals());
        USDC_UNIT = 10 ** USDC.decimals();
        borrowCeiling =
            _max(d.market.params().borrowCap, d.market.outstandingPrincipal() + d.market.reservedPrincipal());
        _acceptedTreasury = d.market.hedgeTreasury();

        require(d.signerKeys.length >= SIGNER_KEY_COUNT, "need three signer keys");
        for (uint256 i = 0; i < SIGNER_KEY_COUNT; ++i) {
            _keys[i] = d.signerKeys[i];
        }

        for (uint256 i = 0; i < ACTOR_COUNT; ++i) {
            _actors.push(makeAddr(string.concat("actor", vm.toString(i))));
        }
        for (uint256 i = 0; i < TREASURY_COUNT; ++i) {
            _treasuries.push(makeAddr(string.concat("hedgeTreasury", vm.toString(i))));
        }
    }

    // Bookkeeping around every action

    modifier tracked(bytes32 action) {
        ++calls[action];
        uint256[3] memory beforeAction =
            [VAULT.totalAssets(), VAULT.totalSupply(), COLLATERAL.balanceOf(address(MARKET))];
        vm.recordLogs();
        _;
        _afterAction(beforeAction[0], beforeAction[1], beforeAction[2]);
    }

    function _afterAction(uint256 assetsBefore, uint256 sharesBefore, uint256 collateralBefore) internal {
        // The handler bounds amounts well below the range where these products can overflow.
        uint256 afterPrice = (VAULT.totalAssets() + 1) * (sharesBefore + 1000);
        uint256 beforePrice = (assetsBefore + 1) * (VAULT.totalSupply() + 1000);
        if (afterPrice < beforePrice && !_badDebtEmitted()) sharePriceFellWithoutBadDebt = true;

        uint256 collateralAfter = COLLATERAL.balanceOf(address(MARKET));
        if (collateralAfter + _collateralOut != collateralBefore + _collateralIn) collateralMovementMismatch = true;
        _collateralIn = 0;
        _collateralOut = 0;

        if (MARKET.hedgeTreasury() != _acceptedTreasury) treasuryHandoverBroken = true;

        uint256 count = _ids.length;
        for (uint256 i = 0; i < count; ++i) {
            _checkTransitions(_ids[i]);
        }
        _eligibleAuctionId = 0;
    }

    function _badDebtEmitted() internal view returns (bool) {
        Vm.Log[] memory logs = vm.getRecordedLogs();
        for (uint256 i = 0; i < logs.length; ++i) {
            if (logs[i].emitter == address(VAULT) && logs[i].topics[0] == IFloorVault.BadDebt.selector) return true;
        }
        return false;
    }

    function _checkTransitions(uint256 id) internal {
        IFloorMarket.RequestStatus request = MARKET.getRequest(id).status;
        IFloorMarket.RequestStatus lastRequest = _lastRequestStatus[id];
        if (request != lastRequest) {
            if (lastRequest != IFloorMarket.RequestStatus.Pending || request == IFloorMarket.RequestStatus.None) {
                illegalTransition = true;
            }
            _lastRequestStatus[id] = request;
        }

        IFloorMarket.LoanStatus loan = MARKET.getLoan(id).status;
        IFloorMarket.LoanStatus lastLoan = _lastLoanStatus[id];
        if (loan != lastLoan) {
            bool legal =
                (lastLoan == IFloorMarket.LoanStatus.None
                        && loan == IFloorMarket.LoanStatus.Active
                        && request == IFloorMarket.RequestStatus.Funded)
                    || (lastLoan == IFloorMarket.LoanStatus.Active
                        && (loan == IFloorMarket.LoanStatus.Repaid
                            || (loan == IFloorMarket.LoanStatus.Defaulted && id == _eligibleAuctionId)))
                    || (lastLoan == IFloorMarket.LoanStatus.Defaulted && loan == IFloorMarket.LoanStatus.Resolved);
            if (!legal) illegalTransition = true;
            _lastLoanStatus[id] = loan;
        }
    }

    // Lender actions

    function deposit(uint256 actorSeed, uint256 amount) external tracked("deposit") {
        address lender = _actor(actorSeed);
        uint256 limit = VAULT.maxDeposit(lender);
        if (limit == 0) return;
        amount = bound(amount, 1, _min(limit, 200_000 * USDC_UNIT));
        _give(USDC, lender, amount);
        vm.startPrank(lender);
        USDC.forceApprove(address(VAULT), amount);
        try VAULT.deposit(amount, lender) {} catch {}
        vm.stopPrank();
    }

    function mint(uint256 actorSeed, uint256 shares) external tracked("mint") {
        address lender = _actor(actorSeed);
        uint256 limit = VAULT.maxMint(lender);
        if (limit == 0) return;
        shares = bound(shares, 1, limit);
        uint256 assets = VAULT.previewMint(shares);
        _give(USDC, lender, assets);
        vm.startPrank(lender);
        USDC.forceApprove(address(VAULT), assets);
        VAULT.mint(shares, lender);
        vm.stopPrank();
    }

    function donateUSDC(uint256 actorSeed, uint256 amountSeed, bool toVault) external tracked("donateUSDC") {
        address donor = _actor(actorSeed);
        uint256 amount = bound(amountSeed, 1, 10_000 * USDC_UNIT);
        _give(USDC, donor, amount);
        vm.prank(donor);
        USDC.safeTransfer(toVault ? address(VAULT) : address(MARKET), amount);
    }

    function withdraw(uint256 actorSeed, uint256 amount) external tracked("withdraw") {
        address lender = _actor(actorSeed);
        uint256 limit = VAULT.maxWithdraw(lender);
        if (limit == 0) return;
        amount = bound(amount, 1, limit);
        vm.prank(lender);
        try VAULT.withdraw(amount, lender, lender) {}
        catch {
            withdrawReverted = true;
        }
    }

    function redeem(uint256 actorSeed, uint256 shares) external tracked("redeem") {
        address lender = _actor(actorSeed);
        uint256 limit = VAULT.maxRedeem(lender);
        if (limit == 0) return;
        shares = bound(shares, 1, limit);
        bool zeroAssets = VAULT.previewRedeem(shares) == 0;
        vm.prank(lender);
        try VAULT.redeem(shares, lender, lender) {
            if (zeroAssets) withdrawReverted = true;
        } catch {
            if (!zeroAssets) withdrawReverted = true;
        }
    }

    // Market data

    function postMark(uint256 priceSeed) external tracked("postMark") {
        _postMark(bound(priceSeed, 1e18, 10_000e18));
    }

    function _postMark(uint256 price) internal {
        if (block.timestamp <= _markPostedAt) return;
        vm.prank(RELAYER);
        try RELAYED_VIEW.postMark(UNDERLYING, price, uint64(block.number), uint64(block.timestamp)) {
            _markPrice = price;
            _markPostedAt = block.timestamp;
        } catch {}
    }

    // Requests

    function donateCollateral(uint256 actorSeed, uint256 amountSeed) external tracked("donateCollateral") {
        address donor = _actor(actorSeed);
        uint256 amount = bound(amountSeed, 1, 100 * 10 ** COLLATERAL.decimals());
        _give(COLLATERAL, donor, amount);
        uint256 balanceBefore = COLLATERAL.balanceOf(donor);
        vm.prank(donor);
        COLLATERAL.safeTransfer(address(MARKET), amount);
        if (COLLATERAL.balanceOf(donor) + amount != balanceBefore) collateralMovementMismatch = true;
        unsolicitedCollateral += amount;
        _collateralIn = amount;
    }

    function requestLoan(
        uint256 actorSeed,
        uint256 valueSeed,
        uint256 strikeSeed,
        uint256 termSeed,
        uint256 principalSeed,
        uint256 premiumSeed,
        bool refreshMark
    ) external tracked("requestLoan") {
        if (refreshMark && _markPrice != 0) _postMark(_markPrice);
        if (_markPrice == 0) return;

        IFloorMarket.Params memory p = MARKET.params();
        address borrower = _actor(actorSeed);
        // Collateral worth 100 to 20,000 USD at the mark; strike, term and principal straddle their limits.
        uint256 collateral = bound(valueSeed, 100, 20_000) * USDC_UNIT * SCALE / _markPrice;
        uint256 strike = _markPrice * bound(strikeSeed, 6000, 10_500) / BPS;
        uint64 expiry = uint64(block.timestamp + bound(termSeed, p.minTerm / 2, uint256(p.maxTerm) + 1 hours));
        uint256 cap = FloorMath.maxRepayment(FloorMath.floorValue(collateral, strike, SCALE), p.bufferBps);
        uint256 principal = cap * bound(principalSeed, 100, 10_050) / BPS;
        uint256 maxPremium = principal * bound(premiumSeed, 0, 11_000) / BPS;
        if (collateral == 0) return;

        _requestLoan(borrower, collateral, strike, expiry, principal, maxPremium);
    }

    function _requestLoan(
        address borrower,
        uint256 collateral,
        uint256 strike,
        uint64 expiry,
        uint256 principal,
        uint256 maxPremium
    ) internal {
        uint256 borrowCap = MARKET.params().borrowCap;
        _give(COLLATERAL, borrower, collateral);
        uint256 balanceBefore = COLLATERAL.balanceOf(borrower);
        vm.startPrank(borrower);
        COLLATERAL.forceApprove(address(MARKET), collateral);
        try MARKET.requestLoan(collateral, strike, expiry, principal, maxPremium) returns (uint256 id) {
            _ids.push(id);
            _lastRequestStatus[id] = IFloorMarket.RequestStatus.Pending;
            IFloorMarket.Request memory r = MARKET.getRequest(id);
            _collateralIn = collateral;
            if (
                r.collateral != collateral || r.borrower != borrower
                    || COLLATERAL.balanceOf(borrower) + collateral != balanceBefore
            ) collateralMovementMismatch = true;
            if (MARKET.outstandingPrincipal() + MARKET.reservedPrincipal() > borrowCap) {
                borrowCapBreached = true;
            }
        } catch {}
        vm.stopPrank();
    }

    function fundLoan(uint256 idSeed, uint256 premiumSeed, uint256 variant) external tracked("fundLoan") {
        if (_ids.length == 0) return;
        uint256 id = _id(idSeed);
        IFloorMarket.Request memory r = MARKET.getRequest(id);
        variant = bound(variant, 0, FILL_VARIANTS - 1);
        if (variant == 13 && (!_hasLastFill || id == _lastFill.requestId)) return;

        bytes32 executionId = bytes32(++_executionNonce);
        IHedgeAttestor.Fill memory fill = IHedgeAttestor.Fill({
            market: address(MARKET),
            requestId: id,
            venue: bytes32("SIM"),
            underlying: UNDERLYING,
            strike: r.strike,
            expiry: r.expiry,
            quantity: r.collateral,
            premium: r.maxPremium * bound(premiumSeed, 0, BPS) / BPS,
            venueRef: simulatedPurchaseId(address(MARKET), id),
            executionId: executionId,
            validUntil: uint64(block.timestamp + 60),
            signerSetEpoch: ATTESTOR.signerSetEpoch()
        });
        if (variant == 5) fill.quantity += 1;
        if (variant == 16) fill.strike += 1;
        if (variant == 17) {
            if (r.maxPremium < r.principal) return;
            fill.premium = r.principal;
        } else if (variant < VALID_FILL_VARIANTS && fill.premium >= r.principal) {
            fill.premium = r.principal - 1;
        }
        if (variant == 6) fill.expiry += 1;
        if (variant == 7) fill.underlying = bytes32("WRONG");
        if (variant == 8) fill.quantity -= 1;
        if (variant == 9) fill.premium = r.maxPremium + 1;
        if (variant == 10) fill.validUntil = uint64(block.timestamp - 1);
        if (variant == 12) fill.executionId = bytes32(0);
        if (variant == 13) fill.executionId = _lastFill.executionId;
        if (variant == 14) --fill.signerSetEpoch;
        if (variant == 15) fill.market = address(this);

        bytes32 digest = ATTESTOR.fillDigest(fill);
        bytes[] memory signatures = _sign(digest, variant == 11);
        address treasury = MARKET.hedgeTreasury();
        uint256 treasuryBefore = USDC.balanceOf(treasury);

        try MARKET.fundLoan(id, fill, signatures) {
            if (variant >= VALID_FILL_VARIANTS) invalidFillAccepted = true;
            _recordFunding(fill, digest);
            uint256 premiumPaid = USDC.balanceOf(treasury) - treasuryBefore;
            if (premiumPaid > r.maxPremium || premiumPaid >= r.principal) premiumBoundBroken = true;
            _lastFill = fill;
            _hasLastFill = true;
        } catch {}
    }

    function replayFill() external tracked("replayFill") {
        if (!_hasLastFill) return;
        IHedgeAttestor.Fill memory fill = _lastFill;
        bytes32 digest = ATTESTOR.fillDigest(fill);
        try MARKET.fundLoan(fill.requestId, fill, _sign(digest, false)) {
            _recordFunding(fill, digest);
        } catch {}
    }

    function _recordFunding(IHedgeAttestor.Fill memory fill, bytes32 digest) internal {
        if (++fundedCount[fill.requestId] > 1) requestFundedTwice = true;
        if (++fillFundedCount[digest] > 1) fillUsedTwice = true;
        if (++executionFundedCount[fill.venue][fill.executionId] > 1) executionUsedTwice = true;
    }

    function rejectRequest(uint256 idSeed, uint256 signerSeed) external tracked("rejectRequest") {
        if (_ids.length == 0) return;
        uint256 id = _id(idSeed);
        IFloorMarket.Request memory r = MARKET.getRequest(id);
        uint256 creditBefore = MARKET.claimableCollateral(r.borrower);
        address signer = vm.addr(_keys[signerSeed % SIGNER_KEY_COUNT]);
        bool authorized = ATTESTOR.isSigner(signer) && r.status == IFloorMarket.RequestStatus.Pending;
        vm.prank(signer);
        try MARKET.rejectRequest(id) {
            if (!authorized) illegalTransition = true;
            _recordCollateralCredit(id, r, creditBefore);
        } catch {
            if (authorized) illegalTransition = true;
        }
    }

    function cancelRequest(uint256 idSeed) external tracked("cancelRequest") {
        if (_ids.length == 0) return;
        uint256 id = _id(idSeed);
        IFloorMarket.Request memory r = MARKET.getRequest(id);
        bool timedOut = block.timestamp > uint256(r.requestedAt) + r.terms.requestTimeout;
        uint256 creditBefore = MARKET.claimableCollateral(r.borrower);
        // The handler itself is neither the borrower nor a signer.
        try MARKET.cancelRequest(id) {
            if (!timedOut) earlyExpiryAccepted = true;
            _recordCollateralCredit(id, r, creditBefore);
        } catch {
            if (timedOut && r.status == IFloorMarket.RequestStatus.Pending) expiryReverted = true;
        }
    }

    function _recordCollateralCredit(uint256 id, IFloorMarket.Request memory r, uint256 creditBefore) private {
        ++collateralExits[id];
        if (MARKET.claimableCollateral(r.borrower) != creditBefore + r.collateral) collateralMovementMismatch = true;
    }

    // Loans

    /// With `underStress`, the market is first paused and the signer set emptied, and the mark is left to age.
    function repay(uint256 idSeed, uint256 payerSeed, bool underStress) external tracked("repay") {
        if (_ids.length == 0) return;
        uint256 id = _id(idSeed);
        IFloorMarket.Request memory r = MARKET.getRequest(id);
        IFloorMarket.Loan memory loan = MARKET.getLoan(id);
        if (loan.status != IFloorMarket.LoanStatus.Active) return;

        if (underStress) {
            vm.prank(GUARDIAN);
            try MARKET.pause() {} catch {}
            _setSigners(0, 1);
        }

        address payer = _actor(payerSeed);
        _give(USDC, payer, loan.repayment);
        bool windowOpen = block.timestamp <= uint256(r.expiry) + r.terms.gracePeriod;
        uint256 creditBefore = MARKET.claimableCollateral(r.borrower);
        vm.startPrank(payer);
        USDC.forceApprove(address(MARKET), loan.repayment);
        try MARKET.repay(id) {
            if (!windowOpen) lateRepayAccepted = true;
            _recordCollateralCredit(id, r, creditBefore);
        } catch {
            if (windowOpen) repayReverted = true;
        }
        vm.stopPrank();
    }

    /// Variants 0 to 3 are well formed and succeed once the loan has expired. Variants 4 to 11 each break one
    /// rule and must never be accepted. The treasury is funded and approved in every case, so an invalid
    /// settlement can only be stopped by the market's own checks, not by a missing balance.
    function settleHedge(uint256 idSeed, uint256 priceSeed, uint256 variant) external tracked("settleHedge") {
        if (_ids.length == 0) return;
        uint256 id = _id(idSeed);
        IFloorMarket.Request memory r = MARKET.getRequest(id);
        variant = bound(variant, 0, SETTLEMENT_VARIANTS - 1);
        // Settlement prices from 30% to 150% of the strike cover both sides of the floor.
        uint256 price = r.strike * bound(priceSeed, 3000, 15_000) / BPS;
        IHedgeAttestor.Settlement memory settlement = IHedgeAttestor.Settlement({
            market: address(MARKET),
            loanId: id,
            settlementPrice: price,
            settledAt: r.expiry,
            validUntil: uint64(block.timestamp + 60),
            signerSetEpoch: ATTESTOR.signerSetEpoch()
        });
        // Both ends of the accepted range: settled exactly at expiry, and settled in the submitting block.
        if (variant == 3 && block.timestamp > r.expiry) settlement.settledAt = uint64(block.timestamp);
        if (variant == 4) settlement.loanId = id + 1;
        if (variant == 5) settlement.settledAt = r.expiry - 1;
        if (variant == 6) settlement.settledAt = uint64(block.timestamp + 1);
        if (variant == 7) settlement.validUntil = uint64(block.timestamp - 1);
        if (variant == 9) --settlement.signerSetEpoch;
        if (variant == 10) settlement.market = address(this);
        if (variant == 0 || variant == 11) settlement.settlementPrice = 0;

        address treasury = MARKET.hedgeTreasury();
        uint256 payoff = FloorMath.payoff(r.collateral, r.strike, settlement.settlementPrice, SCALE);
        _give(USDC, treasury, payoff);
        vm.startPrank(treasury);
        USDC.forceApprove(address(MARKET), payoff);
        vm.stopPrank();

        bytes[] memory signatures = _sign(ATTESTOR.settlementDigest(settlement), variant == 8 || variant == 11);
        try MARKET.settleHedge(id, settlement, signatures) {
            if (variant >= VALID_SETTLEMENT_VARIANTS) invalidSettlementAccepted = true;
            if (++settledCount[id] > 1) hedgeSettledTwice = true;
        } catch {}
    }

    function startAuction(uint256 idSeed) external tracked("startAuction") {
        if (_ids.length == 0) return;
        uint256 id = _id(idSeed);
        IFloorMarket.Request memory r = MARKET.getRequest(id);
        IFloorMarket.Loan memory loan = MARKET.getLoan(id);
        bool eligible = loan.status == IFloorMarket.LoanStatus.Active
            && block.timestamp > uint256(r.expiry) + r.terms.gracePeriod
            && (loan.hedgeSettled || block.timestamp > uint256(r.expiry) + r.terms.settlementDeadline);
        if (eligible) _eligibleAuctionId = id;
        try MARKET.startAuction(id) {
            if (!eligible) ineligibleAuctionStarted = true;
        } catch {
            _eligibleAuctionId = 0;
        }
    }

    function buy(uint256 idSeed, uint256 buyerSeed) external tracked("buy") {
        if (_ids.length == 0) return;
        uint256 id = _id(idSeed);
        IFloorMarket.Loan memory loan = MARKET.getLoan(id);
        if (loan.status != IFloorMarket.LoanStatus.Defaulted || loan.sold) return;

        address buyer = _actor(buyerSeed);
        uint256 price = MARKET.auctionPrice(id);
        _give(USDC, buyer, price);
        uint256 balanceBefore = COLLATERAL.balanceOf(buyer);
        uint256 amount = MARKET.getRequest(id).collateral;
        vm.startPrank(buyer);
        USDC.forceApprove(address(MARKET), price);
        try MARKET.buy(id) {
            _recordCollateralExit(id, buyer, balanceBefore, amount);
        } catch {}
        vm.stopPrank();
    }

    function resolve(uint256 idSeed) external tracked("resolve") {
        if (_ids.length == 0) return;
        try MARKET.resolve(_id(idSeed)) {} catch {}
    }

    function claim(uint256 actorSeed) external tracked("claim") {
        address account = _actor(actorSeed);
        bool owed = MARKET.claimable(account) != 0;
        vm.prank(account);
        try MARKET.claim() {}
        catch {
            if (owed) claimReverted = true;
        }
    }

    function claimCollateral(uint256 actorSeed) external tracked("claimCollateral") {
        address account = _actor(actorSeed);
        uint256 owed = MARKET.claimableCollateral(account);
        uint256 balanceBefore = COLLATERAL.balanceOf(account);
        vm.prank(account);
        try MARKET.claimCollateral() returns (uint256 amount) {
            _collateralOut = amount;
            if (amount != owed || COLLATERAL.balanceOf(account) != balanceBefore + owed) {
                collateralMovementMismatch = true;
            }
            if (MARKET.claimableCollateral(account) != 0) collateralMovementMismatch = true;
        } catch {
            if (owed != 0) claimReverted = true;
        }
    }

    // Time

    function warp(uint256 seed, uint256 mode, uint256 idSeed) external tracked("warp") {
        IFloorMarket.Params memory p = MARKET.params();
        mode = bound(mode, 0, 6);
        uint256 target = block.timestamp;
        if (mode == 0) target += bound(seed, 1, 120);
        if (mode == 1) target += uint256(p.requestTimeout) + 1;
        if (mode == 2) target += bound(seed, 1 hours, 4 days);
        if (mode >= 3 && _ids.length != 0) {
            IFloorMarket.Request memory r = MARKET.getRequest(_id(idSeed));
            uint256 deadline = r.expiry;
            if (mode == 4) deadline += r.terms.gracePeriod;
            if (mode == 5) deadline += r.terms.settlementDeadline;
            if (mode == 6) deadline += uint256(r.terms.gracePeriod) + r.terms.auctionDuration;
            target = deadline + bound(seed, 0, 2);
        }
        if (target > block.timestamp) vm.warp(target);
    }

    // Administration

    function pause(bool byGuardian) external tracked("pause") {
        vm.prank(byGuardian ? GUARDIAN : OWNER);
        try MARKET.pause() {} catch {}
    }

    function unpause() external tracked("unpause") {
        vm.prank(OWNER);
        try MARKET.unpause() {} catch {}
    }

    function rotateSigners(uint256 countSeed, uint256 thresholdSeed) external tracked("rotateSigners") {
        uint256 count = bound(countSeed, 0, SIGNER_KEY_COUNT);
        _setSigners(count, count == 0 ? 1 : bound(thresholdSeed, 1, count));
    }

    function _setSigners(uint256 count, uint256 newThreshold) internal {
        uint256[] memory keys = _ascendingKeys(count);
        address[] memory set = new address[](count);
        for (uint256 i = 0; i < count; ++i) {
            set[i] = vm.addr(keys[i]);
        }
        vm.prank(OWNER);
        try ATTESTOR.setSigners(set, newThreshold) {
            _signerCount = count;
            _threshold = newThreshold;
        } catch {}
    }

    /// Mode 0 withdraws a proposal. Mode 1 proposes and stops. Mode 2 proposes, then an account that was not
    /// proposed tries to accept. Mode 3 proposes and the proposed account accepts. Mode 4 has a candidate try to
    /// accept with no fresh proposal, which succeeds only if an earlier proposal for it is still standing.
    function rotateHedgeTreasury(uint256 treasurySeed, uint256 mode) external tracked("rotateHedgeTreasury") {
        address candidate = _treasuries[treasurySeed % TREASURY_COUNT];
        mode = bound(mode, 0, 4);

        if (mode < 4) {
            address proposed = mode == 0 ? address(0) : candidate;
            vm.prank(OWNER);
            try MARKET.proposeHedgeTreasury(proposed) {
                _proposedTreasury = proposed;
            } catch {}
        }
        if (mode == 2) {
            // The actors are disjoint from the candidates, so this caller is never the proposed treasury.
            vm.prank(_actor(treasurySeed));
            try MARKET.acceptHedgeTreasury() {
                treasuryHandoverBroken = true;
            } catch {}
        }
        if (mode >= 3) {
            vm.prank(candidate);
            try MARKET.acceptHedgeTreasury() {
                if (_proposedTreasury != candidate) treasuryHandoverBroken = true;
                _acceptedTreasury = candidate;
                _proposedTreasury = address(0);
            } catch {}
        }
    }

    function setParams(uint256 seed) external tracked("setParams") {
        IFloorMarket.Params memory p;
        // One draw in eight sets both values to one hour. Each is inside its own range; together they break
        // `requestTimeout < minTerm`, which a random draw would almost never do. Acceptance is flagged.
        bool incoherent = _draw(seed, 15, 0, 7) == 0;
        p.minTerm = incoherent ? uint64(1 hours) : uint64(_draw(seed, 0, 1 hours, 5 days));
        p.maxTerm = uint64(_draw(seed, 1, p.minTerm, 30 days));
        p.requestTimeout =
            incoherent ? uint64(1 hours) : uint64(_draw(seed, 2, 30, _min(1 hours, uint256(p.minTerm) - 1)));
        p.gracePeriod = uint64(_draw(seed, 3, 1 hours, 3 days));
        p.settlementDeadline = uint64(_draw(seed, 4, p.gracePeriod, 7 days));
        p.auctionDuration = uint64(_draw(seed, 5, 10 minutes, 7 days));
        p.maxMarkAge = uint64(_draw(seed, 6, 1, 1 hours));
        p.minStrikeBps = uint16(_draw(seed, 7, 1, 9500));
        p.maxStrikeBps = uint16(_draw(seed, 8, p.minStrikeBps, BPS));
        p.bufferBps = uint16(_draw(seed, 9, 0, 5000));
        p.borrowRateBps = uint16(_draw(seed, 10, 0, BPS));
        p.auctionFloorBps = uint16(_draw(seed, 11, 1, BPS));
        p.auctionStartBps = uint16(_draw(seed, 12, BPS, 2 * BPS));
        p.borrowCap = _draw(seed, 13, 0, 200_000 * USDC_UNIT);
        p.perLoanCap = _draw(seed, 14, 0, p.borrowCap);
        vm.prank(OWNER);
        try MARKET.setParams(p) {
            if (incoherent) incoherentParamsAccepted = true;
            borrowCeiling = _max(p.borrowCap, MARKET.outstandingPrincipal() + MARKET.reservedPrincipal());
        } catch {}
    }

    function setSupplyCap(uint256 seed) external tracked("setSupplyCap") {
        vm.prank(OWNER);
        try VAULT.setSupplyCap(bound(seed, 0, 500_000 * USDC_UNIT)) {} catch {}
    }

    // Views used by the invariants

    /// Largest repayment the loan's own terms allow (I4).
    function repaymentCap(uint256 id) external view returns (uint256) {
        IFloorMarket.Request memory r = MARKET.getRequest(id);
        return FloorMath.maxRepayment(FloorMath.floorValue(r.collateral, r.strike, SCALE), r.terms.bufferBps);
    }

    function ids() external view returns (uint256[] memory) {
        return _ids;
    }

    function actors() external view returns (address[] memory) {
        return _actors;
    }

    // Helpers

    function _recordCollateralExit(uint256 id, address recipient, uint256 balanceBefore, uint256 amount) internal {
        ++collateralExits[id];
        _collateralOut = amount;
        if (COLLATERAL.balanceOf(recipient) != balanceBefore + amount) collateralMovementMismatch = true;
    }

    function _actor(uint256 seed) internal view returns (address) {
        return _actors[seed % ACTOR_COUNT];
    }

    function _id(uint256 seed) internal view returns (uint256) {
        return _ids[seed % _ids.length];
    }

    function _draw(uint256 seed, uint256 index, uint256 low, uint256 high) internal pure returns (uint256) {
        return bound(uint256(keccak256(abi.encode(seed, index))), low, high);
    }

    function _min(uint256 a, uint256 b) internal pure returns (uint256) {
        return a < b ? a : b;
    }

    function _max(uint256 a, uint256 b) internal pure returns (uint256) {
        return a > b ? a : b;
    }

    function _give(IERC20Metadata token, address to, uint256 amount) internal {
        deal(address(token), to, token.balanceOf(to) + amount);
    }

    /// Signs with the first `_threshold` live signers in ascending order, or with one key outside the set.
    function _sign(bytes32 digest, bool unknownSigner) internal view returns (bytes[] memory signatures) {
        if (unknownSigner) {
            signatures = new bytes[](1);
            signatures[0] = _signature(UNKNOWN_SIGNER_KEY, digest);
            return signatures;
        }
        // With an empty set nothing can verify; one signature is still sent so the call reaches the attestor.
        uint256 count = _signerCount == 0 ? 1 : _threshold;
        uint256[] memory keys = _ascendingKeys(count);
        signatures = new bytes[](count);
        for (uint256 i = 0; i < count; ++i) {
            signatures[i] = _signature(keys[i], digest);
        }
    }

    /// First `count` keys of `_keys`, ordered by ascending address as the attestor requires.
    function _ascendingKeys(uint256 count) internal view returns (uint256[] memory keys) {
        keys = new uint256[](count);
        for (uint256 i = 0; i < count; ++i) {
            keys[i] = _keys[i];
        }
        for (uint256 i = 1; i < count; ++i) {
            for (uint256 j = i; j > 0 && vm.addr(keys[j - 1]) > vm.addr(keys[j]); --j) {
                (keys[j - 1], keys[j]) = (keys[j], keys[j - 1]);
            }
        }
    }

    function _signature(uint256 key, bytes32 digest) internal pure returns (bytes memory) {
        (uint8 v, bytes32 r, bytes32 s) = vm.sign(key, digest);
        return abi.encodePacked(r, s, v);
    }
}
