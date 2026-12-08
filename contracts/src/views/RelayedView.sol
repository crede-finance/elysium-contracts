// SPDX-License-Identifier: BUSL-1.1
pragma solidity 0.8.39;

import {IMarketView} from "../interfaces/IMarketView.sol";
import {IRelayedView} from "../interfaces/IRelayedView.sol";
import {Ownable} from "@openzeppelin/contracts/access/Ownable.sol";
import {Ownable2Step} from "@openzeppelin/contracts/access/Ownable2Step.sol";
import {SafeCast} from "@openzeppelin/contracts/utils/math/SafeCast.sol";

/// Testnet market data with an owner-managed relayer allowlist.
contract RelayedView is IRelayedView, Ownable2Step {
    /// @inheritdoc IRelayedView
    mapping(address relayer => bool allowed) public isRelayer;
    mapping(bytes32 underlying => Mark observation) private _marks;

    constructor(address owner_) Ownable(owner_) {}

    /// @inheritdoc IMarketView
    function mark(bytes32 underlying) external view returns (Mark memory observation) {
        observation = _marks[underlying];
        require(observation.price != 0, NoMark(underlying));
    }

    /// @inheritdoc IRelayedView
    function postMark(bytes32 underlying, uint256 price, uint64 coreBlock, uint64 coreTimestamp) external {
        require(isRelayer[msg.sender], NotRelayer(msg.sender));
        require(price != 0, ZeroPrice());
        uint64 previous = _marks[underlying].coreTimestamp;
        if (coreBlock == 0 && coreTimestamp == 0) {
            // The testnet simulator stamps the actual inclusion time. Same-second
            // posts can also be estimated on a head that already contains a mark.
            coreTimestamp = SafeCast.toUint64(block.timestamp);
            require(coreTimestamp >= previous, MarkNotNewer(coreTimestamp, previous));
        } else {
            // forge-lint: disable-next-line(block-timestamp)
            require(coreTimestamp <= block.timestamp, MarkFromFuture(coreTimestamp, block.timestamp));
            require(coreTimestamp > previous, MarkNotNewer(coreTimestamp, previous));
        }

        _marks[underlying] = Mark(price, coreBlock, coreTimestamp);
        emit RelayedMarkPosted(underlying, price, coreBlock, coreTimestamp, msg.sender);
    }

    /// @inheritdoc IRelayedView
    function setRelayer(address relayer, bool allowed) external onlyOwner {
        require(relayer != address(0), ZeroAddress());
        // The next statement emits RelayerSet for this allowlist update.
        // forge-lint: disable-next-line(missing-events-access-control)
        isRelayer[relayer] = allowed;
        emit RelayerSet(relayer, allowed);
    }
}
