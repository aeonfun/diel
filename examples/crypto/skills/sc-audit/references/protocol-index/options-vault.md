# options-vault

Detection heuristics and false positives per bug category, from audit findings on options-vault protocols. See README.md for the source.

## Access Control and Privilege Escalation (18 findings, mixed)

*Detection Heuristics:*
1. Search for `external` functions called via `this.functionName()` from within the same contract - the `msg.sender` will be the contract itself
2. Check all privileged functions for proper access control modifiers (`onlyOwner`, `onlyRole`, etc.)
3. Look for roles that can unilaterally block user operations (lock tokens, prevent withdrawals, pause indefinitely)
4. Verify timelock implementations cannot be bypassed by queuing multiple operations or by the admin holding multiple roles
5. Check if approved/delegated callers have the same permissions as token owners throughout all code paths (especially `_burn`, `_transfer`)
6. Search for `_isApprovedOrOwner` checks followed by operations that only work for the actual owner

*False Positives:*
- When the privileged role is a well-audited governance contract with proper checks and balances
- When the voter/admin role is designed to be a trusted smart contract (not an EOA)
- When timelock delay is sufficiently long and governance has multi-sig requirements
- When the protocol is designed to be fully permissioned (not trustless)

## Denial of Service via Unbounded Operations (10 findings, mixed)

*Detection Heuristics:*
1. Search for `for` loops where the iteration bound comes from a storage array's `.length` that can grow
2. Check if external users can add elements to the iterated collection (delegation, staking, token registration)
3. Look for loops containing external calls (transfers, oracle queries, cross-contract reads) which amplify gas per iteration
4. Identify critical functions (withdraw, liquidate, exercise, claim) that contain unbounded loops
5. Verify if there are caps on collection sizes and whether those caps are reasonable for gas limits
6. Check for batch processing patterns vs. all-or-nothing processing

*False Positives:*
- When the array has a hard cap that ensures the loop fits within block gas limits (e.g., max 10 iterations)
- When the function is a view function and not called on-chain in critical paths
- When pagination/batching is available to process large collections across multiple transactions
- When only trusted admins can grow the collection size
- When the gas cost per iteration is negligible (simple reads, no external calls)

## Excess msg.value Permanently Locked (4 findings, medium)

*Detection Heuristics:*
1. Search for `payable` functions that check `msg.value >= someAmount` instead of `msg.value == someAmount`
2. Verify whether the function refunds `msg.value - requiredAmount` to `msg.sender` after the required operations
3. Check if there is a general ETH withdrawal function (e.g., `withdraw()` for the owner) that could recover stuck ETH
4. Look for `msg.value` being forwarded entirely to another address instead of only the required portion
5. Confirm the contract has no `receive()` or `fallback()` that would handle excess ETH

*False Positives:*
- When the contract includes a sweep function that allows recovering excess ETH
- When the excess ETH is intentionally treated as a tip or additional payment to the protocol
- When a refund mechanism is implemented at the end of the function
- When the function is wrapped by a router contract that handles exact ETH amounts

## Fee Bypass and Accounting Errors (9 findings, mixed)

*Detection Heuristics:*
1. Trace the complete fee calculation from input to final deduction - check for double-counting or missing deductions
2. Test edge cases: zero amounts, maximum values, minimum tick sizes for rounding-to-zero fee bypass
3. Check if fee parameters can change after position creation but before settlement (fee front-running)
4. Verify fee accounting state (accumulated fees, fee manager address) stays in sync across all protocol contracts
5. Look for alternative code paths that perform the same economic operation but skip fee logic
6. Check if put options and call options have symmetric fee treatment

*False Positives:*
- When zero-strike or zero-amount operations are explicitly disallowed by validation checks
- When fee changes only apply to future positions, not existing ones
- When the "double counting" is actually an intentional tiered fee structure
- When fee bypass is limited to governance-controlled addresses (e.g., whitelisted market makers)

## Fee-on-Transfer Token Incompatibility (8 findings, medium)

*Detection Heuristics:*
1. Search for `transferFrom` and `transfer` calls where the amount parameter is directly used in subsequent accounting
2. Check if the protocol documentation claims to support "any ERC20" token
3. Look for `balanceOf` checks that compare against the transfer `amount` parameter instead of measuring actual balance delta
4. Identify if rebasing tokens (e.g., aTokens, stETH) are accepted, as their balances change over time without transfers
5. Check for `approve` + `transferFrom` patterns where the approval amount may not match the actual transferred amount

*False Positives:*
- When the protocol explicitly documents and enforces a whitelist of supported tokens that excludes fee-on-transfer tokens
- When the protocol uses a token registry that validates token behavior before listing
- When the token in question has fee-on-transfer disabled (e.g., USDT currently has fees set to 0)
- When the function is only used with protocol-minted tokens that cannot be fee-on-transfer

## First Depositor Share Inflation Attack (4 findings, high)

*Detection Heuristics:*
1. Identify vault/pool contracts with shares-based accounting: `totalSupply`, `balanceOf`, mint/burn pattern
2. Check if the share calculation uses `(amount * totalSupply) / totalBalance` without protection against a zero or near-zero `totalSupply`
3. Look for the ability to send tokens directly to the vault contract (donation) that increases `totalBalance` without minting shares
4. Verify no minimum deposit amount is enforced for the first depositor
5. Check if "dead shares" or "virtual offset" pattern is used (mint to address(0) or add virtual liquidity)
6. Test if depositing after a large donation results in 0 shares due to rounding

*False Positives:*
- When the vault uses virtual shares/assets offset (ERC4626 with virtual offset like OpenZeppelin's implementation)
- When the first deposit is performed by the protocol itself during initialization with a significant amount
- When the vault mints dead shares (e.g., 1000 shares to address(0)) during construction
- When the token cannot be directly transferred to the vault (no standard `transfer` path updates balance tracking)
- When a minimum share mint amount is enforced (e.g., `require(shares >= MIN_SHARES)`)

## Flash Loan Price Manipulation (8 findings, high)

*Detection Heuristics:*
1. Identify all price-fetching functions and check if they read spot/instantaneous state from AMM pools
2. Check if `getPoolTokens`, `getReserves`, `balanceOf` results are used in the same transaction as a critical state change
3. Look for `get_virtual_price()` from Curve pools used without additional manipulation checks
4. Verify that Balancer integrations check `VaultReentrancyLib.ensureNotInVaultContext` before reading pool data
5. Search for public functions that trigger large swaps based on current price - these are flash loan targets
6. Check if the protocol uses the contract as a free flash loan pool (holds tokens that can be borrowed and returned atomically)

*False Positives:*
- When TWAP oracles with sufficient window length are used instead of spot prices
- When Chainlink or other off-chain oracle feeds are the primary price source
- When the function is restricted to trusted keepers who submit prices off-chain
- When the protocol uses virtual price from Curve combined with Chainlink for individual token prices (less manipulable)
- When flash loan fees make the attack economically unviable

## Front-Running and Sandwich Attacks (14 findings, mixed)

*Detection Heuristics:*
1. Identify functions that perform large swaps or move significant value through AMM pools
2. Check if `amountOutMin` is set to 0 or if deadline is `block.timestamp` or `type(uint256).max`
3. Look for LP deposit/withdrawal functions with lockup periods under 1 epoch or under 1 hour
4. Check reward/fee distribution functions that update per-share rewards - these can be frontrun to claim unearned rewards
5. Verify if liquidation functions allow any caller to trigger them and profit from the price impact
6. Search for state-changing functions where observing the pending transaction gives an economic advantage

*False Positives:*
- When the protocol uses private mempools (Flashbots Protect, MEV Blocker) for transaction submission
- When commit-reveal schemes are used for price-sensitive operations
- When lockup periods are sufficiently long (multiple epochs) to prevent timing attacks
- When the swap amount is negligible relative to pool liquidity
- When the function is restricted to trusted keeper addresses with off-chain coordination

## Insufficient Slippage Protection (15 findings, high)

*Detection Heuristics:*
1. Search for DEX router calls: `swapExactTokensForTokens`, `swapExactETHForTokens`, `swap`, `exchange`, `removeLiquidity`
2. Check if `amountOutMin` or equivalent parameter is hardcoded to `0` or computed without user input
3. Verify swap deadlines are not set to `type(uint256).max` or `block.timestamp` (which is always "now" and offers no protection)
4. For UniswapV3 `swap` calls: confirm the `sqrtPriceLimitX96` is supplemented by a post-swap output amount check
5. Trace slippage parameters from user input through to the actual swap call to ensure they are not just validated but actually applied
6. Check `removeLiquidity` calls for minimum token amount parameters being set to zero

*False Positives:*
- When the swap is performed atomically within a transaction that also checks the final balance change
- When a separate on-chain slippage check is performed after the swap (e.g., requiring minimum output balance)
- When the function is only callable by a trusted keeper with off-chain slippage checks
- When the swap amount is negligibly small relative to pool liquidity

## Liquidation Process Failures (14 findings, mixed)

*Detection Heuristics:*
1. Trace the full liquidation flow from trigger to completion - identify every external call that can revert
2. Check if the position value calculation includes all components: collateral, accrued interest, pending rewards, fees
3. Verify that liquidation cannot be permanently blocked by external contract state changes (pauses, blacklists, admin actions)
4. Look for oracle dependencies in the liquidation path that may DOS if any single oracle is unavailable
5. Check for arithmetic errors in discount/bonus calculations that could make liquidation revert (e.g., underflow when discount > 0)
6. Verify that changing protocol configuration (e.g., fee manager address) does not desync state and block liquidations

*False Positives:*
- When the protocol has a fallback liquidation mechanism that bypasses the blocked path
- When external contract pause/blacklist is controlled by the same governance and is expected behavior
- When the oracle failure is handled by a try-catch with a fallback price source
- When incomplete position value calculation is conservative (underestimates value), making liquidation more aggressive rather than blocking it

## Locked and Irretrievable Funds (10 findings, mixed)

*Detection Heuristics:*
1. Search for `transfer` or `safeTransfer` calls where the recipient could be `address(0)` (burned NFTs, uninitialized addresses)
2. Check if reward distribution or claim functions handle the case of burned/deleted positions
3. Look for token minting operations in critical paths that can hit supply caps
4. Trace collateral flows to ensure every deposit has a corresponding withdrawal path under all conditions
5. Verify that expired positions have fallback recovery mechanisms (emergency withdraw, governance override)
6. Check for circular dependencies where function A requires function B, but B is blocked by the same condition

*False Positives:*
- When the protocol has an emergency withdrawal function accessible to governance
- When burned position rewards are intentionally forfeited and redirected to treasury
- When the token supply cap is far from being reached in practice
- When the contract is designed to be replaced/upgraded, with migration paths for stuck funds

## Oracle Manipulation and Stale Prices (18 findings, mixed)

*Detection Heuristics:*
1. Search for `latestRoundData()` calls and verify all five return values are checked: `roundId`, `answer`, `startedAt`, `updatedAt`, `answeredInRound`
2. Confirm `answer > 0` is checked and `updatedAt` is compared against a reasonable staleness threshold
3. For Balancer/Curve LP pricing: verify the protocol checks the source vault's reentrancy guard before reading pool state
4. For L2 deployments: confirm an Arbitrum/Optimism sequencer uptime feed is consulted before using Chainlink data
5. Check if `getPrice` functions use spot reserves (manipulable) vs. time-weighted averages or fair-value calculations
6. Verify backup oracle normalization matches the primary oracle's decimal scaling

*False Positives:*
- When the oracle is a TWAP with sufficient window length (e.g., 30-minute Uniswap V3 TWAP)
- When the protocol uses multiple independent oracle sources with median/fallback logic
- When the function is only callable by trusted admin roles with off-chain validation
- When LP token pricing uses `virtualPrice` from the pool contract rather than spot reserves divided by supply

## Reentrancy and CEI Violations (16 findings, mixed)

*Detection Heuristics:*
1. Identify all external calls in a function: `transfer`, `transferFrom`, `safeTransfer`, `call`, `delegatecall`, cross-contract invocations
2. Check if any state variable that guards re-entry (flags, balances, counters) is modified AFTER the external call
3. Look for callback-capable token standards: ERC777 (tokensReceived/tokensToSend), ERC721/ERC1155 (onERC721Received), native ETH (receive/fallback)
4. Verify whether a `nonReentrant` guard is present on both the vulnerable function and any function that reads the stale state
5. For read-only reentrancy: check if view functions called during callbacks return stale data (e.g., Balancer `getPoolTokens` returning pre-join balances while `totalSupply` is already updated)

*False Positives:*
- When the external call target is a trusted, immutable contract with no callback mechanism
- When all state changes that matter are completed before the external call (proper CEI)
- When a `nonReentrant` modifier covers both the vulnerable function and all re-entrant paths
- When the token is a standard ERC20 with no hooks (no ERC777 or custom callbacks)
- When read-only reentrancy queries are protected by the source protocol's reentrancy guard check

## Signature Replay and Validation Failures (12 findings, mixed)

*Detection Heuristics:*
1. Search for direct `ecrecover` usage and verify the return value is checked against `address(0)`
2. Check if EIP-712 domain separator includes `chainId` and whether it is recomputed on each call or cached from constructor
3. For meta-transaction patterns: verify nonces are only incremented on successful execution, not on reverts
4. Look for order cancellation functions that may overflow or fail for edge-case inputs (e.g., `type(uint256).max`)
5. Verify that signed messages include all necessary context: contract address, chain ID, nonce, deadline/expiry
6. Check for cross-chain signature reuse by searching for missing `block.chainid` validation

*False Positives:*
- When using OpenZeppelin's ECDSA library which already reverts on `address(0)` recovery
- When the protocol is only deployed on a single chain with no plans for multi-chain deployment
- When domain separators are properly recomputed using `block.chainid` on each verification call
- When the signer address is validated against a non-zero whitelist before use

## State Update Ordering Errors (10 findings, mixed)

*Detection Heuristics:*
1. Check checkpoint/snapshot functions for `memory` vs. `storage` keyword usage in struct assignments
2. Look for delegation or mapping updates that do not clean up the previous state
3. Verify that TVL, balances, and interest are updated (accrued) before any operation that depends on them
4. Search for functions that read and write the same state variable - check ordering of reads vs. writes
5. Check if `block.number` or `block.timestamp` comparisons can be gamed by bundling multiple operations in one block
6. Trace state dependencies: if function A must run before function B, verify B calls A or reverts if A hasn't run

*False Positives:*
- When the "stale" state is intentionally used (e.g., snapshot-based voting at a prior block)
- When multiple operations in the same block are an expected use case with correct handling
- When the state inconsistency window is atomic (within a single function call) and cannot be observed externally
- When the protocol uses a pull pattern where users trigger their own state updates before acting

## Unsafe ERC20 Token Handling (12 findings, mixed)

*Detection Heuristics:*
1. Search for direct `IERC20.transfer()`, `IERC20.transferFrom()`, and `IERC20.approve()` calls
2. Verify if OpenZeppelin's `SafeERC20` library is imported and used (`safeTransfer`, `safeTransferFrom`, `safeApprove`)
3. Check if `approve` is called with a non-zero value without first resetting to zero
4. Look for unchecked `bool` return values from ERC20 operations
5. Verify the protocol's token compatibility claims against actual token handling code
6. Search for `_distributeRewards` or similar functions that may fail to reset approvals after partial use

*False Positives:*
- When the protocol only ever interacts with a known, well-behaved ERC20 token (e.g., DAI, WETH)
- When low-level `call` with proper return data decoding is used instead of the IERC20 interface
- When the contract uses `SafeERC20` from OpenZeppelin throughout
- When using Solidity 0.8+ with `try/catch` to handle non-standard return types

## Unsafe ERC721 Operations (8 findings, mixed)

*Detection Heuristics:*
1. Search for `_mint` calls and check if `_safeMint` should be used instead
2. Find `safeTransferFrom` implementations and verify they check `onERC721Received` returns `IERC721Receiver.onERC721Received.selector`
3. Look for `transferFrom` calls on ERC721 tokens where the recipient could be a contract
4. Check if the protocol handles non-standard NFTs (CryptoPunks, ERC1155 masquerading as ERC721)
5. Verify that `_safeMint` usage does not introduce reentrancy via the `onERC721Received` callback

*False Positives:*
- When the recipient is guaranteed to be an EOA (verified via `msg.sender == tx.origin` or similar)
- When the protocol is only designed to work with EOA users
- When `_mint` is used but followed by an explicit `onERC721Received` check
- When reentrancy from `_safeMint` callback is mitigated by `nonReentrant` modifier
