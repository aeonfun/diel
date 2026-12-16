# indexes

Detection heuristics and false positives per bug category, from audit findings on indexes protocols. See README.md for the source.

## Arithmetic Overflow and Underflow (10 findings, mixed)

*Detection Heuristics:*
1. Search for explicit type casts from larger to smaller integer types: `uint128(x)`, `uint64(x)`, `int256(x)` from `uint256` -- these silently truncate in Solidity
2. Look for subtraction operations where the second operand could be larger than the first, especially in accounting logic (balances, reserves, supply tracking)
3. Check `unchecked` blocks for arithmetic that could overflow or underflow
4. For Solidity < 0.8.0, verify that all arithmetic uses SafeMath or equivalent overflow-safe libraries
5. Look for multiplication chains where intermediate results can exceed `uint256` range before being divided
6. Check loop index variables: if a `uint` index counts something that could exceed its type's max, the loop never terminates

*False Positives:*
- When Solidity >= 0.8.0 is used without `unchecked` blocks (automatic overflow/underflow checks)
- When values are bounded by prior validation (e.g., `require(a >= b)` before `a - b`)
- When the type cast is from a value that is guaranteed to fit (e.g., `uint128(x)` where `x < type(uint128).max` is enforced)
- When overflow is intentional and harmless (e.g., hash computations)

## Decimal and Precision Mismatch (16 findings, mixed)

*Detection Heuristics:*
1. Check all arithmetic involving token amounts for hardcoded decimal assumptions (e.g., dividing by `1e18` when the token might have 6 or 8 decimals)
2. Look for `preciseMul`, `preciseDiv`, or WAD-based math where inputs may not actually be in WAD precision
3. Verify that fixed-point math library functions (`expWad`, `lnWad`, `powWad`) receive inputs in their expected precision (typically 1e18)
4. Check for division operations where small numerators divided by large denominators can round to zero, allowing free tokens or zero-fee operations
5. Look for price calculations between token pairs with mismatched decimals -- the scaling factor must account for `18 - componentDecimals + quoteDecimals`
6. Search for `uint128` or smaller type casts from `uint256` values that could silently overflow

*False Positives:*
- When the protocol explicitly normalizes all token amounts to a common precision before calculations
- When only 18-decimal tokens are supported and this is enforced
- When rounding always favors the protocol (rounds up fees, rounds down payouts)
- When the magnitude of values makes precision loss negligible (e.g., rounding error < 1 wei)

## Fee-on-Transfer Token Accounting (7 findings, medium)

*Detection Heuristics:*
1. Identify all `transferFrom` calls that move tokens into the contract
2. Check whether the contract records or uses the nominal `amount` parameter directly for accounting, rather than measuring the actual balance change via `balanceOf` before and after the transfer
3. Look for swap functions where the input amount from `transferFrom` is used in output calculations without verifying actual received amount
4. Check if minimum output checks (`require(amountOut >= minAmountOut)`) use the pre-fee amount, which would pass even when the user receives fewer tokens than expected
5. Verify whether the protocol documentation or token whitelisting logic explicitly excludes fee-on-transfer tokens

*False Positives:*
- When the protocol explicitly only supports known non-fee tokens (e.g., WETH, USDC, DAI) and enforces this via a whitelist
- When the contract already uses balance-before-and-after patterns to measure actual received amounts
- When the function is internal and only called with pre-validated non-fee tokens

## Flash Loan Attack Vectors (13 findings, mixed)

*Detection Heuristics:*
1. Check if flash loan functions allow user-specified token addresses without validating them against known/whitelisted tokens
2. Look for health factor, collateral ratio, or solvency checks that can be satisfied temporarily using borrowed funds within a single transaction
3. Identify functions that transfer assets before verifying payment (implicit flash-swap vulnerability)
4. Check if flash loan fee calculations use the correct token and are collected from the right address
5. Verify that flash loan callbacks validate the return value matches the expected hash (`keccak256("ERC3156FlashBorrower.onFlashLoan")`)
6. Look for protocol fees on flash loans that should be distributed to the protocol treasury but are not

*False Positives:*
- When flash loan functions only accept whitelisted, validated token addresses
- When health/solvency checks require conditions to persist across multiple blocks (time-weighted)
- When the flash loan implementation follows ERC-3156 correctly with proper token validation
- When CEI pattern is followed and assets are transferred only after payment verification

## Front-Running and MEV Exploitation (15 findings, mixed)

*Detection Heuristics:*
1. Identify functions where execution order matters: authorization/revocation, price updates, auction bids, liquidations, token swaps
2. Check if privileged operations (like `unauthorize`) can be circumvented by the target front-running with counter-actions (like `authorize` on an accomplice)
3. Look for oracle price setter functions without commit-reveal patterns -- attackers can see pending price updates and trade ahead
4. Check for Dutch auction mechanisms where a front-runner can purchase at a favorable price by seeing others' transactions
5. Verify if recovery/cancellation mechanisms can be grief-attacked by front-running with blocking transactions
6. Look for functions that read and act on state that can be modified in the same block by a front-runner

*False Positives:*
- When transactions are submitted through private mempools (Flashbots Protect, MEV Blocker)
- When commit-reveal schemes prevent value extraction from seeing pending transactions
- When time-locks or batched execution prevent atomic front-running
- When the function's outcome is independent of execution order
- When slippage protection adequately limits extractable value

## Missing Access Controls (15 findings, mixed)

*Detection Heuristics:*
1. Search for external/public functions that modify critical state variables (controller, owner, oracle, fee parameters) without access control modifiers
2. Check if `address(0)` is a valid caller for any access-controlled function due to missing zero-address validation on the privileged role
3. Look for OpenZeppelin's `Ownable` with `renounceOwnership` still accessible -- this can permanently brick admin functionality
4. Verify that initialization functions (in proxy/upgradeable patterns) can only be called once and by the deployer
5. Check if permissioned functions use `_msgSender()` (which respects meta-transactions) when they should use `msg.sender` directly
6. Look for functions that allow a privileged role to set arbitrary addresses that then gain elevated access (indirect privilege escalation)

*False Positives:*
- When the function is intentionally permissionless by design (e.g., public liquidation functions)
- When access control is enforced at a higher level (e.g., the calling contract restricts who can invoke it)
- When `renounceOwnership` is overridden to revert
- When the system is fully decentralized and no admin functions are needed post-deployment

## Missing Transaction Deadline (4 findings, medium)

*Detection Heuristics:*
1. Search for swap, buy, sell, addLiquidity, and removeLiquidity functions that lack a `deadline` or `expiration` parameter
2. Check if AMM router calls (Uniswap, SushiSwap) pass `type(uint256).max` or `block.timestamp` as the deadline, which effectively disables the protection
3. Look for signed messages/orders that authorize financial operations without an expiration timestamp
4. Verify that all price-sensitive operations allow callers to specify a maximum acceptable execution time
5. Check if pending operations (credit loans, bids, offers) can be executed arbitrarily far in the future

*False Positives:*
- When the function is designed to be time-independent (e.g., claiming accumulated rewards)
- When slippage protection alone is sufficient to prevent value loss from delayed execution
- When the protocol operates on L2s with fast block times where mempool delays are negligible
- When signed messages include a separate `deadline` field that is validated

## Oracle Price Manipulation (23 findings, mixed)

*Detection Heuristics:*
1. Check if the protocol uses AMM spot prices (e.g., `getReserves()`, `getAmountsOut()`) for any valuation -- these are trivially manipulable within a single transaction
2. For Chainlink feeds, verify that `latestRoundData()` return values are properly validated: check `updatedAt` for staleness, `answeredInRound >= roundId`, and `price > 0`
3. Look for fallback oracle mechanisms and verify they are actually reachable -- check if primary oracle reverts are caught with try/catch
4. Examine if low-TVL pools can be used as price sources, especially for Uniswap V3 positions where attackers can create their own pools with minimal liquidity
5. Verify that oracle price deviation bounds treat upward and downward movements symmetrically
6. Check if asset removal and re-addition preserves or resets oracle state (stale prices can persist)

*False Positives:*
- When TWAP oracles with sufficiently long windows are used instead of spot prices
- When the protocol only operates on high-liquidity, well-established pairs with Chainlink feeds
- When oracle consumers implement proper circuit breakers and fallback mechanisms
- When the system uses multiple independent oracle sources with median/aggregation

## Privileged Function Abuse (12 findings, mixed)

*Detection Heuristics:*
1. Enumerate all functions with `onlyOwner`, `onlyAdmin`, or similar access modifiers and assess if they can affect user funds
2. Check if admin-settable addresses (controller, oracle, fee recipient) can be pointed to malicious contracts that drain funds
3. Look for "rescue" or "redundant withdrawal" functions that can withdraw deposited user tokens, not just accidentally sent tokens
4. Verify that critical parameter changes (fee rates, collateral factors, oracle addresses) have timelocks
5. Check if admin functions can be called multiple times when they should be one-shot (e.g., `applyCover`, `settle`)
6. Look for admin functions that can bypass pausing, timelocks, or other safety mechanisms designed to protect users

*False Positives:*
- When the protocol is explicitly designed to be fully trusted/custodial and users understand this
- When admin functions are behind a timelock + multisig governance that gives users time to exit
- When the admin power is genuinely needed for protocol operation and is properly bounded
- When "rescue" functions correctly exclude protocol-managed tokens via whitelist checks

## Reentrancy via Token Callbacks (8 findings, mixed)

*Detection Heuristics:*
1. Identify all external calls (token transfers, ETH sends, callback-triggering operations) in each function
2. Check if any state variables are modified after these external calls -- this is the classic Checks-Effects-Interactions violation
3. Look for functions that interact with user-supplied or arbitrary token addresses, as these could be ERC777 tokens with hooks
4. Check for the absence of `nonReentrant` modifiers on functions that perform external calls
5. In swap/trade functions, verify whether the quote/price calculation uses reserves that could be stale during a re-entrant call
6. For multi-step operations (register trade, then swap), check if credited amounts can be inflated by re-entering between steps

*False Positives:*
- When reentrancy guards (`nonReentrant` modifier from OpenZeppelin) are properly applied
- When only trusted, known tokens without callbacks are used (e.g., WETH, USDC)
- When state changes are completed before any external calls (proper CEI pattern)
- When the contract has no state that benefits an attacker if read during reentrancy

## Royalty and Fee Distribution Errors (13 findings, mixed)

*Detection Heuristics:*
1. Look for batch NFT purchase/sale functions that calculate royalties using an averaged or equally-divided price rather than per-item valuation
2. Check if `royaltyInfo()` is called with the correct per-item sale price reflecting the item's weight or individual value
3. Verify that royalty recipient addresses are validated (not zero address, can receive ETH/tokens)
4. Check if royalty payments within loops can cause reentrancy or allow malicious recipients to manipulate the transaction
5. Look for inconsistencies between how ERC-2981 `royaltyInfo` returns are handled versus how the protocol splits fees among multiple recipients
6. Verify that collections with non-standard `getRoyalties()` implementations are handled correctly

*False Positives:*
- When all NFTs in a collection are guaranteed to have identical value (e.g., ERC1155 fungible items)
- When the protocol only supports single-item transactions, not batch operations
- When royalty recipients are validated and whitelisted by the protocol
- When the protocol explicitly documents that uniform pricing is assumed and users accept this

## Signature Replay Attacks (6 findings, mixed)

*Detection Heuristics:*
1. Find all `ecrecover` or `ECDSA.recover` calls and trace what data is included in the signed hash
2. Check if a nonce is included in the signed message and whether it is properly incremented after each use
3. Verify that the nonce is bound to the correct entity (the signer/identity, not the caller/relayer)
4. Check if the signature includes the contract address and chain ID to prevent cross-contract and cross-chain replay
5. Look for signed messages that authorize transfers or state changes -- if the preconditions can recur (e.g., seller re-acquires an NFT), old signatures become replayable
6. For recovery/governance flows, check if cancelled or executed operations properly invalidate their signatures

*False Positives:*
- When signatures include a monotonically increasing nonce bound to the correct entity that is always incremented
- When the signed message includes a unique identifier (e.g., order hash) that is tracked in a mapping and rejected on reuse
- When the action is idempotent and replaying has no additional effect
- When EIP-712 domain separator includes chain ID and verifying contract address

## Unbounded Loops and Denial of Service (12 findings, mixed)

*Detection Heuristics:*
1. Search for `for` or `while` loops where the upper bound is a storage variable or dynamic array length that can grow over time
2. Check if the loop contains external calls, storage reads/writes, or other gas-intensive operations that compound the cost
3. Verify whether the data structure has a removal/pruning mechanism or a hard cap on its size
4. Look for functions that must iterate through the entire collection to complete (e.g., `redeemMax`, `withdrawAll`, `distributeToAll`)
5. Check if an attacker can cheaply inflate the data structure (e.g., by placing many small orders or adding entries)
6. Verify if critical protocol functions (liquidation, settlement, withdrawal) can be permanently blocked by growing the loop beyond block gas limits

*False Positives:*
- When the loop has a hard-coded upper bound or a reasonable cap enforced by the protocol
- When the data structure is only writable by trusted admins and growth is controlled
- When pagination or batch processing is available as an alternative execution path
- When the loop body has negligible gas cost (e.g., simple arithmetic on memory variables)

## Unsafe External Calls and Token Transfers (7 findings, mixed)

*Detection Heuristics:*
1. Search for `.transfer(` calls on `address payable` -- these are limited to 2300 gas and will fail for many smart contract recipients
2. Search for `.send(` calls and verify the return value is checked
3. Look for `IERC20(...).transfer()` and `IERC20(...).transferFrom()` calls without using `SafeERC20` -- some tokens (USDT, BNB) return `false` instead of reverting
4. Check if failed transfers leave the contract in an inconsistent state (e.g., balance decremented but tokens not actually sent)
5. Verify that ETH withdrawal patterns work for both EOAs and contract recipients
6. Look for withdrawal functions that block all withdrawals if one recipient's transfer fails (push vs pull pattern)

*False Positives:*
- When the recipient is guaranteed to be an EOA (though this is hard to guarantee long-term)
- When `SafeERC20.safeTransfer` is already used for all token operations
- When `.call{value: amount}("")` is used with proper return value checks
- When the protocol only interacts with well-known tokens that revert on failure (e.g., WETH, DAI)
