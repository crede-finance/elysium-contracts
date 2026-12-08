// SPDX-License-Identifier: BUSL-1.1
pragma solidity 0.8.39;

import {CancunOpcodeSmoke} from "../../src/smoke/CancunOpcodeSmoke.sol";
import {Test} from "forge-std/Test.sol";

contract CancunOpcodeSmokeTest is Test {
    uint8 internal constant TLOAD = 0x5c;
    uint8 internal constant TSTORE = 0x5d;
    uint8 internal constant MCOPY = 0x5e;
    uint8 internal constant PUSH0 = 0x5f;
    uint8 internal constant PUSH1 = 0x60;
    uint8 internal constant PUSH32 = 0x7f;

    CancunOpcodeSmoke internal smoke;

    function setUp() public {
        smoke = new CancunOpcodeSmoke();
    }

    function test_probe_roundTripsTransientAndCopy() public {
        bytes memory data = hex"00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff0102";
        vm.expectEmit(address(smoke));
        emit CancunOpcodeSmoke.SmokeProbed(42, keccak256(data));
        (uint256 transientValue, bytes32 copyHash) = smoke.probe(42, data);
        assertEq(transientValue, 42);
        assertEq(copyHash, keccak256(data));
    }

    function testFuzz_probe(uint256 value, bytes memory data) public {
        (uint256 transientValue, bytes32 copyHash) = smoke.probe(value, data);
        assertEq(transientValue, value);
        assertEq(copyHash, keccak256(data));
    }

    function test_runtimeContainsEveryCancunOpcode() public view {
        bytes memory code = address(smoke).code;
        assertTrue(_hasOpcode(code, PUSH0), "PUSH0 missing");
        assertTrue(_hasOpcode(code, MCOPY), "MCOPY missing");
        assertTrue(_hasOpcode(code, TSTORE), "TSTORE missing");
        assertTrue(_hasOpcode(code, TLOAD), "TLOAD missing");
    }

    function _hasOpcode(bytes memory code, uint8 opcode) internal pure returns (bool) {
        uint256 i = 0;
        while (i < code.length) {
            uint8 op = uint8(code[i]);
            if (op == opcode) return true;
            // PUSH1..PUSH32 carry 1..32 immediate bytes that must not be read as opcodes.
            i += op >= PUSH1 && op <= PUSH32 ? uint256(op - PUSH0) + 1 : 1;
        }
        return false;
    }

    /// forge-config: default.isolate = true
    /// forge-config: ci.isolate = true
    function test_transientClearedAcrossTransactions() public {
        smoke.probe(7, hex"01");
        assertEq(smoke.readTransient(), 0);
    }
}
