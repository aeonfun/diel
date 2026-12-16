# rwa-lending

Detection heuristics and false positives per bug category, from audit findings on rwa-lending protocols. See README.md for the source.

## Credit Line Queue Corruption (5 findings, high)

*Detection Heuristics:*
1. Identify ordered data structures (arrays, queues) where index 0 has special significance
2. Check if operations that remove elements can create gaps (zero entries) in the array
3. Verify if sorting/insertion logic handles gaps correctly or skips them
4. Look for modifiers or guards that assume the first element is always valid
5. Check if close/remove operations validate that the target element actually exists before modifying counts

*False Positives:*
- When the queue is always fully packed (no gaps possible by design)
- When all entry points validate existence before operating on queue elements
- When the protocol uses a linked list instead of an array, avoiding index-based assumptions

## ETH Handling and Refund Errors (4 findings, medium)

*Detection Heuristics:*
1. Search for payable functions that handle both ETH and ERC20 tokens
2. Check if the ETH receiving path uses `<` comparison instead of `!=` for `msg.value` validation
3. Look for ERC20 code paths in payable functions that do not revert when `msg.value > 0`
4. Identify ETH sends using `transfer()` or `send()` instead of low-level `call()`
5. Check if the sender parameter is validated against `msg.sender` when the payment is in ETH

*False Positives:*
- When the contract intentionally accepts donations of ETH
- When the excess ETH is tracked and credited to the sender in internal accounting
- When the contract has a separate withdraw function that allows recovery of excess ETH

## Frontrunning Unprotected State Transitions (4 findings, medium)

*Detection Heuristics:*
1. Look for functions where the target identifier is implicit (read from state) rather than explicit (passed as parameter)
2. Check if critical functions that handle user assets allow caller-controlled external call data (e.g., swap calldata)
3. Identify NFT/token claim functions that do not burn or mark tokens as claimed before transfer
4. Look for governance vote functions that do not take a proposal ID parameter
5. Check for missing slippage protection or minimum output checks in swap/trade operations

*False Positives:*
- When the function can only be called by a trusted role and mempool observation is not relevant
- When the state transition is atomic and cannot be front-run within the same block
- When the protocol operates on a private mempool or uses commit-reveal

## Funds Locked in Edge-Case States (4 findings, medium)

*Detection Heuristics:*
1. Identify reward distribution functions and check behavior when the denominator (totalSupply, totalWinners) is zero
2. Look for token transfers to pools/contracts that lack withdrawal or emergency recovery functions
3. Check if external calls during fund distribution can revert and block the entire operation
4. Verify that push-payment patterns have fallback mechanisms (pull-based alternatives)
5. Assess if there are time periods where the protocol can receive funds but has no active recipients

*False Positives:*
- When the protocol guarantees at least one recipient via initial setup or minimum stake requirements
- When emergency withdrawal functions exist that are controlled by a trusted admin
- When the locked amount is negligible relative to the protocol's total value

## Irrevocable Whitelist or Approval (4 findings, medium)

*Detection Heuristics:*
1. Identify all mappings or arrays that act as whitelists/approval lists
2. Check if there is a corresponding removal/revocation function for every addition function
3. Verify if the whitelisted entity has significant permissions (e.g., can transfer funds, execute callbacks)
4. Assess the blast radius if a whitelisted entity is compromised with no way to revoke

*False Positives:*
- When the whitelisted entity is immutable infrastructure that cannot be compromised
- When there is an alternative shutdown mechanism (e.g., pausing the entire contract)
- When the permissionless design intentionally prevents removal to avoid censorship

## Missing Existence Validation on State Operations (4 findings, high)

*Detection Heuristics:*
1. Identify all mapping lookups where the key comes from user input or external parameters
2. Check if the returned struct is validated for existence before being used (e.g., checking a non-zero address field)
3. Look for count/index operations that assume the target entity exists (decrement, array removal)
4. Check if default zero-values in the struct inadvertently satisfy validation conditions
5. Trace the impact of operating on a zero-struct: does it corrupt accounting, bypass access control, or drain funds?

*False Positives:*
- When the mapping is iterated from a known-valid array, so all accessed keys are guaranteed to exist
- When the zero-struct causes the function to revert before any state changes
- When access control prevents untrusted callers from reaching the vulnerable code path

## Missing Input Validation in Admin Setters (5 findings, medium)

*Detection Heuristics:*
1. Find all admin/auth-gated setter functions that modify state variables
2. Check if the function validates input ranges (min, max, non-zero)
3. Check if the function validates relationships between parameters (e.g., interval A >= interval B)
4. Verify whether setting invalid parameters could brick protocol functionality (e.g., making market creation impossible)
5. Check if events are emitted for off-chain monitoring of parameter changes

*False Positives:*
- When the admin is a well-tested multisig with extensive off-chain validation before submission
- When parameters have no downstream dependencies and invalid values are harmless
- When the protocol can recover from bad parameters via another setter or migration

## Reentrancy via Token Callbacks (6 findings, mixed)

*Detection Heuristics:*
1. Identify functions that transfer tokens (ERC-20 with hooks, ERC-777, ERC-1155, native ETH) to user-controlled addresses
2. Check if state variables are modified after the external transfer call
3. Look for absence of `nonReentrant` modifier or manual reentrancy locks
4. Verify if the function can be re-entered before critical state (mappings, counters, balances) is updated
5. Check for read-only reentrancy where external protocols read stale state during the callback (e.g., Curve `get_virtual_price`)

*False Positives:*
- When the token whitelist explicitly excludes tokens with transfer callbacks
- When the contract only supports vanilla ERC-20 tokens without hooks and this is enforced at the protocol level
- When state changes before the external call make re-entry harmless (checks-effects-interactions already followed)
- When reentrancy guards are present on all entry points

## Rounding Direction Errors (4 findings, medium)

*Detection Heuristics:*
1. Identify all `mulDiv` (or equivalent division) operations in price, reward, or time calculations
2. Determine who benefits from rounding in each direction (protocol vs. user, maker vs. taker)
3. Compare implementation against any specification or whitepaper for explicit rounding requirements
4. Check for inconsistency where the same calculation rounds differently in different code paths (e.g., public vs. internal market price functions)
5. Look for unsafe casts that truncate precision (e.g., `uint256` to `uint16`)

*False Positives:*
- When the rounding error is negligible relative to the values involved (sub-wei)
- When both the specification and implementation intentionally round in favor of the protocol for safety
- When the division result is used in a context where direction does not matter

## Stale or Manipulable Price Data (4 findings, high)

*Detection Heuristics:*
1. Identify all external price feed integrations (Chainlink, Curve, Uniswap TWAP, custom oracles)
2. Check staleness thresholds: are they consistent across all price sources used in the same calculation?
3. Look for Curve `get_virtual_price()` calls that could be exploited via view-only reentrancy during `remove_liquidity`
4. Check if critical swap/liquidation functions verify that price data is recent before executing
5. Assess if heartbeat or keeper-driven price updates have fallback mechanisms when keepers fail

*False Positives:*
- When staleness windows are intentionally different due to different oracle update frequencies
- When the protocol uses TWAP over a sufficiently long window that momentary manipulation is impractical
- When the price feed is used only for non-critical display purposes

## Timestamp and Expiry Rounding Bypass (4 findings, high)

*Detection Heuristics:*
1. Find all timestamp-based ID generation or token minting paths and verify rounding is consistent
2. Look for boundary conditions where `<` should be `<=` (or `>` should be `>=`) at time-critical transitions
3. Check if `deploy()` / `create()` functions apply the same rounding as internal mint functions
4. Identify cases where two distinct state transitions can occur at the same `block.timestamp`
5. Verify that time-gated operations (claim periods, registration deadlines) handle the exact boundary timestamp correctly

*False Positives:*
- When the off-by-one has no practical impact because the operations cannot co-occur atomically
- When the rounding difference is cosmetic and does not affect financial calculations
- When cooldown periods prevent the boundary condition from being exploitable

## Unbounded Loop Denial of Service (5 findings, mixed)

*Detection Heuristics:*
1. Identify all loops that iterate over storage arrays or mappings
2. Check if the iterated collection can grow unboundedly over time
3. Determine if the function making external calls inside the loop (amplifying gas cost)
4. Check if the function is critical path (e.g., claims, liquidations, withdrawals) that must succeed
5. Estimate the gas cost at scale: will it exceed block gas limit for realistic usage?

*False Positives:*
- When the array has a hard-coded maximum size enforced at insertion time
- When the function is only used off-chain (view function with sufficient RPC gas allowance)
- When the protocol has a finite lifetime and the array cannot grow beyond block gas limits

## Unsafe Arithmetic in Unchecked Blocks (3 findings, high)

*Detection Heuristics:*
1. Search for all `unchecked` blocks in the codebase
2. Within each block, identify subtraction operations where the right operand could exceed the left
3. Check if there is an explicit bounds check before the subtraction (e.g., `require(amount <= principal)`)
4. Trace the source of operands -- if any are user-supplied or derived from external calls, flag as risky
5. Assess the impact of an underflow: does the resulting value affect balances, debt, or liquidation logic?

*False Positives:*
- When the operands are guaranteed to be safe by prior checks or invariants
- When the unchecked block only contains incrementing loop counters (i++)
- When the overflow/underflow would be caught by a subsequent check before state is committed
