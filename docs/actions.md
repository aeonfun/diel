# Actions

Scheduled runs on your own GitHub Actions, with the same run records, scope
checks and channels as on your laptop. Start from an instance that already
passed `aeon run heartbeat` locally ([Install and first run](install.md)).

## Set up

You need the GitHub CLI signed in (`gh auth login`). For a Claude
subscription you also need the Claude Code CLI (`claude`) installed and signed
in, since `aeon auth token anthropic` runs `claude setup-token` for you.

```bash
cd my-agent
git init -b main && git add -A && git commit -m "init"
gh repo create my-agent --private --source . --push
aeon auth token anthropic --repo <you>/my-agent   # Claude: a long-lived token, stored as a repo secret
aeon secrets push --channels                      # copies the other keys it needs (skill keys, Telegram or Slack)
```

On another provider, pipe its token in instead
(`aeon auth token <provider> --repo <you>/my-agent`, see
`aeon auth providers`), or store an API key with
`gh secret set OPENROUTER_API_KEY --repo <you>/my-agent`.

Prove it works with one run:

```bash
gh workflow run aeon.yml -f skill=heartbeat
gh run watch                      # pick the Aeon Next run; it takes a few minutes
aeon pull && aeon status  # the run record Actions committed back
```

The run shows as `completed` with `ok` under OK. A green Actions run alone is
not proof: the workflow also goes green when it skips (no provider secret) or
when a skill was skipped, so read the run record
([Troubleshooting](troubleshooting.md#actions-run-is-green-but-nothing-ran)).
`aeon fetch <run-id>` downloads that run's trace so `aeon logs <run-id>`
shows what it did.

When skills run: the workflow ticks every hour (4 minutes past) plus 4 minutes
after each enabled skill's slot off the hour (UTC). GitHub drops many cron
ticks; the hourly tick runs a slot whose own tick never came. After you enable a skill or change a
schedule, run `aeon secrets workflow`, then commit and push
`.github/workflows/aeon.yml` with `aeon.toml`; until then the skill waits
for the next catch-up tick. `aeon doctor` warns when the two disagree.

A release build of `aeon init` already pins the source to
`aeonfun/aeon-next` at its own tag, so `source set` is only needed for a fork
or a source build. Any private source repo needs `AEON_SOURCE_TOKEN`, and
that includes `aeonfun/aeon-next` for now (see the note below).
`init` on a TTY asks for the source repo. The scaffolded workflow already maps
a Claude setup-token (`CLAUDE_CODE_OAUTH_TOKEN` → `ANTHROPIC_OAUTH_TOKEN`) and
provider API keys; it skips when neither is set. Skill secrets (PostHog,
Neon, email keys and so on) are mapped by name too, by `aeon secrets
workflow` (see [Secrets](secrets.md)), never by hand. `github.token` is enough
for this repo; a skill that needs org/user APIs needs its own PAT as a named
secret, not as the Aeon Next default.

> **Engine repo visibility (for now).** `aeonfun/aeon-next` is private for
> now, so the engine job cannot clone it with `github.token`: without
> `AEON_SOURCE_TOKEN` it fails with "Repository not found". Make a
> fine-grained token (GitHub, Settings, Developer settings, Fine-grained
> tokens) with Repository access set to only `aeonfun/aeon-next` and
> Contents: Read-only, nothing else, then store it with
> `aeon secrets push AEON_SOURCE_TOKEN` (it checks the token can read the
> repo first). `aeon secrets status` already lists it as required. When the
> repo goes public this note goes away and no token is needed; the workflow
> keeps the same wording in one `AEON_SOURCE_HINT` line.

## Secrets the workflow reads

Named secrets only, never the whole store:

- Provider (subscription, preferred): `CLAUDE_CODE_OAUTH_TOKEN` (mapped to `ANTHROPIC_OAUTH_TOKEN`)
- More subscriptions (durable tokens from `aeon auth token <provider> --repo o/n`):
  `AEON_TOKEN_OPENAI_CODEX`, `AEON_TOKEN_XAI_OAUTH`, `AEON_TOKEN_CURSOR`,
  `AEON_TOKEN_QWEN_PORTAL` (the pinned omp reads no Z.ai durable token, so
  `AEON_TOKEN_ZAI` does not sign Z.ai in; use `ZAI_API_KEY`)
- Provider API keys (cascade fallback): `OPENROUTER_API_KEY`, `ANTHROPIC_API_KEY`,
  `XAI_API_KEY`
- Keys only for a pinned model of their vendor: `OPENAI_API_KEY` and
  `GEMINI_API_KEY` are the platform keys omp's `openai` and `google` providers
  read, used only by a model pinned as `openai/...` or `google/...`. They are
  not a ChatGPT (`openai-codex`) or Gemini CLI (`google-gemini-cli`) login, so
  they do nothing as a `[cascade].order` entry or for auto; ChatGPT needs
  `aeon auth login openai-codex` or `AEON_TOKEN_OPENAI_CODEX`
- Engine source (required while `source_repo` is a private repo, which
  `aeonfun/aeon-next` is for now, see the note below): `AEON_SOURCE_TOKEN` (else
  `GH_OPERATOR_TOKEN`; never `GH_GLOBAL`), a token that can READ that engine
  source repo, not the instance repo. Make it a fine-grained token that selects only that engine repo with
  Contents: Read and nothing else; `secrets push` checks it can read it
  before storing it. Only the engine, update and dispatch jobs hold it, never
  the run job
- Channels: `TELEGRAM_BOT_TOKEN`, `TELEGRAM_CHAT_ID`, `SLACK_WEBHOOK_URL`
- Approvers (optional): `TELEGRAM_APPROVER_IDS`, comma-separated Telegram user
  ids allowed to tap Approve/Reject besides the private-chat owner
- Langfuse (optional): `AEON_LANGFUSE_PUBLIC_KEY`, `AEON_LANGFUSE_SECRET_KEY`,
  and the repository variable `AEON_LANGFUSE_HOST` (see [Langfuse traces](langfuse.md))
- Updates (optional): `AEON_UPDATE_TOKEN`, a token with contents, pull
  requests and workflows write on the instance repo, for the update PR the
  workflow opens (see [Updating](updating.md)). Only the update job holds it

## How the jobs are split

The workflow runs as separate jobs because a skill can read every secret its
own job names: on a GitHub-hosted runner it has sudo, so the runner's memory
(which holds the job's secrets, even those of skipped steps, and the token
that writes caches) is open to it. The **engine** job builds the pinned
engine and checks for updates; the **update** job opens update pull requests;
the **dispatch** job sends approved disclosures. None of them runs a skill.
The **run** job, where skills run, names only `github.token`, the model
logins and provider keys, the channel and Langfuse keys and the skill secrets
`secrets workflow` maps: treat all of those as readable by any skill that
runs on Actions. It never names the source, update or operator tokens or the
cross-repo PAT (`GH_GLOBAL`), and it gets the engine as an artifact it refuses
unless its sha256 matches what the engine job built. The engine job restores
no cache a skill could have written: the built binary is cached under a key
that carries an HMAC of the engine commit with the source token, which the
run job never holds, so without `AEON_SOURCE_TOKEN` (or
`GH_OPERATOR_TOKEN`) the engine is built fresh every tick, a minute or so of
runner time. An artifact counts against Actions storage for its whole
retention, so each engine job also deletes the `engine-<run id>` handoffs of
earlier runs that finished (at once after a success, an hour after a failure
so "Re-run failed jobs" still works); that is why the engine job's token has
`actions: write`. Instance-made handoff artifacts can join the sweep through
`EXTRA_HANDOFFS` on its "Delete spent handoffs" step.

## Schedule and triggers

If no provider secret is set, the workflow skips rather than failing. The
workflow runs `run-due` 4 minutes after each enabled skill's slot (in UTC; a
slot on some days only still ticks daily) plus every hour, which picks up
Telegram approvals, outbox sends, lost-run retries, `when` skills and any slot
whose own tick GitHub dropped. `aeon doctor` warns when far fewer ticks
arrive than the cron lines plan (on your own machine too, when the schedule
owner is `actions`: it reads the workflow's run list with `GH_TOKEN` or your
`gh` login, and warns at once when none of the last 6 hours' planned ticks
came), and the tick-silence alert never waits past 3x the longest planned gap.
`aeon secrets workflow` writes those cron lines between the
`# aeon:schedule` markers from aeon.toml: run it and push the workflow
after a schedule change. GitHub bills each tick (two jobs, a whole minute
each) even when nothing is due, which is why the template no longer ticks
every 15 minutes; delete the markers to keep a hand-written schedule. A
manual dispatch takes a `skill` (and
its `var`) to run one skill, or `update` to open an update pull request. An
external pinger can wake the scheduler between cron ticks with a
`repository_dispatch` of type `aeon-ping`. GitHub event triggers (issues,
comments, pull requests) are commented out in the template: uncomment the ones
a skill's `on = [...]` subscribes to, and they run through `run-event`. An
issue, comment or pull request starts a skill only when its sender is the
repository's owner, or wrote it and is a member or collaborator; on a public
repository anyone else's is skipped before any model call, unless the skill
sets `event_authors = "any"` in `[skills.<name>]`.

One instance repo can tick on Actions and on a local daemon at once, so one of
them owns the schedule: `[scheduler] owner = "actions"` or `"local"`. Unset, it
is `actions` when the repo has the Actions workflow and a GitHub origin, else
`local`. A GitHub origin is `github.com`, `www.github.com`, `ssh.github.com`
(any port), a `*.ghe.com` tenant, or an ssh alias whose `ssh -G` hostname is
one of those. A self-hosted GitHub Enterprise Server cannot be recognized, so
set the owner there (`doctor` warns). A skill with `runtime = "local"` or `"actions"` is scheduled only
there; every other skill only on the owner, so a slot never runs twice. The
owner also polls Telegram approvals, and each machine retries only the messages
it queued. `aeon run <skill>` still works on either machine (a pinned
runtime is still refused elsewhere, as a skip, not a failure). `doctor`,
`status` and `due` name the owner.

### Moving the schedule

To move it from Actions to this machine:

1. Set `[scheduler] owner = "local"` in `aeon.toml`, commit and push it
   (`aeon sync`), so Actions ticks see it and stop running the schedule.
2. `aeon daemon install` (macOS; on Linux add the cron line or systemd timer
   it prints). `doctor` warns when the owner is `local` and no daemon is
   installed here, since then nothing runs the schedule.

To move it to Actions:

1. Set `[scheduler] owner = "actions"` in `aeon.toml`.
2. `aeon secrets workflow` (maps the enabled skills' secrets and the engine
   pin) and `aeon secrets push --missing`, then commit and push `aeon.toml`
   with `.github/workflows/aeon.yml`.
3. `aeon daemon uninstall` here (or keep it: it then runs only skills with
   `runtime = "local"`).

A run already going on the old owner finishes there and is not started again
on the new one. The two share the run history through git, so once the switch
is pushed and pulled the new owner picks up from the last recorded run of
each skill (a slot missed in the switch runs once if it is within `catch_up_hours`).

A GitHub instance is a **state-only** repo (skills, memory, `aeon.toml`) whose
workflow builds aeon from a source repo. It is not a fork of the engine.

The workflow builds the engine its own `ENGINE_PIN` names (top of
`.github/workflows/aeon.yml`, `owner/repo@ref`, or `self` for a repo that
carries `cmd/aeon`), never what `aeon.toml` says at run time: a skill run
can push `aeon.toml`, but `github.token` can never push a workflow change.
`aeon source set` (where you name the engine) and `aeon update` (which
takes the repo from the pin or `aeon.lock`, never from aeon.toml) move the
pin; `aeon secrets workflow` only fills an empty one. Commit and push the
workflow with `aeon.toml`. When the two disagree it may be a skill run's edit:
the tick builds the pin and warns, `doctor`, `secrets workflow` and its
`--check` show both values, and `aeon update` refuses to run. If the edit
is yours, run `aeon source set <repo> --ref <ref>`; if not, put
`[actions]` back.

The engine also never publishes a commit a skill made itself. Around every omp
call the run guard records HEAD, the branches, the tags and the index; when omp
exits it puts them back (the skill's files stay in the working tree, where the
scope check judges them) and flags the run. The one move it keeps is the
current branch advancing by the commits of a child run the skill started with
`aeon delegate`, and only when they touch nothing but that child's own
paths. Such a child commits but does not push; the parent's push carries it.


What a tick on Actions keeps when it runs long:

- **One run at a time, the rest wait.** The workflow's concurrency group
  (`aeon-<branch>`) runs one tick or dispatch at a time, and its `queue: max`
  keeps every run that arrives meanwhile (up to 100) and starts them in
  arrival order, so `gh workflow run aeon.yml -f skill=a`, then `b`, then `c`
  all run. Without `queue: max` (a workflow from before v0.7.3 that you have
  not updated, or GitHub Enterprise Server, which may not have the key)
  GitHub keeps only one waiting run: each newer dispatch, tick or ping
  cancels the one already waiting, so space out dispatches there. Ticks and
  pings queue too: each one that arrives during a long run starts after it
  and is billed (two jobs, a minute each). That is runner minutes only:
  `run-due` pulls first, so it sees the cron entries the run before it
  pushed and finds nothing due again; it only does the housekeeping (approvals,
  sends, retries) and any slot that came while it waited. actionlint
  1.7.12 does not know the `queue` key yet and reports it; GitHub accepts it.
- **Skips are recorded, not failures.** A skill a gate refuses before it
  starts (a `runtime = "local"` skill dispatched here, a critical skill's
  schedule, missing grants, the score gate, the spend cap) gets a run record
  that is committed and pushed like a run's, with its cron entry, so the slot
  is used up and `aeon status` shows why. A `runtime = "local"` dispatch is
  green with a warning annotation; a skill that really fails keeps the job red.

- **Tick budget.** The job exports `AEON_JOB_DEADLINE` (its 130-minute
  timeout less 5 minutes for publishing, room for one skill at the 120-minute
  cap). `run-due` starts the first due skill
  with its timeout cut to what is left, and any later skill only when its whole
  timeout fits; one that does not is recorded as a `tick budget:` skip (not a
  failure) and stays due for the next tick.
- **Push per skill.** Each skill's commit is pushed as the skill finishes, and
  the run is marked `published` only once it is on origin, so a later skill that
  runs the job out of time cannot take finished work down with it. A run whose
  push failed stays `pending` until a later push carries it: the next tick's
  reconcile marks it `published` (on your machine `aeon sync` does it at once;
  on Actions the publish step's sync only pushes, so a settle there never turns
  a push that landed into an unpublished artifact).
- **Unpublished re-ingest.** Commits a tick could not push (a failed push, a
  cancelled or timed-out job) are uploaded as the artifact
  `unpublished-<run>-<attempt>`: a git bundle plus a plain copy of `memory/` and
  `output/`. The next tick replays the bundle onto main, settling conflicts
  as `aeon sync` does (derived state rebuilt, JSON merged, any other file
  kept as main has it with the tick's copy saved under `memory/conflicts/`),
  and pushes it; `aeon fetch --unpublished` does the same from a checkout.
  One that will not apply raises an Error alert once, shows in `doctor`, and
  is left for you. By hand: download the artifact and, in an up-to-date
  checkout of the default branch, run `git fetch <dir>/unpublished.bundle
  HEAD` then `git cherry-pick HEAD..FETCH_HEAD`, settle any conflict and push.
  That replays the tick's commits on top of main, so no force push is needed
  (never `git pull --rebase` the bundle: that rebases main's pushed commits).
- **Cloud traces.** Each tick uploads its run dirs (the redacted omp trace,
  per-turn usage, the notification sent) as `runs-<run>-<attempt>`, kept 14 days.
  `aeon fetch <run-id>` puts one under `.aeon/<run-id>/` here, so `logs`,
  `trace` and the TUI show it; they say so when a cloud run is not fetched yet.
- **Toolchain cache.** The security toolchain the enabled skills declare
  (semgrep, trufflehog, foundry, slither, ...) is staged before any skill runs
  and cached on its recipes, refreshed weekly, instead of reinstalling every tick.

An existing instance gets these with `aeon update` (the workflow is an
engine-owned file).
