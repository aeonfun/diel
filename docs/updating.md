# Updating

## Migrating existing instances

Instances from MiniAeon (the pre-release name) still carry its names: a
`miniaeon` launcher and `miniaeon.lock`, workflows named `miniaeon.yml` and
`miniaeon-secrets.yml` with `# miniaeon:` markers, `MINIAEON_*` secrets, and an
engine pin, lock and `[actions] source_repo` pointing at `aeonfun/miniaeon`,
which is now an archive. `aeon update`, `aeon update check` and `aeon secrets
workflow` recognise such an instance and refuse until it is migrated (`aeon
doctor` warns): left alone, the update followed the archive and offered its
old release. Renaming the files by hand is not enough: the old launcher builds the
old engine, and the old workflow keeps the old pin.

1. Stop the old scheduler. On Actions, disable the MiniAeon workflow in the
   repo's Actions tab. On a Mac running it locally, `aeon update migrate` names
   the old LaunchAgent (`fun.aeon.miniaeon.*`) and the command that removes it.
2. Install the `aeon` binary (see [Install](install.md)), commit or stash any
   local edits, and in the workspace run `aeon update migrate --dry-run`, then
   `aeon update migrate`. In one commit (`aeon: migrate from MiniAeon`) it:
   - renames `miniaeon.lock` to `aeon.lock`, renames its file keys, and points
     its `repo` at `aeonfun/aeon-next` on the stable channel. The lock keeps
     the last MiniAeon commit as its version, with `base_repo` naming the old
     repo: Aeon Next's history starts afresh, so no Aeon Next release stands
     for that commit, and the first update reads the old templates from the
     archive (it needs read access there) so that built-in files you edited
     merge rather than all conflict. Until that update, its plan shows the
     current version as `commit 9dac9dc (MiniAeon, aeonfun/miniaeon)`;
   - removes the `miniaeon` launcher and the `miniaeon*.yml` workflows (also an
     `aeon.yml` that is still the MiniAeon one): the update adds the current
     ones, and keeping both would run every skill twice. A workflow you edited
     (or one it cannot tell, with no lock) is kept as
     `.github/workflows/miniaeon.yml.edited` (Actions never runs a file that
     does not end in `.yml`), and listed as a to-do. The update then carries
     your edits over to `aeon.yml`: it merges your copy against the MiniAeon
     template it came from, read from the archive, both under today's names
     (`MINIAEON_` becomes `AEON_`, `miniaeon` becomes `aeon`), onto the new
     template, with the engine pin, schedule, outbound mode and skill secrets
     written from `aeon.toml` as usual. A clean carry-over removes the kept
     copy; a clash is a conflict to settle like any other. If the archive
     cannot be read, the update adds the new workflow and says the kept copy
     is left for you to carry over by hand;
   - renames the MiniAeon names in your own files (custom skills, scripts,
     specs, other workflows, anything the lock does not list), since the
     engine exports and reads only the new ones: `MINIAEON_*` environment and
     secret names become `AEON_*` (`MINIAEON_RUN_ID`, `MINIAEON_SCAN_DIR`...),
     `miniaeon.yml` becomes `aeon.yml` (a `gh workflow run miniaeon.yml`
     helper) and `miniaeon-ping` becomes `aeon-ping`. It lists every file it
     changed. `memory/` and `output/` (what happened under the old names), `packs/` and the
     engine-owned files the update brings are left alone;
   - sets `[actions] source_repo = "aeonfun/aeon-next"` (and `source_ref` to
     this binary's release, for a release binary or a launcher build of a
     release tag), moves `[update] channel` from `edge` to `stable`, and
     renames `MINIAEON_*` keys under `[secrets.pass]` to `AEON_*`. A
     `MINIAEON_X` whose `AEON_X` is already there is left as is and listed:
     delete it yourself. Whole-line comments in `aeon.toml` get the new names
     too (`MINIAEON_SOURCE_TOKEN`, `miniaeon update`...); settings are only
     changed as above;
   - removes `memory/update.json`, the last update announced from the old repo.
   It refuses, before changing anything, while any file it removes or rewrites
   (or a file in the lock) has uncommitted changes, and it builds and checks
   the new `aeon.toml` and lock before writing; if a write still fails, it puts
   back every file it had changed. Outside a git checkout there is no history,
   so it keeps each file it removes or rewrites as `<name>.miniaeon.bak`.
   It then lists the repo secrets to set again under their new names (for
   example `MINIAEON_SOURCE_TOKEN`, `MINIAEON_UPDATE_TOKEN`,
   `MINIAEON_LANGFUSE_PUBLIC_KEY`, `MINIAEON_LANGFUSE_SECRET_KEY`,
   `MINIAEON_OAUTH_OPENAI_CODEX`, `MINIAEON_OUTBOUND_KEY`,
   `MINIAEON_OUTBOUND_BOT_TOKEN` and the `MINIAEON_TOKEN_*` logins become
   `AEON_*`). With origin on GitHub it lists only the `MINIAEON_*` secrets
   really set on the repo (`gh secret list`, the org's included), and says so
   when there are none; when `gh` cannot list them, or origin is elsewhere, it
   lists every name the old workflow reads and says why, so set only those
   you had. Environment secrets are not listed: when the old workflow's jobs
   use `environment:`, it keeps every name the workflow reads and says so. It says that `AEON_SOURCE_TOKEN` must now read `aeonfun/aeon-next`
   (private for now: a fine-grained token with Contents: Read on it), and the
   first update also reads `aeonfun/miniaeon` for the old templates: a
   MiniAeon token scoped to the old repo only will not do. Point
   `[secrets.pass] AEON_SOURCE_TOKEN` at such a token and run `aeon secrets
   push AEON_SOURCE_TOKEN`. The workflow's `repository_dispatch` type is now
   `aeon-ping` (it was `miniaeon-ping`): an outside pinger (a cron service,
   another repo's workflow) must send `event_type` `aeon-ping`, or it stops
   starting runs, and migrate says so when the old workflow had it. Last, what
   is left on this machine: `.miniaeon/` and `.miniaeon-src/` (delete them),
   the old daemon settings in `~/Library/Application Support/miniaeon` (copy
   what you need to `.../aeon`; not listed when `[scheduler] owner =
   "actions"`, where no local daemon ran), shell variables such as
   `MINIAEON_GH_READ_TOKEN` (now `AEON_GH_READ_TOKEN`), and an `[omp] profile
   = "miniaeon"`, which is kept because your logins live under it (doctor
   reads them there and names the profile).
3. `aeon update --to vX.Y.Z --here` (or `aeon update --here` for the newest
   release). This is what brings the new launcher, workflows, `.gitignore`
   (`.aeon/` instead of `.miniaeon/`), `AGENTS.md` and built-in skills; the
   workflow gets its engine pin, schedule and secrets block from `aeon.toml`.
   A built-in skill you edited may stop on conflicts: fix them, then `aeon
   update continue`. With origin on GitHub, push the result on a branch and
   open a pull request (or push it to the default branch): Actions runs what
   that branch pins.
4. Set the secrets it listed (`aeon secrets push --from pass` does it from
   pass; the old values cannot be read back from GitHub), then delete the
   `MINIAEON_*` ones. Run `aeon secrets workflow`, `aeon auth login` if doctor
   asks for a login, and `aeon doctor`, then push. On a workspace whose
   schedule runs on Actions (`[scheduler] owner = "actions"`, or the default
   with the workflow present and a GitHub origin), a missing login on this
   machine is a note, not an error: Actions runs with the repo's secrets, and
   only a run by hand here needs it. Doctor also says when GitHub Actions is
   disabled for the repo, where nothing runs at all.

`./aeon --version` then prints the release, and `aeon update check` follows
`aeonfun/aeon-next`. Old release tags keep their original assets and
installer.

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
  you changed the same lines gets conflict markers. A built-in `skill.toml` whose `tools` list only changed order on your side is not a conflict: the new order is taken. The launcher and scripts
  are the exception: markers would stop them from running (and with them
  `aeon update continue`), so the new version replaces your edit, the update
  prints a note, and your copy stays in git history. The workflow's managed
  parts (engine pin, outbound mode, schedule, skill secrets) are set aside
  for the merge and written back from `aeon.toml`, so they never conflict. `aeon.toml`, `STRATEGY.md`,
  `soul/` and `memory/` stay yours; `aeon.toml` is only migrated when its
  format changes, keeping your comments.
- Installed packs move to their newest commit with the same merge (the copy
  under `packs/<name>` is the base). A pack that now asks for more write paths
  is reported, never granted. A skill whose new version asks for a stricter
  `risk` gets it even when `aeon.toml` still has the old value (a note says
  so); `aeon.toml` can only make a risk stricter. A `skill.toml` both sides
  changed keeps yours, with a note pointing at the pack's copy, and a pack
  update refuses while a skill file still has conflict markers. A pack pinned
  to a tag or commit stays put.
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
- `aeon update rollback` reverts the last update (its commit, or the merge
  of an update pull request) and puts back the engines it replaced (kept as
  `.prev`). Run again, it says there is nothing left to roll back.
- `aeon update migrate [--dry-run]` moves a MiniAeon instance to today's
  names (see above).
- `--to` an older version works and is shown as a downgrade.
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
