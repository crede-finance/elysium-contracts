// SPDX-License-Identifier: BUSL-1.1
pragma solidity 0.8.39;

import {FloorMath} from "../../src/libraries/FloorMath.sol";
import {Test} from "forge-std/Test.sol";

/// Exposes the library through external calls so revert paths can be asserted with vm.expectRevert.
contract FloorMathHarness {
    function priceScale(uint8 collateralDecimals, uint8 usdcDecimals) external pure returns (uint256) {
        return FloorMath.priceScale(collateralDecimals, usdcDecimals);
    }

    function maxRepayment(uint256 floorValue, uint256 bufferBps) external pure returns (uint256) {
        return FloorMath.maxRepayment(floorValue, bufferBps);
    }

    function strikeBounds(uint256 mark, uint256 minStrikeBps, uint256 maxStrikeBps)
        external
        pure
        returns (uint256, uint256)
    {
        return FloorMath.strikeBounds(mark, minStrikeBps, maxStrikeBps);
    }

    function auctionPrice(uint256 lotValue, uint16 startBps, uint16 floorBps, uint256 elapsed, uint64 duration)
        external
        pure
        returns (uint256)
    {
        return FloorMath.auctionPrice(lotValue, 1, 1, startBps, floorBps, elapsed, duration);
    }

    function waterfall(uint256 proceeds, uint256 principal, uint256 repayment)
        external
        pure
        returns (uint256, uint256, uint256, uint256)
    {
        return FloorMath.waterfall(proceeds, principal, repayment);
    }

    function lateRecovery(uint256 payoff, uint256 repayment, uint256 vaultReceived)
        external
        pure
        returns (uint256, uint256)
    {
        return FloorMath.lateRecovery(payoff, repayment, vaultReceived);
    }
}

contract FloorMathTest is Test {
    uint256 internal constant BPS = 10_000;
    uint256 internal constant YEAR = 365 days;
    // Keeps q * price below 2^256 so the tests can state exact inequalities without 512-bit arithmetic.
    uint256 internal constant MAX_AMOUNT = 1e36;
    uint256 internal constant MAX_PRICE = 1e36;

    FloorMathHarness internal harness;

    function setUp() public {
        harness = new FloorMathHarness();
    }

    function _scale(uint8 decC, uint8 decU) internal pure returns (uint256) {
        return FloorMath.priceScale(uint8(bound(decC, 0, 18)), uint8(bound(decU, 0, 18)));
    }

    // priceScale

    function testFuzz_priceScale_matchesDecimals(uint8 decC, uint8 decU) public pure {
        decC = uint8(bound(decC, 0, 18));
        decU = uint8(bound(decU, 0, 18));
        assertEq(FloorMath.priceScale(decC, decU), 10 ** (uint256(decC) + 18 - decU));
    }

    function testFuzz_priceScale_revertsAboveEighteenDecimals(uint8 decC, uint8 decU) public {
        vm.assume(decC > 18 || decU > 18);
        vm.expectRevert(abi.encodeWithSelector(FloorMath.UnsupportedDecimals.selector, decC, decU));
        harness.priceScale(decC, decU);
    }

    // Worked example from the product doc: $10,000 of collateral, 90% strike, 5% buffer.

    function test_workedExample_floorAndCap() public pure {
        uint256 scale = FloorMath.priceScale(18, 6);
        uint256 floorValue = FloorMath.floorValue(100e18, 90e18, scale);
        assertEq(floorValue, 9000e6);
        assertEq(FloorMath.maxRepayment(floorValue, 500), 8550e6);
    }

    function test_workedExample_interestRoundsUp() public pure {
        // 10,000 USDC at 10% a year for 7 days is 19.178082... USDC; the vault is owed the next unit up.
        assertEq(FloorMath.interest(10_000e6, 1000, 7 days), 19_178_083);
        assertEq(FloorMath.repayment(10_000e6, 1000, 7 days), 10_019_178_083);
        assertEq(FloorMath.interest(10_000e6, 1000, 365 days), 1000e6);
    }

    function test_workedExample_payoff() public pure {
        uint256 scale = FloorMath.priceScale(18, 6);
        assertEq(FloorMath.payoff(100e18, 90e18, 80e18, scale), 1000e6);
        assertEq(FloorMath.payoff(100e18, 90e18, 90e18, scale), 0);
        assertEq(FloorMath.payoff(100e18, 90e18, 120e18, scale), 0);
    }

    // floorValue: paid-out side, rounds down

    function testFuzz_floorValue_roundsDown(uint256 q, uint256 strike, uint8 decC, uint8 decU) public pure {
        q = bound(q, 0, MAX_AMOUNT);
        strike = bound(strike, 0, MAX_PRICE);
        uint256 scale = _scale(decC, decU);
        uint256 value = FloorMath.floorValue(q, strike, scale);
        assertLe(value * scale, q * strike);
        assertGt((value + 1) * scale, q * strike);
    }

    function testFuzz_floorValue_monotone(
        uint256 q,
        uint256 dq,
        uint256 strike,
        uint256 dStrike,
        uint8 decC,
        uint8 decU
    ) public pure {
        q = bound(q, 0, MAX_AMOUNT / 2);
        dq = bound(dq, 0, MAX_AMOUNT / 2);
        strike = bound(strike, 0, MAX_PRICE / 2);
        dStrike = bound(dStrike, 0, MAX_PRICE / 2);
        uint256 scale = _scale(decC, decU);
        uint256 base = FloorMath.floorValue(q, strike, scale);
        assertGe(FloorMath.floorValue(q + dq, strike, scale), base);
        assertGe(FloorMath.floorValue(q, strike + dStrike, scale), base);
    }

    // maxRepayment: cap on what the vault may be owed, rounds down

    function testFuzz_maxRepayment_roundsDown(uint256 floorValue, uint256 bufferBps) public pure {
        floorValue = bound(floorValue, 0, type(uint128).max);
        bufferBps = bound(bufferBps, 0, BPS);
        uint256 cap = FloorMath.maxRepayment(floorValue, bufferBps);
        assertLe(cap, floorValue);
        assertLe(cap * BPS, floorValue * (BPS - bufferBps));
        assertGt((cap + 1) * BPS, floorValue * (BPS - bufferBps));
    }

    function testFuzz_maxRepayment_revertsAboveFullBuffer(uint256 floorValue, uint256 bufferBps) public {
        bufferBps = bound(bufferBps, BPS + 1, type(uint256).max);
        vm.expectRevert(abi.encodeWithSelector(FloorMath.BpsOutOfRange.selector, bufferBps));
        harness.maxRepayment(floorValue, bufferBps);
    }

    // interest: owed to the vault, rounds up

    function testFuzz_interest_roundsUp(uint256 principal, uint256 rateBps, uint256 duration) public pure {
        principal = bound(principal, 0, type(uint128).max);
        rateBps = bound(rateBps, 0, BPS);
        duration = bound(duration, 0, 3650 days);
        uint256 owed = FloorMath.interest(principal, rateBps, duration);
        uint256 exactNumerator = principal * rateBps * duration;
        assertGe(owed * YEAR * BPS, exactNumerator);
        if (owed > 0) assertLt((owed - 1) * YEAR * BPS, exactNumerator);
        if (exactNumerator > 0) assertGt(owed, 0);
    }

    function testFuzz_interest_monotoneInDuration(uint256 principal, uint256 rateBps, uint256 duration, uint256 extra)
        public
        pure
    {
        principal = bound(principal, 0, type(uint128).max);
        rateBps = bound(rateBps, 0, BPS);
        duration = bound(duration, 0, 1825 days);
        extra = bound(extra, 0, 1825 days);
        assertGe(
            FloorMath.interest(principal, rateBps, duration + extra), FloorMath.interest(principal, rateBps, duration)
        );
    }

    function testFuzz_repayment_isPrincipalPlusInterest(uint256 principal, uint256 rateBps, uint256 duration)
        public
        pure
    {
        principal = bound(principal, 0, type(uint128).max);
        rateBps = bound(rateBps, 0, BPS);
        duration = bound(duration, 0, 3650 days);
        assertEq(
            FloorMath.repayment(principal, rateBps, duration),
            principal + FloorMath.interest(principal, rateBps, duration)
        );
    }

    // payoff: paid in by the hedge treasury on the borrower's put, rounds down

    function testFuzz_payoff_roundsDown(uint256 q, uint256 strike, uint256 settlementPrice, uint8 decC, uint8 decU)
        public
        pure
    {
        q = bound(q, 0, MAX_AMOUNT);
        strike = bound(strike, 0, MAX_PRICE);
        settlementPrice = bound(settlementPrice, 0, MAX_PRICE);
        uint256 scale = _scale(decC, decU);
        uint256 paid = FloorMath.payoff(q, strike, settlementPrice, scale);
        if (settlementPrice >= strike) {
            assertEq(paid, 0);
            return;
        }
        uint256 exactNumerator = q * (strike - settlementPrice);
        assertLe(paid * scale, exactNumerator);
        assertGt((paid + 1) * scale, exactNumerator);
    }

    function testFuzz_payoff_boundedByFloorValue(
        uint256 q,
        uint256 strike,
        uint256 settlementPrice,
        uint8 decC,
        uint8 decU
    ) public pure {
        q = bound(q, 0, MAX_AMOUNT);
        strike = bound(strike, 0, MAX_PRICE);
        settlementPrice = bound(settlementPrice, 0, MAX_PRICE);
        uint256 scale = _scale(decC, decU);
        assertLe(FloorMath.payoff(q, strike, settlementPrice, scale), FloorMath.floorValue(q, strike, scale));
        assertEq(FloorMath.payoff(q, strike, 0, scale), FloorMath.floorValue(q, strike, scale));
    }

    function testFuzz_payoff_monotoneInSettlementPrice(
        uint256 q,
        uint256 strike,
        uint256 settlementPrice,
        uint256 rise,
        uint8 decC,
        uint8 decU
    ) public pure {
        q = bound(q, 0, MAX_AMOUNT);
        strike = bound(strike, 0, MAX_PRICE);
        settlementPrice = bound(settlementPrice, 0, MAX_PRICE / 2);
        rise = bound(rise, 0, MAX_PRICE / 2);
        uint256 scale = _scale(decC, decU);
        assertLe(
            FloorMath.payoff(q, strike, settlementPrice + rise, scale),
            FloorMath.payoff(q, strike, settlementPrice, scale)
        );
    }

    // strikeBounds: the accepted band is the narrowest one, so both edges round inward

    function testFuzz_strikeBounds_roundInward(uint256 mark, uint256 minBps, uint256 maxBps) public pure {
        mark = bound(mark, 0, MAX_PRICE);
        maxBps = bound(maxBps, 0, BPS);
        minBps = bound(minBps, 0, maxBps);
        (uint256 minStrike, uint256 maxStrike) = FloorMath.strikeBounds(mark, minBps, maxBps);
        assertGe(minStrike * BPS, mark * minBps);
        assertLe(maxStrike * BPS, mark * maxBps);
        if (minStrike > 0) assertLt((minStrike - 1) * BPS, mark * minBps);
        assertGt((maxStrike + 1) * BPS, mark * maxBps);
    }

    function testFuzz_strikeBounds_revertsOnInvertedOrOversizedBand(uint256 mark, uint256 minBps, uint256 maxBps)
        public
    {
        vm.assume(minBps > maxBps || maxBps > BPS);
        vm.expectRevert(abi.encodeWithSelector(FloorMath.InvalidStrikeBand.selector, minBps, maxBps));
        harness.strikeBounds(mark, minBps, maxBps);
    }

    // lotValue and auctionPrice: owed by the auction buyer, round up

    function test_auctionPrice_keepsFractionalBasisPoints() public pure {
        assertEq(FloorMath.auctionPrice(10_000e6, 1, 1, 10_000, 9999, 5 minutes, 10 minutes), 9_999_500_000);
    }

    function test_auctionPrice_preservesFractionalLotValue() public pure {
        assertEq(FloorMath.auctionPrice(10_001, 1, 10_000, 15_000, 5000, 0, 1), 2);
    }

    function testFuzz_auctionPrice_roundsPaymentUpOnce(
        uint256 lot,
        uint16 startBps,
        uint16 floorBps,
        uint64 duration,
        uint256 elapsed
    ) public pure {
        lot = bound(lot, 0, type(uint128).max);
        startBps = uint16(bound(startBps, 10_000, 20_000));
        floorBps = uint16(bound(floorBps, 1, 10_000));
        duration = uint64(bound(duration, 1, type(uint64).max));
        elapsed = bound(elapsed, 0, duration);
        uint256 numerator = lot * (uint256(startBps) * (duration - elapsed) + uint256(floorBps) * elapsed);
        uint256 scale = 10 ** (lot % 37);
        uint256 denominator = BPS * duration * scale;
        uint256 price = FloorMath.auctionPrice(lot, 1, scale, startBps, floorBps, elapsed, duration);
        assertGe(price * denominator, numerator);
        if (price > 0) assertLt((price - 1) * denominator, numerator);
    }

    function testFuzz_lotValue_roundsUp(uint256 q, uint256 referencePrice, uint8 decC, uint8 decU) public pure {
        q = bound(q, 0, MAX_AMOUNT);
        referencePrice = bound(referencePrice, 0, MAX_PRICE);
        uint256 scale = _scale(decC, decU);
        uint256 value = FloorMath.lotValue(q, referencePrice, scale);
        assertGe(value * scale, q * referencePrice);
        if (value > 0) assertLt((value - 1) * scale, q * referencePrice);
        assertGe(value, FloorMath.floorValue(q, referencePrice, scale));
    }

    function testFuzz_auctionPrice_endpoints(uint256 lot, uint16 startBps, uint16 floorBps, uint64 duration)
        public
        pure
    {
        lot = bound(lot, 0, type(uint128).max);
        startBps = uint16(bound(startBps, 1, 2 * BPS));
        floorBps = uint16(bound(floorBps, 1, startBps));
        duration = uint64(bound(duration, 1, 30 days));
        uint256 atStart = FloorMath.auctionPrice(lot, 1, 1, startBps, floorBps, 0, duration);
        uint256 atEnd = FloorMath.auctionPrice(lot, 1, 1, startBps, floorBps, duration, duration);
        assertGe(atStart * BPS, lot * startBps);
        if (atStart > 0) assertLt((atStart - 1) * BPS, lot * startBps);
        assertGe(atEnd * BPS, lot * floorBps);
        if (atEnd > 0) assertLt((atEnd - 1) * BPS, lot * floorBps);
    }

    function testFuzz_auctionPrice_fallsThenHolds(
        uint256 lot,
        uint16 startBps,
        uint16 floorBps,
        uint64 duration,
        uint256 elapsed,
        uint256 later
    ) public pure {
        lot = bound(lot, 0, type(uint128).max);
        startBps = uint16(bound(startBps, 1, 2 * BPS));
        floorBps = uint16(bound(floorBps, 1, startBps));
        duration = uint64(bound(duration, 1, 30 days));
        elapsed = bound(elapsed, 0, 60 days);
        later = bound(later, 0, 60 days);
        uint256 price = FloorMath.auctionPrice(lot, 1, 1, startBps, floorBps, elapsed, duration);
        uint256 laterPrice = FloorMath.auctionPrice(lot, 1, 1, startBps, floorBps, elapsed + later, duration);
        uint256 floorPrice = FloorMath.auctionPrice(lot, 1, 1, startBps, floorBps, duration, duration);
        assertLe(laterPrice, price);
        assertGe(laterPrice, floorPrice);
        assertLe(price, FloorMath.auctionPrice(lot, 1, 1, startBps, floorBps, 0, duration));
        if (elapsed >= duration) assertEq(price, floorPrice);
    }

    function testFuzz_auctionPrice_revertsOnInvalidCurve(uint16 startBps, uint16 floorBps, uint64 duration) public {
        vm.assume(floorBps > startBps || duration == 0);
        vm.expectRevert(abi.encodeWithSelector(FloorMath.InvalidAuctionCurve.selector, startBps, floorBps, duration));
        harness.auctionPrice(1e6, startBps, floorBps, 0, duration);
    }

    // waterfall: principal first, then interest, then borrower surplus; nothing is created or lost

    function testFuzz_waterfall_conservesAndOrders(uint256 proceeds, uint256 principal, uint256 interestOwed)
        public
        pure
    {
        proceeds = bound(proceeds, 0, type(uint128).max);
        principal = bound(principal, 0, type(uint128).max);
        interestOwed = bound(interestOwed, 0, type(uint128).max);
        uint256 owed = principal + interestOwed;
        (uint256 principalPaid, uint256 interestPaid, uint256 surplus, uint256 badDebt) =
            FloorMath.waterfall(proceeds, principal, owed);

        assertEq(principalPaid + interestPaid + surplus, proceeds);
        assertEq(principalPaid + badDebt, principal);
        assertLe(interestPaid, interestOwed);
        if (badDebt > 0) {
            assertEq(interestPaid, 0);
            assertEq(surplus, 0);
        }
        if (surplus > 0) assertEq(principalPaid + interestPaid, owed);
        if (proceeds >= owed) assertEq(surplus, proceeds - owed);
    }

    function testFuzz_waterfall_revertsWhenRepaymentBelowPrincipal(uint256 principal, uint256 repayment) public {
        principal = bound(principal, 1, type(uint128).max);
        repayment = bound(repayment, 0, principal - 1);
        vm.expectRevert(abi.encodeWithSelector(FloorMath.RepaymentBelowPrincipal.selector, repayment, principal));
        harness.waterfall(0, principal, repayment);
    }

    // lateRecovery: a payoff that arrives after resolution tops the vault up first; nothing is created or lost

    function testFuzz_lateRecovery_conservesAndPaysVaultFirst(uint256 payoff, uint256 owed, uint256 vaultReceived)
        public
        pure
    {
        payoff = bound(payoff, 0, type(uint128).max);
        owed = bound(owed, 0, type(uint128).max);
        vaultReceived = bound(vaultReceived, 0, owed);
        (uint256 toVault, uint256 toBorrower) = FloorMath.lateRecovery(payoff, owed, vaultReceived);

        assertEq(toVault + toBorrower, payoff);
        assertLe(vaultReceived + toVault, owed);
        if (toBorrower > 0) assertEq(vaultReceived + toVault, owed);
    }

    function testFuzz_lateRecovery_revertsWhenVaultAlreadyOverpaid(uint256 owed, uint256 vaultReceived) public {
        owed = bound(owed, 0, type(uint128).max);
        vaultReceived = bound(vaultReceived, owed + 1, type(uint256).max);
        vm.expectRevert(abi.encodeWithSelector(FloorMath.VaultReceivedAboveRepayment.selector, vaultReceived, owed));
        harness.lateRecovery(0, owed, vaultReceived);
    }

    // For fixed sale proceeds and payoff, the waterfall gives the same totals with settlement before or after
    // resolution. The auction's reference price can change the sale proceeds in the first place.

    function testFuzz_lateRecovery_matchesWaterfallForSameSale(
        uint256 sale,
        uint256 payoff,
        uint256 principal,
        uint256 interestOwed
    ) public pure {
        sale = bound(sale, 0, type(uint128).max);
        payoff = bound(payoff, 0, type(uint128).max);
        principal = bound(principal, 0, type(uint128).max);
        interestOwed = bound(interestOwed, 0, type(uint128).max);
        uint256 owed = principal + interestOwed;

        (uint256 principalOnTime, uint256 interestOnTime, uint256 surplusOnTime,) =
            FloorMath.waterfall(sale + payoff, principal, owed);

        (uint256 principalEarly, uint256 interestEarly, uint256 surplusEarly,) =
            FloorMath.waterfall(sale, principal, owed);
        (uint256 toVault, uint256 toBorrower) = FloorMath.lateRecovery(payoff, owed, principalEarly + interestEarly);

        assertEq(principalEarly + interestEarly + toVault, principalOnTime + interestOnTime);
        assertEq(surplusEarly + toBorrower, surplusOnTime);
    }

    // The design claim behind the product: at or below the strike, collateral sold at the settlement
    // price plus the put payoff covers any repayment that passed the cap, up to rounding dust.

    function testFuzz_cappedRepaymentCoveredAtSettlement(
        uint256 q,
        uint256 strike,
        uint256 settlementPrice,
        uint256 bufferBps
    ) public pure {
        uint256 scale = FloorMath.priceScale(18, 6);
        q = bound(q, 1e15, 1e27);
        strike = bound(strike, 1e15, 1e24);
        settlementPrice = bound(settlementPrice, 0, strike);
        bufferBps = bound(bufferBps, 0, BPS);
        uint256 floorValue = FloorMath.floorValue(q, strike, scale);
        uint256 cap = FloorMath.maxRepayment(floorValue, bufferBps);
        uint256 collateralAtSettlement = FloorMath.floorValue(q, settlementPrice, scale);
        uint256 paid = FloorMath.payoff(q, strike, settlementPrice, scale);
        // Two independent floor operations can each drop less than one unit.
        assertGe(collateralAtSettlement + paid + 1, floorValue);
        assertGe(floorValue, cap);
    }
}
