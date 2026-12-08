# liquid-staking

Detection heuristics and false positives per bug category, from audit findings on liquid-staking protocols. See README.md for the source.

## Access Control and Authorization Bypass (70 findings, medium)

*Detection Heuristics:*
1. List all external/public functions and their access control modifiers
2. Trace internal functions to check if they can be reached through unprotected entry points
3. Verify that callback functions validate `msg.sender` is the expected contract
4. Check that role-based access control covers all state-modifying functions
5. Look for functions where `msg.sender` is passed as a parameter instead of being used directly
6. Verify that proxy/upgrade functions are restricted to authorized callers

*False Positives:*
- When the "bypass" path requires additional valid conditions (e.g., token whitelisting) that limit abuse
- When permissionless functions are intentionally designed for open access
- When access control is handled by an upstream contract not visible in the audited scope
- When callback sender validation is unnecessary because the function is idempotent

## Balance and Accounting Manipulation (85 findings, high)

*Detection Heuristics:*
1. Map all state variables that track balances, shares, or supply
2. Identify every function that modifies these variables and verify they are updated atomically
3. Check for fee-on-transfer or rebasing token assumptions in deposit/mint logic
4. Verify that token transfers update all dependent accounting (reward debt, voting power, etc.)
5. Check for reentrancy vectors where callbacks occur before accounting is finalized
6. Look for mismatches between `balanceOf(address(this))` and internally tracked totals

*False Positives:*
- When fee-on-transfer tokens are explicitly excluded from the protocol
- When transfer hooks are used intentionally to synchronize accounting
- When internal balance mismatches self-correct via periodic rebalancing
- When the accounting difference is bounded and within acceptable tolerance

## Deadline and Timestamp Dependence (21 findings, medium)

*Detection Heuristics:*
1. Check all hardcoded time constants against the target blockchain's actual block time
2. Verify that swap/trade deadlines are user-supplied and not `block.timestamp`
3. Look for epoch boundary logic where actions can be performed twice due to array swaps
4. Check if time-based calculations use the correct units (seconds vs. blocks)
5. Verify that lock/unlock periods cannot be circumvented by timestamp manipulation
6. Check for priority queue or moratorium periods that use stale time constants

*False Positives:*
- When block period inaccuracy is within acceptable tolerance for the use case
- When `block.timestamp` deadline is used for immediate atomic transactions only
- When epoch boundaries have explicit double-action prevention checks
- When the time constant difference has no material impact on protocol behavior

## Denial of Service and Griefing (78 findings, medium)

*Detection Heuristics:*
1. Identify loops that iterate over arrays whose size is controlled by external users
2. Check for `CREATE2` deployments where the salt is predictable and permissionless
3. Look for batch operations where a single external call failure reverts the entire transaction
4. Check for maximum limits (e.g., MAX_DELEGATES) that can be exhausted cheaply by an attacker
5. Verify that all external calls in loops handle failures gracefully
6. Check for recursive functions without depth limits that may exceed gas limits

*False Positives:*
- When array sizes have practical upper bounds enforced elsewhere in the protocol
- When CREATE2 salts include msg.sender or other unpredictable components
- When batch operations use try/catch to handle individual failures
- When gas limits provide a natural bound on unbounded iterations

## Flash Loan Attack Vectors (6 findings, mixed)

*Detection Heuristics:*
1. Identify all pricing mechanisms that use spot/current values rather than time-weighted averages
2. Check if governance voting power is derived from current balances instead of snapshots
3. Look for reward distribution or IL compensation based on manipulable pool state
4. Verify that price oracles cannot be influenced within a single block
5. Check if flash loan callbacks can trigger state-changing operations in the protocol
6. Calculate if the attack is profitable after accounting for flash loan fees

*False Positives:*
- When TWAP oracles with sufficient window are used for pricing
- When governance uses snapshot-based voting with blocks prior to proposal
- When flash loan fees make the attack unprofitable
- When circuit breakers limit maximum price impact per transaction

## Governance and Voting Manipulation (35 findings, medium)

*Detection Heuristics:*
1. Check if voting checkpoints handle multiple updates within the same block correctly
2. Verify that staking bonus calculations have reasonable upper bounds
3. Confirm proposal creation requires minimum voting power or token holding
4. Look for flash loan vectors that can acquire voting power temporarily
5. Verify that delegation cannot be used to grief targets by exhausting limits
6. Check that vote counting correctly handles the snapshot block

*False Positives:*
- When checkpoint conflicts within a block are impossible due to external ordering guarantees
- When unbounded unlock times are prevented by upstream validation
- When zero-vote proposals require additional approvals before execution
- When flash loan governance attacks are mitigated by snapshot-based voting

## Incorrect State Updates (34 findings, medium)

*Detection Heuristics:*
1. Track all state variables and verify they are reset/updated during every relevant state transition
2. Check for missing state resets when entities are recreated (e.g., minipools, positions, epochs)
3. Look for ID collision possibilities in hierarchical or composite key structures
4. Verify that configuration changes do not retroactively affect pending operations
5. Check that all branches of conditional logic update the same set of required state variables
6. Look for storage slot conflicts in upgradeable contracts

*False Positives:*
- When state persistence across recreations is intentional (e.g., preserving historical data)
- When ID collisions are impossible due to monotonic counters with overflow checks
- When configuration changes are designed to take immediate effect on pending items
- When the missing state update has no downstream impact on protocol behavior

## Initialization and Upgrade Vulnerabilities (7 findings, medium)

*Detection Heuristics:*
1. Check if implementation contracts call `_disableInitializers()` in their constructor
2. Verify that `initialize` functions have access control or are called atomically with deployment
3. Check upgrade functions for non-atomic multi-step operations that can leave broken state
4. Verify that storage layout is compatible between old and new implementations
5. Look for selfdestruct in implementation contracts that could brick proxies
6. Check that upgrade authorization cannot be permanently lost

*False Positives:*
- When implementation contracts are deployed with `_disableInitializers()` in constructor
- When initialization is performed in the same transaction as proxy deployment (factory pattern)
- When upgrade functions are tested and executed atomically via governance
- When the protocol does not use proxy patterns

## Missing Input Validation (27 findings, medium)

*Detection Heuristics:*
1. Review all external/public function parameters for missing zero-checks on addresses
2. Check that configuration setters enforce invariant relationships (min <= target <= max)
3. Verify array bounds checks on user-supplied indices
4. Check that hardcoded constants (init code hashes, chain IDs) match the deployment environment
5. Look for missing length validations on array parameters
6. Verify that amount parameters are checked for zero or minimum values

*False Positives:*
- When zero-address is a valid sentinel value in the protocol design
- When invariant violations are harmless due to downstream checks
- When the init code hash is correct for the specific deployment chain
- When zero amounts are handled gracefully by the function logic

## Liquidation Mechanism Vulnerabilities (52 findings, medium)

*Detection Heuristics:*
1. Check if liquidation can be front-run by position modification (combine, split, add collateral)
2. Verify that partial liquidation always improves the borrower's health factor
3. Test that liquidation price feeds cannot be manipulated to prevent liquidation
4. Check for origination fees that may make positions immediately liquidatable on creation
5. Verify that liquidation bonus does not exceed the collateral available
6. Look for routing dependencies in collateral valuation that can be manipulated

*False Positives:*
- When front-running liquidation with collateral addition is a legitimate user action that re-secures the position
- When liquidation always processes the full position (no partial liquidation)
- When oracle manipulation is infeasible due to TWAP or other smoothing
- When origination fees are small relative to the minimum collateral requirement

## Oracle and Price Manipulation (86 findings, medium)

*Detection Heuristics:*
1. Identify all oracle integrations and the parameters used (heartbeat, deviation, TWAP window)
2. Check Chainlink feeds for staleness validation (`updatedAt`, `answeredInRound`, `answer > 0`)
3. Verify TWAP intervals match protocol documentation and upstream contract configuration
4. Check if LP token pricing uses `virtual_price` or `balances()` which can be manipulated via reentrancy
5. Look for sandwich opportunities around oracle update transactions
6. Verify min/max price bounds are dynamically fetched or properly maintained if aggregator changes

*False Positives:*
- When oracle staleness is acceptable within the protocol's risk tolerance and heartbeat
- When TWAP window is intentionally short for a specific use case
- When virtual_price is used with proper reentrancy guards (e.g., Curve pools with reentrancy locks)
- When price manipulation is mitigated by external circuit breakers or rate limiting

## Reentrancy Vulnerabilities (18 findings, high)

*Detection Heuristics:*
1. Identify all external calls (token transfers, callbacks, cross-contract calls) and check if state is updated beforehand
2. Check for ERC721/ERC1155/ERC777 token usage which includes callback mechanisms
3. Look for read-only reentrancy vectors where view functions read manipulable state during callbacks
4. Verify that reentrancy guards cover all entry points, including cross-function paths
5. Check if `nonReentrant` modifier is applied to all functions that share state with the vulnerable function
6. Test Curve pool integrations for `virtual_price` manipulation during `remove_liquidity` callbacks

*False Positives:*
- When reentrancy guards are properly applied to all relevant functions
- When the callback cannot reach any state-modifying function
- When the tokens used do not have callback mechanisms (pure ERC20)
- When the view function result is not used in any state-changing decision

## Reward Accounting Errors (104 findings, medium)

*Detection Heuristics:*
1. Identify all functions that modify reward-related state: `stake`, `unstake`, `claim`, `deposit`, `withdraw`, `setLockStatus`, `removeRewardToken`
2. Check if `rewardPerShare` or equivalent accumulator is updated BEFORE user balances change
3. Verify that unstake/withdraw subtracts only the user's share amount, not the total pool shares
4. Confirm that lock/boost status changes trigger a reward sync for the affected user first
5. Check that removing or replacing reward tokens preserves unclaimed reward balances
6. Look for arithmetic where `totalShares` can reach zero while rewards are still pending, causing division-by-zero or permanent loss

*False Positives:*
- When reward tokens are removed but a separate migration or claim window is provided for users
- When lock status changes only apply to future reward periods by design
- When unstake properly uses the user's individual share count rather than the pool total
- When reward accumulator updates are handled by an external keeper that runs atomically

## Rounding and Precision Errors (63 findings, medium)

*Detection Heuristics:*
1. Identify all division operations and check if multiplication should be performed first
2. Compare decimal precisions of numerator and denominator in ratio calculations
3. Test with extreme token pairs (e.g., 6-decimal / 18-decimal) to see if results are valid
4. Check if rounding direction is correct for the context (round up for debt, round down for shares owed to user)
5. Look for truncation in liquidation that can leave residual bad debt
6. Verify that precision scaling factors match the actual token decimals used

*False Positives:*
- When rounding errors are bounded to dust amounts that are economically insignificant
- When the protocol explicitly handles remainder amounts via separate logic
- When tokens always have the same decimal precision by design
- When precision loss is compensated by safety margins in collateral requirements

## Share and Exchange Rate Manipulation (33 findings, high)

*Detection Heuristics:*
1. Check if the first depositor can set an extreme share-to-asset ratio
2. Look for direct token transfer (donation) vectors that inflate totalAssets without minting shares
3. Verify that ERC4626 vaults handle the empty vault case safely
4. Check if oracle pricing uses spot vault share values that can be manipulated
5. Look for missing dead shares or minimum initial deposit requirements
6. Test whether rounding in share calculations can be exploited for profit

*False Positives:*
- When the vault is initialized with dead shares or a minimum deposit by the protocol
- When donation attacks are uneconomical due to fees or minimum deposit sizes
- When oracle pricing uses TWAP or other manipulation-resistant mechanisms
- When the vault's asset is not directly transferable (e.g., receipt tokens)

## Signature and Replay Vulnerabilities (8 findings, medium)

*Detection Heuristics:*
1. Check all `ecrecover` calls for `address(0)` return value handling
2. Verify that signature schemes include a nonce that is incremented after use
3. Check that EIP-712 domain separators include `chainId` and contract address
4. Look for signatures that can be front-run or replayed across different functions
5. Verify that permit/approval signatures have expiration timestamps
6. Check for signature malleability (both s values accepted)

*False Positives:*
- When `address(0)` can never hold a valid role or authorization in the system
- When signatures are consumed by external contracts that handle nonce management
- When the protocol is deployed on a single chain with no plans for multi-chain
- When OpenZeppelin's ECDSA library is used which reverts on invalid signatures

## Slippage Protection and MEV Exploitation (66 findings, mixed)

*Detection Heuristics:*
1. Search for all swap/exchange calls and check `minAmountOut` parameter
2. Verify that `minAmountOut` is derived from a recent oracle price with acceptable slippage tolerance
3. Check for hardcoded zero or input-equals-output slippage values
4. Verify deadline parameters are user-supplied or based on a reasonable future timestamp, not `block.timestamp`
5. Identify functions that allow arbitrary `account` parameters for fund sources
6. Check for oracle update transactions that can be front-run to exploit price changes

*False Positives:*
- When swaps are executed through private mempools or MEV-protected relayers
- When slippage is controlled by an upstream function that validates parameters
- When `block.timestamp` deadline is acceptable for immediate execution (no pending queue)
- When the protocol intentionally accepts market-rate execution

## Non-Standard Token Integration Issues (36 findings, medium)

*Detection Heuristics:*
1. Check if `transferFrom` return value is validated or if `safeTransferFrom` from OpenZeppelin is used
2. Verify that deposit logic measures actual received amount (balance before/after) for fee-on-transfer support
3. Check if `approve` calls handle tokens requiring zero-first pattern (USDT)
4. Look for assumptions about token decimals being 18
5. Verify that rebasing token balances do not break internal accounting
6. Check if tokens with blocklists (USDC, USDT) can cause fund lockups

*False Positives:*
- When the protocol explicitly restricts supported tokens to a known-safe list
- When fee-on-transfer tokens are documented as unsupported
- When SafeERC20 library is consistently used throughout the codebase
- When token approvals are always set from zero (e.g., in single-use patterns)

## Unsafe External Calls and Delegatecall (11 findings, medium)

*Detection Heuristics:*
1. Find all `call`, `delegatecall`, and `staticcall` invocations and check if targets are trusted
2. Verify that callback functions validate `msg.sender` against the expected protocol address
3. Check if proposal execution restricts target contracts and function selectors
4. Look for missing revocation mechanisms for authorized external contracts
5. Verify that delegatecall targets cannot modify critical storage slots
6. Check that return data from external calls is properly validated

*False Positives:*
- When call targets are restricted to a whitelist of known contracts
- When callback validation is handled by an upstream wrapper
- When delegatecall is only used with immutable, audited implementation contracts
- When the missing revocation path has an alternative emergency mechanism

## Withdrawal and Unstaking Issues (88 findings, medium)

*Detection Heuristics:*
1. Trace the full withdrawal flow from user action to token transfer
2. Verify that return statements come after all state changes and success checks
3. Check that accounting decrements (shares, voting power, balances) apply to the correct address (owner vs. caller)
4. Confirm withdrawal fee or slippage deductions are applied before transfer
5. Check for reentrancy vectors where callbacks during transfer can re-enter before state is finalized
6. Verify that withdrawal from one mechanism does not leave funds orphaned in another (e.g., LP tokens vs. underlying)

*False Positives:*
- When withdrawal fees are intentionally zero or configurable by admin
- When msg.sender == owner in all practical flows (no operator/approval pattern exists)
- When the return-before-check pattern is unreachable due to upstream guards
- When multi-step withdrawals have separate claim functions by design
