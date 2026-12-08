# gaming

Detection heuristics and false positives per bug category, from audit findings on gaming protocols. See README.md for the source.

## Admin Timelock and Recovery Abuse (4 findings, mixed)

*Detection Heuristics:*
1. Check if timelocks are anchored to the correct event (e.g., draw completion, not contract initialization)
2. Verify that timelocks are updated when the reference event occurs (e.g., redraw, new round)
3. Look for constant calculations involving time units -- verify they produce correct values
4. Identify admin-changeable parameters (fees, gas costs, thresholds) and check if they affect existing commitments
5. Verify that admin-changeable parameters have upper bounds or require a timelock for changes
6. Check if admin can prevent protocol functions (startDraw, fulfillRandomWords) from executing

*False Positives:*
- When the admin is a DAO or multisig with public governance and a timelock
- When parameter changes only apply to newly created orders/positions
- When the protocol documentation clearly states admin trust assumptions
- When upper bounds on changeable parameters prevent meaningful exploitation

## ETH Handling and Overpayment Loss (3 findings, high)

*Detection Heuristics:*
1. Identify `payable` functions that accept ETH for order execution or purchases
2. Check if the function calculates a price dynamically (auction) and whether excess ETH is refunded
3. Verify that ETH withdrawal/rescue functions use `address(this).balance` rather than `msg.value`
4. Look for functions that support both ETH and ERC20 currencies -- check if `msg.value > 0` is rejected for ERC20 paths
5. Check if accumulated ETH fees in the contract are retrievable by the owner/protocol

*False Positives:*
- When the contract only accepts exact ETH amounts (not auctions) and reverts on overpayment
- When the rescue function correctly uses `address(this).balance`
- When separate functions exist for ETH and ERC20 paths with no currency confusion
- When a WETH wrapping pattern is used instead of raw ETH

## Incomplete Transfer Restriction Bypass (4 findings, high)

*Detection Heuristics:*
1. Identify contracts inheriting ERC721 or ERC1155 that override transfer functions with custom checks
2. Count the number of public/external transfer functions in the base contract (ERC721 has 3: `transferFrom`, `safeTransferFrom(3 args)`, `safeTransferFrom(4 args)`)
3. Verify that ALL transfer variants are overridden with the same restriction logic
4. Check for ERC1155 contracts that override `safeTransferFrom` but not `safeBatchTransferFrom`
5. Consider using `_beforeTokenTransfer` hooks instead, which apply to all transfer paths

*False Positives:*
- When the base contract only exposes one transfer function
- When `_beforeTokenTransfer` or `_update` hooks are used to enforce restrictions (these catch all transfer paths)
- When the restriction is purely cosmetic and does not affect protocol invariants

## Irrevocable Privileged Roles (3 findings, medium)

*Detection Heuristics:*
1. Search for role-granting functions (`addMinter`, `addStaker`, `setAllowedBurningAddresses`, etc.)
2. Check if a corresponding revocation function exists for each granting function
3. If using OpenZeppelin AccessControl, verify that `DEFAULT_ADMIN_ROLE` is granted to an appropriate address in the constructor
4. Look for usage of the deprecated `_setupRole` instead of `_grantRole`
5. Check if permission mappings only ever set values to `true` with no mechanism to set them to `false`

*False Positives:*
- When the contract is designed to be immutable and roles are assigned once at deployment
- When a proxy/upgrade pattern is used and roles can be corrected via an upgrade
- When `DEFAULT_ADMIN_ROLE` is properly assigned and `revokeRole` is accessible through the standard AccessControl interface
- When the contract is behind a governance timelock that can force role changes through proposals

## NFT Transfer Standard Interface Confusion (4 findings, high)

*Detection Heuristics:*
1. Identify NFT exchange/marketplace contracts that handle multiple token standards
2. Check if `supportsInterface` calls determine which transfer method to use
3. Verify the order of interface checks -- ERC1155 should typically be checked before ERC721 for dual-standard tokens
4. Look for missing `revert` or `require` when no known interface is detected
5. Check if `numTokens` from ERC1155 orders is respected when falling back to ERC721 transfer paths
6. Identify tokens in the wild that support both interfaces (e.g., The Sandbox ASSET token)

*False Positives:*
- When the contract only supports a single NFT standard by design and validates this at order creation
- When a whitelist of allowed collections is maintained and verified before transfers
- When the fallthrough case includes a revert statement
- When the marketplace explicitly does not support dual-standard tokens and documents this limitation

## Order Matching Validation Gaps (6 findings, mixed)

*Detection Heuristics:*
1. Trace order matching flow end-to-end: validation -> matching -> execution -> transfer
2. Check if empty `tokenIds` arrays are handled -- they should either cause a revert or have explicit fill logic
3. Verify that `seller != buyer` is enforced in all matching paths
4. Ensure `numConstructedItems` (actual items being transferred) is validated against both buy and sell constraints
5. Look for `doItemsIntersect` returning `true` when one side specifies no tokens
6. Check if the Complication contract is consulted in ALL order execution paths (including `takeMultipleOneOrders`)
7. Verify that duplicate token IDs within the same collection are detected and rejected

*False Positives:*
- When off-chain matching engine is trusted and validated orders before submission
- When the protocol only supports fixed-price, fully-specified orders (no wildcards)
- When a single matching function handles all paths and is thoroughly validated
- When the contract only supports ERC721 (no quantity ambiguity)

## Raffle and Randomness Manipulation (5 findings, mixed)

*Detection Heuristics:*
1. Check if the VRF subscription is funded/controlled by the same entity that can trigger redraws
2. Look for redraw/re-request functions that can be called before the VRF response arrives
3. Verify that the minimum redraw cooldown exceeds the maximum VRF response time (24 hours for Chainlink V2)
4. Identify NFT minting functions where attribute determination and minting occur in the same transaction
5. Check if `_safeMint` is used (allows callback) combined with deterministic attribute generation
6. Look for on-chain randomness derived from `block.timestamp`, `msg.sender`, or other predictable values

*False Positives:*
- When the VRF subscription is funded by a trusted third party or the protocol itself with adequate balance
- When redraw cooldown is greater than 24 hours (maximum VRF pending time)
- When attribute generation uses a separate commit-reveal scheme or delayed oracle callback
- When `_mint` is used instead of `_safeMint`, preventing callback-based revert attacks
- When the draw organizer is a DAO or multisig with transparent governance

## Reentrancy in Reward and NFT Claiming (3 findings, high)

*Detection Heuristics:*
1. Identify functions that mint/transfer ERC721 or ERC1155 tokens to `msg.sender` or arbitrary addresses
2. Check if state updates (nonces, claim counters, round trackers) occur **after** the external call
3. Look for `_safeMint`, `safeTransferFrom`, or `mintFromMergingPool` calls that trigger callback hooks
4. Verify whether a `nonReentrant` modifier or equivalent guard is present
5. Check if the function can be re-entered through a separate entry point (e.g., `takeOrders` re-entering `matchOneToManyOrders`)

*False Positives:*
- When the recipient is guaranteed to be an EOA (externally owned account) and not a contract
- When all relevant state updates (nonces, balances, counters) are completed before any external call
- When a `nonReentrant` modifier is already applied to the function and all alternative entry points
- When the token uses `_mint` instead of `_safeMint` (no callback triggered)

## Staking Rounding and Dust Amount Exploits (3 findings, high)

*Detection Heuristics:*
1. Look for staking factor calculations that use integer division with large denominators (`/ 10**18`)
2. Check if zero results from division are rounded up to 1 or otherwise given non-zero rewards
3. Verify if minimum stake amounts are enforced
4. Calculate the ratio of reward-per-stake for dust amounts versus normal amounts
5. For vault/pool patterns, check if share calculation is susceptible to inflation (large donation before first deposit)
6. Look for `sqrt` operations on small values that truncate to 0 then get bumped to 1

*False Positives:*
- When minimum stake amounts are enforced at a level that prevents rounding exploits
- When the staking factor is not used in reward calculations for zero/dust stakes
- When vault contracts use the "dead shares" pattern (mint initial shares to zero address)
- When reward distribution checks that `stakingFactor > 0` is a result of genuine staking

## Unbounded Loop DoS in Reward Claims (3 findings, medium)

*Detection Heuristics:*
1. Identify reward/claim functions that loop from a stored checkpoint to the current round/epoch
2. Check if the loop has any upper bound or maximum iteration count per call
3. Look for nested loops inside the main iteration (e.g., iterating over winners per round)
4. Estimate gas cost per iteration -- if it involves SLOAD, external calls, or minting, even moderate round counts can hit the block gas limit
5. Check if the protocol can advance rounds without user participation, causing the gap to grow unboundedly

*False Positives:*
- When the protocol has a very limited number of rounds/epochs (e.g., max 10 total)
- When gas cost per iteration is minimal (only memory operations) and would require thousands of rounds to hit limits
- When users are forced to claim every round by protocol design
- When an off-chain keeper triggers claims periodically for all users

## Uninitialized State Variable Exploits (3 findings, mixed)

*Detection Heuristics:*
1. Identify state variables that are set in setter functions rather than in the constructor
2. Check if functions using these variables validate they are non-zero or properly initialized
3. Look for default-zero values that would bypass time locks, duration checks, or modular arithmetic
4. Check for mappings that are partially initialized (e.g., only for generation 0 or round 0)
5. Verify that the deployment/initialization sequence is atomic or that the contract is paused until fully configured
6. Look for `% 0` operations that would cause a panic revert for uninitialized divisors

*False Positives:*
- When the constructor initializes all required state variables
- When a factory contract handles initialization atomically in the same transaction as deployment
- When an `initializer` modifier from a proxy pattern ensures all variables are set before use
- When the contract is paused by default and only unpaused after admin configuration is complete

## Unvalidated User-Supplied NFT Attributes (5 findings, mixed)

*Detection Heuristics:*
1. Identify NFT minting/re-rolling functions that accept user parameters influencing attributes
2. Check if `fighterType`, `customAttributes`, or `dna` inputs are validated against expected ranges
3. Look for deterministic attribute generation where same inputs always produce same outputs
4. Verify that type-specific limits (e.g., `maxRerollsAllowed[fighterType]`) cannot be bypassed by supplying a different type
5. Check if mint pass redemption or claim functions allow users to freely specify token properties

*False Positives:*
- When attribute generation uses on-chain randomness that cannot be predicted (e.g., Chainlink VRF with commit-reveal)
- When all user-supplied inputs are validated and constrained to expected ranges
- When the attributes are purely cosmetic and do not affect game mechanics or token value
- When a signature mechanism is used to verify attributes were assigned by a trusted party
