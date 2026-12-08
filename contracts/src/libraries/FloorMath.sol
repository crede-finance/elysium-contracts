// SPDX-License-Identifier: BUSL-1.1
pragma solidity 0.8.39;

import {Math} from "@openzeppelin/contracts/utils/math/Math.sol";

/// Unit conversions and loan arithmetic for Floor.
/// Prices are USD per one whole collateral token in 1e18 fixed point. Collateral amounts are in collateral base
/// units and USDC amounts in USDC base units. Rounding always favours the vault: amounts owed to the vault round
/// up and amounts paid out round down. Every function has exactly one rounding point.
///
/// One rounding point per function is what makes the direction provable. Converting in two steps (divide by the
/// collateral unit, then rescale from 1e18 to USDC units) rounds twice and can lose one extra unit in a direction
/// that depends on the inputs. Here a single divisor, `priceScale`, folds both conversions into one `mulDiv`,
/// which keeps the full 512-bit product and rounds once. The fuzz tests assert each result against the exact
/// inequality `result * scale <= numerator < (result + 1) * scale`, or its mirror for results that round up.
///
/// The two functions that split money, `waterfall` and `lateRecovery`, do not divide at all, so they partition
/// their input exactly and cannot create or lose a unit.
library FloorMath {
    uint256 internal constant BPS = 10_000;
    uint256 internal constant YEAR = 365 days;
    uint8 internal constant PRICE_DECIMALS = 18;
    uint8 internal constant MAX_TOKEN_DECIMALS = 18;

    error UnsupportedDecimals(uint8 collateralDecimals, uint8 usdcDecimals);
    error BpsOutOfRange(uint256 bps);
    error InvalidStrikeBand(uint256 minStrikeBps, uint256 maxStrikeBps);
    error InvalidAuctionCurve(uint256 startBps, uint256 floorBps, uint256 duration);
    error RepaymentBelowPrincipal(uint256 repayment, uint256 principal);
    error VaultReceivedAboveRepayment(uint256 vaultReceived, uint256 repayment);

    /// Divisor that turns `collateral amount * price` into USDC base units in one step.
    /// A collateral amount carries `collateralDecimals`, a price carries 18, and the result must carry
    /// `usdcDecimals`, so the product is divided by 10^(collateralDecimals + 18 - usdcDecimals). Capping both
    /// token decimals at 18 keeps the exponent between 0 and 36, so it can neither underflow nor overflow.
    /// @param collateralDecimals Decimals of the collateral token.
    /// @param usdcDecimals Decimals of USDC.
    /// @return 10^(collateralDecimals + 18 - usdcDecimals).
    function priceScale(uint8 collateralDecimals, uint8 usdcDecimals) internal pure returns (uint256) {
        require(
            collateralDecimals <= MAX_TOKEN_DECIMALS && usdcDecimals <= MAX_TOKEN_DECIMALS,
            UnsupportedDecimals(collateralDecimals, usdcDecimals)
        );
        return 10 ** (uint256(collateralDecimals) + PRICE_DECIMALS - usdcDecimals);
    }

    /// USDC value of `collateral` at `strike`.
    /// @param collateral Collateral amount in base units.
    /// @param strike Strike in 1e18 USD per token.
    /// @param scale Result of `priceScale` for the token pair.
    /// @return Value in USDC base units.
    function floorValue(uint256 collateral, uint256 strike, uint256 scale) internal pure returns (uint256) {
        // Rounds down: this bounds what the vault may lend against, so the smaller value is the safe one.
        return Math.mulDiv(collateral, strike, scale);
    }

    /// Largest repayment a loan may carry against a given floor value.
    /// @param floorValue_ Result of `floorValue`.
    /// @param bufferBps Safety buffer in basis points, at most 10,000.
    /// @return Cap in USDC base units.
    function maxRepayment(uint256 floorValue_, uint256 bufferBps) internal pure returns (uint256) {
        require(bufferBps <= BPS, BpsOutOfRange(bufferBps));
        // Rounds down: a lower cap admits fewer loans, never more.
        return Math.mulDiv(floorValue_, BPS - bufferBps, BPS);
    }

    /// Simple interest for a fixed term.
    /// @param principal Principal in USDC base units.
    /// @param borrowRateBps Annual rate in basis points.
    /// @param duration Term in seconds.
    /// @return Interest in USDC base units.
    function interest(uint256 principal, uint256 borrowRateBps, uint256 duration) internal pure returns (uint256) {
        // Rounds up: interest is owed to the vault.
        return Math.mulDiv(principal, borrowRateBps * duration, YEAR * BPS, Math.Rounding.Ceil);
    }

    /// Principal plus interest for a fixed term.
    /// @param principal Principal in USDC base units.
    /// @param borrowRateBps Annual rate in basis points.
    /// @param duration Term in seconds.
    /// @return Total owed in USDC base units.
    function repayment(uint256 principal, uint256 borrowRateBps, uint256 duration) internal pure returns (uint256) {
        return principal + interest(principal, borrowRateBps, duration);
    }

    /// Cash payoff of a put on `collateral` struck at `strike` and settled at `settlementPrice`.
    /// @param collateral Collateral amount in base units.
    /// @param strike Strike in 1e18 USD per token.
    /// @param settlementPrice Settlement price in 1e18 USD per token.
    /// @param scale Result of `priceScale` for the token pair.
    /// @return Payoff in USDC base units; zero at or above the strike.
    function payoff(uint256 collateral, uint256 strike, uint256 settlementPrice, uint256 scale)
        internal
        pure
        returns (uint256)
    {
        if (settlementPrice >= strike) return 0;
        // Rounds down: the on-chain payoff must never exceed what the venue's put actually pays.
        return Math.mulDiv(collateral, strike - settlementPrice, scale);
    }

    /// Strike range accepted for a mark.
    /// @param mark Mark price in 1e18 USD per token.
    /// @param minStrikeBps Lower bound as basis points of the mark.
    /// @param maxStrikeBps Upper bound as basis points of the mark, at most 10,000.
    /// @return minStrike Lowest accepted strike.
    /// @return maxStrike Highest accepted strike.
    function strikeBounds(uint256 mark, uint256 minStrikeBps, uint256 maxStrikeBps)
        internal
        pure
        returns (uint256 minStrike, uint256 maxStrike)
    {
        require(minStrikeBps <= maxStrikeBps && maxStrikeBps <= BPS, InvalidStrikeBand(minStrikeBps, maxStrikeBps));
        // Rounds up: the lower edge moves inward, so no strike below the configured share of the mark passes.
        minStrike = Math.mulDiv(mark, minStrikeBps, BPS, Math.Rounding.Ceil);
        // Rounds down: the upper edge moves inward, so no strike above the configured share of the mark passes.
        maxStrike = Math.mulDiv(mark, maxStrikeBps, BPS);
    }

    /// USDC value of an auction lot at the reference price.
    /// @param collateral Collateral amount in base units.
    /// @param referencePrice Reference price in 1e18 USD per token.
    /// @param scale Result of `priceScale` for the token pair.
    /// @return Value in USDC base units.
    function lotValue(uint256 collateral, uint256 referencePrice, uint256 scale) internal pure returns (uint256) {
        // Round up the reported reference value. Payment uses the exact lot value.
        return Math.mulDiv(collateral, referencePrice, scale, Math.Rounding.Ceil);
    }

    /// Dutch auction price: falls linearly from `startBps` to `floorBps` of the lot value, then holds.
    /// @param collateral Collateral amount in base units.
    /// @param referencePrice Reference price in 1e18 USD per token.
    /// @param scale Result of `priceScale` for the token pair.
    /// @param startBps Opening price as basis points of the lot value.
    /// @param floorBps Closing price as basis points of the lot value; at most `startBps`.
    /// @param elapsed Seconds since the auction started.
    /// @param duration Seconds over which the price falls; non-zero.
    /// @return Price in USDC base units for the whole lot.
    function auctionPrice(
        uint256 collateral,
        uint256 referencePrice,
        uint256 scale,
        uint16 startBps,
        uint16 floorBps,
        uint256 elapsed,
        uint64 duration
    ) internal pure returns (uint256) {
        require(floorBps <= startBps && duration != 0, InvalidAuctionCurve(startBps, floorBps, duration));
        uint256 time = Math.min(elapsed, duration);
        // Keep the basis-point fraction exact. The products fit because the curve uses uint16 bps and uint64 seconds.
        uint256 weightedBps = uint256(startBps) * duration - uint256(startBps - floorBps) * time;
        uint256 denominator = BPS * duration;
        // Carry both remainders so the lot conversion and interpolation stay exact until final payment.
        uint256 wholeLot = Math.mulDiv(collateral, referencePrice, scale);
        uint256 fractionalLot = mulmod(collateral, referencePrice, scale);
        uint256 wholePayment = Math.mulDiv(wholeLot, weightedBps, denominator);
        uint256 fractionalPayment = mulmod(wholeLot, weightedBps, denominator);
        // The scale is at most 1e36 and curve products fit within 80 bits.
        // Round the combined fraction up once, in favor of the vault.
        return wholePayment + Math.ceilDiv(fractionalPayment * scale + fractionalLot * weightedBps, scale * denominator);
    }

    /// Splits default proceeds: principal first, then interest, then surplus to the borrower.
    /// Principal ranks first because it is the only part the vault ever counted as an asset. `badDebt` is the
    /// principal shortfall alone; interest left unpaid is forgone income and is not reported as a loss.
    /// @param proceeds USDC available from the auction sale and the put payoff.
    /// @param principal Loan principal.
    /// @param repayment_ Principal plus interest owed.
    /// @return principalPaid Principal recovered for the vault.
    /// @return interestPaid Interest recovered for the vault.
    /// @return surplus Amount left for the borrower.
    /// @return badDebt Principal not recovered.
    function waterfall(uint256 proceeds, uint256 principal, uint256 repayment_)
        internal
        pure
        returns (uint256 principalPaid, uint256 interestPaid, uint256 surplus, uint256 badDebt)
    {
        require(repayment_ >= principal, RepaymentBelowPrincipal(repayment_, principal));
        // No division, so no rounding: the four outputs partition `proceeds` and `principal` exactly.
        principalPaid = Math.min(proceeds, principal);
        badDebt = principal - principalPaid;
        interestPaid = Math.min(proceeds - principalPaid, repayment_ - principal);
        surplus = proceeds - principalPaid - interestPaid;
    }

    /// Splits a put payoff that arrives after its loan was already resolved without it: the vault is topped up
    /// to the loan's full repayment first and the borrower receives the rest.
    ///
    /// For a given sale amount, the vault ends with
    /// `min(saleProceeds + payoff, repayment)` whether the payoff was part of the `waterfall` or came later through
    /// this function, and the borrower ends with the remainder either way. An auction opened before settlement
    /// uses the strike as its reference, which can change the sale proceeds.
    /// @param payoff_ Put payoff received from the hedge treasury.
    /// @param repayment_ Principal plus interest the loan owed.
    /// @param vaultReceived USDC the vault has already received for the loan; at most `repayment_`.
    /// @return toVault Amount that completes the vault's claim.
    /// @return toBorrower Amount left for the borrower.
    function lateRecovery(uint256 payoff_, uint256 repayment_, uint256 vaultReceived)
        internal
        pure
        returns (uint256 toVault, uint256 toBorrower)
    {
        require(vaultReceived <= repayment_, VaultReceivedAboveRepayment(vaultReceived, repayment_));
        // No division, so no rounding: the two outputs partition `payoff_` exactly.
        toVault = Math.min(payoff_, repayment_ - vaultReceived);
        toBorrower = payoff_ - toVault;
    }
}
