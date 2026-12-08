# reserve-currency

Detection heuristics and false positives per bug category, from audit findings on reserve-currency protocols. See README.md for the source.

## Access Control State Mismatch (3 findings, mixed)

*Detection Heuristics:*
1. Identify registry-style contracts that maintain both a mapping (struct with fields) and an array for tracking active entities
2. Check if add/register functions unconditionally push to the array regardless of the `active` parameter
3. Look for `hasRole` or similar override functions that add extra conditions (like `validRoles`) beyond the base implementation
4. Trace role revocation, renouncement, and transfer paths to see if they depend on the overridden `hasRole` returning true
5. Verify that toggle functions (activate/deactivate) correctly handle entities that were added with an initial inactive state
6. Check for uniqueness validation when adding entries to prevent duplicate registrations of the same underlying entity

*False Positives:*
- When the array is purely informational and not used for balance calculations or iteration
- When the `active` parameter is always `true` in practice (enforced by calling conventions or UI)
- When role override behavior is intentional and documented, with separate admin paths for cleanup

## Reward Accounting Errors (5 findings, mixed)

*Detection Heuristics:*
1. Look for functions that update cumulative or running-total variables (cumulative APR, total profit, total distributed)
2. Check for early-return paths or zero-amount guards that skip these updates
3. Identify cap/clamp logic (e.g., `if (distributed > balance) distributed = balance`) and verify whether the tracking variable adjusts accordingly
4. Search for `return` statements that occur before state variable assignments, especially in loops processing multiple epochs
5. Verify that dust-check guards (`if (amount + dust >= max) return max`) do not skip profit or reward accounting

*False Positives:*
- When zero-amount epochs genuinely should not contribute to cumulative metrics
- When the skipped update is for a metric that is never read again (dead code)
- When a separate reconciliation mechanism corrects the drift periodically

## Stale State Dependency (4 findings, high)

*Detection Heuristics:*
1. Identify global state aggregators that cache balances or derived metrics (e.g., `collateralRatio`, `totalCollateral`)
2. Trace all functions that read from these aggregators and check if a `sync` call precedes the read
3. Look for intermediate operations between the last sync and the read that modify underlying balances (transfers, swaps, mints, burns)
4. Check whether the stale value feeds into branching logic, price calculations, or distribution ratios
5. Pay special attention to multi-step functions where early steps modify state that later steps depend on through the aggregator

*False Positives:*
- When the aggregator uses live `balanceOf` calls instead of cached values
- When the magnitude of staleness is negligible relative to the decision threshold (e.g., tiny rounding differences)
- When the sync is guaranteed to happen in the same transaction via a modifier or hook before the read

## State Update Ordering (4 findings, mixed)

*Detection Heuristics:*
1. Search for patterns where a storage variable is set to zero or a new value, then immediately read back for use in a different computation
2. Identify functions with `return` statements that occur before state variable updates (especially profit, balance, or counter variables)
3. Look for array swap-and-pop patterns where the index is sourced from a struct field that was already modified
4. Check for public functions that modify shared state (like `activeEpoch`) that can be called by anyone, potentially front-running admin functions that depend on that state
5. Trace the order of assignments and reads within multi-step functions to detect use-after-modify antipatterns

*False Positives:*
- When the zeroed/modified value is intentionally the correct input for subsequent logic
- When the early return path is genuinely a terminal state that requires no further updates
- When a front-runnable function has access controls that prevent adversarial invocation
