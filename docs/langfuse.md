# Langfuse traces

With `AEON_LANGFUSE_PUBLIC_KEY` and `AEON_LANGFUSE_SECRET_KEY` set, every
run is sent to Langfuse when it ends, skipped runs included. Aeon Next builds the
trace itself from its record and the redacted omp stream, then sends it as
OpenTelemetry spans. omp's own exporter stays off, and the keys never reach omp,
an MCP server, or a skill.

- **A trace** is one run, named `aeon:<skill>`. It holds:
  - one `model call` generation per model call, with tokens, cost and time to
    first token;
  - one tool span per tool call, and under a `task` call one `task sub-agent`
    generation per sub-agent, with its own model and cost;
  - the scorer, as an evaluator;
  - one span per attempt when the cascade switched provider;
  - a `nested run: <skill>` agent span, with that run's own model and tool
    calls, under the tool call that started a nested `aeon run` (sent
    with the stricter of the two skills' `content` levels).
- **Grouping:** a delegated run shares its parent's session. The trace's user
  is the audit target (`owner/repo`, or `onchain:<chain>:<address>`) when the
  run has one, so Langfuse's Users page shows cost per target. Tags include
  `skill:<name>` and `repo:<owner/name>`, the instance repository
  (`GITHUB_REPOSITORY` on Actions, the github.com `origin` remote locally,
  no tag when neither names one), so instances sharing one project split by
  repo; the chat traces carry it too. Release is the engine version; version
  is the first 12 hex of the skill's digest (`skill.toml` + `SKILL.md`).
- **Scores:** `quality` (the scorer's 1-5 grade) and `quality.<dimension>`,
  `run_ok` (the run succeeded), `operator` (your `aeon react` up or down),
  and, read from the security skills' ledgers after the run: `recall_hit` (one
  per advisory scanner-recall measured), `patch_staged` (a patch-rewards hunt
  staged a patch) and `findings_total` (findings in the run's audit receipts).
- **Levels:** a run that failed is `ERROR`. A run the engine counts as a skip
  is `WARNING`: refused before omp started, or a policy skip after it ran (a
  provider refusal). A failed tool call is `ERROR`, except a shell probe that
  came back empty (exit 1 or 2 with no failure printed, such as a missing
  optional file or a grep with no match), which is `WARNING`.
- **Settings chat:** each turn is a `aeon:chat` trace.

```toml
[telemetry.langfuse]
# enabled = false                         # off even with the keys set
# host = "https://us.cloud.langfuse.com"  # default; or AEON_LANGFUSE_HOST
content = "full"                          # full | output | metadata

[skills.vuln-verify]
telemetry_content = "metadata"            # per-skill override
```

`content` sets how much text a trace carries:
- `full`: prompts, model replies, tool input and output, and the result.
- `output`: only the result.
- `metadata`: no text at all.

Every text has already been through the run's secret redaction. Each field is
clipped at 64 KB.

The keys come only from the `AEON_LANGFUSE_*` names. A shell's own
`LANGFUSE_*` keys usually belong to another project, so they are never read.
Locally, put the keys in the environment or in `daemon.env` (see above). On
Actions, add them as repository secrets; the workflow template already maps
them.

Sending never fails or slows a run beyond 20 seconds. The outcome lands in
`.aeon/<run-id>/langfuse.json`, and `aeon doctor` warns about recent
failures.

A delegated child runs inside its parent's omp, without the keys. Its trace is
sent from disk right after the parent's, along with any other recent unsent
run. Only the last attempt's omp output and no prompts survive on disk, so such
a trace has less detail.

Commands:
- `aeon langfuse` shows whether export is on.
- `aeon langfuse check` tests the keys against the host.
- `aeon langfuse send <run-id>` sends one run from disk. It refuses a run
  already sent, since a second send shows the steps twice; `--force` overrides.
- `aeon langfuse sync` sends the last 72 hours of unsent runs from this
  machine, runs refused before omp started included (a short trace with the
  skip reason, at warning level).
