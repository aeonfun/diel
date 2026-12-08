# rwa

Detection heuristics and false positives per bug category, from audit findings on rwa protocols. See README.md for the source.

## Access Control Bypass (24 findings, mixed)

*Detection Heuristics:*
1. Identify all external/public functions that modify critical state (balances, loans, rewards, governance)
2. Check whether `msg.sender` is directly validated against the expected authorized party
3. Look for patterns where a user-supplied address (receiver, owner, beneficiary) is validated instead of `msg.sender`
4. Search for alternative entry points (e.g., `notifyRewardAmount`) that bypass the access-controlled function (`addRewardToken`)
5. Verify that role-based modifiers (`onlyOwner`, `onlyRole`) are applied consistently across all state-changing functions
6. Check if `depositReward`-style functions can be called with zero amounts to manipulate state without economic cost

*False Positives:*
- When the function is intentionally permissionless by design (e.g., anyone can trigger liquidation of undercollateralized positions)
- When the receiver address validation is sufficient because only the holder benefits from the action
- When additional downstream checks (e.g., token approval, balance requirements) effectively prevent unauthorized execution
- When the function is behind a proxy with separate access control at the proxy level

## Blacklist and Pause Mechanism Blocking Critical Operations (13 findings, medium)

*Detection Heuristics:*
1. Identify all loops that transfer tokens to user-supplied addresses -- check if a single transfer failure reverts the entire operation
2. Look for protocols using USDC, USDT, or other tokens with blacklist/pause capability
3. Check liquidation and auction settlement paths for external calls to pausable contracts
4. Verify if the protocol has a "skip" mechanism or fallback (e.g., escrow to a separate contract) for failed transfers
5. Look for `require(allSuccess)` patterns after batch transfers
6. Check if admin operations depend on all users completing their actions first

*False Positives:*
- When the token used is guaranteed to not have blacklist/pause functionality (e.g., WETH, DAI)
- When individual transfer failures are caught with try/catch and skipped
- When the protocol has an admin override that can force-complete operations regardless of transfer success
- When users can be individually removed from queues by admin action

## Cross-Chain and Bridge Vulnerabilities (29 findings, mixed)

*Detection Heuristics:*
1. Check gas buffer calculations in withdrawal finalization -- verify the buffer accounts for all opcodes between the check and the external call
2. Look for cross-chain message receivers that only verify the bridge contract (`msg.sender`) but not the origin sender address
3. Verify that token amounts are adjusted for decimal differences between source and destination chains
4. Check if failed cross-chain operations have a replay or recovery mechanism
5. Look for hardcoded chain-specific addresses (WETH, routers) that differ across chains the protocol claims to support
6. Verify that challenge periods cannot be bypassed by re-proposing output roots

*False Positives:*
- When the gas buffer is sufficiently large to cover all intermediate operations (typically needs 40,000+)
- When the origin sender is verified against a whitelist of authorized cross-chain contracts
- When the protocol only supports chains where the token has the same decimals
- When message replay is available through the L1CrossDomainMessenger

## Denial of Service via Unbounded Operations (7 findings, mixed)

*Detection Heuristics:*
1. Identify all loops that iterate over user-controlled arrays -- check if the array can grow without bound
2. Look for `MAX_DELEGATES` or similar limits -- check if the cost of reaching the limit is low enough for griefing
3. Search for index-based iteration patterns where cancelled/empty entries are not removed from the array
4. Check if batch operations (settle, distribute, claim) iterate over all users rather than allowing per-user processing
5. Look for gas-intensive operations inside loops (storage reads/writes, external calls)
6. Verify that queue-based systems compact or garbage-collect processed entries

*False Positives:*
- When the cost of adding elements exceeds the griefing benefit (e.g., minimum stake of 1 ETH per delegation)
- When the maximum array size is small enough to always fit within block gas limits
- When the iteration can be performed in multiple transactions (paginated processing)
- When only authorized parties (admin) can add elements to the array

## First Depositor / Vault Share Inflation Attack (6 findings, mixed)

*Detection Heuristics:*
1. Check if the vault's share calculation uses `(assets * totalSupply) / totalAssets()` without a minimum deposit
2. Verify if `totalAssets()` includes tokens that can be directly transferred to the vault (donations)
3. Look for absence of "dead shares" -- shares minted to address(0) or a burn address on first deposit
4. Check if `POINTS_MULTIPLIER` or similar precision constants are large enough that a 1-share holder can inflate `pointsPerShare` to cause overflow
5. Verify whether the `deposit()` function reverts when `shares == 0` to prevent silent loss
6. Check for `require(shares >= minShares)` guards on deposit

*False Positives:*
- When the vault enforces a minimum initial deposit that makes the attack economically infeasible
- When dead shares are minted during vault initialization (e.g., OpenZeppelin's ERC4626 offset)
- When the vault uses virtual shares/assets that add a constant offset to prevent manipulation
- When `totalAssets()` cannot be inflated via direct transfers (pull-only accounting)

## Frontrunning and MEV Exploitation (26 findings, mixed)

*Detection Heuristics:*
1. Identify functions that change exchange rates, reward rates, or token prices -- check if they can be observed in the mempool
2. Look for reward distribution functions where deposits/withdrawals are unrestricted around the distribution call
3. Check for governance vote/reset functions at epoch boundaries that can be ordered to game bribe distribution
4. Verify if swap functions compute slippage on-chain (quoter in same tx) rather than accepting user-supplied minimums
5. Look for auction mechanisms where bids can be observed and outbid in the same block
6. Check for admin functions (index swapping, token removal) that can be frontrun to change array indices

*False Positives:*
- When the function uses a commit-reveal scheme that prevents observation of pending transactions
- When reward distribution uses snapshots taken before the distribution transaction
- When the protocol operates on a chain with private ordering (e.g., Flashbots Protect by default)
- When the economic profit from the frontrun is less than the gas cost

## Funds Permanently Locked or Frozen (39 findings, mixed)

*Detection Heuristics:*
1. Look for contracts that receive ETH/tokens without a corresponding withdrawal mechanism for all failure scenarios
2. Check if epoch/round processing functions can get stuck due to unsatisfied preconditions (open liens, pending operations)
3. Verify that cross-chain finalization functions allow replay when the underlying call fails
4. Search for merge/burn operations that destroy positions -- verify all claimable value is extracted first
5. Check for `selfdestruct` usage in sale contracts -- verify funds are sent to the correct recipient
6. Look for time-locked withdrawals where the lock can be extended indefinitely by external state

*False Positives:*
- When admin emergency withdrawal functions exist that can recover stuck funds
- When the stuck amount is bounded to dust (< 1 wei per user)
- When alternative claim paths exist (e.g., claiming through a different contract)
- When the protocol explicitly documents that unclaimed funds after a deadline are forfeited

## Governance and Voting Manipulation (27 findings, mixed)

*Detection Heuristics:*
1. Check if delegation functions enforce a minimum token balance to prevent dust-delegation attacks
2. Look for MAX_DELEGATES limits that can be reached by creating many small positions
3. Verify that proposal submission through signatures validates aggregate voting power against the threshold
4. Check if vote revocation (via vesting revoke, unstake, etc.) correctly calculates the amount to subtract
5. Look for epoch boundary timing attacks where vote/reset/claim ordering can be exploited
6. Verify that governance state transitions (Pending -> Active -> Executed) have proper guards

*False Positives:*
- When the cost of creating 1024 positions exceeds the value of griefing the target
- When delegation limits can be reset by the victim (self-delegate to clear)
- When proposal spam has no material impact due to quorum requirements
- When vote weight is snapshot-based and cannot be manipulated at time of voting

## Incorrect State and Accounting Updates (40 findings, high)

*Detection Heuristics:*
1. Identify all functions that iterate over arrays/stacks and modify elements -- check if the loop variable references the updated or original data
2. Look for transfer/buyout/migration functions that move assets between vaults or positions -- verify all accounting variables (slope, intercept, epoch data, total supply) are updated on both sides
3. Search for paired operations (add/subtract, mint/burn) that should net to a specific change -- verify the arithmetic is correct
4. Check that `transferFrom` / `setPayee` functions update all associated state (interest accumulators, reward trackers)
5. Look for functions with `updateDebt` modifiers -- verify that passed parameters use the same debt calculation as the modifier
6. Identify state hash / checkpoint mechanisms -- verify they capture all relevant state changes

*False Positives:*
- When the "stale" data is intentionally used as a snapshot for comparison purposes
- When the function is only called once per position (single-element iteration)
- When downstream functions independently recalculate state from source of truth
- When the accounting difference is dust-level and bounded by design

## Liquidation Mechanism Flaws (30 findings, mixed)

*Detection Heuristics:*
1. Check if the liquidation function's debt parameter uses the same calculation as the internal debt update (with/without discounts)
2. Verify that liquidation marks the position as liquidated to prevent re-entry
3. Look for external calls within the liquidation path that can revert (pausable tokens, blacklisted addresses, failed auctions)
4. Check if auction settlement correctly handles the no-bid case -- verify all accounting is updated
5. Verify that liquidation is possible even when external dependencies (oracles, NFT contracts) are temporarily unavailable
6. Check that the liquidation price/threshold correctly accounts for accrued interest, fees, and discounts

*False Positives:*
- When the discount profile is intentionally set to zero (e.g., `NoDiscountProfile`) and no other profiles will be used
- When the multiple-call behavior is intentional (e.g., partial liquidations)
- When external call failures are caught with try/catch and handled gracefully
- When the no-bid case is handled by a separate admin function

## Non-Standard ERC20 Token Handling (9 findings, medium)

*Detection Heuristics:*
1. Search for `transferFrom` calls where the amount parameter is directly used in subsequent accounting without measuring actual balance change
2. Look for protocols that accept user-specified token addresses or maintain a whitelist that could include fee-on-transfer tokens
3. Check if `approve` is called without first setting allowance to zero (breaks with USDT)
4. Verify if the contract has reentrancy guards on functions that call `transferFrom` for potential ERC777 hooks
5. Check for zero-value transfers that could revert with certain tokens (LEND)
6. Look for rebasing token usage where `balanceOf` changes between transactions without transfers

*False Positives:*
- When the protocol explicitly restricts to a known set of standard tokens (e.g., only WETH)
- When fee-on-transfer tokens are explicitly excluded via a whitelist and the whitelist cannot include upgradeable tokens
- When the protocol uses `safeTransferFrom` from OpenZeppelin (handles non-returning tokens but not fee-on-transfer)
- When balance-before/after pattern is already implemented

## Oracle and Price Manipulation (11 findings, high)

*Detection Heuristics:*
1. Identify all functions that read on-chain prices from AMM pools (`getReserves()`, `getRate()`, `slot0()`, `baseAmount()`)
2. Check if these spot prices are used for collateral valuation, liquidation decisions, or value transfers
3. Verify if LP token pricing uses the correct formula for the specific pool type (Curve stable vs. Balancer weighted vs. Uniswap)
4. Look for absence of TWAP or Chainlink oracle cross-checks on pool-derived prices
5. Check if the function can be called within the same transaction as a large swap (enabling flash loan manipulation)
6. Verify that oracle prices include staleness checks (`updatedAt` timestamp validation)

*False Positives:*
- When the protocol uses Chainlink oracles with proper staleness checks as the primary price source
- When TWAP with sufficient window (e.g., 30 minutes) is used instead of spot price
- When the function includes a manipulation-resistant pricing formula (e.g., virtual price for Curve)
- When access is restricted to trusted keepers who submit prices off-chain

## Precision Loss and Rounding Errors (14 findings, mixed)

*Detection Heuristics:*
1. Search for division operations that occur before multiplication in the same expression -- check if intermediate results can round to zero
2. Look for mixed-precision arithmetic where WAD (1e18) scaled values interact with token amounts of different decimals
3. Check for unsafe type casts from uint256 to uint128/uint96/uint48 without overflow checks
4. Verify that precision multipliers (POINTS_MULTIPLIER, etc.) don't cause overflow when multiplied by large but normal values
5. Look for `mulWadDown` / `divWadDown` usage with non-18-decimal tokens
6. Check reward-per-share calculations when total shares can be very small (1 wei)

*False Positives:*
- When the precision loss is bounded to dust amounts (< 1 wei per user) by design
- When the division-before-multiplication is intentional for gas optimization with bounded inputs
- When the downcast is safe because the value is provably within the target type's range
- When the protocol only supports 18-decimal tokens

## Reward and Yield Distribution Errors (93 findings, high)

*Detection Heuristics:*
1. Identify reward distribution functions -- check if they depend on state that is updated in a separate transaction or later in the same function
2. Look for `checkpoint()` or `notifyRewardAmount()` functions that read `balanceOf(address(this))` -- verify that unclaimed rewards are excluded
3. Search for token merge/burn/transfer operations -- verify that pending rewards are claimed before the source token is destroyed or moved
4. Check for `depositReward()` functions callable with zero amount that still reset `periodFinish` or `rewardRate`
5. Verify that `rewardPerToken` calculations correctly handle the case where `totalSupply == 0` (rewards during zero-staker periods should not be lost)
6. Check for epoch/period boundaries -- verify rewards cannot be claimed for epochs the user did not participate in

*False Positives:*
- When reward loss is bounded to dust amounts due to rounding (< 1 wei per user)
- When the ordering dependency is enforced by an external keeper/bot that always calls in the correct order
- When the protocol intentionally forfeits unclaimed rewards after a grace period
- When the merge function is restricted to admin-only calls that include a claim step

## Missing Slippage Protection in Token Swaps (16 findings, mixed)

*Detection Heuristics:*
1. Identify all swap calls to external DEX routers (Uniswap, Curve, Balancer, etc.)
2. Check whether `amountOutMinimum` / `min_dy` is set to zero, a hardcoded value, or derived from the same pool in the same transaction
3. Verify if the swap function accepts a caller-supplied minimum output parameter -- if not, slippage protection is absent
4. Check for `deadline` parameters set to `block.timestamp` or `type(uint256).max`, which provide no protection
5. Look for reward claiming, rebalancing, or checkpoint flows that trigger swaps internally without user-supplied slippage bounds
6. Confirm that the swap amount is non-trivial (large enough to be profitably sandwiched)

*False Positives:*
- When the swap occurs within a flash loan callback that atomically validates the final output
- When the protocol has a separate off-chain keeper with slippage parameters passed via calldata
- When the token pair is a stablecoin-to-stablecoin swap where deviation is negligible relative to fees
- When the swap amount is dust (e.g., < $1) making sandwich attacks unprofitable

## Unsafe External Calls and Unchecked Return Values (3 findings, mixed)

*Detection Heuristics:*
1. Search for `transfer()` and `transferFrom()` calls that do not check the boolean return value
2. Look for ETH transfers using `payable.transfer()` instead of `call{value:}()` -- the 2300 gas limit may be insufficient
3. Check for low-level `call` to user-supplied addresses without verifying the target has code
4. Verify that `safeTransfer` / `safeTransferFrom` from OpenZeppelin is used instead of raw `transfer` / `transferFrom`
5. Look for patterns where state is updated before a transfer that could fail silently

*False Positives:*
- When the token is known to always revert on failure (e.g., standard OpenZeppelin ERC20)
- When the protocol exclusively uses `safeTransfer` / `safeTransferFrom` wrappers
- When the recipient is always an EOA or a known contract that can receive ETH with 2300 gas
- When the low-level call to a code-less address is intentional (e.g., burning ETH)
