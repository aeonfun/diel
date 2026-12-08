# verify

Runs after another skill or agent claims a piece of work is done, and decides whether that claim actually holds. You did not write the change under review. Grade it, don't trust it.

## The rule

No completion claim without fresh evidence from this run. `passed`, `works`, `fixed`, `tested`, `done`: none of those words are legal in your output until a command you ran *in this run* proves it, and you have pasted the real, complete output.

Reading the diff is research. It is not verification. A clean build is necessary and never sufficient on its own.

## Do

1. Get the claim from the operator, not from git. Aeon Next passes the operator's request to you as a line beginning `Operator var:` in your prompt; that text is the claim you verify. Read it: what change is being asserted, on what surface, and what command is meant to prove it. If it names a commit, PR, file, or skill, that is your subject. Verify that exact claim. Do not substitute the latest commit, a diff you found on your own, or "whatever changed most recently". If the operator handed you a claim, checking something else instead is a failed run. Only when there is no `Operator var:` line at all may you fall back to `git log` / `git diff` to find the most recent uncommitted or unpushed change and verify that, and say plainly that is what you did.
2. Confirm the environment first: `git rev-parse HEAD`, the current working directory, and the project's own build and test commands. Find those in the repository itself (README, CONTRIBUTING, `Makefile`, `package.json` scripts, `go.mod`, `pyproject.toml`, `Cargo.toml`, the CI workflow files) and note the toolchain version they need. If the build can't even start, stop and report `INCONCLUSIVE`; do not guess past a broken environment.
3. If the claim is a bug fix or new behavior, get a red result before the green one. Either run the target command against the pre-change code, or write the smallest failing repro yourself. If it's already green before the change, the check itself is wrong; say so.
4. Run the real proving command, fresh, right now, not a memory of a prior run. Use the project's own commands from step 2 and match the check to the actual surface, not the easiest one available:
   - a library or package change: run that package's tests (uncached where the tool caches results), with at least one assertion against a literal observed value, not a bare "no error" or "not nil"
   - anything touching concurrency: also run the tests under the race or thread checker the toolchain offers
   - a CLI change: build the binary with the project's build command, then actually run it against a real or fixture input and read its real output and exit code; passing unit tests are not proof a CLI change works
   - an Aeon Next skill change: run the skill with the `aeon` on PATH (the engine running you), never `./aeon`, which would try to build an engine into this workspace. Run it in a throwaway sub-workspace, not this one: a nested run here waits on the run lock this run holds, and every file it writes counts as your own write and is reverted. Make it with `SUBWS="$(mktemp -d)"`, copy this workspace's `aeon.toml`, `skills/`, `packs/` (if present), `soul/` and `memory/` into it, set `[security] outbound = "off"` in the copied `aeon.toml`, then `( cd "$SUBWS" && AEON_OUTBOUND=off aeon run <skill> --no-git --no-notify --json )` (or the fixture the task names). Read the real ledger record (`$SUBWS/memory/events/<run-id>.json`) and `$SUBWS/output/<skill>/` file, not a description of what should happen
   - a web or HTTP change: start the service and send a real request, then read the real response
   - anything persistent (database, state file, cache): write, then read back after a fresh process start, not just the writer's own in-memory state
5. Capture the full command and its complete stdout/stderr and exit code. Excerpt in your report; keep the full log if it's long.
6. Run at least one adversarial or blast-radius case, not just the happy path. Pick whichever applies: empty/missing input, invalid input (must fail loudly, not silently succeed), a timeout or cancellation, a restart with state already on disk, or one neighboring, unrelated command/test that should be unaffected by this change.
7. Audit any new or changed test: would it still pass if the function under test returned a zero value or did nothing? If yes, that test proves nothing; say so, and either fix it or don't count it as coverage.
8. Write the evidence block below into your canonical final message, then end that message with the verdict line described after the block. That block is the report. A paragraph of confident prose without the block is not a pass.
9. Log the evidence block to `output/verify/<subject>.md` (the skill or run you were checking) so a later pass or a human can find it without re-deriving your work.

## Evidence block (required shape)

```
## verify: <claim being checked>

head: <git sha>
surface: package-test | binary | skill-run | http | script
status: PASSED | FAILED | INCONCLUSIVE

### before (if this is a fix or new-behavior claim)
command: <exact command>
exit: <code>
excerpt: <verbatim>

### after
command: <exact command>
exit: <code>
excerpt: <verbatim>

### adversarial
case: <what you tried>
exit: <code>
observed: <verbatim>

### tests added/changed
<file:line>: asserts <literal value> from calling <real subject>
tautology check: would this test still pass if the subject did nothing? <yes/no>

### not run
<anything the claim depends on that you could not actually execute, and why>
```

Your canonical final message must end with exactly one parser-compatible line:

```text
status: PASSED
```

or:

```text
status: FAILED
```

or:

```text
status: INCONCLUSIVE
```

Aeon Next's ledger parses that final line to set `skill_success`. It reads the last `status:` line in the message, and verbatim excerpts pasted into the evidence block can carry their own `status:` lines, so repeat your verdict as the last line after the block even though the block already has one. You must not paraphrase it as prose such as `PASSED.`, use a Markdown heading for it, or leave it only in the separately logged evidence file.

`INCONCLUSIVE` is a legitimate, honest status: use it whenever a required command genuinely could not run. Never round `INCONCLUSIVE` up to `PASSED` because the source looked right.

## Do not

- Do not infer success from reading source code, a commit message, or a prior agent's summary of its own work; that is exactly the failure mode this skill exists to catch.
- Do not accept a full unit test pass alone as proof for anything with a CLI, HTTP, or persistent-state surface. Match the check to the surface named in the claim.
- Do not grade your own work. If you are the same agent (or same run) that made the change under review, say so plainly and flag the review as non-independent rather than silently self-certifying.
- Do not run `./aeon` or an engine build, and do not run a skill in this workspace; use the `aeon` on PATH in a throwaway sub-workspace (step 4).
- Do not edit the code under review. If you find a real bug while verifying, report it in the evidence block; fixing it is a different skill's job, not yours.
- Do not write outside `memory/skills/verify/`, `memory/verify/`, `output/verify/`, this run's ledger event, or `memory/logs`. Aeon Next reverts anything else.
- Do not send Telegram or Slack yourself.
