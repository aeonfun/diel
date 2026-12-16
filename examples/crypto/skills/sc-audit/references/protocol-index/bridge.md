# bridge

Detection heuristics and false positives per bug category, from audit findings on bridge protocols. See README.md for the source.

## Access Control Misconfiguration (51 findings, mixed)

*Detection Heuristics:*
1. Identify all functions that modify critical state (balances, roles, addresses, paused state)
2. Check for missing `onlyOwner`, `onlyAdmin`, or custom access control modifiers
3. Look for one-time-set patterns without deployer-based protection
4. Verify that privileged role assignments cannot be front-run
5. Check if admin roles can be revoked/removed and if removal has cascading effects
6. Look for functions callable by anyone that should be restricted

*False Positives:*
- When the function is intentionally permissionless by design (e.g., permissionless liquidations)
- When access control is handled by a proxy or external contract
- When the function has no security-relevant side effects

## Arithmetic and Precision Errors (47 findings, mixed)

*Detection Heuristics:*
1. Look for division operations that occur before multiplication in the same expression
2. Check `unchecked` blocks for potential overflow/underflow in non-trivial arithmetic
3. Verify that rounding direction is consistent with security requirements (round against the user)
4. Look for operations mixing different decimal precisions without normalization
5. Check if intermediate calculations can exceed uint256 bounds
6. Verify that fee calculations, reward distributions, and exchange rates handle edge cases (zero supply, very small amounts)

*False Positives:*
- When unchecked arithmetic is intentionally used with wraparound semantics (e.g., counters)
- When the precision loss is negligible relative to the amounts involved
- When rounding direction is intentionally chosen for a specific protocol design reason

## Cross-Chain Message Replay (11 findings, mixed)

*Detection Heuristics:*
1. Identify cross-chain message handling functions (relayers, bridges, executors)
2. Check if the signed payload includes `block.chainid` or an equivalent domain identifier
3. Verify that processed message IDs / nonces are tracked and cannot be re-submitted
4. Look for signature validation that omits chain-specific context (EIP-712 domain separator)
5. Check if the same signature can be valid on multiple chains where the contract is deployed

*False Positives:*
- When EIP-712 domain separator is correctly used with chainId and verifyingContract
- When messages are consumed through a verified bridge that already enforces uniqueness (e.g., LayerZero nonce)
- When the contract is intentionally deployed to only one chain

## Denial of Service (46 findings, mixed)

*Detection Heuristics:*
1. Find loops that iterate over dynamic arrays or mappings that can grow unboundedly
2. Check if external calls within loops can cause cascading failures
3. Look for griefing vectors where a small cost to the attacker blocks large operations
4. Identify rate limiting / queue activation that applies globally rather than per-user/per-token
5. Check if Safe/multisig threshold updates can brick the contract
6. Look for fee processing or batch operations that iterate without pagination

*False Positives:*
- When loops are bounded by a constant or reasonably small configuration value
- When individual failures in a batch are handled gracefully (try/catch)
- When the DOS condition requires unrealistic economic cost from the attacker

## ERC4626 Vault Share Issues (24 findings, mixed)

*Detection Heuristics:*
1. Check if the vault has protection against first-depositor share inflation (virtual shares/assets)
2. Look for `deposit()` / `mint()` / `withdraw()` / `redeem()` parameter confusion
3. Verify that `totalAssets()` cannot be manipulated by direct token transfers
4. Check if `maxDeposit()` / `maxMint()` correctly reflect vault constraints
5. Look for exchange rate calculation edge cases (zero supply, zero assets)
6. Verify ERC4626 compliance: preview functions must match actual execution amounts

*False Positives:*
- When the vault enforces a minimum initial deposit that makes inflation attacks uneconomical
- When virtual shares/assets are used (OpenZeppelin's offset pattern)
- When the vault only accepts whitelisted depositors

## External Call Injection (12 findings, mixed)

*Detection Heuristics:*
1. Find all `.call()` and `.delegatecall()` with external/user-controlled parameters
2. Check if target addresses are validated against a whitelist
3. Look for function selector validation (first 4 bytes of calldata)
4. Verify that token approvals are not granted to arbitrary addresses
5. Check if executor/router contracts hold persistent token balances that could be drained
6. Look for `delegatecall` to non-whitelisted targets that could modify contract storage

*False Positives:*
- When the target address is hardcoded or immutable
- When the function is restricted to trusted admin roles
- When the contract holds no tokens and the call cannot modify critical state

## Flow Rate and Rate Limiting (25 findings, medium)

*Detection Heuristics:*
1. Check if rate limiting mechanisms affect all users globally when triggered by one user
2. Look for per-transaction size limits that complement flow rate limits
3. Verify that rate limit activation cannot be griefed at minimal cost
4. Check if rate limit configurations are regularly updated to reflect token price changes
5. Look for alternative code paths that bypass the rate limiting logic
6. Verify that large transfer thresholds are properly calibrated

*False Positives:*
- When global rate limiting is a deliberate security choice for emergency scenarios
- When the cost to trigger the rate limit exceeds potential griefing benefit
- When rate limits are only used for monitoring, not enforcement

## Funds Locked in Contracts (79 findings, mixed)

*Detection Heuristics:*
1. Identify contracts that receive tokens or ETH (have `receive()` / `fallback()`)
2. Check if failed cross-chain operations have a refund or recovery mechanism
3. Look for intermediate contracts (executors, relayers) that hold tokens temporarily
4. Verify that all token transfer paths have error handling with user refunds
5. Check if emergency withdrawal / rescue functions exist for stuck tokens
6. Look for hardcoded addresses that may prevent token recovery if changed externally

*False Positives:*
- When tokens are intentionally held in escrow with a guaranteed release mechanism
- When a separate admin rescue function exists and is properly access-controlled
- When the protocol is designed to accumulate fees without redistribution

## Gas Limit and Estimation Issues (33 findings, mixed)

*Detection Heuristics:*
1. Look for `gasleft()` comparisons that do not account for the 1/64 rule (multiply expected gas by 64/63)
2. Check if user-supplied gas limits are validated against reasonable bounds
3. Verify that cross-chain gas estimation accounts for destination chain constraints
4. Look for operator/relayer compensation that does not account for gas price volatility
5. Check if LayerZero/Wormhole/Axelar gas parameters are correctly calculated
6. Verify that insufficient gas causes a clean revert rather than partial execution

*False Positives:*
- When gas limits are hardcoded to well-tested values for known destination chains
- When the protocol uses a gas price oracle with dynamic adjustments
- When operators voluntarily accept gas price risk as part of their economic model

## Initialization and Upgrade Flaws (11 findings, medium)

*Detection Heuristics:*
1. Check if `initialize()` uses OpenZeppelin's `initializer` modifier or equivalent guard
2. Verify that all upgradeable base contracts include `__gap` storage arrays
3. Look for `delegatecall` to user-supplied addresses that could contain `selfdestruct`
4. Check if the implementation contract's `initialize` can be called directly (not through proxy)
5. Verify storage layout compatibility between contract versions
6. Check that `_disableInitializers()` is called in the implementation constructor

*False Positives:*
- When the contract is not upgradeable and initialization happens only in the constructor
- When `__gap` is intentionally omitted because the base contract is final
- When `delegatecall` targets are whitelisted and cannot contain `selfdestruct`

## Insufficient Input Validation (91 findings, mixed)

*Detection Heuristics:*
1. Identify all external/public functions that accept address, uint256, or bytes parameters
2. Check if address parameters are validated against `address(0)`
3. Check if numeric parameters have minimum/maximum bounds
4. Verify that encoded/decoded data is validated after unpacking
5. Look for functions that forward user inputs to other contracts without sanitization
6. Check that chain IDs, token addresses, and recipient addresses are validated against whitelists

*False Positives:*
- When validation is performed in a modifier or parent contract
- When zero values are intentionally supported (e.g., clearing a configuration)
- When the function is internal and only called with pre-validated inputs

## Native ETH Handling (31 findings, mixed)

*Detection Heuristics:*
1. Find `payable` functions and verify that `msg.value` is fully accounted for
2. Check if excess ETH (msg.value minus required amount) is refunded to the sender
3. Look for inconsistent ETH/WETH handling (deposit/withdraw mismatches)
4. Verify that `receive()` / `fallback()` functions are intentional and have withdrawal mechanisms
5. Check if cross-chain fee payments properly forward `msg.value` to the messaging layer
6. Look for `.transfer()` / `.send()` usage that may fail with contracts that have gas-intensive fallbacks

*False Positives:*
- When excess ETH is intentionally collected as a fee
- When the contract is designed to hold ETH as part of its normal operation
- When WETH wrapping/unwrapping is handled atomically in the same transaction

## Non-Standard Token Handling (49 findings, medium)

*Detection Heuristics:*
1. Check if `transferFrom` return values are verified (use `safeTransferFrom` from OpenZeppelin)
2. Look for `approve()` calls that do not first reset allowance to 0 (USDT incompatibility)
3. Verify fee-on-transfer handling: compare balance before/after transfer instead of relying on amount
4. Check for decimal normalization when bridging tokens between chains with different decimals
5. Look for ERC777 compatibility issues (reentrancy via `tokensReceived`)
6. Verify that `safeTransfer` / `safeTransferFrom` is used instead of raw `transfer` / `transferFrom`

*False Positives:*
- When the protocol explicitly documents that fee-on-transfer tokens are not supported
- When only known standard tokens (e.g., WETH, DAI) are whitelisted
- When the approval target is guaranteed to consume the full allowance in the same transaction

## Oracle and Price Feed Issues (28 findings, mixed)

*Detection Heuristics:*
1. Find all Chainlink `latestRoundData()` calls and check for staleness validation
2. Verify that `price > 0` and `updatedAt` freshness checks exist
3. Check if oracle reverts are handled with try/catch to prevent cascading DOS
4. Look for TWAP implementations and verify token ordering matches the pool
5. Check if oracle-derived prices can be manipulated via flash loans
6. Verify that oracle update frequency matches the protocol's operational cadence

*False Positives:*
- When the oracle is only used for non-critical display purposes
- When a secondary oracle fallback exists
- When the protocol manually monitors and updates prices (centralized but intentional)

## Reentrancy (20 findings, mixed)

*Detection Heuristics:*
1. Find functions that make external calls (`.transfer()`, `.call()`, `.safeTransfer()`, etc.)
2. Check if state variables are updated AFTER external calls (CEI violation)
3. Look for missing `nonReentrant` modifier on state-changing functions
4. Check for ERC-777 tokens that trigger `tokensReceived` callbacks
5. Identify read-only reentrancy: view functions reading from contracts that have ongoing state changes
6. Check if Gnosis Safe modules or other callback-based systems can re-enter during execution

*False Positives:*
- When the external call target is a trusted, immutable contract with no callbacks
- When all state updates occur before external calls (CEI pattern properly followed)
- When `nonReentrant` is applied to all entry points

## Slippage and Price Manipulation (48 findings, mixed)

*Detection Heuristics:*
1. Look for swap functions without `minAmountOut` or equivalent slippage parameter
2. Check if hardcoded slippage values (e.g., `0` or `type(uint256).max`) are used
3. Verify that swap transactions include a `deadline` parameter
4. Look for AMM spot price usage (`getReserves()`) in valuation logic
5. Check if cross-chain destination swaps allow user-specified slippage tolerance
6. Identify `balanceOf`-based pricing that can be manipulated with flash loans

*False Positives:*
- When slippage is enforced at a higher level (e.g., the calling contract checks output)
- When the swap happens within a flash loan callback where price is guaranteed
- When the protocol uses TWAP oracles instead of spot prices

## State Update Inconsistency (26 findings, mixed)

*Detection Heuristics:*
1. Look for `delete` / `burn` / removal operations that do not clear all associated mappings
2. Check if counter variables (signerCount, totalSupply) are updated atomically with the operation
3. Verify that cached values (domain separator, name hash) are refreshed when dependencies change
4. Look for state variables that should be mutually consistent but are updated independently
5. Check if operations can be replayed because there is no deduplication tracking
6. Verify that "set once" patterns properly clear state when the value is unset

*False Positives:*
- When stale state has no security impact (e.g., cached display name)
- When the state is intentionally preserved for historical reference
- When the inconsistent state window is atomic within a single transaction

## Unchecked Return Values (11 findings, mixed)

*Detection Heuristics:*
1. Find all low-level `.call()`, `.send()`, `.transfer()` calls and verify return values are checked
2. Look for ERC20 `transfer()` / `transferFrom()` / `approve()` without `safeTransfer` wrappers
3. Check for boolean return values from external protocol calls that are discarded
4. Look for `return` statements that precede `require` checks (unreachable validation)
5. Verify that `.delegatecall()` return values are propagated or checked

*False Positives:*
- When using OpenZeppelin's `SafeERC20` which handles return values internally
- When the called function is known to always revert on failure (e.g., Solidity >= 0.8)
- When the return value is intentionally ignored (fire-and-forget pattern)
