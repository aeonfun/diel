# services

Detection heuristics and false positives per bug category, from audit findings on services protocols. See README.md for the source.

## Access Control and Privilege Escalation (12 findings, mixed)

*Detection Heuristics:*
1. Check if `initialize()` functions are protected against being called on the implementation contract directly
2. Look for `selfdestruct` or `delegatecall` accessible to unauthorized callers that could destroy implementations
3. Verify that admin/owner role assignment cannot be manipulated -- especially during deployment or migration
4. Check if privileged functions have parameter validation (e.g., fee percentages bounded, addresses non-zero)
5. Look for role conflicts where two roles can override each other's settings without coordination
6. Verify that ownership renunciation doesn't break critical protocol functions

*False Positives:*
- When the "admin override" is intentional design (e.g., emergency admin can override for safety)
- When the privileged action requires a timelock that gives users time to exit
- When the access control is a multi-sig with known, trusted signers
- When the initialization can only happen through a factory contract that properly secures it

## Cross-Chain Bridge and Message Validation (39 findings, mixed)

*Detection Heuristics:*
1. Check if cross-chain message receivers validate the origin sender address and origin chain ID
2. Look for `mirrorConnector` or `remoteConnector` variables that could be `address(0)` -- messages sent to zero address are lost
3. Verify gas estimation for destination chain execution -- especially on L2s with different gas models
4. Check if destination execution failure leaves tokens stuck in the bridge contract with no recovery mechanism
5. Verify chain ID handling -- bridge-specific chain IDs (e.g., Wormhole) differ from EVM chain IDs
6. Look for missing `msg.value` forwarding in payable bridge functions, especially on ZkSync where `msg.sender` behavior differs

*False Positives:*
- When the bridge protocol itself provides sender verification at the transport layer
- When a separate recovery/retry mechanism exists for failed destination executions
- When the gas limit is dynamically computed based on payload size and destination gas prices
- When the protocol only targets a single chain pair with well-tested parameters

## Fee-on-Transfer Token Incompatibility (22 findings, mixed)

*Detection Heuristics:*
1. Look for `transferFrom` followed by incrementing a balance mapping by the exact `amount` parameter without checking actual balance change
2. Search for missing before/after balance checks around token transfers: `balanceBefore = token.balanceOf(address(this))` pattern
3. Check if the protocol documentation claims support for "any ERC20" -- this often misses fee-on-transfer tokens
4. Identify swap functions where `dx` (input amount) is assumed to equal the actual transferred amount
5. Look for rebasing token interactions where `balanceOf` can change without explicit transfers
6. Check if deflationary/inflationary token behaviors are documented as unsupported -- if not, this is a valid finding

*False Positives:*
- When the protocol explicitly documents that fee-on-transfer tokens are not supported and has token whitelists enforcing this
- When the protocol only supports well-known non-fee tokens (ETH, WETH, USDC, DAI) and enforces this via allow-lists
- When the balance-difference pattern is already implemented
- When the token is a rebasing token but the protocol uses wrapped non-rebasing versions (e.g., wstETH instead of stETH)

## First Depositor Vault Share Inflation (4 findings, mixed)

*Detection Heuristics:*
1. Look for vault/pool contracts that mint shares proportional to `deposit * totalSupply / totalAssets`
2. Check if the first deposit path allows minting a very small number of shares (e.g., 1 share for 1 wei)
3. Check whether the vault's asset balance can be inflated externally via direct ERC20 transfer or `selfdestruct`
4. Verify that no minimum deposit amount, dead shares, or virtual offset is enforced
5. Confirm that subsequent depositors' share calculation uses `balanceOf(address(this))` or a similarly manipulable total assets figure
6. Check if `shares == 0` is handled -- if not, victims lose their entire deposit

*False Positives:*
- When the vault enforces a minimum initial deposit large enough to make the attack economically infeasible
- When virtual shares/assets offset is used (e.g., OpenZeppelin ERC4626 with `_decimalsOffset`)
- When dead shares are burned on first deposit (e.g., Uniswap V2's MINIMUM_LIQUIDITY)
- When the vault tracks internal balances separately from `balanceOf` and ignores donations

## Flash Loan Price Manipulation (12 findings, mixed)

*Detection Heuristics:*
1. Identify price calculations that use `balanceOf`, `getReserves`, or `totalAssets/totalSupply` within the same transaction context
2. Check if the price is used for collateral valuation, liquidation triggers, or share minting -- these are high-impact targets
3. Verify whether the pricing can be influenced by token transfers (donations) within the same block
4. Look for missing flash-loan guards: `require(block.number > lastDepositBlock)` or similar
5. Check if TWAP oracles are used but with insufficiently long observation windows (< 30 minutes)
6. Look for checkpoint-based voting where flash-borrowed tokens can be used to inflate voting power

*False Positives:*
- When the protocol uses Chainlink or other off-chain oracles immune to same-block manipulation
- When a sufficiently long TWAP window (30+ minutes) is used for pricing
- When flash-loan guards prevent same-block deposit-and-action patterns
- When the economic cost of manipulation exceeds the potential gain (e.g., deep liquidity pools)
- When the manipulable value is bounded by caps or circuit breakers

## Front-Running and Sandwich Attacks (48 findings, mixed)

*Detection Heuristics:*
1. Identify state-changing functions where the caller benefits from knowing or ordering transactions (e.g., blacklist additions, oracle updates, minting)
2. Check swap/trade functions for missing `minAmountOut` or `maxAmountIn` parameters
3. Look for `approve()` calls that can be front-run -- the spender can spend the old allowance before the new one takes effect
4. Check if time-sensitive actions (liquidations, auctions, minting) can be observed and front-run
5. Verify if commit-reveal schemes or private mempools are used for sensitive operations
6. On L2s, check if the sequencer introduces ordering advantages

*False Positives:*
- When the function operates on private/encrypted data not visible in the mempool
- When slippage protection parameters are adequately enforced by the caller
- When the function uses a commit-reveal pattern that prevents information extraction
- When flashbots or private transaction pools make front-running infeasible for the specific chain
- When the economic gain from front-running is smaller than the gas cost

## Fund Lock and Griefing Attacks (94 findings, mixed)

*Detection Heuristics:*
1. Look for deposit/withdrawal patterns where an attacker can fill capacity then empty it, leaving the structure "full" with nothing in it
2. Check for functions that rely on `balanceOf` matching internal accounting -- direct transfers can break this invariant
3. Identify unbounded loops in claim/withdrawal functions that could hit block gas limits
4. Look for ETH/token receiving functions without corresponding withdrawal paths
5. Check if `selfdestruct` can force-send ETH to break balance-dependent logic
6. Verify that all possible end states (sale not fully sold, auction with no bids) have fund recovery paths
7. Check for griefing via ERC721/ERC1155 callbacks that revert (preventing transfers)

*False Positives:*
- When the "lock" duration is bounded and users can eventually withdraw (e.g., time-locked vaults)
- When admin/governance can manually rescue stuck funds
- When the griefing cost is prohibitively expensive relative to the damage
- When the unbounded loop has a practical upper bound enforced by other constraints

## Governance Voting and Checkpoint Errors (13 findings, mixed)

*Detection Heuristics:*
1. Check if `_writeCheckpoint` correctly handles same-block updates -- storage vs memory confusion
2. Look for delegation functions that set new delegatees without clearing old ones -- voting power duplication
3. Verify that `_beforeTokenTransfer` hooks handle delegation correctly for all edge cases (zero address, self-delegation)
4. Check if flash-loan attacks can inflate voting power within a single block by staking and unstaking
5. Look for quadratic voting or tally functions with incorrect counting logic
6. Verify that removing oracle/committee members properly handles in-flight votes

*False Positives:*
- When same-block operations are prevented by other guards (e.g., one-action-per-block limits)
- When delegation is limited to specific trusted addresses or governance participants
- When the checkpoint system is a well-tested implementation (e.g., OpenZeppelin's unmodified `ERC721Votes`)
- When voting power inflation is bounded by token supply caps

## Initialization and Proxy Vulnerabilities (6 findings, mixed)

*Detection Heuristics:*
1. Check if upgradeable base contracts include `uint256[50] private __gap` or equivalent storage reservation
2. Verify that `_disableInitializers()` is called in the implementation contract's constructor
3. Look for `selfdestruct` in any contract used as a proxy implementation -- this is critical
4. Check if `initialize()` functions have the `initializer` modifier from OpenZeppelin
5. Verify that proxy admin cannot be set to `address(0)` or that admin functions have proper access control
6. Look for Diamond pattern implementations where `diamondCut` can re-execute old updates

*False Positives:*
- When the implementation contract is deployed by a trusted factory that immediately initializes it
- When `selfdestruct` is only in non-implementation helper contracts
- When storage gaps are correctly sized and verified by upgrade safety tools
- When the protocol does not plan to upgrade (immutable deployment)

## Integer Overflow, Underflow, and Unsafe Casting (24 findings, mixed)

*Detection Heuristics:*
1. Search for explicit type casts between different sizes: `uint128(x)`, `uint96(x)`, `uint48(x)`, `int256(x)` etc.
2. Look for `unchecked` blocks that perform subtraction -- check if the operands can make the result underflow
3. Identify math libraries (FullMath, PRBMath) and verify they are compiled with the correct Solidity version they were designed for
4. Check for `type(uint256).max` or extreme values in user-controlled parameters that feed into arithmetic
5. In reward/points systems, verify that `totalPoints - userPoints` or similar subtractions cannot underflow
6. Look for signed/unsigned conversions where negative values could become very large unsigned values

*False Positives:*
- When `unchecked` is used intentionally for gas optimization and the values are bounded by prior checks
- When the downcast is safe because the value is provably within the target type's range
- When the overflow behavior is intentional and required by the algorithm (e.g., FullMath in `unchecked`)
- When Solidity >= 0.8.0's built-in checks apply and the arithmetic does not use `unchecked`

## Liquidation Logic Flaws (22 findings, mixed)

*Detection Heuristics:*
1. Check if liquidation functions can revert due to external dependencies (pool liquidity, paused contracts, blacklisted addresses)
2. Verify that after liquidation, the borrower's health factor improves -- liquidation should never make a position worse
3. Look for origination fees or funding rates that can push a new position below the liquidation threshold immediately
4. Check if extreme price movements (99%+ drop) cause liquidation math to break (division by zero, rounding to zero)
5. Verify that liquidation penalties are correctly applied -- deducted from collateral and/or added to debt consistently
6. Look for `declareInsolvent` functions that revert when they should succeed

*False Positives:*
- When the external liquidity dependency has a fallback mechanism (e.g., insurance fund, socialized losses)
- When origination fees are small enough that they cannot cause immediate undercollateralization
- When price drops are bounded by circuit breakers before reaching problematic levels
- When the protocol intentionally prevents liquidation under certain conditions (e.g., grace periods)

## Missing Deadline Check on AMM Operations (5 findings, medium)

*Detection Heuristics:*
1. Search for Uniswap/AMM router calls and check if the `deadline` parameter is set to `block.timestamp` or `type(uint256).max`
2. Look for swap/liquidity functions that do not accept a `deadline` parameter from the caller
3. Check if the contract wraps AMM interactions without forwarding the deadline from the user
4. Verify that any internal swap helpers propagate deadline parameters from the external-facing function
5. Look for `ISwapRouter.ExactInputSingleParams` or similar structs where the deadline field is hardcoded

*False Positives:*
- When the function is only callable by a trusted keeper/bot that submits with appropriate deadlines
- When the caller-specified `minAmountOut` is tight enough to make stale execution unprofitable
- When the function operates on stable pairs where time-based price movement is negligible
- When the transaction is submitted via a private mempool (Flashbots) that does not allow delayed execution

## Missing Slippage Protection (29 findings, mixed)

*Detection Heuristics:*
1. Search for swap calls where `amountOutMin` or equivalent is set to `0` or a hardcoded small value
2. Look for `router.swapExactTokensForTokens` / `swapExactTokensForETH` with `0` as the minimum output
3. Check if vault settlement/redemption functions compute minimum amounts automatically -- verify the computation is correct
4. Identify bridge/cross-chain transfers where slippage on the destination is not user-controllable
5. Verify that slippage tolerance parameters account for token decimal differences between assets
6. Check if single-sided liquidity operations (add/remove one token) have proper minimum output enforcement

*False Positives:*
- When the function is only callable by a trusted keeper/admin who sets slippage parameters off-chain
- When the swap is between two pegged assets (e.g., USDC/USDT) with negligible price deviation
- When the slippage protection is enforced at a higher level in the call stack
- When the function operates on a private/dark pool where sandwich attacks are not possible

## Oracle Stale Price and Price Manipulation (11 findings, mixed)

*Detection Heuristics:*
1. Search for `latestAnswer()` usage -- this is Chainlink's deprecated function with no round metadata
2. For `latestRoundData()`: verify that the return values include checks for `updatedAt` freshness (`block.timestamp - updatedAt < MAX_STALENESS`), `answeredInRound >= roundId`, and `answer > 0`
3. Check if the protocol uses Chainlink's `minAnswer`/`maxAnswer` circuit breakers -- prices at these bounds indicate a broken feed
4. On L2 deployments (Arbitrum, Optimism), verify that the Sequencer Uptime Feed is consulted before trusting oracle data
5. For TWAP/spot price oracles, check if the observation window is long enough to resist single-block manipulation
6. Look for `balanceOf`-based pricing -- this is always manipulable via flash loans

*False Positives:*
- When the oracle is only used for non-critical display purposes
- When staleness is acceptable within the protocol's design parameters (e.g., very long epochs)
- When multiple independent oracle sources are aggregated with fallback logic
- When the protocol explicitly handles stale prices by pausing operations

## Reentrancy (21 findings, mixed)

*Detection Heuristics:*
1. Identify all external calls: `call`, `transfer`, `send`, `safeTransfer`, `safeTransferFrom`, and any callback-capable token interactions (ERC777, ERC721, ERC1155)
2. Check if any state variable writes occur AFTER the external call within the same function
3. Verify whether `nonReentrant` (or equivalent mutex) is applied to the function AND all other entry points that share the same state
4. For cross-function reentrancy: check if a different function that modifies shared state can be called during the callback
5. For read-only reentrancy: check if external protocols read view functions of the contract during a callback window where state is temporarily inconsistent (e.g., Balancer pool joins/exits)
6. Check if ERC777 tokens or tokens with transfer hooks are supported -- these enable reentrancy through `tokensReceived` callbacks

*False Positives:*
- When the external call target is a trusted, immutable contract with no callback capability
- When all state changes are completed before the external call (proper Checks-Effects-Interactions pattern)
- When `nonReentrant` modifier covers all relevant entry points sharing the same state
- When the token involved is a standard ERC20 with no transfer hooks
- When the reentered function reads only immutable or already-finalized state

## Reward Distribution and Accounting Errors (54 findings, mixed)

*Detection Heuristics:*
1. Check if reward accumulator variables (`rewardPerToken`, `accumulatedRewardsPerShare`) are updated before any stake/unstake operation
2. Look for cached reward variables that are set but never reset to zero after claiming
3. Verify that `unstake` reduces the user's share count, not the total pool's share count
4. Check if removing a reward token from the active set makes unclaimed balances irretrievable
5. Look for reward distribution functions that skip epochs when `totalStaked == 0`, potentially losing rewards
6. Verify that reward-per-token calculations use sufficient precision to avoid rounding to zero for small reward rates
7. Check if `claimed` mappings are set to the correct value (not `accumulatedPerShare * balance` instead of `+= due`)

*False Positives:*
- When cached rewards are intentionally designed to persist across claims (e.g., vesting schedules)
- When reward token removal includes a grace period for users to claim
- When the "total shares" deletion is intentional to reset the pool (e.g., epoch-based systems)
- When the precision loss in reward-per-token is bounded to dust amounts

## Rounding and Precision Loss (43 findings, mixed)

*Detection Heuristics:*
1. Search for division operations followed by multiplication within the same expression or function
2. Identify hardcoded decimal assumptions (e.g., `1e18`, `1e6`) and verify they match all supported token decimals
3. Check reward-per-share or exchange-rate calculations where small numerators divided by large denominators can round to zero
4. Look for `unchecked` blocks around arithmetic that could silently lose precision
5. Verify that price calculations handle tokens with different decimals (e.g., `priceFeed.decimals()` is accounted for)
6. Check if rounding direction favors the protocol or the user -- rounding should favor the protocol to prevent extraction

*False Positives:*
- When the precision loss is bounded to dust amounts (less than 1 wei of value) and cannot be amplified
- When the protocol explicitly rounds in the protocol's favor and the loss per user is negligible
- When scaling factors are large enough that truncation error is immaterial
- When the calculation is only used for display purposes, not for token transfers

## Signature and Message Replay Attacks (6 findings, medium)

*Detection Heuristics:*
1. Check if signature hashes include `block.chainid` or a chain-specific domain separator
2. Look for EIP-712 domain separators computed in the constructor with hardcoded `chainid` -- these become stale after forks
3. Verify that a nonce or used-signature mapping prevents the same signature from being submitted twice
4. For Merkle proof-based minting: check if proofs can be reused across multiple transactions below a per-wallet cap
5. Check if `ecrecover` return value is validated against `address(0)` (zero return indicates invalid signature)
6. For account abstraction (EIP-4337): verify that `UserOperation` hash includes chain ID per the standard

*False Positives:*
- When per-address mint caps or nonces effectively prevent economically meaningful replay
- When the protocol is deployed on only one chain with no plans for multi-chain deployment
- When the domain separator is recomputed dynamically using `block.chainid` on each call
- When the signed message includes a unique, non-reusable identifier (e.g., order ID, unique nonce)

## State Desynchronization and Missing State Updates (46 findings, mixed)

*Detection Heuristics:*
1. Identify all functions that modify real token/ETH balances and verify corresponding internal tracking variables are updated
2. Look for `delete` or direct assignment of state variables where increment/decrement should be used
3. Check deposit/withdraw/transfer functions for hooks or callbacks that should update reward state but do not
4. Verify that bridge/cross-chain operations update both source and destination accounting
5. Look for `bringBack`, `rescue`, `recover` functions that move assets without updating tracking variables
6. Check if config update functions (`setXXX`) properly account for already-accrued values before resetting

*False Positives:*
- When the "missing update" is to a non-critical display variable with no downstream effects
- When the state is reconciled in a subsequent mandatory call before it can be exploited
- When the function is only callable by a trusted admin who manually reconciles state
- When the internal tracking is intentionally pessimistic (underestimates assets) as a safety margin

## Unsafe ERC20 Approval Patterns (9 findings, mixed)

*Detection Heuristics:*
1. Search for `token.approve(spender, amount)` calls where `amount > 0` and no prior `approve(spender, 0)` call is made
2. Check if the approved token could be USDT or other tokens that revert on non-zero to non-zero approval changes
3. Look for `approve` calls where the spender address is user-controlled or derived from untrusted input
4. Verify if `safeApprove` from OpenZeppelin's SafeERC20 is used -- note that even `safeApprove` requires resetting to zero first
5. Check for max approvals (`type(uint256).max`) to external routers that may be upgradeable or user-specified

*False Positives:*
- When the approved token is known to not require zero-reset (e.g., standard OpenZeppelin ERC20)
- When the allowance is always fully consumed in the same transaction, so no leftover exists
- When the spender is a hardcoded, immutable, trusted contract address
- When the protocol only supports a curated list of tokens known to behave normally with `approve()`
