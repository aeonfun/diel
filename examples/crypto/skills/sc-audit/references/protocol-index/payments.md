# payments

Detection heuristics and false positives per bug category, from audit findings on payments protocols. See README.md for the source.

## Frontrunning and State Invalidation (34 findings, mixed)

*Detection Heuristics:*
1. Identify functions where success depends on state that another party can modify in the same block (history hashes, nonces, balances, authorization lists)
2. Check if order cancellation or parameter changes can be front-run to fill/exploit before the cancellation takes effect
3. Look for operations that use predictable sequence numbers (auto-incrementing IDs) where an attacker can front-run to claim the expected ID
4. Verify if authorization/revocation patterns allow the revoked party to re-authorize themselves through intermediaries before revocation completes
5. Check if blacklist/freeze mechanisms can be circumvented by monitoring the mempool and moving assets before the block is mined
6. Look for deposit/stake functions that can be front-run before reward distribution events to capture a disproportionate share

*False Positives:*
- When the protocol is deployed on L2s with sequencer-based ordering (no public mempool)
- When commit-reveal schemes or private submission channels (Flashbots Protect) are required by the protocol
- When the operation has a time delay that makes single-block front-running insufficient
- When the front-run can only cause a revert (griefing) with no economic benefit to the attacker and trivial cost to retry
- When minimum lock durations prevent flash-deposit-claim-withdraw attacks

## Input Validation and Missing Checks (35 findings, mixed)

*Detection Heuristics:*
1. Check all `external` and `public` functions for missing `require` statements on input parameters
2. Look for address parameters used as recipients, token contracts, or authorized parties without `address(0)` checks
3. Verify that functions accepting multiple arrays validate length consistency (`require(a.length == b.length)`)
4. Check initialization and configuration functions for complete validation of all fields (especially BPS values should be <= 10000)
5. Look for user-controlled time, amount, or index parameters without upper/lower bound enforcement
6. Verify that functions called with user-supplied contract addresses validate the contract exists (code size > 0) or is registered

*False Positives:*
- When address(0) is a valid sentinel value in the protocol's design (e.g., representing native ETH)
- When array lengths are implicitly matched by struct packing or ABI encoding
- When the parameter range is validated by downstream function calls that revert on invalid values
- When the function is only callable by a trusted admin who is expected to provide correct inputs
- When bounds are enforced at the frontend/application layer and the contract is not intended for direct interaction

## Locked or Lost Funds (79 findings, mixed)

*Detection Heuristics:*
1. Search for `payable` functions and verify that excess `msg.value` beyond the required amount is refunded to the sender
2. Check if ETH/token transfers to external addresses have fallback handling (try/catch with alternative storage)
3. Verify that token rescue/recovery functions update all internal accounting variables (lastBalance, totalDeposited, etc.)
4. Look for functions that depend on external contract calls (minters, bridges, oracles) and verify there is an emergency bypass if those contracts are paused or unavailable
5. Check if functions accepting `msg.value` for ETH payments also handle ERC20 payment paths -- ETH sent on ERC20 paths is typically lost
6. Verify that escrowed tokens have an expiration-based release mechanism if the counterparty becomes unresponsive

*False Positives:*
- When excess ETH is intentionally treated as a tip or donation (documented and expected behavior)
- When the fee recipient is a known, controlled multisig that can always receive ETH
- When rescue functions are only used for accidentally sent tokens that are not part of the protocol's accounting
- When the protocol has a comprehensive emergency shutdown mechanism that can release all funds
- When the dependent external contract has its own escape hatch or is immutable and cannot be paused

## Privilege Escalation and Access Control (26 findings, mixed)

*Detection Heuristics:*
1. Check if external plugin/module calls can block critical protocol functions (staking, withdrawing, slashing) by reverting
2. Verify that admin parameter changes (fees, rates, addresses) have timelocks and reasonable bounds
3. Look for delegation patterns where the delegated user can further delegate or resist revocation
4. Check if `DEFAULT_ADMIN_ROLE` or `owner` can unilaterally approve, transfer, or burn user funds
5. Verify that role granting/revoking follows the principle of least privilege
6. Look for `onlyOwner` functions that can be called without multi-sig or governance constraints on high-value operations

*False Positives:*
- When the admin is a governance contract (Timelock + Governor) with community oversight
- When plugins are only addable by a DAO vote and the plugin code is audited
- When fee changes only apply to new orders created after the change
- When the admin role is renounced or transferred to a governance contract after deployment
- When the protocol is explicitly designed as a trusted/custodial system

## Reentrancy via External Calls (25 findings, mixed)

*Detection Heuristics:*
1. Identify functions that make external calls (`.call`, `.transfer`, `.send`, `safeTransferFrom`, ERC20 `transfer`) followed by state updates
2. Check if the Checks-Effects-Interactions (CEI) pattern is violated -- state changes must happen before external calls
3. Look for custom reentrancy guards that use business logic variables instead of dedicated lock variables; these can often be reset by privileged callers during execution
4. Verify that callback-triggering token standards (ERC777 `tokensToSend`/`tokensReceived`, ERC721 `onERC721Received`) are handled with reentrancy protection
5. Check if order nonces, balance mappings, or allowance trackers are updated after the external interaction loop completes
6. Look for cross-function reentrancy where re-entering a different function (not the same one) can manipulate shared state

*False Positives:*
- When the external call target is a trusted, immutable contract with no callback mechanism
- When the function uses OpenZeppelin `nonReentrant` modifier correctly on all entry points sharing state
- When all state updates are performed strictly before any external calls (proper CEI)
- When the token involved is a standard ERC20 with no hooks (not ERC777, not ERC721, no transfer callbacks)
- When the contract balance is validated post-transfer using before/after balance checks

## Reward Accounting Errors (23 findings, mixed)

*Detection Heuristics:*
1. Trace every path from deposit to claim to withdrawal and verify that `userRewardDebts` and `cachedUserRewards` are updated with matching precision (both 36 dp or both 18 dp)
2. Check if `cachedUserRewards` or equivalent accumulator is reset to zero after a successful claim
3. Verify that removing a reward token from the active list still allows pending claims, or that all users are force-claimed before removal
4. Check if the order of operations in `_withdrawUpdateRewardState` resets debt before computing unclaimed amounts
5. Look for `accumulatedRewardsPerShare` updates that could revert due to underflow when `lastRewardTime > block.timestamp`
6. Confirm that `_accumulateExternalRewards()` cannot enter an infinite loop when delta computation conditions produce unexpected values

*False Positives:*
- When precision alignment is maintained throughout the deposit-claim-withdraw lifecycle (all values consistently 36 dp or divided at the same stage)
- When reward token removal transitions to a "claim-only" mode preserving accrued balances
- When cached rewards are provably zeroed on every claim path
- When the protocol uses a battle-tested reward distribution library (e.g., Synthetix `StakingRewards` pattern)

## Share Inflation / First Depositor Attack (7 findings, mixed)

*Detection Heuristics:*
1. Check if the first deposit creates shares at a 1:1 ratio without enforcing a minimum deposit amount
2. Verify whether `totalAssets` can be increased independently of `totalShares` (e.g., direct token transfers to the contract address)
3. Look for division operations like `amount * totalShares / totalAssets` where rounding to zero is possible when `totalAssets >> totalShares`
4. Check if a `pointsPerShare` or `accumulatedRewardsPerShare` accumulator can overflow when `totalStaked` or `totalShares` is artificially small
5. Verify if the pool enforces dead shares (initial shares minted to address(0)) or a minimum initial deposit
6. Look for `distributeRewards()` functions that divide by `totalStaked` without ensuring `totalStaked` is above a safe minimum

*False Positives:*
- When the protocol enforces a minimum first deposit large enough to prevent economically viable attacks
- When dead shares are minted to `address(0)` during initialization (e.g., Uniswap V2's `MINIMUM_LIQUIDITY`)
- When `totalAssets` is calculated exclusively from tracked deposits (not `balanceOf`), preventing donation attacks
- When the share calculation uses virtual offsets (`totalShares + 1`, `totalAssets + 1`) following ERC-4626 recommendations
- When the pool is initialized by a trusted deployer with a significant initial deposit

## Unbounded Loop Denial of Service (16 findings, mixed)

*Detection Heuristics:*
1. Identify all `for` and `while` loops where the upper bound is derived from a storage array, external call return value, or user-supplied parameter
2. Check if the loop body performs external calls (`.call`, `.transfer`, `safeTransfer`) or storage writes (`SSTORE` operations)
3. Estimate the gas cost per iteration and determine at what array length the function would exceed the block gas limit
4. Look for loops over `plugins`, `rewardTokens`, `markets`, or `assets` arrays that can grow over the protocol's lifetime
5. Check if there are any `unchecked` increment patterns that could be skipped under certain conditions, causing infinite loops
6. Verify that critical functions (withdraw, claim, settle, execute) are not gated by the successful completion of a potentially unbounded loop

*False Positives:*
- When the array length is bounded by a protocol-enforced maximum (e.g., `require(assets.length <= MAX_ASSETS)`)
- When the loop only performs view/pure operations with minimal gas cost per iteration
- When the protocol is designed to operate with a fixed, small set of items (e.g., max 5 reward tokens enforced at add time)
- When pagination or batch processing is already implemented
- When the loop has a `break` condition that guarantees early termination in practice

## Unsafe ERC20 Token Handling (8 findings, mixed)

*Detection Heuristics:*
1. Search for bare `IERC20.transfer()` and `IERC20.transferFrom()` calls (without `safeTransfer`/`safeTransferFrom` wrappers)
2. Check for `safeApprove()` calls that are not preceded by a reset to zero, especially in functions that can be called multiple times
3. Look for deposit/stake functions that credit the full input `amount` without measuring the actual balance change (vulnerable to fee-on-transfer tokens)
4. Verify that the protocol documents which ERC20 tokens are supported and whether non-standard tokens are expected
5. Check if `approve()` is used with a non-zero value when the current allowance may be non-zero

*False Positives:*
- When the protocol explicitly restricts to a known set of standard ERC20 tokens (e.g., WETH, DAI, USDC)
- When `SafeERC20` library is imported and consistently used for all external token operations
- When the approval is always called immediately after setting allowance to zero in the same transaction
- When the protocol uses `increaseAllowance`/`decreaseAllowance` instead of `approve`

## Unsafe ETH Transfer Methods (10 findings, medium)

*Detection Heuristics:*
1. Search for all uses of `.transfer()` and `.send()` on `payable` addresses throughout the codebase
2. Verify if the recipient address can be a smart contract (user-supplied parameter or state variable that could hold a contract address)
3. Check if failed ETH transfers have a fallback mechanism (e.g., pull-based withdrawal to a different address)
4. Determine if the transfer failure would permanently lock funds or brick critical protocol functions
5. Look for patterns where the transfer target is a user who originally sent ETH (refund patterns) -- these are high risk since the user's wallet may have changed

*False Positives:*
- When the recipient is guaranteed to be an EOA (e.g., validated via `tx.origin == msg.sender` or ECDSA signature requirement)
- When a separate `withdrawTo(address)` function exists that allows specifying an alternative recipient
- When the ETH amount is trivially small and the protocol can function without this transfer succeeding
- When the contract only runs on chains where gas costs are guaranteed to remain stable (unlikely long-term)

## Unsafe NFT Minting and Transfer (32 findings, mixed)

*Detection Heuristics:*
1. Search for all `_mint()` calls and verify they should not be `_safeMint()` -- look at whether the recipient is user-controlled
2. Search for `transferFrom()` on ERC721 contracts and verify `safeTransferFrom()` is more appropriate
3. Check if fallback/rescue mechanisms for failed NFT transfers allow withdrawal to a different address
4. When `_safeMint()` is used, verify that state updates happen BEFORE the mint (to prevent reentrancy via `onERC721Received`)
5. Look for protocols that check `supportsInterface` to determine ERC721 vs ERC1155 handling -- some tokens support both and may be misrouted
6. Verify that batch mint/transfer operations validate array lengths match between token IDs and recipients

*False Positives:*
- When the recipient is always an EOA (enforced by protocol logic or `tx.origin` check)
- When `_mint()` is intentionally used for gas efficiency and all recipients are known to be compatible
- When an alternative pull-based claim mechanism allows the rightful owner to specify a different receiving address
- When the NFT has no economic value and losing it causes no harm to the recipient
- When `_safeMint()` is used with proper reentrancy guards and state updates before the mint

## Voting Power Manipulation (28 findings, mixed)

*Detection Heuristics:*
1. Check if voting power snapshots use `>=` comparison with `block.number` allowing same-block double-voting via token transfers
2. Verify that `unstake()` removes voting power from the token owner, not `msg.sender`, when third-party unstaking is allowed
3. Look for voting power calculations that depend on mutable parameters (multipliers, base rates) without storing the original stake-time value
4. Confirm that `totalVotingPower` is snapshotted when a proposal is created, not read dynamically during vote counting
5. Check if the `burn()` function reduces `totalVotingPower` to prevent unanimous votes from becoming unachievable
6. Verify that delegation changes properly transfer voting power between delegates without creating or destroying votes

*False Positives:*
- When voting power snapshots use strict `>` block number comparison, preventing same-block manipulation
- When tokens are non-transferable (soulbound) during active voting periods
- When a time delay between proposal creation and voting start prevents same-block transfer attacks
- When voting power is calculated from a fixed snapshot block set before proposal announcement
- When only the token owner can unstake (no approved operator unstaking)
