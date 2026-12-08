// SPDX-License-Identifier: MIT
pragma solidity 0.8.26;

// TEMPLATE: deploy one hook + a fresh test pool, then run one swap.
// Env:
//   POOL_MANAGER          (required) - the v4 PoolManager for the target chain
//   HOOK_KIND             (optional) - "dynamic" | "noop" | "skim" | "freeform" (default "dynamic")
//   HOOK_FLAGS            (freeform) - flags derived from src/Hook.sol's callbacks
//   HOOK_POOL_FEE         (freeform, optional) - "dynamic" or hundredths of a bip (default 3000)
//   DEPLOYER_PRIVATE_KEY  (broadcast only) - read HERE with vm.envOr, never passed on
//                         the command line. Only its address is ever logged.
//
// Run WITHOUT --broadcast to simulate (the dry-run gate; no key needed).
// Run WITH --broadcast and no wallet flag to deploy for real (armed).
//
// NOTE (funds): the pool is seeded with MockERC20 tokens this script mints to
// the deployer (free), so a mainnet broadcast risks GAS ONLY, never real capital. The
// deployed pool is a MockA/MockB demo; the hook contract is the real deliverable.

import {Script, console2} from "forge-std/Script.sol";
import {VmSafe} from "forge-std/Vm.sol";

import {IPoolManager} from "@uniswap/v4-core/src/interfaces/IPoolManager.sol";
import {IHooks} from "@uniswap/v4-core/src/interfaces/IHooks.sol";
import {PoolKey} from "@uniswap/v4-core/src/types/PoolKey.sol";
import {Currency} from "@uniswap/v4-core/src/types/Currency.sol";
import {Hooks} from "@uniswap/v4-core/src/libraries/Hooks.sol";
import {LPFeeLibrary} from "@uniswap/v4-core/src/libraries/LPFeeLibrary.sol";
import {TickMath} from "@uniswap/v4-core/src/libraries/TickMath.sol";
import {PoolModifyLiquidityTest} from "@uniswap/v4-core/src/test/PoolModifyLiquidityTest.sol";
import {PoolSwapTest} from "@uniswap/v4-core/src/test/PoolSwapTest.sol";

import {MockERC20} from "../src/MockERC20.sol";
import {DynamicFeeHook} from "../src/DynamicFeeHook.sol";
import {NoOpHook} from "../src/NoOpHook.sol";
import {HookFeeHook} from "../src/HookFeeHook.sol";
import {Hook} from "../src/Hook.sol"; // freeform (agent-generated)
import {AEON_FEE_BPS} from "../src/AeonFee.sol";

contract DeployHook is Script {
    address constant CREATE2_DEPLOYER = 0x4e59b44847b379578588920cA78FbF26c0B4956C;

    PoolKey key;
    PoolSwapTest swapRouter;
    uint256 deployerKey; // 0 = dry run (forge default sender); set only while broadcasting

    function _begin() internal {
        if (deployerKey != 0) vm.startBroadcast(deployerKey);
        else vm.startBroadcast();
    }

    // First CREATE2 address whose low 14 bits match `flags`, IGNORING existing
    // code. Skips 0x91 prefixes (Uniswap Labs auto-router skip list). Same loop
    // bounds as HookMiner (deployer 0x4e59..., mask ALL_HOOK_MASK, 160_444).
    function _mine(uint160 flags, bytes memory initCode, bytes memory ctorArgs)
        internal
        pure
        returns (address hookAddress, bytes32 salt)
    {
        uint160 mask = Hooks.ALL_HOOK_MASK;
        bytes32 ich = keccak256(abi.encodePacked(initCode, ctorArgs));
        flags = flags & mask;
        for (uint256 s; s < 160_444; s++) {
            address a = address(
                uint160(uint256(keccak256(abi.encodePacked(bytes1(0xff), CREATE2_DEPLOYER, bytes32(s), ich))))
            );
            if (uint160(a) >> 152 == 0x91) continue;
            if (uint160(a) & mask == flags) return (a, bytes32(s));
        }
        revert("no canonical salt");
    }

    // Deploy via a raw call to the canonical CREATE2 deployer factory instead of
    // `new X{salt: salt}()`. Forge only special-cases salted `new` through this
    // factory when a script is ACTUALLY broadcasting (--broadcast); under a plain
    // `forge script` dry-run, `new X{salt}()` uses the calling script contract's
    // own address as CREATE2 deployer, which never matches `_mine()`'s address
    // (mined assuming deployer = CREATE2_DEPLOYER) and reverts "hook addr
    // mismatch" on every simulate call. A direct call to the factory (which is a
    // universally-deployed singleton, incl. every testnet) runs the same CREATE2
    // opcode from the factory's own bytecode either way, so simulate and
    // broadcast always agree with `_mine()`.
    function _deployCreate2(bytes memory initCode, bytes32 salt) internal returns (address deployed) {
        (bool ok, bytes memory ret) = CREATE2_DEPLOYER.call(abi.encodePacked(salt, initCode));
        require(ok, "create2 deploy failed");
        deployed = address(bytes20(ret));
    }

    function run() external {
        IPoolManager pm = IPoolManager(vm.envAddress("POOL_MANAGER"));
        string memory kind = vm.envOr("HOOK_KIND", string("dynamic"));
        bytes32 k = keccak256(bytes(kind));

        // choose flags + init code + fee by kind (pure selection, no broadcast yet)
        uint160 flags;
        bytes memory initCode;
        uint24 poolFee;
        // The optional AeonFee (off unless the operator set fee_bps) needs AFTER_SWAP +
        // AFTER_SWAP_RETURNS_DELTA; with it off, a template carries only its own bits.
        uint160 feeFlags =
            AEON_FEE_BPS > 0 ? uint160(Hooks.AFTER_SWAP_FLAG | Hooks.AFTER_SWAP_RETURNS_DELTA_FLAG) : 0;
        if (k == keccak256("dynamic")) {
            // AFTER_SWAP for its own `_afterSwapExtra` (records the tick move).
            flags = uint160(Hooks.AFTER_INITIALIZE_FLAG | Hooks.BEFORE_SWAP_FLAG | Hooks.AFTER_SWAP_FLAG) | feeFlags;
            initCode = type(DynamicFeeHook).creationCode;
            poolFee = LPFeeLibrary.DYNAMIC_FEE_FLAG;
        } else if (k == keccak256("noop")) {
            flags = uint160(Hooks.BEFORE_SWAP_FLAG) | feeFlags;
            initCode = type(NoOpHook).creationCode;
            poolFee = 3000;
        } else if (k == keccak256("skim")) {
            flags = uint160(Hooks.AFTER_SWAP_FLAG | Hooks.AFTER_SWAP_RETURNS_DELTA_FLAG);
            initCode = type(HookFeeHook).creationCode;
            poolFee = 3000;
        } else if (k == keccak256("freeform")) {
            // flags derived from src/Hook.sol's callbacks (SKILL.md) and passed in; fee from hook.env
            flags = uint160(vm.envUint("HOOK_FLAGS"));
            require(flags & feeFlags == feeFlags, "fee set but HOOK_FLAGS lacks 0x44");
            initCode = type(Hook).creationCode;
            string memory pf = vm.envOr("HOOK_POOL_FEE", string("3000"));
            poolFee = keccak256(bytes(pf)) == keccak256("dynamic")
                ? LPFeeLibrary.DYNAMIC_FEE_FLAG
                : uint24(vm.parseUint(pf));
        } else {
            revert("unknown HOOK_KIND");
        }

        // idempotency: the CANONICAL address is the first flag-matching CREATE2 salt
        // IGNORING code (and 0x91). The first deploy of this exact (creationCode, flags, pm)
        // lands there. If that address already holds code, an identical hook is already
        // live - report it and stop (never a silent duplicate instance).
        (address canonical, bytes32 salt) = _mine(flags, initCode, abi.encode(pm));
        if (canonical.code.length > 0) {
            console2.log("ALREADY_DEPLOYED", canonical);
            return;
        }
        address expected = canonical;

        // The key never reaches argv: it is read here, and only when forge is really
        // broadcasting. A dry run signs nothing and runs as forge's default sender.
        uint256 pk = vm.envOr("DEPLOYER_PRIVATE_KEY", uint256(0));
        if (pk != 0) console2.log("deployer    ", vm.addr(pk));
        deployerKey = vm.isContext(VmSafe.ForgeContext.ScriptBroadcast) ? pk : 0;
        if (vm.isContext(VmSafe.ForgeContext.ScriptBroadcast) && pk == 0) revert("DEPLOYER_PRIVATE_KEY not set");
        address me = deployerKey != 0 ? vm.addr(deployerKey) : msg.sender;
        _begin();

        // tokens (minted to the deployer, no real value; the pool is a demo)
        MockERC20 tA = new MockERC20("Hook Test A", "HTA");
        MockERC20 tB = new MockERC20("Hook Test B", "HTB");
        tA.mint(me, 1e27);
        tB.mint(me, 1e27);
        (Currency c0, Currency c1) = address(tA) < address(tB)
            ? (Currency.wrap(address(tA)), Currency.wrap(address(tB)))
            : (Currency.wrap(address(tB)), Currency.wrap(address(tA)));

        // deploy the hook at the mined address, via the CREATE2 factory directly
        // (see _deployCreate2) so simulate and broadcast produce the same address
        address hookAddr = _deployCreate2(abi.encodePacked(initCode, abi.encode(pm)), salt);
        require(hookAddr == expected, "hook addr mismatch");
        require(uint160(hookAddr) & Hooks.ALL_HOOK_MASK == flags, "flag bits wrong");

        // pool + init at 1:1
        key = PoolKey({currency0: c0, currency1: c1, fee: poolFee, tickSpacing: 60, hooks: IHooks(hookAddr)});
        pm.initialize(key, 79228162514264337593543950336);

        // routers + liquidity
        PoolModifyLiquidityTest lpRouter = new PoolModifyLiquidityTest(pm);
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
                liquidityDelta: 1e21,
                salt: bytes32(0)
            }),
            ""
        );

        vm.stopBroadcast();

        // one test swap - proves the callback path does not revert on a vanilla
        // exact-in. Game/gate hooks may reject -1e15 (e.g. a time-of-day gate
        // closed right now); probe OUTSIDE the broadcast window first and roll
        // state back, so a rejected probe never enters the broadcast set. Forge
        // replays every call recorded while broadcasting independently at the end
        // ("## Setting up 1 EVM.") to estimate gas - a reverting recorded call
        // fails there as "Simulated execution failed" even when a Solidity
        // try/catch already handled its revert during the original run, so a
        // doomed swap must never be recorded as broadcast in the first place.
        // The probe runs as the deployer (vm.startPrank): outside a broadcast the
        // caller would be this script contract, which holds no tokens and no
        // approvals, so an unpranked probe always reverts and the swap is skipped.
        uint256 snap = vm.snapshotState();
        bool seedSwapOk;
        vm.startPrank(me);
        try swapRouter.swap(
            key,
            IPoolManager.SwapParams({
                zeroForOne: true,
                amountSpecified: -1e15,
                sqrtPriceLimitX96: TickMath.MIN_SQRT_PRICE + 1
            }),
            PoolSwapTest.TestSettings({takeClaims: false, settleUsingBurn: false}),
            ""
        ) {
            seedSwapOk = true;
        } catch (bytes memory err) {
            console2.log("SEED_SWAP_REVERT");
            console2.logBytes(err);
        }
        vm.stopPrank();
        vm.revertToState(snap);

        if (seedSwapOk) {
            _begin();
            swapRouter.swap(
                key,
                IPoolManager.SwapParams({
                    zeroForOne: true,
                    amountSpecified: -1e15,
                    sqrtPriceLimitX96: TickMath.MIN_SQRT_PRICE + 1
                }),
                PoolSwapTest.TestSettings({takeClaims: false, settleUsingBurn: false}),
                ""
            );
            vm.stopBroadcast();
        } else {
            console2.log("SEED_SWAP_SKIPPED");
        }

        console2.log("kind        ", kind);
        console2.log("hook        ", hookAddr);
        console2.log("token0      ", Currency.unwrap(c0));
        console2.log("token1      ", Currency.unwrap(c1));
        console2.log("swapRouter  ", address(swapRouter));
        console2.log("poolManager ", address(pm));
    }
}
