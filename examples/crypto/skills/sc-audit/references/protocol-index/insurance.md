# insurance

Detection heuristics and false positives per bug category, from audit findings on insurance protocols. See README.md for the source.

## ERC Standard Non-Compliance (8 findings, high)

*Detection Heuristics:*
1. Check if the contract claims EIP-4626 compliance (in comments, docs, or by inheriting IERC4626) and compare against the full specification
2. Verify all required EIP-4626 functions exist: `deposit`, `mint`, `withdraw`, `redeem`, `totalAssets`, `convertToShares`, `convertToAssets`, `maxDeposit`, `maxMint`, `maxWithdraw`, `maxRedeem`, `previewDeposit`, `previewMint`, `previewWithdraw`, `previewRedeem`
3. Check if `max*` functions return 0 when the corresponding operation is disabled or paused
4. Verify that `preview*` functions account for fees and accurately reflect what the user will receive
5. Search for `safeApprove` usage with tokens known to revert on non-zero to non-zero approval changes (USDT)
6. Look for ERC1155 `safeTransferFrom` in loops where one receiver's callback failure blocks all transfers
7. Check if `totalAssets` correctly tracks all managed assets including those distributed or locked

*False Positives:*
- When the protocol explicitly documents deviations from the standard and does not claim full compliance
- When the protocol is not intended to integrate with external EIP-4626 aggregators
- When `safeApprove` is only used with tokens that do not have the non-zero allowance restriction
- When ERC1155 transfers are only made to contracts known to implement the receiver interface

## Fee-on-Transfer Token Incompatibility (5 findings, medium)

*Detection Heuristics:*
1. Search for `safeTransfer` or `safeTransferFrom` calls where the transferred amount is directly used in subsequent accounting without measuring actual balance change
2. Look for contracts that receive tokens and then forward the same nominal amount to another address
3. Identify deposit functions that credit users with the input amount rather than the actual received amount
4. Check if the protocol documents which tokens it supports and whether fee-on-transfer tokens are explicitly excluded
5. Look for patterns where `balanceOf` is not checked before and after transfers

*False Positives:*
- When the protocol explicitly whitelists only tokens without transfer fees and enforces this at the contract level
- When the protocol documentation clearly states fee-on-transfer tokens are not supported and integration partners are aware
- When separate handling exists for fee-on-transfer tokens (e.g., measuring balance deltas)

## Front-Running and Sandwich Attacks (20 findings, high)

*Detection Heuristics:*
1. Search for pool withdrawal functions (`exitPool`, `returnFunds`, `finalize`) that lack minimum output amount parameters
2. Identify deposit functions without price boundary or slippage parameters
3. Look for state transition functions (timeout, liquidation, fraud proof) that reward the caller and are front-runnable
4. Check for two-step processes (approve + action) where the action can be front-run after observing the approval
5. Search for `block.timestamp` comparisons in time-sensitive operations that are observable before execution
6. Look for functions that modify AMM weights or swap fees without cooldown periods

*False Positives:*
- When transactions are submitted via private mempools (e.g., Flashbots) as documented protocol procedure
- When slippage parameters exist and are properly set by callers
- When trading is disabled before settlement (e.g., swap paused during finalization)
- When commit-reveal schemes are used for sensitive state transitions
- When operations are atomic and cannot be meaningfully sandwiched

## Missing Input Validation (13 findings, medium)

*Detection Heuristics:*
1. Search for constructors and `initialize` functions, then check if all address parameters are validated against `address(0)` and cross-checked with related contracts
2. Identify numeric parameters (timestamps, fees, periods) without minimum value checks
3. Look for string parameters without empty-string checks where the value has functional significance
4. Check if array lengths are cross-validated between cooperating contracts (e.g., validator token count vs vault token count)
5. Search for `setSwapFee`, `setManager`, or similar setter functions without adequate input bounds
6. Look for timestamp parameters not validated against `type(uint32).max` for packed storage compatibility
7. Verify that signature/nonce validation exists for replay-sensitive operations

*False Positives:*
- When invalid parameters are caught by downstream calls (e.g., Balancer's own validation catches swap fee bounds)
- When the trust model explicitly accepts that deployers are trusted to provide correct parameters
- When factory contracts handle deployment and enforce all cross-contract invariants
- When parameters are immutable after construction and verified off-chain before deployment

## Oracle and Price Feed Misconfiguration (11 findings, high)

*Detection Heuristics:*
1. Search for `latestRoundData()` calls and verify all return values are checked (`roundId`, `price`, `updatedAt`, `answeredInRound`)
2. Look for hardcoded decimal assumptions (e.g., `* 1e10` or `/ 1e8`) instead of dynamic `decimals()` calls
3. Check if `updatedAt` or `answeredInRound` is validated against staleness thresholds
4. For L2 deployments (Arbitrum, Optimism), verify sequencer uptime feed is consulted
5. Identify price ratio calculations between two feeds and verify decimal normalization handles different precisions
6. Check if `price > 0` is validated (negative or zero price from oracle)
7. Look for `minTokenOut` set to 0 in redemptions that rely on oracle-reported exchange rates

*False Positives:*
- When the protocol only uses well-known feeds with consistent decimals and documents this restriction
- When oracle wrapper contracts handle decimal normalization and staleness checks centrally
- When the protocol operates only on L1 Ethereum (sequencer check not needed)
- When TWAP oracles are used instead of spot oracles, making staleness less critical

## Precision Loss and Rounding Errors (7 findings, medium)

*Detection Heuristics:*
1. Search for arithmetic expressions where division precedes multiplication (e.g., `a / b * c` instead of `a * c / b`)
2. Look for reward rate calculations with large denominators (durations in seconds) and verify the rounding impact
3. Identify interest accrual functions and check if they are callable at arbitrary frequency, allowing compounded rounding loss
4. Search for `/ totalSupply()` or similar divisors that can be zero
5. Look for price ratio calculations between feeds with different decimals where normalization may lose precision
6. Check if intermediate calculations use sufficient precision (e.g., multiplying by `1e18` before dividing)
7. Identify functions where returned values pass through multiple division operations

*False Positives:*
- When rounding errors are within acceptable bounds for the protocol's economic model (e.g., sub-wei amounts)
- When division-before-multiplication is intentional for specific accounting reasons and the precision loss is documented
- When `totalSupply` cannot be zero due to minimum deposit requirements or dead shares
- When the protocol uses fixed-point math libraries (e.g., PRBMath) that handle precision correctly

## Privileged Role Abuse (15 findings, high)

*Detection Heuristics:*
1. Search for `onlyOwner` or `onlyAdmin` functions that can transfer, migrate, or redirect user funds
2. Identify `setController`, `setManager`, `setKeeper` functions that lack timelocks or multi-sig requirements
3. Look for `sweep` or `recoverERC20` functions without token blacklisting (should exclude pool tokens, underlying assets)
4. Check if registry/factory admin can register arbitrary addresses that gain privileged access to vaults
5. Verify that manager and owner roles have properly separated capabilities
6. Look for functions that can bypass withdrawal limits, fee payments, or notice periods
7. Search for `migrate` patterns that transfer all funds to a new address controlled by a single role

*False Positives:*
- When the privileged role is a timelock-controlled multi-sig with transparent governance
- When the trust model explicitly documents and accepts the admin's power (e.g., early-stage protocol with trusted treasury)
- When emergency functions exist but are properly guarded by delays and multi-party approval
- When sweep functions explicitly exclude protocol-critical tokens

## Reentrancy in External Calls (11 findings, high)

*Detection Heuristics:*
1. Search for external calls (`.transfer`, `.safeTransfer`, `.call`, swap router invocations) that occur before state variable updates
2. Identify functions missing `nonReentrant` modifiers that interact with external contracts
3. Look for user-controlled swap paths or exchange data parameters that could include malicious intermediary tokens
4. Check if ERC777 or ERC1155 tokens with callbacks are supported without reentrancy guards
5. Verify that all entry points sharing state (vault, router, request manager) use a common reentrancy lock
6. Examine snapshot-based accounting (balance before/after patterns) where reentrancy can corrupt the snapshot

*False Positives:*
- When all external entry points consistently use the same `nonReentrant` guard from a shared lock
- When only trusted, well-known tokens without callbacks (e.g., WETH, DAI) are whitelisted
- When swap paths are validated to contain only two tokens (single-hop), preventing malicious intermediaries
- When state updates strictly follow the checks-effects-interactions pattern

## Staking Reward Calculation Errors (10 findings, medium)

*Detection Heuristics:*
1. Search for `notifyRewardAmount` and check if the balance validation accounts for already-earned but unclaimed rewards
2. Look for reward rate calculations that use `rewardsDuration` as denominator - verify rounding impact over long durations
3. Identify shared reward token contracts serving multiple pools and check if balance queries are pool-specific
4. Check if staking/reward claiming is properly gated by epoch start/end timestamps
5. Look for `recoverERC20` functions that can extract reward tokens, acting as a backdoor
6. Verify that reward distribution is paused or rolled over correctly between epochs
7. Search for precision loss in `rewardPerToken` calculations where small `totalSupply` causes significant rounding

*False Positives:*
- When reward durations are short enough that rounding errors are negligible relative to reward amounts
- When the protocol uses separate contracts per pool with isolated reward token balances
- When reward rate updates are restricted to authorized distribution schedules
- When a dedicated reward vesting contract prevents premature claiming

## Unbounded Loops and Gas Exhaustion (6 findings, mixed)

*Detection Heuristics:*
1. Search for `for` loops that iterate over storage arrays without a fixed upper bound or pagination
2. Look for array-shifting patterns in remove operations (O(n) complexity per removal)
3. Identify user-facing functions that can grow arrays without cost limits or size caps
4. Check if critical protocol functions (compensation, liquidation, reward distribution) iterate unbounded arrays
5. Search for `while` loops in queue processing without iteration limits
6. Look for delegation or staking patterns where minimum amounts are not enforced
7. Estimate gas costs for worst-case array sizes and compare against block gas limits

*False Positives:*
- When arrays have a hard cap enforced at insertion time (e.g., maximum 50 tokens in a pool)
- When the protocol is deployed on L2 chains with significantly higher gas limits
- When only trusted operators can grow the arrays (e.g., admin-registered indexes)
- When pagination is implemented, allowing operations to be split across multiple transactions
- When economic incentives prevent array growth (e.g., minimum stake that makes spam expensive)

## Withdrawal Queue Denial of Service (13 findings, high)

*Detection Heuristics:*
1. Search for queue data structures (`nextRequestId`, `lastRequestId`, `queue[]`) and trace all operations that modify queue pointers
2. Identify cancellation flows and verify that the queue head pointer (`nextRequestId`) is properly advanced past cancelled entries
3. Look for `_removeFromQueue` or similar functions that use array shifting - check if the final element is properly removed
4. Check if multiple fulfillment paths (manual, instant, batch) independently check liquidity without coordinating via `reservedLiquidity`
5. Search for unbounded loops in queue processing that iterate over all entries
6. Verify that partial fills update request state consistently (shares, sharePrice, claimableAssets)
7. Look for `fulfillCancelRedeemRequest` that calls `_reduce` with potentially stale or mismatched data

*False Positives:*
- When queue operations are limited to trusted operators with off-chain coordination
- When queue size is bounded by a maximum number of pending requests
- When cancellations are synchronous and immediately clean up all queue state
- When the protocol uses a mapping-based design instead of sequential queue that avoids head-of-line blocking
