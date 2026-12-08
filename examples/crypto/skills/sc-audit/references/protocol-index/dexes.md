# dexes

Detection heuristics and false positives per bug category, from audit findings on dexes protocols. See README.md for the source.

## Access Control Vulnerabilities (27 findings, mixed)

*Detection Heuristics:*
1. Check all `external` and `public` state-changing functions for access control modifiers (`onlyOwner`, `onlyRole`, `onlyAdmin`, etc.)
2. Verify that `msg.sender` is validated against the expected caller in functions that move funds or change configuration
3. Look for functions that can be called through alternative paths (e.g., via a proxy or diamond facet) that bypass normal access checks
4. Check if role management functions (granting/revoking roles) are themselves properly protected
5. Verify that two-step ownership transfer patterns are used to prevent accidental ownership loss

*False Positives:*
- The function is intentionally public because it is a view function or performs a permissionless action by design (e.g., liquidations)
- Access control is enforced at a higher level (e.g., a proxy or router contract that gates calls)
- The function has implicit access control through other checks (e.g., requiring the caller to hold specific tokens)

## ERC-4626 Vault Compliance Issues (8 findings, mixed)

*Detection Heuristics:*
1. Verify that `maxDeposit`, `maxMint`, `maxWithdraw`, and `maxRedeem` return accurate values considering all constraints (caps, pauses, locks, fees)
2. Check that `previewDeposit`, `previewMint`, `previewWithdraw`, and `previewRedeem` account for fees and rounding
3. Ensure `convertToShares` and `convertToAssets` round in the correct direction (deposits round down shares, withdrawals round up assets)
4. Verify that the vault asset is correctly handled throughout the deposit/withdraw flow (approve, transferFrom, mint/burn)
5. Check if the vault reverts on zero-amount deposits or withdrawals as required by the spec

*False Positives:*
- The vault intentionally deviates from strict ERC-4626 compliance and documents this behavior
- The integration layer already handles the edge cases (e.g., wrapping non-compliant vaults with adapters)
- The deviation only affects view functions and does not impact actual deposit/withdraw behavior

## Fee-on-Transfer Token Handling (6 findings, medium)

*Detection Heuristics:*
1. Look for `transferFrom` calls where the `amount` parameter is directly used for accounting without checking the actual balance change
2. Search for patterns like `balances[user] += amount` immediately after `transferFrom(user, address(this), amount)`
3. Check if the protocol's token whitelist includes tokens known to have or potentially enable transfer fees (USDT, USDC)
4. Verify if flashloan implementations check the actual returned amount vs. the expected amount
5. Look for functions that transfer tokens out using a recorded amount rather than actual balance

*False Positives:*
- The protocol explicitly documents that fee-on-transfer tokens are not supported and enforces a token whitelist
- The token whitelist only includes tokens guaranteed to never have transfer fees enabled
- The contract already uses the balance-before/after pattern to measure actual received amounts

## First Depositor and Vault Share Inflation (7 findings, mixed)

*Detection Heuristics:*
1. Check the vault deposit function for special handling when `totalSupply() == 0`
2. Verify if the vault implements virtual shares or a minimum deposit amount to prevent inflation
3. Look for `totalAssets()` implementations that include the vault token balance (susceptible to donation)
4. Check if shares calculation can return zero for a non-zero deposit amount
5. Verify if there are dead shares minted to the zero address on first deposit

*False Positives:*
- The vault implements OpenZeppelin ERC-4626 with virtual offset (1 virtual share and 1 virtual asset)
- A minimum first deposit is enforced that makes the attack economically infeasible
- Dead shares are minted to `address(0)` or `address(1)` on first deposit
- The vault has internal accounting that is not affected by direct token transfers

## Flash Loan Attack Vectors (12 findings, mixed)

*Detection Heuristics:*
1. Check if reward calculations or governance voting use instantaneous balances rather than time-weighted averages or checkpoints
2. Look for threshold checks on token balances that can be temporarily inflated with flash-loaned tokens
3. Verify that staking/depositing functions enforce a minimum lock period before rewards or voting power accrue
4. Check if liquidity pool operations (joins, exits, swaps) can be sandwiched with flash loans to manipulate share prices
5. Look for flash loan callbacks that allow arbitrary operations during the loan

*False Positives:*
- The protocol uses checkpoint-based voting (e.g., `getPriorVotes`) that references past block snapshots
- Reward calculations use time-weighted balances that are not affected by single-block manipulation
- Flash loan is only used for legitimate arbitrage and the protocol is designed to benefit from it

## Front-Running and MEV Attacks (48 findings, mixed)

*Detection Heuristics:*
1. Identify swap operations where `amountOutMinimum` or equivalent is computed on-chain rather than passed as a user parameter
2. Check if `deadline` is set to `block.timestamp` (always passes, offers no protection)
3. Look for `permit()` calls that are not wrapped in try/catch, making them vulnerable to front-run DoS
4. Verify that price-sensitive operations (deposits, withdrawals, liquidations) have user-controlled slippage parameters
5. Check for deposit/withdrawal functions that use share-price calculations susceptible to donation attacks in the same block

*False Positives:*
- The function uses a private mempool (Flashbots) or is submitted through an MEV-protected relay
- Slippage parameters are enforced at a higher level (e.g., router contract)
- The economic value extractable is too small to justify gas costs of the sandwich attack
- The protocol uses commit-reveal schemes that prevent front-running

## Griefing Attacks (12 findings, mixed)

*Detection Heuristics:*
1. Look for loops iterating over user-controlled or unbounded arrays (positions, deposits, reward tokens)
2. Check if a single failing operation in a batch can revert the entire transaction
3. Verify that `permit()` calls are wrapped in try/catch to handle front-running gracefully
4. Look for operations where an attacker can increase the cost of another user's transaction (e.g., by creating dust positions)
5. Check if withdrawal or refund mechanisms can be blocked by reverting `receive()` functions

*False Positives:*
- The array has an enforced maximum length that prevents gas limit issues
- The griefing cost exceeds the benefit (attacker pays more in gas than the damage they cause)
- Batch operations have fallback mechanisms for individual failures
- The protocol uses pull-over-push patterns for distributions

## Incorrect Mathematical Calculations (20 findings, mixed)

*Detection Heuristics:*
1. Verify that divisors/multipliers in financial formulas match the token decimal precision (1e18, 1e6, etc.)
2. Check that fee calculations are applied to the correct base amount (new amount vs. total amount)
3. Ensure that accounting updates during partial operations use the delta, not the total
4. Verify that time-based calculations use consistent units (seconds vs. blocks vs. epochs)
5. Cross-reference the implementation against the protocol specification or whitepaper formulas

*False Positives:*
- The formula intentionally uses different precision for gas optimization, with the deviation being immaterial
- The calculation includes built-in safety margins that compensate for the apparent error
- The "incorrect" formula is actually the intended design (e.g., simplified approximation of continuous compounding)

## Integer Overflow and Underflow (21 findings, mixed)

*Detection Heuristics:*
1. Search for `unchecked { ... }` blocks containing arithmetic operations, especially subtraction
2. Look for type casts that narrow the range: `int256(uint256Value)`, `uint128(uint256Value)`, `uint64(...)`, etc., without bounds checks
3. Check for Solidity < 0.8.0 contracts performing arithmetic without SafeMath
4. Verify that UniswapV3 swap return values are properly negated before casting to unsigned types
5. Look for exponentiation (`**`) or multiplication in tight loops that could exceed `type(uint256).max`

*False Positives:*
- The `unchecked` block is used intentionally for gas optimization where overflow/underflow is mathematically impossible given prior checks
- The narrowing cast is preceded by an explicit bounds check (e.g., `require(value <= type(uint128).max)`)
- The arithmetic is on compile-time constants or values with proven bounded ranges

## Liquidation Logic Flaws (48 findings, mixed)

*Detection Heuristics:*
1. Check if liquidation functions share pause state with other operations (repayments, deposits) -- liquidations should remain active even when other operations are paused
2. Verify that position health calculations use current oracle prices and up-to-date share values, not cached/stale values
3. Look for positions that can be opened with origination fees that immediately push them below the liquidation threshold
4. Check if there is a gas limit issue -- iterating over too many positions or collateral types during liquidation
5. Verify that liquidation penalties and seized collateral calculations do not exceed the borrower's actual collateral

*False Positives:*
- Liquidation is intentionally restricted during specific protocol states (e.g., oracle failure mode) as a safety measure
- The protocol uses a gradual liquidation mechanism where partial liquidations always succeed
- Share price staleness is bounded to a few blocks and has negligible impact on health factor accuracy

## Missing Slippage Protection (20 findings, mixed)

*Detection Heuristics:*
1. Search for swap calls where `amountOutMinimum` or `amountOutMin` is set to `0`
2. Check if the minimum output is calculated on-chain in the same transaction using a quoter or reserves lookup
3. Look for `deadline: block.timestamp` which provides no protection against delayed execution
4. Identify automated/keeper functions that execute swaps without any user-supplied slippage parameters
5. Check for Balancer/Curve interactions where `minAmountsOut` arrays are filled with zeros

*False Positives:*
- The swap amount is trivially small and the pool has deep liquidity making sandwich attacks unprofitable
- An external price oracle with tight deviation checks provides equivalent slippage protection
- The function is only callable by a trusted keeper with MEV protection (e.g., Flashbots)
- The protocol implements its own post-swap price validation against an oracle

## Oracle and Price Manipulation (33 findings, mixed)

*Detection Heuristics:*
1. Search for calls to `latestAnswer()` (deprecated) or `latestRoundData()` without checking the `updatedAt` timestamp against a staleness threshold
2. Verify that `answeredInRound >= roundId` is checked to confirm the round is complete
3. Check if `minAnswer` / `maxAnswer` bounds from the aggregator are validated -- if the price hits a circuit breaker, the oracle returns the bound instead of the real price
4. Look for direct usage of `IUniswapV3Pool(pool).slot0()` or `IUniswapV2Pair.getReserves()` for pricing without TWAP
5. Check if the protocol has a fallback oracle in case the primary oracle is down or returns zero

*False Positives:*
- The protocol uses TWAP oracles with a sufficiently long observation window (e.g., 30 minutes) that makes manipulation prohibitively expensive
- Price data is only used for display or non-critical off-chain purposes
- A secondary oracle or sanity-check bounds are in place that catch manipulated or stale values
- The staleness threshold is appropriately tuned for the specific Chainlink feed heartbeat

## Reentrancy (22 findings, mixed)

*Detection Heuristics:*
1. Identify all external calls: `.call{}()`, `.transfer()`, `.send()`, `safeTransfer()`, `safeTransferFrom()`, and any interface calls to untrusted contracts
2. Check if any state variable is written AFTER the external call (violation of Checks-Effects-Interactions pattern)
3. Check if the function or any reachable entry point lacks a `nonReentrant` modifier
4. For read-only reentrancy: check if on-chain price oracles, `getReserves()`, or `totalSupply()` can be called mid-execution with stale values
5. Check for ERC-777 tokens, ERC-721 `safeTransfer`, or any token that invokes callbacks on transfer

*False Positives:*
- The function has a `nonReentrant` guard AND all state-modifying entry points that share the same mutex are also guarded
- The external call targets a trusted, immutable contract with no callback mechanism (e.g., WETH deposit/withdraw)
- State is fully committed before the external call (strict CEI compliance)
- The contract only interacts with tokens known to not have transfer callbacks (no ERC-777, no hooks)

## Rounding and Precision Loss (16 findings, mixed)

*Detection Heuristics:*
1. Look for division operations followed by multiplication in the same expression -- the order should be reversed
2. Check share minting calculations: `shares = assets * totalSupply / totalAssets` where `totalAssets` can be inflated by direct token transfers
3. Verify rounding direction: deposits/mints should round DOWN (fewer shares), withdrawals/redeems should round UP (more assets needed)
4. Check for calculations involving tokens with different decimals (e.g., USDC 6 decimals vs. WETH 18 decimals)
5. Look for cumulative rounding errors in loops or iterative calculations

*False Positives:*
- The precision loss is bounded to dust amounts (1-2 wei) and has no material economic impact
- The protocol uses fixed-point math libraries (e.g., PRBMath, ABDKMath) that handle precision correctly
- Rounding direction is intentionally set to favor the protocol (round against the user) as a design choice

## Signature and Replay Vulnerabilities (8 findings, mixed)

*Detection Heuristics:*
1. Check if signed messages include the chain ID (either in EIP-712 domain separator or explicitly in the hash)
2. Verify that nonces are incremented or signatures are invalidated after use to prevent replay
3. Ensure the EIP-712 type hash includes ALL parameters that affect execution
4. Check for `ecrecover` returning `address(0)` without validation (null signature attack)
5. Verify that the domain separator is recomputed if chain ID changes (e.g., after a fork)

*False Positives:*
- The signature includes an expiry/deadline that limits the replay window
- The protocol is deployed on a single chain and will not be deployed cross-chain
- Nonce management is handled correctly and prevents replay
- The EIP-712 domain separator includes the contract address, which differs per deployment

## Stale State After Actions (25 findings, mixed)

*Detection Heuristics:*
1. After any transfer/burn/mint operation, verify that ALL related state mappings are updated (ownership, payee, voting power, claim rights)
2. Check if interest/fees are accrued before any operation that reads total debt, share price, or collateral value
3. Look for operations that modify one copy of data (storage vs. memory) without propagating to the canonical source
4. Verify that NFT burns zero out associated ownership/approval mappings
5. Check for state that is derived from other state but not recomputed when the source changes (e.g., slope/intercept in time-weighted accounting)

*False Positives:*
- The state is intentionally lazily updated and a subsequent operation will catch it up (e.g., lazy interest accrual on next interaction)
- The stale value has no material impact because it is immediately overwritten in the same transaction
- The protocol uses a checkpoint pattern where state is only updated at specific intervals by design

## Token Approval and Allowance Issues (7 findings, mixed)

*Detection Heuristics:*
1. Search for `IERC20.approve()` calls and check if they handle non-standard tokens like USDT that require setting allowance to 0 first
2. Look for `safeApprove()` from older OpenZeppelin versions that reverts if current allowance is non-zero
3. Check if approval targets are hardcoded (safe) or user-supplied (dangerous)
4. Verify that allowances are revoked after use or set to the exact needed amount rather than `type(uint256).max`
5. Look for functions that approve tokens but never revoke the approval, leaving permanent exposure

*False Positives:*
- The token whitelist explicitly excludes tokens with non-standard approve behavior
- The approval target is an immutable, trusted protocol address (e.g., Uniswap Router)
- `safeIncreaseAllowance` / `safeDecreaseAllowance` is used correctly

## Token Decimal Mismatch (11 findings, mixed)

*Detection Heuristics:*
1. Search for hardcoded `1e18` or `10**18` in calculations involving token amounts -- verify the token actually has 18 decimals
2. Check if `token.decimals()` is called and used to normalize calculations
3. Look for cross-token calculations (collateral vs. debt, token A vs. token B) where decimal normalization is missing
4. Verify that oracle price decimals are correctly combined with token decimals in valuation formulas
5. Check for UniswapV3 position valuations that mix tokens of different decimal scales

*False Positives:*
- The protocol explicitly only supports 18-decimal tokens and enforces this in the token whitelist
- Decimal normalization is handled at a different layer (e.g., oracle adapter normalizes to 18 decimals)
- The calculation intentionally uses raw token amounts without normalization for internal bookkeeping that is later scaled

## Unsafe External Calls (4 findings, mixed)

*Detection Heuristics:*
1. Search for `.call()`, `.delegatecall()`, and `.staticcall()` where the target address comes from user input (function parameters, calldata)
2. Check if token approvals are granted to user-controlled addresses before external calls
3. Look for aggregator or bridge patterns where the protocol holds user funds and calls arbitrary contracts
4. Verify that function selector validation is applied to restrict which functions can be called on approved targets
5. Check if the protocol diamond (EIP-2535) exposes facets that allow arbitrary calls through fallback functions

*False Positives:*
- The call target is from a hardcoded immutable whitelist of trusted contracts
- The external call is a `staticcall` that cannot modify state
- The calldata is fully constructed by the contract (no user influence on target or data)
- The function is only callable by a trusted admin/multisig with a timelock
