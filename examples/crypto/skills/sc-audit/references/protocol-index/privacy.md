# privacy

Detection heuristics and false positives per bug category, from audit findings on privacy protocols. See README.md for the source.

## Fee-on-Transfer Token Mishandling (4 findings, medium)

*Detection Heuristics:*
1. Search for `transferFrom` calls where the amount parameter is used directly in accounting without measuring actual received balance
2. Look for `balanceOf` checks that compare against the exact expected amount rather than allowing for fee deductions
3. Check if the protocol documentation or whitepaper claims to support "any ERC-20 token" while using direct amount accounting
4. Identify internal balance systems that credit users based on the transfer amount rather than actual receipt
5. Search for patterns like `_increaseInternalBalance(recipient, token, amount)` immediately after `safeTransferFrom`
6. Look for callback-based transfer patterns where the callback verifier expects exact amounts

*False Positives:*
- When the protocol explicitly restricts supported tokens to a whitelist that excludes fee-on-transfer tokens
- When the protocol documentation clearly states fee-on-transfer tokens are not supported and input validation prevents their use
- When the fee is negligible and the protocol accounts for it with a tolerance threshold
- When the protocol only interacts with well-known tokens (USDC, WETH, DAI) that do not charge transfer fees

## Flash Loan Price Manipulation (6 findings, mixed)

*Detection Heuristics:*
1. Search for `balanceOf`, `balances()`, or `getReserves()` calls used to determine prices or collateral ratios within a single function
2. Identify collateral health checks that use instantaneous pool balance distributions rather than oracle prices
3. Look for NFT or token balance gates (`require(token.balanceOf(msg.sender) > 0)`) that can be satisfied via flash loans
4. Check if spot AMM swap output (`getAmountOut`, `quote`) is used for critical valuation rather than TWAP or oracle
5. Search for `melt()`, `furnace`, or burn-rate functions that can be sandwiched with deposits and withdrawals
6. Identify operations where the economic outcome depends on current token supply ratios that can be temporarily altered

*False Positives:*
- When the protocol uses TWAP (Time-Weighted Average Price) instead of spot prices
- When the protocol uses Chainlink or other external oracles that cannot be manipulated by on-chain actions
- When the manipulable value is bounded and the cost of attack exceeds the potential profit
- When the protocol applies a minimum holding period or snapshot mechanism that spans multiple blocks
- When flash loan protection mechanisms (e.g., same-block transfer restrictions) are in place

## Front-Running Initialization and Setup Functions (12 findings, mixed)

*Detection Heuristics:*
1. Search for `initialize()` functions that are `public` or `external` without `onlyOwner`, `initializer`, or factory-based access control
2. Identify proxy contracts where the implementation's `initialize()` can be called directly on the implementation (not through the proxy)
3. Look for first-depositor or first-minter functions that set critical pool state without minimum deposit requirements
4. Check for `approve()` implementations that directly overwrite allowance without requiring it to be zero first
5. Search for token approval patterns (USDT-style) where `approve` reverts if current allowance is non-zero, breaking subsequent GroupBuy or pool operations
6. Identify time-sensitive operations where front-running the transaction changes the economic outcome (e.g., price updates before swaps)

*False Positives:*
- When initialization is called atomically in the same transaction as deployment (e.g., inside a factory's `create` function)
- When the `initializer` modifier from OpenZeppelin is properly applied and the implementation contract is also initialized
- When front-running the initialization has no meaningful impact (e.g., the parameters are fixed regardless of caller)
- When a factory contract controls both deployment and initialization in a single transaction

## Incorrect Collateral Valuation (8 findings, mixed)

*Detection Heuristics:*
1. Compare the collateral valuation function against the actual cost of liquidating/exiting that collateral position on the underlying protocol
2. Check if LP token valuations account for withdrawal fees, swap fees, and slippage from the underlying AMM/protocol
3. Identify hardcoded price assumptions for stablecoins (USDC, USDT, DAI) that bypass oracle price feeds
4. Search for inconsistencies between how collateral is valued at loan opening vs. at liquidation vs. at loan closure
5. Verify that all fees charged by external protocols (Synthetix exchange fees, Lyra withdrawal fees, Curve exit fees) are reflected in valuation
6. Check if the same valuation function is used consistently across all code paths (open, close, liquidate, increase collateral)

*False Positives:*
- When fee discrepancies are within the safety margin provided by the over-collateralization ratio
- When the protocol intentionally undervalues collateral as a conservative safety measure
- When the external protocol's fee structure is fixed and immutable, making cached values reliable
- When the valuation is only used for display purposes, not for critical lending decisions

## Missing Access Control on Sensitive Functions (13 findings, mixed)

*Detection Heuristics:*
1. Search for `public` or `external` functions that transfer tokens to `msg.sender` without verifying `msg.sender` is the rightful owner
2. Identify functions where a contract acts as an intermediary (approved to burn/transfer) but does not validate who triggered the action
3. Look for `initialize()` functions without access control that can be front-run after deployment
4. Check for functions that push to unbounded arrays on behalf of any address, enabling griefing
5. Verify that `burn()` functions check both that the caller is approved AND is the intended depositor/minter
6. Search for patterns where approval given to a contract can be exploited by a third party calling that contract

*False Positives:*
- When the function is intentionally permissionless by design (e.g., liquidation functions anyone should be able to call)
- When the operation is harmless regardless of who calls it (e.g., triggering a public price update)
- When there are indirect access controls through other mechanisms (e.g., the function only operates on `msg.sender`'s own data)
- When the initialization function is called within the constructor or deployment script atomically

## Missing Event Emissions After Sensitive Actions (3 findings, medium)

*Detection Heuristics:*
1. Identify all `external` and `public` functions that modify state variables and verify each emits an appropriate event
2. Focus on admin-only functions (parameter changes, role assignments, pausing) -- these are highest priority for event emission
3. Check upgrade and initialization functions for event emissions
4. Verify that token transfers, approvals, and balance changes emit standard ERC-20/721 events
5. Look for functions that change mappings (whitelist, permissions, configurations) without logging
6. Search for `onlyOwner`, `onlyAdmin`, or similar modifiers and verify the associated functions emit events

*False Positives:*
- When the function is a pure computation or view function that does not change state
- When the event is emitted by a downstream function call (e.g., OpenZeppelin's `_transfer` emits `Transfer`)
- When the state change is inherently visible on-chain and does not need event-based indexing
- When the protocol is intentionally designed without off-chain monitoring requirements

## Missing Two-Step Ownership Transfer (4 findings, high)

*Detection Heuristics:*
1. Search for `transferOwnership` functions that immediately set the new owner without a pending/accept mechanism
2. Check if the contract inherits from OpenZeppelin's `Ownable` (single-step) vs. `Ownable2Step` (two-step)
3. Look for admin/governance roles that are transferred in a single function call
4. Verify that critical protocol contracts (treasury, governance, vault) use two-step ownership patterns
5. Check if there is a `renounceOwnership()` function that could accidentally be called

*False Positives:*
- When ownership is managed by a multisig or governance contract that inherently provides verification before execution
- When the contract is immutable and ownership is not transferable by design
- When the contract uses a timelock that provides a delay window to cancel erroneous transfers
- When the owner role has no meaningful privileges

## Critical Operations Blocked During Pause or Freeze (13 findings, mixed)

*Detection Heuristics:*
1. Search for `whenNotPaused` modifier applied to `closeLoan`, `repayDebt`, `addCollateral`, or `increaseCollateral` functions
2. Check if interest/fee accrual mechanisms continue during paused state without compensating users
3. Identify external circuit breakers or staleness checks that block all vault operations including protective ones
4. Verify that liquidation can still occur when the protocol is paused (otherwise bad debt accumulates)
5. Look for parameter changes that can be applied during pause, trapping users in unfavorable conditions after unpause
6. Check if `closeLoan` requires collateral valuation even when the user is repaying their full debt (no collateral pricing needed)

*False Positives:*
- When the pause is extremely short-lived (single block) and interest accrual is negligible
- When the protocol has a separate emergency withdrawal function that remains active during pause
- When interest accrual is also paused during the freeze period
- When the pause only blocks new loan creation but allows repayments and collateral additions

## Reentrancy via Token Callbacks (19 findings, mixed)

*Detection Heuristics:*
1. Identify functions that perform token transfers (especially in loops) followed by or interleaved with state updates
2. Check if the protocol supports arbitrary ERC-20 tokens -- ERC-777 tokens with `tokensReceived` hooks are common vectors
3. Look for missing `nonReentrant` modifiers on functions that contain external calls
4. Search for the pattern where `balanceOf()` is read before transfers but the balance is not yet updated when callback fires
5. Check if state like `totalSupply`, `basketsNeeded`, or debt accounting is updated before all transfers complete
6. Look for callback patterns (`ITimeswapMintCallback`, `onERC1155Received`, etc.) where the callee can execute arbitrary code

*False Positives:*
- When the protocol exclusively supports well-known tokens (USDC, WETH) that do not have callback mechanisms
- When all state updates strictly follow the Checks-Effects-Interactions (CEI) pattern with no remaining state to exploit
- When a `nonReentrant` guard is applied globally across all entry points (not just the individual function)
- When the callback is invoked on a trusted contract address rather than `msg.sender`

## Rounding and Truncation Errors (14 findings, mixed)

*Detection Heuristics:*
1. Identify functions that compute the same economic value using different aggregation orders (sum-then-divide vs. divide-then-sum)
2. Search for comparisons between two independently computed values that should be equal (e.g., `proposedAmount >= totalCollateral`)
3. Look for discrete time-interval calculations where `block.timestamp` is stored instead of the truncated interval boundary
4. Check for precision multipliers computed from token decimals -- tokens with decimals > 18 can cause multipliers to round to zero
5. Find division operations where the divisor is large relative to the numerator, especially in loops
6. Look for `customPrecisionMultipliers = 10**(18 - decimals)` patterns where `decimals` could be > 18

*False Positives:*
- When truncation errors are within acceptable dust thresholds (e.g., less than 1 wei)
- When the protocol explicitly accounts for rounding by using a dust threshold in comparisons
- When `mulDiv` or similar full-precision arithmetic libraries are used to prevent intermediate truncation
- When the truncation always favors the protocol (rounding against the user), which is intentional design

## Stale Oracle Data (10 findings, medium)

*Detection Heuristics:*
1. Search for `latestRoundData()` calls and verify that `answeredInRound >= roundID` is checked (round completeness)
2. Verify that heartbeat/staleness thresholds match the actual oracle update frequency for the specific feed (e.g., ETH/USD has 1-hour heartbeat, not 24 hours)
3. Check if `aggregator()` min/max answer bounds are cached in the constructor rather than fetched dynamically
4. Look for oracle deprecation handling -- does `refresh()` or `latestRoundData()` revert permanently if the oracle is deprecated?
5. Identify whether a fallback price mechanism exists when the primary oracle is unavailable
6. Check if the protocol uses `try/catch` around oracle calls to handle failures gracefully

*False Positives:*
- When the protocol only uses well-established, high-frequency oracle feeds (e.g., ETH/USD with 1-hour heartbeat) and the staleness window is appropriately set
- When the protocol has admin-controlled fallback mechanisms that can be activated during oracle failures
- When oracle values are only used for non-critical operations (e.g., UI display only)

## Stuck or Permanently Locked Funds (8 findings, mixed)

*Detection Heuristics:*
1. Identify all withdrawal and redemption paths -- verify that at least one path works even when external dependencies fail
2. Check if oracle reverts (stale price, out-of-bounds) can permanently block the only withdrawal function
3. Look for contracts that receive tokens but have no `rescueTokens()` or `sweep()` function for accidentally sent assets
4. Verify that a single collateral failure does not cascade to block all operations on the entire protocol
5. Search for hardcoded swap amounts or oracle parameters that could become invalid as market conditions change
6. Check if the protocol handles the case where external contracts are paused, deprecated, or upgraded

*False Positives:*
- When the protocol has an admin-controlled emergency withdrawal function that bypasses normal checks
- When stuck funds are limited to dust amounts that are economically insignificant
- When the condition that causes locking is temporary and self-resolving (e.g., oracle will eventually update)
- When there is a governance mechanism to migrate or rescue stuck funds
