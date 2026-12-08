// SPDX-License-Identifier: BUSL-1.1
pragma solidity 0.8.39;

import {IERC4626} from "@openzeppelin/contracts/interfaces/IERC4626.sol";

/// ERC-4626 lender vault over USDC. `totalAssets()` is idle USDC plus outstanding principal; interest counts
/// only when received. A loss lowers the share price only through `onLoss`, which emits `BadDebt`.
/// The vault has no pause: withdrawing idle, unreserved funds never depends on the market, the feed or the attestor.
///
/// Accounting. Interest is not accrued into `totalAssets()`. The share price therefore moves in two places only:
/// up when cash beyond principal arrives (`onRepaid`), down when principal is written off (`onLoss`). Interest
/// that is never paid was never counted, so forgoing it cannot lower the share price; only a principal shortfall
/// is bad debt. The cost of this simplicity is that income goes to whoever holds shares when the cash lands.
///
/// Reservations. A pending request reserves its principal, which removes it from `available()` at once. That
/// closes the race in which a lender withdraws the funds between a borrower's request and its funding, and it
/// is why a funded request can always be paid out.
///
/// Fund movement. The vault pulls from the market with `transferFrom` and checks the sender's debit and its own
/// receipt. This lets the vault assert the transferred amount at its boundary and reject fee-on-transfer tokens.
///
/// Share inflation is handled by OpenZeppelin's virtual-share offset in the implementation, not here.
interface IFloorVault is IERC4626 {
    /// The market was bound. Happens once.
    /// @param market Market address.
    event MarketSet(address indexed market);
    /// @param supplyCap New cap on total assets accepted through deposits.
    event SupplyCapSet(uint256 supplyCap);
    /// Idle USDC was set aside for a pending request.
    /// @param amount Amount reserved.
    /// @param reserved Total reserved afterwards.
    event Reserved(uint256 amount, uint256 reserved);
    /// A reservation was dropped without funding.
    /// @param amount Amount released.
    /// @param reserved Total reserved afterwards.
    event Released(uint256 amount, uint256 reserved);
    /// A reserved principal was paid out.
    /// @param borrower Receiver of principal minus premium.
    /// @param hedgeTreasury Receiver of the premium.
    /// @param principal Principal now outstanding.
    /// @param premium Part of the principal sent to the hedge treasury.
    event Disbursed(address indexed borrower, address indexed hedgeTreasury, uint256 principal, uint256 premium);
    /// Principal and interest came back.
    /// @param principal Principal removed from outstanding.
    /// @param interest Interest recognised.
    event Repaid(uint256 principal, uint256 interest);
    /// A loan closed with less than its principal. The only event after which the share price may be lower.
    /// @param principal Principal removed from outstanding.
    /// @param recovered USDC received against it.
    /// @param loss `principal - recovered`.
    event BadDebt(uint256 principal, uint256 recovered, uint256 loss);

    error NotMarket(address caller);
    error MarketAlreadySet();
    error ZeroAddress();
    error InvalidMarket(address market);
    error InsufficientIdle(uint256 requested, uint256 available);
    error ReservationExceeded(uint256 requested, uint256 reserved);
    error OutstandingExceeded(uint256 requested, uint256 outstanding);
    error PremiumNotBelowPrincipal(uint256 premium, uint256 principal);
    error NoLoss(uint256 principal, uint256 recovered);
    /// A positive deposit would round down to zero shares.
    error DepositRoundsToZeroShares(uint256 assets);
    /// A positive share redemption would round down to zero assets.
    error RedeemRoundsToZeroAssets(uint256 shares);
    /// A transfer moved a different amount than requested. Fee-on-transfer and rebasing tokens are unsupported.
    error TransferAmountMismatch(uint256 expected, uint256 actual);

    /// Binds the market. Owner only, once.
    /// @param newMarket Market address; non-zero.
    function setMarket(address newMarket) external;

    /// Sets the deposit cap. Owner only. Lowering it below current assets blocks deposits, never withdrawals.
    /// @param newSupplyCap Cap on total assets accepted through deposits, in USDC base units.
    function setSupplyCap(uint256 newSupplyCap) external;

    /// Sets idle USDC aside for a pending request. Market only.
    /// @param amount Principal to reserve; at most `available()`.
    function reserve(uint256 amount) external;

    /// Drops a reservation after a cancel or reject. Market only.
    /// @param amount Principal to release; at most `reserved()`.
    function release(uint256 amount) external;

    /// Pays out a reserved principal: `principal - premium` to the borrower and `premium` to the hedge treasury.
    /// Consumes the reservation and adds `principal` to outstanding. Market only.
    /// @param borrower Receiver of the loan proceeds.
    /// @param hedgeTreasury Receiver of the premium.
    /// @param principal Reserved principal.
    /// @param premium Premium, strictly below `principal`.
    function disburse(address borrower, address hedgeTreasury, uint256 principal, uint256 premium) external;

    /// Pulls `principal + interest` from the market and removes `principal` from outstanding. Market only.
    /// Called with `principal == 0` for a recovery that arrives after a loan has closed. By then `onLoss` has
    /// already removed the loan's whole principal from outstanding, so the recovered cash is plain income and
    /// raises the share price; passing it as principal would subtract from outstanding twice.
    /// @param principal Principal repaid.
    /// @param interest Interest or late recovery received.
    function onRepaid(uint256 principal, uint256 interest) external;

    /// Closes a loan that recovered less than its principal: pulls `recovered` from the market, removes
    /// `principal` from outstanding and emits `BadDebt`. Market only. Requiring a strict shortfall keeps the
    /// event honest: `BadDebt` is never emitted for a loan that made the vault whole on principal.
    /// @param principal Principal of the closed loan.
    /// @param recovered USDC recovered, strictly below `principal`.
    function onLoss(uint256 principal, uint256 recovered) external;

    /// Market allowed to move funds.
    /// @return Market address, or zero before binding.
    function market() external view returns (address);

    /// Principal lent out and not yet repaid or written off.
    /// @return Amount in USDC base units.
    function outstandingPrincipal() external view returns (uint256);

    /// Idle USDC set aside for pending requests.
    /// @return Amount in USDC base units.
    function reserved() external view returns (uint256);

    /// USDC held by the vault.
    /// @return Amount in USDC base units.
    function idle() external view returns (uint256);

    /// Idle USDC not reserved: the limit for withdrawals, redemptions and new reservations.
    /// @return Amount in USDC base units.
    function available() external view returns (uint256);

    /// Cap on total assets accepted through deposits.
    /// @return Amount in USDC base units.
    function supplyCap() external view returns (uint256);
}
