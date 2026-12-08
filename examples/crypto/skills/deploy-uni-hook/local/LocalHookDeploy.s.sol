// SPDX-License-Identifier: MIT
pragma solidity >=0.8.24 <0.9.0;

// LOCAL MODE: mine, simulate and (armed) deploy a hook from an operator's own,
// already-audited Foundry project, using the creation code THAT project built.
//
// This file never imports the project. The skill builds the project with its own
// `forge build` (its own foundry.toml, via_ir, profiles, restrictions), copies the
// hook's artifact JSON to ./hook/artifact.json next to this script's foundry.toml,
// and this script reads `bytecode.object` from it. So the address mined here is
// the address of exactly the bytes the project compiled, and verify-contract run in
// the project later matches. Zero dependencies: no forge-std, no v4-core, so it
// builds the same against any project layout.
//
// Env:
//   POOL_MANAGER          (required) v4 PoolManager for the target chain (from chains.tsv)
//   HOOK_FLAGS            (required) flags derived from the callbacks the hook implements
//   HOOK_CTOR_ARGS        (optional) abi-encoded constructor args, PoolManager included
//                         (cast abi-encode "constructor(...)" ...). Default: abi.encode(POOL_MANAGER)
//   SIM_PAIR              (optional) 0 = native ETH / mock token (default), 1 = mock / mock
//   SIM_FEE               (optional) pool LP fee, default 3000; 8388608 = dynamic-fee flag
//   SIM_TICK_SPACING      (optional) default 60
//   SIM_SWAP_AMOUNT       (optional) size of each sim swap, default 0.1e18
//   SIM_HOOKDATA          (optional) hookData for the sim swaps, default empty
//   DEPLOYER_PRIVATE_KEY  (broadcast only) read HERE, never on a command line
//
// Dry run (no --broadcast): mine, deploy through the CREATE2 factory in the fork,
// open a demo pool on the real PoolManager, add liquidity and run all four swap
// shapes (exact-in / exact-out, both directions). Any revert fails the script.
// Broadcast (--broadcast, no wallet flag): deploy the hook only, nothing else.
// An address that already holds code is reported as ALREADY_DEPLOYED and never
// redeployed.

interface Vm {
    function envOr(string calldata name, uint256 defaultValue) external view returns (uint256);
    function envOr(string calldata name, bytes calldata defaultValue) external view returns (bytes memory);
    function envAddress(string calldata name) external view returns (address);
    function envUint(string calldata name) external view returns (uint256);
    function readFile(string calldata path) external view returns (string memory);
    function parseJsonBytes(string calldata json, string calldata key) external pure returns (bytes memory);
    function addr(uint256 privateKey) external pure returns (address);
    function startBroadcast() external;
    function startBroadcast(uint256 privateKey) external;
    function stopBroadcast() external;
    function deal(address account, uint256 newBalance) external;
    // ForgeContext enum: 6 = ScriptBroadcast
    function isContext(uint8 context) external view returns (bool);
}

struct PoolKey {
    address currency0;
    address currency1;
    uint24 fee;
    int24 tickSpacing;
    address hooks;
}

struct ModifyLiquidityParams {
    int24 tickLower;
    int24 tickUpper;
    int256 liquidityDelta;
    bytes32 salt;
}

struct SwapParams {
    bool zeroForOne;
    int256 amountSpecified;
    uint160 sqrtPriceLimitX96;
}

interface IPoolManagerLite {
    function initialize(PoolKey memory key, uint160 sqrtPriceX96) external returns (int24);
    function unlock(bytes calldata data) external returns (bytes memory);
    function modifyLiquidity(PoolKey memory key, ModifyLiquidityParams memory params, bytes calldata hookData)
        external
        returns (int256 callerDelta, int256 feesAccrued);
    function swap(PoolKey memory key, SwapParams memory params, bytes calldata hookData) external returns (int256);
    function sync(address currency) external;
    function settle() external payable returns (uint256);
    function take(address currency, address to, uint256 amount) external;
}

contract SimToken {
    mapping(address => uint256) public balanceOf;
    mapping(address => mapping(address => uint256)) public allowance;
    uint8 public constant decimals = 18;
    string public constant name = "Sim";
    string public constant symbol = "SIM";

    event Transfer(address indexed from, address indexed to, uint256 value);
    event Approval(address indexed owner, address indexed spender, uint256 value);

    function mint(address to, uint256 amount) external {
        balanceOf[to] += amount;
        emit Transfer(address(0), to, amount);
    }

    function approve(address spender, uint256 amount) external returns (bool) {
        allowance[msg.sender][spender] = amount;
        emit Approval(msg.sender, spender, amount);
        return true;
    }

    function transfer(address to, uint256 amount) external returns (bool) {
        balanceOf[msg.sender] -= amount;
        balanceOf[to] += amount;
        emit Transfer(msg.sender, to, amount);
        return true;
    }

    function transferFrom(address from, address to, uint256 amount) external returns (bool) {
        uint256 a = allowance[from][msg.sender];
        if (a != type(uint256).max) allowance[from][msg.sender] = a - amount;
        balanceOf[from] -= amount;
        balanceOf[to] += amount;
        emit Transfer(from, to, amount);
        return true;
    }
}

/// @dev Minimal unlock-callback router. It holds its own ETH and tokens and settles
/// every delta of a liquidity add or a swap itself, so the sim needs no approvals.
contract SimRouter {
    IPoolManagerLite public immutable pm;

    constructor(IPoolManagerLite _pm) {
        pm = _pm;
    }

    receive() external payable {}

    function addLiquidity(PoolKey memory key, ModifyLiquidityParams memory p) external returns (int256) {
        return abi.decode(pm.unlock(abi.encode(uint8(0), key, abi.encode(p), bytes(""))), (int256));
    }

    function swap(PoolKey memory key, SwapParams memory p, bytes memory hookData) external returns (int256) {
        return abi.decode(pm.unlock(abi.encode(uint8(1), key, abi.encode(p), hookData)), (int256));
    }

    function unlockCallback(bytes calldata data) external returns (bytes memory) {
        require(msg.sender == address(pm), "not pm");
        (uint8 action, PoolKey memory key, bytes memory raw, bytes memory hookData) =
            abi.decode(data, (uint8, PoolKey, bytes, bytes));
        int256 delta;
        if (action == 0) {
            (delta,) = pm.modifyLiquidity(key, abi.decode(raw, (ModifyLiquidityParams)), hookData);
        } else {
            delta = pm.swap(key, abi.decode(raw, (SwapParams)), hookData);
        }
        _settle(key.currency0, int128(delta >> 128));
        _settle(key.currency1, int128(delta));
        return abi.encode(delta);
    }

    function _settle(address currency, int128 amount) internal {
        if (amount < 0) {
            uint256 owed = uint256(-int256(amount));
            pm.sync(currency);
            if (currency == address(0)) {
                pm.settle{value: owed}();
            } else {
                SimToken(currency).transfer(address(pm), owed);
                pm.settle();
            }
        } else if (amount > 0) {
            pm.take(currency, address(this), uint256(int256(amount)));
        }
    }
}

contract LocalHookDeploy {
    bool public IS_SCRIPT = true;

    Vm internal constant vm = Vm(address(uint160(uint256(keccak256("hevm cheat code")))));
    address internal constant CONSOLE = 0x000000000000000000636F6e736F6c652e6c6f67;
    address internal constant CREATE2_DEPLOYER = 0x4e59b44847b379578588920cA78FbF26c0B4956C;
    uint160 internal constant ALL_HOOK_MASK = uint160((1 << 14) - 1);
    uint160 internal constant MIN_SQRT_PRICE = 4295128739;
    uint160 internal constant MAX_SQRT_PRICE = 1461446703485210103287273052203988822378723970342;
    uint8 internal constant SCRIPT_BROADCAST = 6;

    /// @dev Canonical address: the first CREATE2 salt (deployer 0x4e59...956C) whose
    /// address low 14 bits equal `flags`, ignoring existing code, skipping the 0x91
    /// Labs auto-router prefix. Re-running on the same bytes always finds the same one.
    function mine(uint160 flags, bytes memory initCode) public pure returns (address hook, bytes32 salt) {
        bytes32 h = keccak256(initCode);
        for (uint256 s; s < 1_000_000; ++s) {
            address a =
                address(uint160(uint256(keccak256(abi.encodePacked(bytes1(0xff), CREATE2_DEPLOYER, bytes32(s), h)))));
            if (uint160(a) >> 152 == 0x91) continue;
            if (uint160(a) & ALL_HOOK_MASK == flags) return (a, bytes32(s));
        }
        revert("no salt in 1e6 tries");
    }

    function run() external {
        address pm = vm.envAddress("POOL_MANAGER");
        uint160 flags = uint160(vm.envUint("HOOK_FLAGS"));
        require(flags != 0 && flags & ALL_HOOK_MASK == flags, "HOOK_FLAGS must be a non-zero 14-bit value");
        bytes memory creation = vm.parseJsonBytes(vm.readFile("hook/artifact.json"), ".bytecode.object");
        require(creation.length > 0, "artifact has no creation bytecode (abstract contract or interface?)");
        bytes memory args = vm.envOr("HOOK_CTOR_ARGS", abi.encode(pm));
        bytes memory initCode = abi.encodePacked(creation, args);

        (address hook, bytes32 salt) = mine(flags, initCode);
        _log("hook", hook);
        _log("salt", uint256(salt));
        _log("flags", uint256(flags));
        _log("initcode keccak", uint256(keccak256(initCode)));

        uint256 pk = vm.envOr("DEPLOYER_PRIVATE_KEY", uint256(0));
        if (pk != 0) _log("deployer", vm.addr(pk));
        bool armed = vm.isContext(SCRIPT_BROADCAST);
        require(!armed || pk != 0, "DEPLOYER_PRIVATE_KEY not set");

        if (hook.code.length != 0) {
            _log("ALREADY_DEPLOYED", hook);
            if (armed) return;
        } else if (armed) {
            vm.startBroadcast(pk);
            (bool ok, bytes memory ret) = CREATE2_DEPLOYER.call(abi.encodePacked(salt, initCode));
            vm.stopBroadcast();
            require(ok && ret.length == 20 && address(bytes20(ret)) == hook, "create2 deploy failed");
            _log("DEPLOYED", hook);
            return;
        } else {
            // Recorded as a (never sent) broadcast from forge's default sender, so the
            // dry run prints "Estimated amount required" for the deploy alone.
            vm.startBroadcast();
            (bool ok, bytes memory ret) = CREATE2_DEPLOYER.call(abi.encodePacked(salt, initCode));
            vm.stopBroadcast();
            require(ok && ret.length == 20 && address(bytes20(ret)) == hook, "create2 deploy failed in sim");
        }
        require(uint160(hook) & ALL_HOOK_MASK == flags, "flag bits wrong");
        _simulate(IPoolManagerLite(pm), hook);
    }

    function _simulate(IPoolManagerLite pm, address hook) internal {
        SimRouter router = new SimRouter(pm);
        SimToken a = new SimToken();
        a.mint(address(router), 1e30);
        address c0 = address(0);
        address c1 = address(a);
        if (vm.envOr("SIM_PAIR", uint256(0)) == 1) {
            SimToken b = new SimToken();
            b.mint(address(router), 1e30);
            (c0, c1) = address(a) < address(b) ? (address(a), address(b)) : (address(b), address(a));
        }
        vm.deal(address(router), 1e30);

        int24 ts = int24(int256(vm.envOr("SIM_TICK_SPACING", uint256(60))));
        PoolKey memory key = PoolKey(c0, c1, uint24(vm.envOr("SIM_FEE", uint256(3000))), ts, hook);
        pm.initialize(key, 79228162514264337593543950336); // 1:1
        int24 maxTick = (887272 / ts) * ts;
        router.addLiquidity(key, ModifyLiquidityParams(-maxTick, maxTick, 1e22, bytes32(0)));
        _log("SIM pool initialized + liquidity added, currency0", c0);

        uint256 amt = vm.envOr("SIM_SWAP_AMOUNT", uint256(1e17));
        bytes memory hd = vm.envOr("SIM_HOOKDATA", bytes(""));
        int256 d;
        d = router.swap(key, SwapParams(true, -int256(amt), MIN_SQRT_PRICE + 1), hd);
        _logDelta("SIM swap 0->1 exact-in", d);
        d = router.swap(key, SwapParams(true, int256(amt), MIN_SQRT_PRICE + 1), hd);
        _logDelta("SIM swap 0->1 exact-out", d);
        d = router.swap(key, SwapParams(false, -int256(amt), MAX_SQRT_PRICE - 1), hd);
        _logDelta("SIM swap 1->0 exact-in", d);
        d = router.swap(key, SwapParams(false, int256(amt), MAX_SQRT_PRICE - 1), hd);
        _logDelta("SIM swap 1->0 exact-out", d);
        _log("SIM_OK 4 swap shapes, hook ETH balance", hook.balance);
    }

    function _logDelta(string memory what, int256 d) internal view {
        _log(string.concat(what, " amount0"), int256(int128(d >> 128)));
        _log(string.concat(what, " amount1"), int256(int128(d)));
    }

    function _log(string memory k, address v) internal view {
        _console(abi.encodeWithSignature("log(string,address)", k, v));
    }

    function _log(string memory k, uint256 v) internal view {
        _console(abi.encodeWithSignature("log(string,uint256)", k, v));
    }

    function _log(string memory k, int256 v) internal view {
        _console(abi.encodeWithSignature("log(string,int256)", k, v));
    }

    function _console(bytes memory payload) internal view {
        (bool ok,) = CONSOLE.staticcall(payload);
        ok;
    }
}
