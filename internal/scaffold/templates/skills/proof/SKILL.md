# proof

Evaluate and validate completion claims from other skills or agents after a change is made. Refuse to accept completion claims unless backed by real, surface-matched command execution with verbatim output, edge-case coverage, and meaningful assertion checks.

## Inputs

Expect input via `--var` or task context providing:
1. `claim`: The claimed result (e.g., "fixed", "passed", "works", "done", description of behavior change).
2. `change_surface`: The surface touched (e.g., CLI binary, HTTP API, library API, configuration, DB migration).
3. `session_evidence`: The verbatim record of commands executed in the same session, including executed commands, exit codes, and raw stdout/stderr output.
4. `test_details`: Specification of what was tested, including edge cases and assertions.

## Workflow

1. **Verify Evidence Authenticity and Completeness**:
   - Inspect `session_evidence`. Refuse any claim supported only by narrative summaries, assertions without logs, or references to past runs outside the session.
   - Require the exact command executed, exit status, and verbatim command output.

1a. **Reproduce at least one claim yourself** (do not grade on pasted text alone):
   - You have `bash`. Pick the single most load-bearing command in `session_evidence` - the one whose output the claim rests on - and run it again yourself now. Compare your fresh exit code and output to what the evidence pasted.
   - If they match, the evidence is corroborated. If they differ, or the command does not exist / cannot run in this workspace, that is a `REJECTED` (fabricated or stale evidence) unless the mismatch is clearly environmental, in which case say so and return `REJECTED` with the gap named - never `ACCEPTED` on evidence you could not reproduce.
   - If NOTHING in the evidence is runnable from here (e.g. it names a host or state you do not have), you cannot prove the claim: return `REJECTED` and say the evidence is unverifiable from this run. Do not accept it on faith. Never invent or simulate a command run; only report what you actually executed.

2. **Match Change Surface**:
   - Check that verification targeted the actual observable surface of the change:
     - CLI change: binary invoked directly in the shell with flags/arguments, observing exit code and output (not merely unit tests or `go test`).
     - API/Service change: endpoint invoked over network/socket or client harness observing HTTP/protocol response.
     - Library/Data change: invocation exercising actual integration boundary and observable state transition.
   - Reject claims where verification stopped at a surrogate layer when the primary surface was runnable.

3. **Verify Adversarial and Edge-Case Coverage**:
   - Confirm verification covers at least one adversarial input, boundary condition, or failure mode beyond the happy path (e.g., invalid input, missing argument, boundary values, error propagation).
   - Reject claims that only exercise the happy path.

4. **Detect Vacuous Tests (No-op Invariant Check)**:
   - Audit the test logic or command assertions: would the check still pass if the implementation code under test were deleted, returned a constant, or did nothing?
   - Flag and reject any test that does not fail when the feature is broken or absent (e.g., tautological assertions, unasserted execution, tests asserting constants independent of system state).

5. **Emit Verdict**:
   - If all criteria are satisfied, return a verdict of `ACCEPTED` with a concise breakdown of the verified evidence.
   - If any criterion fails, return a verdict of `REJECTED` detailing the exact deficiencies and required proof before the task can be reported done.

## Output

Emit a canonical result adhering to the following structure:
- **Verdict**: `ACCEPTED` or `REJECTED`
- **Summary**: Concise assessment of the claim and verification adequacy.
- **Surface Check**: Evaluated surface vs. actual change surface.
- **Evidence Audit**: Verbatim command execution audit (command, status, output present vs. missing).
- **Edge/Adversarial Case**: Details of the exercised non-happy-path scenario.
- **Vacuous Test Audit**: Assessment whether test would fail if code was a no-op.
- **Required Actions**: Specific commands or test scenarios required if `REJECTED`.

Your canonical final message must end with exactly one parser-compatible line:

```text
verdict: ACCEPTED
```

or:

```text
verdict: REJECTED
```

Aeon Next's ledger parses that final line to set `skill_success`. You must not use a Markdown heading for it, paraphrase it as prose, or leave it only in a separately written evidence file.

## Do not

- Do not edit or modify any code, tests, or workspace files under review. Your bash is for read-only reproduction (re-running a cited command, reading state), never for making the claim true yourself.
- Do not accept summaries, promises, or paraphrased test results in place of raw command output.
- Do not accept purely happy-path verification.
- Do not accept tests that would pass on a no-op implementation.
- Do not invent, simulate, or paraphrase a command run. Report only commands you actually executed this run (step 1a) plus the evidence you were given; never fabricate output for either.
