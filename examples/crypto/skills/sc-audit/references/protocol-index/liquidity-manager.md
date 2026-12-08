# liquidity-manager

Detection heuristics and false positives per bug category, from audit findings on liquidity-manager protocols. See README.md for the source.

## Insufficient Access Control (23 findings, mixed)

*Detection Heuristics:*
1. Search for `external` or `public` functions that modify state, transfer tokens, or grant approvals
2. Check whether these functions have access control modifiers (`onlyOwner`, `onlyRole`, `requiresAuth`, custom modifiers)
3. Verify that functions accepting an address parameter don't use it as the sole authorization check (e.g., `require(user == beneficiary)` where `user` is caller-supplied)
4. Look for admin functions without parameter bounds (fee rates, withdrawal limits) that could be set to extreme values
5. Check if whitelisting/blacklisting mechanisms can be bypassed by adding then removing entries in a specific order
6. Verify that `initializer` functions can only be called once and by the deployer

*False Positives:*
- When the function is intentionally permissionless by design (e.g., public liquidation functions)
- When access control is enforced at a higher layer (e.g., proxy or diamond pattern)
- When the owner is a well-secured multisig or timelock with appropriate governance
- When the function only reads state or emits events without modifying balances

## Cross-Chain Bridge and Messaging Vulnerabilities (64 findings, mixed)

*Detection Heuristics:*
1. Verify that byte offsets in cross-chain message encoding/decoding are consistent between source and destination
2. Check that gas budgets account for both execution AND fallback paths on the remote chain
3. Verify that bridge-specific chain IDs are used (not EVM chain IDs) when the bridge has its own ID scheme
4. Look for missing access control on retry/redeem functions that could be front-run
5. Check if failed cross-chain messages have recovery paths that return funds to users
6. Verify that token decimal normalization is correct when bridging between chains with different decimal standards

*False Positives:*
- When the cross-chain messaging layer handles retries automatically with built-in gas management
- When the protocol only operates on a single chain (no actual cross-chain messages)
- When byte offsets are tested extensively with integration tests covering all message types
- When gas estimation includes sufficient buffer for worst-case execution

## Denial of Service via Resource Exhaustion (46 findings, mixed)

*Detection Heuristics:*
1. Search for `for` or `while` loops where the upper bound depends on a dynamic storage array length
2. Check if any user or external actor can increase the size of the iterated collection without proportional cost
3. Look for external calls (transfers, callbacks) inside loops that can individually revert
4. Identify critical functions (withdrawal, liquidation, settlement) that require full-collection iteration
5. Check if there is a pagination mechanism or batch-processing alternative
6. Verify that `view` functions iterating large collections are not called by on-chain transactions (only off-chain)

*False Positives:*
- When the collection size is bounded by a reasonable constant (e.g., maximum 10 positions)
- When pagination or batch processing is implemented, allowing work to be split across transactions
- When the cost to add items to the collection is high enough to make griefing economically infeasible
- When the iteration is in a `view` function only called off-chain (no gas limit concern)

## ERC-4626 Vault Implementation Flaws (14 findings, mixed)

*Detection Heuristics:*
1. Check if the vault's first deposit path allows depositing a trivially small amount (e.g., 1 wei)
2. Verify that `totalAssets()` includes direct token transfers (donations) to the vault address
3. Check all EIP-4626 view functions (`maxDeposit`, `maxMint`, `maxWithdraw`, `maxRedeem`) against the specification -- they must return 0 when the operation would revert
4. Look for `previewDeposit`/`previewRedeem` calculations that can produce 0 shares or divide by zero
5. Check if `totalAssets` and `totalSupply` can become desynced (e.g., through asset locking, fee accrual, or direct transfers)
6. Verify that `convertToShares` and `convertToAssets` round in the correct direction (favoring the vault)

*False Positives:*
- When the vault enforces a minimum initial deposit that prevents share price manipulation
- When a virtual offset is used in share calculations (e.g., OpenZeppelin's ERC4626 with `_decimalsOffset`)
- When the vault is not intended to be integrated by third-party protocols that rely on EIP-4626 compliance
- When `maxWithdraw` returning non-zero during a pause is intentional and documented

## Fee and Royalty Distribution Errors (25 findings, mixed)

*Detection Heuristics:*
1. Trace fee flow: verify fees are collected exactly once (not double-counted from both parties)
2. Check if fee recipient arrays have bounds and validate against zero addresses
3. Verify that admin-settable fee rates have upper bounds preventing 100% fees
4. Look for ERC-2981 `royaltyInfo()` calls and verify the returned values are validated
5. Check if protocol fees accumulated in contracts have corresponding withdrawal functions
6. Verify that swap fees in buy/sell operations are borne by the correct party

*False Positives:*
- When double-fee is intentional (explicit buyer fee + seller fee by design)
- When fee caps are enforced at a different layer (marketplace rules, frontend validation)
- When trapped fees are intentionally burned or used as protocol-owned liquidity
- When royalty recipients are set by trusted contract deployers and cannot be changed

## Fund and Token Lock Vulnerabilities (34 findings, mixed)

*Detection Heuristics:*
1. Trace all fund inflow paths and verify each has a corresponding outflow/withdrawal mechanism
2. Check if excess `msg.value` is refunded to the sender after operations
3. Look for multi-step operations where failure at step N leaves tokens from steps 1..N-1 in limbo
4. Verify that bridge/cross-chain operations have recovery or refund mechanisms for failed destination execution
5. Check if reward/fee accrual to NFTs or positions handles the case where the position is burned or deleted
6. Look for `payable.transfer()` or `send()` that can fail silently or revert, preventing fund release

*False Positives:*
- When locked funds can be recovered by an admin/governance rescue function
- When the "locked" state is temporary and resolves through normal protocol operation (e.g., next epoch)
- When excess tokens are intentionally treated as protocol revenue
- When the recipient is always an EOA (not a contract), making transfer failures impossible

## Governance and Voting Mechanism Flaws (54 findings, mixed)

*Detection Heuristics:*
1. Check if checkpoint writes on the same block overwrite or accumulate -- overwriting loses intermediate state
2. Verify that delegation changes properly remove the old delegatee's voting power before adding to the new one
3. Look for governance parameters that use `totalSupply()` at execution time rather than snapshotted values
4. Check if voting power can be obtained and used within a single transaction (flash loan attack)
5. Verify that `_writeCheckpoint` handles the zero-checkpoints edge case correctly
6. Check if vote escrow / NFT-based voting correctly handles token burns, transfers, and merges

*False Positives:*
- When same-block checkpoint overwrites are intentional to prevent flash loan attacks (only final state matters)
- When governance uses a timelock that provides sufficient review period for malicious proposals
- When `totalSupply` is relatively stable and manipulation would require unreasonable capital
- When delegation is one-time and non-revocable by design

## Incorrect State Accounting and Bookkeeping (22 findings, mixed)

*Detection Heuristics:*
1. Trace all paths that modify accounting variables and verify they are updated consistently
2. Check if fees/costs are applied both as additions and subtractions in the same flow (double-counting)
3. Verify that increment/decrement operations on tracking variables are paired correctly
4. Look for state variables that can be modified by multiple functions without proper synchronization
5. Check cross-chain accounting: verify that gas/fee budgets are not consumed on both source and destination chains
6. Verify that share/asset ratios remain correct through all operations (deposits, withdrawals, locks, unlocks)

*False Positives:*
- When apparent double-counting is intentional (e.g., fee is charged to both buyer and seller by design)
- When the tracking variable is informational only and not used in critical calculations
- When the accounting discrepancy is bounded and dust-level (< 1 wei per operation)
- When external arbitrage mechanisms keep the accounting in balance

## Insufficient Input Validation (21 findings, mixed)

*Detection Heuristics:*
1. Check all external/public function parameters for require/revert statements validating inputs
2. Look for `ecrecover` calls without checking the return value for `address(0)`
3. Verify that `msg.value` is validated against the actual cost in payable functions
4. Check that array parameters used together have matching length validation
5. Look for destination addresses used in transfers/bridges without zero-address checks
6. Verify that return values from `.call()`, `.delegatecall()`, and external function calls are checked

*False Positives:*
- When validation is performed at a higher layer (e.g., router validates before calling the inner function)
- When `address(0)` is a valid and intentional parameter value (e.g., representing native ETH)
- When array length mismatches cause a natural revert from out-of-bounds access (though this is poor UX)
- When the function is internal and all callers are verified to pass valid inputs

## Liquidation Logic Flaws (23 findings, mixed)

*Detection Heuristics:*
1. Compare the maximum borrowing ratio with the liquidation threshold -- if they are equal or overlap, immediate liquidation is possible
2. Check if liquidation functions can revert due to external call failures (oracle, token transfers, callbacks)
3. Verify that liquidation penalty calculations do not overflow or double-charge
4. Look for state transitions that can make positions un-liquidatable (status changes blocking liquidation path)
5. Check if borrowers can choose collateral or revenue contract addresses that block liquidation
6. Verify sandwich attack resistance in liquidation price determination

*False Positives:*
- When the protocol intentionally allows borrowing up to 100% LTV with liquidation as the expected outcome
- When the oracle is highly reliable and the liquidation buffer is provided by the oracle's price safety margin
- When unliquidatable positions are handled by a separate insolvency/socialized loss mechanism
- When the liquidation function has a fallback path that handles reverts gracefully

## Arithmetic and Precision Errors (45 findings, mixed)

*Detection Heuristics:*
1. Search for `unchecked` blocks containing subtraction operations and verify the operands are always safe
2. Look for casts from `int256` to `uint256` (or vice versa) without checking for negative values
3. Identify division operations and check if they occur before multiplication in the same expression
4. Check decimal handling: look for hardcoded decimal values (e.g., `1e8`, `1e18`) vs. dynamic `decimals()` calls
5. Verify fee/reward calculations don't double-count by both adding to cost and subtracting from payout
6. Check `SafeCastLib.toUint128()` or similar narrowing casts that can revert on large values from upstream bugs

*False Positives:*
- When `unchecked` subtraction is preceded by a `require(a >= b)` check
- When precision loss is intentionally accepted and documented (e.g., dust amounts below 1 wei)
- When the signed-to-unsigned cast is correct because the value is guaranteed positive by the swap direction
- When division-before-multiplication is mitigated by using sufficiently large scaling factors

## Non-Standard ERC-20 Token Handling (6 findings, mixed)

*Detection Heuristics:*
1. Search for `transferFrom` calls where the `amount` parameter is used directly in accounting without measuring actual received balance
2. Check if the protocol documents which tokens are supported -- if "any ERC-20," then fee-on-transfer must be handled
3. Look for `balanceOf()` calls that assume balance equals sum of recorded deposits
4. Verify that the protocol handles the case where `transfer(amount)` results in fewer than `amount` tokens arriving
5. Check if rebasing tokens (stETH, AMPL, aTokens) are explicitly excluded or correctly handled
6. Look for `safeApprove` patterns that will fail with USDT-like tokens requiring zero-first approval

*False Positives:*
- When the protocol explicitly restricts accepted tokens to a known whitelist that excludes fee-on-transfer tokens
- When the token address is immutable and verified to be a standard ERC-20
- When balance-before/after measurement is already implemented
- When the protocol documents that fee-on-transfer and rebasing tokens are not supported

## Oracle and Price Feed Vulnerabilities (22 findings, mixed)

*Detection Heuristics:*
1. Find all `latestRoundData()` calls and verify that `answeredInRound >= roundID` is checked
2. Verify that `updatedAt` or `timeStamp` is compared against a maximum staleness threshold (e.g., `block.timestamp - updatedAt < 1 hours`)
3. Check that the price return value is validated as positive and non-zero
4. Verify that `priceFeed.decimals()` is dynamically queried and correctly used in arithmetic (not hardcoded to 8 or 18)
5. Look for oracle prices used in liquidation paths without circuit breaker or sanity bounds
6. Check if multiple oracle sources are composed without proper decimal normalization between them

*False Positives:*
- When the protocol exclusively uses feeds known to have a fixed decimal count and this is well-documented
- When a secondary oracle or fallback mechanism exists that catches stale/invalid prices
- When the staleness check is intentionally relaxed for infrequently-updated feeds (with documented rationale)
- When price bounds are enforced at a different layer in the system

## Reentrancy Exploits in Liquidity Management Protocols (67 findings, mixed)

*Detection Heuristics:*
1. Identify all external calls: `transfer()`, `safeTransfer()`, `call()`, `sendOutTokenOrETH()`, callback hooks
2. Check if any state-modifying operations (storage writes, balance updates, `delete`) occur AFTER the external call
3. Verify whether a `nonReentrant` modifier or equivalent mutex lock is applied to the function
4. Check if the token involved could trigger callbacks (ERC-777, ERC-721 `safeTransferFrom`, or custom tokens with transfer hooks)
5. For cross-function reentrancy, check if multiple functions share mutable state that can be exploited via re-entry through a different function
6. Verify that balance-based checks use post-transfer snapshots rather than pre-cached values

*False Positives:*
- When the external call target is a trusted, immutable contract with no callback mechanism
- When all state changes are completed before any external call (correct CEI pattern)
- When a `nonReentrant` modifier is correctly applied to all entry points sharing mutable state
- When the token is a standard ERC-20 with no transfer hooks (though future token upgrades may add them)
- When the function is `view`/`pure` and cannot modify state

## Reward and Staking Distribution Vulnerabilities (38 findings, mixed)

*Detection Heuristics:*
1. Check if new depositors' `userRewardPerTokenPaid` is initialized to the current `rewardPerToken` on deposit
2. Look for reward notification functions that can be called repeatedly to dilute the reward rate
3. Verify that reward token minting/distribution handles supply cap edge cases gracefully
4. Check if reward claiming functions prevent same-block or duplicate claims
5. Look for sandwich opportunities around reward accrual or distribution functions
6. Verify that gauge/reward epoch transitions handle the gap between epochs correctly (no lost rewards)

*False Positives:*
- When the protocol intentionally allows new depositors to share in undistributed rewards (pro-rata by design)
- When `notifyRewardAmount` has access control that prevents griefing
- When reward distribution is handled off-chain with Merkle proofs (not susceptible to on-chain timing attacks)
- When minimum deposit/stake duration prevents instant deposit-claim-withdraw attacks

## Slippage and MEV Exploitation (63 findings, mixed)

*Detection Heuristics:*
1. Search for `slot0()` calls and trace where the returned `sqrtPriceX96` is used -- if used as a swap price limit, it is manipulable
2. Check all Uniswap/AMM interactions for hardcoded `0` values in `amount0Min`, `amount1Min`, or `amountOutMinimum` parameters
3. Look for `deadline: block.timestamp` or missing deadline parameters in swap/liquidity calls
4. Identify publicly callable functions that change exchange rates or token balances (premium accrual, reward distribution, `gulp`) that can be sandwiched
5. Check `rebalance` or `rerange` functions that withdraw and re-deposit liquidity without slippage parameters
6. Verify that user-facing deposit/withdraw functions accept and enforce caller-specified minimum output amounts

*False Positives:*
- When `slot0` is used only for non-financial purposes (e.g., logging or display)
- When the protocol operates on a private mempool or uses commit-reveal schemes
- When slippage protection is enforced at a higher layer (e.g., the router contract wrapping the vulnerable function)
- When the swap amount is trivially small and sandwich profit would not cover gas costs
- When the function is access-controlled (only callable by trusted operators who set appropriate parameters)

## Token Approval and Allowance Vulnerabilities (21 findings, mixed)

*Detection Heuristics:*
1. Search for `safeApprove` calls and check if they could be called when existing allowance is non-zero
2. Look for `approve(address, type(uint256).max)` where the spender address comes from user input or calldata
3. Check if approval is reset to zero after operations that may not consume the full allowance
4. Verify that token approval functions have proper access control (not callable by arbitrary addresses)
5. Look for approval patterns where the same spender may receive multiple approvals across transactions
6. Check for USDT-specific handling (USDT requires setting allowance to 0 before a new non-zero approval)

*False Positives:*
- When the approved address is a hardcoded, immutable, trusted protocol contract
- When the operation always consumes the exact approved amount (no residual)
- When `forceApprove` or `safeIncreaseAllowance` is used instead of `safeApprove`
- When the token is known to not require zero-first approval (standard ERC-20 without USDT-like behavior)
