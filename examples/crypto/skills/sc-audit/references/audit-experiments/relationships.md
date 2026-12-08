# Related-operation smart-contract experiment

Condition: `relationships`. Compare operations that are intended to preserve a common security or accounting property, after proving that relationship from the protocol's actual contract.

Use the existing model-building and hunter budgets only. Add no agent, verifier, round, installation, outbound call or permission. Preserve all original safety, scope, proof and eligibility rules and the required final answer, including any `findings.json` format. Supporting notes stay in the task's already permitted scratch/report area, never in the source target or answer-key files. Offline tasks stay offline.

## Establish intended relationships

Use the function inventory, shared storage and documented invariants to identify related operations. Examples include deposit/mint, withdraw/redeem, lock/unlock, open/close, authorize/revoke, and single-position/batch actions. A shared name or visual code similarity is insufficient. Cite the intended common property, the source establishing it, and deliberate differences in pricing, caller authority or settlement semantics.

Prepare a small relationship table with operation locations, relation evidence, actors, authorization, accounting writes, cleanup obligations, limits and batch behavior where present. Assign each row to existing hunters whose scope already includes its contracts.

## Compare the controls and effects

Trace whether every path preserves the intended authority boundary, including alternate overloads, inherited entrypoints and per-item checks in a batch. A privileged operation may intentionally have different powers; show why a purported bypass violates the documented trust model.

For closure, cancellation and revocation, follow residual shares, debt, approvals, collateral reservations, nonces, indexes and pending callbacks into their later consumers. Identify what must be consumed or invalidated and when. Stored residue is a lead only if it remains effective and causes a reachable loss or broken entitlement.

Compare limits using their actual units and intended accounting period. Check cumulative use across related entrypoints and aggregate-versus-per-element treatment. For single and batch variants, compare authorization, fees, rounding, caps, duplicate identifiers, partial failure and atomicity only to the extent their supported relation requires. Do not assume order independence or exact numerical equality where the specification permits a difference.

## Evidence and disposition

Record each supported relation, intended property, observed checks and effects, concrete production file:line evidence and disposition. For a divergence, trace a complete external-call sequence and quantify who loses what. Shared helper checks and intentional differences reject leads. Missing variants are `not_applicable`; unresolved intent and unfinished comparisons stay explicit coverage gaps. Candidates still require the normal reachability, suppression, proof and independent verification gates. An asymmetry alone never confirms a vulnerability.
