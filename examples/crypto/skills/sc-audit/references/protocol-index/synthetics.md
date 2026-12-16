# synthetics

Detection heuristics and false positives per bug category, from audit findings on synthetics protocols. See README.md for the source.

## Bypassing Access Restrictions and Rate Limits (24 findings, mixed)

*Detection Heuristics:*
1. Check if per-address limits can be bypassed by using multiple addresses (Sybil attack)
2. Verify that token transfers reset or transfer the associated restrictions/cooldowns
3. Look for alternative code paths (liquidation, emergency functions) that bypass normal invariants
4. Check if time-based restrictions (cooldowns, vesting) survive token transfers
5. Identify rate limits that do not account for batch operations or multi-call patterns
6. Verify that allowlists/blocklists cannot be circumvented through proxy contracts or delegatecall

*False Positives:*
- When the rate limit is per-protocol (global) rather than per-address
- When the bypass requires coordination of multiple addresses with independent collateral
- When the alternative path has its own equivalent restrictions
- When the restriction is primarily for UX/anti-spam rather than security-critical

## Access Control and Privilege Escalation (38 findings, mixed)

*Detection Heuristics:*
1. Identify all `external` / `public` functions that modify balances, ownership, or critical parameters
2. Check for missing `onlyOwner`, `onlyRole`, or equivalent access control modifiers on sensitive functions
3. Look for functions where `msg.sender` is not validated against the asset owner or approved operator
4. Assess owner/admin powers: can they directly drain funds, change oracle addresses, or add arbitrary contracts?
5. Check if approval/allowance is validated before transfers on behalf of other users
6. Review whether timelocks or multi-sig requirements exist for critical admin operations

*False Positives:*
- When the admin is a DAO-controlled timelock with sufficient delay and the risk is documented
- When the function is intentionally permissionless by design (e.g., public liquidation calls)
- When access control is enforced at a higher level (router or proxy) rather than the implementation contract
- When the function only reads state or emits events without modifying balances

## Auction Mechanism Flaws (20 findings, mixed)

*Detection Heuristics:*
1. Check if auction settlement triggers new auction creation in the same tx with try-catch error handling
2. Verify that auction price decay formulas cannot produce prices below break-even or insolvency threshold
3. Look for first-depositor advantages in AMM-style auctions or liquidity bootstrapping
4. Check if auction timing parameters can be manipulated through external state changes
5. Verify that auction reserve mechanisms properly account for all accumulated debt/fees
6. Identify if batch operations during auction periods can circumvent auction rules

*False Positives:*
- When the auction has fallback mechanisms (admin can restart, insurance fund covers bad debt)
- When the gas manipulation attack cost exceeds the value of pausing the auction
- When the first-depositor concern is mitigated by a bootstrapping phase with restricted access
- When price decay is designed to intentionally reach zero (Dutch auction to completion)

## Denial of Service and Griefing (127 findings, mixed)

*Detection Heuristics:*
1. Identify loops over arrays or counters that grow without bound over the contract lifetime
2. Check for `try/catch` blocks where the `catch` branch performs state changes (pause, revert mode)
3. Look for batch operations where a single item failure reverts the entire batch
4. Search for functions where an attacker can send dust amounts to trigger revert conditions
5. Identify external call dependencies where a third-party contract can block protocol operations
6. Check if NFT or token deposits/withdrawals can be griefed by depositing then refunding

*False Positives:*
- When the array has a hard cap that keeps gas usage within block limits
- When the protocol has admin functions to skip or remove problematic entries
- When the DoS is temporary and self-resolving (e.g., oracle resumes after downtime)
- When the gas cost of the attack exceeds the value that can be extracted or the damage caused

## First Depositor Vault Share Manipulation (23 findings, mixed)

*Detection Heuristics:*
1. Check if the vault has a minimum deposit amount or dead shares minted to `address(0)` / `address(1)` on initialization
2. Verify that `convertToShares` handles the `totalSupply == 0` case safely with a minimum share ratio
3. Look for ERC-4626 vaults where `previewDeposit` rounds down (allowing zero-share deposits)
4. Check if `previewWithdraw` / `previewRedeem` rounds up as required by ERC-4626 spec
5. Identify if tokens can be donated directly to the vault contract to inflate `totalAssets()` without minting shares
6. Search for vault initialization sequences that do not lock minimum liquidity

*False Positives:*
- When the vault mints dead shares or requires a minimum initial deposit that makes the attack economically infeasible
- When the vault uses virtual shares/assets offsets (e.g., OpenZeppelin ERC-4626 with `_decimalsOffset()`)
- When direct token donations to the vault are not reflected in `totalAssets()` (e.g., assets tracked via internal accounting)
- When the vault only accepts deposits from a trusted source (e.g., a router contract)

## Frontrunning and MEV Exploitation (25 findings, mixed)

*Detection Heuristics:*
1. Identify two-step operations where approval/setup and execution are in separate transactions
2. Check if reward claims, yield harvests, or fee collections can be frontrun before token transfers
3. Look for deployment/initialization sequences where access controls are set after contract creation
4. Search for liquidation functions where the liquidation parameters are visible in the mempool
5. Check if price-sensitive operations lack commit-reveal schemes or private mempools
6. Verify that parameter changes (fees, prices, oracles) cannot be sandwiched for profit

*False Positives:*
- When the operation uses a commit-reveal scheme or is submitted through a private mempool (Flashbots)
- When the frontrunning opportunity is smaller than the gas cost of the attack
- When the protocol operates on an L2 with a sequencer that prevents traditional frontrunning
- When the two-step process has a timelock or authentication that prevents unauthorized interception

## Governance and Voting Manipulation (68 findings, mixed)

*Detection Heuristics:*
1. Check if `quorum()` or `proposalThreshold()` uses current `totalSupply()` instead of a snapshot
2. Verify that voting power snapshots are taken at `proposal.timeCreated` and not at vote time
3. Look for delegation functions where self-delegation can double-count voting power
4. Check if multiple state changes in the same block create conflicting checkpoints
5. Identify if flash loans or batch minting can be used to temporarily inflate voting power
6. Verify existence of a vetoer role or timelock for critical governance actions
7. Check for duplicate proposal IDs in slate mechanisms that could inflate vote counts

*False Positives:*
- When the protocol uses a snapshot-based voting system (ERC20Votes) with proper checkpoint accounting
- When there is a mandatory voting delay that prevents same-block proposal creation and voting
- When a vetoer or guardian role can block malicious proposals
- When the governance token is non-transferable or has transfer restrictions during voting periods

## Incorrect Math and Accounting Errors (68 findings, mixed)

*Detection Heuristics:*
1. Compare hardcoded time constants against their documented meaning (days vs weeks, seconds vs blocks)
2. Verify that every path that increases a counter/supply has a corresponding decrease path
3. Check for view functions that compute values differently from the state-mutating equivalents
4. Look for interest or reward calculations that produce different results based on update frequency
5. Trace all balance/debt/supply modifications and verify they remain in sync
6. Check for missing accounting updates in edge-case paths (burns, liquidations, migrations)

*False Positives:*
- When the discrepancy is bounded to dust amounts that cannot be exploited
- When the accounting simplification is documented and the error is within acceptable tolerance
- When the view function is intentionally an approximation (e.g., for UI display)
- When the time constant difference is in the safe direction (overestimating lockup duration)

## Initialization and Upgrade Vulnerabilities (70 findings, mixed)

*Detection Heuristics:*
1. Check if `initialize()` functions have the `initializer` modifier from OpenZeppelin
2. Verify that implementation contracts call `_disableInitializers()` in their constructor
3. Look for UUPS proxies where `_authorizeUpgrade` is not properly restricted
4. Check if upgradeable contracts properly initialize all inherited contracts (Ownable, AccessControl, etc.)
5. Verify that clone/proxy implementations cannot be replaced via metamorphic contracts (CREATE2 + selfdestruct)
6. Check for `initializer` vs `reinitializer` usage when upgrading existing proxies
7. Identify try-catch blocks that only catch specific error types, missing others

*False Positives:*
- When the implementation contract has no storage that matters if initialized by an attacker
- When the proxy admin is a well-configured timelock with proper access controls
- When `_disableInitializers()` is called in the implementation constructor
- When the contract is not upgradeable and uses a standard constructor

## Insufficient Input Validation (31 findings, mixed)

*Detection Heuristics:*
1. Check all `external`/`public` functions for parameter validation (zero checks, range checks, bounds)
2. Verify that admin setter functions validate new values against safe ranges
3. Look for cross-reference parameters (IDs, addresses) that are used without verifying they match expected state
4. Check for array/mapping access with user-supplied indices without bounds checking
5. Identify percentage or proportion parameters that are not capped at 100% or their expected maximum
6. Verify that initialization functions validate all parameters (non-zero addresses, reasonable durations)

*False Positives:*
- When the admin is a trusted multisig/timelock and the parameter range is documented
- When the validation is performed at a higher layer (router or factory)
- When out-of-range values cause a revert downstream before any state change
- When the function is internal/private and only called with pre-validated inputs

## Liquidation Mechanism Flaws (41 findings, mixed)

*Detection Heuristics:*
1. Verify that liquidation always improves the health factor of the position being liquidated
2. Check if extreme price movements (99%+ drop) cause liquidation math to overflow or revert
3. Look for liquidation surcharges or bonuses that can exceed the available collateral
4. Verify that partial liquidations do not leave the position in a worse state
5. Check if borrowers can frontrun liquidations by adding minimal collateral
6. Ensure bad debt is properly socialized and does not block future liquidations

*False Positives:*
- When the protocol has a separate bad debt mechanism (insurance fund, socialized losses) that handles edge cases
- When price oracles have built-in circuit breakers that prevent extreme price movements from reaching liquidation logic
- When liquidation is all-or-nothing and cannot leave partial bad debt
- When the frontrunning protection is intentional (allowing users to self-heal positions)

## Locked and Stuck Funds (181 findings, mixed)

*Detection Heuristics:*
1. Check all fund inflow paths and verify that every deposited token/ETH has a corresponding withdrawal path
2. Identify state transitions that could permanently block withdrawals (pause without unpause, expired claims)
3. Look for external dependencies (adapters, plugins, oracles) whose failure blocks user fund access
4. Check for ERC20 tokens with pause/blacklist functionality used as collateral
5. Verify that refund mechanisms work correctly when operations partially fail
6. Identify NFT or position tokens that can become non-withdrawable due to state requirements
7. Check for ETH sent via `selfdestruct` or direct transfer that cannot be recovered

*False Positives:*
- When there is an emergency withdrawal function that bypasses normal logic
- When the lock period is intentional and documented (e.g., vesting, time-locks)
- When admin has the ability to recover stuck funds or migrate to a new contract
- When the stuck amount is dust (< gas cost to recover)

## Missing Slippage and Deadline Protection (9 findings, mixed)

*Detection Heuristics:*
1. Search for swap calls where `amountOutMin` is hardcoded to `0` or not parameterized
2. Check for `deadline` parameters set to `block.timestamp` (always passes, provides no protection)
3. Look for liquidity operations (add/remove) without minimum amount checks
4. Identify compounding or rebalancing functions that perform swaps internally without slippage guards
5. Check if user-facing functions expose slippage parameters that are actually enforced
6. Look for `findMarket` or routing functions that ignore minimum output constraints

*False Positives:*
- When the operation is executed atomically through a private mempool (Flashbots) with guaranteed execution
- When the protocol operates on a token pair with extremely deep liquidity where slippage is negligible
- When slippage protection is implemented at a higher layer (e.g., the calling router contract)
- When the function is only callable by a trusted keeper with off-chain slippage checks

## Missing State Updates (21 findings, mixed)

*Detection Heuristics:*
1. Search for `memory` keyword on storage struct reads where the struct is modified but not written back
2. Check `delete` operations to verify all associated mappings and nested data are also cleared
3. Identify state variables that should be updated when related state changes (price on supply change, rewards on stake change)
4. Look for functions that update `lscales` or similar tracking variables without updating the parent storage
5. Verify that all state transitions (stake/unstake, deposit/withdraw) have symmetric state updates
6. Check if view functions return stale data because the underlying state was not synced

*False Positives:*
- When the memory copy is intentional for gas optimization and the changes are not meant to be persisted
- When the stale state is read-only and does not affect financial calculations
- When the cleanup of nested data is handled lazily (on next access) rather than eagerly
- When the state inconsistency is bounded and self-correcting on the next update

## Oracle and Price Feed Manipulation (46 findings, mixed)

*Detection Heuristics:*
1. Check all `latestRoundData()` call sites for missing validation of `updatedAt`, `answeredInRound >= roundId`, and `price > 0`
2. Identify usage of deprecated `latestAnswer()` which provides no staleness metadata
3. Compare configured `maxLatency` / `HEARTBEAT_TIME` against actual oracle heartbeat intervals (e.g., 3600s vs 86400s on mainnet)
4. Look for LP token pricing that reads spot balances from the pool rather than using a manipulation-resistant oracle
5. Check if the protocol handles oracle sequencer downtime on L2 chains (Arbitrum, Optimism)
6. Verify that price feeds with different decimal precision are normalized correctly

*False Positives:*
- When the protocol has an explicit fallback oracle mechanism that handles staleness gracefully
- When the oracle data is only used for non-critical display purposes, not for financial decisions
- When the protocol deliberately accepts price lag for a specific use case (e.g., dampened oracle for liquidation protection)
- When a TWAP oracle has a sufficiently long window that makes manipulation prohibitively expensive

## Reentrancy Vulnerabilities (14 findings, mixed)

*Detection Heuristics:*
1. Identify functions that make external calls (transfers, low-level calls, interface calls) before updating storage state
2. Check for ERC-777 token interactions in any deposit/withdraw/transfer logic
3. Look for `_mint` / `_safeMint` / `safeTransferFrom` calls that trigger receiver callbacks before state finalization
4. Verify that view functions used by other protocols cannot return inconsistent state during a callback (read-only reentrancy)
5. Scan for missing `nonReentrant` modifiers on functions that perform external calls and state changes
6. Check cross-contract interactions where Contract A calls Contract B, which calls back into Contract A with stale state

*False Positives:*
- When the external call target is a trusted, immutable contract with no callback mechanism
- When the function is protected by `nonReentrant` or equivalent mutex
- When all state updates are completed before any external calls (proper checks-effects-interactions)
- When the reentering function path cannot affect the original call state (no shared storage)

## Reward Distribution and Staking Flaws (66 findings, mixed)

*Detection Heuristics:*
1. Check `rewardPerToken()` behavior when `totalSupply == 0` -- rewards should be paused or accumulated
2. Look for epoch/period boundary calculations with potential off-by-one errors (inclusive vs exclusive)
3. Verify that reward multipliers cannot be gamed by resetting timestamps through re-borrow or re-stake
4. Check if rewards can be claimed from future epochs that have not yet been finalized
5. Look for situations where re-staking or withdrawing/re-depositing resets reward timers
6. Verify that yield distribution accounts for all depositors proportionally, including late entrants

*False Positives:*
- When the protocol intentionally burns unclaimed rewards as part of its tokenomics
- When the "lost" rewards are redistributed in the next period automatically
- When the multiplier gaming requires locking capital that exceeds the reward benefit
- When epoch boundary differences result in negligible reward discrepancies

## Rounding and Precision Loss (37 findings, mixed)

*Detection Heuristics:*
1. Search for division operations followed by multiplication in the same computation path
2. Check if `mulDiv` vs `mulDivUp` rounding direction is consistent across paired functions (deposit/withdraw, mint/redeem)
3. Look for intermediate calculations that could round down to zero for small but valid inputs
4. Verify that fee calculations cannot be gamed by making many small transactions that each round fees to zero
5. Identify mismatched precision between price feeds (8 decimals) and token amounts (18 decimals)
6. Check ERC-4626 compliance: `previewDeposit` should round down, `previewWithdraw` should round up

*False Positives:*
- When the precision loss is smaller than the minimum token unit (1 wei) and accumulation is bounded
- When the protocol explicitly documents accepting precision loss up to a known bound
- When the rounding always favors the protocol (never the user), which is the safe default
- When inputs are constrained to ranges where precision loss is negligible (e.g., minimum deposit amounts)

## Token Decimal Assumptions (15 findings, mixed)

*Detection Heuristics:*
1. Search for hardcoded `1e18`, `10**18`, or `WAD` in arithmetic involving external token amounts
2. Check if `decimals()` is called and used for normalization in price/value calculations
3. Verify that Chainlink price feed decimals (typically 8) are handled correctly alongside token decimals
4. Look for fixed thresholds or minimum amounts that do not scale with token decimals
5. Identify LP token pricing that assumes both underlying tokens have the same decimal precision
6. Check if the protocol has been tested with USDC (6), WBTC (8), and non-standard decimal tokens

*False Positives:*
- When the protocol explicitly only supports 18-decimal tokens and enforces this in token registration
- When the decimal normalization is handled at a different layer (oracle wrapper, adapter)
- When the token whitelist only includes tokens with matching decimals
- When the hardcoded value is correct for the specific token pair being used

## Unchecked External Calls and Untrusted Contracts (12 findings, mixed)

*Detection Heuristics:*
1. Search for external calls where the return value is not checked or stored
2. Identify `delegatecall` to addresses that are not hardcoded or verified against a whitelist
3. Look for loops that call external contracts where a single failure blocks the entire operation
4. Check if adapter/plugin/oracle addresses can be changed to arbitrary values by admin
5. Verify that removed adapters have their approvals revoked
6. Look for uncached `decimals()` calls on untrusted ERC20 tokens (can return arbitrary values)

*False Positives:*
- When the external contract is immutable, audited, and its address is hardcoded
- When failure of the external call is the intended behavior (e.g., optional callback)
- When the admin is a timelock with sufficient delay for monitoring
- When the delegatecall target is restricted to a verified implementation registry

## Unsafe ERC20 Token Handling (54 findings, mixed)

*Detection Heuristics:*
1. Search for `transfer()` and `transferFrom()` calls on ERC20 tokens without checking the return value
2. Identify tokens listed as supported that are known to return `false` on failure (USDT, BNB, OMG)
3. Check if `amount` parameters are used directly for accounting after transfers without measuring actual balance change
4. Look for `.send()` or `.transfer()` for ETH sends instead of `.call{value: amount}("")`
5. Identify ERC-777 tokens in the protocol that could trigger `tokensReceived` hooks
6. Check for `approve()` calls on tokens that require setting allowance to zero first (USDT)

*False Positives:*
- When the protocol only supports a specific token known to revert on failure (e.g., DAI, WETH)
- When `safeTransfer` from OpenZeppelin or Solmate is already used consistently
- When the token whitelist explicitly excludes fee-on-transfer and rebasing tokens
- When the ETH recipient is always an EOA or a known contract that does not exceed gas limits

## Unsafe Type Casting and Integer Overflow (19 findings, mixed)

*Detection Heuristics:*
1. Search for explicit type casts to smaller types: `uint16(x)`, `uint96(x)`, `uint128(x)`, `int128(x)`
2. Check if `unchecked` blocks contain arithmetic that could overflow with adversarial inputs
3. Look for sentinel values like `type(uint256).max` that could cause unexpected behavior when cast
4. Verify that timestamp values stored in smaller types (uint32, uint40, uint48) will not overflow in realistic timeframes
5. Check for implicit truncation when assigning larger types to smaller storage variables
6. Identify `SafeCast` usage and verify it is applied consistently wherever downcasting occurs

*False Positives:*
- When the input is already validated to be within the target type range before casting
- When OpenZeppelin `SafeCast` is used which reverts on overflow
- When the `unchecked` block only contains operations that are mathematically proven safe
- When the timestamp/amount range is naturally bounded by other protocol constraints
