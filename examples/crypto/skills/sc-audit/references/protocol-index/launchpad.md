# launchpad

Detection heuristics and false positives per bug category, from audit findings on launchpad protocols. See README.md for the source.

## Auction Mechanism Flaws (35 findings, mixed)

*Detection Heuristics:*
1. Check Dutch auction price calculations for potential underflow when `dropPerSecond * elapsedTime` exceeds `startPrice`
2. Look for sale finalization logic that allows additional calls after the sale has ended (especially `buy(0)` or similar edge cases)
3. Verify that refund mechanisms work correctly when not all items are sold -- funds should not be permanently locked
4. Check if `selfdestruct` is used in auction contracts where buyers might send ETH after destruction
5. Identify auction parameter setter functions that lack checks for active auction state
6. Look for missing deadline/expiration checks that allow purchases after the intended sale period
7. Verify that fee calculations are consistent between the sale price charged to buyers and the amount distributed to receivers

*False Positives:*
- When Dutch auction uses SafeMath or Solidity 0.8+ checked arithmetic that reverts on underflow (prevents silent corruption, but may still brick the contract)
- When auction parameters can only be set before the auction starts
- When the contract has an admin-callable emergency withdrawal for stuck funds
- When `selfdestruct` is used only after all funds have been properly distributed

## Centralization and Privileged Role Risks (33 findings, mixed)

*Detection Heuristics:*
1. Identify all `onlyOwner`, `onlyAdmin`, `onlyOperator`, or similar access-controlled functions
2. Check if any admin function can directly transfer, burn, or mint tokens affecting user balances
3. Look for `setOperator`, `setImplementation`, `setTokenAddress`, or similar functions that change critical addresses without a timelock
4. Verify ownership transfer uses a two-step pattern (propose + accept) rather than single-step
5. Check if the protocol has a single EOA owner rather than a multisig or governance contract
6. Look for upgrade mechanisms (UUPS, Transparent Proxy, Diamond) that lack a timelock between proposal and execution
7. Identify functions that allow the admin to change fee parameters, reward rates, or slashing conditions with immediate effect

*False Positives:*
- When the admin role is held by a governance contract or multisig with adequate participant count
- When all admin functions are behind a timelock with sufficient delay for users to react
- When the protocol is explicitly positioned as centralized/custodial and users are made aware
- When admin capabilities are limited to non-financial parameters (UI metadata, pause for emergency)
- When the admin role is scheduled to be renounced after a bootstrap period

## Delegation Logic Vulnerabilities (12 findings, mixed)

*Detection Heuristics:*
1. Check how `delegate()` handles the case where `delegates[account]` is `address(0)` (never delegated) -- votes should not be created from nothing when self-delegating
2. Verify that `_afterTokenTransfer` correctly handles delegation for the receiving address when `delegates[to] == address(0)`
3. Look for circular dependencies where undelegating requires the delegate to be inactive, but the delegate can always remain active
4. Check if delegation state is properly cleaned up when tokens are burned
5. Verify that explicit self-delegation and implicit self-delegation (address(0)) are treated consistently
6. Look for missing validation that prevents delegation to address(0)

*False Positives:*
- When the protocol auto-delegates to self on mint (so `delegates[account]` is never address(0) for holders)
- When delegation changes are unrestricted and do not depend on the delegate's state
- When the protocol uses OpenZeppelin's `ERC721Votes` with the known self-delegation fix applied
- When transfers are disabled by design (soulbound tokens)

## Unsafe ETH Transfer Patterns (9 findings, mixed)

*Detection Heuristics:*
1. Search for `.transfer(` and `.send(` patterns in the codebase -- these always forward only 2300 gas
2. Check if ETH recipients can be arbitrary addresses (user-supplied) that may be smart contracts
3. Look for withdrawal patterns where failure to send ETH causes funds to become permanently locked
4. Verify if the contract has a fallback mechanism for failed ETH transfers (e.g., WETH wrapping or pull-based withdrawal)
5. Check assembly blocks for hardcoded gas stipends in `call` instructions

*False Positives:*
- When the recipient is guaranteed to be an EOA (externally owned account) -- but this is rare and fragile
- When there is a fallback pull-based withdrawal mechanism that allows recipients to claim funds on failure
- When the protocol wraps failed ETH transfers in WETH as a fallback
- When the contract explicitly documents that only EOA recipients are supported

## Flash Loan Checkpoint Manipulation (11 findings, mixed)

*Detection Heuristics:*
1. Identify checkpoint/snapshot mechanisms and check whether `getAtBlock()` or `getPastVotes()` returns the first or last value when multiple checkpoints exist in the same block
2. Look for staking/deposit functions that allow same-block entry and exit without a minimum lock period
3. Check if voting power or reward calculations reference checkpoint values that could be inflated via flash-loaned tokens
4. Identify price oracle calls that use spot prices (AMM reserves, pool balances) without TWAP or manipulation resistance
5. Verify if collateral status checks use instantaneous prices that can be moved by large flash-loan-funded trades
6. Look for the pattern: `transferFrom` -> `writeCheckpoint` -> `transfer` all possible in a single transaction

*False Positives:*
- When the checkpoint implementation correctly returns the last value in a block (most modern OpenZeppelin implementations)
- When there is a mandatory delay between deposit and withdrawal (e.g., `require(block.number > depositBlock)`)
- When price oracles use TWAP with sufficiently long windows that cannot be meaningfully moved by a single flash loan
- When the token used for staking/voting has no flash loan availability
- When snapshot timing uses `block.number - 1` to ensure current-block manipulation is excluded

## Frontrunning and MEV Exploitation (24 findings, mixed)

*Detection Heuristics:*
1. Identify two-step operations where step 1 creates an approval/offer visible on-chain and step 2 consumes it -- check if step 2 has `msg.sender` validation
2. Look for admin/penalty functions (`slash`, `pause`, `unauthorize`) that modify user state -- these can be observed in the mempool and front-run
3. Check if functions that consume approvals or allowances verify that `msg.sender` is the original approver/owner
4. Look for state-dependent validations (hash checks, balance checks) where another party can modify the state between the user's transaction submission and execution
5. Verify whether commit-reveal patterns or private submission channels are used for sensitive operations
6. Check if sandwich attack vectors exist where an attacker can profit by placing transactions before and after a user's transaction

*False Positives:*
- When transactions are submitted through a private mempool (Flashbots, MEV-Share) that prevents observation
- When commit-reveal schemes are used that separate intent from execution
- When the front-run transaction would not be economically profitable for the attacker
- When administrative functions use a timelock that provides adequate notice period
- When the protocol operates on an L2 with a sequencer that provides fair ordering

## Gas Griefing and EIP-150 63/64 Rule Exploitation (12 findings, mixed)

*Detection Heuristics:*
1. Search for `try/catch` blocks where the `catch` branch performs critical state changes (pause, slash, fail job) -- these are vulnerable to deliberate OOG in the `try` branch
2. Calculate the minimum gas needed for the `catch` block and check if 1/64 of reasonable gas limits provides enough
3. Look for `gasleft()` checks before external calls that do not account for the 63/64 rule (the check should require `gasleft() * 63 / 64 >= gasLimit`)
4. Identify unbounded loops or recursive calls on data structures with no maximum depth/length
5. Check cross-chain messaging where `gasLimit` is user-supplied without an upper bound relative to the destination chain's block gas limit
6. Look for functions callable by anyone (no access control) that could be called with a carefully crafted gas limit

*False Positives:*
- When the `catch` block only emits events or performs non-critical operations
- When the external call has a bounded, predictable gas cost that cannot be inflated
- When the function has access control limiting who can call it, preventing arbitrary gas manipulation
- When the contract enforces a minimum gas amount that ensures the 63/64 portion is always sufficient
- When recursive depth is bounded by design (e.g., maximum tree levels enforced at creation)

## Governance Voting Power Manipulation (48 findings, mixed)

*Detection Heuristics:*
1. Check if `propose()` snapshots quorum or threshold using `block.timestamp` or `block.number` of the current transaction rather than a past checkpoint
2. Look for `_writeCheckpoint` implementations that create a new entry on every call rather than updating the latest entry when `block.timestamp` matches
3. Identify if `getPastVotes(account, timestamp)` binary search can return stale/wrong data when multiple checkpoints share the same timestamp
4. Check if NFT transfers allow a user to vote, transfer the NFT, and vote again from another wallet in the same block as proposal creation
5. Verify that delegation properly handles the case where `delegates[account] == address(0)` (implicit self-delegation) and explicit self-delegation to avoid double-counting
6. Confirm that `unstake()` decreases voting power by the same amount that `stake()` increased it, even if parameters like `baseVotes` or multipliers changed between calls

*False Positives:*
- When voting snapshots use a past block (e.g., `block.number - 1`) ensuring same-block manipulation is not possible
- When the protocol uses OpenZeppelin's `ERC721Votes` with proper checkpoint consolidation (updating last checkpoint if same block)
- When NFT transfers are locked during active voting periods
- When governance has a vetoer who can cancel malicious proposals

## Oracle and Price Feed Vulnerabilities (17 findings, mixed)

*Detection Heuristics:*
1. Search for `latestRoundData()` calls without sequencer uptime validation on L2 deployments
2. Check if oracle timeout handling returns zero prices that are subsequently used in trade calculations
3. Look for AMM spot price usage (`getReserves`, `getSpotPrice`) without TWAP or manipulation resistance
4. Identify `refresh()` or price update functions that revert entirely when an oracle is deprecated or unavailable
5. Verify that oracle price answers are checked for `answer > 0` and `updatedAt` is within acceptable bounds
6. Check if round completeness is validated (`answeredInRound >= roundId`)

*False Positives:*
- When the protocol operates only on L1 Ethereum (no sequencer concern)
- When oracle feeds are internal/trusted and not subject to external manipulation
- When TWAP oracles with sufficiently long windows are used instead of spot prices
- When the protocol has a manual fallback price mechanism for oracle failures
- When oracle timeout handling correctly pauses trading rather than allowing trades at stale prices

## Precision Loss and Rounding Errors (15 findings, mixed)

*Detection Heuristics:*
1. Search for arithmetic expressions where division precedes multiplication: `(a / b) * c` instead of `(a * c) / b`
2. Check calculations involving tokens with different decimals -- ensure decimal normalization before comparison or arithmetic
3. Look for share/fraction computations where small numerators divided by large denominators yield 0
4. Identify downcasting operations (`uint80(value)`, `uint48(amount)`) without bounds checking
5. Verify that fixed-point math libraries handle edge cases where intermediate values overflow or underflow
6. Check if reward distribution calculations can produce 0 rewards for legitimate stakers due to truncation

*False Positives:*
- When the protocol enforces minimum amounts that ensure the numerator is always large enough to produce non-zero results
- When WAD/RAY math libraries are used correctly and precision is maintained throughout the calculation chain
- When downcasting targets are validated to be within range before casting
- When dust amounts below the precision threshold are intentionally accepted as negligible

## Reentrancy via External Calls (18 findings, mixed)

*Detection Heuristics:*
1. Identify all external calls: `.call{}()`, `.transfer()`, `.send()`, `IERC20.transfer()`, `safeTransferFrom()`, and any interface calls to untrusted addresses
2. Check if state variables (balances, counters, flags, timestamps) are updated after the external call rather than before
3. Look for custom reentrancy guards that reuse business-logic variables (e.g., timestamps, status flags) instead of dedicated lock variables
4. Verify whether a privileged role can reset the guard variable during execution via a separate function
5. Check if the contract interacts with callback tokens (ERC777, ERC721 with `onERC721Received`, or contracts with `receive`/`fallback`) that hand control to an arbitrary address
6. Confirm there is no `nonReentrant` modifier (OpenZeppelin `ReentrancyGuard`) on the vulnerable function

*False Positives:*
- When external calls are made to trusted, immutable addresses (e.g., WETH) that do not hand execution control to arbitrary callers
- When the function already uses OpenZeppelin `ReentrancyGuard` or an equivalent dedicated reentrancy lock
- When the state change after the call is idempotent and repeated execution has no additional effect
- When the callback token is strictly an ERC20 without hooks (no ERC777 or custom callbacks)

## Reward Distribution Accounting Errors (34 findings, mixed)

*Detection Heuristics:*
1. Check `rewardPerToken()` for periods where `totalSupply == 0` -- rewards accrued during these periods are typically lost forever
2. Look for `claimRewards` functions that accept epoch/period parameters without validating they are in the past
3. Identify admin functions that change reward parameters (rate, weight, duration) without first calling `updateReward()` or equivalent settlement
4. Check if reward token addresses can equal the staking token address, creating circular dependencies
5. Verify that duplicate reward tokens cannot be added to `extraRewards` arrays (double-counting rewards)
6. Look for rounding errors in `notifyRewardAmount` where `reward / duration * duration < reward`, leaving dust locked

*False Positives:*
- When `totalSupply == 0` periods are impossible by design (e.g., protocol always has a minimum stake)
- When reward claiming properly validates epoch boundaries against the current epoch
- When admin functions include `updateReward(address(0))` calls before parameter changes
- When the protocol uses a pull-based reward model where unclaimed rewards roll over

## Selfdestruct and Implementation Destruction Risks (4 findings, mixed)

*Detection Heuristics:*
1. Search for `selfdestruct` usage in any contract that holds user funds or serves as a proxy implementation
2. Check if implementation contracts behind proxies are initialized in the constructor or have initializer protection
3. Look for sale/auction contracts that use `selfdestruct` for cleanup -- verify no function can be called after destruction
4. Identify `delegatecall` in contracts that could be targeted with a `selfdestruct` payload
5. Check if the protocol relies on `selfdestruct` behavior that will change or be removed under EIP-4758
6. Look for race conditions where `selfdestruct` and subsequent calls can happen in the same transaction

*False Positives:*
- When `selfdestruct` is used in a contract that is never a delegate target and holds no user funds post-destruction
- When the implementation contract is properly initialized in the same transaction as deployment
- When `_disableInitializers()` is called in the implementation constructor (OpenZeppelin pattern)
- When the protocol is deployed on chains that have already deprecated `selfdestruct`

## Signature and Hash Verification Issues (11 findings, mixed)

*Detection Heuristics:*
1. Search for `ecrecover` calls and verify the returned address is checked against `address(0)`
2. Look for signature verification without EIP-712 domain separator (missing `chainId`, `verifyingContract`)
3. Check if nonces are used and incremented to prevent signature replay
4. Identify hash construction using `abi.encodePacked` with variable-length types that can create collisions
5. Look for truncated hash usage (e.g., `bytes4(keccak256(...))`) in security-critical contexts
6. Verify that multisig threshold checks properly handle the case where `ecrecover` returns address(0)

*False Positives:*
- When the contract uses OpenZeppelin's ECDSA library which handles address(0) checks
- When EIP-712 typed structured data is properly implemented with domain separator
- When replay protection is handled at a higher layer (e.g., protocol-level nonces)
- When hash truncation is used only for non-security-critical purposes (e.g., event indexing)

## Unsafe ERC20 Token Handling (11 findings, medium)

*Detection Heuristics:*
1. Search for direct calls to `IERC20.transfer()`, `IERC20.transferFrom()`, and `IERC20.approve()` without wrapping in OpenZeppelin's `SafeERC20` library
2. Check if the protocol uses `require(token.transfer(...))` pattern which fails for tokens that do not return `bool` (USDT on mainnet)
3. Look for deposits that record `amount` parameter directly without measuring the actual balance change (`balanceBefore` / `balanceAfter` pattern)
4. Check if the protocol documentation or code assumes all tokens are standard ERC20 compliant while accepting arbitrary token addresses
5. Look for `approve` calls that do not first set allowance to 0 before setting a new value (some tokens like USDT require this)

*False Positives:*
- When the protocol only supports a known set of standard-compliant tokens (e.g., WETH, DAI, USDC v2)
- When `SafeERC20` from OpenZeppelin is already imported and used throughout
- When the protocol documentation explicitly states that non-standard tokens are not supported and validates token addresses at deployment
- When the contract is on a chain where all major tokens are ERC20 compliant

## Unsafe Type Casting and Downcasting (8 findings, mixed)

*Detection Heuristics:*
1. Search for explicit type casts to smaller types: `uint80(...)`, `uint48(...)`, `uint32(...)`, `int8(...)`, etc.
2. Check if the source value can realistically exceed the target type's range
3. Look for accumulated values in loops or across multiple calls that could overflow the smaller type
4. Identify user-supplied values (`msg.value`, function parameters) that are downcast without validation
5. Check for `int8(uint8(...))` patterns where unsigned values in the upper half become negative
6. Verify whether Solidity 0.8+ checked arithmetic applies (it does NOT prevent truncation in explicit casts)

*False Positives:*
- When the downcast value is guaranteed to be within range by prior validation (e.g., `require(value <= type(uint80).max)`)
- When OpenZeppelin `SafeCast` library is used for all type conversions
- When the value being cast is a constant or bounded by protocol invariants
- When the target type is large enough for all realistic values (e.g., `uint128` for token amounts)
