// SPDX-License-Identifier: BUSL-1.1
pragma solidity 0.8.39;

import {IFloorMarket} from "./interfaces/IFloorMarket.sol";
import {IFloorVault} from "./interfaces/IFloorVault.sol";
import {IHedgeAttestor} from "./interfaces/IHedgeAttestor.sol";
import {IMarketView} from "./interfaces/IMarketView.sol";
import {ExactTransfer} from "./libraries/ExactTransfer.sol";
import {FloorMath} from "./libraries/FloorMath.sol";
import {Ownable} from "@openzeppelin/contracts/access/Ownable.sol";
import {Ownable2Step} from "@openzeppelin/contracts/access/Ownable2Step.sol";
import {IERC20} from "@openzeppelin/contracts/token/ERC20/IERC20.sol";
import {IERC20Metadata} from "@openzeppelin/contracts/token/ERC20/extensions/IERC20Metadata.sol";
import {SafeERC20} from "@openzeppelin/contracts/token/ERC20/utils/SafeERC20.sol";
import {Pausable} from "@openzeppelin/contracts/utils/Pausable.sol";
import {ReentrancyGuard} from "@openzeppelin/contracts/utils/ReentrancyGuard.sol";
import {SafeCast} from "@openzeppelin/contracts/utils/math/SafeCast.sol";

// Deadlines and mark freshness use Elysium block time by specification.
// forge-lint: disable-start(block-timestamp)

// Lifecycle events run under the reentrancy guard before token movement.
// forge-lint: disable-start(reentrancy-events)

/// Orchestrates fixed-term loans, hedge settlement and auctions for one specified collateral asset.
contract FloorMarket is IFloorMarket, Ownable2Step, Pausable, ReentrancyGuard {
    using ExactTransfer for IERC20;
    using SafeERC20 for IERC20;

    /// @inheritdoc IFloorMarket
    IERC20 public immutable collateralToken;
    /// @inheritdoc IFloorMarket
    IERC20 public immutable usdc;
    /// @inheritdoc IFloorMarket
    bytes32 public immutable underlying;
    /// @inheritdoc IFloorMarket
    IFloorVault public immutable vault;
    /// @inheritdoc IFloorMarket
    IHedgeAttestor public immutable attestor;
    /// @inheritdoc IFloorMarket
    uint256 public immutable priceScale;
    /// @inheritdoc IFloorMarket
    uint256 public immutable deploymentBlock;

    /// @inheritdoc IFloorMarket
    IMarketView public marketView;
    /// @inheritdoc IFloorMarket
    address public hedgeTreasury;
    /// @inheritdoc IFloorMarket
    address public pendingHedgeTreasury;
    /// @inheritdoc IFloorMarket
    address public guardian;
    /// @inheritdoc IFloorMarket
    uint256 public nextRequestId = 1;

    /// @inheritdoc IFloorMarket
    mapping(address account => uint256 amount) public claimable;
    /// @inheritdoc IFloorMarket
    mapping(address account => uint256 amount) public claimableCollateral;
    /// @inheritdoc IFloorMarket
    mapping(bytes32 digest => bool consumed) public fillUsed;
    /// @inheritdoc IFloorMarket
    mapping(bytes32 venue => mapping(bytes32 executionId => bool consumed)) public executionUsed;

    Params private _params;
    mapping(uint256 id => Request request) private _requests;
    mapping(uint256 id => Loan loan) private _loans;

    constructor(
        address owner_,
        address guardian_,
        address treasury_,
        IERC20Metadata collateral_,
        bytes32 underlying_,
        IFloorVault vault_,
        IHedgeAttestor attestor_,
        IMarketView view_,
        Params memory params_
    ) Ownable(owner_) {
        require(
            treasury_ != address(0) && address(collateral_) != address(0) && address(vault_) != address(0)
                && address(attestor_) != address(0),
            ZeroAddress()
        );
        IERC20Metadata asset = IERC20Metadata(vault_.asset());
        require(address(collateral_) != address(asset), CollateralIsVaultAsset());
        require(underlying_ != bytes32(0), EmptyUnderlying());
        require(treasury_ != address(vault_) && treasury_ != address(this), InvalidHedgeTreasury(treasury_));
        deploymentBlock = block.number;
        collateralToken = collateral_;
        usdc = asset;
        underlying = underlying_;
        vault = vault_;
        attestor = attestor_;
        priceScale = FloorMath.priceScale(collateral_.decimals(), asset.decimals());

        hedgeTreasury = treasury_;
        emit HedgeTreasurySet(treasury_);
        _setGuardian(guardian_);
        _setMarketView(view_);
        _setParams(params_);
    }

    /// @inheritdoc IFloorMarket
    function requestLoan(uint256 collateral, uint256 strike, uint64 expiry, uint256 principal, uint256 maxPremium)
        external
        nonReentrant
        whenNotPaused
        returns (uint256 requestId)
    {
        Params memory p = _params;
        _validateRequest(p, collateral, strike, expiry, principal);

        requestId = nextRequestId++;
        _requests[requestId] = Request({
            borrower: msg.sender,
            status: RequestStatus.Pending,
            requestedAt: SafeCast.toUint64(block.timestamp),
            expiry: expiry,
            collateral: collateral,
            strike: strike,
            principal: principal,
            maxPremium: maxPremium,
            terms: Terms({
                requestTimeout: p.requestTimeout,
                gracePeriod: p.gracePeriod,
                settlementDeadline: p.settlementDeadline,
                auctionDuration: p.auctionDuration,
                bufferBps: p.bufferBps,
                borrowRateBps: p.borrowRateBps,
                auctionStartBps: p.auctionStartBps,
                auctionFloorBps: p.auctionFloorBps
            })
        });

        emit LoanRequested(requestId, msg.sender, collateral, strike, expiry, principal, maxPremium);
        vault.reserve(principal);
        collateralToken.pull(msg.sender, collateral);
    }

    /// @inheritdoc IFloorMarket
    function fundLoan(uint256 requestId, IHedgeAttestor.Fill calldata fill, bytes[] calldata signatures)
        external
        nonReentrant
        whenNotPaused
    {
        require(fill.market == address(this), AttestationMarketMismatch(fill.market));
        require(block.timestamp <= fill.validUntil, AttestationExpired(fill.validUntil));
        bytes32 digest = attestor.verifyFill(fill, signatures);
        require(!fillUsed[digest], FillAlreadyUsed(digest));

        Request storage request = _pendingRequest(requestId);
        _validateFill(requestId, request, fill);
        uint256 repayment =
            FloorMath.repayment(request.principal, request.terms.borrowRateBps, request.expiry - block.timestamp);

        fillUsed[digest] = true;
        executionUsed[fill.venue][fill.executionId] = true;
        request.status = RequestStatus.Funded;
        Loan storage loan = _loans[requestId];
        loan.status = LoanStatus.Active;
        loan.fundedAt = SafeCast.toUint64(block.timestamp);
        loan.premium = fill.premium;
        loan.repayment = repayment;
        loan.fillDigest = digest;

        emit LoanFunded(requestId, digest, fill.venue, fill.executionId, fill.venueRef, fill.premium, repayment);
        vault.disburse(request.borrower, hedgeTreasury, request.principal, fill.premium);
    }

    /// @inheritdoc IFloorMarket
    function rejectRequest(uint256 requestId) external nonReentrant {
        require(attestor.isSigner(msg.sender), NotAttestorSigner(msg.sender));
        Request storage request = _pendingRequest(requestId);
        request.status = RequestStatus.Rejected;
        emit RequestRejected(requestId, msg.sender);
        _creditCollateral(requestId, request);
        vault.release(request.principal);
    }

    /// @inheritdoc IFloorMarket
    function cancelRequest(uint256 requestId) external nonReentrant {
        Request storage request = _pendingRequest(requestId);
        uint256 cutoff = _fundingCutoff(request);
        require(block.timestamp > cutoff, RequestNotTimedOut(requestId, cutoff));
        request.status = RequestStatus.Cancelled;
        emit RequestCancelled(requestId);
        _creditCollateral(requestId, request);
        vault.release(request.principal);
    }

    /// @inheritdoc IFloorMarket
    function repay(uint256 loanId) external nonReentrant {
        Loan storage loan = _activeLoan(loanId);
        Request storage request = _requests[loanId];
        uint256 cutoff = _graceEnd(request);
        require(block.timestamp <= cutoff, RepayWindowClosed(loanId, cutoff));

        uint256 repayment = loan.repayment;
        loan.status = LoanStatus.Repaid;
        loan.vaultReceived = repayment;
        _credit(request.borrower, loanId, loan.payoff);
        _creditCollateral(loanId, request);

        emit LoanRepaid(loanId, msg.sender, repayment);
        usdc.pull(msg.sender, repayment);
        _payVault(request.principal, request.principal, repayment - request.principal);
    }

    /// @inheritdoc IFloorMarket
    function settleHedge(uint256 loanId, IHedgeAttestor.Settlement calldata settlement, bytes[] calldata signatures)
        external
        nonReentrant
    {
        Loan storage loan = _loans[loanId];
        Request storage request = _requests[loanId];
        require(loan.status != LoanStatus.None, LoanNotFunded(loanId));
        require(!loan.hedgeSettled, HedgeAlreadySettled(loanId));
        require(block.timestamp >= request.expiry, NotExpired(loanId, request.expiry));
        require(settlement.market == address(this), AttestationMarketMismatch(settlement.market));
        require(
            settlement.loanId == loanId && settlement.settledAt >= request.expiry
                && settlement.settledAt <= block.timestamp,
            SettlementMismatch()
        );
        require(block.timestamp <= settlement.validUntil, AttestationExpired(settlement.validUntil));
        bytes32 digest = attestor.verifySettlement(settlement, signatures);

        uint256 payoff = FloorMath.payoff(request.collateral, request.strike, settlement.settlementPrice, priceScale);
        loan.hedgeSettled = true;
        loan.settlementPrice = settlement.settlementPrice;
        loan.payoff = payoff;

        uint256 toVault = 0;
        if (loan.status == LoanStatus.Repaid) {
            _credit(request.borrower, loanId, payoff);
        } else if (loan.status == LoanStatus.Resolved && payoff != 0) {
            uint256 toBorrower;
            (toVault, toBorrower) = FloorMath.lateRecovery(payoff, loan.repayment, loan.vaultReceived);
            loan.vaultReceived += toVault;
            _credit(request.borrower, loanId, toBorrower);
            emit LateRecovery(loanId, toVault, toBorrower);
        }

        emit HedgeSettled(loanId, digest, settlement.settlementPrice, payoff);
        usdc.pull(hedgeTreasury, payoff);
        if (toVault != 0) _payVault(0, 0, toVault);
    }

    /// @inheritdoc IFloorMarket
    function startAuction(uint256 loanId) external nonReentrant {
        Loan storage loan = _activeLoan(loanId);
        Request storage request = _requests[loanId];
        uint256 graceEnd = _graceEnd(request);
        require(block.timestamp > graceEnd, GracePeriodNotOver(loanId, graceEnd));

        uint256 referencePrice = loan.settlementPrice;
        if (!loan.hedgeSettled) {
            uint256 deadline = uint256(request.expiry) + request.terms.settlementDeadline;
            require(block.timestamp > deadline, NoReferencePrice(loanId, deadline));
            referencePrice = request.strike;
        }

        loan.status = LoanStatus.Defaulted;
        loan.referencePrice = referencePrice;
        loan.auctionStartedAt = SafeCast.toUint64(block.timestamp);
        emit AuctionStarted(loanId, referencePrice, FloorMath.lotValue(request.collateral, referencePrice, priceScale));
    }

    /// @inheritdoc IFloorMarket
    function buy(uint256 loanId) external nonReentrant returns (uint256 price) {
        price = auctionPrice(loanId);
        Loan storage loan = _loans[loanId];
        loan.sold = true;
        loan.saleProceeds = price;

        emit CollateralSold(loanId, msg.sender, price);
        usdc.pull(msg.sender, price);
        collateralToken.send(msg.sender, _requests[loanId].collateral);
    }

    /// @inheritdoc IFloorMarket
    function resolve(uint256 loanId) external nonReentrant {
        Loan storage loan = _defaultedLoan(loanId);
        require(loan.sold, NotSold(loanId));
        Request storage request = _requests[loanId];
        (uint256 principalPaid, uint256 interestPaid, uint256 surplus, uint256 badDebt) =
            FloorMath.waterfall(loan.saleProceeds + loan.payoff, request.principal, loan.repayment);

        loan.status = LoanStatus.Resolved;
        loan.vaultReceived = principalPaid + interestPaid;
        _credit(request.borrower, loanId, surplus);

        emit LoanResolved(loanId, principalPaid, interestPaid, surplus, badDebt);
        _payVault(request.principal, principalPaid, interestPaid);
    }

    /// @inheritdoc IFloorMarket
    function claim() external nonReentrant returns (uint256 amount) {
        amount = claimable[msg.sender];
        require(amount != 0, NothingToClaim(msg.sender));
        delete claimable[msg.sender];
        emit Claimed(msg.sender, amount);
        usdc.send(msg.sender, amount);
    }

    /// @inheritdoc IFloorMarket
    function claimCollateral() external nonReentrant returns (uint256 amount) {
        amount = claimableCollateral[msg.sender];
        require(amount != 0, NothingToClaim(msg.sender));
        delete claimableCollateral[msg.sender];
        emit CollateralClaimed(msg.sender, amount);
        collateralToken.send(msg.sender, amount);
    }

    /// @inheritdoc IFloorMarket
    function setParams(Params calldata newParams) external onlyOwner {
        _setParams(newParams);
    }

    /// @inheritdoc IFloorMarket
    function setMarketView(IMarketView newMarketView) external onlyOwner {
        _setMarketView(newMarketView);
    }

    /// @inheritdoc IFloorMarket
    // A zero proposal explicitly cancels the handover.
    // forge-lint: disable-next-line(missing-zero-check)
    function proposeHedgeTreasury(address newHedgeTreasury) external onlyOwner {
        require(
            newHedgeTreasury != address(vault) && newHedgeTreasury != address(this),
            InvalidHedgeTreasury(newHedgeTreasury)
        );
        pendingHedgeTreasury = newHedgeTreasury;
        emit HedgeTreasuryProposed(newHedgeTreasury);
    }

    /// @inheritdoc IFloorMarket
    function acceptHedgeTreasury() external {
        require(msg.sender == pendingHedgeTreasury, NotPendingHedgeTreasury(msg.sender));
        hedgeTreasury = msg.sender;
        // Acceptance consumes the proposal and emits HedgeTreasurySet.
        // forge-lint: disable-next-line(missing-events-access-control)
        delete pendingHedgeTreasury;
        emit HedgeTreasurySet(msg.sender);
    }

    /// @inheritdoc IFloorMarket
    function setGuardian(address newGuardian) external onlyOwner {
        _setGuardian(newGuardian);
    }

    /// @inheritdoc IFloorMarket
    function pause() external {
        require(msg.sender == guardian || msg.sender == owner(), NotGuardian(msg.sender));
        _pause();
    }

    /// @inheritdoc IFloorMarket
    function unpause() external onlyOwner {
        _unpause();
    }

    /// @inheritdoc IFloorMarket
    function getRequest(uint256 requestId) external view returns (Request memory) {
        return _requests[requestId];
    }

    /// @inheritdoc IFloorMarket
    function getLoan(uint256 loanId) external view returns (Loan memory) {
        return _loans[loanId];
    }

    /// @inheritdoc IFloorMarket
    function auctionPrice(uint256 loanId) public view returns (uint256) {
        Loan storage loan = _defaultedLoan(loanId);
        require(!loan.sold, AlreadySold(loanId));
        Request storage request = _requests[loanId];
        Terms storage terms = request.terms;
        return FloorMath.auctionPrice(
            request.collateral,
            loan.referencePrice,
            priceScale,
            terms.auctionStartBps,
            terms.auctionFloorBps,
            block.timestamp - loan.auctionStartedAt,
            terms.auctionDuration
        );
    }

    /// @inheritdoc IFloorMarket
    function params() external view returns (Params memory) {
        return _params;
    }

    /// @inheritdoc IFloorMarket
    function outstandingPrincipal() external view returns (uint256) {
        return vault.outstandingPrincipal();
    }

    /// @inheritdoc IFloorMarket
    function reservedPrincipal() external view returns (uint256) {
        return vault.reserved();
    }

    /// @inheritdoc IFloorMarket
    function paused() public view override(Pausable, IFloorMarket) returns (bool) {
        return super.paused();
    }

    function _setMarketView(IMarketView view_) private {
        require(address(view_) != address(0), ZeroAddress());
        marketView = view_;
        emit MarketViewSet(address(view_));
    }

    function _setGuardian(address guardian_) private {
        guardian = guardian_;
        emit GuardianSet(guardian_);
    }

    function _setParams(Params memory p) private {
        require(
            p.minTerm >= 1 hours && p.maxTerm <= 30 days && p.minTerm <= p.maxTerm && p.requestTimeout >= 30 seconds
                && p.requestTimeout <= 1 hours && p.requestTimeout < p.minTerm && p.gracePeriod >= 1 hours
                && p.gracePeriod <= 3 days && p.settlementDeadline >= p.gracePeriod && p.settlementDeadline <= 7 days
                && p.auctionDuration >= 10 minutes && p.auctionDuration <= 7 days && p.maxMarkAge >= 1 seconds
                && p.maxMarkAge <= 1 hours && p.minStrikeBps >= 1 && p.minStrikeBps <= p.maxStrikeBps
                && p.maxStrikeBps <= 10_000 && p.bufferBps <= 5000 && p.borrowRateBps <= 10_000
                && p.auctionStartBps >= 10_000 && p.auctionStartBps <= 20_000 && p.auctionFloorBps >= 1
                && p.auctionFloorBps <= 10_000 && p.perLoanCap <= p.borrowCap,
            InvalidParams()
        );
        _params = p;
        emit ParamsSet(p);
    }

    function _validateRequest(Params memory p, uint256 collateral, uint256 strike, uint64 expiry, uint256 principal)
        private
        view
    {
        require(collateral != 0 && principal != 0, ZeroAmount());
        uint256 term = expiry > block.timestamp ? expiry - block.timestamp : 0;
        require(term >= p.minTerm && term <= p.maxTerm, TermOutOfBounds(term, p.minTerm, p.maxTerm));

        IMarketView.Mark memory mark = marketView.mark(underlying);
        require(mark.coreTimestamp <= block.timestamp, MarkAheadOfBlock(mark.coreTimestamp, block.timestamp));
        require(block.timestamp - mark.coreTimestamp <= p.maxMarkAge, StaleMark(mark.coreTimestamp, p.maxMarkAge));
        (uint256 minStrike, uint256 maxStrike) = FloorMath.strikeBounds(mark.price, p.minStrikeBps, p.maxStrikeBps);
        require(strike >= minStrike && strike <= maxStrike, StrikeOutOfBounds(strike, minStrike, maxStrike));

        require(principal <= p.perLoanCap, PerLoanCapExceeded(principal, p.perLoanCap));
        uint256 total = vault.outstandingPrincipal() + vault.reserved() + principal;
        require(total <= p.borrowCap, BorrowCapExceeded(total, p.borrowCap));
        uint256 cap = FloorMath.maxRepayment(FloorMath.floorValue(collateral, strike, priceScale), p.bufferBps);
        uint256 repayment = FloorMath.repayment(principal, p.borrowRateBps, term);
        require(repayment <= cap, RepaymentAboveCap(repayment, cap));
    }

    function _validateFill(uint256 requestId, Request storage request, IHedgeAttestor.Fill calldata fill) private view {
        require(block.timestamp <= _fundingCutoff(request), RequestTimedOut(requestId));
        require(
            fill.requestId == requestId && fill.underlying == underlying && fill.strike == request.strike
                && fill.expiry == request.expiry,
            FillMismatch()
        );
        require(fill.quantity >= request.collateral, FillQuantityTooLow(fill.quantity, request.collateral));
        require(fill.premium <= request.maxPremium, PremiumAboveMax(fill.premium, request.maxPremium));
        require(fill.premium < request.principal, PremiumNotBelowPrincipal(fill.premium, request.principal));
        require(fill.executionId != bytes32(0), MissingExecutionId());
        require(!executionUsed[fill.venue][fill.executionId], ExecutionAlreadyUsed(fill.venue, fill.executionId));
    }

    function _pendingRequest(uint256 id) private view returns (Request storage request) {
        request = _requests[id];
        require(request.status == RequestStatus.Pending, RequestNotPending(id, request.status));
    }

    function _activeLoan(uint256 id) private view returns (Loan storage loan) {
        loan = _loans[id];
        require(loan.status == LoanStatus.Active, LoanNotActive(id, loan.status));
    }

    function _defaultedLoan(uint256 id) private view returns (Loan storage loan) {
        loan = _loans[id];
        require(loan.status == LoanStatus.Defaulted, LoanNotDefaulted(id, loan.status));
    }

    function _fundingCutoff(Request storage request) private view returns (uint256) {
        return uint256(request.requestedAt) + request.terms.requestTimeout;
    }

    function _graceEnd(Request storage request) private view returns (uint256) {
        return uint256(request.expiry) + request.terms.gracePeriod;
    }

    function _creditCollateral(uint256 requestId, Request storage request) private {
        claimableCollateral[request.borrower] += request.collateral;
        emit CollateralClaimableCredited(request.borrower, requestId, request.collateral);
    }

    function _credit(address borrower, uint256 loanId, uint256 amount) private {
        if (amount == 0) return;
        claimable[borrower] += amount;
        emit ClaimableCredited(borrower, loanId, amount);
    }

    function _payVault(uint256 principal, uint256 principalPaid, uint256 interestPaid) private {
        uint256 amount = principalPaid + interestPaid;
        if (amount != 0) usdc.forceApprove(address(vault), amount);
        if (principalPaid < principal) {
            vault.onLoss(principal, principalPaid);
        } else {
            vault.onRepaid(principal, interestPaid);
        }
    }
}
// forge-lint: disable-end(block-timestamp)
// forge-lint: disable-end(reentrancy-events)
