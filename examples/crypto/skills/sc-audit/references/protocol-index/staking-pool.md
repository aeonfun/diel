# staking-pool

Detection heuristics and false positives per bug category, from audit findings on staking-pool protocols. See README.md for the source.

## Access Control and Authorization (36 findings, high)

*Detection Heuristics:*
1. Search for state-changing functions that lack access control modifiers (`onlyOwner`, `onlyRole`, `onlyAdmin`)
2. Check if role assignment functions are properly protected (e.g., can anyone grant themselves a role?)
3. Look for permissionless deployment/creation functions that grant elevated privileges on shared contracts
4. Verify that `msg.sender` is validated against the expected actor in settlement, transfer, and claim functions
5. Check for signature verification that doesn't validate the signer's authorization level
6. Look for functions that use `tx.origin` instead of `msg.sender` for authorization
7. Examine whether bypass paths exist (e.g., reentrancy to skip authorization checks in guard functions)

*False Positives:*
- Functions intentionally designed to be permissionless (e.g., public liquidation functions)
- Access control enforced at a higher level (e.g., proxy pattern where the proxy restricts access)
- Functions where the only parameter affected is the caller's own state
- Multi-sig or timelock patterns where admin power is distributed and delayed

## Approval and Allowance Vulnerabilities (17 findings, medium)

*Detection Heuristics:*
1. Search for `safeApprove` calls and check if the token could have a non-zero existing allowance (USDT pattern)
2. Look for `approve` without `increaseAllowance`/`decreaseAllowance` alternatives
3. Check if allowance is properly decremented in `transferFrom` or custom withdrawal functions
4. Verify that ERC4626 `withdraw`/`redeem` functions check share allowance when `msg.sender != owner`
5. Look for infinite approvals (`type(uint256).max`) to upgradable or untrusted contracts
6. Check if migration or configuration functions properly handle existing allowances

*False Positives:*
- Protocols that only use `increaseAllowance`/`decreaseAllowance` (immune to approve race condition)
- Systems where the approved spender is a trusted, immutable contract
- Allowances that are immediately consumed in the same transaction (no window for front-running)
- Protocols that explicitly reset allowance to 0 before setting a new value

## Decimal Handling Errors (7 findings, high)

*Detection Heuristics:*
1. Check if the contract supports multiple token types and whether it normalizes decimals before arithmetic
2. Look for hardcoded `1e18` or `10**18` divisors/multipliers in functions that handle arbitrary tokens
3. Verify that share-to-asset conversion accounts for the underlying token's `decimals()`
4. Search for `balanceOf` aggregation across multiple tokens without decimal normalization
5. Check slippage calculations that convert between tokens with different decimals
6. Look for functions that assume `1 token = 1e18` (e.g., adding raw USDC balance to raw WETH balance)

*False Positives:*
- Protocols that only support a single token with known decimals
- Systems that explicitly normalize all values to a common precision before arithmetic
- ERC4626 vaults where share decimals match the underlying asset decimals by design
- Functions where the decimal mismatch is intentional and handled downstream

## Denial of Service (89 findings, medium)

*Detection Heuristics:*
1. Search for unbounded loops (`for`, `while`) that iterate over arrays or mappings that can grow without limit
2. Identify external calls in critical paths (withdrawals, claims, liquidations) to contracts that could revert, pause, or blacklist
3. Look for `balanceOf(address(this))` usage where direct token/ETH transfers can manipulate the value
4. Check for division operations where the denominator can become zero through manipulation
5. Verify that state machines cannot enter irrecoverable states (e.g., missing state transitions, circular dependencies)
6. Look for functions that must be called in a specific order or timeframe, where missing a call window bricks the system

*False Positives:*
- Loops bounded by a constant maximum (e.g., `MAX_VALIDATORS = 10`)
- External calls to immutable, trusted contracts that cannot be paused or upgraded
- Functions with alternative execution paths that handle reverts gracefully (try/catch)
- Systems with admin override mechanisms to recover from blocked states
- Gas-intensive operations that are within reasonable block gas limits for the target chain

## ERC4626 Vault Compliance Issues (23 findings, medium)

*Detection Heuristics:*
1. Check all ERC4626 view functions (`maxDeposit`, `maxMint`, `maxWithdraw`, `maxRedeem`) return 0 when the vault is paused
2. Verify that `previewDeposit`/`previewMint` round UP (against depositor) and `previewWithdraw`/`previewRedeem` round DOWN (against withdrawer)
3. Confirm that `withdraw` and `redeem` properly use the `owner` parameter and check `msg.sender`'s allowance on `owner`
4. Test that `totalAssets()` is not manipulable via direct token transfers (donations)
5. Verify that `convertToShares` and `convertToAssets` are consistent with the actual deposit/withdraw behavior
6. Check if any router or peripheral contract makes unnecessary `approve` calls that break the flow

*False Positives:*
- Intentional deviations from ERC4626 that are documented and handled by integrating contracts
- Vaults that implement a superset of ERC4626 with additional safety checks
- Minor rounding differences within 1 wei that are acceptable in practice
- Custom vault implementations that do not claim ERC4626 compliance

## Fee-on-Transfer Token Incompatibility (8 findings, medium)

*Detection Heuristics:*
1. Check if the contract uses `transferFrom` amount directly for internal accounting without measuring actual balance change
2. Look for exact equality checks (`==`) comparing expected vs. actual balance after transfers
3. Verify if the protocol's documentation or token whitelist includes tokens known to have transfer fees (USDT has a latent fee mechanism, certain DeFi tokens)
4. Search for patterns like `balances[user] += amount` immediately after `safeTransferFrom(user, address(this), amount)` without a balance diff check
5. Check if rebasing tokens (stETH, aTokens) are supported but balance changes between operations are not accounted for

*False Positives:*
- Protocols that explicitly document they do not support fee-on-transfer tokens and enforce this via token whitelisting
- Contracts that measure actual balance change using before/after `balanceOf` pattern and use the delta
- Systems that only support a single, known non-fee token (e.g., WETH only)
- Contracts where the exact equality check intentionally rejects fee-on-transfer tokens as a safety measure

## Front-Running and Sandwich Attacks (36 findings, medium)

*Detection Heuristics:*
1. Identify deposit/withdraw/swap functions that lack a `minAmountOut` or `minShares` parameter
2. Check for reward distribution functions (`notifyReward`, `depositFees`) that can be preceded by a stake operation in the same block
3. Look for pool/pair creation functions that allow setting initial prices without access control
4. Verify whether `deadline` parameters are present and enforced for time-sensitive operations
5. Check if oracle price updates (`setBeaconData`, `reportBeacon`) can be front-run to exploit stale vs. new price
6. Look for `approve()` calls that can be front-run (classic ERC20 approve race condition)

*False Positives:*
- Operations executed through private mempools or Flashbots-style relays
- Functions with enforced minimum output amounts (`minAmountOut > 0`) set by the caller
- Protocols using commit-reveal schemes for price-sensitive operations
- Stake/unstake operations with lockup periods that prevent same-block extraction
- Admin-only functions where front-running has no economic benefit
- Operations on L2s with sequencer ordering guarantees

## Fund Locking and Trapped Assets (39 findings, medium)

*Detection Heuristics:*
1. Trace all fund deposit paths and verify that corresponding withdrawal paths exist for every scenario
2. Check if external calls in withdrawal/claim paths can revert due to pausing, blacklisting, or contract upgrades
3. Look for state machines and verify all states have transitions -- identify any terminal states where funds exist but cannot be moved
4. Check if dust/rounding accumulations can make the final withdrawal impossible (contract balance < owed amount)
5. Verify that protocol upgrade/migration functions transfer all funds from old to new contracts
6. Look for `receive()` or `fallback()` functions that accept ETH without a corresponding withdrawal mechanism
7. Check if time-locked operations have recovery mechanisms for when the timelock window is missed

*False Positives:*
- Intentional lockup mechanisms with known unlock conditions (vesting, timelocks with guaranteed unlock)
- Funds that appear "stuck" but are recoverable via admin functions or governance
- Dust amounts below gas costs that are intentionally left as protocol revenue
- Intermediate states that are transient and will be resolved by the next keeper/bot action

## Incorrect Math Calculations (27 findings, high)

*Detection Heuristics:*
1. Compare fee/reward calculation formulas against protocol documentation or comments for mismatches
2. Look for hardcoded divisors (1000, 10000, 1e18) and verify they match the intended precision/basis point scheme
3. Check for operations where the wrong variable is used (e.g., using raw balance instead of normalized balance)
4. Verify that cumulative/accrued values are properly tracked and subtracted on claims
5. Look for intermediate calculations that could overflow or underflow before reaching the final result
6. Check if division happens before multiplication (avoids precision loss in Solidity integer math)
7. Examine whether positive/negative signs are handled correctly (e.g., missing negation on return values)

*False Positives:*
- Intentional approximations documented in the codebase (e.g., simplified fee calculations within acceptable error bounds)
- Test calculations that use different precision for readability
- Functions where the "incorrect" math is compensated by another function elsewhere in the system

## Initialization Vulnerabilities (10 findings, medium)

*Detection Heuristics:*
1. Check if upgradeable contracts use OpenZeppelin's `initializer` modifier to prevent re-initialization
2. Look for parameters that default to zero and are set via a separate setter function -- verify that dependent functions check for initialization
3. Search for `initialize` functions callable on implementation contracts (not just proxies)
4. Check if there is a time window between deployment and initialization where critical operations can be performed
5. Verify that migration/upgrade functions cannot be blocked by external state manipulation (dust attacks)
6. Look for constructor logic in upgradeable contracts (which won't execute for proxies)

*False Positives:*
- Contracts with proper `initializer` modifiers and `_disableInitializers()` in the constructor
- Parameters that have safe default values (e.g., zero duration means instant, which is handled correctly)
- Systems where initialization is performed atomically in the same transaction as deployment
- Contracts where re-initialization is intentional (e.g., configurable vaults)

## Liquidation Mechanism Flaws (45 findings, high)

*Detection Heuristics:*
1. Check if liquidation functions have external call dependencies that could revert (token burns, transfers to pausable contracts)
2. Verify that liquidation sets a flag or deletes the position to prevent re-execution
3. Look for partial liquidation logic and verify it enforces a minimum collateral ratio post-liquidation
4. Check if liquidation parameters (`liquidationInitialAsk`, auction reserves) are validated against overflow
5. Verify that self-liquidation is either prevented or does not give an unfair advantage over normal liquidators
6. Look for auction settlement functions and verify they handle the no-bid case correctly
7. Check if oracle failures or stale prices can prevent liquidations of actually unhealthy positions

*False Positives:*
- Liquidation functions intentionally gated by admin roles for controlled execution
- Partial liquidations designed to bring positions exactly to the minimum threshold
- Systems where liquidation failure triggers an alternative recovery mechanism
- Auction-based liquidations where the no-bid case has explicit handling

## Missing Input Validation (6 findings, mixed)

*Detection Heuristics:*
1. Check admin/owner setter functions for `address(0)` validation
2. Look for functions that accept addresses and use them without verifying registration or authorization
3. Verify that `transferFrom` implementations check `from == ownerOf(tokenId)`
4. Check constructor/initializer parameters for zero-value and zero-address checks
5. Look for array index parameters without bounds checking
6. Verify that strategy/vault/pool addresses passed as parameters are validated against a registry

*False Positives:*
- Parameters validated in a modifier or internal function called before use
- Address(0) is intentionally valid (e.g., burn address)
- Validation happens at a higher level (e.g., proxy validates before delegating to implementation)
- Functions where invalid input causes a revert naturally (e.g., transferring from zero balance)

## Missing Slippage Protection (23 findings, medium)

*Detection Heuristics:*
1. Search for swap calls (`exactInputSingle`, `swapExactTokensForTokens`, `exchange`) with `amountOutMinimum: 0`
2. Look for deposit/withdraw functions that interact with AMMs but lack a `minAmountOut` parameter from the caller
3. Check for `deadline: block.timestamp` which provides no protection (always evaluates to true)
4. Verify whether compound/auto-compound functions have slippage controls -- these are commonly missing
5. Look for admin-controlled slippage parameters that could be set too high or that users cannot override
6. Check if `MAX_BPS` or similar constants are set correctly (e.g., 10000 vs 1000)

*False Positives:*
- Functions that use TWAP oracles to calculate fair minimum output amounts internally
- Operations on pools with deep liquidity where slippage is negligible
- Admin-only functions where the admin is trusted to set appropriate parameters
- Functions with off-chain slippage calculation where `minAmountOut` is computed by the UI/SDK
- Flash-loan-resistant price calculations that cannot be manipulated within a single transaction

## Oracle and Price Manipulation (30 findings, medium)

*Detection Heuristics:*
1. Check for L2 deployments (Arbitrum, Optimism) and verify that the sequencer uptime feed is consulted before using Chainlink oracle data
2. Look for `latestRoundData()` calls without staleness checks (`block.timestamp - updatedAt < threshold`)
3. Verify that the return values from `latestRoundData()` are fully validated (`price > 0`, `answeredInRound >= roundId`)
4. Search for AMM spot price usage (`slot0()`, `getReserves()`) in valuation functions -- these are flash-loan manipulable
5. Check if oracle-dependent operations (liquidations, borrows) can be front-run when oracle updates are visible in the mempool
6. Look for multi-oracle fallback logic that might return inconsistent prices across different sources

*False Positives:*
- Protocols using TWAP oracles with sufficiently long observation windows (resistant to flash loan attacks)
- Systems deployed only on L1 Ethereum (sequencer uptime check not needed)
- Oracle feeds with built-in circuit breakers and deviation thresholds
- Functions using oracle prices only for non-critical display purposes
- Protocols with admin-controlled oracle updates behind timelocks

## Overflow and Underflow (11 findings, medium)

*Detection Heuristics:*
1. Search for `unchecked` blocks and verify that overflow/underflow is truly impossible for the values involved
2. Look for downcasts (`uint88(value)`, `uint40(value)`, etc.) and verify the source value fits in the target type
3. Check for signed-to-unsigned conversions, especially with values from external protocols (Uniswap V3 returns)
4. Look for arithmetic in `int` types where subtraction could produce unexpected negative values
5. Verify that `type(uintN).max` checks are in place before downcasting
6. Search for Solidity < 0.8.0 contracts without SafeMath library usage

*False Positives:*
- `unchecked` blocks used for loop counters where the counter is bounded by array length
- Downcasts where the source value is provably bounded (e.g., timestamp fits in uint40 for centuries)
- Intentional wrapping arithmetic (e.g., Uniswap's tick math)
- Signed arithmetic where negative values are handled correctly in subsequent code

## Pause and Blacklist Blocking Critical Operations (13 findings, medium)

*Detection Heuristics:*
1. Identify all external token interactions in critical paths (withdrawals, liquidations, settlements)
2. Check if the tokens used have pause functionality (USDC, USDT, many ERC20s with Pausable)
3. Check if the tokens have blacklist/blocklist functionality (USDC, USDT)
4. Verify whether the protocol contract itself could be blacklisted, blocking all operations involving that token
5. Look for `whenNotPaused` modifiers on external contracts called during critical operations
6. Check if there are alternative execution paths when the primary path is blocked

*False Positives:*
- Protocols that only use tokens without pause/blacklist features (WETH, DAI)
- Systems with admin-controlled fallback mechanisms to handle blocked operations
- Functions where the effects are only applied after successful transfer (proper CEI)
- Protocols with an escape hatch or emergency mode that bypasses blocked operations

## Reentrancy (15 findings, high)

*Detection Heuristics:*
1. Identify all external calls in non-view functions: `call`, `transfer`, `send`, `safeTransfer`, `safeTransferFrom`, `mint` (NFTs)
2. Check whether state variables (balances, totals, flags) are updated AFTER these external calls
3. Look for token standards with callbacks: ERC777 (`tokensReceived`), ERC721 (`onERC721Received`), ERC1155 (`onERC1155Received`)
4. Verify whether a `nonReentrant` modifier or equivalent mutex is applied to the function
5. For read-only reentrancy: check if view functions read from external protocols (Balancer, Compound) that may have inconsistent state during callbacks
6. Check cross-function reentrancy: can re-entering a different function in the same contract exploit shared state?

*False Positives:*
- Functions protected by `nonReentrant` or equivalent reentrancy guards
- External calls to trusted, immutable contracts with no callback mechanism
- State updates that are idempotent or check-then-revert on re-entry
- Tokens that do not have callback hooks (standard ERC20 without ERC777 extensions)
- Functions where the only external call is at the very end after all state updates (CEI pattern followed correctly)

## Reward Distribution Flaws (83 findings, medium)

*Detection Heuristics:*
1. Check if reward distribution uses a `rewardPerToken` accumulator pattern and whether it is updated on every stake/unstake
2. Look for `depositFees` or `notifyRewardAmount` functions that can be front-run by staking just before the call
3. Verify whether there is a lockup period or time-weighted mechanism preventing flash-stake reward extraction
4. Check if `syncRewards` or similar cycle-based distribution functions must be called manually, creating timing-dependent fairness issues
5. Look for reward speed/rate configuration functions that lack proper access control
6. Examine whether reward calculation handles zero `totalSupply` correctly (division by zero risk)
7. Check if multiple reward tokens are properly tracked independently

*False Positives:*
- Protocols with enforced lockup periods that exceed one block (preventing same-block stake/unstake)
- Systems using time-weighted average staking balance for reward calculation
- Reward distributions with per-block linear vesting that auto-sync on deposits/withdrawals
- Permissioned staking where only trusted parties can stake
- Systems where the reward rate is so low that front-running is economically infeasible

## Rounding and Precision Loss (16 findings, medium)

*Detection Heuristics:*
1. Look for division operations (`/`) that occur before multiplication (`*`) in the same calculation chain
2. Check if `mulDiv` or similar precision-preserving math libraries are used for critical calculations
3. Identify fee calculations where small amounts can result in zero fees
4. Look for share/asset conversion functions and verify rounding direction (should favor the protocol/vault)
5. Check for cumulative rounding errors across loops (e.g., distributing rewards to N operators, losing remainder)
6. Verify that `previewDeposit` rounds DOWN (fewer shares) and `previewWithdraw` rounds UP (more shares burned)

*False Positives:*
- Rounding within 1 wei that is acceptable and documented
- Calculations using `FullMath.mulDiv` or similar libraries that handle precision correctly
- Functions where rounding direction is intentionally set to favor users (by design)
- Fee calculations where the minimum transaction size ensures fees are always non-zero

## Stale State and Missing State Updates (21 findings, high)

*Detection Heuristics:*
1. Identify functions that modify one state variable while leaving related variables unchanged
2. Look for loops that compute updated state but reference the original (pre-update) state in subsequent iterations
3. Check transfer/ownership-change functions to ensure all dependent mappings are updated (payee, approvals, rewards)
4. Verify that buyout/migration functions update both source and destination accounting
5. Look for settlement/liquidation functions that don't clear the original position data
6. Check if `delete` or zero-assignment is used to clear state after operations that should invalidate it

*False Positives:*
- Lazy updates where the state is intentionally computed on-demand rather than eagerly updated
- State that is checked and corrected in a separate reconciliation function
- Variables that are unused after the operation and will be overwritten on next use
- Patterns where the "stale" value is correct because the reading function accounts for the discrepancy

## Vault Share Inflation / First Depositor Attack (12 findings, mixed)

*Detection Heuristics:*
1. Check if the vault uses a standard `convertToShares` formula: `assets * supply / totalAssets`
2. Verify whether `totalAssets()` can be manipulated by direct token transfers (donations) to the vault address
3. Confirm there is no minimum initial deposit, dead shares, or virtual offset mechanism
4. Check if the vault reverts when `shares == 0` -- note this alone is insufficient protection
5. Test whether an attacker can deposit 1 wei, donate tokens, and cause the next depositor to receive 0 shares
6. Look for the absence of `_mint(address(0), INITIAL_SHARES)` or similar dead share patterns in the constructor

*False Positives:*
- Vaults that use virtual assets/shares offsets (e.g., OpenZeppelin's `_decimalsOffset()`) are protected
- Vaults that mint dead shares (burn shares to address(0)) during initialization
- Vaults with a minimum deposit requirement that exceeds the cost of the attack
- Vaults where `totalAssets()` is tracked via internal accounting rather than `balanceOf(address(this))`
- Permissioned vaults where only trusted actors can be the first depositor
