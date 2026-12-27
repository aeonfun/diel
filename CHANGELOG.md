# Changelog

What changed in each Diel release. Newest first. Binaries and full notes for
each tag: [Releases](https://github.com/aeonfun/diel/releases). Its hosted
sister product is [Diel Cloud](https://github.com/aeonfun/diel-cloud).

## 1.0.1 (2026-12-27)

- Fix: the `improve` skill pauses backlog items whose skill has
  `enabled = false` in `diel.toml`, so it no longer reminds you about them or
  hands them to `evolve`. They open again when the skill is back on (#47).
  Run `diel update` in your instance to get it.
- Security and conduct reports go to security@aeon.fun (#43).
- New README art and layout (#44, #45).
- Dependency: `github.com/charmbracelet/x/ansi` 0.12.1 (#46).

## 1.0.0 (2026-12-15)

The first stable release, and the first with a public repo.

What Diel is at 1.0: a local-first skill runner. One Go binary (`diel`), one
config file (`diel.toml`), and skills written as Markdown (`SKILL.md` plus a
`skill.toml` manifest). It runs them on your laptop, from a background daemon
on macOS, or on your own GitHub Actions, through the
[omp](https://github.com/can1357/oh-my-pi) agent loop and any of its model
providers.

- Every run is a record in a ledger (planned, dispatched, running, completed),
  not just an exit code, and a cheap model scores each result.
- Memory and results are files in your git repo, committed by the engine.
- Guardrails: per-skill write scope (other writes are reverted), secrets by
  name only, a macOS sandbox for local runs, outbound off by default, grants
  for risky work, run limits and optional dollar caps.
- Results go to Telegram or Slack, with Approve and Reject buttons for drafts.
- Built-in skills (digest, github-monitor, heartbeat, the self-improvement
  loop and more) plus optional packs: security, crypto, growth, research,
  integrations.
- Claude Code and Codex plugins to drive an instance from the chat.

### Install

```sh
curl -fsSL https://raw.githubusercontent.com/aeonfun/diel/main/install.sh | sh
diel init
```

Builds for macOS and Linux (amd64, arm64), checked against `checksums.txt`.

### On GitHub Actions

- Skills run with a read-only GitHub token. A separate publish job checks each
  commit against the skill's allowed paths (no config, skills, scripts or git
  files) and pushes the rest.
- The run job never holds a write token or a secret the engine uses
  (`GH_GLOBAL`, `GH_OPERATOR_TOKEN`, `DIEL_UPDATE_TOKEN`, `DIEL_SOURCE_TOKEN`,
  the outbound and approvals bots). `diel secrets workflow` and `diel update`
  remove such lines; `--check` and `diel doctor` flag them.
- Proposal pull requests are staged by the run job and opened by a separate
  prs job. Approve buttons come from a second Telegram bot,
  `DIEL_APPROVAL_BOT_TOKEN`, signed per pull request and head and good once.
  Without it, merge on GitHub ([setup](docs/channels.md#approvals-bot-for-actions)).
- Skills that work on other repos get their token from `DIEL_CROSS_REPO_TOKEN`.
  A cross-repo-check job stops the tick if that token can push to the
  instance repo.
- Model keys for every provider reach the run; `diel auth gate` skips a tick
  with no model key (naming the secret) instead of a silent green run.
- Telegram forum topics are supported (`TELEGRAM_MESSAGE_THREAD_ID`, per-skill
  `TELEGRAM_THREAD_<KEY>`).

### Also

- Security tools that `diel tool` installs (trufflehog, osv-scanner, echidna,
  medusa, slither, semgrep, solc) are pinned and checked against SHA-256.
- Want it hosted instead? [Diel Cloud](https://github.com/aeonfun/diel-cloud)
  runs on GitHub Actions with a web dashboard.
- Docs: [docs](docs/README.md), plus `llms.txt` for agents.
