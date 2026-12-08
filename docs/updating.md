# Updating

## Migrating existing instances

Older pre-release instances used a different binary name, variable prefix and
engine repository. To move one, stop its scheduler, back up the workspace, then
pin `[actions] source_repo = "aeonfun/aeon-next"` to a current release, rename
its launcher, lockfile and runtime directory to `aeon`, `aeon.lock` and `.aeon/`,
switch its variables and GitHub secrets to the `AEON_` prefix, run
`aeon secrets workflow`, `aeon auth login` and `aeon doctor`. Old release tags
keep their original assets and installer.

## Updating an Aeon Next instance

A workspace pins the engine it runs: `[actions] source_ref` names a release tag
(or, on the edge channel, a commit), the workflow's `ENGINE_PIN` carries it,
and both Actions and the `./aeon` launcher build exactly that pin. `aeon.lock` records which version the
engine-owned files came from and what each one looked like as shipped.
A workspace made by a source build has no `source_repo` and nothing to build,
so the launcher runs the installed engine (the binary `daemon install` ran
from, else `aeon` on PATH) and says which on stderr.

```toml
[update]
channel = "stable"   # tagged releases; "edge" follows the newest commit on main
check = true         # scheduled ticks look for an update and tell you
```

Aeon Next checks on its own and tells you; it never applies anything by itself.
A local tick looks every 12 hours; on Actions a workflow step looks each tick.
A new version is announced once on Telegram/Slack, and shows in `aeon
doctor` and the TUI header until you apply it.

`aeon update` applies it. It gets the new engine (the release binary, its
checksum verified, or a build from source) and lets that engine do the work, so
its templates and config migrations are the ones used:

- Engine-owned files (the launcher, `.gitignore`, `AGENTS.md`, `scripts/`, the
  built-in skills, the workflows) get a three-way merge. A file you never
  edited is replaced, one you edited keeps your change, and one where both of
  you changed the same lines gets conflict markers. `aeon.toml`, `STRATEGY.md`,
  `soul/` and `memory/` stay yours; `aeon.toml` is only migrated when its
  format changes, keeping your comments.
- Installed packs move to their newest commit with the same merge (the copy
  under `packs/<name>` is the base). A pack that now asks for more write paths
  is reported, never granted. A pack pinned to a tag or commit stays put.
- The pin moves, and `aeon.lock` records the new version.
- Then it checks the result: `aeon.toml` loads and selfcheck has no new
  failure. If a check fails, every file goes back and nothing is committed.

When origin is on GitHub it lands as a pull request (a draft, with a checklist,
when there are conflicts); merging it moves the engine for Actions and a hand
run of `./aeon`; the LaunchAgent keeps its engine until you run `aeon
daemon install` again (`doctor` says so). Otherwise (or with `--here`) it is a commit in this checkout,
and the local engines (the launcher's build, a release-installed binary) are
swapped; each must run and read the workspace, or the swap and the commit are
undone. Conflicts in place stop the update: fix the marked files, then
`aeon update continue` (or `aeon update abort`).

On GitHub alone, run the Aeon Next workflow with **update** ticked: it opens
the same pull request. That needs `AEON_UPDATE_TOKEN`, since
`github.token` can never push a change to a workflow file. An update also moves
the workflow's engine pin, and it refuses to start while `[actions]` names an
engine the pin does not (see [Actions](actions.md)).

Commands:
- `aeon update check [--json]` shows what the channel offers.
- `aeon update [--to <version>] [--pr|--here] [--dry-run] [--yes] [--no-packs]`
  applies it (`--to` takes a tag, a branch or a commit; `--no-packs` leaves the
  packs alone).
- `aeon update continue` / `aeon update abort` finish or drop an update
  stopped on conflicts.
- `aeon update rollback` reverts the last update commit and puts back the
  engines it replaced (kept as `.prev`).
- `aeon pack update [name] [--dry-run]` updates packs alone.

Releasing: push a `v*` tag. The release workflow publishes the binaries
`aeon update` and `install.sh` download, and stable instances see it on
their next check. Cut one with `scripts/release.sh`, never by editing version
strings by hand:

1. `scripts/release.sh bump vX.Y.Z` sets the version in every file that
   carries it (its `targets` list), commits on `release/vX.Y.Z` with your GitHub
   noreply address, pushes and opens the PR. It stops if a listed file does not
   change or the version shows up anywhere else: add that place to `targets`.
2. Merge the PR once `go` passes.
3. `scripts/release.sh tag vX.Y.Z` checks `main` carries the version, then
   pushes an annotated `vX.Y.Z` tag, which starts `release.yml`.
4. When `release.yml` finishes, set the notes (`gh release edit vX.Y.Z
   --notes-file notes.md`) and smoke-test `sh install.sh vX.Y.Z` (the script
   prints the exact command).

The script never waits on CI; watch the PR and the release run yourself.
