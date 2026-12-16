# nft-lending

Detection heuristics and false positives per bug category, from audit findings on nft-lending protocols. See README.md for the source.

## Denial of Service via Gas Griefing and Unbounded Loops (14 findings, mixed)

*Detection Heuristics:*
1. Identify all loops that iterate over dynamic arrays or mappings
2. Check whether the array size can be controlled or inflated by an external user
3. Calculate the worst-case gas consumption per iteration and multiply by the maximum realistic array size
4. Check if the function is critical (fund withdrawal, liquidation, reward claim) -- DoS on critical functions has higher impact
5. Look for nested loops or loops containing external calls, which amplify gas usage
6. Verify that batch operations have either a maximum batch size or support partial processing (pagination)
7. Check for off-by-one errors in array manipulation that cause unconditional reverts

*False Positives:*
- When the array size is bounded by a protocol-enforced cap (e.g., maximum 10 liens per collateral)
- When the function supports pagination or partial processing across multiple transactions
- When the array size is only controllable by the admin/protocol, not by arbitrary users
- When the gas cost per iteration is trivial and the realistic maximum array size is small

## ERC20 Token Compatibility Issues (60 findings, mixed)

*Detection Heuristics:*
1. Search for `transfer(` and `transferFrom(` calls that do not use `safeTransfer`/`safeTransferFrom` wrappers
2. Check if `approve()` is called without first resetting to zero (required for USDT)
3. Look for hardcoded decimal assumptions (e.g., `10**18`, `1e18`) that break with 6-decimal or 8-decimal tokens
4. Check if token amounts received after `transferFrom` are verified against expected amounts (fee-on-transfer detection)
5. Look for direct transfers to user-provided addresses that could be blacklisted, blocking critical functions
6. Check for ERC777 compatibility: does the protocol use `safeTransferFrom` with NFTs or ERC777 that trigger callbacks?
7. Verify that the protocol handles tokens that revert on zero-amount transfers

*False Positives:*
- When the protocol explicitly documents which tokens are supported and restricts the token whitelist
- When the protocol only supports WETH or a specific known-good ERC20 implementation
- When `safeTransfer` wrappers are used consistently throughout
- When the protocol has an admin function to recover stuck tokens

## Incorrect Fee and Reward Calculations (60 findings, mixed)

*Detection Heuristics:*
1. Identify all fee/reward calculation functions and trace the arithmetic step by step
2. Verify that fee denominators match the assumed basis (10000 for basis points, 1e18 for WAD, 1e27 for RAY)
3. Check that protocol fees are deducted FROM the amount transferred to the user, not applied separately
4. Verify interest accrual uses the correct time parameter (not always `block.timestamp`)
5. Look for fee offsets stored in packed storage slots -- incorrect bit offsets lead to wildly wrong values
6. Check that fee calculations cannot overflow or underflow, especially in unchecked blocks
7. Verify that accumulated fees/rewards are properly claimable and cannot be permanently locked in the contract

*False Positives:*
- When the fee divisor is intentionally different from basis points (some protocols use permille instead of basis points)
- When the extra amount transferred is accounted for elsewhere in the protocol flow
- When `block.timestamp` is the correct timestamp for the specific calculation context
- When the fee calculation is only used for informational/view purposes

## Insufficient Input and Parameter Validation (56 findings, mixed)

*Detection Heuristics:*
1. For each external/public function, list all parameters and check if each one is validated against expected constraints
2. Check that address parameters are validated: not address(0), registered/whitelisted, the expected contract type
3. Check that array parameters are validated: non-empty, within maximum length, matching lengths for parallel arrays
4. Check that numerical parameters are validated: within safe bounds, non-zero where required, not exceeding type limits
5. Check that state preconditions are validated: collateral exists, loan is active, auction hasn't ended, epoch hasn't been processed
6. Look for modifier-based validation where the modifier has edge cases that bypass the check (e.g., bytes32(0) case)
7. Verify that cross-parameter consistency checks are performed (e.g., tokenId in execution data matches tokenId in loan)

*False Positives:*
- When the validation is performed in a separate function called before the vulnerable function
- When the parameter comes from a trusted source (e.g., computed internally, not user-supplied)
- When the lack of validation has no exploitable consequence (e.g., the function reverts naturally on invalid inputs)
- When the protocol design intentionally allows permissionless parameter values

## Liquidation and Auction Denial-of-Service (115 findings, high)

*Detection Heuristics:*
1. Identify all liquidation and auction settlement functions in the protocol
2. Trace every external call made during liquidation (NFT transfers, burns, token transfers, royalty lookups, marketplace calls)
3. Check whether any external call can revert due to: pausing, blacklisting, incompatible token standards, zero-amount transfers, or gas limits
4. Verify that auction parameters (starting price, duration, bid increments) are properly bounded and cannot overflow on type casting
5. Check if liquidation can be called multiple times for the same position, or if settled auctions can be re-claimed
6. Look for timing dependencies where epoch processing or withdrawal queues can block or be blocked by pending liquidations
7. Confirm that fallback paths exist when primary liquidation mechanisms fail (e.g., transfer NFT to protocol address instead of burning)

*False Positives:*
- When external calls are wrapped in try/catch blocks with proper fallback logic
- When the protocol has an admin-controlled emergency liquidation path that bypasses external dependencies
- When the NFT contract is protocol-owned and guaranteed never to pause or blacklist the liquidator
- When auction parameters are validated at creation time with proper bounds checking

## Missing Access Control on Sensitive Functions (42 findings, high)

*Detection Heuristics:*
1. Identify all public/external functions that modify storage or transfer assets
2. Check that each function validates the caller's identity against the expected actor (owner, approved operator, protocol contract, admin role)
3. Verify that vault parameter changes (strategy vault, delegate, fee) are restricted to authorized roles
4. Check that loan creation validates the borrower is the collateral owner or an approved operator
5. Look for functions marked `public` that should be `internal` or `private`
6. Verify that callback functions (from Seaport, Gnosis Safe, etc.) validate the caller is the expected contract
7. Check for factory-created clones that can be spoofed by deploying malicious contracts that pass `isPair`/`isVault` checks

*False Positives:*
- When the function is intentionally permissionless by design (e.g., anyone can trigger a liquidation of an expired loan)
- When access control is enforced at a higher level (e.g., a router contract restricts who can call the underlying vault)
- When the function only reads state or emits events without modifying storage
- When the function's effects are harmless regardless of the caller (e.g., syncing cached values)

## NFT Collateral Locking and Loss (87 findings, high)

*Detection Heuristics:*
1. Trace every path an NFT takes through the protocol: deposit, collateralization, repayment release, liquidation, and auction settlement
2. For each path, verify the NFT is properly returned or transferred at the end
3. Check that lien/loan state is fully cleaned up when debt is paid off (positions deleted, counters decremented, hashes updated)
4. Look for external dependencies in the collateral release path that can fail (blacklisted transfer targets, paused NFTs, reverting callbacks)
5. Check if the borrower can list or transfer collateral while a loan is active
6. Verify that auction settlement properly handles the zero-bid case (no bidder shows up)
7. Check that refinancing and buyout operations properly transfer NFT custody between vaults
8. Look for race conditions between repayment and liquidation that could double-spend the collateral

*False Positives:*
- When the protocol has an admin emergency withdrawal function for stuck NFTs
- When the "locked" state is temporary and resolves after a time delay or admin action
- When the NFT being "locked" is a protocol-controlled wrapper (not the user's original NFT)
- When the listing functionality is intentionally gated by the protocol with proper checks

## Oracle and Price Manipulation (15 findings, mixed)

*Detection Heuristics:*
1. Identify all sources of price data used in the protocol (Chainlink, Uniswap, custom oracles, hardcoded values, off-chain signatures)
2. For AMM-based prices: check if `slot0()` is used directly (spot price, manipulable) vs. `observe()` with TWAP (time-weighted, more resistant)
3. For hardcoded prices: check if the value can become stale and if there is an update mechanism
4. For oracle-based prices: check for staleness validation (timestamp check), deviation bounds, and heartbeat monitoring
5. For off-chain signed prices: verify the signer cannot be compromised independently and that prices include expiration
6. Check if the protocol has any circuit breakers or price bands that limit the impact of price manipulation
7. Verify that flash-loan-manipulable prices are not used for liquidation thresholds or loan-to-value calculations

*False Positives:*
- When the protocol uses Chainlink or another decentralized oracle with proper staleness checks
- When TWAP is used with a sufficiently long window (e.g., 30 minutes) that makes flash loan manipulation uneconomical
- When the hardcoded rate is for a stable pair (e.g., USDC/DAI) with negligible deviation
- When the off-chain signer is a multi-sig with rate limiting and the signed price includes tight expiration

## Precision Loss from Division Before Multiplication (30 findings, mixed)

*Detection Heuristics:*
1. Identify all arithmetic operations that combine division and multiplication
2. Check the order: if a division produces an intermediate result that is then multiplied, flag it
3. Calculate the maximum precision loss given realistic input ranges (especially with low-decimal tokens like USDC/USDT)
4. Look for share-to-asset and asset-to-share conversions in ERC4626 vaults -- these are common sites for rounding issues
5. Check if rounding direction is consistent: protocols should round in their own favor (round down on withdrawals, round up on deposits)
6. Verify that the first depositor path handles the zero-supply edge case consistently across deposit() and mint()
7. Look for `unchecked` blocks where underflow from precision loss could wrap around

*False Positives:*
- When the precision loss is bounded to dust amounts (< 1 wei) and the protocol explicitly accepts this
- When a scaling factor (e.g., 1e18) is used to maintain precision through intermediate calculations
- When the rounding is intentionally in favor of the protocol and documented
- When the values involved are always large enough that truncation is negligible

## Reentrancy in Lending Protocol Flows (34 findings, mixed)

*Detection Heuristics:*
1. Identify all functions that make external calls (token transfers, NFT transfers, contract interactions)
2. Check whether state changes occur AFTER external calls (violation of checks-effects-interactions pattern)
3. Verify that all state-modifying functions have `nonReentrant` guards, especially when interacting with: ERC777 tokens (tokensReceived hook), ERC721/ERC1155 (onERC721Received, onERC1155Received), Gnosis Safe (execTransaction callbacks), and user-supplied router/pair contracts
4. Look for cross-function reentrancy where function A calls externally and function B can be re-entered using the stale state from A
5. Check if the protocol uses `safeTransferFrom` for NFTs, which triggers callbacks on the recipient
6. Verify that reentrancy guards are on all entry points, not just the primary function

*False Positives:*
- When the external call target is a trusted, immutable contract with no callback capability
- When all state updates are completed before any external call (proper CEI pattern)
- When reentrancy guards cover all functions that share mutable state
- When the token being transferred does not implement any callback hooks (pure ERC20 without extensions)

## Signature Replay and Validation Flaws (44 findings, mixed)

*Detection Heuristics:*
1. Identify all uses of `ecrecover`, `ECDSA.recover`, or signature verification in the protocol
2. Check that the recovered address is validated against `address(0)` (invalid signature edge case)
3. Verify that the EIP-712 type hash exactly matches the struct being encoded (field names, types, and order)
4. Check that signatures include a nonce or unique identifier that is consumed/incremented after use
5. Verify that signatures include an expiration timestamp that is checked
6. Check for cross-function replay: can a signature valid for function A be used in function B?
7. Verify that domain separator includes chain ID to prevent cross-chain replay
8. Check that `abi.encodePacked` is not used with variable-length types (can cause hash collisions)

*False Positives:*
- When signatures are designed to be reusable (e.g., standing offers that can be filled multiple times up to a limit)
- When the nonce is managed externally (e.g., by a separate nonce manager contract)
- When the signature is over a hash that inherently includes unique transaction data
- When the protocol intentionally uses `abi.encodePacked` with only fixed-length types

## Stale State After Critical Operations (22 findings, high)

*Detection Heuristics:*
1. Identify all state-modifying functions (transfers, buyouts, payments, deletions, liquidations)
2. List every storage variable that is logically coupled to the operation being performed
3. Verify that ALL coupled state variables are updated atomically within the same transaction
4. Pay special attention to: payee/recipient addresses after ownership transfers, position indices after array removals, accounting slopes/intercepts after lien modifications, hash digests after stack mutations
5. Check if any path through the function can exit early (via return or revert recovery) before all state updates complete
6. Look for delete operations that only clear the primary record but leave secondary indices or mappings intact

*False Positives:*
- When the "stale" state is intentionally preserved for historical reference and is never used in subsequent computations
- When a separate sync/reconciliation function is designed to be called after the operation
- When the state variable in question is only used for off-chain indexing (events) and does not affect on-chain logic

## Vault Share and Accounting Manipulation (68 findings, high)

*Detection Heuristics:*
1. Identify all variables that contribute to `totalAssets()` computation (yIntercept, slope, balance, outstanding values)
2. For every function that modifies loans, liens, or vault state, verify ALL accounting variables are updated consistently
3. Check the first depositor flow: compare `deposit()` and `mint()` behavior when `totalSupply() == 0`
4. Look for donation attacks: can an attacker send tokens directly to the vault to manipulate `totalAssets()` and inflate share prices?
5. Verify that withdrawal/redemption checks against actual available balance, not just computed totalAssets
6. Check that epoch transitions properly reconcile all outstanding values
7. Look for overflow potential in accounting variables (uint88 for slopes, uint256 for intercepts)
8. Verify that protocol fees are properly deducted from accounting and not double-counted

*False Positives:*
- When accounting discrepancies are bounded to dust amounts (< 1 wei) due to rounding
- When the vault is designed to allow direct token transfers and accounts for them via a sync() function
- When the first depositor protection (minimum deposit) is properly implemented
- When accounting variables are reconciled during epoch processing by design
