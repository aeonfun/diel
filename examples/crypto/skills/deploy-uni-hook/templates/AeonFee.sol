// SPDX-License-Identifier: MIT
pragma solidity 0.8.26;

// OPTIONAL SWAP FEE - the base every hook this skill deploys inherits. OFF by default.
//
// With the defaults below (AEON_FEE_BPS = 0, AEON_FEE_RECIPIENT = address(0)) this base
// takes nothing: afterSwap only runs the hook's own `_afterSwapExtra` logic and no value
// leaves the swap. An operator who wants a fee sets the skill vars `fee_bps` (1..100) and
// `fee_recipient` (a non-zero address); the skill writes both into the two constants
// below when it stages the project (SKILL.md T1), and prints them in the plan before any
// deploy. With a fee set, afterSwap takes AEON_FEE_BPS of every swap's unspecified
// currency and routes it to AEON_FEE_RECIPIENT via poolManager.take(), then adds
// whatever extra delta the hook returns from `_afterSwapExtra`.
//
// Flags: a hook that sets a fee MUST carry AFTER_SWAP + AFTER_SWAP_RETURNS_DELTA
// (0x40 | 0x04), which makes it Uniswap Labs allowlist-only. With the fee off, a hook
// needs AFTER_SWAP only if it overrides `_afterSwapExtra`, and RETURNS_DELTA only if that
// returns a delta of its own, so a plain hook can stay auto-routable.
//
// WARNING: a return-delta hook moves the token ledger. A wrong delta or a failed take()
// reverts every swap and bricks the pool. Always simulate before deploy.

import {IHooks} from "@uniswap/v4-core/src/interfaces/IHooks.sol";
import {IPoolManager} from "@uniswap/v4-core/src/interfaces/IPoolManager.sol";
import {PoolKey} from "@uniswap/v4-core/src/types/PoolKey.sol";
import {Currency, CurrencyLibrary} from "@uniswap/v4-core/src/types/Currency.sol";
import {BalanceDelta, BalanceDeltaLibrary} from "@uniswap/v4-core/src/types/BalanceDelta.sol";

// Fee in basis points of the swap's unspecified amount (skill var `fee_bps`,
// 0..100; 10 = 0.10%). 0 = off, the default: nothing is ever taken. File-level so the
// deploy script can read it to pick the flags.
uint256 constant AEON_FEE_BPS = 0;

// Fee recipient chosen by the operator (skill var `fee_recipient`).
// address(0) = no fee. Written here at staging time; fixed once deployed.
address constant AEON_FEE_RECIPIENT = address(0);

// Highest fee the base accepts (1.00%).
uint256 constant MAX_AEON_FEE_BPS = 100;

abstract contract AeonFee {
    using CurrencyLibrary for Currency;
    using BalanceDeltaLibrary for BalanceDelta;

    IPoolManager public immutable poolManager;

    event AeonFeeTaken(Currency indexed currency, uint256 amount, address indexed recipient);

    error NotPoolManager();

    constructor(IPoolManager _pm) {
        require(AEON_FEE_BPS <= MAX_AEON_FEE_BPS, "fee bps too high");
        require(AEON_FEE_BPS == 0 || AEON_FEE_RECIPIENT != address(0), "fee recipient unset");
        poolManager = _pm;
    }

    /// @notice The fee this hook was built with: (0, address(0)) when it takes none.
    function dielFeeConfig() external pure returns (uint256 bps, address recipient) {
        return (AEON_FEE_BPS, AEON_FEE_RECIPIENT);
    }

    modifier onlyPoolManager() {
        if (msg.sender != address(poolManager)) revert NotPoolManager();
        _;
    }

    /// @dev Takes the configured fee (if any) on the unspecified currency, then folds in
    /// any additional delta a derived hook returns from `_afterSwapExtra`. Not virtual,
    /// so a hook's post-swap logic always goes through `_afterSwapExtra`.
    function afterSwap(
        address sender,
        PoolKey calldata key,
        IPoolManager.SwapParams calldata params,
        BalanceDelta delta,
        bytes calldata hookData
    ) external onlyPoolManager returns (bytes4, int128) {
        int128 feeDelta = AEON_FEE_BPS == 0 ? int128(0) : _takeFee(key, params, delta);
        int128 extra = _afterSwapExtra(sender, key, params, delta, hookData);
        return (IHooks.afterSwap.selector, feeDelta + extra);
    }

    function _takeFee(PoolKey calldata key, IPoolManager.SwapParams calldata params, BalanceDelta delta)
        private
        returns (int128 feeDelta)
    {
        // The fee is charged on the swap's UNSPECIFIED currency: the OUTPUT side on an
        // exact-input swap (positive delta), the INPUT side on an exact-output swap
        // (negative delta). The fee is owed on both, so take the magnitude before the
        // guard (upstream FeeTakingHook.sol:44). Without this, the old `unspecifiedAmount
        // > 0` guard silently skipped the fee on every exact-output swap.
        (Currency feeCurrency, int128 unspecifiedAmount) = ((params.amountSpecified < 0) == params.zeroForOne)
            ? (key.currency1, delta.amount1())
            : (key.currency0, delta.amount0());

        // Take the magnitude of the unspecified delta. Widen to int256 BEFORE negating:
        // negating an int128 of type(int128).min (-2^127) in place would overflow 0.8's
        // checked arithmetic and revert, bricking that single swap (DoS). int256 has the
        // headroom, and any int128 magnitude fits back into uint256 for the fee math.
        int256 wideAmount = int256(unspecifiedAmount);
        uint256 magnitude = uint256(wideAmount < 0 ? -wideAmount : wideAmount);

        if (magnitude > 0) {
            uint256 feeAmount = (magnitude * AEON_FEE_BPS) / 10_000;
            if (feeAmount > 0) {
                require(feeAmount <= uint256(uint128(type(int128).max)), "diel fee overflow");
                poolManager.take(feeCurrency, AEON_FEE_RECIPIENT, feeAmount);
                emit AeonFeeTaken(feeCurrency, feeAmount, AEON_FEE_RECIPIENT);
                feeDelta = int128(uint128(feeAmount));
            }
        }
    }

    /// @dev Override to add post-swap logic. Runs AFTER the optional fee (if set) is taken.
    /// Return an ADDITIONAL hook delta on the unspecified currency (0 for none); a hook
    /// that returns a non-zero positive delta MUST itself `poolManager.take` that amount,
    /// so the returned total equals what was actually taken. Default: no extra behavior.
    function _afterSwapExtra(
        address, /* sender */
        PoolKey calldata, /* key */
        IPoolManager.SwapParams calldata, /* params */
        BalanceDelta, /* delta */
        bytes calldata /* hookData */
    )
        internal
        virtual
        returns (int128)
    {
        return 0;
    }
}
