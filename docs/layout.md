# Layout

An instance (what `diel init` writes):

```
diel.toml          instance config (the only config parser)
AGENTS.md          global run contract
STRATEGY.md        north-star
soul/              optional voice
skills/<name>/     SKILL.md + skill.toml
packs/             installed optional packs + lock.json
memory/            git-backed state
output/<skill>/    canonical results
scripts/           helper executables skills run (writing one is a self-modification)
diel           launcher: builds the pinned engine, then runs it
diel.lock      engine version and the shipped copy of each engine-owned file
.gitignore         keeps .diel/ (run dirs, checkpoints, the engine build) out of git
.github/workflows/ diel.yml (Actions ticks), diel-secrets.yml (secrets verify), test.yml
```

What the engine trims on its own: run records in `memory/events/` move to
`memory/events/archive/<YYYY-MM>/` once settled and 90 days old (each skill's
newest, newest successful and newest scored run stay put; `diel logs <id>`
still finds an archived run), only on the executor that owns the schedule.
`.diel/<run-id>/` dirs go after 14 days unless the run is partial or still
waiting to publish, and the LaunchAgent's `daemon.log` rolls to `daemon.log.1`
past 8 MB. The scope snapshot a run is checked against lives outside the
workspace (beside `daemon.env`), so a run killed mid-flight has its
out-of-scope writes reverted when the next command takes the run lock. A
change made after the run died (more than 30 seconds after its last
heartbeat, read from the snapshot file's inode change time, which a process
cannot set back the way it can an mtime) is kept and named on the dead run's record
instead, unless the dead run's omp was still running at that point.

This repo is the engine source only, not an instance:

```
cmd/diel/      CLI
internal/          runner, ledger, scope, omp, channels, scorer
internal/scaffold/templates/   what init writes, built-in skills included
examples/          optional packs to install (crypto, growth, integrations, research, security)
plugins/           Claude and Codex CLI wrappers
docs/              formatting.md (what each markdown construct becomes per channel)
install.sh         release installer
scripts/release.sh release helper (bump the version, tag the release)
test/              e2e, emulated, eval and install suites
```

To try a change, scaffold a workspace outside the repo and run the fresh build
there: `./dev.sh init /tmp/ws`, then `cd /tmp/ws && <repo>/dev.sh doctor`.
