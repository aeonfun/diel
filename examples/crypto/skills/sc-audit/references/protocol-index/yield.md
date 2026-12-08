# yield

Detection heuristics and false positives per bug category, from audit findings on yield protocols. See README.md for the source.

## Access Control Bypass (49 findings, medium)

*Detection Heuristics:*
1. Identify public/external functions that modify critical state (token lists, balances, admin parameters)
2. Check if internal helper functions are called from multiple paths with inconsistent access control
3. Look for functions that set approvals, transfer ownership, or modify permissions without `onlyOwner`/`onlyAdmin`
4. Verify cross-chain message handlers validate both the message sender and the source chain
5. Check if `anyone can call` pattern exists for functions that should be restricted
6. Look for admin functions missing timelocks or multi-sig requirements

*False Positives:*
- Intentionally permissionless functions (e.g., `liquidate`, `harvest`) where anyone should be able to call
- Functions with secondary validation that limits impact (e.g., token whitelist check)
- Keeper/bot functions designed to be called by anyone but with bounded outcomes
- Functions where the caller pays the cost and receives no disproportionate benefit

## Denial of Service and Griefing (46 findings, medium)

*Detection Heuristics:*
1. Search for loops that iterate over arrays whose length is user-controllable
2. Look for hard limits (MAX_DELEGATES, MAX_MODULES) that external users can fill
3. Check if critical functions (liquidation, withdrawal, settlement) depend on external calls that can revert
4. Verify that array-based iteration has bounded gas costs
5. Look for `processFees()` or batch operations that loop over growing lists
6. Check if pausing one aspect of the protocol (e.g., repayments) leaves other aspects active (e.g., liquidations)

*False Positives:*
- Loops with admin-controlled or protocol-bounded array sizes
- Functions with explicit gas stipends or try/catch around external calls
- Systems where the "griefing" has a higher cost to the attacker than the damage caused
- Protocols where blocked functions have alternative fallback paths

## ERC Standard Non-Compliance (27 findings, medium)

*Detection Heuristics:*
1. Compare function signatures and return values against the relevant ERC specification
2. Check if `transferFrom` is used where `safeTransferFrom` is required for ERC721/ERC1155
3. Verify that ERC4626 functions (`deposit`, `mint`, `withdraw`, `redeem`) use the correct amount parameter
4. Check for self-transfer handling in custom token implementations
5. Look for missing `supportsInterface` or incorrect return values for ERC165
6. Verify that `previewDeposit`, `previewMint`, `previewWithdraw`, `previewRedeem` return accurate values

*False Positives:*
- Intentional deviations from the standard documented in the contract (e.g., non-standard extensions)
- Protocols that don't claim ERC compliance for the affected functions
- Minor deviations that don't affect composability in practice (e.g., extra return values)
- Implementations where the deviation is a known behavior that integrators account for

## Fee-on-Transfer Token Incompatibility (6 findings, medium)

*Detection Heuristics:*
1. Search for `transferFrom` calls where the transferred `amount` is directly used in accounting without verifying actual received amount
2. Look for balance checks that use `>=` with the original amount (strict comparison)
3. Check if the protocol documentation or code mentions fee-on-transfer compatibility
4. Verify that deposit/stake functions measure `balanceAfter - balanceBefore` for actual received amount
5. Look for protocols that accept user-specified ERC20 tokens without restricting to known non-fee tokens

*False Positives:*
- Protocols that explicitly only support non-fee tokens and enforce this via whitelist
- Systems that use `balanceAfter - balanceBefore` pattern to measure actual received amounts
- Contracts that document fee-on-transfer incompatibility as a known limitation
- Protocols where the fee-on-transfer gap is immaterial (< 1 wei)

## First Depositor Share Inflation (16 findings, high)

*Detection Heuristics:*
1. Identify share-based vaults where `totalSupply` can be zero (no dead shares minted in constructor)
2. Check if `totalAssets()` includes direct token balance (donations are reflected)
3. Verify no minimum deposit amount is enforced when `totalSupply == 0`
4. Check if `deposit()` reverts when minted shares would be zero
5. Look for absence of virtual offset in share calculation (no `+ 1` in denominator or numerator)
6. Confirm no initial "dead shares" are minted to `address(0)` or burned during deployment

*False Positives:*
- Vaults that implement OpenZeppelin's ERC4626 with virtual offset (`_decimalsOffset()`) are protected
- Vaults that mint initial dead shares (e.g., minting `10**decimals` shares to `address(0)` on first deposit)
- Vaults where `deposit()` reverts if `shares == 0`
- Vaults with admin-only first deposits or minimum deposit thresholds
- Protocols where donation amounts cannot meaningfully inflate the exchange rate (e.g., rebasing tokens that handle this internally)

## Governance and Voting Flaws (20 findings, medium)

*Detection Heuristics:*
1. Check if voting power additions during stake/lock match the subtractions during unstake/unlock
2. Verify that delegation changes properly update total community voting power in all scenarios
3. Look for missing bounds on lock duration or stake amount that affect voting power
4. Check if proposals can be created/passed before meaningful token distribution
5. Verify that `castVote` checks the caller actually has voting power
6. Look for quorum calculations that can be manipulated through delegation

*False Positives:*
- Protocols with snapshot-based voting where power is fixed at proposal creation
- Systems where voting power discrepancies are bounded and immaterial
- Governance with timelock and guardian/veto that can catch exploits
- DAOs where proposal execution requires additional off-chain confirmation

## Incorrect Arithmetic Logic (34 findings, high)

*Detection Heuristics:*
1. Compare the mathematical formula in code against the specification or whitepaper
2. Look for variables that shadow or are confused with similarly named counterparts
3. Check if addition/subtraction match their inverse operations (stake adds X, unstake must subtract exactly X)
4. Verify unit consistency in multi-token calculations (all amounts must be in the same scale)
5. Look for `*` where `/` should be used (and vice versa) in fee or ratio calculations
6. Test boundary conditions: zero inputs, maximum values, minimum values

*False Positives:*
- Intentional approximations documented in the codebase
- Rounding that favors the protocol by design
- Simplified calculations that are correct within acceptable error bounds
- Different formulas used for different contexts that appear inconsistent but serve distinct purposes

## Incorrect State Updates (39 findings, mixed)

*Detection Heuristics:*
1. Check if state-modifying operations have corresponding inverse operations that update all the same variables
2. Look for error/cancellation handlers that reset status but not associated counters
3. Verify that reward accrual state is checkpointed before any parameter changes
4. Check if liquidation, slashing, or emergency functions update all dependent state variables
5. Look for delete/reset operations that miss dependent mappings or counters
6. Verify that admin parameter changes trigger necessary state recalculations

*False Positives:*
- Systems where the "stale" state is intentionally deferred (lazy evaluation)
- Protocols where the un-updated counter has no downstream impact
- Cases where state updates happen asynchronously through keeper/bot calls
- Systems that re-derive state from canonical sources rather than maintaining redundant counters

## Initialization and Upgrade Vulnerabilities (13 findings, medium)

*Detection Heuristics:*
1. Check if implementation contracts call `_disableInitializers()` in their constructor
2. Look for upgradeable base contracts missing `uint256[50] private __gap` storage gaps
3. Verify that `initialize` functions can only be called once and by authorized addresses
4. Check if default zero values for state variables create exploitable conditions
5. Look for packed storage slots where field insertion could overflow into adjacent fields
6. Verify that upgrade functions have proper access control and ideally a timelock

*False Positives:*
- Contracts using OpenZeppelin's latest upgradeable patterns with `_disableInitializers()` in constructor
- Protocols where re-initialization is intentionally allowed (e.g., reinitializerV2)
- Systems where storage gaps are properly maintained across all base contracts
- Implementations behind CREATE2 factories that control initialization atomically

## Integer Overflow and Underflow (23 findings, mixed)

*Detection Heuristics:*
1. Check for subtraction operations where the result could be negative (no prior comparison)
2. Look for explicit type casts from larger to smaller integer types (e.g., `uint80(value)`)
3. Search for `unchecked` blocks that contain arithmetic on user-controlled values
4. Verify that Solidity < 0.8.0 contracts use SafeMath for all arithmetic
5. Look for assembly/Yul blocks that perform unchecked math
6. Check if `fees`, `rates`, or other configurable parameters have upper bound validation

*False Positives:*
- `unchecked` blocks used for gas optimization where overflow is provably impossible (e.g., loop counters)
- Downcasting where the source value is validated to be within the target range
- Subtraction after a `require(a >= b)` check
- Assembly math in well-audited libraries (e.g., Uniswap TickMath, FullMath)

## Liquidation Mechanism Flaws (21 findings, high)

*Detection Heuristics:*
1. Check if position value calculations include accrued interest and unrealized gains/losses
2. Verify that liquidation functions check the same pause state as repayment functions
3. Look for external routing calls in liquidation paths that can be manipulated
4. Check if collateral value calculation accounts for all edge cases (zero oracle, different decimals)
5. Verify that liquidation of fully underwater positions clears bad debt properly
6. Look for liquidation discounts that can be exploited (e.g., taking all collateral at a fraction of its price)

*False Positives:*
- Protocols where liquidation and repayment pausing are synchronized
- Systems with multiple liquidation paths or fallback mechanisms
- Protocols where position valuation is continuously updated (not based on initial deposit)
- Flash-loan-resistant liquidation mechanisms

## Oracle Price Feed Manipulation (42 findings, medium)

*Detection Heuristics:*
1. Search for `latestRoundData()` calls and verify all five return values are validated
2. Check that `updatedAt` is compared against a reasonable heartbeat duration (not just `> 0`)
3. Verify `answeredInRound >= roundId` for round completeness
4. Look for `answer > 0` checks -- `answer` should also be checked against `minAnswer`/`maxAnswer` of the aggregator
5. For L2 deployments (Arbitrum, Optimism), verify sequencer uptime feed is checked
6. For AMM-based oracles, confirm TWAP is used instead of instantaneous spot price
7. Check if oracle failure (revert) is handled gracefully (try/catch) to prevent DoS

*False Positives:*
- Protocols that use Chainlink with proper heartbeat, staleness, and circuit breaker checks
- Systems where price feeds are only informational and not used for critical financial decisions
- Protocols using multiple oracle sources with fallback mechanisms
- Systems where TWAP window is sufficiently long to resist manipulation

## Reentrancy Vulnerabilities (16 findings, mixed)

*Detection Heuristics:*
1. Identify external calls (`transfer`, `safeTransfer`, `call`) that precede state updates
2. Check if hookable token standards (ERC777, ERC721, ERC1155) are used or accepted
3. Look for functions missing the `nonReentrant` modifier that perform external calls and state updates
4. Verify that `balanceOf(address(this))` pre/post patterns include reentrancy protection
5. Check if guard patterns (pre/post execution checks) use state that can change during execution
6. Look for `collectFees` or similar functions that transfer to multiple recipients without reentrancy guards

*False Positives:*
- Contracts that only interact with known non-hookable ERC20 tokens (no callbacks)
- Functions protected by `nonReentrant` modifier from OpenZeppelin's `ReentrancyGuard`
- Systems where state is fully updated before any external call (proper CEI pattern)
- Read-only reentrancy in view functions (may still be dangerous in cross-contract scenarios)

## Replay Attack and Missing Nonce (3 findings, high)

*Detection Heuristics:*
1. Search for `ECDSA.recover` or `ecrecover` calls and verify a nonce is included in the signed data
2. Check if Merkle proof verifications track consumed leaves via a mapping
3. Look for signature verification that relies solely on `deadline` for replay protection
4. Verify that `permit`-style functions increment a nonce after successful verification
5. Check for EIP-712 signatures that are missing the `nonce` field in the struct hash
6. Look for untyped data signing (raw `keccak256` without EIP-712 domain separator)

*False Positives:*
- Functions using OpenZeppelin's `EIP712` with properly incrementing nonces
- ERC-2612 permit implementations with standard nonce tracking
- One-time-use mechanisms (e.g., contract self-destructs after use)
- Systems where replay has no economic impact (idempotent operations)

## Reward Distribution Errors (82 findings, high)

*Detection Heuristics:*
1. Check if reward accrual (`updateReward` modifier or equivalent) is called before any state changes that affect reward calculation (staking, unstaking, boosting, delegating)
2. Look for functions that modify user balance, boost, or share data without first checkpointing rewards
3. Verify that reward claims do not clear accrued state when the calculated payout rounds to zero
4. Check if reward token address changes are handled properly (old rewards still claimable)
5. Look for arithmetic operations where division by `totalSupply` or `globalRewards` can produce zero
6. Verify that reward distribution correctly handles the case when `totalSupply == 0`

*False Positives:*
- Systems where reward checkpointing is guaranteed to happen before every state change via modifiers
- Protocols where minimum stake amounts prevent rounding-to-zero scenarios
- Systems where reward tokens cannot be changed after initial configuration
- Contracts where `earned()` accumulates properly and claims are non-destructive (rewards persist if amount is zero)

## Rounding and Precision Errors (25 findings, high)

*Detection Heuristics:*
1. Look for `a * b / c` patterns where `a * b` could be smaller than `c`, causing truncation to zero
2. Check if division occurs before multiplication in multi-step calculations
3. Verify that rounding direction favors the protocol (round down on deposit/mint, round up on withdraw/redeem)
4. Check for low-decimal token interactions where precision loss is amplified
5. Look for reward accrual that clears state regardless of whether a non-zero payout was calculated
6. Verify that `mulDiv` or equivalent safe math with explicit rounding is used for share calculations

*False Positives:*
- Protocols using `mulDiv` with correct rounding direction from OpenZeppelin's `Math` library
- Systems where minimum amounts prevent zero-truncation scenarios
- Fixed-point math libraries (PRBMath, ABDKMath) that handle precision correctly
- Protocols where precision loss is bounded to dust amounts (< 1 wei)

## Slippage and Sandwich Attacks (45 findings, medium)

*Detection Heuristics:*
1. Search for DEX swap calls (`exactInputSingle`, `exchange`, `swap`, `exchange_underlying`) with `amountOutMinimum` or `min_dy` set to `0`
2. Check if slippage parameters are computed within the same transaction as the swap
3. Look for `deadline: block.timestamp` which provides no protection against transaction delay
4. Verify that user-facing functions accept a `minAmountOut` parameter from the caller
5. Check if vault/protocol compound or reward-claiming functions execute swaps without user-supplied slippage
6. Look for deposit/withdraw functions in Balancer/Curve pools that lack per-token minimum amounts

*False Positives:*
- Swaps executed via private mempools or flashbots (still risky but harder to exploit)
- Swaps with sufficiently tight oracle-derived slippage bounds computed off-chain
- Protocols where the swap amount is trivially small (dust amounts)
- Internal rebalancing with admin-controlled slippage parameters set off-chain

## Token Decimal Mismatch (19 findings, high)

*Detection Heuristics:*
1. Check if the protocol handles tokens with different decimals (6, 8, 18)
2. Look for arithmetic that adds, subtracts, or compares amounts from tokens with different decimals
3. Verify that normalization functions are applied consistently to all token amounts
4. Check if oracle price decimals are accounted for when computing token values
5. Look for hardcoded decimal assumptions (e.g., `1e18`, `1e9`) that may not match all supported tokens
6. Verify that LP token valuation properly accounts for the decimals of constituent tokens

*False Positives:*
- Protocols that only support 18-decimal tokens and enforce this in token whitelisting
- Systems where all amounts are explicitly normalized before any arithmetic
- Cases where decimal mismatch produces an error smaller than dust amounts
- Protocols using a unified internal accounting precision with proper conversion at boundaries

## Unsafe Token Approvals (16 findings, medium)

*Detection Heuristics:*
1. Search for `approve` functions without access control that operate on contract-held tokens
2. Look for `safeApprove` calls that may fail when existing allowance is non-zero
3. Check if `allowance` mappings are properly decremented in `transferFrom` and `withdraw`
4. Verify that max approvals are only granted to trusted, immutable contracts
5. Look for approval patterns where `approve(0)` is not called before `approve(newAmount)`
6. Check if `withdraw`/`redeem` functions properly enforce allowance limits for non-owner callers

*False Positives:*
- Approvals to immutable, audited contracts (e.g., Uniswap router) that are intentionally unlimited
- Protocols that use `forceApprove` or handle the USDT edge case explicitly
- Systems where the approved contract is the protocol itself and fully trusted
- Implementations that use `increaseAllowance`/`decreaseAllowance` instead of `approve`
