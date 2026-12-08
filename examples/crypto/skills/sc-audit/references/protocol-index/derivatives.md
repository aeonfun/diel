# derivatives

Detection heuristics and false positives per bug category, from audit findings on derivatives protocols. See README.md for the source.

## Cross-Chain Messaging Failures (6 findings, medium)

*Detection Heuristics:*
1. Check if LayerZero `_send` calls validate the `_toAddress` length to prevent oversized payloads that cause destination out-of-gas
2. Look for cross-chain NFT bridges where burn-on-source and mint-on-destination are not atomically guaranteed -- verify retry/recovery mechanisms exist
3. Check if cross-chain operations assume address symmetry (`msg.sender` is the same on both chains) -- this breaks with account abstraction and multisigs
4. Verify that amount parameters account for LayerZero OFT dust removal before applying minimum amount checks
5. Check if access control restrictions (whitelists, blacklists, staking limits) are enforced on BOTH the direct deposit path AND the cross-chain deposit path
6. Verify that failed cross-chain messages have a recovery mechanism (retry, manual claim) rather than permanent blocking

*False Positives:*
- When the protocol only operates on a single chain and cross-chain messaging is not used
- When address symmetry is guaranteed because the protocol only supports EOAs on EVM chains
- When dust amounts are economically negligible and failed operations can be trivially retried
- When the cross-chain messaging layer provides non-blocking delivery guarantees

## ERC-4626 Vault Integration Issues (8 findings, medium)

*Detection Heuristics:*
1. Search for `previewRedeem` or `previewDeposit` calls used to determine withdrawal/deposit amounts -- these do not account for vault limits per the ERC-4626 specification
2. Verify that `maxWithdraw`, `maxDeposit`, `maxMint`, and `maxRedeem` are checked before performing the actual operation
3. Look for multi-vault withdrawal loops that only withdraw from a vault if it can satisfy the entire amount, missing the opportunity to aggregate partial withdrawals
4. Check ERC-4626 wrapper functions for slippage parameter application order -- slippage should be checked against the user's original request, not a capped intermediate value
5. Verify that vault access controls (whitelists, blacklists) cannot be bypassed through intermediary wrapper contracts
6. Check rounding direction in preview functions: `previewWithdraw` should round UP (more shares burned per asset), `previewDeposit` should round UP (more assets per share)

*False Positives:*
- When the protocol only integrates with a single vault that is guaranteed never to be paused
- When preview functions are used only for off-chain estimation and not for on-chain accounting decisions
- When wrapper contracts intentionally allow wider access as a design decision documented in the protocol
- When rounding differences are bounded to 1 wei per operation and are economically insignificant

## Fee-on-Transfer Token Incompatibility (8 findings, medium)

*Detection Heuristics:*
1. Search for `transferFrom()` calls where the `amount` parameter is directly used in subsequent accounting without measuring the actual balance change
2. Identify any `deposit`, `supply`, `commit`, or `stake` function that credits `amount` to user state after a `transferFrom`
3. Check if the protocol documentation or token whitelist includes tokens with known fee-on-transfer mechanics (USDT, PAXG, STA, etc.)
4. Look for swap functions where the DEX return value is used for debt accounting without verifying actual token receipt
5. Check if `uncommit` or `withdraw` functions return the full originally deposited amount rather than the actually-received amount

*False Positives:*
- When the protocol explicitly restricts to a fixed set of tokens known to not have transfer fees
- When the protocol documentation states fee-on-transfer tokens are not supported and the token whitelist enforces this
- When balance-before/balance-after patterns are already used internally
- When the fee mechanism on the specific token (e.g., USDC) is dormant and governance has committed to not enabling it

## First Depositor Share Inflation Attack (7 findings, mixed)

*Detection Heuristics:*
1. Check if the vault has a minimum initial deposit or dead share mechanism to prevent share price manipulation
2. Look for `totalSupply == 0` branches in deposit/mint functions that do not enforce minimum share amounts
3. Verify that direct token transfers to the vault contract cannot inflate `totalAssets()` without minting shares
4. Check if virtual/dead shares in lending protocols accrue interest or claim a share of yield
5. Look for ERC-4626 vaults without `_decimalsOffset()` or initial dead share protection
6. Verify that share price calculations handle the edge case where `totalAssets >> totalSupply` (inflated share price)

*False Positives:*
- When the vault is initialized with a protected first deposit by the protocol deployer
- When a minimum deposit amount makes the attack economically infeasible (cost of donation exceeds profit)
- When the vault uses OpenZeppelin's ERC-4626 with `_decimalsOffset` providing virtual share protection
- When share pricing uses a separate oracle rather than `totalAssets / totalSupply`

## Funding Rate Manipulation (11 findings, mixed)

*Detection Heuristics:*
1. Check if market price used for funding rate is derived from a single trade or a small sample -- this enables wash trading manipulation
2. Verify cumulative funding rate index calculations use the previous index value (n-1), not the current one (n)
3. Look for unbounded growth in insurance or funding rate calculations without caps or dampening
4. Check if funding settlement must be atomic across all markets -- this creates gas limit DOS with growing market count
5. Verify that funding rate formulas correctly account for both long and short position sizes
6. Check if validators/keepers can selectively match or delay orders to profit from funding rate movements

*False Positives:*
- When market prices are sourced from external oracles rather than internal trades, making wash trading irrelevant
- When funding rate caps are enforced at a higher protocol level
- When markets are settled independently and the atomic settlement pattern is not used
- When the protocol has a small, fixed number of markets that will never approach gas limits

## Incorrect Fee and Reward Accounting (19 findings, medium)

*Detection Heuristics:*
1. Identify fee calculation branches that apply the same fee percentage across different order types (market, limit, liquidation, TP, SL) -- each should typically have a distinct fee
2. Check if fees are calculated on the pre-fee or post-fee position size -- double-counting occurs when fees overlap
3. Look for sign errors in fee application: both long and short sides should pay fees (subtract), not one side gaining
4. Verify that reward token balances are tracked separately from protocol reserve balances when the reward token is also a market token
5. Check keeper reward calculations for decimal scaling mismatches between the computation (18 decimals) and the settlement token
6. Verify epoch-based reward distribution handles gaps (epochs with zero participants) without losing accumulated rewards

*False Positives:*
- When a flat fee is intentionally applied to specific order types as a design choice
- When fee overlap is intentional (e.g., fees are designed to stack)
- When the protocol only supports one token with known decimals, making scaling a non-issue
- When reward and reserve tokens are guaranteed to be different by contract design

## Liquidation Logic Errors (19 findings, medium)

*Detection Heuristics:*
1. Verify liquidation functions have fallback paths when underlying pool withdrawals fail (e.g., seize wrapped tokens instead)
2. Check if health factor calculations use current on-chain index values rather than cached internal indexes
3. Look for off-by-one errors in threshold comparisons (`<` vs `<=`) in close factor determination
4. Verify that assets with LTV=0 or paused/deprecated markets are excluded from collateral calculations
5. Check if liquidation price recalculations after position modifications correctly weight the old and new position components
6. Verify that closable amount calculations handle invalid oracle versions correctly
7. Confirm that liquidation pausing mechanisms cannot permanently block liquidations, leading to protocol insolvency

*False Positives:*
- When the protocol intentionally uses a different liquidation model than the underlying protocol by design
- When stale indexes are bounded to a small time window and the difference is economically negligible
- When the liquidation bot infrastructure independently updates indexes before calling liquidate
- When LTV=0 assets are explicitly filtered in the market creation process

## Missing Slippage Protection (15 findings, medium)

*Detection Heuristics:*
1. Search for AMM swap calls (`exchange`, `exchange_underlying`, `swapExactTokensForTokens`, `exactInputSingle`) and verify the minimum output parameter is not hardcoded to `0`
2. Check if user-facing functions (`deposit`, `withdraw`, `stake`, `unstake`) propagate a caller-supplied `minOut` parameter to internal swap functions
3. Look for missing `deadline` parameters in Uniswap V2/V3 router calls
4. Identify public/external functions that accept an `amountOutMinimum` parameter alongside an `account` parameter -- this pattern allows frontrunners to trigger swaps on behalf of others with zero slippage protection
5. Verify that internal swap wrappers forward slippage parameters rather than discarding them

*False Positives:*
- When swaps occur within a flash loan or atomic transaction where the caller controls all steps and can revert on unfavorable output
- When the protocol uses a private mempool or commit-reveal scheme that prevents frontrunning
- When the swap amount is trivially small relative to pool liquidity, making sandwich attacks unprofitable
- When slippage protection is enforced at a parent contract level that always wraps the vulnerable internal function

## Position and Open Interest Accounting Errors (10 findings, mixed)

*Detection Heuristics:*
1. Check if OI is added using pre-fee or post-fee position sizes -- OI should reflect actual position size after fees
2. Look for position increase validations that pass the full new position size to exposure limit checks instead of just the delta
3. Verify that OI removal uses the same denomination/price as OI addition for consistency
4. In PnL settlement during leverage changes, verify that closing fees are routed to the protocol, not included in the trader's payout
5. Check for operator precedence issues in arithmetic expressions involving position size, leverage, and collateral calculations
6. Verify that `addOi` and `removeOi` are called symmetrically on both position open and close paths

*False Positives:*
- When the protocol intentionally tracks gross OI (including fees) for risk management purposes
- When double-counting is mitigated by a separate exposure check that correctly uses deltas
- When OI tracking is approximate and used only for informational/UI purposes rather than limit enforcement
- When the collateral is a stablecoin whose price does not meaningfully diverge from $1

## Reentrancy via External Calls (13 findings, high)

*Detection Heuristics:*
1. Identify functions that make external calls (`.call`, `.transfer`, `.send`, `safeTransfer`, `safeMint`, `safeTransferFrom`) before updating contract state
2. Check if the function or all related functions in the same contract have the `nonReentrant` modifier
3. Look for cross-function reentrancy: function A makes an external call, and the callback can invoke function B which modifies shared state
4. Check for ERC-721 `_safeMint` usage where token ID counters or position arrays are updated after the mint call
5. Verify that initializer functions use `initializer` modifier that includes reentrancy protection, not a simple `isInitialized` boolean check

*False Positives:*
- When the external call is to a trusted, immutable contract that cannot execute arbitrary code
- When all state changes are completed before any external call (checks-effects-interactions pattern followed)
- When the reentrancy guard covers all possible reentry points including cross-function paths
- When the token being transferred is known to not have callbacks (e.g., standard ERC-20 without hooks)

## Rounding Direction and Precision Loss (13 findings, medium)

*Detection Heuristics:*
1. Identify all division operations in share-to-asset and asset-to-share conversions; verify rounding direction aligns with who benefits (protocol should be favored in ambiguous cases)
2. Search for patterns where division occurs before multiplication -- the expression `(a / b) * c` should typically be `(a * c) / b`
3. Check `mulDiv`, `mulDivUp`, `mulDivDown` usage: deposits should round DOWN shares, withdrawals should round UP assets, liquidation repayment should round UP
4. Look for `uint256(int256Value)` casts where the int256 can be negative
5. Verify that virtual/dead shares in vault implementations do not accrue interest or inflate share prices
6. Check for boundary conditions where small amounts (1 wei) produce 0 shares or vice versa

*False Positives:*
- When rounding errors are bounded to a single wei and the economic impact is negligible relative to gas costs
- When the protocol explicitly documents accepting a specific rounding direction with rationale
- When virtual shares are intentionally designed to absorb rounding dust
- When `mulDiv` with proper rounding direction is already used consistently

## Stale Chainlink Oracle Validation (15 findings, medium)

*Detection Heuristics:*
1. Search for `latestAnswer()` calls -- this is deprecated and lacks round metadata for validation
2. Search for `latestRoundData()` calls and verify that `updatedAt` is checked against a staleness threshold (e.g., `block.timestamp - updatedAt < HEARTBEAT`)
3. Verify that `answeredInRound >= roundId` to ensure the round is complete
4. Check for `minAnswer`/`maxAnswer` circuit breaker validations on the aggregator to detect price floor/ceiling scenarios
5. Verify that `startedAt > 0` to ensure the round has actually started
6. On L2 chains (Arbitrum, Optimism), check for sequencer uptime feed validation -- `block.number` does not increment reliably during sequencer downtime

*False Positives:*
- When a protocol uses a TWAP or volume-weighted average price that inherently smooths out stale data
- When the oracle is only used for non-critical display/UI purposes and never influences state changes
- When the protocol wraps Chainlink calls in a try/catch with a secondary fallback oracle
- When heartbeat intervals are extremely short (e.g., 1 block) and staleness is practically impossible

## Withdrawal Queue Denial of Service (12 findings, medium)

*Detection Heuristics:*
1. Identify withdrawal queue implementations that process entries sequentially -- a single failed entry should not block the queue
2. Check minimum withdrawal amounts: values below the cost of queue processing gas create spam attack vectors
3. Look for multi-vault/multi-derivative withdrawal patterns where a single vault failure reverts the entire operation
4. Verify that failed withdrawals are stored for retry rather than permanently skipped
5. Check if blacklistable tokens (USDC, USDT) are used in queue-based withdrawal systems where a blacklisted address would block processing
6. Look for `break` statements in withdrawal loops that halt processing on the first failure

*False Positives:*
- When the queue has an admin-callable skip/drain function to bypass stuck entries
- When withdrawals use a pull pattern where users claim individually rather than a push-based queue
- When the minimum withdrawal amount is high enough that spam attacks are economically infeasible
- When failed withdrawals automatically create credit entries that users can claim separately
