# Actions

Scheduled runs on your own GitHub Actions, with the same run records, scope
checks and channels as on your laptop. Start from an instance that already
passed `diel run heartbeat` locally ([Install and first run](install.md)).

## Set up

You need the GitHub CLI signed in (`gh auth login`). For a Claude
subscription you also need the Claude Code CLI (`claude`) installed and signed
in, since `diel auth token anthropic` runs `claude setup-token` for you.

```bash
cd my-agent
git init -b main && git add -A && git commit -m "init"
gh repo create my-agent --private --source . --push
diel auth token anthropic --repo <you>/my-agent   # Claude: a long-lived token, stored as a repo secret
diel secrets push --channels                      # copies the other keys it needs (skill keys, Telegram or Slack)
```

On another provider, pipe its token in instead
(`diel auth token <provider> --repo <you>/my-agent`, see
`diel auth providers`), or store an API key with
`gh secret set OPENROUTER_API_KEY --repo <you>/my-agent`.

Prove it works with one run:

```bash
gh workflow run diel.yml -f skill=heartbeat
gh run watch                      # pick the Diel run; it takes a few minutes
diel pull && diel status  # the run record Actions committed back
```

The run shows as `completed` with `ok` under OK. A green Actions run alone is
not proof: the workflow also goes green when it skips (no provider secret) or
when a skill was skipped, so read the run record
([Troubleshooting](troubleshooting.md#actions-run-is-green-but-nothing-ran)).
`diel fetch <run-id>` downloads that run's trace so `diel logs <run-id>`
shows what it did.

When skills run: the workflow ticks every hour (4 minutes past) plus 4 minutes
after each enabled skill's slot off the hour (UTC). GitHub drops many cron
ticks; the hourly tick runs a slot whose own tick never came. After you enable a skill or change a
schedule, run `diel secrets workflow`, then commit and push
`.github/workflows/diel.yml` with `diel.toml`; until then the skill waits
for the next catch-up tick. `diel doctor` warns when the two disagree.

A release build of `diel init` already pins the source to
`aeonfun/diel` at its own tag, so `source set` is only needed for a fork
or a source build. `aeonfun/diel` is public, so the engine job clones it
with no token; a private source repo (a fork or mirror) needs
`DIEL_SOURCE_TOKEN` (see the note below).
`init` on a TTY asks for the source repo. The scaffolded workflow already maps
a Claude setup-token (`CLAUDE_CODE_OAUTH_TOKEN` → `ANTHROPIC_OAUTH_TOKEN`) and
provider API keys (see [Providers on Actions](#providers-on-actions)); it
skips the tick when none is set, and fails it when `[omp] provider` is one a
runner cannot sign in to. Skill secrets (PostHog,
Neon, email keys and so on) are mapped by name too, by `diel secrets
workflow` (see [Secrets](secrets.md)), never by hand. `github.token` is enough
for this repo; a skill that needs org/user APIs needs its own PAT as a named
secret, not as the Diel default.

> **Private forks and mirrors.** `github.token` reads only the instance
> repo, so the engine job cannot clone a private source repo with it: without
> `DIEL_SOURCE_TOKEN` it fails with "Repository not found". Make a
> fine-grained token (GitHub, Settings, Developer settings, Fine-grained
> tokens) with Repository access set to only that source repo and
> Contents: Read-only, nothing else, then store it with
> `diel secrets push DIEL_SOURCE_TOKEN` (it checks the token can read the
> repo first). `diel secrets status` lists it as required when the source
> repo is private.

## Providers on Actions

The Run skill step maps these secrets to the env names omp reads. Before the
skill runs, `diel auth gate` checks one of them reached the runner: with none
the tick skips green and the log says which secret to add; when `[omp]
provider` signs in only through the omp vault, which a runner does not keep,
the step fails with the fix instead of going green with nothing run.

| Provider | Secret on Actions |
| --- | --- |
| Anthropic (Claude) | `CLAUDE_CODE_OAUTH_TOKEN` (setup-token) or `ANTHROPIC_API_KEY` |
| OpenAI Codex (ChatGPT) | `DIEL_TOKEN_OPENAI_CODEX`, or a seeded login in `DIEL_OAUTH_OPENAI_CODEX` |
| Cursor | `DIEL_TOKEN_CURSOR` |
| xAI (Grok) | `DIEL_TOKEN_XAI_OAUTH` or `XAI_API_KEY` |
| Z.ai | `ZAI_API_KEY` |
| OpenRouter | `OPENROUTER_API_KEY` |
| Bankr | `BANKR_API_KEY` |
| Moonshot (Kimi API) | `MOONSHOT_API_KEY` |
| DeepSeek | `DEEPSEEK_API_KEY` |
| Qwen Portal | `DIEL_TOKEN_QWEN_PORTAL` |
| Kimi Code | none: vault sign-in only, run it locally |
| GitHub Copilot | none: vault sign-in only, run it locally |
| Any other API-key provider | its key (`diel auth providers`), mapped by `diel secrets workflow` once it is `[omp] provider` or in `[cascade] order` |

Store a key with `diel secrets set NAME` (value on stdin; it sets the repo
secret too) or `gh secret set NAME --repo owner/name`. For Kimi models on
Actions, use a Moonshot API key (`MOONSHOT_API_KEY`).

## Secrets the workflow reads

Named secrets only, never the whole store:

- Provider (subscription, preferred): `CLAUDE_CODE_OAUTH_TOKEN` (mapped to `ANTHROPIC_OAUTH_TOKEN`)
- More subscriptions (durable tokens from `diel auth token <provider> --repo o/n`):
  `DIEL_TOKEN_OPENAI_CODEX`, `DIEL_TOKEN_XAI_OAUTH`, `DIEL_TOKEN_CURSOR`,
  `DIEL_TOKEN_QWEN_PORTAL` (the pinned omp reads no Z.ai durable token, so
  Z.ai signs in with `ZAI_API_KEY`)
- Provider API keys (cascade fallback): `OPENROUTER_API_KEY`, `ANTHROPIC_API_KEY`,
  `XAI_API_KEY`, `BANKR_API_KEY`, `ZAI_API_KEY`, `DEEPSEEK_API_KEY`,
  `MOONSHOT_API_KEY`. Any other `[omp] provider` or `[cascade] order` key
  (for example `MISTRAL_API_KEY`) is mapped by `diel secrets workflow`
- Keys only for a pinned model of their vendor: `OPENAI_API_KEY` and
  `GEMINI_API_KEY` are the platform keys omp's `openai` and `google` providers
  read, used only by a model pinned as `openai/...` or `google/...`. They are
  not a ChatGPT (`openai-codex`) or Gemini CLI (`google-gemini-cli`) login, so
  they do nothing as a `[cascade].order` entry or for auto; ChatGPT needs
  `diel auth login openai-codex` or `DIEL_TOKEN_OPENAI_CODEX`
- Engine source (required only when `source_repo` is a private repo, such
  as a private fork or mirror, see the note above): `DIEL_SOURCE_TOKEN` (else
  `GH_OPERATOR_TOKEN`; never `GH_GLOBAL`), a token that can READ that engine
  source repo, not the instance repo. Make it a fine-grained token that selects only that engine repo with
  Contents: Read and nothing else; `secrets push` checks it can read it
  before storing it. Only the engine, update and dispatch jobs hold it, never
  the run job
- Channels: `TELEGRAM_BOT_TOKEN`, `TELEGRAM_CHAT_ID`, `SLACK_WEBHOOK_URL`,
  and optionally `TELEGRAM_MESSAGE_THREAD_ID` (a forum topic, see
  [Channels](channels.md#forum-topics))
- Approvers (optional): `TELEGRAM_APPROVER_IDS`, comma-separated Telegram user
  ids allowed to tap Approve/Reject besides the private-chat owner
- Approvals bot (optional): `DIEL_APPROVAL_BOT_TOKEN`, a second Telegram bot
  whose Approve taps merge the self-evolution pull requests the prs job opens.
  Only the prs job holds it. Without it those pull requests are merged on
  GitHub ([setup](channels.md#approvals-bot-for-actions))
- Cross-repo token (optional): `DIEL_CROSS_REPO_TOKEN`, the GitHub token a
  skill with a repository grant gets on Actions (as `GH_GLOBAL`) for work on
  other repos. It must not be able to push to the instance repo: the
  cross-repo-check job, which runs no skill, stops the tick when it can. Use a
  machine account's token, or a fine-grained token that leaves the instance
  repo out. The run job never maps the `GH_GLOBAL` repo secret (only the
  dispatch job does, for approved disclosures)
- Langfuse (optional): `DIEL_LANGFUSE_PUBLIC_KEY`, `DIEL_LANGFUSE_SECRET_KEY`,
  and the repository variable `DIEL_LANGFUSE_HOST` (see [Langfuse traces](langfuse.md))
- Updates (optional): `DIEL_UPDATE_TOKEN`, a token with contents, pull
  requests and workflows write on the instance repo, for the update PR the
  workflow opens (see [Updating](updating.md)). Only the update job holds it

## How the jobs are split

The workflow runs as separate jobs because a skill can read every secret its
own job names: on a GitHub-hosted runner it has sudo, so the runner's memory
(which holds the job's secrets, even those of skipped steps, the job's
`github.token` and the token that writes caches) is open to it. The
**engine** job builds the pinned engine and checks for updates; the
**update** job opens update pull requests; the **publish** job pushes what
the run job committed; the **prs** job opens the pull requests the run job
staged and merges them on approval; the **dispatch** job sends approved
disclosures. None
of them runs a skill. The **run** job, where skills run, names only
`github.token`, the model logins and provider keys, the channel and Langfuse
keys and the skill secrets `secrets workflow` maps: treat all of those as
readable by any skill that runs on Actions.

The run job's `github.token` only reads (contents, pull requests, issues and
Actions), so a skill that reads it cannot push, open or merge a pull request,
or touch issues. The engine there commits each run and pushes nothing
(`DIEL_PUBLISH: defer`); the commits leave the job as a git bundle. The
publish job, on a fresh runner with the engine the engine job built, runs
`diel publish` on that bundle. It first runs `git fsck` on the bundle's
objects and refuses a bundle over 256 MB, with a file over 64 MB, or with
more than 1 GB of files once unpacked. Then it checks each commit on its own:

- Every commit may change the engine's shared bookkeeping: `memory/events`,
  `memory/logs`, `memory/outbox`, `memory/threads`, `memory/dedupe`,
  `memory/cron-state.json`, `memory/grant-usage.json`, `memory/skill-health`,
  `memory/proposals`, `memory/intentions`, `memory/next-wake.json`,
  `memory/MEMORY.md`, `memory/topics`, `memory/candidates`, the provider
  pause files, outbound decisions and sync conflict backups.
- A skill's own `memory/<skill>`, `memory/skills/<skill>`, `output/<skill>`
  and its `permissions.write` paths can only change in a commit the engine
  made for a run of that skill (its subject names the run id). One skill's
  commit cannot write another skill's files or a path another skill's write
  grant opens.
- No commit may touch `diel.toml`, `skills/`, `scripts/`, `soul/`,
  `AGENTS.md`, `STRATEGY.md`, any `.git*` file or folder at any depth
  (`.github/`, a nested `.gitignore`, `.gitattributes`, `.gitmodules`),
  `.mailmap`, a circuit breaker reset (`memory/events/resets`, which only
  `diel circuit reset` writes), a path outside the workspace, a symlink or a
  submodule.

A refused commit is dropped and the rest are pushed, so one bad skill does
not hold back the others; the publish job then fails and alerts on Telegram
or Slack, and the bundle stays in the `unpublished-<run id>-<attempt>`
artifact. A bundle with a merge commit is pushed whole or not at all.
Before the push, the publish job puts back the state a skill could use to
lift its own limits: grant usage counts only go up from what the branch
held, a provider pause on the branch stays until it ends, and
`memory/cron-state.json` (failure streaks, circuit breaker pauses, last
runs) is rebuilt from the run records.

What stays writable by any skill that runs on Actions: the shared
bookkeeping above, through a run record (a skill with a shell can forge a
commit subject or a run record, so the per-skill check stops mistakes and
casual tampering, not a determined skill), and `memory/MEMORY.md` and
`memory/topics`, which every later run reads, locally too. Review a skill
before you enable it on Actions.

Pull requests are opened and merged outside the run job too. A
self-evolution proposal (`[maintenance] allow_prs = true`) still runs its
checks and the maintenance gate in the run job, but the run job only stages
it: `memory/proposals/<run>/request.json` names the branch
(`diel/evolve-<run>`), the base, the title, the body and each file with its
sha256, beside the staged files. The **prs** job, on a fresh runner with the
engine the engine job built and a token that can write contents and pull
requests, runs `diel publish --prs`. It checks each new request: allow_prs on,
a run id of the skill it names, the branch `diel/evolve-<run>`, the base the
default branch, at most 100 files of 1 MB each (8 MB in all), only the paths
a proposal changes (`diel.toml`, `AGENTS.md`, `STRATEGY.md`, `soul/`,
`skills/`, `scripts/`), never `.github/` or another `.git*` file, nothing
through a symlink, the bytes matching the request, and the same structural
checks the run job ran (the gate is not run again: it runs repository code).
Then it pushes the branch, opens the pull request, marks the run pending
approval and sends the approval card. It opens at most 5 a tick. A refused
request is recorded in `memory/opened-prs.json`, noted on the run and
alerted, and not tried again. Approve and Reject taps on the card are read
by the prs job too, and only when it holds the approvals bot
(`DIEL_APPROVAL_BOT_TOKEN`, which no other job names): it sends the card from
that bot, and each button carries a signature, made with a key derived from
that bot's token, over the decision, the run, the pull request, the head it
pushed and a one-time nonce. A tap counts only from the private-chat owner or
a user in `TELEGRAM_APPROVER_IDS`, only with a valid signature, and only once.
It merges, pinned to the head it pushed and with the merge method it recorded
from the skill's `skill.toml`, only a pull request listed in
`memory/opened-prs.json` for that run, which only the prs job writes (a run
job bundle that touches it is refused), and only while GitHub still shows it
open on `diel/evolve-<run>` of this repository, at that head, into the
default branch. Without the approvals bot the prs job opens the pull request
and sends a note to merge it on GitHub. The run job's own bot
(`TELEGRAM_BOT_TOKEN`) never merges on Actions, since a skill there can read
its token: an Approve tap on it is refused with how to merge instead, and a
Reject tap is recorded, closing nothing. A pull request a skill opened itself
and registered is not merged on Actions either: merge it on GitHub or with
`diel approve` on your machine. Approvals from Slack go through
`diel approve` as before. A request must have been committed under its own
run's commit, and if a pull request for its branch is already open (an
earlier attempt whose records never reached the branch) the prs job adopts
it when it holds exactly the request's files, instead of opening another. It
opens at most 5 valid requests a tick; refused ones do not count, and a
folder under `memory/proposals/` not named for a run is deleted and reported.

The token block sits between `# diel:run-token` markers that
`diel secrets workflow` (and `diel update`) writes. It only reads, whatever
`diel.toml` says; a block an older Diel wrote with a write token (for
`allow_prs` or a `repository_write` grant) goes back to read-only. No skill
writes this repository on Actions, whatever its grants: its writes go through
the publish job, and its proposals through the prs job. A skill with a
repository grant that works on other repos gets `GH_GLOBAL` mapped from
`DIEL_CROSS_REPO_TOKEN`, which the cross-repo-check job refuses when it can
push to this repository. The run job never names `GH_GLOBAL`,
`GH_OPERATOR_TOKEN`, `DIEL_UPDATE_TOKEN`, `DIEL_SOURCE_TOKEN`,
`DIEL_OUTBOUND_KEY` or the outbound and approvals bots:
`diel secrets workflow` and `diel update` remove such a line from it, and
`diel secrets workflow --check` and `diel doctor` fail on it. With
`allow_prs` on and no prs job in the workflow, `diel secrets workflow --check`
fails and `diel doctor` warns; `diel update` brings the job. A workflow
without the markers (an update that hit a conflict, a hand edit) keeps
whatever token it had: `diel secrets workflow --check` fails and
`diel doctor` warns, louder when that token can write; `diel update` brings
the managed block back. The publish job's token writes contents only; a
separate publish-cleanup job deletes the pushed bundle with `actions: write`.
Re-running a failed publish job finds the same bundle: its name comes from
the run job.
The run job never names the source, update or operator tokens or the
operator's `GH_GLOBAL`, and it gets the engine as an artifact it refuses
unless its sha256 matches what the engine job built. The engine job restores
no cache a skill could have written: the built binary is cached under a key
that carries an HMAC of the engine commit with the source token, which the
run job never holds, so without `DIEL_SOURCE_TOKEN` (or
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
whose own tick GitHub dropped. `diel doctor` warns when far fewer ticks
arrive than the cron lines plan (on your own machine too, when the schedule
owner is `actions`: it reads the workflow's run list with `GH_TOKEN` or your
`gh` login, and warns at once when none of the last 6 hours' planned ticks
came), and the tick-silence alert never waits past 3x the longest planned gap.
`diel secrets workflow` writes those cron lines between the
`# diel:schedule` markers from diel.toml: run it and push the workflow
after a schedule change. GitHub bills each tick (two jobs, a whole minute
each) even when nothing is due, which is why the template no longer ticks
every 15 minutes; delete the markers to keep a hand-written schedule. A
manual dispatch takes a `skill` (and
its `var`) to run one skill, or `update` to open an update pull request. An
external pinger can wake the scheduler between cron ticks with a
`repository_dispatch` of type `diel-ping`. GitHub event triggers (issues,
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
it queued. `diel run <skill>` still works on either machine (a pinned
runtime is still refused elsewhere, as a skip, not a failure). `doctor`,
`status` and `due` name the owner.

### Moving the schedule

To move it from Actions to this machine:

1. Set `[scheduler] owner = "local"` in `diel.toml`, commit and push it
   (`diel sync`), so Actions ticks see it and stop running the schedule.
2. `diel daemon install` (macOS; on Linux add the cron line or systemd timer
   it prints). `doctor` warns when the owner is `local` and no daemon is
   installed here, since then nothing runs the schedule.

To move it to Actions:

1. Set `[scheduler] owner = "actions"` in `diel.toml`.
2. `diel secrets workflow` (maps the enabled skills' secrets and the engine
   pin) and `diel secrets push --missing`, then commit and push `diel.toml`
   with `.github/workflows/diel.yml`.
3. `diel daemon uninstall` here (or keep it: it then runs only skills with
   `runtime = "local"`).

A run already going on the old owner finishes there and is not started again
on the new one. The two share the run history through git, so once the switch
is pushed and pulled the new owner picks up from the last recorded run of
each skill (a slot missed in the switch runs once if it is within `catch_up_hours`).

A GitHub instance is a **state-only** repo (skills, memory, `diel.toml`) whose
workflow builds diel from a source repo. It is not a fork of the engine.

The workflow builds the engine its own `ENGINE_PIN` names (top of
`.github/workflows/diel.yml`, `owner/repo@ref`, or `self` for a repo that
carries `cmd/diel`), never what `diel.toml` says at run time: a skill run
cannot push `diel.toml` (the publish job refuses it), and `github.token` can
never push a workflow change.
`diel source set` (where you name the engine) and `diel update` (which
takes the repo from the pin or `diel.lock`, never from diel.toml) move the
pin; `diel secrets workflow` only fills an empty one. Commit and push the
workflow with `diel.toml`. When the two disagree it may be a skill run's edit:
the tick builds the pin and warns, `doctor`, `secrets workflow` and its
`--check` show both values, and `diel update` refuses to run. If the edit
is yours, run `diel source set <repo> --ref <ref>`; if not, put
`[actions]` back.

The engine also never publishes a commit a skill made itself. Around every omp
call the run guard records HEAD, the branches, the tags and the index; when omp
exits it puts them back (the skill's files stay in the working tree, where the
scope check judges them) and flags the run. The one move it keeps is the
current branch advancing by the commits of a child run the skill started with
`diel delegate`, and only when they touch nothing but that child's own
paths. Such a child commits but does not push; the parent's push carries it.


What a tick on Actions keeps when it runs long:

- **One run at a time, the rest wait.** The workflow's concurrency group
  (`diel-<branch>`) runs one tick or dispatch at a time, and its `queue: max`
  keeps every run that arrives meanwhile (up to 100) and starts them in
  arrival order, so `gh workflow run diel.yml -f skill=a`, then `b`, then `c`
  all run. Without `queue: max` (an older workflow that you have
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
  is used up and `diel status` shows why. A `runtime = "local"` dispatch is
  green with a warning annotation; a skill that really fails keeps the job red.

- **Tick budget.** The job exports `DIEL_JOB_DEADLINE` (its 130-minute
  timeout less 5 minutes for publishing, room for one skill at the 120-minute
  cap). `run-due` starts the first due skill
  with its timeout cut to what is left, and any later skill only when its whole
  timeout fits; one that does not is recorded as a `tick budget:` skip (not a
  failure) and stays due for the next tick.
- **Push per skill.** Each skill's commit is pushed as the skill finishes, and
  the run is marked `published` only once it is on origin, so a later skill that
  runs the job out of time cannot take finished work down with it. A run whose
  push failed stays `pending` until a later push carries it: the next tick's
  reconcile marks it `published` (on your machine `diel sync` does it at once;
  on Actions the publish step's sync only pushes, so a settle there never turns
  a push that landed into an unpublished artifact).
- **Unpublished re-ingest.** Commits a tick could not push (a failed push, a
  cancelled or timed-out job) are uploaded as the artifact
  `unpublished-<run>-<attempt>`: a git bundle plus a plain copy of `memory/` and
  `output/`. The next tick replays the bundle onto main, settling conflicts
  as `diel sync` does (derived state rebuilt, JSON merged, any other file
  kept as main has it with the tick's copy saved under `memory/conflicts/`),
  and pushes it; `diel fetch --unpublished` does the same from a checkout.
  One that will not apply raises an Error alert once, shows in `doctor`, and
  is left for you. By hand: download the artifact and, in an up-to-date
  checkout of the default branch, run `git fetch <dir>/unpublished.bundle
  HEAD` then `git cherry-pick HEAD..FETCH_HEAD`, settle any conflict and push.
  That replays the tick's commits on top of main, so no force push is needed
  (never `git pull --rebase` the bundle: that rebases main's pushed commits).
- **Cloud traces.** Each tick uploads its run dirs (the redacted omp trace,
  per-turn usage, the notification sent) as `runs-<run>-<attempt>`, kept 14 days.
  `diel fetch <run-id>` puts one under `.diel/<run-id>/` here, so `logs`,
  `trace` and the TUI show it; they say so when a cloud run is not fetched yet.
- **Toolchain cache.** The security toolchain the enabled skills declare
  (semgrep, trufflehog, foundry, slither, ...) is staged before any skill runs
  and cached on its recipes, refreshed weekly, instead of reinstalling every tick.

An existing instance gets these with `diel update` (the workflow is an
engine-owned file).
