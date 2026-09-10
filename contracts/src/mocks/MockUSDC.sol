// SPDX-License-Identifier: MIT
pragma solidity 0.8.30;

import {Ownable} from "@openzeppelin/contracts/access/Ownable.sol";
import {ERC20} from "@openzeppelin/contracts/token/ERC20/ERC20.sol";

/// Six-decimal test USDC with owner-controlled issuance.
contract MockUSDC is ERC20, Ownable {
    constructor(address owner_) ERC20("Mock USDC", "mUSDC") Ownable(owner_) {}

    /// @notice Creates test funds for an account.
    function mint(address account, uint256 amount) external onlyOwner {
        _mint(account, amount);
    }

    /// @inheritdoc ERC20
    function decimals() public pure override returns (uint8) {
        return 6;
    }
}
