# cross-chain

Detection heuristics and false positives per bug category, from audit findings on cross-chain protocols. See README.md for the source.

## Access Control and Privilege Escalation (31 findings, mixed)

*Detection Heuristics:*
1. Check all `external` and `public` functions that modify state for access control modifiers (`onlyOwner`, `onlyRole`, `require(msg.sender == ...))`
2. Verify that callback functions or hooks cannot be triggered by unauthorized callers
3. Assess whether admin privileges allow single-party fund extraction or protocol parameter manipulation
4. Check for ownership renounce/transfer functions that do not have two-step confirmation
5. Verify that timelock delays are enforced for critical parameter changes

*False Positives:*
- Functions deliberately left permissionless by design (e.g., public liquidation calls)
- Admin functions behind a multi-sig or DAO governance with timelock
- Functions that only affect the caller's own state (no privilege needed)
- View/pure functions that cannot modify state

## Cross-Chain Message Verification and Bridge Security (61 findings, mixed)

*Detection Heuristics:*
1. Check that cross-chain message handlers verify the bridge endpoint (`msg.sender`) and the original sender on the source chain
2. Look for missing replay protection (processed message mapping, nonce tracking)
3. Verify that gas limits for cross-chain calls are configurable and sufficient for worst-case execution
4. Check `block.timestamp` usage in cross-chain contexts where source and destination timestamps differ
5. Verify that failed cross-chain messages have a recovery mechanism (retry, refund)

*False Positives:*
- Messages that are idempotent (processing twice has no additional effect)
- Systems with off-chain watchers or relayers that handle retry logic independently
- Bridge protocols that inherently provide sender verification at the transport layer
- Test/mock bridge implementations not used in production

## Decimal and Precision Mismatch (24 findings, mixed)

*Detection Heuristics:*
1. Check if `decimals()` is called and used in arithmetic normalization
2. Look for hardcoded `1e18` or `1e8` divisors/multipliers in token amount calculations
3. Verify that oracle price scaling matches the token decimal scaling
4. Identify cross-token arithmetic (e.g., collateral vs debt) that does not normalize to a common base
5. Check if the protocol claims to support arbitrary ERC20s but tests only with 18-decimal tokens

*False Positives:*
- Protocols that only support a fixed, known set of tokens with the same decimals
- Functions that correctly use `10 ** IERC20Metadata(token).decimals()` for normalization
- Internal accounting that uses a consistent internal precision regardless of token decimals
- View functions used only for off-chain display purposes

## Denial of Service and Gas Griefing (51 findings, mixed)

*Detection Heuristics:*
1. Identify loops over dynamic arrays that can grow without bound
2. Check if external calls within loops lack try/catch or failure handling
3. Look for cross-chain message handlers that revert (blocking message channels)
4. Check if an attacker can cheaply inflate array sizes that the protocol must process
5. Verify that gas-intensive operations have pagination or batch limits

*False Positives:*
- Loops bounded by a small constant or admin-controlled maximum
- Operations that use try/catch to handle individual failures within loops
- Batch operations with explicit array length limits enforced by require statements
- Functions callable only by trusted operators who control the input size

## ERC-4626 Vault Specification Non-Compliance (14 findings, mixed)

*Detection Heuristics:*
1. Compare `previewDeposit`/`previewRedeem` output with actual `deposit`/`redeem` behavior, checking for fee or limit discrepancies
2. Verify `maxDeposit`, `maxMint`, `maxWithdraw`, `maxRedeem` return 0 when the vault is paused or at capacity
3. Check that `convertToShares` and `convertToAssets` handle `totalSupply() == 0` correctly
4. Verify round-trip consistency: `deposit(previewDeposit(assets))` does not revert or lose funds
5. Check that preview functions do not revert under any conditions (per EIP-4626 spec)

*False Positives:*
- Implementations that deliberately deviate from ERC-4626 and document the deviation
- Vaults not claiming ERC-4626 compliance
- Minor rounding differences (1 wei) that are acceptable under the specification

## Fee-on-Transfer Token Handling (4 findings, mixed)

*Detection Heuristics:*
1. Check if `transferFrom` amount is directly used in accounting without measuring `balanceOf` before and after
2. Look for deposit or repay functions that credit the user with the exact `amount` parameter
3. Verify if the protocol documentation claims to support arbitrary ERC20 tokens
4. Search for balance delta patterns: `uint256 before = token.balanceOf(address(this)); ... uint256 received = token.balanceOf(address(this)) - before;`

*False Positives:*
- Protocols that explicitly only support non-fee-on-transfer tokens and enforce a whitelist
- Functions that already use balance-before/balance-after pattern
- Internal transfers within the same contract where no fee applies

## First Depositor Share Price Inflation (9 findings, mixed)

*Detection Heuristics:*
1. Identify share minting logic: `shares = assets * totalSupply / totalAssets`
2. Check if `totalSupply == 0` branch allows minting an arbitrarily small number of shares (e.g., 1 wei)
3. Verify whether direct token transfers to the vault (donation) inflate `totalAssets()` without minting shares
4. Confirm there is no minimum deposit amount, dead shares, or virtual offset mechanism
5. Check if `deposit` and `mint` functions round down to zero for the victim

*False Positives:*
- Vaults that enforce a minimum initial deposit (e.g., 1e6 minimum)
- Vaults using virtual shares/assets offset (e.g., OpenZeppelin ERC4626 with `_decimalsOffset`)
- Vaults that mint dead shares to `address(0)` or `address(1)` on first deposit
- Internal accounting that does not rely on `balanceOf` for total assets

## Fund Lock and Stuck Tokens (37 findings, mixed)

*Detection Heuristics:*
1. Check if withdrawal/redemption functions can revert due to external contract interactions
2. Verify that all deposited/earned tokens have a corresponding withdrawal path
3. Look for state variables tracking balances that can become disconnected from actual token balances
4. Check if admin operations (removing tokens, pausing, upgrading) can strand user funds
5. Verify that ETH transfers use pull pattern (withdraw) rather than push pattern (send)

*False Positives:*
- Intentional time-locked funds (vesting, lock periods) with a known release schedule
- Emergency withdrawal functions that exist but are restricted to governance/multisig
- Token rescue functions that can recover mistakenly sent tokens

## Initialization and Upgradeability Vulnerabilities (30 findings, mixed)

*Detection Heuristics:*
1. Check if `_disableInitializers()` is called in the constructor of implementation contracts
2. Verify `initializer` modifier is used on initialization functions and cannot be called twice
3. Check storage layout compatibility between proxy versions (no gaps, no reordering)
4. Look for `constructor` logic in upgradeable contracts that should be in `initialize`
5. Verify hardcoded addresses are valid on all target deployment chains

*False Positives:*
- Contracts that are not deployed behind proxies (direct deployment with constructor)
- Implementation contracts with `_disableInitializers()` in constructor
- Hardcoded addresses that are intentionally chain-specific with separate deployments per chain

## Integer Overflow and Underflow (21 findings, mixed)

*Detection Heuristics:*
1. Search for `unchecked { }` blocks containing subtraction or multiplication
2. Check for `int256` to `uint256` casts (or vice versa) without sign validation
3. Look for accumulator variables that grow monotonically and could overflow over long periods
4. Verify that Solidity version >= 0.8.0 is used, and that `unchecked` blocks are justified
5. Check for negation of `type(int256).min` which overflows in two's complement

*False Positives:*
- Intentional use of `unchecked` for gas optimization where overflow/underflow is provably impossible (e.g., loop counters)
- Wrapping arithmetic in hash functions or bitwise operations where overflow is by design
- Operations bounded by prior `require` checks that prevent the overflow condition

## Liquidation Mechanism Flaws (30 findings, mixed)

*Detection Heuristics:*
1. Check that liquidation functions handle extreme price movements (99%+ drops) without reverting
2. Verify that collateral valuation uses up-to-date prices and exchange rates (accrual before check)
3. Ensure that liquidation bonus/penalty calculations cannot exceed available collateral
4. Check that partial liquidation is supported when full liquidation would revert
5. Verify that liquidation is possible when the protocol is paused for deposits but should still allow deleveraging

*False Positives:*
- Liquidation functions that intentionally cap seizure at available collateral
- Protocols with circuit breakers that pause liquidation during extreme volatility by design
- Functions where price staleness is handled by separate oracle guardian mechanisms

## Oracle Price Manipulation and Stale Data (44 findings, mixed)

*Detection Heuristics:*
1. Look for calls to `latestRoundData()` or `latestAnswer()` without checking `updatedAt`, `answeredInRound`, or `roundId`
2. Check if `price <= 0` is validated
3. Identify use of AMM spot prices (`reserve0/reserve1`, `balanceOf`) instead of TWAP or oracle prices
4. On L2 chains, verify that a sequencer uptime feed is consulted before using oracle data
5. Check for `minAnswer`/`maxAnswer` boundary conditions in Chainlink aggregators that can mask real price movements

*False Positives:*
- Oracle usage in non-critical view functions that do not affect state or funds
- TWAP oracles with sufficiently long observation windows that resist flash loan manipulation
- Protocols that use multiple oracle sources with fallback and median aggregation
- Oracle price used only for display or off-chain monitoring purposes

## Reentrancy (21 findings, mixed)

*Detection Heuristics:*
1. Identify external calls: `.call`, `.transfer`, `.send`, `safeTransfer`, `safeTransferFrom`, token transfer hooks
2. Check whether any state variable writes occur AFTER the external call in the same function
3. Verify whether a `nonReentrant` or equivalent mutex guard is present on the function
4. Check if read-only view functions (e.g., `totalSupply`, `getReserves`) can return stale data during callback execution
5. Confirm the callback target is attacker-controllable (e.g., `msg.sender`, user-supplied address, or token with hooks)

*False Positives:*
- Functions protected by `nonReentrant` modifier on all entry points
- External calls to trusted, immutable contracts (e.g., WETH) that do not have callback mechanisms
- State changes that are idempotent or do not affect the reentered function's logic
- Contracts that use checks-effects-interactions pattern correctly despite appearance of post-call code

## Reward and Yield Accounting Errors (94 findings, mixed)

*Detection Heuristics:*
1. Check that `_updateRewards()` or equivalent accumulator update is called BEFORE any balance-changing operation (deposit, withdraw, transfer)
2. Verify that user reward snapshots are properly reset after claims
3. Look for global reward variables (totalShares, rewardPerShare) being modified incorrectly during unstake/withdraw
4. Check if reward token removal or migration properly handles unclaimed balances
5. Verify that zero-supply edge cases do not cause division by zero or reward loss

*False Positives:*
- Contracts using well-audited reward distribution libraries (e.g., Synthetix StakingRewards) without modification
- Reward variables that are intentionally designed to accumulate across claims (vesting schedules)
- Systems where reward updates are batched and handled by a trusted keeper with appropriate logic

## Rounding Errors in Share and Token Calculations (18 findings, mixed)

*Detection Heuristics:*
1. Identify division operations and check if the result can round to zero for small inputs
2. Verify rounding direction: deposits/mints should round up (favor protocol), withdrawals/redemptions round down (favor protocol)
3. Check if per-item rounding in loops can accumulate to exceed a global total
4. Look for fee calculations where `amount * fee / base` can be gamed with small amounts
5. Check for dust amounts that can accumulate in the contract without being recoverable

*False Positives:*
- Rounding errors of 1 wei that have negligible economic impact
- Functions that explicitly require minimum amounts above the rounding threshold
- Contracts that use `mulDiv` with explicit rounding direction from OpenZeppelin Math library

## Signature Replay and Validation Flaws (11 findings, mixed)

*Detection Heuristics:*
1. Check if signed messages include chain ID (`block.chainid`) and contract address
2. Verify that a nonce or unique identifier prevents signature replay
3. Check EIP-712 typed data hash construction for correct domain separator fields
4. Verify that failed transactions still invalidate the signature (increment nonce or mark as used)
5. Look for `abi.encodePacked` with multiple dynamic types (hash collision risk)

*False Positives:*
- Signatures that are inherently single-use due to state changes they trigger (e.g., token transfers that deplete balance)
- Permit signatures (EIP-2612) that are standard and well-tested
- Systems where replay is harmless due to idempotent operations

## Missing Slippage Protection and Sandwich Attacks (55 findings, mixed)

*Detection Heuristics:*
1. Search for DEX router calls (`swapExactTokensForTokens`, `swapExactETHForTokens`, etc.) where `amountOutMin` is 0 or hardcoded
2. Check for `block.timestamp` used as the `deadline` parameter (it always equals the current block time)
3. Identify liquidity operations (`addLiquidity`, `removeLiquidity`) with minimum amounts set to 0
4. Look for user-facing functions that call swap helpers without passing caller-specified slippage parameters
5. Check if front-running protection (e.g., commit-reveal) is used for price-sensitive operations

*False Positives:*
- Swaps executed within the same transaction as a flash loan (atomic arbitrage) where slippage is inherently controlled
- Internal rebalancing operations with admin-controlled slippage that are called via private mempools or Flashbots
- Swaps with a separate oracle-derived price check that enforces minimum output independently
- Functions that allow users to pass their own `amountOutMin` and `deadline` parameters

## State Update Ordering and Missing State Synchronization (25 findings, mixed)

*Detection Heuristics:*
1. For every state-modifying function, check that ALL related state variables are updated consistently
2. Verify that array swap-and-pop operations update associated index mappings
3. Check that error/cancel paths update the same state variables as success paths
4. Look for global counters that are incremented on deposit but not decremented correctly on withdrawal (or vice versa)
5. Verify that transfer/transferFrom hooks update sender AND receiver reward state

*False Positives:*
- Intentionally lazy state updates that are reconciled in a subsequent transaction or by a keeper
- State variables that are derived/computed and do not need independent updates
- View functions that compute state on-the-fly rather than reading stored values

## Token Approval and Allowance Issues (13 findings, mixed)

*Detection Heuristics:*
1. Check for `approve(address, type(uint256).max)` to user-controlled or mutable addresses
2. Look for `approve` calls without first setting allowance to 0 (USDT compatibility)
3. Verify that `transferFrom` is only callable by authorized parties on behalf of the protocol
4. Check if approved spenders are immutable/trusted contracts or user-provided addresses
5. Look for leftover allowances after operations that should have consumed them

*False Positives:*
- Approvals to immutable, well-known contracts (e.g., Uniswap Router at a fixed address)
- Approvals that are revoked (set to 0) immediately after use in the same transaction
- Protocols that use `permit` (EIP-2612) which avoids persistent allowance issues

## Unchecked Return Values (4 findings, mixed)

*Detection Heuristics:*
1. Search for `.call{value:}` where the returned `bool` is not checked in a `require` or `if` statement
2. Look for `IERC20.transfer` or `IERC20.transferFrom` calls without `safeTransfer`/`safeTransferFrom`
3. Check for code after `return` statements that will never execute
4. Verify `IERC20.approve` is called via `safeApprove` or with return value check for USDT compatibility

*False Positives:*
- Low-level calls where failure is intentionally ignored (e.g., optional refund attempts)
- Contracts that only interact with known tokens that always return true
- Functions using OpenZeppelin `SafeERC20` library which handles return values internally
