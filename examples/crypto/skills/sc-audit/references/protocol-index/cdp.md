# cdp

Detection heuristics and false positives per bug category, from audit findings on cdp protocols. See README.md for the source.

## Access Control Bypass (13 findings, mixed)

*Detection Heuristics:*
1. Identify all state-changing functions and verify each has appropriate access modifiers (`onlyOwner`, `onlyRole`, `onlyAdmin`)
2. Check if `msg.sender` is validated as the legitimate caller for operations affecting specific accounts or positions
3. Review signature validation logic for correctness (proper EIP-712 encoding, nonce tracking, domain separator)
4. Verify that role assignment and revocation functions themselves are properly protected
5. Check for functions that implicitly trust `tx.origin` instead of `msg.sender`
6. Look for proxy or diamond pattern functions where authorization may be bypassed by direct storage manipulation

*False Positives:*
- When the function is intentionally permissionless by design (e.g., public liquidation functions)
- When access control exists at a higher layer (e.g., router contract) that always mediates calls
- When the function can only be called in a context where the caller is already validated

## Cross-Chain and Bridge Vulnerabilities (11 findings, mixed)

*Detection Heuristics:*
1. Check if bridge messages validate the sender on the receiving side (connector address, relayer identity)
2. Verify that recipient addresses are valid on the destination chain (especially for smart contract wallets)
3. Check if excess fees or value sent with bridge transactions are refunded to the user
4. Verify that failed bridge messages can be retried or refunded (not permanently stuck)
5. Check for differences in gas costs, block times, or EVM opcodes between source and destination chains
6. Verify that bridge message replay protection exists (nonces, unique message IDs)

*False Positives:*
- When the bridge only supports EOA addresses that are consistent across chains
- When a trusted relayer architecture handles message validation off-chain
- When excess fees are automatically refunded by the bridge infrastructure (e.g., Arbitrum retryable tickets)
- When the bridge has a permissioned set of callers that prevents unauthorized message injection

## Denial of Service (DoS) (24 findings, mixed)

*Detection Heuristics:*
1. Identify all loops and check if their iteration count can grow unboundedly based on user input
2. Check if `require(success)` on external calls can be weaponized by a malicious recipient (reverting fallback, gas bomb)
3. Look for `safeTransferFrom` / `safeTransfer` calls where the recipient is user-controlled (ERC-721 `onReceived` callback can revert)
4. Verify that batch operations have a maximum batch size or use a pull pattern instead of push
5. Check if selfdestruct to the contract or large returndata can cause out-of-gas
6. Look for dependencies on external contracts (plugins, oracles) that can pause or fail and block critical paths

*False Positives:*
- When the loop is bounded by a constant or admin-set maximum that guarantees fitting within gas limits
- When failed transfers are handled gracefully (try/catch, success boolean without require)
- When the function is only callable by trusted operators who can control inputs
- When the protocol has alternative execution paths that bypass the potential DoS vector

## ERC-4626 Vault Compliance Issues (7 findings, mixed)

*Detection Heuristics:*
1. Compare each ERC-4626 function against the specification: do `maxDeposit`/`maxWithdraw` return 0 when operations are paused?
2. Verify that `previewDeposit(assets) <= deposit(assets)` and `previewRedeem(shares) <= redeem(shares)` (spec invariants)
3. Check if `convertToShares` and `convertToAssets` are consistent inverse functions
4. Verify that `totalAssets()` returns the correct value including accrued yields or excluding locked funds
5. Check if `decimals()` matches the underlying asset decimals (or the documented offset)
6. Look for functions that revert when they should return 0 or vice versa per the specification

*False Positives:*
- When the vault intentionally deviates from ERC-4626 and documents this in its interface
- When minor rounding differences are within the 1-wei tolerance allowed by the specification
- When the vault is not intended to be composed with external ERC-4626 integrators
- When `maxDeposit` returning `type(uint256).max` is correct because the vault has no cap

## Fee-on-Transfer Token Incompatibility (6 findings, mixed)

*Detection Heuristics:*
1. Check if any `transferFrom` or `transfer` call assumes the sent amount equals the received amount
2. Look for the pattern: `transferFrom(from, to, amount)` followed by `balance += amount` without measuring actual received amount
3. Check if the protocol documents or enforces which token types are supported (whitelist vs. open)
4. Verify if pre/post balance checks are used: `balanceBefore = token.balanceOf(address(this)); transfer(); received = balanceOf - balanceBefore`
5. Check if the protocol's swap or liquidity functions can break when actual amounts differ from expected

*False Positives:*
- When the protocol only supports a whitelisted set of tokens known not to have transfer fees
- When pre/post balance measurement is used to determine the actual received amount
- When the token's fee is currently 0 and cannot be changed (immutable fee structure)
- When the discrepancy is bounded to dust amounts that do not affect protocol solvency

## Flash Loan Exploitation (10 findings, mixed)

*Detection Heuristics:*
1. Check if any pricing mechanism uses spot reserves or balances from AMM pools
2. Verify voting/governance uses checkpointed (previous block) balances rather than current balances
3. Look for staking mechanisms where deposits and withdrawals can occur in the same block/transaction
4. Check if LP token pricing relies on `virtual_price` or similar values manipulable during callbacks
5. Verify that lending protocols check borrower health at the end of the transaction, not just at the start
6. Look for reward distribution that can be gamed by depositing right before and withdrawing right after

*False Positives:*
- When the protocol uses TWAP or time-weighted pricing immune to single-block manipulation
- When checkpoint-based voting requires the stake to exist in a prior block
- When the capital required for manipulation exceeds available flash loan liquidity
- When the protocol has cooldown periods between deposit and withdrawal that span multiple blocks

## Front-Running and Transaction Ordering Attacks (25 findings, mixed)

*Detection Heuristics:*
1. Identify transactions where observing the mempool gives an advantage (deposits before reward distribution, approvals, NFT listings)
2. Check for the classic ERC-20 `approve` race condition (no `increaseAllowance`/`decreaseAllowance` pattern)
3. Look for two-step processes (approve + deposit, list + buy) where the second step can be front-run
4. Check if reward distribution functions can be front-run by depositing just before and withdrawing just after
5. Verify if commit-reveal schemes are used for operations involving price discovery or competitive claims
6. Check if deadline parameters exist and are enforced to prevent delayed execution attacks

*False Positives:*
- When the front-running profit is less than the gas cost of the attack
- When transactions are submitted via private channels (Flashbots, MEV-Share)
- When the protocol uses a commit-reveal scheme that prevents observation of intent
- When a waiting period or cooldown between deposit and reward claim prevents instant extraction

## Governance and Voting Manipulation (5 findings, mixed)

*Detection Heuristics:*
1. Check if vote checkpointing handles multiple operations within the same block correctly (additive vs. overwrite)
2. Verify that delegation to `address(0)` is either prevented or handled safely
3. Check if flash loan prevention exists for voting (prior-block checkpoint requirement)
4. Verify that vote counting matches the governance specification (1 token = 1 vote, quadratic, etc.)
5. Check if proposal creation/execution thresholds can be bypassed by temporary voting power inflation
6. Look for vote double-counting: can the same tokens vote through both direct holding and delegation?

*False Positives:*
- When the governance system uses snapshot-based voting (off-chain) immune to on-chain manipulation
- When the overwrite behavior in checkpointing is intentional and the last value is always correct
- When flash loan prevention (prior-block checkpoints) is already implemented
- When delegation to address(0) is a valid "undelegate" action that is handled gracefully

## Incorrect Mathematical Calculations (22 findings, mixed)

*Detection Heuristics:*
1. Verify all divisors and multipliers against the intended mathematical formula in documentation or comments
2. Check basis point calculations: `/ 10000` for bps, `/ 1e18` for WAD, `/ 1e27` for RAY
3. Look for copy-paste errors where a similar formula is used in multiple places with subtle differences
4. Verify boundary conditions: what happens at 0, at max value, at the transition between ranges?
5. Check if accumulated values (like `accRewardsPerShare`) use consistent scaling across all operations
6. Verify fee/reward distributions sum to the expected total (no phantom mint or lost dust)

*False Positives:*
- When the seemingly wrong constant is intentional (different scaling convention documented)
- When the calculation error produces results within an acceptable tolerance
- When the affected code path is unreachable due to prior validation checks
- When test coverage demonstrates the formula produces correct results for all edge cases

## Initialization and Upgradeability Issues (6 findings, mixed)

*Detection Heuristics:*
1. Check if all base contracts in upgradeable hierarchies have `__gap` storage arrays
2. Verify that `__gap` size is reduced appropriately when new variables are added to base contracts
3. Check if implementation contracts call `_disableInitializers()` in their constructor
4. Look for storage layout conflicts between inherited contracts or diamond facets
5. Verify that `reinitializer(version)` is used for post-upgrade initialization instead of `initializer`
6. Check if the proxy admin is properly secured and upgrade timelock exists

*False Positives:*
- When the contract is not intended to be upgradeable (immutable deployment)
- When storage gaps are present and correctly sized in all base contracts
- When the implementation is initialized in the same transaction as deployment (atomic init)
- When the protocol uses a diamond pattern with explicit storage slot allocation (EIP-2535 style)

## Liquidation Mechanism Flaws (41 findings, mixed)

*Detection Heuristics:*
1. Verify liquidation math: does seizing collateral + applying the bonus always improve the position's health factor?
2. Check if liquidation functions can revert due to external dependencies (oracle failures, paused tokens, gas limits)
3. Verify that the collateral valuation used in liquidation matches the actual realizable value
4. Check if liquidation can be blocked by the borrower (e.g., by making their address unable to receive tokens)
5. Look for edge cases: what happens when price drops by 99%? When collateral or debt is dust? When multiple liquidations race?
6. Verify liquidation penalties are correctly applied and don't exceed the collateral value

*False Positives:*
- When the liquidation bonus is small enough that it always improves health factor mathematically
- When oracle fallback mechanisms ensure pricing is always available
- When the protocol intentionally allows partial liquidations that may not fully restore health
- When the liquidation function is designed to be called by a trusted keeper with guaranteed execution

## Locked or Frozen Funds (19 findings, mixed)

*Detection Heuristics:*
1. Check all withdrawal/redemption paths: can every deposited asset be fully withdrawn under all conditions?
2. Look for contracts that receive tokens but have no `sweep`, `rescue`, or `withdraw` function for unclaimed assets
3. Verify that interest-bearing token accounting tracks the actual redeemable amount, not just the original deposit
4. Check if time-locked funds can be released even if the lock condition is never met (emergency escape hatch)
5. Look for approval-based flows where unused approvals leave tokens stranded
6. Verify that all ETH sent to a contract can be accounted for and withdrawn

*False Positives:*
- When the protocol has an admin rescue function that can recover stuck funds
- When funds are intentionally locked (e.g., permanently staked or burned)
- When the lock condition is guaranteed to eventually resolve (e.g., time-based unlock)
- When the stuck amount is dust that has no practical economic value

## Missing or Incorrect State Updates (25 findings, mixed)

*Detection Heuristics:*
1. Trace each state-modifying function and verify all dependent state variables are updated consistently
2. Check loop bodies: are return values or modified parameters properly propagated across iterations?
3. Verify that transfer hooks update all related accounting (rewards, votes, staking multipliers)
4. Look for time-dependent accumulators (interest, rewards per share) that must be snapshotted before the accumulation rate changes
5. Check configuration update functions: do they settle existing state before applying new parameters?
6. Verify that `delete` operations clean up all related mappings and not just the primary entry

*False Positives:*
- When the seemingly missing update is intentionally deferred to a separate settlement function
- When the state variable is only used for informational/display purposes and does not affect financial outcomes
- When the update is handled by an event-driven mechanism (e.g., hook or callback) that reliably fires

## Oracle and Price Manipulation (27 findings, mixed)

*Detection Heuristics:*
1. Search for calls to `latestRoundData()`, `latestAnswer()`, or similar oracle interfaces
2. Check if the returned `updatedAt` timestamp is validated against a maximum staleness threshold
3. Check if `answeredInRound >= roundId` is enforced to prevent consuming stale rounds
4. Verify that `minAnswer` and `maxAnswer` bounds from aggregators are checked to detect circuit breaker events
5. For L2 deployments (Arbitrum, Optimism), check if there is a sequencer uptime feed validation
6. For AMM-based pricing, verify TWAP is used instead of spot reserves and that the TWAP window is sufficiently long
7. Check if the oracle heartbeat/deviation thresholds match the protocol's risk parameters

*False Positives:*
- When a sufficiently long TWAP window is used, making manipulation economically impractical
- When the oracle is only used for non-critical display purposes, not for financial decisions
- When the protocol has additional circuit breakers or price deviation checks that catch manipulation
- When oracle freshness is guaranteed by the integration context (e.g., within the same transaction as an oracle update)

## Precision Loss and Rounding Errors (35 findings, mixed)

*Detection Heuristics:*
1. Check all division operations: is the divisor ever larger than the dividend, causing truncation to zero?
2. Look for division-before-multiplication patterns: `(a / b) * c` should be `(a * c) / b`
3. Verify token decimal handling: are amounts normalized when comparing or combining tokens with different decimals?
4. Check for intermediate multiplication overflow: `a * b` where both can be large (e.g., > 1e18)
5. Look for hardcoded decimal assumptions (e.g., `1e18`) that break for tokens with non-18 decimals
6. Verify that rounding direction is consistent with the protocol's favor (round against the user for deposits, round in favor for withdrawals)

*False Positives:*
- When precision loss is bounded to dust amounts (< 1 wei) and has no cumulative economic impact
- When the protocol explicitly documents and handles known rounding by adding +1 or using `mulDivUp`
- When the affected calculation is for display purposes only and does not influence state changes
- When unchecked blocks are intentionally used for gas optimization with values guaranteed to be safe

## Reentrancy Attacks (19 findings, mixed)

*Detection Heuristics:*
1. Identify all external calls: `call`, `transfer`, `send`, `safeTransfer`, `safeTransferFrom`, delegate calls, and swap router interactions
2. For each external call, check whether any state variable is read before and written after the call
3. Determine if the call target could invoke a callback (ERC-777 `tokensReceived`, ERC-721 `onERC721Received`, native ETH fallback/receive, Uniswap swap callbacks)
4. Check if a `nonReentrant` modifier (or equivalent mutex) protects the function AND all related entry points reachable during the callback
5. Verify that cross-function reentrancy is also guarded -- e.g., if function A calls an external contract that reenters function B, both must share the same reentrancy lock
6. For read-only reentrancy: check if any view function relies on a state variable that is transiently inconsistent during another function's external call (e.g., Curve `virtual_price` during `remove_liquidity`)

*False Positives:*
- When the external call target is a trusted, immutable contract with no callback mechanism
- When a `nonReentrant` guard covers the function and all cross-function reentry paths
- When the state being read is not economically exploitable (e.g., a view-only counter with no financial impact)
- When the Checks-Effects-Interactions pattern is followed correctly and state is fully updated before any external call

## Reward and Interest Accounting Errors (44 findings, mixed)

*Detection Heuristics:*
1. Check all accumulator update functions: are they called before every state change that affects the accumulation rate?
2. Verify epoch/time boundary calculations: when crossing boundaries, is the correct rate applied to each segment?
3. Check `rewardDebt` updates: is it recalculated whenever a user's balance changes (deposit, withdraw, transfer)?
4. Look for reward token removal: are unclaimed rewards still claimable after a token is removed from the reward list?
5. Verify that `totalStaked` or `totalShares` is updated atomically with individual balance changes
6. Check for integer truncation in reward calculations that could lead to cumulative rounding losses

*False Positives:*
- When minor rounding dust in reward calculations is acceptable by design
- When accumulator updates are deferred to a batch settlement function that is reliably called
- When reward distribution uses an epoch-based snapshot that is separate from real-time accounting

## Signature and Replay Vulnerabilities (9 findings, mixed)

*Detection Heuristics:*
1. Check if the signed digest includes chain ID (`block.chainid`) to prevent cross-chain replay
2. Verify nonce tracking: is a nonce included in the digest and incremented after each use?
3. Check if `ecrecover` return value is validated against `address(0)` (invalid signatures)
4. Verify EIP-712 compliance: domain separator must include name, version, chainId, verifyingContract
5. Check if the signed message includes all relevant parameters (not a subset that could be reused in different contexts)
6. Look for signature malleability: is the `s` value checked to be in the lower half of the curve order?

*False Positives:*
- When the protocol is intentionally single-chain with no plans for multi-chain deployment
- When signatures are one-time-use with proper nonce tracking
- When the signed action is idempotent (replaying has no additional effect)
- When EIP-1271 contract wallets handle their own replay protection

## Slippage and Sandwich Attacks (15 findings, mixed)

*Detection Heuristics:*
1. Search for DEX router calls (`swapExactTokensForTokens`, `exactInputSingle`, etc.) and check if `amountOutMin` or equivalent is set to 0 or ignored
2. Verify that users can specify their own slippage tolerance parameter that is passed through to the swap
3. Check if the deadline parameter is set (e.g., `block.timestamp` provides no protection as miners can hold transactions)
4. Look for oracle-based slippage calculations and verify the oracle price is fresh and resistant to manipulation
5. Check if multi-hop swaps properly account for cumulative slippage across hops
6. Verify decimal handling: slippage percentage calculations must account for token decimal differences

*False Positives:*
- When swaps are executed via private mempools (Flashbots) eliminating MEV exposure
- When the swap amount is trivially small, making sandwich attacks unprofitable after gas costs
- When the protocol uses a TWAP oracle with a sufficiently long window for slippage bounds
- When the function is only callable by trusted operators who set appropriate parameters off-chain

## Unsafe Token Interactions (5 findings, mixed)

*Detection Heuristics:*
1. Check if token addresses are validated for bytecode existence before first interaction
2. Look for direct `IERC20.approve()` calls without first setting allowance to 0 (USDT incompatibility)
3. Verify that `SafeTransferLib` or `SafeERC20` is used for all token interactions (handles missing return values)
4. Check if the `SafeTransferLib` variant being used checks for code existence (Solmate's does not, OpenZeppelin's does)
5. Look for hardcoded token assumptions (18 decimals, standard approve, no hooks) that break with non-standard tokens

*False Positives:*
- When the protocol only supports a known whitelist of well-behaved tokens
- When OpenZeppelin's SafeERC20 is used (includes code existence check)
- When the token is verified to be a standard ERC-20 before being listed
- When the approve-to-zero pattern is already implemented via `safeApprove`

## Vault Share Inflation (First Depositor Attack) (7 findings, mixed)

*Detection Heuristics:*
1. Check if the vault's share minting formula uses `totalAssets()` which includes the vault's token balance (vulnerable to donation attacks)
2. Verify the first deposit path: does it mint shares 1:1 without a minimum amount or dead shares?
3. Check if `totalAssets()` can be manipulated by direct token transfers to the vault address
4. Look for missing minimum deposit amounts or share price floor mechanisms
5. Verify whether the vault uses virtual assets/shares (offset) to mitigate rounding attacks

*False Positives:*
- When the vault uses virtual shares/assets (e.g., OpenZeppelin ERC-4626 with `_decimalsOffset`) to make inflation attacks unprofitable
- When there is a minimum deposit requirement that makes the attack cost prohibitive
- When dead shares are minted to a burn address on the first deposit
- When `totalAssets()` uses internal accounting rather than `balanceOf` (immune to direct transfers)
