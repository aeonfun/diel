# Operating an instance

```bash
aeon status [run-id]       # recent runs, or one run's full record; warns on dead letters and failed unpublished ingests
aeon logs [run-id] [-f|--follow] [--full] [--json]   # record, canonical result and omp log tail (newest run by default); long log lines are cut unless --full; a run that never started shows its reason (its record with --json); --follow streams the trace until the run ends
aeon trace <run-id> [--report]   # delegation tree; --report adds per-turn usage
aeon fetch <run-id>        # download an Actions run's dir so logs, trace and the TUI show it
aeon fetch --unpublished   # apply and push commits Actions ticks could not push
aeon due [--names]         # what is due now, with slot, lateness and policy
aeon skills                # every skill: on/off, schedule, scope, model tier, tools
aeon grants                # the [grants.*] in force, with expiry and capabilities
aeon resources             # model tiers and tool servers, with their health
aeon health                # skill health ranking
aeon usage [--since 7d|2w|24h] [--by skill|provider|model|day] [--json]   # COST is list price; SUB = share run on a subscription (not billed), EST = share Aeon Next priced itself
aeon reconcile [--no-git]  # settle stuck runs and retry the outbox now, commit, and push when it committed (the push carries every unpushed commit; a failed push is a warning; --no-git: neither)
aeon watchdog              # kill a wedged run and clear the lock
aeon circuit [status] | reset <skill>   # failure streaks and paused skills; end one streak now
aeon evidence claim|add|list|show   # claims and the evidence for and against them; status is derived from the entries
aeon campaign create|list|show|next|link|retry|reconcile|pause|resume|cancel   # a durable objective: dependent tasks, each linked to the runs that did it
aeon outbox [list] | retry [run-id]
aeon resume <run-id> [--force] [--confirm]   # restart a partial or failed run from its checkpoint (local only)
aeon choose <run-id> a|b|neither
aeon selfcheck [--json]
```

`aeon run` takes `--var`, `--model provider/model`, `--timeout 90m`,
`--confirm`, `--no-git` (no pull, commit or push), `--no-score`,
`--no-notify` and `--json`. `--model` pins one manual run without
editing `aeon.toml`; it disables provider fallback and
`usage_threshold_percent` routing (the run goes to the provider you named,
with no quota check), and fails if omp serves another model. At a terminal it prints the result and a one-line summary;
piped (stdout not a terminal) or with `--json` it prints the run's JSON
record. `run-due` and `run-event` take the same `--no-git`; `run-event` also
takes `--no-score` and `--no-notify`.

A record's `status` is where the run is in its life (`completed` = the engine
finished it); whether the skill worked is `skill_success`. `aeon status`, the
TUI and the printed record's `display_status` combine both: `failed` for a
finished run whose skill failed, `skipped` for one a gate, refusal or provider
limit skipped, `interrupted` for one that was stopped.

- A `<run-id>` is the full id `status` prints, its hash tail (the short id
  the TUI shows, such as `f9bd7b`), or any prefix of either that only one run
  starts with (status, logs, trace, resume, choose, react, approve, langfuse
  send).
- `reconcile` is what `run-due` does at the start of every tick. A run stuck
  before the engine started past `stuck_after_minutes` is marked `lost` and
  re-dispatched under the same idempotency key (at most 3 times); one stuck
  while running is marked `partial` and left for you (`resume`, or `logs` and
  `run`). A run whose process died (killed, machine stopped) does not wait
  for that window: the next run or tick that takes the workspace lock sees the
  holder is gone, says so on stderr, and marks it `partial` with a
  `crashed:` error at once.
- `watchdog` is the out-of-process backstop for a run so wedged the in-process
  reconcile cannot fire: it kills the run holding the lock once its lease is
  150 minutes old, or 30 minutes past the step deadline the run set, and
  reclaims a lock whose holder is already gone.
- The circuit breaker pauses a skill's scheduled and event runs for
  `circuit_pause_hours` after `circuit_fails` unattended failures in a row
  (scheduled, event, delegated). An event for a paused skill is recorded as a
  `circuit open:` policy skip. A run you start by hand (`aeon run`, a
  workflow_dispatch with a skill) counts in the totals and health but never
  opens it; its success still ends a streak. `circuit reset <skill>` ends a
  streak now and is recorded under `memory/events/resets/`, so a rebuilt
  `cron-state.json` keeps it. A failed run on Actions alerts the configured
  channel, a dispatched one included; a local hand run reports in the terminal.
- `evidence` keeps claims made during an investigation, one file per scope at
  `memory/evidence/<scope>.json`. `claim <scope> <claim.json>` records a claim
  as a hypothesis. `add <scope> <claim-id> <entry.json>` appends an entry:
  `assertion`, `reproduction`, `agreement`, `rebuttal`, `verification` (with an
  `outcome` of pass or fail) or `unverifiable`, each naming a run. Nothing sets
  a status; it is derived. The run, skill, model and provider on an entry are
  read from that run's ledger record, so the model recorded is the one that
  ran, and a caller cannot supply them. A reproduction, agreement, rebuttal or
  verification needs a completed run and at least one artifact path that exists
  in the workspace, resolved through symlinks, so a path that leaves it is
  refused. An entry that supports a claim (a reproduction, an agreement or a
  passing verification) also needs a run whose skill succeeded, with its write
  scope intact: a run can complete and still fail its skill, and a verify run
  that found the claim false is recorded that way. A rebuttal or a failing
  verification only lowers a claim, so a completed run is enough for those. A ref can name any regular file in the workspace, so `left an
  artifact` means the file existed and had that content when the entry was
  added, not that it is a proof: its sha256 is stored and `show` flags a later
  change or removal. `show` also flags an entry whose run has no ledger record,
  whose model is not the one the record says ran, or whose ref has no hash, so a
  claim built by editing the file shows what is missing. Statuses: `hypothesis`
  (asserted only, however often), `observed` (a run reproduced it),
  `corroborated` (observed, and a second reproduction or an agreement came from a
  different run on a different vendor; one vendor reached through several
  providers, spellings or model sizes is one vendor, and a run with no recorded
  model never counts as different), `verified` (corroborated, and a verification
  passed from a run that took no other part, on a vendor that never reproduced,
  agreed with or rebutted the claim, wherever that entry sits, and had not
  asserted it before the verification), `contradicted` (a run rebutted a claim
  nothing reproduced, a run's own rebuttal included, which retracts it),
  `needs_validation` (it was reproduced and a run rebutted it, so a person
  decides) and `unverifiable`. Agreement between models never reaches `verified`
  on its own, and one vendor alone never does. `memory/evidence` is engine-owned:
  a pack cannot be granted write access to it.
- `campaign` keeps a long objective as one file, `memory/campaigns/<id>.json`:
  tasks that name a skill, an optional `var` and model, and the tasks they wait
  for. `create <spec.json>` stores it, `next <id>` prints the `aeon run`
  commands for the tasks that may start now (dependencies done, under
  `max_concurrent`, before the deadline), and `link <id> <task> <run-id>`
  attributes a run to a task, once. The run must already have a record in this
  workspace, be of the task's skill, and not predate the campaign.
  `reconcile <id>` reads the linked run records and moves each task on, with no
  model involved: a run counts as done only when it finished with `skill_success`
  true and in scope, and of the task's skill. A failed or lost run returns the
  task to pending until `max_attempts` is spent. A run the engine itself kept from
  running (a rate limit, a paused provider, a spend cap, an interrupt) returns the
  task to pending and costs no attempt. A run that ended `partial` may have had a
  side effect, so it fails the task at once. A linked run with no record after 30
  minutes counts as lost, and a task behind a failed one is cancelled.
  `retry <id> <task>` puts a failed task back with its attempts renewed, with the
  tasks cancelled behind it, and reopens a failed campaign. The campaign
  completes when every task did and fails when none can run. `pause`, `resume`
  and `cancel` are the operator's. The commands that write refuse while a run
  holds the workspace. Nothing here starts a run.
- `outbox` (or `outbox list`) lists notifications not yet delivered. Each is
  retried every tick, and before every `run` and `run-event` (a `--no-notify`
  run sends nothing), by the executor that queued it (an older, unstamped one by the owner;
  the `EXECUTOR` column names it);
  after 12 failed attempts it moves to `memory/outbox/dead/` (`doctor` warns),
  and `outbox retry` puts it (or every dead one) back in the queue, commits
  `memory/outbox` and pushes when there is an origin (exit 1 if that push
  fails: run `aeon sync`). An item Actions queued is then retried on the next
  Actions tick, not by a run here.
- `choose` picks the winning variant of a `choose-best` run and promotes it to
  `output/<skill>/latest.md`; `react <run-id> up|down` records your verdict on
  any run.
- `selfcheck` checks the instance's success criteria against the evidence in
  the workspace and prints pass, fail, needs-live or no-data for each. It exits
  nonzero on a failure, and `run-due` reports any failing criterion each tick.
- The heartbeat loop (`[heartbeat] enabled` plus `[skills.monolith] enabled`,
  since each tick runs monolith; local daemon only; each worker it delegates to
  must be enabled too, or the tick's hand-off is refused, and `doctor` lists
  the disabled ones) keeps durable
  intentions: `aeon intentions list|add <note>|tend|done|drop <id>`,
  `aeon wake` shows the next self-scheduled wake (`wake now` clears it so
  the next tick runs instead of waiting; `wake set <duration|HH:MM> [reason]`
  schedules one), and `aeon heartbeat tick` (or bare
  `aeon heartbeat`) runs one step by hand. Only a tick acts on the monolith's
  decision: `aeon run monolith` records the decision in
  `output/monolith/latest.md` and stops there (no share is queued, nothing is
  delegated), and says so.
- `aeon daemon install` (macOS) runs `run-due` on `tick_seconds` from a
  LaunchAgent with its own checkout; `uninstall` and `status` manage it. The
  checkout pulls whatever origin has, so the agent runs nothing from it: it
  runs the engine's own copy of the launcher, kept next to daemon.env outside
  the workspace, and builds the engine pinned at install (the workflow's
  `ENGINE_PIN`, refused while aeon.toml disagrees) into its own dir there,
  never aeon.toml's source or the checkout's code. A pulled change to the
  launcher, the workflow pin or `[actions]` is logged and shown by `doctor`,
  and takes effect only when you run `aeon daemon install` again. Each
  workspace gets its own agent (`fun.aeon.aeon.<name>-<hash>`), so two
  workspaces tick side by side. An agent from before v0.2.3 used one shared
  `fun.aeon.aeon` label: `install` replaces it when it ticks the same
  workspace, and `status` names it otherwise (`daemon uninstall --legacy`
  removes it). `install` refuses a workspace inside ~/Desktop, ~/Documents,
  ~/Downloads or iCloud Drive: macOS privacy protection keeps launchd out of
  them, so the first tick would hang. Move or clone it (for example to
  `~/aeon/<name>`) and install there, or pass `--force`.

### Keeping the laptop in sync

An instance runs on Actions and on your Mac at once, and both push to the same
repo. Your own clone stays current without manual steps:

- After each tick the daemon pushes what it committed, then fast-forwards your
  workspace (the one it was installed from) to origin. It only moves a clean
  tree on the same branch with no commits of its own, and never while a run
  holds that workspace. A dirty or diverged workspace is left alone and
  `status` and `doctor` say so ("workspace 3 commit(s) behind origin/main,
  dirty ..., run aeon pull").
- `aeon run`, the TUI on start, and every TUI run pull first, so a skill
  you run by hand reads current state (`--no-git` skips it).
- `aeon pull` pulls without pushing; `aeon sync` pulls then pushes.

A pull or push never stays stuck on a conflict. The rollups (cron-state,
ranking, daily logs, provider and grant records) are rebuilt or merged. Any
other JSON state file (a skill's seen list, a findings ledger) is merged: lists
are a union matched on `id`, `run_id`, `key`, `slug`, `repo` or `url`, objects
merge key by key, and where both sides changed one value origin wins. Anything
else keeps origin's version and saves yours, committed, under
`memory/conflicts/<UTC time>/<path>` (listed in `memory/conflicts/<UTC time>.json`;
a second batch in the same second gets `<UTC time>-2`), and one Error alert per
sync names the files. `aeon doctor` warns while any batch is there. Once you
have compared the saved copies and copied back what you need, remove the batch
to clear the warning:

```bash
git rm -r -q memory/conflicts/<UTC time> memory/conflicts/<UTC time>.json
git commit -m "resolve sync conflict <UTC time>"
aeon sync
```

Setup and maintenance:

```bash
aeon auth login|logout [provider]   # the aeon omp profile; auth list (or status) shows its logins
aeon auth providers                 # provider ids omp can log in to
aeon auth export|seed|push-secret [provider] [--profile name]   # the profile's OAuth credential as base64, restored from AEON_OAUTH_<PROVIDER>, or pushed as a repo secret (auth token mints a durable one instead)
aeon omp status|setup               # which omp a run uses and the pin; install the pinned build
aeon source [show] | set <owner/repo> [--ref <ref>] | clear   # the engine Actions builds; clear builds from this repo
aeon pack list | disable <skill> | remove <name>   # installed packs; turn a pack skill off; uninstall a pack and its skills
aeon toolchain key|stage            # Actions: the toolchain cache key, and staging the toolchain before any skill runs
```

`aeon tool <name>` holds helpers a skill calls from its own shell during a
run (bare `aeon tool` lists them): `checkpoint --stage <name> --artifact
<file>` saves a checkpoint `resume` restarts from, `repo-target` canonicalizes
a repo target before anything is fetched, `ledger-match --ledger FILE --repo TARGET
--clone DIR` reads candidate fingerprints on stdin and says which the findings
ledger already knows, `scanner-result` converts Semgrep, TruffleHog, OSV Scanner
and DeepSec output into validated scanner receipts, and `deepsec-bounded` runs
deepsec under time limits so a setup stall cannot eat the run (`--background STATE`
starts it detached beside other work, `--wait STATE` joins it later).

`computer-use` and `mcp` are engine plumbing: `computer-use status|stop|resume|log`
is the operator's view of the computer-use guardrails, and the `proxy`
subcommands are launched by omp during a run, never by hand.

## Recall

`aeon recall <query>` searches the workspace's markdown knowledge (`memory/`,
`skills/`, `soul/`, `STRATEGY.md`, `AGENTS.md`) and prints the notes most relevant
to a query, ranked with a snippet. It is a BM25 keyword index
(`internal/retrieval`) built in memory on each call, with no model or network.
It is for the operator: nothing from it is injected into a skill's run.

```bash
aeon recall --k 3 skill health circuit breaker
```

## Approvals

Aeon Next never auto-merges. When a run opens a self-evolution or maintenance PR it
records a pending approval and sends a decision card: Telegram with tappable
Approve/Reject buttons, Slack with a PR link and the exact commands (an incoming
webhook cannot receive a button click). Approving squash-merges the PR over the
REST API (the way agent-authored PRs merge reliably); rejecting closes it.

```bash
aeon approvals            # list runs awaiting a go/no-go
aeon approve <run-id>     # merge the held PR
aeon approve <run-id> --reject
aeon approvals poll       # ingest Telegram button taps once (run-due does this each tick)
```

The scheduler ingests Telegram taps every `run-due` tick on the schedule's owner
(`approvals poll` works anywhere); the button routes to the
same `Approve` path as the CLI, so a tap and a command do the same thing. A skill
sets how its approved PR merges with `merge_method` in `skill.toml`/`aeon.toml`
(`squash` default, `merge`, or `rebase`).

Only an approver can tap. With `TELEGRAM_CHAT_ID` set to your private chat with
the bot (the usual setup) that is you: a private chat id equals your user id. In
a group chat every other member is refused unless their Telegram user id is in
`TELEGRAM_APPROVER_IDS` (comma-separated, e.g. `12345,67890`). Approving merges
exactly the commit the run pushed for review: if the PR branch moved after the
card was sent, GitHub refuses the merge, so review the new head and merge it by
hand.

## Ranking work (RISE)

The scorer grades a run after the fact; RISE ranks candidate work before any is
run. A discovery skill (`propose-work`) writes candidates to `memory/candidates/`
with a four-part score - reach, impact, strategic-fit, ease, each 0-25. `aeon
rank` orders them by impact points (`round(impact / 2.5)`), then full RISE total,
then recency, so the scheduler and operator spend budget on the highest-leverage
work.

```bash
aeon rank --top 5            # or -n 5
```

## Mining your coding-agent history

`history-miner` finds the work you keep doing by hand in Claude Code and Codex
and turns the best of it into skill proposals. It writes up to 5 RISE-scored
candidates to `memory/candidates/` and queues the top one for `skill-writer`,
which drafts it as a proposal PR. It is on demand only and never enables or
schedules anything.

```bash
aeon history                 # preview exactly what the skill will see ([--days N] [--project SUBSTR] [--headless] [--json])
aeon run history-miner       # mine the last 60 days
aeon run history-miner --var "days=30 project=api focus on release chores"
```

The model never reads your transcripts. Before the run the engine reads them
from its own home (`~/.claude/projects` and `~/.codex/sessions`, or
`$CLAUDE_CONFIG_DIR` / `$CODEX_HOME`) and writes a digest to
`.aeon/history/agent-history.json` (gitignored, removed after the run). The
digest keeps only session titles, each session's opening prompt, shell commands
as `binary subcommand`, slash commands, MCP tool names, and project folder
names. Tool output, file contents and subagent sessions are dropped; headless
`claude -p` / `codex exec` runs are skipped unless you pass `headless=true`.
Every string is masked for known secret values and credential-shaped text
(keys, tokens, private keys, emails), and your home path becomes `~`.

A skill gets the digest only by declaring the `local_history_read` capability,
and only on a local run under an active grant (`init` adds `[grants.history]`;
set `revoked = true` to turn it off). history-miner has no shell: it hands its
top idea to skill-writer with a follow-up request (below). Like every Aeon Next
check this is not a sandbox, and the skill is told never to read past its
digest.

### Follow-up runs

A run with a shell delegates with `aeon delegate <skill> [--var value]
[--handoff json]`. The parent defaults to `$AEON_RUN_ID` (`--parent
<run-id>` names one; only a run in flight is accepted), `--action` defaults to
`run`, and the child must be listed in the parent's
`[skills.<name>.delegate]`. `--handoff` takes `{"type": "...", "version": 1,
"payload": {...}}`, which the child gets in its prompt and
`$AEON_HANDOFF_FILE`.

A skill that may delegate (`[skills.<name>.delegate]`) can start one child run
without a shell. It writes `output/<name>/followup.json`:

```json
{ "skill": "skill-writer", "var": "the request for the child" }
```

Once the run has finished and succeeded, the engine starts that child the way
the heartbeat loop does, after the same delegate check as `aeon delegate`.
Only a file this run wrote counts, only a top-level run may ask, and the
parent's `--no-git` / `--no-notify` / `--no-score` carry over. The run record
keeps the request under `follow_up`; a refused one (no delegate block, a child
not in it, a delegated run asking, a malformed file) starts nothing and says
why in `follow_up.error`. The parent's message already said the child would
run, so a child that does not succeed alerts the channel: a failure as any
unattended run does, and a policy skip (a provider refusal with nowhere to
cascade, a usage gate) too. A failed child also fails the `run` / `run-due`
exit code; a skipped one keeps it 0, like the same skip of a top-level run, and
adds an `::error` annotation on Actions.

## Learning from decisions

Every reaction (`react`) and approval is a reward signal. `aeon profile`
tallies them per skill - which the operator consistently upvotes or approves,
which they reject - and the `preference-profile` skill proposes that, through
the maintenance approval flow, into an Operator preferences block of
`soul/SOUL.md`, so skills that read the soul lead with what the operator
repeatedly cares about (`aeon doctor` flags a leftover `memory/me.md` from
before the move). Repeated discovered work is collapsed by a semantic dedupe
key ({project, subject, problem, outcome}, not timestamp) so a skill does not
re-propose a fix it already surfaced.
