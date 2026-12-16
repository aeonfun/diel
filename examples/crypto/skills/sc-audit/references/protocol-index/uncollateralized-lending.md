# uncollateralized-lending

Detection heuristics and false positives per bug category, from audit findings on uncollateralized-lending protocols. See README.md for the source.

## Access Control Bypass (4 findings, medium)

*Detection Heuristics:*
1. Identify all access-control modifiers and check whether they validate `msg.sender` exclusively or also the actual beneficiary addresses (receiver, controller, owner)
2. Trace every path that moves shares or assets to a user-specified address and verify that the destination is validated
3. Look for internal `_transfer` calls that bypass overridden `transfer`/`transferFrom` which contain restriction checks
4. Check for declared-but-unused restriction features (mappings, whitelists) that are never read in enforcement paths
5. Compare the restriction checks across all entry points that result in token movement: deposit, withdraw, redeem, cancel-reclaim, fulfill

*False Positives:*
- When the receiver address is always the same as `msg.sender` by design (no third-party minting)
- When the access restriction is purely informational (off-chain enforcement) and on-chain bypass has no economic consequence
- When the unused feature is explicitly documented as reserved for future use

## Interest Accounting Errors (3 findings, mixed)

*Detection Heuristics:*
1. Check interest accrual functions for integer division that can produce zero for small time deltas while still updating the timestamp or checkpoint
2. Calculate the minimum time interval required for non-zero interest at the protocol's typical rate parameters
3. Trace loan lifecycle state transitions to identify paths where a loan can reach a terminal state (Repaid, Closed) while interest remains unrealized
4. Verify that all fee types declared in configuration (performance fees, establishment fees) have corresponding deduction logic in the code
5. Check if `accrueInterest()` is permissionless -- if so, anyone can call it repeatedly at short intervals to suppress interest growth

*False Positives:*
- When the protocol explicitly documents that sub-interval accrual is best-effort and economically insignificant
- When interest is always realized before principal repayment by enforced ordering (interest-first repayment waterfall)
- When fees are handled entirely off-chain and the on-chain configuration is informational only

## Share Price Manipulation (3 findings, mixed)

*Detection Heuristics:*
1. Trace partial redemption flows to verify that all per-request tracking variables (shares, totalValue, price) are updated proportionally
2. Check for price-locking mechanisms at request time and verify that all fulfillment paths honor the locked price when configured to do so
3. Look for share burn calculations that use optimistic end-of-term return rates instead of actual funded returns, creating an advantage for early claimers
4. Verify that claim ordering cannot affect the amount received when two identical positions claim at different times
5. Check for front-running opportunities around default events where requesters can lock in pre-default prices

*False Positives:*
- When the protocol explicitly documents that current price is always used and there is no request-time locking
- When partial fills are not possible (all-or-nothing redemption)
- When the early-claimer advantage is economically negligible relative to gas costs

## Withdrawal Queue DOS (4 findings, high)

*Detection Heuristics:*
1. Identify queue processing loops and check what happens when the head entry has been deleted or zeroed out
2. Look for `break` conditions on zero-share returns that do not first check whether the entry was processed (deleted) vs. genuinely having zero value
3. Trace cancel/fulfillCancel flows to see if queue request data and vault state are updated atomically
4. Check whether `_reduce()` is called with stale or already-zeroed values after fulfillment functions modify the source variable
5. Verify that `totalQueuedShares` and per-request `shares` remain consistent across cancel, partial-fill, and full-fill paths

*False Positives:*
- When queue entries cannot be deleted or cancelled (no cancel mechanism exists)
- When processing always starts from a fresh index rather than a persisted pointer
- When a separate cleanup function can advance past empty entries before processing resumes
