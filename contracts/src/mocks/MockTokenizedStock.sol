// SPDX-License-Identifier: MIT
pragma solidity 0.8.30;

import {Ownable} from "@openzeppelin/contracts/access/Ownable.sol";
import {ERC20} from "@openzeppelin/contracts/token/ERC20/ERC20.sol";

/// Mock collateral with owner-controlled issuance. The market binds the ticker separately.
contract MockTokenizedStock is ERC20, Ownable {
    constructor(address owner_, string memory name_, string memory symbol_) ERC20(name_, symbol_) Ownable(owner_) {}

    /// @notice Creates test collateral for an account.
    function mint(address account, uint256 amount) external onlyOwner {
        _mint(account, amount);
    }
}
