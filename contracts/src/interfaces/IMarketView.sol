// SPDX-License-Identifier: BUSL-1.1
pragma solidity 0.8.39;

/// Source of HyperCore mark prices. The market uses these prices to bound strikes at origination.
interface IMarketView {
    /// A mark with the HyperCore block height and timestamp of the observation.
    ///
    /// Sources with finer timestamps round down to whole Unix seconds so the reported mark is never newer
    /// than the original observation.
    /// @param price USD per one whole token, 1e18 fixed point.
    /// @param coreBlock HyperCore block height of the observation, or zero for simulated data.
    /// @param coreTimestamp Observation time in Unix seconds, rounded down. Simulated posts use inclusion time.
    struct Mark {
        uint256 price;
        uint64 coreBlock;
        uint64 coreTimestamp;
    }

    /// The view has no data source yet.
    error NotAvailable();
    /// No mark has been recorded for the underlying.
    error NoMark(bytes32 underlying);

    /// Latest mark for an underlying. Freshness is the caller's check, not the view's: the acceptable age is a
    /// risk parameter of the consumer, and a view that hid stale data behind a revert of its own would make the
    /// swap between sources change behaviour.
    /// @param underlying Ticker as a left-aligned bytes32, for example "NVDA".
    /// @return Latest mark.
    function mark(bytes32 underlying) external view returns (Mark memory);
}
