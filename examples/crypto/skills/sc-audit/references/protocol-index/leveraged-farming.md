# leveraged-farming

Detection heuristics and false positives per bug category, from audit findings on leveraged-farming protocols. See README.md for the source.

## Access Control and Privilege Escalation (23 findings, mixed)

*Detection Heuristics:*
1. List all `external` and `public` state-changing functions across all contracts
2. For each, check if appropriate access control modifiers are applied (`onlyOwner`, `onlyRole`, `onlyMinter`, etc.)
3. Check if role-granting functions themselves are properly restricted (e.g., only `DEFAULT_ADMIN_ROLE` can grant roles)
4. Look for functions where owner and admin share the same modifier and can override each other
5. Check if admin-set parameters (fees, thresholds) can be changed to malicious values without timelocks or bounds
6. Verify that constructor/initializer properly validates admin addresses

*False Positives:*
- When the function is intentionally permissionless by design (e.g., liquidation, public swap)
- When access control is implemented at a different layer (e.g., proxy admin pattern)
- When timelocks or multisig requirements effectively limit admin power abuse
- When the admin role is permanently renounced after initial configuration

## Denial of Service via Unbounded Loops (17 findings, mixed)

*Detection Heuristics:*
1. Search for `for` loops that iterate over storage arrays or use counters derived from storage
2. Check if the array length or counter is bounded by a maximum cap
3. Identify if external users can increase the array/counter length (e.g., by creating deposits, adding receivers)
4. Calculate worst-case gas cost: `iterations * gas_per_iteration` and compare to block gas limit (30M on mainnet)
5. Check if any external calls exist within the loop (reverts in callee block entire function)
6. Verify whether batch/pagination alternatives exist for the same operation

*False Positives:*
- When the array has a hardcoded maximum size enforced on insertion
- When only admin/governance can add entries, with practical limits
- When gas per iteration is minimal (e.g., simple arithmetic) and realistic array sizes stay well under block limit
- When the loop is in a view function that is not used on-chain

## Fee-on-Transfer and Rebasing Token Handling (6 findings, mixed)

*Detection Heuristics:*
1. Search for `transferFrom` calls where the `amount` parameter is directly used in accounting updates
2. Check if the protocol measures actual received amount via `balanceOf(this)` before and after transfer
3. Look for documentation or comments about supported token types -- are FoT/rebasing tokens excluded?
4. Check if there is a token whitelist that could admit FoT tokens in the future
5. Verify that rebasing tokens (aTokens, stETH, AMPL) are handled with share-based wrappers (wstETH) rather than raw balance tracking

*False Positives:*
- When the protocol explicitly restricts to non-FoT tokens via a whitelist and validates on configuration
- When the token is known to be standard ERC20 with no transfer hooks or fees (e.g., WETH, DAI)
- When the protocol already uses balance-before-after pattern for all transfers
- When rebasing tokens are wrapped into non-rebasing equivalents before deposit

## First Depositor Vault Share Manipulation (7 findings, mixed)

*Detection Heuristics:*
1. Search for share minting logic: `shares = amount * totalSupply / totalAssets`
2. Check the first deposit case: is there special handling when `totalSupply == 0`?
3. Verify if the vault has a minimum first deposit amount or mints dead shares to `address(0)`
4. Check if tokens can be donated directly to the vault via `transfer()` without going through `deposit()`
5. Calculate the minimum donation required to steal from the next depositor
6. Check if `exchangeRate` or similar ratio can be inflated through direct token transfers

*False Positives:*
- When the vault mints dead shares (e.g., 1000 shares to `address(0)`) on first deposit, making manipulation uneconomical
- When a minimum deposit amount is enforced that makes share rounding negligible
- When the vault tracks internal balance separately from `token.balanceOf(this)`, ignoring donations
- When the protocol uses virtual shares/assets offset (e.g., ERC4626 with virtual offset)

## Flash Loan Attacks (10 findings, high)

*Detection Heuristics:*
1. Check staking contracts: can users stake, claim rewards, and unstake in the same block/transaction?
2. Verify if reward calculations are based on time-weighted balances or just current balances
3. For oracle integrations, check if price sources use spot values (reserves, balances, slot0) manipulable via flash loans
4. Look for same-block deposit/withdraw guards: `require(block.number > lastDepositBlock[user])`
5. Check if the protocol's flash loan function (if any) can be used to inflate pool positions before claiming
6. Verify that virtual price or rate queries are resistant to manipulation during callbacks

*False Positives:*
- When staking has a mandatory lock period that prevents same-block unstaking
- When rewards use a checkpoint/snapshot system that requires multiple blocks to accumulate
- When oracle uses multi-block TWAP that is resistant to single-transaction manipulation
- When the cost of flash loan manipulation exceeds the potential profit

## Front-Running Vulnerabilities (6 findings, mixed)

*Detection Heuristics:*
1. Search for `approve()` calls that set non-zero allowances without first setting to zero (ERC20 approval race condition)
2. Check if admin parameter changes (fees, thresholds) take effect immediately without timelock
3. Look for creation functions that use user-supplied unique keys without caller-binding (can be front-run)
4. Check if order/fill operations can be sandwiched by observing pending transactions
5. Verify if order cancellation can be front-run by the counterparty to force execution

*False Positives:*
- When transactions are submitted via Flashbots or other private mempool services
- When a timelock or delay mechanism prevents immediate effect of parameter changes
- When the creation function binds to `msg.sender`, making front-running ineffective
- When the approve-to-zero-first pattern is used, mitigating the allowance race

## Fund Lock and Stuck Tokens (42 findings, mixed)

*Detection Heuristics:*
1. Search for payable functions and verify every path either uses or refunds `msg.value`
2. Check all withdrawal functions: can users withdraw 100% of their entitled balance including yield/interest?
3. Identify external dependencies in critical paths (close position, withdraw, repay) and verify fallback handling if the external call reverts
4. Look for token transfers into the contract without corresponding tracking variables
5. Verify that all accounting variables (totalLend, totalDeposits) are updated on every state change including liquidations
6. Check if emergency withdrawal mechanisms exist for when normal paths are blocked

*False Positives:*
- When stuck tokens are recoverable via an admin sweep function with appropriate access control
- When the protocol intentionally accumulates tokens as protocol-owned reserves
- When an alternative withdrawal path exists (e.g., emergency withdraw, governance action)
- When the external dependency has guaranteed uptime (e.g., immutable contract with no kill switch)

## Incorrect Decimal Handling (9 findings, mixed)

*Detection Heuristics:*
1. Search for hardcoded decimal constants (`1e9`, `1e18`, `1e6`) in arithmetic operations
2. Check if `IERC20Metadata(token).decimals()` is called and used correctly in all conversions
3. Verify that price oracle outputs and token amounts are in compatible units before arithmetic
4. Look for `10 ** (18 - decimals)` patterns that underflow when `decimals > 18`
5. Check if the protocol documentation specifies supported token decimals and whether the code enforces this
6. Trace reward token flows to verify decimal consistency between farm output and user distribution

*False Positives:*
- When the protocol explicitly only supports 18-decimal tokens and enforces this on deposit/configuration
- When decimal conversion is handled by a tested library function with correct branching for all cases
- When hardcoded decimals match the only token the contract will ever interact with (verified by immutable state)

## Incorrect Math Calculations (15 findings, mixed)

*Detection Heuristics:*
1. Review all arithmetic operations involving division -- check if division occurs before multiplication
2. Verify price formulas against their mathematical specification: units should cancel correctly (e.g., USD/token * tokens = USD)
3. Check if calculations assume specific decimal precision and whether actual token decimals match
4. For LP pricing, verify that the formula does not double-count or incorrectly discount a price component
5. Check for off-by-one errors in cliff/epoch calculations that cross boundaries
6. Verify that interest/reward calculations handle edge cases: zero balances, zero time elapsed, boundary values

*False Positives:*
- When the division-before-multiplication precision loss is bounded and acceptable (e.g., < 1 wei)
- When the formula is correct for the specific tokens used and assumptions are documented and enforced
- When rounding is intentionally conservative (rounding down for withdrawals, up for deposits)

## Integer Overflow and Underflow (11 findings, mixed)

*Detection Heuristics:*
1. Check Solidity version: contracts < 0.8.0 without SafeMath are high risk
2. Search for `unchecked` blocks and verify all operations within them are safe to overflow
3. Look for subtraction operations where the subtrahend could exceed the minuend (e.g., `1e5 - fees` where fees is user-influenced)
4. Check cumulative accumulators (TWAP, reward-per-token) -- if they must overflow by design, they need `unchecked` in >= 0.8.0
5. Look for narrowing casts (`uint32(block.timestamp)`, `int128(value)`) that may truncate
6. Verify that fee/rate parameters have upper bounds enforced on setting

*False Positives:*
- When the Solidity >= 0.8.0 automatic overflow check is desired behavior (revert on overflow is the correct response)
- When the values are mathematically bounded and cannot reach overflow (e.g., fees capped well below 1e5)
- When `unchecked` is correctly used for intentional modular arithmetic (e.g., cumulative counters)
- When narrowing casts are to types large enough for all practical values

## Liquidation Logic Flaws (16 findings, mixed)

*Detection Heuristics:*
1. Trace the full position value calculation: does it include ALL components (underlying deposit, accrued interest, pending rewards, collateral)?
2. Check if `underlyingAmount` is static (set at deposit) or dynamic (reflects actual current value including yield)
3. Verify that pending rewards from wrapped positions (Convex, Aura, Curve gauge) are correctly fetched and priced
4. Check if liquidation is gated on the same pause state as repayment -- both should be paused/unpaused together
5. For multi-asset positions, verify that liquidation proportions are calculated against TOTAL position debt, not individual token debt
6. Check that collateral sent to liquidator is proportional to the fraction of total debt repaid

*False Positives:*
- When the protocol intentionally excludes volatile reward tokens from health calculation as a conservative measure
- When liquidation bonus is properly bounded and the proportional calculation uses total debt
- When repayment and liquidation are always paused/unpaused atomically
- When positions only ever have a single debt token

## Missing Input Validation (8 findings, mixed)

*Detection Heuristics:*
1. Review all external/public function parameters for missing `require` statements
2. Check constructor/initializer for zero-address validation on critical addresses
3. Look for division operations where the divisor is a user-supplied or configurable value without a non-zero check
4. Verify that array indices and IDs are bounds-checked before use
5. Check if configuration setter functions validate new values against acceptable ranges
6. Look for assumptions about external data ordering (e.g., "token at index 2 is always WETH") without explicit verification

*False Positives:*
- When validation is performed in a parent function or modifier that the caller always passes through
- When the parameter is constrained by the type system (e.g., `uint8` naturally limits to 0-255)
- When zero/invalid values lead to harmless no-ops rather than exploitable behavior
- When the function is only callable by a trusted admin with off-chain validation

## Oracle Price Manipulation (23 findings, mixed)

*Detection Heuristics:*
1. Identify all oracle `getPrice` / `getTokenPrice` / valuation functions
2. Check if the price source uses spot data: `slot0()`, `getReserves()`, `getPoolTokens()`, `getTotalAmounts()`
3. Verify whether the protocol applies any TWAP, time-delay, or multi-block average before using the price
4. For Balancer integrations, check if the Vault's reentrancy guard is verified before querying pool state
5. For Chainlink, check if `minAnswer` / `maxAnswer` bounds are validated on the aggregator
6. For Curve LP oracles, verify the formula correctly accounts for all token orderings and does not make incorrect assumptions about token indices
7. Assess if leveraged positions amplify the oracle deviation (e.g., 5x leverage turns a 10% manipulation into a 50% gain)

*False Positives:*
- When the oracle uses a proper TWAP over multiple blocks and the TWAP window is long enough to resist single-block manipulation
- When the protocol applies independent price sanity bounds (e.g., deviation checks against a secondary oracle)
- When the pool has extremely deep liquidity making manipulation economically infeasible even with flash loans
- When `minAnswer`/`maxAnswer` concerns are irrelevant because the token cannot reasonably reach those bounds

## Reentrancy (24 findings, mixed)

*Detection Heuristics:*
1. Search for external calls (`transfer`, `transferFrom`, `call`, `safeTransferFrom`) that occur before state updates
2. Check for ERC-777 or ERC-1155 token interactions that include callback hooks (`tokensToSend`, `tokensReceived`, `onERC1155Received`)
3. Verify all public/external state-changing functions have `nonReentrant` modifiers
4. For Balancer integrations, check if `getPoolTokens` or `getRate` is called without first verifying the Vault's reentrancy lock
5. Check for cross-contract reentrancy where two contracts share state but only one has reentrancy protection
6. Examine ETH transfers via `.call{value: ...}("")` where the recipient can execute arbitrary code

*False Positives:*
- When the function follows checks-effects-interactions pattern correctly (state updated before external call)
- When `nonReentrant` modifier is applied to all entry points that share state
- When the external call target is a trusted, immutable contract with no callback mechanism
- When token contracts are restricted to standard ERC-20 without hooks

## Reward Token Accounting Errors (65 findings, mixed)

*Detection Heuristics:*
1. Identify wrapper contracts (WConvexPools, WAuraPools, WIchiFarm, etc.) that hold staked positions on behalf of users
2. Check the `burn` / `withdraw` functions: do they transfer ALL reward tokens to the caller?
3. Check position modification flows (increase/decrease): are rewards properly forwarded before re-creating the position?
4. Verify that reward token accounting handles the full set of reward tokens, not just the primary one
5. Check if pending reward calculations depend on dynamic values (cliff, supply) that can change between deposit and withdrawal
6. Look for hardcoded decimals in reward token transfers (e.g., ICHI v1 = 9 decimals vs v2 = 18 decimals)
7. Verify that removed/added reward tokens from underlying protocols do not break the accounting

*False Positives:*
- When the wrapper contract properly iterates over all reward tokens and transfers each one on burn
- When reward tokens are immediately auto-compounded into the position rather than distributed separately
- When the protocol has an explicit sweep function for stranded reward tokens with appropriate access control

## Signature Replay Attacks (11 findings, mixed)

*Detection Heuristics:*
1. Search for `ecrecover`, `ECDSA.recover`, and signature verification functions
2. Check if a nonce is included in the signed message and incremented after use
3. Verify that `block.chainid` or `DOMAIN_SEPARATOR` (EIP-712) is part of the signed data
4. Check if `address(this)` is part of the signed data to prevent cross-contract replay
5. Verify that `ecrecover` result is checked against `address(0)`
6. Check for signature expiry/deadline enforcement
7. Look for multi-use signatures that should be single-use (approvals, authorized actions)

*False Positives:*
- When nonces are properly tracked and invalidated after each use
- When EIP-712 domain separator includes chain ID and contract address
- When signatures include an expiry timestamp that is validated
- When the signed data is inherently unique per operation (e.g., includes specific block number or unique parameters)

## Slippage and Sandwich Protection (10 findings, mixed)

*Detection Heuristics:*
1. Search for all swap/liquidity-removal calls: `swapExactTokensForTokens`, `exactInputSingle`, `remove_liquidity_one_coin`, `exitPool`
2. Check if `amountOutMinimum` / `amountOutMin` / `minAmountsOut` is set to 0 or derived without user input
3. Check if `deadline` is set to `type(uint256).max` or `block.timestamp` (both effectively disable deadline protection)
4. For Uniswap V3, check if `sqrtPriceLimitX96` is used as a slippage mechanism -- it causes partial fills, not reverts
5. Verify that users can pass their own slippage parameters or that the protocol calculates reasonable minimums using oracle prices
6. Check if reward token swaps during position close are protected with slippage bounds

*False Positives:*
- When the protocol uses a private/protected mempool (e.g., Flashbots Protect) to submit transactions
- When an off-chain computation sets a tight `amountOutMin` before submission
- When the swap amount is trivially small relative to pool liquidity (sandwich unprofitable)
- When the protocol provides a separate `minAmountOut` parameter that the user sets appropriately

## Stale Oracle Data (11 findings, medium)

*Detection Heuristics:*
1. Search for all calls to `latestRoundData()` across the codebase
2. Check if the returned `updatedAt` is validated against `block.timestamp - STALENESS_THRESHOLD`
3. Check if `answeredInRound >= roundId` is validated to ensure the round is complete
4. Check if `answer > 0` is validated to guard against zero/negative prices
5. For L2 deployments, check if the Chainlink Sequencer Uptime Feed is consulted before using any price data
6. Verify that different feeds may have different heartbeats (e.g., ETH/USD = 1 hour, less liquid pairs = 24 hours) and the staleness check accounts for this

*False Positives:*
- When the protocol only uses oracle prices for non-critical display purposes with no financial impact
- When a secondary validation layer (e.g., deviation checks between two oracles) mitigates the stale data risk
- When the staleness threshold is appropriately set per-feed based on the Chainlink heartbeat interval

## State Inconsistency on Withdrawal (11 findings, mixed)

*Detection Heuristics:*
1. Compare internal accounting variables (totalLend, totalDeposit, shares) against actual token balances at every state transition
2. Check if withdrawal functions account for vault fees by comparing expected vs actual received amounts
3. Verify that liquidation functions update ALL related accounting variables, not just the position record
4. Check if yield/interest accrual is reflected in withdrawable amounts
5. Look for withdrawal functions that use `shareAmount` directly as `tokenAmount` without conversion through current exchange rate
6. Trace all state transitions that change actual balances (deposit, withdraw, liquidate, fee collection) and verify corresponding accounting updates

*False Positives:*
- When the vault has zero withdrawal fees and this is enforced/immutable
- When internal accounting intentionally uses conservative estimates (e.g., ignoring yield as safety margin)
- When a separate function exists to claim accrued yield/interest
- When liquidation correctly updates all accounting variables through a shared helper function

## Unsafe ERC20 Token Operations (21 findings, mixed)

*Detection Heuristics:*
1. Search for `IERC20.transfer()` and `IERC20.transferFrom()` calls without `require()` wrapping or SafeERC20 usage
2. Check for `.transfer()` or `.send()` used for ETH transfers (limited to 2300 gas)
3. Look for `approve()` calls without first setting allowance to 0 (required by USDT-like tokens)
4. Verify that the protocol uses OpenZeppelin's `SafeERC20` library consistently across all token interactions
5. Check for raw `token.call(abi.encodeWithSelector(...))` without return value decoding

*False Positives:*
- When the specific token is known to follow standard ERC20 behavior and always returns true
- When the protocol is designed to only work with a specific, vetted token (e.g., WETH, DAI)
- When SafeERC20 is imported and used consistently throughout the codebase
- When `.transfer()` for ETH is only used with EOA recipients that are guaranteed not to be contracts
