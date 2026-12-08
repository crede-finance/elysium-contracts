// SPDX-License-Identifier: BUSL-1.1
pragma solidity 0.8.39;

import {IFloorVault} from "./interfaces/IFloorVault.sol";
import {ExactTransfer} from "./libraries/ExactTransfer.sol";
import {Ownable} from "@openzeppelin/contracts/access/Ownable.sol";
import {Ownable2Step} from "@openzeppelin/contracts/access/Ownable2Step.sol";
import {IERC4626} from "@openzeppelin/contracts/interfaces/IERC4626.sol";
import {ERC20, IERC20} from "@openzeppelin/contracts/token/ERC20/ERC20.sol";
import {ERC4626} from "@openzeppelin/contracts/token/ERC20/extensions/ERC4626.sol";
import {ReentrancyGuard} from "@openzeppelin/contracts/utils/ReentrancyGuard.sol";
import {Math} from "@openzeppelin/contracts/utils/math/Math.sol";

/// A lender vault whose assets include face-value principal until a loan is repaid or resolved.
contract FloorVault is IFloorVault, ERC4626, Ownable2Step, ReentrancyGuard {
    using ExactTransfer for IERC20;

    uint8 private constant SHARE_DECIMALS_OFFSET = 3;

    /// @inheritdoc IFloorVault
    address public market;
    /// @inheritdoc IFloorVault
    uint256 public outstandingPrincipal;
    /// @inheritdoc IFloorVault
    uint256 public reserved;
    /// @inheritdoc IFloorVault
    uint256 public supplyCap;

    constructor(address owner_, IERC20 usdc_, uint256 supplyCap_)
        ERC20("Floor Vault Share", "FLOOR-USDC")
        ERC4626(usdc_)
        Ownable(owner_)
    {
        require(address(usdc_) != address(0), ZeroAddress());
        _setSupplyCap(supplyCap_);
    }

    modifier onlyMarket() {
        require(msg.sender == market, NotMarket(msg.sender));
        _;
    }

    /// @inheritdoc IFloorVault
    function setMarket(address newMarket) external onlyOwner {
        require(market == address(0), MarketAlreadySet());
        require(newMarket != address(0), ZeroAddress());
        require(newMarket != address(this), InvalidMarket(newMarket));
        market = newMarket;
        emit MarketSet(newMarket);
    }

    /// @inheritdoc IFloorVault
    function setSupplyCap(uint256 newSupplyCap) external onlyOwner {
        _setSupplyCap(newSupplyCap);
    }

    /// @inheritdoc IFloorVault
    function reserve(uint256 amount) external onlyMarket {
        uint256 liquid = available();
        require(amount <= liquid, InsufficientIdle(amount, liquid));
        reserved += amount;
        emit Reserved(amount, reserved);
    }

    /// @inheritdoc IFloorVault
    function release(uint256 amount) external onlyMarket {
        _useReservation(amount);
        emit Released(amount, reserved);
    }

    /// @inheritdoc IFloorVault
    function disburse(address borrower, address hedgeTreasury, uint256 principal, uint256 premium)
        external
        nonReentrant
        onlyMarket
    {
        require(premium < principal, PremiumNotBelowPrincipal(premium, principal));
        _useReservation(principal);
        outstandingPrincipal += principal;
        IERC20 token = IERC20(asset());
        token.send(borrower, principal - premium);
        token.send(hedgeTreasury, premium);
        emit Disbursed(borrower, hedgeTreasury, principal, premium);
    }

    /// @inheritdoc IFloorVault
    function onRepaid(uint256 principal, uint256 interest) external nonReentrant onlyMarket {
        _removePrincipal(principal);
        IERC20(asset()).pull(msg.sender, principal + interest);
        emit Repaid(principal, interest);
    }

    /// @inheritdoc IFloorVault
    function onLoss(uint256 principal, uint256 recovered) external nonReentrant onlyMarket {
        require(recovered < principal, NoLoss(principal, recovered));
        _removePrincipal(principal);
        IERC20(asset()).pull(msg.sender, recovered);
        emit BadDebt(principal, recovered, principal - recovered);
    }

    /// @inheritdoc IFloorVault
    function idle() public view returns (uint256) {
        return IERC20(asset()).balanceOf(address(this));
    }

    /// @inheritdoc IFloorVault
    function available() public view returns (uint256) {
        return idle() - reserved;
    }

    /// @inheritdoc IERC4626
    function totalAssets() public view override(ERC4626, IERC4626) returns (uint256) {
        return idle() + outstandingPrincipal;
    }

    /// @inheritdoc IERC4626
    function maxDeposit(address) public view override(ERC4626, IERC4626) returns (uint256) {
        (uint256 assets, uint256 shares) = _depositLimits();
        return shares > 0 ? assets : 0;
    }

    /// @inheritdoc IERC4626
    function maxMint(address) public view override(ERC4626, IERC4626) returns (uint256) {
        (, uint256 shares) = _depositLimits();
        return shares;
    }

    /// @inheritdoc IERC4626
    function maxWithdraw(address owner) public view override(ERC4626, IERC4626) returns (uint256) {
        return Math.min(previewRedeem(balanceOf(owner)), available());
    }

    /// @inheritdoc IERC4626
    function maxRedeem(address owner) public view override(ERC4626, IERC4626) returns (uint256) {
        uint256 shares = balanceOf(owner);
        uint256 liquid = available();
        // Share redemption requires available liquidity.
        // slither-disable-next-line incorrect-equality
        if (liquid == 0) return 0;
        uint256 assets = previewRedeem(shares);
        if (assets <= liquid) return assets > 0 ? shares : 0;
        // Round up to the first share count redeemable for liquid + 1, then exclude it.
        uint256 limit = _convertToShares(liquid + 1, Math.Rounding.Ceil) - 1;
        // Some asset amounts are skipped when one share is worth more than one base unit.
        // Round up the share cost of the largest achievable payout to avoid burning excess shares.
        return previewWithdraw(previewRedeem(limit));
    }

    function _decimalsOffset() internal pure override returns (uint8) {
        return SHARE_DECIMALS_OFFSET;
    }

    function _depositLimits() private view returns (uint256 assets, uint256 shares) {
        uint256 currentAssets = totalAssets();
        // Reserve room for the virtual asset in the ERC-4626 conversion.
        assets = Math.saturatingSub(Math.min(supplyCap, type(uint256).max - 1), currentAssets);
        // Zero is the saturating result at or above the cap, including after a donation.
        // slither-disable-next-line incorrect-equality
        if (assets == 0) return (0, 0);

        uint256 assetsWithVirtual = currentAssets + 1;
        uint256 sharesWithVirtual = totalSupply() + 10 ** uint256(SHARE_DECIMALS_OFFSET);
        uint256 shareRoom = type(uint256).max - sharesWithVirtual;
        // Compare the products before dividing. An uncapped vault can quote more shares than fit in uint256.
        (uint256 quoteHigh, uint256 quoteLow) = Math.mul512(assets, sharesWithVirtual);
        (uint256 limitHigh, uint256 limitLow) = Math.mul512(shareRoom + 1, assetsWithVirtual);
        // Compare the low words only when the high words of the same-size products match.
        // slither-disable-next-line incorrect-equality
        if (quoteHigh > limitHigh || (quoteHigh == limitHigh && quoteLow >= limitLow)) {
            // Round up to the first deposit that would issue too many shares, then exclude it.
            assets = Math.mulDiv(shareRoom + 1, assetsWithVirtual, sharesWithVirtual, Math.Rounding.Ceil) - 1;
            shares = shareRoom;
        } else {
            // Round down so minting the quoted shares fits inside the asset cap.
            shares = Math.mulDiv(assets, sharesWithVirtual, assetsWithVirtual);
        }
    }

    function _deposit(address caller, address receiver, uint256 assets, uint256 shares) internal override nonReentrant {
        // An explicit zero-amount operation remains valid. Positive deposits must issue shares.
        // slither-disable-next-line incorrect-equality
        require(assets == 0 || shares > 0, DepositRoundsToZeroShares(assets));
        IERC20(asset()).pull(caller, assets);
        _mint(receiver, shares);
        emit Deposit(caller, receiver, assets, shares);
    }

    function _withdraw(address caller, address receiver, address owner, uint256 assets, uint256 shares)
        internal
        override
        nonReentrant
    {
        // An explicit zero-amount operation remains valid.
        // slither-disable-next-line incorrect-equality
        require(shares == 0 || assets > 0, RedeemRoundsToZeroAssets(shares));
        if (caller != owner) _spendAllowance(owner, caller, shares);
        _burn(owner, shares);
        IERC20(asset()).send(receiver, assets);
        emit Withdraw(caller, receiver, owner, assets, shares);
    }

    function _setSupplyCap(uint256 newSupplyCap) private {
        supplyCap = newSupplyCap;
        emit SupplyCapSet(newSupplyCap);
    }

    function _useReservation(uint256 amount) private {
        require(amount <= reserved, ReservationExceeded(amount, reserved));
        reserved -= amount;
    }

    function _removePrincipal(uint256 principal) private {
        require(principal <= outstandingPrincipal, OutstandingExceeded(principal, outstandingPrincipal));
        outstandingPrincipal -= principal;
    }
}
