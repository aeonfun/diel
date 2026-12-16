# Contract terminal-state and cross-suite experiment

Condition: `test-lifecycle`. Extend the existing test-reading pass only with terminal-state review and reconciliation of lifecycle assumptions across unit, integration and invariant suites. Do not repeat the existing mock-behavior, fuzz-filter or test-name/assertion checks as this experiment's contribution.

Use only the existing preparation, test-reading and hunter budgets. Add no agent, verifier, round, harness campaign, installation, network action or permission. Keep all original scope, safety, proof and eligibility gates, the final response format and any `findings.json` contract. Write supporting notes only in the task's already allowed scratch/report area, never in the source target or answer-key files. Offline tasks remain offline.

## Map the promised final state

Choose supported, value-bearing lifecycles from the production state machine and protocol documentation, such as a position being closed, a final withdrawal, an expired order being settled, or an epoch completing. Identify what terminal means for each: who remains entitled to value, which liabilities must be discharged and what actions are no longer valid. A pause is not necessarily terminal, and a residual balance is not automatically an error.

Locate unit, integration and invariant/property tests about those lifecycles. Make a compact table naming the suite and test location, initial-state assumptions, actor, transition, assertion and implied production guarantee. Record missing suites as absent evidence, not a defect. Read enough setup to understand the claimed guarantee without expanding the existing test-review allowance.

## Review completion and what follows

Trace a complete supported sequence through the terminal transition and subsequent reachable calls. Check that promised withdrawal, debt settlement, reward claims and release of collateral remain possible for entitled parties, and that completed obligations cannot be replayed or unexpectedly revived. Account for the final participant and the final outstanding obligation where those states are supported. Tie every suspicious result to concrete production behavior and a meaningful loss, not merely the absence of a test.

## Reconcile the suites

Compare lifecycle assumptions across the table. Does a unit property rely on accounting that an integration path changes? Does a stateful invariant ignore an obligation that a scenario test expects to be settled? Are shutdown, failure and success assumptions compatible with one reachable deployment? Read the production path to distinguish incompatible assumptions from harmless differences in test scope.

Record the full sequence, suite assumptions, production file:line evidence, observed entitlement or accounting result and disposition. Keep unresolved assumptions and unreviewed transitions explicit. Only production candidates enter the unchanged triage and independent verification process; test inconsistencies alone are not findings.
