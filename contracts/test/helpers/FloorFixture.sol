// SPDX-License-Identifier: BUSL-1.1
pragma solidity 0.8.39;

import {FloorMarket} from "../../src/FloorMarket.sol";
import {FloorVault} from "../../src/FloorVault.sol";
import {HedgeAttestor} from "../../src/HedgeAttestor.sol";
import {IFloorMarket} from "../../src/interfaces/IFloorMarket.sol";
import {MockTokenizedStock} from "../../src/mocks/MockTokenizedStock.sol";
import {MockUSDC} from "../../src/mocks/MockUSDC.sol";
import {RelayedView} from "../../src/views/RelayedView.sol";
import {FloorDeployment} from "../invariant/FloorHandler.sol";
import {Test} from "forge-std/Test.sol";

abstract contract FloorFixture is Test {
    bytes32 internal constant TICKER = "MOCK";
    uint256 internal constant UNIT = 1e6;

    function deployFloor() internal returns (FloorDeployment memory d) {
        d.owner = address(this);
        d.guardian = makeAddr("guardian");
        d.relayer = makeAddr("relayer");
        d.signerKeys = new uint256[](3);
        d.signerKeys[0] = 0xA11CE;
        d.signerKeys[1] = 0xB0B;
        d.signerKeys[2] = 0xCA201;
        address[] memory signers = new address[](1);
        signers[0] = vm.addr(d.signerKeys[0]);
        d.attestor = new HedgeAttestor(d.owner, signers, 1);

        MockUSDC usdc = new MockUSDC(d.owner);
        MockTokenizedStock stock = new MockTokenizedStock(d.owner, "Mock Tokenized Stock", "mSTOCK");
        d.relayedView = new RelayedView(d.owner);
        d.relayedView.setRelayer(d.relayer, true);
        d.vault = new FloorVault(d.owner, usdc, 100_000 * UNIT);
        d.market = new FloorMarket(
            d.owner,
            d.guardian,
            makeAddr("treasury"),
            stock,
            TICKER,
            d.vault,
            d.attestor,
            d.relayedView,
            defaultParams()
        );
        d.vault.setMarket(address(d.market));
    }

    function defaultParams() internal pure returns (IFloorMarket.Params memory) {
        return IFloorMarket.Params({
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
            borrowCap: 50_000 * UNIT,
            perLoanCap: 10_000 * UNIT
        });
    }
}
