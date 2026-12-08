// SPDX-License-Identifier: BUSL-1.1
pragma solidity 0.8.39;

/// Testnet-only probe that exercises PUSH0, MCOPY, TSTORE and TLOAD on the target chain.
/// Run the probe on the target chain before relying on transient storage in production.
contract CancunOpcodeSmoke {
    uint256 private transient _scratch;

    /// Emitted once per probe with the values observed on chain.
    /// @param transientValue Value read back from transient storage within the same call.
    /// @param copyHash Hash of the memory-to-memory copy of the input.
    event SmokeProbed(uint256 transientValue, bytes32 copyHash);

    /// Writes and reads transient storage and copies memory, then emits the observed results.
    /// @param value Value stored in transient storage and read back.
    /// @param data Payload copied memory-to-memory.
    /// @return transientValue Value read back from transient storage.
    /// @return copyHash Hash of the copied payload; equals keccak256(data) when MCOPY behaves.
    function probe(uint256 value, bytes memory data) external returns (uint256 transientValue, bytes32 copyHash) {
        _scratch = value;
        transientValue = _scratch;
        bytes memory copied = bytes.concat(data);
        copyHash = keccak256(copied);
        emit SmokeProbed(transientValue, copyHash);
    }

    /// Reads transient storage in a fresh call frame; returns zero when transient storage is cleared per transaction.
    /// @return Current transient value.
    function readTransient() external view returns (uint256) {
        return _scratch;
    }
}
