// SPDX-License-Identifier: MIT
pragma solidity 0.8.30;

import {IMarketView} from "../interfaces/IMarketView.sol";

/// Placeholder until the Elysium market-data precompile address and ABI are published.
contract PrecompileView is IMarketView {
    /// @inheritdoc IMarketView
    function mark(bytes32) external pure returns (Mark memory) {
        revert NotAvailable();
    }
}
