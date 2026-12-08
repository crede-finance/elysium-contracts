// SPDX-License-Identifier: BUSL-1.1
pragma solidity 0.8.39;

import {IERC20} from "@openzeppelin/contracts/token/ERC20/IERC20.sol";
import {SafeERC20} from "@openzeppelin/contracts/token/ERC20/utils/SafeERC20.sol";
import {Math} from "@openzeppelin/contracts/utils/math/Math.sol";

/// Rejects transfers whose sender or recipient balance changes by an unexpected amount.
library ExactTransfer {
    using SafeERC20 for IERC20;

    error TransferAmountMismatch(uint256 expected, uint256 actual);

    /// Pulls tokens into this contract and checks both balances.
    function pull(IERC20 token, address payer, uint256 amount) internal {
        if (amount == 0) return;
        uint256 payerBalance = token.balanceOf(payer);
        uint256 recipientBalance = token.balanceOf(address(this));
        // Call sites supply msg.sender or the configured hedge treasury. A subsequent treasury must accept the role.
        // slither-disable-next-line arbitrary-send-erc20
        token.safeTransferFrom(payer, address(this), amount);
        checkAmounts(token, payer, address(this), payerBalance, recipientBalance, amount);
    }

    /// Sends tokens and checks both balances.
    function send(IERC20 token, address recipient, uint256 amount) internal {
        if (amount == 0) return;
        uint256 senderBalance = token.balanceOf(address(this));
        uint256 recipientBalance = token.balanceOf(recipient);
        token.safeTransfer(recipient, amount);
        checkAmounts(token, address(this), recipient, senderBalance, recipientBalance, amount);
    }

    function checkAmounts(
        IERC20 token,
        address sender,
        address recipient,
        uint256 senderBalance,
        uint256 recipientBalance,
        uint256 amount
    ) private view {
        // Callers pass a positive amount, so a balance change in the wrong direction fails as a zero delta.
        uint256 received = Math.saturatingSub(token.balanceOf(recipient), recipientBalance);
        // slither-disable-next-line incorrect-equality
        require(received == amount, TransferAmountMismatch(amount, received));
        uint256 sent = Math.saturatingSub(senderBalance, token.balanceOf(sender));
        // slither-disable-next-line incorrect-equality
        require(sent == amount, TransferAmountMismatch(amount, sent));
    }
}
