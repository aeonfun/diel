---
name: diel-operator
description: Operate an Diel workspace through the diel CLI. Use when the user mentions Diel, diel.toml, an Diel skill run, the run ledger, packs, grants, or Telegram delivery from Diel.
---

# Diel operator

Diel is a Go control plane around `omp -p`. This plugin does not add a second runner.

## Do

- Prefer `diel <cmd>` over calling `omp` yourself.
- Config is `diel.toml`. Skills live in `skills/<name>/SKILL.md`.
- A run is `planned -> dispatched -> acknowledged -> running -> completed`. Skill success, scope, publish, notify, and score are separate.
- Packs install disabled. Enable with `diel pack enable <skill>` or in `diel.toml`.
- Self-evolution opens a PR. Never merge it from this plugin. Diel never auto-merges; the operator decides with `diel approve`.

## Commands

```bash
diel doctor
diel status [run-id]
diel logs [run-id] [--follow]
diel trace <run-id> [--report]
diel skills
diel health
diel grants
diel due
diel run <skill> [--var value] [--confirm] [--no-git] [--json]
diel resume <run-id>          # a partial or failed run, from its checkpoint (local only)
diel choose <run-id> a|b|neither
diel react <run-id> up|down
diel approvals
diel approve <run-id> [--reject]
diel outbound [list] | show <id>
diel provider [status]
diel circuit [status]
diel usage [--since 7d]
diel secrets [status]
diel pull | sync
diel daemon install|status
diel tui
diel pack list|catalog
diel pack install <name-or-path>
diel pack enable|disable <skill>
diel update check
diel source [show] | set <owner/repo>   # GitHub instance: build diel from a source repo
```

`run-due` and `run-event` are for the scheduler and Actions.

## Do not

- Do not read `~/.omp/agent`. Diel uses `--profile diel`.
- Do not put API keys on argv or in git.
- Do not send Telegram or Slack; Diel delivers channels after the run.
- Do not run `approve`, `outbound approve` or `secrets push` unless the operator asked for that exact action.
