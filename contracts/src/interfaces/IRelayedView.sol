// SPDX-License-Identifier: BUSL-1.1
pragma solidity 0.8.39;

import {IMarketView} from "./IMarketView.sol";

/// Testnet-only market view fed by allow-listed relayers. The relayer is trusted for the price and its timestamp.
///
/// Two checks limit what a faulty relayer can do with the timestamp. A mark dated after the current block is
/// rejected, so a relayer cannot pre-date a mark to keep it "fresh" beyond `maxMarkAge`. A mark must be newer than
/// the stored one, so an old observation cannot overwrite a newer one if transactions land out of order.
/// A simulated post uses both timestamp fields set to zero. The view stamps it at inclusion.
interface IRelayedView is IMarketView {
    /// A relayer was added or removed.
    /// @param relayer Relayer address.
    /// @param allowed Whether it may post marks.
    event RelayerSet(address indexed relayer, bool allowed);
    /// A relayed mark was stored. The event name carries the label required for simulated data.
    /// @param underlying Ticker.
    /// @param price USD per one whole token, 1e18 fixed point.
    /// @param coreBlock HyperCore block height reported by the relayer.
    /// @param coreTimestamp HyperCore timestamp reported by the relayer.
    /// @param relayer Poster.
    event RelayedMarkPosted(
        bytes32 indexed underlying, uint256 price, uint64 coreBlock, uint64 coreTimestamp, address indexed relayer
    );

    error NotRelayer(address caller);
    error ZeroPrice();
    error ZeroAddress();
    /// The mark is dated after the current block.
    error MarkFromFuture(uint64 coreTimestamp, uint256 blockTimestamp);
    /// The mark is not newer than the stored one.
    error MarkNotNewer(uint64 coreTimestamp, uint64 storedTimestamp);

    /// Stores a mark. Relayer only.
    /// @param underlying Ticker.
    /// @param price USD per one whole token, 1e18 fixed point; non-zero.
    /// @param coreBlock HyperCore block height of the observation.
    /// @param coreTimestamp HyperCore timestamp; newer than the stored one and not after the current block.
    /// Submit zero for both HyperCore fields to stamp a simulated observation at inclusion, with no HyperCore height.
    function postMark(bytes32 underlying, uint256 price, uint64 coreBlock, uint64 coreTimestamp) external;

    /// Adds or removes a relayer. Owner only.
    /// @param relayer Relayer address.
    /// @param allowed Whether it may post marks.
    function setRelayer(address relayer, bool allowed) external;

    /// Whether an address may post marks.
    /// @param relayer Address to check.
    /// @return True when allow-listed.
    function isRelayer(address relayer) external view returns (bool);
}
