// SPDX-License-Identifier: BUSL-1.1
pragma solidity 0.8.39;

import {IHedgeAttestor} from "./interfaces/IHedgeAttestor.sol";
import {Ownable} from "@openzeppelin/contracts/access/Ownable.sol";
import {Ownable2Step} from "@openzeppelin/contracts/access/Ownable2Step.sol";
import {ECDSA} from "@openzeppelin/contracts/utils/cryptography/ECDSA.sol";
import {EIP712} from "@openzeppelin/contracts/utils/cryptography/EIP712.sol";

// The signer and signature loops are capped at maxSigners and reject invalid entries immediately.
// forge-lint: disable-start(require-revert-in-loop)

/// EIP-712 verifier for the current bounded signer set. Consumption and expiry are checked by each market.
contract HedgeAttestor is IHedgeAttestor, Ownable2Step, EIP712 {
    bytes32 private constant FILL_TYPEHASH = keccak256(
        "Fill(address market,uint256 requestId,bytes32 venue,bytes32 underlying,uint256 strike,uint64 expiry,uint256 quantity,uint256 premium,bytes32 venueRef,bytes32 executionId,uint64 validUntil,uint256 signerSetEpoch)"
    );
    bytes32 private constant SETTLEMENT_TYPEHASH = keccak256(
        "Settlement(address market,uint256 loanId,uint256 settlementPrice,uint64 settledAt,uint64 validUntil,uint256 signerSetEpoch)"
    );

    /// @inheritdoc IHedgeAttestor
    uint256 public constant maxSigners = 16;
    /// @inheritdoc IHedgeAttestor
    uint256 public threshold;
    /// @inheritdoc IHedgeAttestor
    uint256 public signerSetEpoch;
    /// @inheritdoc IHedgeAttestor
    mapping(address account => bool allowed) public isSigner;
    address[] private _signers;

    constructor(address owner_, address[] memory initialSigners, uint256 initialThreshold)
        Ownable(owner_)
        EIP712("FloorHedgeAttestor", "1")
    {
        _setSigners(initialSigners, initialThreshold);
    }

    /// @inheritdoc IHedgeAttestor
    function verifyFill(Fill calldata fill, bytes[] calldata signatures) external view returns (bytes32 digest) {
        digest = fillDigest(fill);
        _verify(digest, fill.signerSetEpoch, signatures);
    }

    /// @inheritdoc IHedgeAttestor
    function verifySettlement(Settlement calldata settlement, bytes[] calldata signatures)
        external
        view
        returns (bytes32 digest)
    {
        digest = settlementDigest(settlement);
        _verify(digest, settlement.signerSetEpoch, signatures);
    }

    /// @inheritdoc IHedgeAttestor
    function fillDigest(Fill calldata fill) public view returns (bytes32) {
        return _hashTypedDataV4(keccak256(abi.encode(FILL_TYPEHASH, fill)));
    }

    /// @inheritdoc IHedgeAttestor
    function settlementDigest(Settlement calldata settlement) public view returns (bytes32) {
        return _hashTypedDataV4(keccak256(abi.encode(SETTLEMENT_TYPEHASH, settlement)));
    }

    /// @inheritdoc IHedgeAttestor
    function setSigners(address[] calldata newSigners, uint256 newThreshold) external onlyOwner {
        _setSigners(newSigners, newThreshold);
    }

    /// @inheritdoc IHedgeAttestor
    function signers() external view returns (address[] memory) {
        return _signers;
    }

    function _setSigners(address[] memory newSigners, uint256 newThreshold) private {
        uint256 count = newSigners.length;
        require(count <= maxSigners, TooManySigners(count, maxSigners));
        require(newThreshold != 0 && (count == 0 || newThreshold <= count), InvalidThreshold(newThreshold, count));

        uint256 previousCount = _signers.length;
        for (uint256 i; i < previousCount; ++i) {
            delete isSigner[_signers[i]];
        }

        address last = address(0);
        for (uint256 i; i < count; ++i) {
            address signer = newSigners[i];
            require(signer > last, SignersNotAscending());
            isSigner[signer] = true;
            last = signer;
            if (newThreshold == 1) emit SingleSignerAttestation(signer);
        }

        _signers = newSigners;
        threshold = newThreshold;
        emit SignerSetChanged(newSigners, newThreshold, ++signerSetEpoch);
    }

    function _verify(bytes32 digest, uint256 epoch, bytes[] calldata signatures) private view {
        uint256 currentEpoch = signerSetEpoch;
        uint256 required = threshold;
        uint256 supplied = signatures.length;
        require(epoch == currentEpoch, WrongSignerSetEpoch(epoch, currentEpoch));
        // With the empty set, every recovered address fails the membership check.
        require(supplied >= required, NotEnoughSignatures(supplied, required));
        require(supplied <= maxSigners, TooManySigners(supplied, maxSigners));

        address last = address(0);
        for (uint256 i; i < supplied; ++i) {
            address signer = ECDSA.recoverCalldata(digest, signatures[i]);
            require(signer > last, SignersNotAscending());
            require(isSigner[signer], NotASigner(signer));
            last = signer;
        }
    }
}
// forge-lint: disable-end(require-revert-in-loop)
