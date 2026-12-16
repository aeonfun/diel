# yield-aggregator

Detection heuristics and false positives per bug category, from audit findings on yield-aggregator protocols. See README.md for the source.

## Denial of Service and Gas Griefing (48 findings, medium)

*Detection Heuristics:*
1. Look for loops that iterate over arrays without a bounded maximum size
2. Check if external calls can cause reverts within loops, blocking the entire operation
3. Identify functions that rely on exact balance comparisons (vulnerable to dust attacks)
4. Look for critical operations that could be blocked by a malicious actor
5. Check for gas-intensive operations that grow with the number of users or positions

*False Positives:*
- When the array size is bounded by a reasonable constant (e.g., max 50 validators)
- When batch operations use try-catch to skip failing items
- When the protocol has escape hatches for stuck operations
- When only trusted parties can add elements to the iterated array

## ETH Handling and Refund Issues (45 findings, medium)

*Detection Heuristics:*
1. Search for .transfer() and .send() calls for ETH transfers
2. Look for payable functions that do not refund excess msg.value
3. Check WETH wrapping/unwrapping for correct amount handling
4. Verify that contracts with receive/fallback functions handle unexpected ETH
5. Look for swapExactETHForTokens where actual ETH used may differ from msg.value

*False Positives:*
- When the recipient is known to be an EOA (no fallback logic)
- When the exact msg.value is always consumed (e.g., exact input swaps)
- When excess ETH is intentionally kept as protocol revenue
- When the contract only uses WETH and never handles raw ETH

## First Depositor / Share Inflation Attack (21 findings, high)

*Detection Heuristics:*
1. Check if the vault/pool has a shares-based accounting model (totalSupply / totalAssets)
2. Verify whether the first deposit has a minimum amount or dead shares mechanism
3. Look for donation vectors: can tokens be transferred directly to the vault without minting shares?
4. Confirm that share calculation rounds down for the depositor (favoring attacker)
5. Check if totalSupply == 0 branch is handled separately with protective measures

*False Positives:*
- When the protocol enforces a minimum initial deposit large enough to make the attack economically infeasible
- When the protocol mints "dead shares" (e.g., 1000 shares to address(0)) on the first deposit
- When the vault uses virtual shares/assets offsets (e.g., OpenZeppelin ERC4626 with _decimalsOffset)
- When direct token transfers to the vault do not affect the share price (assets tracked separately)

## Frontrunning and Sandwich Attacks (52 findings, medium)

*Detection Heuristics:*
1. Identify functions whose outcome depends on state that can change between submission and execution
2. Look for oracle update functions that could be front-run for profit
3. Check for permit-based functions that could be griefed by front-running the permit call
4. Verify if governance proposals can be front-run and canceled by attackers
5. Look for deposit/withdrawal functions without commit-reveal or time-lock mechanisms

*False Positives:*
- When the protocol uses Flashbots or a private mempool for transaction submission
- When slippage protection is properly implemented (already covered by that category)
- When the function is access-controlled and only callable by trusted parties
- When commit-reveal or time-lock mechanisms prevent front-running

## Liquidation Logic Flaws (57 findings, medium)

*Detection Heuristics:*
1. Check if liquidation depends on external pool liquidity that could be exhausted
2. Verify that borrow indexes and interest are accrued before liquidation checks
3. Look for discrepancies between protocol liquidation logic and underlying lending protocol
4. Check if deprecated or LTV=0 assets are still counted as collateral
5. Verify that liquidation can proceed even when some protocol functions are paused

*False Positives:*
- When the protocol has alternative liquidation paths (e.g., direct P2P liquidation)
- When the underlying pool always maintains minimum liquidity guarantees
- When governance can manually trigger index updates before liquidation campaigns
- When health factor calculations are identical to the underlying protocol

## Missing Input Validation (67 findings, medium)

*Detection Heuristics:*
1. Look for setter functions that accept address parameters without zero-address checks
2. Check constructor/initializer for validation of all parameters
3. Verify that fee/percentage parameters have upper bounds
4. Look for array operations that do not check for duplicates when uniqueness is required
5. Check if critical address parameters can be set to the contract itself

*False Positives:*
- When address(0) is a valid sentinel value by design
- When the function is only callable by a trusted multisig with off-chain checks
- When bounds are enforced elsewhere in the call chain
- When duplicates are handled gracefully downstream

## Missing Slippage Protection (48 findings, medium)

*Detection Heuristics:*
1. Look for swap calls with minAmountOut set to 0 or not validated against user expectations
2. Check liquidity provision calls for minLP / minShares parameters
3. Verify that deadline parameters are user-supplied, not just block.timestamp
4. Look for rebalancing or settlement functions that execute swaps without slippage bounds
5. Check if caller-specified slippage could be exploited (e.g., attacker sets minOut = 0)

*False Positives:*
- When the function is only callable by a trusted keeper with appropriate off-chain slippage calculation
- When the swap is executed within an atomic flash loan with guaranteed arbitrage
- When the protocol uses a private mempool or commit-reveal scheme
- When the traded amounts are small enough that slippage impact is negligible

## Oracle and Price Manipulation (66 findings, medium)

*Detection Heuristics:*
1. Identify all oracle calls (latestRoundData, getReserves, get_virtual_price, consult)
2. Check for staleness validation: is updatedAt compared against a maximum age?
3. Verify the oracle returns complete rounds (answeredInRound >= roundId)
4. Look for spot price usage without TWAP protection in AMM-based pricing
5. Check if flash loan manipulation could move the price within a single transaction
6. Verify TWAP intervals are appropriate for the liquidity depth of each pair

*False Positives:*
- When Chainlink feeds are used with proper staleness checks and heartbeat validation
- When TWAP windows are sufficiently large relative to the pool liquidity
- When the protocol has circuit breakers or deviation bounds on price changes
- When read-only reentrancy checks are in place for Curve/Balancer virtual prices

## Overflow, Underflow, and Math Errors (58 findings, medium)

*Detection Heuristics:*
1. Look for FullMath or similar libraries migrated from Solidity <0.8 to >=0.8
2. Check for unchecked blocks that may hide legitimate overflow errors
3. Identify int256 to uint256 casts without negative value checks
4. Verify mathematical bounds checks (exp, pow, etc.) are tight enough to prevent overflow
5. Look for subtraction operations that could underflow with changed state ordering

*False Positives:*
- When unchecked blocks are intentionally used for gas optimization with proven bounds
- When the protocol exclusively uses SafeMath or Solidity 0.8+ default checked arithmetic
- When type casts are preceded by explicit range validation
- When the mathematical function has been formally verified within its input bounds

## Reentrancy via Callback Tokens (51 findings, high)

*Detection Heuristics:*
1. Identify all external token transfer calls (transfer, transferFrom, safeTransfer)
2. Check if any state-modifying operations occur AFTER these external calls
3. Determine if the token could be ERC777, ERC721, ERC1155, or any token with callbacks
4. Look for read-only reentrancy vectors: price queries during Curve/Balancer pool operations
5. Check if a reentrancy guard (nonReentrant modifier) is applied to the function

*False Positives:*
- When the protocol explicitly only supports standard ERC20 tokens without callbacks
- When a ReentrancyGuard or mutex is correctly applied to all entry points
- When state updates happen before all external calls (proper CEI pattern)
- When the token whitelist excludes all callback-capable tokens

## Replay and Signature Vulnerabilities (15 findings, medium)

*Detection Heuristics:*
1. Check if EIP-712 domain separator includes chainId and verifyingContract
2. Verify that ecrecover return value is checked against address(0)
3. Look for nonce management: is each signature single-use?
4. Check if domain separator is cached and not recomputed after chain forks
5. Verify that signed data includes all relevant parameters (deadline, nonce, contract address)

*False Positives:*
- When the protocol uses OpenZeppelin EIP-712 with proper domain separator handling
- When nonces are properly incremented and validated
- When the protocol is deployed on a single chain with no fork risk
- When ECDSA.recover from OpenZeppelin is used (automatically validates)

## Reward Accounting and Distribution Manipulation (109 findings, medium)

*Detection Heuristics:*
1. Check if reward weight can be inflated via flash loans or spot price manipulation
2. Look for reward token separation issues (protocol reserves mixed with user rewards)
3. Verify that reward accounting is updated on every balance change (transfer, mint, burn)
4. Check if just-in-time deposits can capture rewards without fair time-weighted participation
5. Look for initial period reward loss when no stakers exist

*False Positives:*
- When rewards are distributed based on time-weighted average balances (TWAB)
- When the reward token is distinct from all protocol tokens
- When flash loan protection exists (e.g., snapshot-based accounting)
- When deposit/withdrawal has a lock period that prevents gaming

## Rounding and Precision Loss (46 findings, medium)

*Detection Heuristics:*
1. Look for division operations in share calculations, fee computations, or reward distributions
2. Check if low-decimal tokens (USDC, WBTC, GUSD) could cause significant rounding
3. Verify rounding direction: deposits should round down (fewer shares), withdrawals should round up (more assets)
4. Look for iterative division that accumulates precision loss (e.g., reward distribution loops)
5. Check if an attacker can exploit rounding to extract value via repeated small transactions

*False Positives:*
- When the amounts involved are large enough that rounding errors are economically insignificant
- When the protocol explicitly only supports 18-decimal tokens
- When rounding is consistently in the protocol's favor (round down shares on deposit, round up on withdraw)
- When dust amounts are tracked and redistributed periodically

## Stale or Cached State Desynchronization (26 findings, mixed)

*Detection Heuristics:*
1. Look for cached values from external protocols (borrowIndex, exchangeRate, totalAssets)
2. Check if these values are refreshed before use in calculations
3. Identify state transition functions that advance timestamps without settling prior state
4. Verify that rebasing tokens balances are read fresh rather than cached
5. Check for accrueInterest() or similar calls before liquidation/withdrawal checks

*False Positives:*
- When the cached value is intentionally used as a snapshot for a specific purpose
- When the external system guarantees the value cannot change between updates
- When the protocol explicitly calls accrueInterest before every operation
- When the deviation between cached and live values is bounded and acceptable

## Unsafe ERC20 Token Handling (59 findings, medium)

*Detection Heuristics:*
1. Search for raw transfer/transferFrom/approve calls without SafeERC20 wrappers
2. Check if fee-on-transfer tokens are supported by comparing pre/post balances
3. Look for approve calls that do not first reset allowance to zero (USDT pattern)
4. Verify that Solmate SafeTransferLib usage includes token contract existence checks
5. Check for rebasing token support by verifying balance tracking approach

*False Positives:*
- When the protocol explicitly restricts to a known set of standard ERC20 tokens
- When SafeERC20 from OpenZeppelin is consistently used throughout the codebase
- When fee-on-transfer tokens are explicitly excluded in documentation and enforced on-chain
- When the token address is validated to have code before transfers

## Upgradeable Contract Storage Gaps (8 findings, medium)

*Detection Heuristics:*
1. Check if upgradeable base contracts include uint256[N] private __gap storage arrays
2. Verify the inheritance chain does not include non-upgradeable contracts with constructors
3. Ensure Initializable is used instead of constructors for state initialization
4. Check if OwnableUpgradeable is used instead of Ownable in proxy contexts
5. Verify that adding variables to base contracts will not shift storage layout of children

*False Positives:*
- When the contract is not intended to be used behind a proxy
- When EIP-7201 namespaced storage is used instead of sequential slots
- When the protocol has no plans to upgrade base contracts with new storage
- When Diamond/EIP-2535 pattern is used with explicit storage positions
