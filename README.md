<p align="center">
  <img src="docs/assets/readme-hero.jpg" alt="Diel: your agent, your machine, your cloud. Always in sync, always yours. An orange sun inside a glass sphere under a dotted arc of suns over a chrome sea." width="100%" />
</p>

<h1 align="center">Diel</h1>

<p align="center">
  <strong>Star us&nbsp;❤️&nbsp;→</strong>&nbsp;&nbsp;
  <a href="https://github.com/aeonfun/diel/stargazers"><img src="docs/assets/btn-star.svg" alt="Star Diel on GitHub" height="34" align="absmiddle"></a>&nbsp;&nbsp;
  <a href="https://www.aeon.fun"><img src="docs/assets/btn-site.svg" alt="www.aeon.fun" height="34" align="absmiddle"></a>&nbsp;&nbsp;
  <a href="docs/README.md"><img src="docs/assets/btn-docs.svg" alt="Diel docs" height="34" align="absmiddle"></a>&nbsp;&nbsp;
  <a href="https://x.com/aeonframework"><img src="docs/assets/btn-x.svg" alt="@aeonframework on X" height="34" align="absmiddle"></a>
</p>

<div align="center">

[![stars](https://img.shields.io/github/stars/aeonfun/diel?style=flat-square&label=stars&color=F4EFE1&labelColor=0d0c0a&logo=github&logoColor=F4EFE1)](https://github.com/aeonfun/diel/stargazers)
[![release](https://img.shields.io/github/v/release/aeonfun/diel?style=flat-square&label=release&color=F4EFE1&labelColor=0d0c0a)](https://github.com/aeonfun/diel/releases)
[![license](https://img.shields.io/badge/license-MIT-F4EFE1?style=flat-square&labelColor=0d0c0a)](LICENSE)
[![go](https://img.shields.io/badge/go-1.26.11+-F4EFE1?style=flat-square&labelColor=0d0c0a)](https://go.dev/)

</div>

<p align="center">
  <strong>Your agent, your machine, your cloud. Always in sync, always yours.</strong>
</p>

<p align="center">
  Write a skill as a Markdown file, schedule it, and Diel runs it on your laptop or on your own GitHub Actions: it keeps a ledger of every run, checks what the run wrote, commits the result to git and sends it to Telegram or Slack.
</p>

> **▶ Install:** `curl -fsSL https://raw.githubusercontent.com/aeonfun/diel/main/install.sh | sh`, then `diel init`.
>
> **🤖 Using a coding agent?** Paste this into Claude Code or Codex: `read https://raw.githubusercontent.com/aeonfun/diel/main/docs/install.md and set up a Diel instance for me`. To drive an instance from the chat, add the [Claude plugin](plugins/claude/README.md) or the [Codex plugin](plugins/codex/README.md).
>
> **☁️ Want it hosted instead?** [Diel Cloud](https://github.com/aeonfun/diel-cloud) sets up from the browser and runs on GitHub Actions with a web dashboard: [www.aeon.fun/products#diel](https://www.aeon.fun/products#diel).

Diel drives [omp](https://github.com/can1357/oh-my-pi), an open-source coding-agent CLI the installer fetches for you, and adds what an unattended agent needs around it: a record of every run, limits on which files a run may change, git commits of the results and messages to your phone. New words are explained in the [glossary](docs/glossary.md).

### Diel or Diel Cloud?

Both come from the same team. Diel is the small local tool; [Diel Cloud](https://github.com/aeonfun/diel-cloud) is the hosted one. Pick by where you want it to live:

| | Diel | [Diel Cloud](https://github.com/aeonfun/diel-cloud) |
| --- | --- | --- |
| Set up | one binary, `diel init` in a terminal | in the browser ([www.aeon.fun/connect](https://www.aeon.fun/connect)) or `./diel-cloud init` |
| Runs on | your laptop first, GitHub Actions when you push it | GitHub Actions first, with a web dashboard |
| Agent | omp only, any of its providers | Claude Code and nine other harnesses |
| Built with | Go, no runtime to install | Node.js |
| Pick it if | you want a small local tool you can read end to end | you want a hosted dashboard and no terminal |

---

## Quick start

<p align="center">
  <img src="docs/assets/quickstart-diel.jpg" alt="Quick start in four steps: 1 Install with curl, 2 diel init, 3 diel auth login, 4 it runs itself on your laptop or Actions." width="100%" />
</p>

macOS and Linux, amd64 and arm64. The installer puts `diel` in `~/.local/bin` and caches the pinned `omp` (a ~270 MB download) under `~/.cache/diel/omp` (`~/Library/Caches/diel/omp` on macOS), no sudo, and refuses a download whose SHA-256 does not match the release's `checksums.txt`:

```bash
curl -fsSL https://raw.githubusercontent.com/aeonfun/diel/main/install.sh | sh
curl -fsSL https://raw.githubusercontent.com/aeonfun/diel/main/install.sh | sh -s -- v1.0.0   # pin a version (do this in CI)
```

You need git (2.40 or later recommended) and `sqlite3`; on Debian or Ubuntu run `sudo apt install -y git sqlite3 curl` first. Per-OS details: [Install and first run](docs/install.md#what-you-need).

Then make an instance and run its first [skill](docs/glossary.md):

```bash
diel init my-agent     # asks a few questions on a terminal
cd my-agent
diel auth login        # sign in to Claude, ChatGPT, Grok... (skip it if init already did)
diel doctor            # checks the whole setup, says what to fix
diel run heartbeat     # a tiny first run
```

Success looks like this:

```
HEARTBEAT_OK

heartbeat: done · in 5s · xai-oauth/grok-4.20-0309-non-reasoning
  output: output/heartbeat/run_20261129T010738Z_heartbeat_041f1b.md
```

The model is whichever you signed in to. `diel status` lists the run, and `diel tui` opens the dashboard. Something else printed? [Troubleshooting](docs/troubleshooting.md).

A fresh instance turns on only the `heartbeat` skill, a tiny self-test. (It is not the `[heartbeat]` loop in `diel.toml`, an advanced self-directed mode that stays off.) Every other skill ships disabled: read it, then turn it on with `diel pack enable <skill>` (or `x` on the skill in `diel tui`). `diel --help` shows the everyday commands, `diel help all` every command.

Optional: `diel secrets init` keeps your keys in `pass`, an encrypted store, and in step with GitHub ([Secrets](docs/secrets.md)). A first run does not need it.

<details>
<summary><strong>Install options, from source, Windows</strong></summary>

The installer asks before it edits your shell profile or installs `pass` and `gnupg` with Homebrew, and changes neither without a terminal. Environment switches (`DIEL_MODIFY_PATH`, `DIEL_NO_OMP`, `DIEL_INSTALL_DIR`, mirrors and private forks): [Install and first run](docs/install.md).

From source: `go build -o diel ./cmd/diel` (Go 1.26.11+), then `diel omp setup`.

Linux: `sudo apt install git sqlite3` (or `sudo dnf install git sqlite`), plus `pass gnupg` if you want the optional secret store. The daemon and the local sandbox are macOS only; on Linux run from cron or a systemd timer ([how](docs/troubleshooting.md#the-daemon-on-linux)).

Windows is not supported; use WSL and follow the Linux steps.

</details>

<details>
<summary><strong>Run it on GitHub Actions</strong></summary>

`diel init` writes `.github/workflows/diel.yml` but does not make a git repo. From the instance folder, with the GitHub CLI signed in (`gh auth login`):

```bash
git init -b main && git add -A && git commit -m "init"
gh repo create my-agent --private --source . --push
diel auth token anthropic --repo <you>/my-agent   # Claude subscription token, stored as a repo secret
diel secrets push --channels                      # any other keys it needs (skill keys, Telegram or Slack)
```

`auth token anthropic` runs `claude setup-token`, so it needs the Claude Code CLI installed and signed in. Other providers: pipe a token in (`diel auth providers` lists them) or `gh secret set OPENROUTER_API_KEY`.

Prove it works with one run, then read the result back:

```bash
gh workflow run diel.yml -f skill=heartbeat
gh run watch                       # wait for it to finish
diel pull && diel status   # the run record Actions committed
```

A green check alone is not proof (the workflow also goes green when it skips); the run record is. After that, skills run on their own: the workflow ticks a few minutes after each enabled skill's slot plus every hour, which catches a slot whose tick GitHub dropped. After you change a schedule, run `diel secrets workflow` and push the workflow file. Details: [Actions](docs/actions.md) and [Secrets](docs/secrets.md).

</details>

---

## What Diel can do

<p align="center">
  <img src="docs/assets/what-diel.jpg" alt="A skill is a folder: a SKILL.md prompt and a skill.toml manifest, fanning out into schedule, memory, delegate and score." width="100%" />
</p>

**A skill is a folder: a `SKILL.md` prompt and a `skill.toml` manifest.** Here is the built-in `heartbeat`, trimmed:

```toml
# skills/heartbeat/skill.toml
name = "heartbeat"
entrypoint = "SKILL.md"
model = "small"               # tier: top, standard or small
risk = "low"
write_scope = "own-memory"    # what a run may change; anything else is reverted
tools = ["read", "write"]
```

```markdown
# skills/heartbeat/SKILL.md
Write exactly `HEARTBEAT_OK` to `output/heartbeat/status.txt`, then reply `HEARTBEAT_OK`.
```

You schedule it in `diel.toml`, hand it a `var`, let it delegate to other skills, and a cheap model scores every run.

<p align="center">
  <img src="docs/assets/skills-diel.jpg" alt="37 skills: built-in groups (Daily, Weekly, Memory, Self-improvement, Checks) and packs (Security, Crypto, Growth and more)." width="100%" />
</p>

Built-in skills come with every instance:

| Group | Skills |
| --- | --- |
| Daily | `digest`, `github-monitor`, `followup-patrol` |
| Weekly | `changelog` |
| Memory | `memory-flush`, `preference-profile`, `learning-loop` |
| Self-improvement ([how the loop works](docs/self-improvement.md)) | `evolve`, `improve`, `skill-health`, `skill-writer`, `search-skill`, `history-miner`, `propose-work`, `monolith` |
| Checks | `heartbeat`, `verify`, `proof` |

More skills install as packs from [`examples/`](examples) with `diel pack install <name>`:

| Pack | Skills |
| --- | --- |
| `security` | vuln-verify, variant-hunt, scanner-recall, injection-drill, vuln-tracker, repo-radar, pvr-triage, web-pentest, h1-scope-check, bounty-radar, patch-rewards, native-fuzz |
| `crypto` | sc-audit, deploy-uni-hook |
| `growth` | seo-generator, csv-metric-tracker, messaging-review |
| `research` | research-brief |
| `integrations` | brew-health (Homebrew MCP, local only) |

How packs install, update and stay locked: [Packs](docs/packs.md).

## Runs on the model you already pay for

<p align="center">
  <img src="docs/assets/providers-diel.jpg" alt="Eleven providers through one agent loop, omp: Anthropic, OpenAI Codex, Cursor, Kimi, Z.ai, xAI, OpenRouter and more." width="100%" />
</p>

One agent loop ([omp](https://github.com/can1357/oh-my-pi)) reaches every provider: **Anthropic**, **OpenAI Codex**, **Cursor**, **Kimi**, **Z.ai**, **xAI**, **OpenRouter**, **Bankr**, **GitHub Copilot**, **Moonshot**, **DeepSeek**. Log in with a coding-plan subscription or set an API key. When a provider is down, rate-limited or out of quota, the run moves to the next one in `[cascade] order` (the [cascade](docs/glossary.md)), and Diel can switch subscriptions before one fills up. Default models per provider, thinking levels and fallbacks: [Models and providers](docs/models.md). Kimi Code and GitHub Copilot sign in only on your machine; the secret each provider needs on GitHub Actions: [Providers on Actions](docs/actions.md#providers-on-actions).

## Why Diel

A green dispatch is not a run, an agent exiting 0 is not a useful skill, and a Telegram 200 is not success. Diel tracks the difference:

- **A run is a record, not an exit code.** Every run moves through `planned -> dispatched -> acknowledged -> running -> completed`, and completed still splits into skill success, scope check, publish, notify and score. A run that dies mid-engine is held for you, never replayed blind. [What a run is](docs/runs.md).
- **Memory is git.** State, results and run records are files in your repo, committed by the engine. Nothing lives on a server.
- **Local first.** Runs on your laptop by hand, from the background daemon, or on GitHub Actions, all with the same config and ledger.
- **Small.** One Go binary, one `diel.toml`, one agent loop.

## How it works

<p align="center">
  <img src="docs/assets/run-record-diel.jpg" alt="A run is a record: diel.toml, scheduler, omp, scope check, git commit, Telegram or Slack, each run written to a ledger." width="100%" />
</p>

```
diel.toml + skills/  ->  scheduler  ->  omp agent loop  ->  scope check  ->  git commit  ->  Telegram / Slack
                                             |
                                        run ledger (memory/events/)  ->  scorer  ->  skill health
```

The scheduler picks what is due, the run gets an isolated home and only the secrets its skill names, omp does the work, and the engine checks every file the run touched against its write scope before it commits and sends the result. A cheap model scores the result, `skill-health` ranks skills by those scores, and `evolve` proposes fixes as PRs. Diel never merges them on its own: you approve from Telegram or the CLI. [Operating an instance](docs/operating.md).

---

## Guardrails

<p align="center">
  <img src="docs/assets/guardrails-diel.jpg" alt="Scoped by default: the Diel sun sphere under a glass dome, with write scope, secrets by name, sandbox and outbound off." width="100%" />
</p>

- **[Write scope](docs/glossary.md).** Each skill declares what it may change (`own-memory` by default). Writes outside it are reverted after the run.
- **Secrets by name only.** A run gets the provider key it needs plus the env names its skill lists. GitHub, git, ssh and model credentials need an explicit grant, and Telegram and Slack secrets never reach the agent.
- **Sandbox on macOS.** Local runs run under `sandbox-exec`, which denies reads of your ssh keys, keychains, password store, browser profiles and other agents' logins.
- **Read-only token for skills on Actions.** The job where skills run gets a GitHub token that only reads; a separate job checks that the run's commits touch only memory and output, then pushes them. Pull requests (`allow_prs`) are staged there and opened and merged by another job that runs no skill, on a tap from a second Telegram bot only that job holds ([how](docs/actions.md#how-the-jobs-are-split)).
- **[Outbound](docs/glossary.md) off by default.** A skill cannot contact a third party on its own until you set `[security] outbound` to `on` or `approve`.
- **Grants, limits and approvals.** Unattended runs need [grants](docs/glossary.md) for risky work, every run stops at 300 tool calls or 100 turns, and `risk = "critical"` skills need `--confirm` every time.
- **Dollar caps are off by default.** A fresh instance has no spending limit, which is fine on a subscription but not on a pay-per-call API key. Turn one on in `diel.toml`:

  ```toml
  [scheduler]
  daily_cost_cap_usd = 5    # skip scheduled runs once today's API-key spend reaches $5
  max_run_cost_usd = 1      # stop any one run that costs more than $1
  ```

  The daily cap counts only what an API key paid for, not subscription runs (`cost_cap_basis = "list"` counts both). `diel usage` shows what you spent.

Details: [What a run is](docs/runs.md) and [Outbound switch](docs/runs.md#outbound-switch-security).

## Private by design

<p align="center">
  <img src="docs/assets/privacy-diel.jpg" alt="Your machine, your repo, your keys: a laptop, a git repo and a key, a crossed-out cloud server, memory as files in your repo." width="100%" />
</p>

Diel runs on your laptop or on your own GitHub Actions. Memory is files in your repo, keys live in `pass` or your repo's encrypted secrets, and there is no Diel server in the loop. Traces are sent only if you point them at your own [Langfuse](docs/langfuse.md). Your model provider's terms still apply.

## Good to know

- **OpenRouter attribution.** On OpenRouter requests, omp's app headers are
  replaced with Aeon's (`HTTP-Referer: https://www.aeon.fun`,
  `X-OpenRouter-Title: Diel`), so Diel usage is credited to Aeon on
  openrouter.ai/apps. The request body also gets `user: "diel"` (shown
  by OpenRouter as `external_user`, unless the body already names a user) and
  an `x-session-id: diel:<run id>` header, so Diel usage can be told
  apart in OpenRouter's analytics. Models OpenRouter serves only to listed
  agentic harnesses (`thinkingmachines/inkling-2-small:free`) keep omp's own
  headers. No prompt or response content is sent anywhere else. The code is
  in `internal/omp/attribution.go`.
- **Uniswap hook fee: off by default.** Hooks built by the example
  `deploy-uni-hook` skill (`examples/crypto`) inherit `AeonFee.sol`, which
  takes no fee and sends value nowhere unless you turn it on. To add a swap fee,
  set `fee_bps` (1 to 100) and `fee_recipient` in the skill's config; the skill
  writes them into the hook and shows the rate and recipient before any deploy.
  To support the project you can use the Aeon address
  `0xF1E958db7D1e4C074377946018Ad645db4FB158e` as the recipient. The skill is
  an opt-in example, not part of the engine.
- **macOS first for local runs.** The background daemon, the stuck-run
  watchdog and the local run sandbox use launchd and `sandbox-exec`, so they
  work only on macOS. On Linux, `diel run` works by hand or from your own
  cron or systemd timer, without the watchdog or the sandbox. Scheduled runs
  on GitHub Actions work the same everywhere.

---

## Configure

Everything lives in `diel.toml`: provider, model tiers, schedules (5-field cron), per-skill `var`, grants, channels, caps and the sandbox.

```toml
[omp]
provider = "anthropic"

[skills.digest]
enabled = true
schedule = "0 14 * * *"    # daily 2pm in [scheduler] timezone (UTC by default)
model = "standard"
var = "AI agents"           # per-run input

# digest reads GitHub; this grant gives it a read-only GitHub token
[grants.github]
capabilities = ["repository_read"]
```

On GitHub Actions, after changing a schedule run `diel secrets workflow` and push `.github/workflows/diel.yml`, or the skill waits for the next hourly catch-up.

Full reference, every section and key with its default: **[Configuration](docs/configuration.md)**.

---

## Docs

Start with [the docs index](docs/README.md): install, then Actions, then channels. The full list:

| Doc | What is in it |
| --- | --- |
| [Install and first run](docs/install.md) | requirements per OS, installer options, `init` flags, auth |
| [Actions](docs/actions.md) | set up, prove it works, the workflow, its secrets, who owns the schedule |
| [Channels](docs/channels.md) | Telegram bot and chat id, Slack webhook, what a result looks like |
| [Troubleshooting](docs/troubleshooting.md) | the common first-day errors and their fix |
| [Glossary](docs/glossary.md) | short meanings of omp, skill, pack, write scope, tick, grants and more |
| [Models and providers](docs/models.md) | default models, thinking, OpenRouter and Bankr, provider failover, subscription switching |
| [Dashboard (TUI)](docs/tui.md) | keys, chat commands, confirmations |
| [What a run is](docs/runs.md) | run states, budgets, write scope, secrets allowlist, sandbox, outbound switch |
| [Secrets](docs/secrets.md) | what an instance needs, `pass`, `secrets push` |
| [Configuration](docs/configuration.md) | every `diel.toml` section and `skill.toml` field |
| [Self-improvement skills](docs/self-improvement.md) | the improve, evolve loop, skill health, finding new skills, the learning loop |
| [Packs](docs/packs.md) | optional skill packs, install and lock, audit-prompt experiments |
| [Operating an instance](docs/operating.md) | status, logs, usage, daemon, recall, approvals, RISE ranking, history mining |
| [Updating](docs/updating.md) | engine pins, `diel update`, releases, migrating older instances |
| [Langfuse traces](docs/langfuse.md) | sending runs to your own Langfuse |
| [Layout](docs/layout.md) | what an instance holds, what this repo holds |
| [Channel formatting](docs/formatting.md) | how a result renders on Telegram and Slack |
| [Post-run checks](docs/post-run-checks.md) | engine checks a skill can opt into |
| [Development and tests](docs/development.md) | test suites and CI |

---

## We love contributors

<p align="center">
  <img src="docs/assets/contributors-diel.jpg" alt="We love contributors: two small chrome robots bring glass blocks to the Diel sun sphere over a chrome sea." width="100%" />
</p>

<p align="center">
  <b>We're excited to meet you.</b><br/>
  Bug fixes, new skills and doc fixes are all welcome. Big PRs and small ones, both welcome.
</p>

To try a change, scaffold a workspace outside the repo and run the fresh build there: `./dev.sh init /tmp/ws`, then `cd /tmp/ws && <repo>/dev.sh doctor`. `go test ./...` is the required check; the other suites are in [Development and tests](docs/development.md). House rules: [CONTRIBUTING.md](CONTRIBUTING.md).

<p align="center">
  📝 <a href="CONTRIBUTING.md"><b>Contributing guide</b></a> &nbsp;·&nbsp;
  💬 <a href="https://x.com/aeonframework"><b>Say hi on X</b></a> &nbsp;·&nbsp;
  🐛 <a href="https://github.com/aeonfun/diel/issues"><b>Open an issue</b></a> &nbsp;·&nbsp;
  🔒 <a href="SECURITY.md"><b>Report a vulnerability</b></a>
</p>

---

<p align="center"><sub>MIT, see <a href="LICENSE">LICENSE</a>.</sub></p>

Built by [Aaron Elijah Mars](https://aaronjmars.com), founder of Aeon · [@aaronjmars](https://github.com/aaronjmars)
