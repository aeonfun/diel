# Updating

## Migrating existing instances

Diel had two earlier names, and an instance made under either still carries
them: **Aeon Next** (the name just before Diel) and **MiniAeon** (the
pre-release name). `diel update`, `diel update check` and `diel secrets
workflow` recognise such an instance and refuse until it is migrated (`diel
doctor` warns). One command does it for both: `diel update migrate`.
Renaming the files by hand is not enough: the old launcher builds the old
engine, and the old workflow keeps the old pin.

### Migrating from Aeon Next

An Aeon Next instance has `aeon.toml`, `aeon.lock`, an `./aeon` launcher,
`.aeon/` for local state, the workflows `.github/workflows/aeon.yml` and
`aeon-secrets.yml` with `# aeon:` markers, `AEON_*` repo secrets and env
names, and an engine pin and `[actions] source_repo` pointing at
`aeonfun/aeon-next`. That repo is now `aeonfun/diel` (GitHub sends the old
name on to the new one), so every Aeon Next version is still there.

The Aeon product (now Diel Cloud, `aeonfun/diel-cloud`) also has an `./aeon`
launcher and a `.github/workflows/aeon.yml` runner. Diel treats those names as
Aeon Next's only next to `aeon.toml` or `aeon.lock`; in an Aeon or Diel Cloud
fork without them, `diel update` does not ask for a migrate and `diel update
migrate` leaves them alone.

1. Stop the old scheduler. On Actions, disable the Aeon Next workflow in the
   repo's Actions tab. On a Mac running it locally, migrate names this
   workspace's old LaunchAgent (`fun.aeon.aeon.*`, or `fun.aeon.aeon` from
   Aeon Next before v0.2.3) and the command that removes it.
2. Install the `diel` binary (see [Install](install.md)), commit or stash any
   local edits, and in the workspace run `diel update migrate --dry-run`, then
   `diel update migrate`. In one commit (`diel: migrate from Aeon Next`) it:
   - renames `aeon.toml` to `diel.toml` and `aeon.lock` to `diel.lock`. The
     lock keeps its version and channel (Aeon Next releases are Diel
     releases) and its `repo` moves to `aeonfun/diel`;
   - removes the `./aeon` launcher and both `aeon*.yml` workflows: the update
     adds the new ones, and keeping both would run every skill twice. A
     workflow you edited is kept as `.github/workflows/aeon.yml.edited`
     (Actions never runs it) and listed as a to-do; the update then carries
     your edits over to `diel.yml`, the same way as for MiniAeon below;
   - in `diel.toml`, sets `[actions] source_repo = "aeonfun/diel"` (and
     `source_ref` to this binary's release), renames `AEON_*` keys under
     `[secrets.pass]` to `DIEL_*`, and gives whole-line comments the new names
     (`AEON_SOURCE_TOKEN`, `aeon secrets push`...). The `[update]` channel
     stays as it was;
   - keeps your logins: omp keeps them per profile, and Aeon Next's default
     profile was `aeon` (Diel's is `diel`). When this machine has logins under
     `aeon` and none under `diel`, it sets `[omp] profile = "aeon"` and says
     so. To move to `diel`, delete that line and run `diel auth login`;
   - renames the old names in your own files (custom skills, scripts, other
     workflows, anything the lock does not list): `AEON_*` env and secret
     names become `DIEL_*` (`AEON_RUN_ID`...), `aeon.yml` becomes `diel.yml`,
     `aeon-ping` becomes `diel-ping`, and `aeon.toml`, `aeon.lock`, `.aeon/`
     and `./aeon` become `diel.toml`, `diel.lock`, `.diel/` and `./diel`.
     MiniAeon names an earlier move left behind go too: `.miniaeon/` and
     `./miniaeon` become `.diel/` and `./diel`, and `miniaeon run`,
     `miniaeon tool` and the other engine commands become `diel ...`. It
     lists every file it changed. Names that are not the engine's stay:
     `AEON_FEE_*`, `aeonfun/aeon`, `www.aeon.fun`. `memory/`, `output/`,
     `packs/`, `.gitignore` files and anything git ignores are left alone (an
     ignored file that still uses old names is listed for you to rename).
   It then lists the `AEON_*` repo secrets to set again as `DIEL_*` (with
   origin on GitHub, only those really set), that the workflow's
   `repository_dispatch` type is now `diel-ping` when it had `aeon-ping`, and
   what is left on this machine: `.aeon/` and `.aeon-src/` (delete them; the
   new `.gitignore` no longer ignores them), the old daemon settings in
   `~/Library/Application Support/aeon` (copy what you need to `.../diel`),
   and shell variables such as `AEON_GH_READ_TOKEN`. A source token that read
   `aeonfun/aeon-next` still reads `aeonfun/diel`: set it again as
   `DIEL_SOURCE_TOKEN`.
3. Run steps 3 and 4 below (`diel update --here`, then the secrets, doctor and
   push), deleting the `AEON_*` secrets once the `DIEL_*` ones are set.

### Migrating from MiniAeon

A MiniAeon instance has a `miniaeon` launcher and `miniaeon.lock`, workflows
named `miniaeon.yml` and `miniaeon-secrets.yml` with `# miniaeon:` markers,
`MINIAEON_*` secrets, and an engine pin, lock and `[actions] source_repo`
pointing at `aeonfun/miniaeon`, a private repo that is no longer
developed. Left alone, the update followed it and offered its old release.
Only early MiniAeon users have read access there, and the first update after
the migrate needs it to read the old templates (see below). Its config may
still be `aeon.toml`: migrate renames it to `diel.toml` too.

1. Stop the old scheduler. On Actions, disable the MiniAeon workflow in the
   repo's Actions tab. On a Mac running it locally, `diel update migrate` names
   the old LaunchAgent (`fun.aeon.miniaeon.*`) and the command that removes it.
2. Install the `diel` binary (see [Install](install.md)), commit or stash any
   local edits, and in the workspace run `diel update migrate --dry-run`, then
   `diel update migrate`. In one commit (`diel: migrate from MiniAeon`) it:
   - renames `miniaeon.lock` to `diel.lock`, renames its file keys, and points
     its `repo` at `aeonfun/diel` on the stable channel. The lock keeps
     the last MiniAeon commit as its version, with `base_repo` naming the old
     repo: Diel's history starts afresh, so no Diel release stands
     for that commit, and the first update reads the old templates from
     `aeonfun/miniaeon` (it needs read access there) so that built-in files you edited
     merge rather than all conflict. Until that update, its plan shows the
     current version as `commit 9dac9dc (MiniAeon, aeonfun/miniaeon)`;
   - removes the `miniaeon` launcher and the `miniaeon*.yml` workflows (also a
     `diel.yml` that is still the MiniAeon one): the update adds the current
     ones, and keeping both would run every skill twice. A workflow you edited
     (or one it cannot tell, with no lock) is kept as
     `.github/workflows/miniaeon.yml.edited` (Actions never runs a file that
     does not end in `.yml`), and listed as a to-do. The update then carries
     your edits over to `diel.yml`: it merges your copy against the MiniAeon
     template it came from, read from `aeonfun/miniaeon`, both under today's names
     (`MINIAEON_` becomes `DIEL_`, `miniaeon` becomes `diel`), onto the new
     template, with the engine pin, schedule, outbound mode and skill secrets
     written from `diel.toml` as usual. A clean carry-over removes the kept
     copy; a clash is a conflict to settle like any other. If `aeonfun/miniaeon`
     cannot be read, the update adds the new workflow and says the kept copy
     is left for you to carry over by hand;
   - renames the MiniAeon names in your own files (custom skills, scripts,
     specs, other workflows, anything the lock does not list), since the
     engine exports and reads only the new ones: `MINIAEON_*` environment and
     secret names become `DIEL_*` (`MINIAEON_RUN_ID`, `MINIAEON_SCAN_DIR`...),
     `miniaeon.yml` becomes `diel.yml` (a `gh workflow run miniaeon.yml`
     helper), `miniaeon-ping` becomes `diel-ping`, `.miniaeon/` and
     `./miniaeon` become `.diel/` and `./diel`, and `miniaeon run` (and the
     other engine commands) becomes `diel run`. It lists every file it
     changed. `memory/` and `output/` (what happened under the old names), `packs/` and the
     engine-owned files the update brings are left alone;
   - sets `[actions] source_repo = "aeonfun/diel"` (and `source_ref` to
     this binary's release, for a release binary or a launcher build of a
     release tag), moves `[update] channel` from `edge` to `stable`, and
     renames `MINIAEON_*` keys under `[secrets.pass]` to `DIEL_*`. A
     `MINIAEON_X` whose `DIEL_X` is already there is left as is and listed:
     delete it yourself. Whole-line comments in `diel.toml` get the new names
     too (`MINIAEON_SOURCE_TOKEN`, `miniaeon update`...); settings are only
     changed as above;
   - removes `memory/update.json`, the last update announced from the old repo.
   It refuses, before changing anything, while any file it removes or rewrites
   (or a file in the lock) has uncommitted changes, and it builds and checks
   the new `diel.toml` and lock before writing; if a write still fails, it puts
   back every file it had changed. Outside a git checkout there is no history,
   so it keeps each file it removes or rewrites as `<name>.migrate.bak`.
   It then lists the repo secrets to set again under their new names (for
   example `MINIAEON_SOURCE_TOKEN`, `MINIAEON_UPDATE_TOKEN`,
   `MINIAEON_LANGFUSE_PUBLIC_KEY`, `MINIAEON_LANGFUSE_SECRET_KEY`,
   `MINIAEON_OAUTH_OPENAI_CODEX`, `MINIAEON_OUTBOUND_KEY`,
   `MINIAEON_OUTBOUND_BOT_TOKEN` and the `MINIAEON_TOKEN_*` logins become
   `DIEL_*`). With origin on GitHub it lists only the `MINIAEON_*` secrets
   really set on the repo (`gh secret list`, the org's included), and says so
   when there are none; when `gh` cannot list them, or origin is elsewhere, it
   lists every name the old workflow reads and says why, so set only those
   you had. Environment secrets are not listed: when the old workflow's jobs
   use `environment:`, it keeps every name the workflow reads and says so. It says that `DIEL_SOURCE_TOKEN`, if you keep one, must now read `aeonfun/diel`
   (a fine-grained token with Contents: Read on it), and the
   first update also reads `aeonfun/miniaeon` for the old templates: a
   MiniAeon token scoped to the old repo only will not do. Point
   `[secrets.pass] DIEL_SOURCE_TOKEN` at such a token and run `diel secrets
   push DIEL_SOURCE_TOKEN`. The workflow's `repository_dispatch` type is now
   `diel-ping` (it was `miniaeon-ping`): an outside pinger (a cron service,
   another repo's workflow) must send `event_type` `diel-ping`, or it stops
   starting runs, and migrate says so when the old workflow had it. Last, what
   is left on this machine: `.miniaeon/` and `.miniaeon-src/` (delete them),
   the old daemon settings in `~/Library/Application Support/miniaeon` (copy
   what you need to `.../diel`; not listed when `[scheduler] owner =
   "actions"`, where no local daemon ran), shell variables such as
   `MINIAEON_GH_READ_TOKEN` (now `DIEL_GH_READ_TOKEN`), and an `[omp] profile
   = "miniaeon"`, which is kept because your logins live under it (doctor
   reads them there and names the profile).
3. `diel update --to vX.Y.Z --here` (or `diel update --here` for the newest
   release). This is what brings the new launcher, workflows, `.gitignore`
   (`.diel/` instead of `.miniaeon/` or `.aeon/`), `AGENTS.md` and built-in
   skills; the workflow gets its engine pin, schedule and secrets block from
   `diel.toml`.
   Engine-owned files you edited (`AGENTS.md`, `.github/workflows/test.yml`,
   a built-in skill) are merged with your edits under today's names, as for
   a kept workflow: `AEON_*` and `MINIAEON_*` become `DIEL_*`, `aeon.toml`
   becomes `diel.toml`, `aeon` and `miniaeon` commands become `diel`, with
   the same names left alone as above. The update notes each such file.
   A built-in skill you edited may stop on conflicts (the command then exits
   1): fix them, then `diel update continue`. With origin on GitHub, push the result on a branch and
   open a pull request (or push it to the default branch): Actions runs what
   that branch pins.
4. Set the secrets it listed (`diel secrets push --from pass` does it from
   pass; the old values cannot be read back from GitHub), then delete the
   `MINIAEON_*` ones. Run `diel secrets workflow`, `diel auth login` if doctor
   asks for a login, and `diel doctor`, then push. On a workspace whose
   schedule runs on Actions (`[scheduler] owner = "actions"`, or the default
   with the workflow present and a GitHub origin), a missing login on this
   machine is a note, not an error: Actions runs with the repo's secrets, and
   only a run by hand here needs it. Doctor also says when GitHub Actions is
   disabled for the repo, where nothing runs at all.

The same safety rules hold for both: migrate refuses while a file it touches
has uncommitted changes, puts everything back if a write fails, and outside a
git checkout keeps each old file as `<name>.migrate.bak`. An instance that
still has both kinds of names (a MiniAeon instance with an Aeon Next
`aeon.toml`) is moved in one go.

`./diel --version` then prints the release, and `diel update check` follows
`aeonfun/diel`. Old release tags keep their original assets and
installer.

## Updating a Diel instance

A workspace pins the engine it runs: `[actions] source_ref` names a release tag
(or, on the edge channel, a commit), the workflow's `ENGINE_PIN` carries it,
and both Actions and the `./diel` launcher build exactly that pin. `diel.lock` records which version the
engine-owned files came from and what each one looked like as shipped.
A workspace made by a source build has no `source_repo` and nothing to build,
so the launcher runs the installed engine (the binary `daemon install` ran
from, else `diel` on PATH) and says which on stderr.

```toml
[update]
channel = "stable"   # tagged releases; "edge" follows the newest commit on main
check = true         # scheduled ticks look for an update and tell you
```

Diel checks on its own and tells you; it never applies anything by itself.
A local tick looks every 12 hours; on Actions a workflow step looks each tick.
A new version is announced once on Telegram/Slack, and shows in `diel
doctor` and the TUI header until you apply it.

`diel update` applies it. It gets the new engine (the release binary, its
checksum verified, or a build from source) and lets that engine do the work, so
its templates and config migrations are the ones used:

- Engine-owned files (the launcher, `.gitignore`, `AGENTS.md`, `scripts/`, the
  built-in skills, the workflows) get a three-way merge. A file you never
  edited is replaced, one you edited keeps your change, and one where both of
  you changed the same lines gets conflict markers. A built-in `skill.toml` whose `tools` list only changed order on your side is not a conflict: the new order is taken. The launcher and scripts
  are the exception: markers would stop them from running (and with them
  `diel update continue`), so the new version replaces your edit, the update
  prints a note, and your copy stays in git history. The workflow's managed
  parts (engine pin, outbound mode, schedule, skill secrets) are set aside
  for the merge and written back from `diel.toml`, so they never conflict. `diel.toml`, `STRATEGY.md`,
  `soul/` and `memory/` stay yours; `diel.toml` is only migrated when its
  format changes, keeping your comments.
- Installed packs move to their newest commit with the same merge (the copy
  under `packs/<name>` is the base). A pack that now asks for more write paths
  is reported, never granted. A skill whose new version asks for a stricter
  `risk` gets it even when `diel.toml` still has the old value (a note says
  so); `diel.toml` can only make a risk stricter. A `skill.toml` both sides
  changed keeps yours, with a note pointing at the pack's copy, and a pack
  update refuses while a skill file still has conflict markers. A pack pinned
  to a tag or commit stays put.
- The pin moves, and `diel.lock` records the new version.
- Then it checks the result: `diel.toml` loads and selfcheck has no new
  failure. If a check fails, every file goes back and nothing is committed.

When origin is on GitHub it lands as a pull request (a draft, with a checklist,
when there are conflicts); merging it moves the engine for Actions and a hand
run of `./diel`; the LaunchAgent keeps its engine until you run `diel
daemon install` again (`doctor` says so). Otherwise (or with `--here`) it is a commit in this checkout,
and the local engines (the launcher's build, a release-installed binary) are
swapped; each must run and read the workspace, or the swap and the commit are
undone. Conflicts in place stop the update: fix the marked files, then
`diel update continue` (or `diel update abort`).

On GitHub alone, run the Diel workflow with **update** ticked: it opens
the same pull request. That needs `DIEL_UPDATE_TOKEN`, since
`github.token` can never push a change to a workflow file. An update also moves
the workflow's engine pin, and it refuses to start while `[actions]` names an
engine the pin does not (see [Actions](actions.md)).

Commands:
- `diel update check [--json] [--quiet] [--auto]` shows what the channel
  offers. `--quiet` prints nothing when up to date and exits 0 when the check
  fails; `--auto` is the workflow's scheduled check, which does nothing when
  `[update] check = false` or `DIEL_UPDATE_CHECK=off`.
- `diel update [--to <version>] [--pr|--here] [--dry-run] [--yes] [--no-packs]`
  applies it (`--to` takes a tag, a branch or a commit; `--no-packs` leaves the
  packs alone).
- `diel update continue` / `diel update abort` finish or drop an update
  stopped on conflicts.
- `diel update rollback` reverts the last update (its commit, or the merge
  of an update pull request) and puts back the engines it replaced (kept as
  `.prev`). Run again, it says there is nothing left to roll back.
- `diel update migrate [--dry-run]` moves an Aeon Next or MiniAeon instance
  to today's names (see above).
- `--to` an older version works and is shown as a downgrade.
- `diel pack update [name] [--dry-run]` updates packs alone.

Releasing: push a `v*` tag. The release workflow publishes the binaries
`diel update` and `install.sh` download, and stable instances see it on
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
`CHANGELOG.md` is kept by hand (the script neither edits nor scans it): list
changes under the next version's `(unreleased)` heading as they merge, put
the release date there when you cut it, and start the release notes from that
entry.
