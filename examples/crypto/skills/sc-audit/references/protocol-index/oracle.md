# oracle

Detection heuristics and false positives per bug category, from audit findings on oracle protocols. See README.md for the source.

## Bad Debt and Protocol Insolvency (19 findings, mixed)

*Detection Heuristics:*
1. Check if liquidation can result in negative collateral balances that are not written off
2. Verify that bad debt is socialized across all suppliers (e.g., reducing the exchange rate of shares for everyone)
3. Look for discrepancies between global share/asset tracking and the sum of individual user positions
4. Check if fee transfers out of the pool reduce the corresponding share accounting
5. Verify that the protocol can handle the case where `totalAssets < totalExpectedAssets`
6. Look for withdrawal functions that will revert due to insufficient pool balance
7. Check if vault reallocation can be disrupted when a pool becomes insolvent

*False Positives:*
- When the protocol has an insurance fund or reserve that covers bad debt
- When bad debt is explicitly socialized via a share devaluation mechanism
- When the protocol uses a "shortfall" event that pauses withdrawals and triggers governance intervention
- When positions cannot go underwater due to conservative LTV ratios and rapid liquidation mechanisms

## Frontrunning and Lack of Slippage Protection (26 findings, mixed)

*Detection Heuristics:*
1. Check if mint/burn/swap functions accept a `minAmountOut` or `maxAmountIn` parameter
2. Verify that accepted slippage parameters are actually used in require/assert statements
3. Look for functions where output amounts are computed from on-chain state without user-specified bounds
4. Check for missing `deadline` parameter that would prevent stale transactions from executing
5. Identify functions that use `safeTransferFrom(from, ...)` where `from` is a parameter -- this enables forced spending of approved tokens
6. Look for LP deposit/withdraw functions without `minShares`/`minAssets` return bounds

*False Positives:*
- When the protocol uses a commit-reveal scheme or delayed execution that prevents frontrunning
- When the function is only callable by trusted/whitelisted addresses (e.g., keeper-only settlement)
- When the protocol operates on a private mempool or uses Flashbots-style protection
- When the price impact is negligible due to extremely deep liquidity pools

## Incorrect Price Feed Decimal Handling (39 findings, mixed)

*Detection Heuristics:*
1. Check if the protocol hard-codes oracle decimal assumptions (e.g., `/ 1e8` for all Chainlink feeds)
2. Verify that `oracle.decimals()` is called and used to normalize prices rather than assuming a fixed value
3. Look for arithmetic mixing token amounts (varying decimals) with oracle prices without explicit normalization
4. Check Pyth oracle integration for proper handling of negative `expo` values
5. Search for `.decimals()` being used as a multiplier directly (returns 18) vs `10 ** .decimals()` (returns 1e18)
6. Verify that the protocol handles both 8-decimal (USD-denominated) and 18-decimal (ETH-denominated) Chainlink feeds
7. Check if `latestRoundData` return values are properly cast and scaled (especially `int256` to `uint256`)

*False Positives:*
- When the protocol exclusively uses a single price feed pair with known fixed decimals and documents this restriction
- When a wrapper contract normalizes all oracle responses to a common decimal base before consumption
- When the protocol only supports tokens with the same decimal count (all 18-decimal tokens)

## Invalid Oracle Version Handling (7 findings, high)

*Detection Heuristics:*
1. Check how expired or timed-out oracle versions are stored -- do they get a fallback price that makes them appear valid?
2. Verify that the validity flag is stored independently from the price value
3. Look for oracle version requests that are conditional on order size -- empty orders may skip requests
4. Check if settlement logic uses `price = 0` for invalid versions in arithmetic (fees, funding, PnL)
5. Verify that global and local position settlement use the same oracle version validity logic
6. Look for timestamp mismatches between pending positions and oracle requests (different granularity or rounding)

*False Positives:*
- When the protocol explicitly handles `price = 0` by using the last valid price for all calculations
- When expired oracle versions are intentionally treated as valid with the fallback price for continuity
- When the protocol has a separate mechanism to detect and skip invalid oracle versions

## Liquidation Mechanism Flaws (19 findings, mixed)

*Detection Heuristics:*
1. Check if liquidation fee amounts are properly deducted from supply shares / collateral accounting
2. Verify that interest rates are updated before any state-changing transfers during liquidation
3. Look for liquidation functions that transfer underlying tokens -- check if the pool can be drained to block these transfers
4. Check if full liquidation properly handles rounding in debt share calculations
5. Verify that liquidated positions cannot continue accruing rewards or interest
6. Look for liquidation avoidance vectors: can a malicious oracle be set? can the user self-liquidate profitably?
7. Check if liquidation incentives are sufficient for small positions (dust positions may be unliquidatable)

*False Positives:*
- When the protocol supports aToken seizure (transferring receipt tokens instead of underlying), liquidity DoS is mitigated
- When liquidation bots have flash-loan access to provide liquidity atomically
- When dust positions are prevented by minimum position size requirements

## Missing Access Control on Critical Functions (18 findings, high)

*Detection Heuristics:*
1. Search for `external` or `public` functions that modify critical state without `onlyOwner`, `onlyAdmin`, or role-based modifiers
2. Look for `transferFrom(from, ...)` patterns where `from` is a function parameter rather than `msg.sender`
3. Check if oracle address setters, fee configuration, or token support functions have access control
4. Verify that lock/unlock, pause/unpause, and configuration functions require appropriate authorization
5. Look for functions that can be called to spend another user's approved tokens
6. Check if `initialize()` or `init()` functions can be called multiple times or by anyone

*False Positives:*
- When the function is intentionally public (e.g., anyone can trigger a settlement or harvest)
- When the `from` parameter is validated against `msg.sender` inside the function body
- When the contract uses a proxy pattern where access control is enforced at the proxy level
- When the function is a view/pure function that doesn't modify state

## Oracle Price Manipulation via Reserves (18 findings, high)

*Detection Heuristics:*
1. Identify oracle or pricing functions that read AMM `getReserves()` or pool balances directly
2. Check if `uniswapRouter.getAmountsIn()` or `getAmountsOut()` is used for pricing (spot price, not TWAP)
3. Identify LP token valuation that uses `totalSupply()` combined with current reserves
4. Check if the price is consumed in the same transaction it can be manipulated (no TWAP delay)
5. Look for flash-loan-accessible entry points that can be chained with the price-dependent operation
6. Verify whether any manipulation guard (e.g., comparing spot vs TWAP, using Chainlink as a reference) exists

*False Positives:*
- When the protocol uses a TWAP oracle over a sufficiently long window that cannot be economically manipulated
- When the pool has extremely deep liquidity making manipulation cost-prohibitive
- When the price is cross-checked against a Chainlink or other external oracle with deviation bounds
- When the operation using the price is restricted to trusted/whitelisted callers

## Reward Distribution Errors (15 findings, high)

*Detection Heuristics:*
1. Check if reward state is updated before any operation that changes a user's staked balance or share count
2. Verify that liquidated positions have their reward tracking (rewardDebt, shares) zeroed out
3. Look for `distributeRewards` or `updatePool` functions that update timestamps even when no rewards exist
4. Check if migration/initialization functions correctly snapshot all historical reward state
5. Verify unit consistency in accrual rate calculations (seconds vs milliseconds, blocks vs time)
6. Look for the classic MasterChef pattern: `pending = balance * accPerShare - rewardDebt` and verify `rewardDebt` is always updated on balance changes

*False Positives:*
- When the reward system uses a pull-based claim that correctly calculates pending rewards at claim time
- When the protocol intentionally allows continued reward accrual for graceful position wind-down
- When the timestamp update with zero rewards is intentional to prevent reward accumulation during inactive periods

## Stale Oracle Price Data (19 findings, mixed)

*Detection Heuristics:*
1. Search for calls to `latestRoundData()` and check whether `updatedAt` and `answeredInRound` return values are validated
2. Search for `latestAnswer()` usage -- this is deprecated and lacks staleness data
3. For Pyth oracles, check for `getPriceUnsafe()` without subsequent `publishTime` validation
4. Check if the heartbeat/staleness threshold is hard-coded as a single value when the protocol supports multiple assets or chains
5. Verify that `answeredInRound >= roundId` is checked (ensures answer is not carried over from a previous round)
6. Verify that `updatedAt != 0` is checked (ensures the round is complete)
7. Verify that `price > 0` is checked (ensures a valid positive price)

*False Positives:*
- When the protocol only uses a single well-monitored price feed on a single chain with appropriate hardcoded heartbeat
- When the protocol has a separate off-chain monitoring system that pauses operations if oracle data is stale
- When the protocol explicitly documents accepting stale price risk for certain non-critical operations

## TWAP Oracle Miscalculation (27 findings, high)

*Detection Heuristics:*
1. Check if cumulative price variables or historical price arrays are properly updated on every sync/update call
2. Look for conditional branches where some pairs skip updates but still contribute to weighted averages
3. Verify that `totalWeight` equals the sum of individual weights at all times
4. Check for decimal scaling errors: `decimals()` returning the exponent vs `10**decimals()` returning the scaling factor
5. Verify that adding or removing pairs atomically maintains consistent weighting
6. Check if the TWAP accumulator uses a spot price that can be manipulated within a single block
7. Look for missing `previousPrices` or state updates that cause the TWAP to drift from actual market prices

*False Positives:*
- When the TWAP uses a well-tested library (e.g., Uniswap V3 oracle) with known-correct accumulator logic
- When the TWAP is only used for informational/display purposes and not for on-chain pricing decisions
- When the update period is sufficiently long and the oracle is regularly synced by keepers

## Unchecked External Call Return Values (5 findings, mixed)

*Detection Heuristics:*
1. Search for `IERC20(token).transfer(` or `.transferFrom(` calls without wrapping in `require()` or using SafeERC20
2. Check oracle query functions that return `(bool success, ...)` tuples -- verify the `success` value is checked
3. Look for external calls where the return value is explicitly discarded with `(, value)` syntax
4. Check if the protocol imports and uses OpenZeppelin's `SafeERC20` library
5. Verify that `approve()` return values are checked, especially for tokens like USDT that require zero-approval first

*False Positives:*
- When the token is known to always revert on failure (most modern ERC20s)
- When the protocol exclusively uses `safeTransfer`/`safeTransferFrom` wrappers
- When the external call failure is intentionally ignored (e.g., best-effort refund in a catch block)
- When the oracle's `success` flag is checked in a parent function that wraps the call

## Vault Share Inflation Attack (First Depositor) (11 findings, mixed)

*Detection Heuristics:*
1. Check if the vault uses virtual shares/assets offsets (EIP-4626 mitigation)
2. Look for `totalSupply == 0` branches in deposit/mint functions -- what happens on first deposit?
3. Check if there is a minimum deposit amount or dead shares burn on first deposit
4. Verify if the vault's asset balance can be inflated by direct token transfers (donation attack)
5. Check if `mulDivDown` is used for share calculations without virtual offsets
6. Look for the Uniswap V2 pattern of burning `MINIMUM_LIQUIDITY` to the zero address on first mint

*False Positives:*
- When the vault uses virtual shares (e.g., `VIRTUAL_SHARES = 1e6`) which prevents rounding to zero
- When the vault uses internal accounting (not `balanceOf`) that cannot be inflated by donations
- When a minimum deposit amount is enforced that makes the attack economically infeasible
- When the vault is initialized by a trusted deployer with a substantial first deposit
