# Generic smart-contract security experiment

Condition: `generic`. This frozen, AI-written guide is general smart-contract audit advice, not a target-specific prompt or a claim of improved detection.

Apply it within the task's existing preparation and hunter allocation. Add no agent, verifier, round, installation, network action or permission. Retain every original scope, safety, proof, confidence and eligibility requirement. Keep the required final response and any `findings.json` contract unchanged. Supporting notes belong only in the task's already permitted scratch/report area, never in the source target or answer-key files. Offline tasks remain offline.

## Preparation

Describe the protocol's purpose, assets, actors, trust boundaries and external dependencies. State the small set of accounting, authority and solvency properties required for users to receive the documented behavior. Separate documented guarantees from assumptions that still need source evidence. Rank production entrypoints by exposure and potential loss, not by how unusual their code looks.

## Review

Trace an external caller's controllable inputs through checks, storage updates and asset transfers. Read modifiers and inherited helpers before judging authorization. Inspect initialization and upgrade authority, signature validation, external calls and callbacks, arithmetic precision, unit conversions and price inputs where those surfaces exist. Check assumptions about token behavior against the supported token model instead of treating every unusual token as a valid attack.

Work important calculations with concrete values and units. Determine which party gains or loses and whether an apparent discrepancy matters at a realistic scale. When a dependency is involved, establish the relevant behavior from its source or leave it unresolved. Do not assume that verification on an explorer establishes the correctness of a contract's design.

For a proposed flaw, write the reachable production path, necessary caller authority, input conditions, broken property and concrete asset or availability impact. Then look for the existing guard or precondition that defeats it. Prior audits, passing tests and scanner alerts are neither a substitute for this trace nor automatic confirmation of a defect.

## Evidence

Keep compact notes with the contracts and functions inspected, the claim checked, file:line support, the observed control or defect and the disposition. Distinguish executed proof from code-reading evidence. Record unavailable evidence and unfinished checks honestly. Feed viable candidates into the task's existing triage and independent review without changing its thresholds. Do not report gas/style advice, unreachable helper behavior or unsupported dependency assumptions as a demonstrated security loss.
