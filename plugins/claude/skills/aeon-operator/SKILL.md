---
name: aeon-operator
description: Operate an Aeon Next workspace through the aeon CLI. Use when the user mentions Aeon Next, aeon.toml, an Aeon Next skill run, the run ledger, packs, grants, or Telegram delivery from Aeon Next.
---

# Aeon Next operator

Aeon Next is a Go control plane around `omp -p`. This plugin does not add a second runner.

## Do

- Prefer `aeon <cmd>` over calling `omp` yourself.
- Config is `aeon.toml`. Skills live in `skills/<name>/SKILL.md`.
- A run is `planned -> dispatched -> acknowledged -> running -> completed`. Skill success, scope, publish, notify, and score are separate.
- Packs install disabled. Enable with `aeon pack enable <skill>` or in `aeon.toml`.
- Self-evolution opens a PR. Never merge it from this plugin. Aeon Next never auto-merges; the operator decides with `aeon approve`.

## Commands

```bash
aeon doctor
aeon status [run-id]
aeon logs [run-id] [--follow]
aeon trace <run-id> [--report]
aeon skills
aeon health
aeon grants
aeon due
aeon run <skill> [--var value] [--confirm] [--no-git] [--json]
aeon resume <run-id>          # a partial or failed run, from its checkpoint (local only)
aeon choose <run-id> a|b|neither
aeon react <run-id> up|down
aeon approvals
aeon approve <run-id> [--reject]
aeon outbound [list] | show <id>
aeon provider [status]
aeon circuit [status]
aeon usage [--since 7d]
aeon secrets [status]
aeon pull | sync
aeon daemon install|status
aeon tui
aeon pack list|catalog
aeon pack install <name-or-path>
aeon pack enable|disable <skill>
aeon update check
aeon source [show] | set <owner/repo>   # GitHub instance: build aeon from a source repo
```

`run-due` and `run-event` are for the scheduler and Actions.

## Do not

- Do not read `~/.omp/agent`. Aeon Next uses `--profile aeon`.
- Do not put API keys on argv or in git.
- Do not send Telegram or Slack; Aeon Next delivers channels after the run.
- Do not run `approve`, `outbound approve` or `secrets push` unless the operator asked for that exact action.
