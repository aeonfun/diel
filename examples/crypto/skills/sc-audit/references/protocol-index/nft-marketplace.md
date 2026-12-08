# nft-marketplace

Detection heuristics and false positives per bug category, from audit findings on nft-marketplace protocols. See README.md for the source.

## Access Control and Privilege Escalation (11 findings, high)

*Detection Heuristics:*
1. Search for `external` or `public` functions that lack access control modifiers (`onlyOwner`, `onlyFactory`, `onlyRole`)
2. Check NatSpec comments for intended caller restrictions that are not enforced in code
3. Look for `transferFrom` calls where the `from` address is a function parameter (allows draining approved users)
4. Verify that admin functions have appropriate timelocks, multisig requirements, or DAO governance
5. Search for functions that modify fees, roles, or critical parameters without access restrictions
6. Check for two-step ownership transfer patterns for critical admin roles

*False Positives:*
- When the function is intentionally permissionless by design (e.g., anyone can trigger a distribution)
- When access control is enforced at a proxy/router layer rather than in the implementation
- When the affected function has no meaningful side effects without additional preconditions

## Admin Centralization Risks (4 findings, medium)

*Detection Heuristics:*
1. Search for `onlyOwner` modifiers on functions that control fees, pausing, or fund access
2. Check if the owner is a single EOA versus a multisig or governance contract
3. Look for parameter change functions without timelocks or upper/lower bounds
4. Verify that the protocol has emergency recovery mechanisms that do not rely on a single key
5. Check for governance deadlock scenarios where no action can be taken
6. Look for diamond/proxy upgrade functions controllable by a single account

*False Positives:*
- When the owner is a well-known multisig (e.g., Gnosis Safe with 3/5 signers)
- When timelocks are enforced on all parameter changes via a separate governance module
- When the protocol is in an early "guarded launch" phase with intentional central control
- When admin capabilities are limited to non-critical operations (e.g., updating metadata URIs)

## Cross-Chain Bridge Message Integrity (8 findings, mixed)

*Detection Heuristics:*
1. Search for privileged roles (watchdog, relayer, operator) that can manipulate message status without cryptographic proof
2. Check if bridge message processing validates the message origin against a trusted signal service
3. Look for failed L1->L2 transaction handling -- verify refund mechanisms exist
4. Verify that recalled/retried bridge messages properly handle token recovery
5. Check for `message.to` and `message.data` validation to prevent arbitrary contract calls
6. Look for bridge functions where `msg.value` exceeds the required amount without refund

*False Positives:*
- When the watchdog role is held by a well-secured multisig with proper monitoring
- When message verification uses merkle proofs from the source chain's state root
- When failed transactions are automatically queued for retry with the original parameters
- When the bridge only handles specific, well-defined message types (not arbitrary calls)

## ERC1155 Handling Errors (11 findings, high)

*Detection Heuristics:*
1. Search for ERC1155-related functions that iterate over `ids` arrays without considering corresponding `amounts`
2. Check royalty/fee calculations that divide by `ids.length` instead of summing quantities
3. Look for order matching logic that validates token IDs without checking for duplicates
4. Verify random selection functions account for ERC1155 quantity-weighted probabilities
5. Check ERC1155 `safeTransferFrom`/`safeBatchTransferFrom` calls for correct `amounts` arrays
6. Search for ERC1155 migration or vault operations that use `push` instead of proper mint flows

*False Positives:*
- When the protocol only supports ERC1155 tokens with quantity 1 (NFTs used as unique items)
- When duplicate token ID checking is handled in a separate validation layer
- When the protocol explicitly restricts to known ERC1155 collections with understood quantity semantics

## Excess msg.value Not Refunded (4 findings, mixed)

*Detection Heuristics:*
1. Search for `payable` functions that check `msg.value >= X` instead of `msg.value == X`
2. Verify that all ETH received via `msg.value` is either spent or refunded to `msg.sender`
3. Look for batch execution functions that accumulate costs but do not refund the difference
4. Check for bridge/cross-chain functions that estimate fees and keep the excess
5. Look for `rescueETH` or similar admin functions that can withdraw stuck ETH (indicates awareness of the issue but not a fix for users)
6. Verify that the contract does not have a `receive()` function that silently accepts ETH

*False Positives:*
- When excess ETH is intentionally treated as a tip or donation to the protocol
- When the contract has a withdraw function accessible to the original sender
- When `msg.value == X` is enforced (exact payment required)
- When the protocol only supports ERC20 payments and `payable` is not used

## Fee-on-Transfer Token Incompatibility (4 findings, medium)

*Detection Heuristics:*
1. Search for `transferFrom` calls where the transferred `_amount` is directly used to update accounting without checking actual received amount
2. Look for `deposits[user] += amount` patterns immediately after `transferFrom(sender, address(this), amount)`
3. Check if the protocol documentation mentions support for fee-on-transfer or rebasing tokens
4. Verify if the contract measures balance changes before and after transfers
5. Search for cumulative tracking variables (`totalDeposits`, `totalStaked`) that assume no transfer fees

*False Positives:*
- When the protocol explicitly restricts to non-fee-on-transfer tokens via a whitelist
- When the protocol only uses WETH, ETH, or known standard-compliant tokens
- When balance-before/after checks are performed around every transfer
- When fee-on-transfer token support is out of scope per the protocol documentation

## Flash Loan and Reward Manipulation (7 findings, high)

*Detection Heuristics:*
1. Search for staking/deposit functions that do not enforce a minimum lock-up period
2. Check if `deposit` and `withdraw` can be called in the same transaction
3. Look for reward distribution that uses point-in-time balances rather than time-weighted averages
4. Verify if the protocol has native flash loan functionality that amplifies the attack surface
5. Check for `claimReward` functions that can be called immediately after deposits
6. Look for share-based staking where exchange rate can be manipulated via large deposits before distribution

*False Positives:*
- When minimum lock-up periods are enforced (e.g., `require(block.timestamp > lastDeposit + LOCK_PERIOD)`)
- When rewards are distributed based on time-weighted staking duration
- When flash loan protection is implemented via same-block deposit/withdrawal restrictions
- When the total reward amount is small enough that the attack is not economically viable

## Front-Running and MEV Exploitation (13 findings, mixed)

*Detection Heuristics:*
1. Search for `tx.gasprice` usage in security-critical checks (slashing, penalty mechanisms)
2. Look for privileged parameter changes (fees, prices, limits) without timelock delays
3. Check for bid/auction mechanisms where last-second outbidding is economically incentivized
4. Verify that order execution, staking, and unstaking operations have commit-reveal schemes where needed
5. Look for NFT minting or swapping functions where the outcome can be influenced by transaction ordering
6. Check for `block.timestamp` or `block.number` based logic exploitable via miner/validator manipulation

*False Positives:*
- When the protocol operates exclusively via private relayers (e.g., Flashbots Protect)
- When fee changes require governance votes with multi-day timelocks
- When front-running impact is limited to negligible economic value
- When EIP-1559 base fee mechanisms prevent artificially low `tx.gasprice` (note: does not apply to all L2s)

## Gas Griefing and Denial of Service (10 findings, mixed)

*Detection Heuristics:*
1. Search for loops iterating over storage arrays that can grow without a cap (`_feeReceivers`, `operators`, `stakers`)
2. Look for external calls inside loops where failure of one call reverts the entire transaction
3. Check gas validation logic: `require(gasleft() > gasLimit)` patterns that do not multiply by 64/63
4. Verify that cross-chain gas estimates account for the 1/64 rule across nested call depths
5. Look for `abi.decode` on return data from external calls without checking `returnData.length`
6. Search for auction or bidding mechanisms vulnerable to last-block griefing

*False Positives:*
- When arrays have a practical upper bound enforced elsewhere (e.g., `maxReceivers` constant)
- When failed external calls are caught with try/catch and do not block the overall operation
- When the gas limit is multiplied by an appropriate factor (e.g., 64/63 or higher) to account for EIP-150

## Governance Voting Manipulation (30 findings, mixed)

*Detection Heuristics:*
1. Search for `_writeCheckpoint` or similar functions that handle same-block updates -- verify accumulation vs. overwrite
2. Check delegation functions for proper cleanup of old delegatees when redelegating
3. Look for governance parameter setters that take effect immediately without delay
4. Verify that vote counting at snapshot blocks handles edge cases (same block, zero checkpoints)
5. Check fork/rage-quit mechanisms for reentrancy in treasury fund distribution
6. Search for proposal creation that allows signature aggregation and verify threshold enforcement

*False Positives:*
- When same-block checkpoint overwrite is intentional (e.g., only final state matters)
- When delegation cleanup is handled by a separate garbage collection mechanism
- When governance parameters require multi-day timelock proposals to change
- When the protocol is not live on mainnet and governance is managed off-chain

## Incorrect Math and Accounting (10 findings, mixed)

*Detection Heuristics:*
1. Search for fee/royalty calculation functions and trace all arithmetic operations for double counting
2. Verify protocol constants against current chain parameters (block time, gas limits, epoch durations)
3. Check division operations for truncation/rounding errors, especially when dividing before multiplying
4. Look for percentage calculations that may sum to more or less than 100%
5. Verify that `wethSpent` or `msg.value` in price calculations represents the actual item price, not total transaction value
6. Search for overflow-prone operations in unchecked blocks or pre-0.8.0 contracts

*False Positives:*
- When rounding errors are within acceptable bounds (e.g., dust amounts below 1 wei)
- When the protocol explicitly documents and handles known precision loss
- When constants are correct for the target deployment chain (not all chains have 12s blocks)
- When double-counting is caught by a downstream validation check

## Initialization and Upgrade Vulnerabilities (3 findings, medium)

*Detection Heuristics:*
1. Search for `initialize` or `init` functions and verify all critical state variables are set
2. Check for boolean flags that default to `false` and gate security-critical code paths
3. Look for `_authorizeUpgrade` implementations that lack access control
4. Verify that implementation contracts call `_disableInitializers()` in their constructor
5. Search for storage variables that are read before being written in the initialization flow
6. Check for proxy patterns where the initializer can be called more than once

*False Positives:*
- When the uninitialized variable has a safe default value (e.g., `false` means "unrestricted" by design)
- When initialization is handled by a factory contract that atomically deploys and initializes
- When the upgrade function is properly restricted but the restriction is in a base contract
- When `initializer` modifier from OpenZeppelin is correctly applied (prevents re-initialization)

## Locked or Stuck Funds (5 findings, mixed)

*Detection Heuristics:*
1. Search for contracts that receive ETH (via `payable` functions or `receive()`) without a corresponding withdrawal for all accumulated value
2. Check slashing mechanisms to verify slashed tokens are sent to a recoverable address
3. Look for staking functions where partial unstake resets lock duration for remaining stake
4. Verify that burned/expired NFTs have their associated rewards redirected or made claimable
5. Search for `rescueETH` or `rescueTokens` functions and verify they can actually access all contract funds
6. Check if fee accumulation is tracked in storage variables that align with withdrawal logic

*False Positives:*
- When fund accumulation is intentional (e.g., protocol treasury that is governed by a DAO)
- When stuck funds can be recovered through an admin function or governance proposal
- When the lock period is by design and users are informed before staking
- When the amounts involved are negligible dust amounts

## NFT Transfer Standard Compliance (14 findings, mixed)

*Detection Heuristics:*
1. Search for `IERC721(*.transferFrom(` calls -- these should typically be `safeTransferFrom`
2. Check `safeTransferFrom` implementations for correct `onERC721Received` callback validation
3. Look for `supportsInterface` checks that incorrectly gate NFT transfers (dual ERC721/ERC1155 tokens)
4. Verify handling of non-standard NFTs like CryptoKitties that use custom transfer interfaces
5. Check if the `onERC721Received` return value is compared against the correct selector bytes (`0x150b7a02`)
6. Look for NFT transfer functions that do not differentiate between EOA and contract recipients

*False Positives:*
- When the receiver address is guaranteed to be an EOA (e.g., validated via `tx.origin == msg.sender`)
- When the protocol only handles its own NFTs with known, correct implementations
- When `transferFrom` is intentionally used to avoid reentrancy from `onERC721Received` callbacks, and the recipient is known to support ERC721

## Order Validation and Matching Flaws (9 findings, mixed)

*Detection Heuristics:*
1. Search for order matching functions and verify that `seller != buyer` (or `maker != taker`) is enforced
2. Check order validation logic for correct comparison targets (constructed items vs. raw order items)
3. Look for gas reimbursement mechanisms that depend on loop position or `tx.gasprice`
4. Verify that partial fills are tracked correctly and cannot be replayed
5. Check for missing "complication" (validation contract) checks in batch execution paths
6. Look for order nonce management that allows the same order to be filled multiple times

*False Positives:*
- When self-matching is an intentional protocol feature (e.g., for testing or inventory management)
- When order validation is delegated to an external "complication" contract that handles edge cases
- When gas refund differences are within acceptable tolerance bounds
- When the order book is managed off-chain and on-chain execution is just settlement

## Reentrancy Vulnerabilities (7 findings, mixed)

*Detection Heuristics:*
1. Search for the pattern: external call followed by state update (violates checks-effects-interactions)
2. Look for missing `nonReentrant` modifiers on functions that transfer ETH or tokens
3. Check for NFT `safeTransferFrom` calls that trigger `onERC721Received` before nonce/state updates
4. Verify that fee distribution functions with receiver callbacks have reentrancy protection
5. Look for cross-contract reentrancy where state is shared between a token contract and a logic contract
6. Check for `receive()` or `fallback()` functions that can be triggered during ETH transfers in the middle of state changes

*False Positives:*
- When all state changes are completed before any external call (proper CEI pattern)
- When `nonReentrant` (or equivalent mutex) is applied to all entry points
- When the called contract is trusted and known to not re-enter (e.g., WETH)
- When read-only reentrancy has no meaningful impact on the protocol's invariants

## Signature Validation and Replay (8 findings, mixed)

*Detection Heuristics:*
1. Search for direct `ecrecover` calls and verify the return value is checked against `address(0)`
2. Check if EIP-712 domain separators include `block.chainid` computed dynamically or cached at deploy
3. Verify that signed messages include a nonce and that the nonce is incremented/invalidated after use
4. Look for `delegateBySig`, `permit`, or custom signature-based functions without expiry timestamps
5. Check if `v` parameter is validated to be 27 or 28 (prevents signature malleability)
6. Search for missing `s` value range check (should be in lower half of secp256k1 order)

*False Positives:*
- When `ecrecover` is wrapped in OpenZeppelin's `ECDSA.recover` which already checks for `address(0)` and malleability
- When the domain separator is recomputed on every call using `_domainSeparatorV4()`
- When the protocol operates on a single chain with no intention to support forks
- When nonce management is handled by an external contract (e.g., a nonce manager)

## Unchecked Return Values (3 findings, mixed)

*Detection Heuristics:*
1. Search for low-level `.call(`, `.delegatecall(`, `.staticcall(` and verify the `bool success` return is checked
2. Look for internal functions with return values that have code paths where the return variable is never assigned
3. Check `abi.decode` calls on `returnData` without first verifying `returnData.length`
4. Search for `IERC20.transfer()` calls where the boolean return value is discarded
5. Look for conditional validation that skips checks for specific order types or user roles
6. Check for functions that return a default value (false/0) on error paths without explicit handling

*False Positives:*
- When the return value is intentionally ignored because failure is acceptable (fire-and-forget)
- When the called contract is known to always succeed (e.g., calling WETH.deposit)
- When default return values are the correct behavior for the calling code
- When validation is intentionally skipped for specific order types by design

## Unsafe ERC20 Token Transfers (16 findings, mixed)

*Detection Heuristics:*
1. Search for direct calls to `.transfer(` and `.transferFrom(` on IERC20 interfaces
2. Check whether return values of `transfer`/`transferFrom` are captured and validated
3. Look for `require(token.transfer(...))` patterns -- these break with non-bool-returning tokens
4. Verify whether the protocol uses OpenZeppelin's `SafeERC20` library or equivalent wrappers
5. Check if the protocol documentation claims support for arbitrary ERC20 tokens
6. Search for `IERC20(` or `ERC20(` casts followed by `.transfer` without `safeTransfer`

*False Positives:*
- When the protocol explicitly whitelists only well-behaved tokens (e.g., WETH, DAI, USDC) and enforces this via governance
- When the token is a protocol-native token with a known, correct ERC20 implementation
- When the contract wraps calls in low-level `call()` and manually checks `returndata` length and content
