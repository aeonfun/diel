# Configuration

`diel.toml` (`version = 1`) is the only config file. `diel init` writes a
short one with only what a first run needs: the provider, the model tiers, the
scheduler time zone and run limits, the channels, maintenance, the heartbeat
loop (off), the grants, the Actions engine source and one
`[skills.<name>]` table per built-in skill (`enabled`, `schedule`, and a
commented `var` where the skill takes one). Every other key keeps the default
below until you add it; [A fuller example](#a-fuller-example) shows the common
ones. Loading is lenient: a key no setting reads is ignored, and
`diel doctor` names it. Defaults in parentheses.

| Section | Keys |
| --- | --- |
| `[omp]` | `provider` (`auto`), `profile` (`diel`), `binary` (`omp`) |
| `[scheduler]` | `timezone` (`UTC`), `tick_seconds` (300), `catch_up_hours` (12), `circuit_fails` (3), `circuit_pause_hours` (6), `stuck_after_minutes` (45), `tick_silence_minutes` (120; negative turns it off), `lock_skip_alert_ticks` (30; negative turns it off), `daily_cost_cap_usd` (0 turns it off; negative is rejected), `cost_cap_basis` (`billed`: only API-key usage counts toward the daily caps; `list` also counts subscription runs at list price), `max_run_cost_usd`, `max_tool_calls`, `max_turns` (0 turns a cap off), `owner` (`actions` or `local`, see [Actions](actions.md); to switch, [Moving the schedule](actions.md#moving-the-schedule)) |
| `[models]` | `top`, `standard`, `small`, `scorer` (empty = the provider's default), `max_output_tokens`; `[models.thinking]` per tier |
| `[cascade]` | `order`, `usage_threshold_percent` (0 disables proactive switching), `on` (`unavailable`, `rate_limited`, `quota_exceeded`, `timeout`, `auth`; `refusal` opt-in) |
| `[subscriptions.<name>]` | `provider`, `renewal_date`, `renewal_time`, `timezone` (the scheduler's), `usage_target_percent` (80), `reserve_percent` (10), `allow_unknown_usage` (false) |
| `[channels]` | `show_usage` (true); `[channels.telegram]` `enabled`, `link_previews` (false), `rich_messages` (true), `ephemeral_refusals` (false), `outcome_buttons` (true); `[channels.slack]` `enabled` |
| `[maintenance]` | `enabled`, `allow_prs`, `gate` (the command a PR must pass), `gate_files` |
| `[heartbeat]` | `enabled` (false), `default_wake_minutes`, `daily_cost_cap_usd` |
| `[grants.<name>]` | `capabilities`, `targets` (`owner/repo`; provider ids for `model_credentials`), `runtime`, `provider`, `expires`, `max_daily_actions`, `recipients` (allowlisted destinations for `outbound_send`), `revoked` |
| `[skills.<name>]` | `enabled`, `schedule` (5-field cron, only here), `runtime`, `model`, `role`, `risk`, `write_scope` (`own-memory`), `on_missed_run` (`catch_up`), `requires`, `min_score`, `allow_downgrade`, `on`, `when`, `approval`, `merge_method` (`squash`), `timeout_minutes` (capped at 120), `var`, `max_tool_calls`, `max_turns`, `max_run_cost_usd`, `max_output_tokens`, `thinking`, `telemetry_content`, `sandbox`, `event_authors` (`trusted`; `any` lets anyone's issue or comment start an event run on a public repo); tables `.permissions` (`read`, `write`), `.delegate` (`skills`, `actions`), `.review` (`mode`) |
| `[[tools.servers]]` | `name`, `command`, `args`, `transport`, `scope`, `capability` |
| `[computer_use]` | `enabled`, `backend`, `profile_dir`, `allow_domains`, `confirm_actions`, `confirm_channel`, `confirm_timeout_minutes` (10), `local_on_actions` |
| `[actions]` | `source_repo`, `source_ref` (see [Actions](actions.md)) |
| `[telemetry.langfuse]` | `enabled`, `host`, `content` (`full`) |
| `[secrets]` | `pass_prefix` (the instance's pass folder; `secrets init` sets it); `[secrets.pass]` maps a name to a pass entry (see [Secrets](secrets.md)) |
| `[update]` | `channel` (`stable`), `check` (true) |
| `[sandbox]` | `mode` (unset: `macos` on a local macOS run while outbound is not on, else off; `off`; `macos`; `linux` is reserved), `required` (false: true skips a run whose sandbox cannot apply; it guards an explicit `mode` or the macOS default, so with no `mode` set a non-macOS run goes unsandboxed, with a warning on its record and in `doctor`) |
| `[security]` | `outbound` (`off`; `on` lets skills contact third parties; `approve` sends staged drafts after operator approval, see [Outbound switch](runs.md#outbound-switch-security)), `outbound_dry_run` (false) |

Each skill also has a `skills/<name>/skill.toml` manifest. The fields it shares
with `[skills.<name>]` (runtime, model, role, risk, write_scope, on_missed_run,
on, when, requires, min_score, allow_downgrade, approval, merge_method,
timeout_minutes) are defaults that `diel.toml` overrides, except `risk`:
`diel.toml` can make a skill's risk stricter than its `skill.toml`, never
looser, so a skill whose new version asks for `critical` gets it on an updated
workspace whose `diel.toml` still says `high`. These live only in
the manifest: `name`, `entrypoint`, `capabilities`, `tools`, `secrets` (a
trailing `?` marks one optional), `toolchain`, `external_scratch`,
`required_tool_work`, `violation_keep`, `refusal_keep` (paths a run the
provider refused still commits with its record even when it fails closed, such
as which input it was on, so the next run can stop retrying an input that is
refused every time), `skip_if_unchanged` (paths whose
content is the skill's whole input: a scheduled run is a `skill skip:` when
none changed since its last successful run, for up to 7 days; engine log
entries and the skill's own `### <name>` log sections do not count),
`post_run_checks` (see [Post-run checks](post-run-checks.md)), `feedback_mode`
(`none`, `choose-best`, `autoresearch`), `variants`, `choose_dimension`,
`review_mode`, `model_hints` (a `[model_hints]` table of provider =
`"provider/model"`: the model the skill runs on that provider in place of its
tier's model; a `[skills.<name>] model` set to an id still wins),
`cyber_access_program` (`standard`, `daybreak_blue` or `daybreak_red`: the
codex cyber access program every openai-codex request of a run asks for; the
account must hold it and the model must take it; unset leaves it to omp).

Enums: `runtime` any, local, actions; `role` thinker, worker, verifier; `risk`
low, medium (an unattended run needs its grants), high (an unattended run
needs grants narrowed to targets), critical (every run needs `--confirm`, and
a schedule, delegate or event never starts it);
`write_scope` none, own-memory, shared-memory, skills, config,
global-instructions, workspace, external, computer-use; `on_missed_run`
catch_up, skip_stale, run_latest_only (see below).

### Missed runs: `on_missed_run` and `catch_up_hours`

A slot is missed when no tick ran while it was due (the Mac slept, the daemon
was off, GitHub dropped a tick). A skill never runs once per missed slot: the
next tick runs it at most once, for its latest slot.

- `catch_up` (the default): if a slot came since the skill last ran and is no
  older than `catch_up_hours` (12), the next tick runs it once. A skill that
  missed only slots older than the window waits for its next slot.
- `skip_stale`: missed slots are dropped. The next tick runs the skill only
  when its latest slot is fresh: inside `catch_up_hours` like `catch_up`, and
  no more than two intervals old (so two hours for an hourly skill). A daily
  or weekly skill whose slot is older than `catch_up_hours` waits for its next
  slot. Use it for work whose result is worthless late.
- `run_latest_only`: runs once when its latest slot (up to 48 hours back) has
  not run yet, however far back the skill last ran; `catch_up_hours` does not
  apply. A slot used up by a policy skip (spend cap, usage gate) counts as run.

`[scheduler] timezone` is the clock schedules are read in. A schedule with
fixed hours (`30 1 * * *`) runs once a day across daylight saving changes:
when the clock goes back it runs the first time 01:30 comes, and when the
clock skips its hour (02:30 on the night the clock goes forward) it runs an
hour later that night (03:30). A schedule that runs every hour (`0 * * * *`)
follows elapsed time, so it also runs in the repeated hour.

A few environment variables change the engine itself:
- `DIEL_OMP_PATH` runs that omp binary instead of the pinned build
  (`diel omp setup` installs the pin).
- `DIEL_UPDATE_CHECK=off` stops scheduled ticks from looking for an update.
- `DIEL_OPERATOR` is the name `react`, `approve` and `outbound` record
  when `--by` is not given.
- `DIEL_API_BASE` (default `https://api.github.com`) and
  `DIEL_GIT_BASE` (default `https://github.com`) are where `update` and a
  pack fetched by name reach GitHub: a mirror, or a test server.
- `DIEL_SOLC_VERSIONS` lists the solc versions the toolchain installs for
  a skill that needs solc (space separated; the first is selected). Its
  default and every other toolchain version are pinned in
  `internal/toolchain/toolchain.go`.

## A fuller example

Copy the parts you want into `diel.toml`. Each value shown is an example, not
the default, unless the comment says so.

```toml
[scheduler]
# Who runs scheduled skills when both GitHub Actions and a local daemon tick
# this repo: "actions" or "local". Unset: "actions" when the repo has the
# Actions workflow and a GitHub origin, else "local".
owner = "actions"
tick_seconds = 300
catch_up_hours = 12
circuit_fails = 3            # failures in a row before a skill is paused
circuit_pause_hours = 6
stuck_after_minutes = 45
tick_silence_minutes = 120   # alert after this long with no tick; negative turns it off
max_run_cost_usd = 5.0       # stop a run that costs more (unset: no dollar limit)

[models]
top = "anthropic/claude-opus-5-5"
standard = "anthropic/claude-sonnet-5-5"
small = "anthropic/claude-haiku-5-5"
scorer = "anthropic/claude-haiku-5-5"   # grades every run; keep it off standard and top

[cascade]
order = ["anthropic", "openai-codex"]   # providers to fall back to, in order
usage_threshold_percent = 95            # switch before a provider passes this usage
on = ["unavailable", "rate_limited", "quota_exceeded", "timeout", "auth"]   # the default; add "refusal" to retry refused work elsewhere

# A usage-capped subscription: scheduled work holds back near the target and
# always keeps the reserve. allow_unknown_usage = true lets work run when the
# provider reports no usage (a pay-as-you-go key).
[subscriptions.primary]
provider = "anthropic"
renewal_date = "2026-09-15"
usage_target_percent = 80
reserve_percent = 10
allow_unknown_usage = true

[channels]
show_usage = false   # default true: one usage line under each message

[channels.telegram]
enabled = true
link_previews = true
rich_messages = false     # default true
outcome_buttons = false   # default true

# The self-directed loop: one non-critical instance on the local daemon, with
# [skills.monolith] enabled too. default_wake_minutes is the gap between ticks
# when the loop names none (init writes 30; 0 waits only the minimum gap).
[heartbeat]
enabled = true
default_wake_minutes = 30
daily_cost_cap_usd = 2.0

# Whether a run may contact a third party (issues, PRs, pushes, email).
# "off" stages drafts only; "approve" sends a staged draft after you approve it
# and needs [scheduler] owner plus a grant with outbound_send.
[security]
outbound = "approve"
outbound_dry_run = false

[grants.disclose]
capabilities = ["outbound_send"]
targets = ["owner/repo"]
recipients = ["@example.com"]
max_daily_actions = 3

# Unset: a local run on a Mac runs under sandbox-exec while outbound is not on.
[sandbox]
mode = "off"
required = false

[update]
channel = "edge"   # default "stable"
check = false      # default true

[secrets]
pass_prefix = "diel/myinstance"
[secrets.pass]
RESEND_API_KEY = "api/resend"

# On once DIEL_LANGFUSE_PUBLIC_KEY and DIEL_LANGFUSE_SECRET_KEY are set.
[telemetry.langfuse]
host = "https://us.cloud.langfuse.com"
content = "output"   # default "full"; "metadata" sends no text

[skills.digest]
enabled = true
schedule = "0 14 * * *"
var = "AI agents"
model = "small"          # overrides skill.toml
timeout_minutes = 20
max_tool_calls = 100
```

A workspace made by an older `init` keeps its longer file: every key in it
still applies, and `diel update` only adds the tables of new built-in skills.

