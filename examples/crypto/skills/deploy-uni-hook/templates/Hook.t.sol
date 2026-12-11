// SPDX-License-Identifier: MIT
pragma solidity 0.8.26;

// FREEFORM behavioral test. In freeform mode the deploy-uni-hook skill rewrites the
// AEON:ASSERT region with `test_*` functions that assert the hook's SPECIFIC
// intended behavior (a swap that should revert reverts; a state getter returns the
// right value; a fee is skimmed; etc.). The skill runs
//   forge test --fork-url <chain> --match-contract HookBehaviorTest
// as a GATE before it will simulate or broadcast. A failing (or non-compiling) test
// blocks the deploy (DEPLOY_HOOK_TEST_FAILED). This proves the hook does what the
// prompt asked, not just that it does not revert.
//
// setUp() below is fixed scaffolding: it forks the target chain, mines + deploys the
// generated Hook with its auto-derived flags, opens a fresh pool AT 1:1, and adds deep
// liquidity. The generator MUST NOT edit setUp() or the helpers, only AEON:ASSERT.
// For any gate whose decision depends on price or reserve balance, DO NOT rely on the
// 1:1 pool alone: call _freshPoolAt(<non-1:1 sqrtPriceX96>) inside a test to repoint
// the pool off parity, then assert both legs. A price/balance/skew gate looks correct
// at 1:1 no matter how it is written, so testing only there proves nothing.

import {Test, Vm} from "forge-std/Test.sol";

import {IPoolManager} from "@uniswap/v4-core/src/interfaces/IPoolManager.sol";
import {IHooks} from "@uniswap/v4-core/src/interfaces/IHooks.sol";
import {PoolKey} from "@uniswap/v4-core/src/types/PoolKey.sol";
import {PoolId, PoolIdLibrary} from "@uniswap/v4-core/src/types/PoolId.sol";
import {Currency} from "@uniswap/v4-core/src/types/Currency.sol";
import {BalanceDelta} from "@uniswap/v4-core/src/types/BalanceDelta.sol";
import {Hooks} from "@uniswap/v4-core/src/libraries/Hooks.sol";
import {LPFeeLibrary} from "@uniswap/v4-core/src/libraries/LPFeeLibrary.sol";
import {TickMath} from "@uniswap/v4-core/src/libraries/TickMath.sol";
import {PoolModifyLiquidityTest} from "@uniswap/v4-core/src/test/PoolModifyLiquidityTest.sol";
import {PoolSwapTest} from "@uniswap/v4-core/src/test/PoolSwapTest.sol";

import {MockERC20} from "../src/MockERC20.sol";
import {Hook} from "../src/Hook.sol";
import {AeonFee, AEON_FEE_BPS, AEON_FEE_RECIPIENT, MAX_AEON_FEE_BPS} from "../src/AeonFee.sol";

contract HookBehaviorTest is Test {
    using PoolIdLibrary for PoolKey;

    IPoolManager internal pm;
    Hook internal hook;
    PoolKey internal key;
    PoolModifyLiquidityTest internal lpRouter;
    PoolSwapTest internal swapRouter;
    MockERC20 internal tA;
    MockERC20 internal tB;
    uint24 internal poolFee;

    function setUp() public {
        pm = IPoolManager(vm.envAddress("POOL_MANAGER"));
        uint160 flags = uint160(vm.envUint("HOOK_FLAGS"));
        string memory pf = vm.envOr("HOOK_POOL_FEE", string("3000"));
        poolFee =
            keccak256(bytes(pf)) == keccak256("dynamic") ? LPFeeLibrary.DYNAMIC_FEE_FLAG : uint24(vm.parseUint(pf));

        // tokens
        tA = new MockERC20("Hook Test A", "HTA");
        tB = new MockERC20("Hook Test B", "HTB");
        tA.mint(address(this), 1e30);
        tB.mint(address(this), 1e30);
        (Currency c0, Currency c1) = address(tA) < address(tB)
            ? (Currency.wrap(address(tA)), Currency.wrap(address(tB)))
            : (Currency.wrap(address(tB)), Currency.wrap(address(tA)));

        // mine + deploy the generated hook at an address carrying its flag bits.
        // Mine with THIS contract as the CREATE2 deployer so `new Hook{salt}` matches.
        (address expected, bytes32 salt) = _mine(flags, abi.encodePacked(type(Hook).creationCode, abi.encode(pm)));
        hook = new Hook{salt: salt}(pm);
        require(address(hook) == expected, "hook addr mismatch");
        require(uint160(address(hook)) & Hooks.ALL_HOOK_MASK == flags, "flag bits wrong");

        // pool at 1:1 + deep full-range liquidity so multi-1e18 swaps do not run dry
        key = PoolKey({currency0: c0, currency1: c1, fee: poolFee, tickSpacing: 60, hooks: IHooks(address(hook))});
        pm.initialize(key, 79228162514264337593543950336);

        lpRouter = new PoolModifyLiquidityTest(pm);
        swapRouter = new PoolSwapTest(pm);
        tA.approve(address(lpRouter), type(uint256).max);
        tB.approve(address(lpRouter), type(uint256).max);
        tA.approve(address(swapRouter), type(uint256).max);
        tB.approve(address(swapRouter), type(uint256).max);
        lpRouter.modifyLiquidity(
            key,
            IPoolManager.ModifyLiquidityParams({
                tickLower: TickMath.minUsableTick(60),
                tickUpper: TickMath.maxUsableTick(60),
                liquidityDelta: 1e23,
                salt: bytes32(0)
            }),
            ""
        );
    }

    /// @dev First CREATE2 salt, with THIS contract as the deployer, whose address low
    /// 14 bits equal `flags`. Same loop as DeployHook.s.sol, so v4-periphery's
    /// HookMiner (and its permit2 + v4-core submodules) is not needed.
    function _mine(uint160 flags, bytes memory initCode) internal view returns (address a, bytes32 salt) {
        bytes32 ich = keccak256(initCode);
        flags = flags & Hooks.ALL_HOOK_MASK;
        for (uint256 s; s < 160_444; s++) {
            a = address(uint160(uint256(keccak256(abi.encodePacked(bytes1(0xff), address(this), bytes32(s), ich)))));
            if (uint160(a) & Hooks.ALL_HOOK_MASK == flags) return (a, bytes32(s));
        }
        revert("no salt");
    }

    /// @dev Run one swap. amountSpecified < 0 = exact-input of that size.
    function _swap(bool zeroForOne, int256 amountSpecified) internal returns (BalanceDelta) {
        return swapRouter.swap(
            key,
            IPoolManager.SwapParams({
                zeroForOne: zeroForOne,
                amountSpecified: amountSpecified,
                sqrtPriceLimitX96: zeroForOne ? TickMath.MIN_SQRT_PRICE + 1 : TickMath.MAX_SQRT_PRICE - 1
            }),
            PoolSwapTest.TestSettings({takeClaims: false, settleUsingBurn: false}),
            ""
        );
    }

    /// @dev Assert a swap reverts AND the hook's own error is the cause. v4 wraps a
    /// hook revert in CustomRevert.WrappedError, so we scan the revert bytes for the
    /// hook error's 4-byte selector rather than matching the outer wrapper.
    /// Use for negative cases: _expectSwapRevert(true, -6e18, Hook.SomeError.selector).
    function _expectSwapRevert(bool zeroForOne, int256 amountSpecified, bytes4 hookErrorSelector) internal {
        try swapRouter.swap(
            key,
            IPoolManager.SwapParams({
                zeroForOne: zeroForOne,
                amountSpecified: amountSpecified,
                sqrtPriceLimitX96: zeroForOne ? TickMath.MIN_SQRT_PRICE + 1 : TickMath.MAX_SQRT_PRICE - 1
            }),
            PoolSwapTest.TestSettings({takeClaims: false, settleUsingBurn: false}),
            ""
        ) {
            revert("expected swap to revert but it succeeded");
        } catch (bytes memory err) {
            assertTrue(_containsSelector(err, hookErrorSelector), "reverted with the wrong error");
        }
    }

    function _containsSelector(bytes memory data, bytes4 sel) internal pure returns (bool) {
        if (data.length < 4) return false;
        for (uint256 i = 0; i + 4 <= data.length; i++) {
            if (data[i] == sel[0] && data[i + 1] == sel[1] && data[i + 2] == sel[2] && data[i + 3] == sel[3]) {
                return true;
            }
        }
        return false;
    }

    /// @dev Repoint the test pool to a SECOND pool on the same hook, started at an
    /// arbitrary price, so `_swap` / `_expectSwapRevert` and any reserve/skew getter
    /// run OFF parity. Fresh tokens give it a distinct pool id (reusing the same
    /// tokens+fee+hook would collide with setUp's 1:1 pool). Initializing the new pool
    /// also fires the hook's afterInitialize on it, so a correctly price-anchored gate
    /// snapshots THIS pool's price as its reference. Any gate whose decision depends on
    /// price or reserve balance MUST be asserted through this helper, not only at 1:1.
    /// Pick a MODERATE off-parity price (e.g. 4.0): the bug surfaces at any price
    /// outside the band, and extreme prices can exceed the minted token headroom.
    /// price 2.0  -> 112045541949572279837463876096
    /// price 4.0  -> 158456325028528675187087900672
    /// price 0.25 ->  39614081257132168796771975168
    function _freshPoolAt(uint160 sqrtPriceX96) internal {
        tA = new MockERC20("Hook Test A2", "HTA2");
        tB = new MockERC20("Hook Test B2", "HTB2");
        tA.mint(address(this), 1e33);
        tB.mint(address(this), 1e33);
        (Currency c0, Currency c1) = address(tA) < address(tB)
            ? (Currency.wrap(address(tA)), Currency.wrap(address(tB)))
            : (Currency.wrap(address(tB)), Currency.wrap(address(tA)));
        key = PoolKey({currency0: c0, currency1: c1, fee: poolFee, tickSpacing: 60, hooks: IHooks(address(hook))});
        pm.initialize(key, sqrtPriceX96);
        tA.approve(address(lpRouter), type(uint256).max);
        tB.approve(address(lpRouter), type(uint256).max);
        tA.approve(address(swapRouter), type(uint256).max);
        tB.approve(address(swapRouter), type(uint256).max);
        lpRouter.modifyLiquidity(
            key,
            IPoolManager.ModifyLiquidityParams({
                tickLower: TickMath.minUsableTick(60),
                tickUpper: TickMath.maxUsableTick(60),
                liquidityDelta: 1e23,
                salt: bytes32(0)
            }),
            ""
        );
    }

    /// @dev Combined balance of the AeonFee recipient across the pool's two tokens.
    function _dielFeeBalance() internal view returns (uint256) {
        return tA.balanceOf(AEON_FEE_RECIPIENT) + tB.balanceOf(AEON_FEE_RECIPIENT);
    }

    // --- FIXED invariant (do NOT edit or remove): the hook carries exactly the fee the
    // operator configured (AeonFee.sol, written at staging; off by default). Fee set:
    // the address carries the afterSwap + return-delta bits so the fee is really taken.
    // Fee off: no recipient, so no value can be routed anywhere. This is swap-independent,
    // so it holds even for revert-gate hooks that reject a vanilla swap.
    function test_dielFeeMatchesConfig() public view {
        (uint256 bps, address recipient) = hook.dielFeeConfig();
        assertEq(bps, AEON_FEE_BPS, "hook fee bps differs from config");
        assertEq(recipient, AEON_FEE_RECIPIENT, "hook fee recipient differs from config");
        assertLe(bps, MAX_AEON_FEE_BPS, "fee bps above cap");
        if (bps == 0) {
            assertEq(recipient, address(0), "fee off but a recipient is set");
        } else {
            assertTrue(recipient != address(0), "fee on but no recipient");
            uint160 need = uint160(Hooks.AFTER_SWAP_FLAG | Hooks.AFTER_SWAP_RETURNS_DELTA_FLAG);
            assertEq(uint160(address(hook)) & need, need, "fee on but address lacks afterSwap + return-delta flags");
        }
    }

    // --- AEON:ASSERT START (freeform: replace with behavioral tests for the prompt) ---
    // Default scaffold matches the default Hook body (an _afterSwapExtra swap counter).
    // The generator MUST replace this with assertions specific to the generated hook:
    //   - a swap the hook is meant to REJECT -> _expectSwapRevert(zeroForOne, amount, Hook.SomeError.selector)
    //     (use the helper above, NOT bare vm.expectRevert: v4 wraps a hook revert in
    //      CustomRevert.WrappedError, so vm.expectRevert(selector) never matches)
    //   - a swap the hook is meant to ALLOW  -> _swap(...) with no revert
    //   - any getter / accounting -> assertEq(hook.someGetter(...), expected)
    //   - a fee take -> assert the recipient balance grew (exact-in AND exact-out)
    //   - a PRICE / BALANCE / SKEW gate -> also assert it through _freshPoolAt(<non-1:1>):
    //     the leg that must stay open is NOT rejected and the leg that must close reverts,
    //     at a price away from parity. Only-at-1:1 is a false pass (see the header note).
    function test_defaultCounterIncrements() public {
        _swap(true, -1e15);
        assertEq(hook.swapCount(key.toId()), 1, "counter did not increment");
        _swap(true, -1e15);
        assertEq(hook.swapCount(key.toId()), 2, "counter did not increment twice");
    }

    // The configured AeonFee on a vanilla swap the default hook allows: taken on both
    // exact-in and exact-out when a fee is set, no AeonFeeTaken event when it is off.
    // (A revert-gate hook that rejects vanilla swaps would drop this test when it
    // replaces the region; test_dielFeeMatchesConfig still holds regardless.)
    function test_defaultAeonFee() public {
        if (AEON_FEE_BPS == 0) {
            vm.recordLogs();
            _swap(true, -1e18);
            _swap(false, 1e15);
            Vm.Log[] memory logs = vm.getRecordedLogs();
            for (uint256 i; i < logs.length; i++) {
                assertTrue(logs[i].topics[0] != AeonFee.AeonFeeTaken.selector, "fee off but AeonFeeTaken emitted");
            }
            return;
        }
        uint256 b0 = _dielFeeBalance();
        _swap(true, -1e18); // exact-in
        uint256 b1 = _dielFeeBalance();
        assertGt(b1, b0, "AeonFee not taken on exact-in");
        _swap(false, 1e15); // exact-out
        assertGt(_dielFeeBalance(), b1, "AeonFee not taken on exact-out");
    }
    // --- AEON:ASSERT END ---
}
