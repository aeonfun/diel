# lending

Detection heuristics and false positives per bug category, from audit findings on lending protocols. See README.md for the source.

## Access Control and Authorization Failures (6 findings, mixed)

*Detection Heuristics:*
1. Look for `onBehalf` parameters in repay/liquidate/redeem functions and verify they are validated against the position owner
2. Check if auction claim or NFT transfer functions verify that `msg.sender` is the legitimate winner/owner
3. Verify that L2 deployments include sequencer uptime checks before oracle consumption
4. Look for functions that modify other users' positions without proper authorization checks
5. Check if administrative functions (pause, config changes) have proper access control modifiers

*False Positives:*
- When `onBehalf` is intentionally permissionless (anyone should be able to repay someone else's debt)
- When the function has a separate authorization layer (e.g., approval mapping) not shown in the immediate code
- When L2 sequencer checks are handled at the oracle contract level rather than at each consumer
- When the missing check has no exploitable impact (e.g., the operation is beneficial to the position regardless of caller)

## Accounting and Share Mismatch Errors (19 findings, high)

*Detection Heuristics:*
1. Search for `balanceOf` calls and verify the address and token being queried matches what the function actually needs
2. Check supply/debt share arithmetic: minting shares should increase totals, burning should decrease
3. Verify that "full" operations (full repay, full liquidation, full withdrawal) handle rounding remainder correctly
4. Check if share-to-asset conversion uses the correct index (liquidityIndex for supply, borrowIndex for debt)
5. Look for operations that modify cached values but forget to write them back to storage
6. Verify that interest rate calculations use post-operation share counts, not pre-operation

*False Positives:*
- When the rounding error is bounded to 1 wei and has no practical impact on protocol solvency
- When the "wrong balance" is a display-only value not used in token transfers or state updates
- When the accounting mismatch is temporary and corrected on the next interaction
- When dust amounts are explicitly handled via a sweep or cleanup function

## Bad Debt and Protocol Insolvency (25 findings, mixed)

*Detection Heuristics:*
1. Check if `borrow` functions enforce a minimum borrow amount in USD or ETH value terms
2. Verify that minimum deposit checks cannot be bypassed by depositing then withdrawing
3. Look for bad debt handling after liquidation -- if the debt exceeds collateral, is the remainder zeroed out and distributed?
4. Check if the protocol has a mechanism to socialize bad debt across all suppliers (e.g., reducing the liquidity index)
5. Verify that protocol pause/unpause does not create windows where compounding interest pushes positions into bad debt without liquidation opportunity
6. Check if collateral parameter changes (LTV, liquidation threshold) can instantly make healthy positions liquidatable without grace period

*False Positives:*
- When minimum borrow amounts are enforced and cannot be bypassed through any sequence of operations
- When the protocol has an insurance fund or treasury backstop to cover bad debt
- When bad debt is explicitly socialized via index reduction across all suppliers
- When liquidation bots are subsidized by the protocol, making even dust liquidations profitable

## External Protocol Integration Errors (33 findings, high)

*Detection Heuristics:*
1. Check if Balancer `joinPool`/`exitPool` userData encoding matches the actual JoinKind/ExitKind being used
2. Verify that function signatures for external protocol calls match the actual ABI (check for renamed or deprecated functions)
3. Look for hardcoded peg assumptions (stETH:ETH = 1:1, PT:underlying = 1:1) that may break during market stress
4. Check if the protocol handles external protocol version changes (e.g., Uniswap V2 vs V3, Pendle V2 router changes)
5. Verify that external protocol constraints (min/max amounts, withdrawal delays, whitelisting) are respected
6. Check if Convex/Aura wrapper contracts handle dynamic addition of reward tokens without corrupting accounting

*False Positives:*
- When the external protocol version is pinned and the interface is guaranteed stable
- When peg assumptions are explicitly bounded by oracle checks that revert on depeg
- When the protocol only supports specific, audited integrations with version-locked contracts
- When integration tests cover the actual deployed contracts, not just mocked interfaces

## Interest Accrual and Rate Model Errors (14 findings, medium)

*Detection Heuristics:*
1. Check if `setDebtInterestApr` or `setReserveFactor` calls `accrueInterest()` or `updateState()` before modifying the parameter
2. Verify that bad debt positions stop accruing interest (debt above collateral value should be frozen or written off)
3. Check if compound vs linear interest formulas create a surplus that is properly handled
4. Verify that treasury/reserve share calculations do not double-dip (earning both fee allocation AND supply interest)
5. Look for utilization-based rate models where stale debt (from bad debt) distorts the utilization calculation
6. Check if the freeze/pause mechanism stops interest accrual or if frozen debt continues compounding

*False Positives:*
- When rate changes are governance-controlled with timelock that forces accrual before execution
- When the interest model mismatch creates only dust-level surplus
- When bad debt is immediately socialized via index reduction, preventing continued accrual
- When treasury shares are excluded from supply interest calculation by design

## Interest Rate State Update Ordering (8 findings, mixed)

*Detection Heuristics:*
1. In `executeRepay`, check if `updateInterestRates` is called BEFORE `repayDebt` -- rates will use stale (higher) debt
2. In `executeWithdraw`, check if `updateInterestRates` is called BEFORE the supply is reduced
3. In `executeLiquidationCall`, verify that rates are updated AFTER all token transfers (including fee transfers to treasury)
4. Check if config changes (reserve factor, rate model) call `updateState()` first to settle accrued interest before applying the new configuration
5. Verify the `cache` object used in rate calculations reflects the post-operation state, not the pre-operation state

*False Positives:*
- When the protocol intentionally uses pre-operation state for rate calculation (some designs calculate rates at the start of the next block)
- When `updateState()` is called at the very beginning of every external function and the rate is re-synced on the next interaction regardless
- When the rate deviation is bounded and only persists until the next interaction (very active pools)

## Liquidation Logic Errors (34 findings, mixed)

*Detection Heuristics:*
1. Check if `executeLiquidationCall` or equivalent burns/withdraws collateral shares matching the TOTAL amount leaving the pool (collateral to liquidator + protocol fees + any bonus)
2. Verify that interest rates and indices are updated AFTER all balance changes during liquidation
3. Look for liquidation functions that transfer underlying tokens directly -- if the pool can be drained by other borrows, liquidation can be DOSed
4. Check if the debt position is fully zeroed out after "full liquidation" -- partial remainder can leave dust debt
5. Verify that borrowing flags (e.g., `setBorrowing(false)`) are only set when debt is truly zero
6. Check if liquidation can be front-run by the borrower (e.g., tiny repayments that change share counts)

*False Positives:*
- When the protocol supports "aToken seizure" (seizing share tokens instead of underlying), liquidity drain DOS does not apply
- When liquidation amounts are capped to available pool balance and the function gracefully handles partial liquidation
- When the protocol has emergency admin functions to handle stuck liquidations
- When minimum liquidation amounts are enforced, preventing dust-amount griefing

## Locked and Trapped Funds (19 findings, mixed)

*Detection Heuristics:*
1. Check if multi-step withdrawal processes validate external protocol constraints (min/max amounts) at initiation time, not just finalization
2. Look for interest model discrepancies between supply-side (linear) and borrow-side (compound) where the surplus has no extraction mechanism
3. Verify that all token transfer paths have corresponding withdrawal/rescue paths -- if tokens can enter but not exit, they are trapped
4. Check if liquidation or fee collection functions can leave tokens in intermediate states with no recovery path
5. Look for `rescueTokens` or `sweep` functions and verify they cover all stuck-token scenarios
6. Verify that pause/unpause mechanics do not permanently trap in-flight operations

*False Positives:*
- When the locked amount is intentionally used as a protocol reserve or insurance fund
- When admin/governance can deploy upgraded contracts to rescue trapped funds
- When the surplus amount is dust (< $1) and has no practical impact
- When the protocol has a dedicated treasury mechanism that periodically sweeps surplus

## Non-Standard ERC20 Token Compatibility (6 findings, mixed)

*Detection Heuristics:*
1. Search for `safeTransferFrom` or `transferFrom` calls where the input `amount` parameter is used directly in accounting without measuring actual `balanceOf` change
2. Look for rebase token integration where the protocol stores absolute amounts instead of shares
3. Check if `transfer` or `transferFrom` return values are properly checked (some tokens return `false` instead of reverting)
4. Verify that zero-amount transfers are handled (some tokens revert on zero-value transfers)
5. Look for tokens that may have different behavior on different chains (e.g., USDT on Ethereum does not return bool)

*False Positives:*
- When the protocol explicitly documents that fee-on-transfer and rebase tokens are not supported and enforces a whitelist
- When the protocol uses the actual balance difference (before/after transfer) for accounting
- When OpenZeppelin's `SafeERC20` library is used consistently for all transfers
- When the protocol wraps rebase tokens (e.g., wstETH instead of stETH)

## Oracle and Price Feed Vulnerabilities (25 findings, medium)

*Detection Heuristics:*
1. Check if a single heartbeat constant is used for multiple Chainlink feeds with different actual update frequencies
2. Verify that L2 deployments check the sequencer uptime feed before consuming price data
3. Look for LP token price calculations that query both balances and totalSupply -- check if either can be manipulated during a callback
4. Verify that `latestRoundData()` return values are fully validated: `price > 0`, `updatedAt != 0`, `answeredInRound >= roundId`
5. Check that oracle decimal precision is normalized consistently (e.g., all prices scaled to 1e18 or 1e8)
6. Look for deprecated Chainlink APIs like `latestAnswer()` instead of `latestRoundData()`

*False Positives:*
- When the protocol only operates on L1 (no sequencer check needed)
- When heartbeat values are correctly configured per-feed via a mapping rather than a constant
- When LP oracle price calculations use reentrancy guards on the vault before querying
- When the protocol uses TWAP oracles with sufficiently long observation windows that resist manipulation

## Position Health Check and Valuation Errors (12 findings, mixed)

*Detection Heuristics:*
1. Check if `getPositionValue` can revert when any asset in the position lacks a price oracle -- this can brick all health-check-dependent operations
2. Verify that the same collateral valuation method (weighted vs bare) is used consistently across borrow, withdraw, and liquidation health checks
3. Look for operations that modify position state without a subsequent health check
4. Check if pending rewards are included in collateral value but can be manipulated (claimed, donated, or inflated)
5. Verify that health checks use up-to-date interest indices, not stale cached values
6. Check if decimals mismatch between oracle price and token decimals corrupts position valuation

*False Positives:*
- When the missing health check is intentionally omitted for gas optimization and covered by upstream validation
- When the reward token value is excluded from collateral on purpose (only used for display)
- When the collateral valuation inconsistency is a documented design choice with separate risk parameters
- When position adjustments are admin-only or governed by a timelock that includes health verification

## Precision Loss and Rounding Errors (20 findings, mixed)

*Detection Heuristics:*
1. Search for `mulDiv(a, b, c)` or `a * b / c` patterns where the division is performed before a subsequent multiplication -- precision is lost in the intermediate step
2. Check if the protocol handles tokens with different decimal places (6, 8, 18) and verify that decimal normalization is applied consistently
3. Look for price feed consumption that assumes a fixed decimal output (e.g., always 8 or always 18 decimals)
4. Check share/asset conversion functions for edge cases where rounding direction matters (deposit should round down shares, withdraw should round up assets owed)
5. Verify that fee calculations involving basis points or percentages preserve sufficient precision through the computation chain

*False Positives:*
- When precision loss is bounded to dust amounts (< 1 wei) and has no practical impact
- When the protocol explicitly documents supported token decimal ranges and excludes low-decimal tokens
- When `mulDiv` with rounding-up variants is used correctly for critical conversions
- When the result is only used for display purposes, not for token transfers or accounting

## Reentrancy Vulnerabilities (20 findings, mixed)

*Detection Heuristics:*
1. Check for external calls (token transfers, ETH sends, cross-contract calls) that occur BEFORE state updates in the same function
2. Look for view functions used in price calculations that read from external contracts susceptible to state manipulation during callbacks
3. Verify that ALL state-mutating functions have reentrancy guards (not just some)
4. Check if the protocol integrates with Balancer, Curve, or other protocols known to have callback-based reentrancy vectors
5. Look for `receive()` or `fallback()` functions in contracts that handle ETH, as these enable reentrancy during ETH transfers
6. Check if initialization functions are protected against reentrancy (OpenZeppelin's `initializer` before v4.3.2 had reentrancy issues)

*False Positives:*
- When the protocol only handles standard ERC20 tokens (no callback mechanism)
- When reentrancy guards (`nonReentrant`) are consistently applied to all relevant functions
- When the Checks-Effects-Interactions pattern is correctly followed
- When read-only reentrancy is protected by checking the source contract's reentrancy lock before querying

## Reward Distribution Vulnerabilities (20 findings, mixed)

*Detection Heuristics:*
1. Check if removing a reward token from the list claims all pending rewards first
2. Verify that ALL reward tokens (including extra/bonus rewards) are forwarded to the end user, not left in intermediate contracts
3. Look for reward debt/accumulator updates that happen before the actual token transfer -- if the transfer fails, rewards are lost
4. Check if liquidation properly resets or transfers the reward accumulator for the liquidated position
5. Verify that rewards deposited when no stakers exist are handled (they should be queued, not lost)
6. Check if reward tokens can be stolen by re-entrancy during the claim process

*False Positives:*
- When reward tokens are non-transferable or worthless, making the issue cosmetic
- When the protocol has a separate admin function to rescue stuck reward tokens
- When reward claiming is done through a trusted keeper that handles failures gracefully
- When the reward accumulator only updates on successful claims (try/catch pattern)

## Missing or Ineffective Slippage Protection (14 findings, high)

*Detection Heuristics:*
1. Search for swap calls where `amountOutMin` or `minOut` is set to 0 or not provided
2. Check if slippage tolerance is hardcoded rather than user-configurable
3. Look for UniswapV3 `swap()` calls that rely on `sqrtPriceLimitX96` for slippage protection -- this causes partial fills, not reverts
4. Check if swap deadlines use `block.timestamp` (always passes) instead of a user-supplied future timestamp
5. Verify that reward token swaps during position close/harvest have slippage protection
6. Look for multi-hop swaps where only the final output is checked but intermediate steps can be exploited

*False Positives:*
- When slippage is protected by an external aggregator (e.g., 1inch) that guarantees minimum output
- When the protocol uses flash swaps where the output is verified atomically
- When swaps are performed by a trusted admin/keeper with off-chain price verification
- When the swap amount is trivially small and sandwich attacks are not profitable after gas costs

## Treasury and Fee Accounting Errors (16 findings, mixed)

*Detection Heuristics:*
1. Check if `executeMintToTreasury` correctly INCREASES total supply shares (not decreases)
2. Verify that liquidation protocol fees are deducted from the supply share accounting, not just transferred from the pool balance
3. Check if treasury shares are included in the denominator when calculating supply interest rate -- they should be excluded to avoid double-dipping
4. Verify that reserve factor changes trigger `updateState()` first to settle interest under the old factor
5. Look for fee calculations that involve division before multiplication, causing precision loss
6. Check if `collectFees` or similar functions can revert due to insufficient balance when the accounting is wrong

*False Positives:*
- When treasury shares are tracked in a completely separate accounting system that does not affect supplier calculations
- When precision loss in fee calculations is bounded to negligible amounts (< 1 wei per year)
- When the protocol intentionally lets the treasury earn supply interest as part of the fee structure
- When reserve factor changes are timelocked and `updateState` is called as part of the governance execution

## Vault Share Inflation / First Depositor Attack (7 findings, mixed)

*Detection Heuristics:*
1. Check if the vault's `deposit` function has a special case for `totalSupply() == 0` that does NOT send initial shares to `address(0)` or use a minimum liquidity lock
2. Verify whether `shares == 0` is checked after the share calculation -- if not, depositors can lose their entire deposit to a zero-share mint
3. Look for vault contracts where `totalAssets()` can be inflated by direct token transfers (donations) that bypass the share minting path
4. Check if virtual shares/assets are used (ERC4626 offset pattern) to make inflation attacks uneconomical
5. Verify that the strategy contract's balance is used in `totalAssets()` and can be inflated by direct token transfers

*False Positives:*
- When the vault uses virtual shares (e.g., OpenZeppelin's ERC4626 with `_decimalsOffset()`) making inflation prohibitively expensive
- When there is a minimum initial deposit requirement that prevents 1-wei first deposits
- When access to deposits is restricted (e.g., whitelisted depositors during vault initialization)
- When the vault uses internal accounting instead of `balanceOf` for `totalAssets`, preventing donation-based inflation
