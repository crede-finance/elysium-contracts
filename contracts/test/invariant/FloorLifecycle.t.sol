// SPDX-License-Identifier: BUSL-1.1
pragma solidity 0.8.39;

import {FloorFixture} from "../helpers/FloorFixture.sol";
import {FloorDeployment} from "./FloorHandler.sol";
import {FloorInvariants} from "./FloorInvariants.sol";

contract FloorLifecycleTest is FloorInvariants, FloorFixture {
    function _deploy() internal override returns (FloorDeployment memory) {
        return deployFloor();
    }
}
