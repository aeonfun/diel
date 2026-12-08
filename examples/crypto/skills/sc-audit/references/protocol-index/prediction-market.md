# prediction-market

Detection heuristics and false positives per bug category, from audit findings on prediction-market protocols. See README.md for the source.

## Access Control and Visibility Misconfiguration (4 findings, high)

*Detection Heuristics:*
1. Audit all `public` and `external` functions for whether they should be restricted to `internal`, `private`, or gated by access control modifiers
2. Check registration/enrollment functions to verify they validate the relationship between `msg.sender` and the entity being registered
3. Look for functions that modify critical protocol state (clearing mappings, updating thresholds, changing configuration) without role-based access control
4. Search for constructor/initializer parameters that accept arbitrary contract addresses without validating them against a factory or registry
5. Verify that sensitive operations require the affected party's consent (signature, direct call from their address)

*False Positives:*
- When the public function is intentionally designed as a permissionless protocol operation (e.g., liquidation triggers)
- When downstream logic naturally prevents unauthorized callers from causing harm
- When the function is in a contract that is only deployed by a trusted factory and never exposed to arbitrary callers
- When the registered entity (wallet, validator) has no way to affect the registering user's funds or operations

## ERC777 / Token Hook Reentrancy and Denial of Service (7 findings, high)

*Detection Heuristics:*
1. Search for `transfer()` or `send()` calls on ERC777/ERC777-like token contracts where the recipient is user-controlled
2. Check if the token contract implements `callRecipient` or `callSender` hooks that delegate execution to external contracts
3. Verify whether state modifications occur after the external token transfer call (CEI violation)
4. Look for critical protocol flows (dispute resolution, order matching, fund withdrawal) where a single revert in a token hook can block the entire operation
5. Check for `burn()` functions that trigger `tokensToSend` hooks on the token holder

*False Positives:*
- When the token does not implement ERC777 hooks (pure ERC20 transfers)
- When the recipient address is hardcoded or restricted to known, trusted contracts
- When the protocol uses a reentrancy guard that prevents recursive calls
- When the token explicitly uses `sendNoHooks` or `trustedTransfer` methods that bypass hook execution

## Incorrect Fee and Reward Accounting (5 findings, mixed)

*Detection Heuristics:*
1. Search for fee/reward mapping assignments using `=` instead of `+=` in functions called multiple times per lifecycle
2. Check that when fees are split between parties, all portions are correctly handled during edge cases (market invalidation, early termination)
3. Verify that total/aggregate tracking variables are updated symmetrically with individual balances (incremented on deposit, decremented on withdrawal)
4. Look for market finalization/invalidation paths that redirect creator fees but leave affiliate fees claimable
5. Check for arithmetic operations on fee amounts that could result in underflow when state transitions change the expected balance

*False Positives:*
- When the fee assignment using `=` is intentionally a one-time-per-address operation (not expected to accumulate)
- When the total tracking variable is explicitly intended to track a different metric (e.g., pre-finalization total vs. running total)
- When the protocol explicitly documents that affiliate fees are exempt from invalidation penalties
- When the function is only callable once per market lifecycle (making overwrite vs. accumulate equivalent)

## Insufficient Input Validation (6 findings, mixed)

*Detection Heuristics:*
1. Identify public/external functions that accept address parameters and use them to make external calls or delegate trust decisions
2. Check if address parameters are validated against a known registry or whitelist before use
3. Look for lookup/mapping accesses that return default values (zero address, zero amount) without reverting on missing keys
4. Verify that arithmetic parameters (numerator, denominator, amounts) are validated for boundary conditions (zero, overflow, underflow)
5. Check if contract order types or special cases bypass validation checks that apply to normal paths

*False Positives:*
- When the calling function is restricted to trusted callers (e.g., `onlyOwner`, internal-only access)
- When the downstream logic naturally reverts on invalid inputs (e.g., calling a function on address(0) reverts)
- When the parameters are derived from on-chain state rather than user input
- When a separate validation layer (e.g., a proxy or router) sanitizes inputs before reaching the vulnerable function

## Missing Event Emission and Off-Chain Data Inconsistency (5 findings, medium)

*Detection Heuristics:*
1. Search for state-modifying functions (especially `public`/`external`) that do not contain `emit` statements
2. Check if events are emitted before the final state is computed (especially in batch/multi-step operations)
3. Verify that event parameters reflect the actual post-execution state, not pre-computed estimates
4. Look for boolean flags or phase transitions that affect protocol behavior but lack corresponding events
5. Compare the set of emitted events against the set of state changes in each function to find gaps

*False Positives:*
- When the state change is purely internal bookkeeping with no off-chain relevance
- When a parent function emits a comprehensive event that covers the child function's state changes
- When the protocol is designed for on-chain-only consumption with no off-chain indexing requirements
- When the missing event is for a view/getter function that does not modify state

## Signature Replay and Theft (3 findings, high)

*Detection Heuristics:*
1. Search for `ecrecover` usage and check if the signed hash includes `msg.sender`
2. Verify that signed messages include the target contract address (`address(this)`) to prevent cross-contract replay
3. Check if signatures are submitted in public transactions where they can be observed and front-run
4. Look for registration/enrollment functions where the beneficiary is derived from `msg.sender` rather than being part of the signed payload
5. Verify that nonce/salt mechanisms prevent replay but also check that the same salt namespace is not shared across contract instances

*False Positives:*
- When the function is only callable by the signer themselves (signature is inherently bound to caller)
- When the signed payload includes a domain separator with chain ID and contract address (EIP-712 compliant)
- When the signature is submitted through a private/protected channel (not visible in public mempool)
- When the key/credential being registered has no value if associated with the wrong address

## State Inconsistency After Lifecycle Transitions (4 findings, high)

*Detection Heuristics:*
1. Identify lifecycle transition functions (fork, disavow, migrate, finalize) and verify all related state variables are reset or updated consistently
2. Search for public functions that modify critical thresholds or parameters and check if they are callable during phases where those values should be immutable
3. Look for state variables that represent relationships between entities (e.g., dispute crowdsourcer for tentative outcome) and verify they are updated when the relationship changes
4. Check arithmetic operations that depend on time-based or phase-based assumptions and verify they handle out-of-order calls
5. Map all state transitions in the protocol lifecycle and verify that each transition updates the complete set of dependent variables

*False Positives:*
- When the stale state variable is never read or used in the new phase
- When the lifecycle transition is atomic and cannot be observed in an intermediate state
- When the parameter update function is intentionally callable during all phases by design
- When SafeMath or checked arithmetic is used, converting the underflow from a silent error to a revert (still a DoS, but not a value corruption)

## Unsafe ERC20 Token Transfers (3 findings, mixed)

*Detection Heuristics:*
1. Search for direct calls to `.transfer()` and `.transferFrom()` on ERC20 token interfaces without using a safe wrapper library
2. Check if the contract handles tokens that may not return a boolean value (USDT, BNB, and other non-standard tokens)
3. Look for contracts that send native tokens (ETH) to external addresses or protocols but lack `receive()` or `fallback()` functions
4. Verify that zone/intermediary contracts that interact with marketplaces can accept native token refunds
5. Check for `if (!token.transfer(...))` patterns that will revert on non-compliant tokens before reaching the error handling

*False Positives:*
- When the protocol exclusively uses a known, fully-compliant ERC20 token (e.g., DAI, USDC with known behavior)
- When the contract is never expected to receive native token refunds
- When a separate adapter/wrapper contract handles the token interaction
- When the Solidity version used does not check return data size (pre-0.5.0)
