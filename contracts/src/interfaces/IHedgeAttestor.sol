// SPDX-License-Identifier: BUSL-1.1
pragma solidity 0.8.39;

/// Verifies EIP-712 attestations about the off-chain put: that it was bought (Fill) and how it settled
/// (Settlement). Domain: name "FloorHedgeAttestor", version "1", chainId, verifyingContract.
/// Both signed structs include the consuming market address, so markets can share an attestor safely.
///
/// The attestor checks signatures against the current signer set and its epoch. Every signer set replacement
/// advances the epoch and invalidates outstanding signatures, including signatures by retained signers. The market
/// enforces single use (fill digest, venue execution and one settlement per loan) and expiry (`validUntil`).
///
/// Threshold technique. Signatures must arrive ordered by strictly ascending signer address. One pass over the
/// array then proves the signers are distinct, with no storage writes and no nested loop: a repeated signer
/// cannot be strictly greater than itself. `maxSigners` bounds that pass.
interface IHedgeAttestor {
    /// Proof that a put was bought for a request.
    /// @param market Address of the market authorized to consume the fill.
    /// @param requestId Request the put hedges.
    /// @param venue Venue tag: "SIM" for simulated fills, "HYPERCALL" for real ones.
    /// @param underlying Ticker, for example "NVDA".
    /// @param strike Strike in 1e18 USD per token.
    /// @param expiry Option expiry, unix seconds.
    /// @param quantity Collateral base units covered; at least the request's collateral.
    /// @param premium Total premium in USDC base units.
    /// @param venueRef Settlement lookup reference. For simulated fills, this is the raw purchase ID.
    /// @param executionId Nonzero canonical id for a completed purchase, unique within its venue across accounts.
    /// @param validUntil Last second at which the attestation may be used.
    /// @param signerSetEpoch Epoch required when verifying the signatures.
    struct Fill {
        address market;
        uint256 requestId;
        bytes32 venue;
        bytes32 underlying;
        uint256 strike;
        uint64 expiry;
        uint256 quantity;
        uint256 premium;
        bytes32 venueRef;
        bytes32 executionId;
        uint64 validUntil;
        uint256 signerSetEpoch;
    }

    /// Proof of the price a loan's put settled at.
    ///
    /// The settlement price is a fact that does not go stale, yet the struct still expires. `settleHedge` is
    /// permissionless and accepts one settlement per loan, so a signature made in error and never submitted would
    /// otherwise stay usable by anyone for as long as its signers remain in the set. A short `validUntil` bounds
    /// that window. It costs nothing in liveness: the signers that produced one settlement can produce another,
    /// which is also how a settlement is delivered late, after a loan resolved without it.
    /// @param market Address of the market authorized to consume the settlement.
    /// @param loanId Loan whose put settled.
    /// @param settlementPrice Settlement price in 1e18 USD per token.
    /// @param settledAt Settlement time, unix seconds; at or after the loan's expiry and not after submission.
    /// @param validUntil Last second at which the attestation may be used.
    /// @param signerSetEpoch Epoch required when verifying the signatures.
    struct Settlement {
        address market;
        uint256 loanId;
        uint256 settlementPrice;
        uint64 settledAt;
        uint64 validUntil;
        uint256 signerSetEpoch;
    }

    /// The signer set was replaced. An empty set disables attestation.
    /// @param signers New signer set in ascending address order.
    /// @param threshold Signatures required.
    /// @param signerSetEpoch New epoch of the signer set.
    event SignerSetChanged(address[] signers, uint256 threshold, uint256 signerSetEpoch);
    /// Emitted for each eligible signer when a threshold of one allows any one of them to attest.
    /// @param signer Signer that can attest alone.
    event SingleSignerAttestation(address indexed signer);

    error InvalidThreshold(uint256 threshold, uint256 signerCount);
    error TooManySigners(uint256 signerCount, uint256 maxSigners);
    /// Signers, or recovered signature addresses, are not strictly ascending. Also catches duplicates and zero.
    error SignersNotAscending();
    error NotEnoughSignatures(uint256 supplied, uint256 threshold);
    error NotASigner(address recovered);
    error WrongSignerSetEpoch(uint256 supplied, uint256 current);

    /// Reverts unless the epoch is current and at least `threshold` distinct current signers signed the fill.
    /// @param fill Attested fill.
    /// @param signatures 65-byte signatures ordered by ascending signer address.
    /// @return digest EIP-712 digest of the fill, bound to this chain, attestor and signed market.
    function verifyFill(Fill calldata fill, bytes[] calldata signatures) external view returns (bytes32 digest);

    /// Reverts unless the epoch is current and at least `threshold` distinct current signers signed the settlement.
    /// @param settlement Attested settlement.
    /// @param signatures 65-byte signatures ordered by ascending signer address.
    /// @return digest EIP-712 digest of the settlement, bound to this chain, attestor and signed market.
    function verifySettlement(Settlement calldata settlement, bytes[] calldata signatures)
        external
        view
        returns (bytes32 digest);

    /// EIP-712 digest a signer must sign for a fill.
    /// @param fill Fill to hash.
    /// @return EIP-712 digest.
    function fillDigest(Fill calldata fill) external view returns (bytes32);

    /// EIP-712 digest a signer must sign for a settlement.
    /// @param settlement Settlement to hash.
    /// @return EIP-712 digest.
    function settlementDigest(Settlement calldata settlement) external view returns (bytes32);

    /// Replaces the signer set. Owner only. Each successful call increments the epoch, even with identical inputs.
    /// An empty set is allowed and makes every verification revert: it is
    /// the attestation kill switch. It stops funding and settlement and cannot stop an exit path, because
    /// `repay`, `cancelRequest`, `claim` and vault withdrawals never call the attestor.
    /// @param newSigners Strictly ascending, non-zero addresses; at most `maxSigners`.
    /// @param newThreshold Between one and the signer count, or any positive value to disable with an empty set.
    function setSigners(address[] calldata newSigners, uint256 newThreshold) external;

    /// Whether an address is in the current signer set.
    /// @param account Address to check.
    /// @return True when it is a signer.
    function isSigner(address account) external view returns (bool);

    /// Current signer set in ascending address order.
    /// @return Signer addresses.
    function signers() external view returns (address[] memory);

    /// Signatures required for a valid attestation.
    /// @return Threshold.
    function threshold() external view returns (uint256);

    /// @return Current signer set epoch, initialized to one and incremented by each successful replacement.
    function signerSetEpoch() external view returns (uint256);

    /// Upper bound on the signer set, which bounds every loop in the attestor.
    /// @return Maximum signer count.
    function maxSigners() external view returns (uint256);
}
