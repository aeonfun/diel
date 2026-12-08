# algo-stables

Detection heuristics and false positives per bug category, from audit findings on algo-stables protocols. See README.md for the source.

## Missing Access Control (3 findings, mixed)

*Detection Heuristics:*
1. Search for `public` or `external` functions that modify critical state (mint, burn, liquidate, set oracle, pause) without access control modifiers
2. Compare the function's intended usage (from comments, documentation, or naming convention) with its actual access restrictions
3. Look for functions that accept an arbitrary `from` address for operations that should only be self-initiated
4. Check if modifier declarations exist but are not applied to all relevant functions
5. Search for functions that were recently added or refactored where the modifier may have been inadvertently dropped
6. Verify that proxy/upgrade patterns preserve access control modifiers from the implementation contract

*False Positives:*
- When the function is intentionally public as part of the protocol design (e.g., permissionless liquidation with proper incentive alignment)
- When access control is enforced at a different layer (e.g., the calling contract restricts access)
- When the function has no meaningful impact if called by unauthorized parties
- When the function is a view/pure function that does not modify state

## AMM/DEX Price Manipulation via Flash Loans (5 findings, mixed)

*Detection Heuristics:*
1. Search for `slot0()` calls used in price calculations for on-chain decisions (not just view functions)
2. Look for `getReserves()` used directly as a price oracle without TWAP protection
3. Check if the price source feeds into rebalancing, minting, liquidation, or collateral valuation logic
4. Verify whether a TWAP oracle (e.g., `observe()`, `consult()`) is used instead of spot price
5. Look for `livePrice` or similar real-time price variables that can be manipulated within a single block
6. Check if the protocol's price can be atomically manipulated and then used to trigger a state change in the same transaction

*False Positives:*
- When the price is only used for off-chain monitoring or UI display
- When the AMM pool has extremely deep liquidity making manipulation economically infeasible
- When the protocol uses a TWAP with a sufficiently long window (e.g., 30 minutes)
- When there are additional circuit breakers (e.g., max price deviation per block) that prevent exploitation

## Epoch and Share Accounting Gaps (11 findings, mixed)

*Detection Heuristics:*
1. Search for `epoch[` assignments that are conditional on `totalShares > 0` or similar guards
2. Look for `createLock` or `createBond` functions that use `epoch[asset]` as a timestamp/start marker
3. Check if `accRewardsPerShare` arrays have gap-filling logic when epochs are advanced
4. Verify that `claim()` functions handle the case where intermediate epochs have uninitialized accumulator values
5. Look for `populateFromPreviousThrottle()` or migration functions that may introduce epoch misalignment
6. Check if changing time-related configuration (timekeeper, epoch length) can cause epoch discontinuities

*False Positives:*
- When a reliable keeper bot ensures `distribute()` is called every epoch regardless of activity
- When the protocol guarantees `totalShares > 0` at all times via protocol-owned permanent deposits
- When epoch gaps are handled by a separate `fillInEpochGaps()` function that is always called before reads
- When the accumulator pattern does not rely on per-epoch snapshots (uses a single running total instead)

## Governance Vote Manipulation (10 findings, mixed)

*Detection Heuristics:*
1. Check if delegation and undelegation can occur within the same transaction or while a proposal is in a non-finalized state
2. Verify that voting power snapshots are taken at a block prior to proposal creation (not at the creation block itself)
3. Look for flash loan mitigations that only check direct voting but not delegated voting
4. Check if NFT-based voting power (`totalPower`, `currentPower`) is recalculated before snapshots
5. Verify that restricted users cannot bypass voting restrictions through delegation chains
6. Look for `revoteDelegated()` functions that do not propagate through multiple tiers of delegation
7. Check if expelled validators can still vote on active proposals using back-dated snapshot IDs

*False Positives:*
- When governance tokens are non-transferable (soulbound) or not available on any lending market
- When a timelock between delegation and voting prevents same-block attacks
- When the protocol uses commit-reveal voting schemes that prevent flash loan attacks
- When quorum thresholds are based on total supply rather than active voting power (making manipulation harder)

## Missing Slippage and Deadline Protection (6 findings, mixed)

*Detection Heuristics:*
1. Search for `amountOutMinimum: 0` or `amountOutMinimum = 0` in swap router calls
2. Look for `deadline: block.timestamp` -- this provides no protection since miners set the timestamp
3. Check `exactInput`, `exactOutput`, `swapExactTokensForTokens` calls for hardcoded zero slippage
4. Search for minting or trading functions that lack a `minAmountOut` parameter in their external interface
5. Verify that limit orders or stop-loss/take-profit orders re-validate price bounds after price changes due to slippage
6. Look for rebalancing functions that perform swaps without slippage guardrails

*False Positives:*
- When the protocol uses a private/permissioned mempool (e.g., Flashbots Protect) that prevents sandwich attacks
- When the swap is performed atomically within a larger transaction that has its own slippage check
- When the token pair has deep liquidity making manipulation economically infeasible
- When the swap amount is trivially small (e.g., dust amounts for fee collection)

## Oracle Stale Price Validation (7 findings, mixed)

*Detection Heuristics:*
1. Search for calls to `latestAnswer()` -- this is deprecated and lacks staleness metadata
2. Search for `latestRoundData()` calls that discard `updatedAt`, `answeredInRound`, or `roundId` return values
3. Check if there is a maximum staleness threshold (e.g., `block.timestamp - updatedAt < HEARTBEAT`)
4. Look for missing `minAnswer`/`maxAnswer` circuit breaker checks in oracle wrappers
5. Verify that contracts handle the case where the oracle returns a zero or negative price
6. Check if WBTC is priced using BTC/USD feed without accounting for potential depeg

*False Positives:*
- When the protocol intentionally uses a fallback oracle with its own freshness guarantees
- When the oracle is only used for non-critical display purposes (off-chain only)
- When the protocol has a separate circuit breaker or guardian that pauses operations on stale data
- When a TWAP oracle is used alongside Chainlink as a cross-check (and the TWAP itself is robust)

## Reentrancy Vulnerabilities (4 findings, mixed)

*Detection Heuristics:*
1. Search for `_safeMint` calls followed by state-modifying operations (the callback enables reentrancy)
2. Look for `transfer`, `transferFrom`, `call{value:}`, or `send` followed by state updates (effects after interactions)
3. Check if functions performing external calls have `nonReentrant` or equivalent reentrancy guard
4. Search for cross-contract calls (e.g., `otherContract.someFunction()`) that occur before local state changes
5. Identify ERC777-compatible token interactions where `tokensReceived` hooks can trigger reentrancy
6. Look for `deposit`/`withdraw`/`claim` functions that do not follow the checks-effects-interactions pattern

*False Positives:*
- When the external call target is a trusted, immutable contract with no callback capability
- When a `nonReentrant` modifier is applied at a higher level (e.g., on the entry-point function that calls the vulnerable internal function)
- When the contract's state is fully updated before any external call, even if the code ordering appears mixed
- When the token being transferred does not support callbacks (standard ERC20 without ERC777 hooks)

## Reward Distribution Accounting Errors (34 findings, mixed)

*Detection Heuristics:*
1. Check if `totalShares` is decremented only upon explicit user action (release/withdraw) rather than automatically upon expiry
2. Look for `rewardDebt` calculations during partial withdrawals -- verify the delta (not the total) is used
3. Search for `distribute()` or reward accumulation functions that skip epoch updates when `totalShares == 0`
4. Verify that reward coefficient changes (e.g., `voteRewardsCoefficient`) do not retroactively affect already-active reward periods
5. Check if distribution proposals properly separate "for" vs "against" voter shares in reward denomination
6. Look for accumulator updates that use stale or cached values instead of refreshing collateral/deficit data first

*False Positives:*
- When a keeper bot reliably releases expired positions within the same epoch they expire
- When `totalShares == 0` is genuinely impossible due to protocol-owned permanent stakes
- When the reward debt calculation is correct but uses a different (but equivalent) mathematical formulation
- When distribution is event-driven rather than epoch-driven, eliminating gap issues

## Stale Protocol State Usage (6 findings, mixed)

*Detection Heuristics:*
1. Search for functions that read aggregated state (deficit, ratio, totalPower, epoch) without calling an update function first
2. Look for multi-contract architectures where Contract A caches data from Contract B but does not refresh before use
3. Check if `stabilize()`, `rebalance()`, or similar critical functions call `sync()` or `update()` on their data sources
4. Identify state variables that are only updated through specific entry points (e.g., `distribute()`) and can become stale when those entry points are not called
5. Look for NFT/token power calculations that use snapshot values without forcing a recalculation
6. Check for time-dependent state that is advanced lazily rather than eagerly

*False Positives:*
- When a keeper bot reliably updates state every block or every epoch
- When the staleness window is bounded and the impact within that window is negligible
- When the function has explicit freshness checks (e.g., `require(lastUpdated == block.number)`)
- When the state is immutable or changes only through governance with sufficient notice

## Token Decimal Mismatch (19 findings, mixed)

*Detection Heuristics:*
1. Search for hardcoded `10**18` or `10**(18 - decimals)` patterns that do not handle tokens with decimals > 18 or < 6
2. Look for `from18()` / `to18()` conversion functions applied to amounts already in native token decimals
3. Check oracle integration code for mismatches between the oracle's return decimals and the expected decimals
4. Identify cross-token arithmetic that multiplies or divides prices/amounts without explicit decimal normalization
5. Search for inverted base/quote token pairs in price calculations (e.g., using ETH/DAI price as DAI/ETH)
6. Verify collateral factor calculations account for all supported collateral asset decimals

*False Positives:*
- When the protocol only supports tokens with a known, fixed decimal (e.g., only 18-decimal tokens)
- When decimal conversion is handled by a well-tested library that covers all edge cases
- When the mismatch is in a view function used only for off-chain display purposes
- When the protocol documents and enforces token decimal requirements at the configuration level

## Unsafe ERC20 Token Operations (6 findings, mixed)

*Detection Heuristics:*
1. Search for `approve(` calls that do not first set allowance to zero -- affects USDT and similar tokens
2. Look for `transferFrom` or `transfer` calls where the return value is unchecked and `safeTransfer` is not used
3. Check if the protocol records the `amount` parameter rather than measuring the actual balance change (fee-on-transfer vulnerability)
4. Identify assumptions that stablecoins maintain a 1:1 peg without oracle verification
5. Search for token whitelists that include or could include non-standard tokens (USDT, deflationary tokens, rebasing tokens)
6. Look for `safeApprove` usage from older OpenZeppelin versions that reverts on non-zero to non-zero transitions

*False Positives:*
- When the protocol explicitly documents and enforces that only standard ERC20 tokens are supported
- When a token whitelist is maintained by governance and excludes all non-standard tokens
- When fee-on-transfer tokens are explicitly blacklisted in the protocol documentation
- When the protocol uses WETH exclusively and never interacts with raw ETH or non-standard tokens

## Unsafe NFT Minting and Transfer Operations (7 findings, mixed)

*Detection Heuristics:*
1. Search for `_mint(` calls in ERC721 contracts -- should generally use `_safeMint(` instead
2. Look for `_safeMint` calls where state changes occur after the mint (violating checks-effects-interactions)
3. Search for functions named `safeTransfer*` that internally use `transferFrom` or `_transfer` instead of `safeTransferFrom`
4. Check if `_safeMint` is called within a function that lacks reentrancy protection (`nonReentrant` modifier)
5. Verify that critical state (position IDs, mappings) is updated before `_safeMint` to prevent reentrancy exploitation
6. Look for batch operations that skip the `onERC721Received` callback check

*False Positives:*
- When the recipient is always an EOA (externally owned account) by design
- When the recipient address is validated against a whitelist of known-safe contracts
- When reentrancy from `_safeMint` cannot lead to any meaningful state manipulation
- When the contract has a `nonReentrant` modifier on the minting function
