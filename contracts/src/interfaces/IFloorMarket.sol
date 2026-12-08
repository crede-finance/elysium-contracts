// SPDX-License-Identifier: BUSL-1.1
pragma solidity 0.8.39;

import {IFloorVault} from "./IFloorVault.sol";
import {IHedgeAttestor} from "./IHedgeAttestor.sol";
import {IMarketView} from "./IMarketView.sol";
import {IERC20} from "@openzeppelin/contracts/token/ERC20/IERC20.sol";

/// Fixed-term loans against one tokenized stock. A put at the borrower's strike is bought once off-chain and
/// attested, so a loan cannot be liquidated during its term.
///
///   Request: Pending -> Funded | Cancelled | Rejected
///   Loan:    Active  -> Repaid | Defaulted -> Resolved
///
/// One id space. A loan keeps the id of the request it was funded from, so `Fill.requestId`, `Settlement.loanId`
/// and every event name the same object.
///
/// Snapshotted terms. A request copies the parameters that govern its life into `Terms`. An owner change can then
/// never move a deadline, a rate or an auction curve under an open position.
///
/// Marks bound new strikes only. No function that acts on an open loan reads the market view, so a stale or wrong
/// feed can stop new loans and cannot liquidate anyone.
///
/// Exit paths. `repay`, `cancelRequest`, `claim` and `claimCollateral` read no pause flag, no mark and no attestor state. This is
/// structural (those functions do not touch them), not a list of exemptions that a later change could forget.
///
/// Pull payments. USDC owed to a borrower (auction surplus, put payoff) is credited to `claimable` and withdrawn
/// with `claim`, never pushed. Settlement and resolution therefore cannot be blocked by a receiver that reverts
/// or that the token refuses to pay. Repayment, rejection and cancellation credit collateral to
/// `claimableCollateral`, keeping repayments and reservation releases independent of collateral delivery.
///
/// Bad debt is a principal shortfall. The default waterfall pays principal, then interest, then the borrower.
/// The vault never counted unearned interest as an asset, so unpaid interest is forgone income, not a loss.
///
/// Hedge treasury. The account that pays a put's payoff is read when the settlement is recorded, not fixed per
/// loan, so a treasury key can be rotated without stranding open loans. The market pulls the payoff with
/// `transferFrom`, so whoever chooses the treasury chooses whose allowance is spent. The handover is therefore
/// two-step: the owner proposes and the new treasury itself accepts. Without the second step the owner could aim
/// the pull at any account holding a live USDC allowance to the market, such as a borrower or an auction buyer.
///
/// Decimals. The price scale is derived from both tokens' decimals once, at construction, and never re-read.
/// A token that later reported different decimals could otherwise reprice every open loan.
interface IFloorMarket {
    enum RequestStatus {
        None,
        Pending,
        Funded,
        Cancelled,
        Rejected
    }

    enum LoanStatus {
        None,
        Active,
        Repaid,
        Defaulted,
        Resolved
    }

    /// Owner-settable parameters. Range-checked on write; a change applies to new requests only.
    ///
    /// Beyond each field's own range, three relations are enforced on write:
    /// `requestTimeout < minTerm`, so the funding window of any request closes before its expiry and a loan can
    /// never be funded with a zero or negative term; `gracePeriod <= settlementDeadline`, so the wait for a
    /// settlement is never shorter than the wait for repayment and an auction cannot open at the strike the
    /// moment repayment closes; and `perLoanCap <= borrowCap`.
    /// @param minTerm Shortest allowed `expiry - block.timestamp` at request, seconds.
    /// @param maxTerm Longest allowed term at request, seconds.
    /// @param requestTimeout Seconds a request may be funded for; afterwards anyone may cancel it.
    /// @param gracePeriod Seconds after expiry during which repayment is still accepted.
    /// @param settlementDeadline Seconds after expiry after which an auction may start without a settlement.
    /// @param auctionDuration Seconds over which the auction price falls.
    /// @param maxMarkAge Oldest mark accepted at request, seconds.
    /// @param minStrikeBps Lowest strike as basis points of the mark.
    /// @param maxStrikeBps Highest strike as basis points of the mark.
    /// @param bufferBps Share of the floor value withheld from the repayment cap.
    /// @param borrowRateBps Fixed annual borrow rate.
    /// @param auctionStartBps Opening auction price as basis points of the reference value.
    /// @param auctionFloorBps Closing auction price as basis points of the reference value.
    /// @param borrowCap Cap on outstanding plus reserved principal, USDC base units.
    /// @param perLoanCap Cap on one loan's principal, USDC base units.
    struct Params {
        uint64 minTerm;
        uint64 maxTerm;
        uint64 requestTimeout;
        uint64 gracePeriod;
        uint64 settlementDeadline;
        uint64 auctionDuration;
        uint64 maxMarkAge;
        uint16 minStrikeBps;
        uint16 maxStrikeBps;
        uint16 bufferBps;
        uint16 borrowRateBps;
        uint16 auctionStartBps;
        uint16 auctionFloorBps;
        uint256 borrowCap;
        uint256 perLoanCap;
    }

    /// Parameters copied into a request so later changes cannot alter it.
    struct Terms {
        uint64 requestTimeout;
        uint64 gracePeriod;
        uint64 settlementDeadline;
        uint64 auctionDuration;
        uint16 bufferBps;
        uint16 borrowRateBps;
        uint16 auctionStartBps;
        uint16 auctionFloorBps;
    }

    /// @param borrower Owner of the collateral and receiver of the loan.
    /// @param status Request state.
    /// @param requestedAt Request time, unix seconds.
    /// @param expiry Loan and option expiry, unix seconds.
    /// @param collateral Collateral held, in collateral base units.
    /// @param strike Floor price in 1e18 USD per token.
    /// @param principal Loan principal in USDC base units; the premium is paid out of it.
    /// @param maxPremium Highest premium the borrower accepts, USDC base units.
    /// @param terms Parameters in force when the request was made.
    struct Request {
        address borrower;
        RequestStatus status;
        uint64 requestedAt;
        uint64 expiry;
        uint256 collateral;
        uint256 strike;
        uint256 principal;
        uint256 maxPremium;
        Terms terms;
    }

    /// @param status Loan state.
    /// @param hedgeSettled Whether the put's settlement has been recorded.
    /// @param sold Whether the collateral lot has been sold at auction.
    /// @param fundedAt Funding time, unix seconds.
    /// @param auctionStartedAt Auction start, unix seconds; zero before default.
    /// @param premium Premium paid to the hedge treasury out of the principal.
    /// @param repayment Principal plus interest, fixed at funding for the full term.
    /// @param settlementPrice Attested settlement price; zero until settled.
    /// @param payoff Put payoff received from the hedge treasury.
    /// @param referencePrice Auction reference: the settlement price, or the strike after the settlement deadline.
    /// @param saleProceeds USDC paid by the auction buyer.
    /// @param vaultReceived USDC passed to the vault for this loan so far.
    /// @param fillDigest Digest of the fill that funded the loan.
    struct Loan {
        LoanStatus status;
        bool hedgeSettled;
        bool sold;
        uint64 fundedAt;
        uint64 auctionStartedAt;
        uint256 premium;
        uint256 repayment;
        uint256 settlementPrice;
        uint256 payoff;
        uint256 referencePrice;
        uint256 saleProceeds;
        uint256 vaultReceived;
        bytes32 fillDigest;
    }

    event LoanRequested(
        uint256 indexed requestId,
        address indexed borrower,
        uint256 collateral,
        uint256 strike,
        uint64 expiry,
        uint256 principal,
        uint256 maxPremium
    );
    /// @param venue Venue tag from the fill; "SIM" marks a simulated hedge.
    /// @param executionId Canonical purchase execution identifier from the fill.
    /// @param venueRef Venue reference used to look up settlement.
    event LoanFunded(
        uint256 indexed requestId,
        bytes32 indexed fillDigest,
        bytes32 indexed venue,
        bytes32 executionId,
        bytes32 venueRef,
        uint256 premium,
        uint256 repayment
    );
    event RequestRejected(uint256 indexed requestId, address indexed signer);
    event RequestCancelled(uint256 indexed requestId);
    event LoanRepaid(uint256 indexed loanId, address indexed payer, uint256 repayment);
    event HedgeSettled(
        uint256 indexed loanId, bytes32 indexed settlementDigest, uint256 settlementPrice, uint256 payoff
    );
    event AuctionStarted(uint256 indexed loanId, uint256 referencePrice, uint256 lotValue);
    event CollateralSold(uint256 indexed loanId, address indexed buyer, uint256 price);
    event LoanResolved(
        uint256 indexed loanId, uint256 principalPaid, uint256 interestPaid, uint256 surplus, uint256 badDebt
    );
    /// A payoff arrived after resolution and was routed to the vault first, then the borrower.
    event LateRecovery(uint256 indexed loanId, uint256 toVault, uint256 toBorrower);
    event ClaimableCredited(address indexed account, uint256 indexed loanId, uint256 amount);
    event CollateralClaimableCredited(address indexed account, uint256 indexed requestId, uint256 amount);
    event CollateralClaimed(address indexed account, uint256 amount);
    event Claimed(address indexed account, uint256 amount);
    event ParamsSet(Params params);
    event MarketViewSet(address indexed marketView);
    /// The owner named a new hedge treasury, or cleared the proposal with the zero address. Nothing changes
    /// until the proposed account accepts.
    event HedgeTreasuryProposed(address indexed pendingHedgeTreasury);
    /// The proposed treasury accepted. It now receives premiums and pays payoffs.
    event HedgeTreasurySet(address indexed hedgeTreasury);
    event GuardianSet(address indexed guardian);

    error ZeroAddress();
    error ZeroAmount();
    error InvalidParams();
    error CollateralIsVaultAsset();
    error EmptyUnderlying();
    error InvalidHedgeTreasury(address treasury);
    error NotAttestorSigner(address caller);
    error NotGuardian(address caller);
    error NotPendingHedgeTreasury(address caller);
    error RequestNotPending(uint256 requestId, RequestStatus status);
    error LoanNotActive(uint256 loanId, LoanStatus status);
    error LoanNotDefaulted(uint256 loanId, LoanStatus status);
    error LoanNotFunded(uint256 loanId);
    error TermOutOfBounds(uint256 term, uint256 minTerm, uint256 maxTerm);
    error StaleMark(uint64 coreTimestamp, uint256 maxMarkAge);
    /// The mark is dated after the current block. `RelayedView` refuses such a mark when it is posted, but a
    /// precompile-backed view reports HyperCore's clock, which can run ahead of this chain's. The age cannot be
    /// computed, so the request fails closed with this error instead of an arithmetic panic.
    error MarkAheadOfBlock(uint64 coreTimestamp, uint256 blockTimestamp);
    error StrikeOutOfBounds(uint256 strike, uint256 minStrike, uint256 maxStrike);
    error RepaymentAboveCap(uint256 repayment, uint256 maxRepayment);
    error PerLoanCapExceeded(uint256 principal, uint256 perLoanCap);
    error BorrowCapExceeded(uint256 total, uint256 borrowCap);
    error RequestTimedOut(uint256 requestId);
    error RequestNotTimedOut(uint256 requestId, uint256 cancellableAfter);
    error FillMismatch();
    error FillQuantityTooLow(uint256 quantity, uint256 collateral);
    error PremiumAboveMax(uint256 premium, uint256 maxPremium);
    error PremiumNotBelowPrincipal(uint256 premium, uint256 principal);
    /// A fill or a settlement was submitted after its `validUntil`.
    error AttestationExpired(uint64 validUntil);
    /// The consuming market address in a fill or settlement differs from this market's address.
    error AttestationMarketMismatch(address signedMarket);
    error FillAlreadyUsed(bytes32 fillDigest);
    error MissingExecutionId();
    error ExecutionAlreadyUsed(bytes32 venue, bytes32 executionId);
    error RepayWindowClosed(uint256 loanId, uint256 closedAt);
    error NotExpired(uint256 loanId, uint64 expiry);
    error SettlementMismatch();
    error HedgeAlreadySettled(uint256 loanId);
    error GracePeriodNotOver(uint256 loanId, uint256 endsAt);
    error NoReferencePrice(uint256 loanId, uint256 availableAt);
    error AlreadySold(uint256 loanId);
    error NotSold(uint256 loanId);
    error NothingToClaim(address account);
    /// A transfer moved a different amount than requested. Fee-on-transfer and rebasing tokens are unsupported.
    error TransferAmountMismatch(uint256 expected, uint256 actual);

    /// Opens a request: pulls the collateral and reserves the principal in the vault. Blocked when paused.
    /// Requires a term within bounds, a strike within the configured share of a fresh mark, a worst-case
    /// repayment (interest from now to expiry) within the cap, and room under the per-loan and total borrow caps.
    ///
    /// The repayment cap is checked here with interest from request to expiry, the longest the loan can run.
    /// Funding happens later and fixes the repayment with interest from funding to expiry, which is never more,
    /// so a request that passed the cap cannot produce a loan above it.
    ///
    /// The borrow cap counts outstanding plus reserved principal, including this request. Funding moves principal
    /// from reserved to outstanding and leaves the sum unchanged, so funding can never breach the cap. A cap that
    /// the owner lowers below the current sum blocks new requests and leaves open positions alone.
    /// @param collateral Collateral amount in base units.
    /// @param strike Floor price in 1e18 USD per token.
    /// @param expiry Loan and option expiry, unix seconds.
    /// @param principal Principal in USDC base units; the premium is paid out of it.
    /// @param maxPremium Highest premium accepted, USDC base units.
    /// @return requestId Id of the request and of the loan it may become.
    function requestLoan(uint256 collateral, uint256 strike, uint64 expiry, uint256 principal, uint256 maxPremium)
        external
        returns (uint256 requestId);

    /// Funds a pending request against an attested fill. Callable by anyone. Blocked when paused.
    /// Requires `fill.market == address(this)`. The fill must match the request id, underlying, strike and
    /// expiry, cover at least the collateral, cost at most `maxPremium` and less than the principal, be
    /// unexpired and unused, and arrive within the timeout.
    ///
    /// The market records both the digest and the canonical (venue, executionId) of the purchase. The execution
    /// id must be nonzero and unused, even if a fresh attestation names a different request or signer epoch.
    /// Funding consumes the execution atomically and permanently. A failed funding attempt leaves it unused.
    ///
    /// Funding always precedes expiry. `requestTimeout < minTerm` holds for every parameter set and both values
    /// are taken at request time, so the funding window closes before the shortest allowed term ends. There is
    /// deliberately no separate expiry check here: it could never fail.
    /// @param requestId Request to fund.
    /// @param fill Attested fill.
    /// @param signatures Attestor signatures in ascending signer order.
    function fundLoan(uint256 requestId, IHedgeAttestor.Fill calldata fill, bytes[] calldata signatures) external;

    /// Declines a pending request: credits collateral to the borrower and releases the reservation.
    /// Attestor signers only.
    /// @param requestId Request to reject.
    function rejectRequest(uint256 requestId) external;

    /// Expires a pending request strictly after `requestedAt + requestTimeout`. Callable by anyone.
    /// Marks the request Cancelled, releases the reservation and credits collateral to the recorded borrower.
    /// Never blocked by pause, the feed or the attestor.
    /// @param requestId Request to cancel.
    function cancelRequest(uint256 requestId) external;

    /// Repays an active loan in full and credits collateral to the borrower. Callable by anyone, who pays.
    /// Open until `expiry + gracePeriod`. Never blocked by pause, the feed or the attestor. Early repayment
    /// pays the full fixed amount.
    /// @param loanId Loan to repay.
    function repay(uint256 loanId) external;

    /// Records the put's settlement after expiry and pulls the payoff from the hedge treasury. Callable by
    /// anyone, once per loan. Requires `settlement.market == address(this)`, `settlement.loanId == loanId`,
    /// `expiry <= settledAt <= now` and `now <= validUntil`. An attested zero price pays the full floor value.
    ///
    /// The payoff is computed on-chain from the attested price and the loan's own collateral and strike. The
    /// signers attest one number, the settlement price, which can be checked against the venue's public record;
    /// they never attest an amount.
    ///
    /// Routing depends on the loan's state. Repaid: credited to the borrower, who paid for the put. Active or
    /// Defaulted: held until resolution. Resolved (the loan closed without a settlement after the deadline):
    /// split by `FloorMath.lateRecovery`, vault first. For fixed sale proceeds this matches the waterfall with
    /// settlement included at resolution. The auction's reference price can change the sale proceeds.
    /// @param loanId Loan whose put settled.
    /// @param settlement Attested settlement.
    /// @param signatures Attestor signatures in ascending signer order.
    function settleHedge(uint256 loanId, IHedgeAttestor.Settlement calldata settlement, bytes[] calldata signatures)
        external;

    /// Marks an unpaid loan Defaulted and opens its auction. Callable by anyone after `expiry + gracePeriod`.
    /// The reference price is the settlement price if settled, else the strike once the settlement deadline passed.
    /// @param loanId Loan to default.
    function startAuction(uint256 loanId) external;

    /// Buys the whole collateral lot of a defaulted loan at the current auction price. Callable by anyone.
    ///
    /// There is no maximum-price argument. The price only falls with time, so a transaction included later than
    /// intended pays the same or less, and the buyer's USDC allowance already caps the spend.
    ///
    /// A lot that nobody buys at the floor price stays for sale and the loan stays Defaulted, with its principal
    /// still counted as outstanding. There is no write-off path in this version; see the spec, section 6.
    /// @param loanId Loan whose lot to buy.
    /// @return price USDC paid.
    function buy(uint256 loanId) external returns (uint256 price);

    /// Closes a defaulted loan once the lot is sold. The vault receives up to the repayment, the borrower may
    /// claim any surplus, and a principal shortfall is reported to the vault as bad debt. Callable by anyone.
    ///
    /// Proceeds are the sale price plus the put payoff if it has been recorded. No settlement check is needed:
    /// a loan becomes Defaulted only through `startAuction`, which already required a settlement or a passed
    /// settlement deadline, and neither can become false again. A payoff that arrives later is handled by
    /// `settleHedge` as a late recovery.
    /// @param loanId Loan to resolve.
    function resolve(uint256 loanId) external;

    /// Withdraws the caller's claimable USDC. Never blocked.
    /// @return amount USDC sent.
    function claim() external returns (uint256 amount);

    /// Withdraws the caller's collateral credit from repaid loans and cancelled or rejected requests.
    /// @return amount Collateral withdrawn, in collateral token base units.
    function claimCollateral() external returns (uint256 amount);

    /// Replaces the parameters. Owner only. Applies to new requests only.
    /// @param newParams Range-checked parameters.
    function setParams(Params calldata newParams) external;

    /// Points new requests at a different market view. Owner only.
    /// @param newMarketView View address; non-zero.
    function setMarketView(IMarketView newMarketView) external;

    /// Names the account that should take over as hedge treasury. Owner only. Replaces any earlier proposal;
    /// the zero address clears it. The current treasury keeps receiving premiums and paying payoffs until the
    /// proposed account calls `acceptHedgeTreasury`.
    /// @param newHedgeTreasury Proposed treasury, or zero to withdraw the proposal.
    function proposeHedgeTreasury(address newHedgeTreasury) external;

    /// Completes the handover. Callable only by the proposed treasury, which is what proves its consent to having
    /// payoffs pulled from it. The initial treasury is set at construction, when no account can yet hold an
    /// allowance to the market.
    function acceptHedgeTreasury() external;

    /// Sets the account allowed to pause. Owner only.
    /// @param newGuardian Guardian address.
    function setGuardian(address newGuardian) external;

    /// Blocks `requestLoan` and `fundLoan`. Guardian or owner.
    function pause() external;

    /// Lifts the pause. Owner only.
    function unpause() external;

    /// @param requestId Request id.
    /// @return Stored request; status `None` when unknown.
    function getRequest(uint256 requestId) external view returns (Request memory);

    /// @param loanId Loan id.
    /// @return Stored loan; status `None` when the request was never funded.
    function getLoan(uint256 loanId) external view returns (Loan memory);

    /// Current auction price of a defaulted, unsold lot.
    /// @param loanId Loan id.
    /// @return Price in USDC base units for the whole lot.
    function auctionPrice(uint256 loanId) external view returns (uint256);

    /// @param account Account to query.
    /// @return USDC the account may claim.
    function claimable(address account) external view returns (uint256);

    /// @param account Account to query.
    /// @return Collateral the account may claim.
    function claimableCollateral(address account) external view returns (uint256);

    /// @return Current parameters.
    function params() external view returns (Params memory);

    /// @return Id the next request will receive; ids start at one.
    function nextRequestId() external view returns (uint256);

    /// @return Sum of principal over Active and Defaulted loans.
    function outstandingPrincipal() external view returns (uint256);

    /// @return Sum of principal over Pending requests.
    function reservedPrincipal() external view returns (uint256);

    /// @param fillDigest EIP-712 digest of a fill.
    /// @return True once the fill has funded a loan.
    function fillUsed(bytes32 fillDigest) external view returns (bool);

    /// @param venue Canonical venue tag from the fill.
    /// @param executionId Canonical execution id from the fill.
    /// @return True once this venue purchase has funded a loan in this market.
    function executionUsed(bytes32 venue, bytes32 executionId) external view returns (bool);

    /// @return True while `requestLoan` and `fundLoan` are blocked.
    function paused() external view returns (bool);

    /// @return Collateral token.
    function collateralToken() external view returns (IERC20);

    /// @return USDC token.
    function usdc() external view returns (IERC20);

    /// @return Ticker of the collateral's underlying.
    function underlying() external view returns (bytes32);

    /// @return Lender vault.
    function vault() external view returns (IFloorVault);

    /// @return Hedge attestor.
    function attestor() external view returns (IHedgeAttestor);

    /// @return Market view used for new requests.
    function marketView() external view returns (IMarketView);

    /// @return Account that receives premiums and pays payoffs.
    function hedgeTreasury() external view returns (address);

    /// @return Account the owner proposed as the next hedge treasury; zero when there is no proposal.
    function pendingHedgeTreasury() external view returns (address);

    /// @return Block height at which this market was created.
    function deploymentBlock() external view returns (uint256);

    /// @return Divisor from `FloorMath.priceScale`, fixed at construction from both tokens' decimals.
    function priceScale() external view returns (uint256);

    /// @return Account allowed to pause.
    function guardian() external view returns (address);
}
