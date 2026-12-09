# Troubleshooting

The first-day problems, with the text Aeon Next prints and the fix. Start with
`aeon doctor`: it checks the whole setup and prints one `[ok]`, `[warn]`
or `[error]` line per check, with the fix in the line. Words you do not know:
[glossary](glossary.md).

## Not signed in to an AI

`aeon doctor` or `aeon run` says:

```
[error] not signed in to any model provider, so every run is refused: run `aeon auth login` to sign in (Claude Pro/Max, ChatGPT, Grok and more), or set a provider API key such as ANTHROPIC_API_KEY
```

```
heartbeat: not run
  not signed in to any model provider: run `aeon auth login` ...
```

Fix: `aeon auth login`, then `aeon auth status` to see who is signed
in. Or export an API key (`ANTHROPIC_API_KEY`, `OPENROUTER_API_KEY`, ...) in
the shell you run from.

## `auth login` on a server or over plain ssh

```
auth login needs a terminal (it opens a browser sign-in). On a server, make a Claude setup-token with `claude setup-token` on any machine and set it here as CLAUDE_CODE_OAUTH_TOKEN (`aeon secrets set CLAUDE_CODE_OAUTH_TOKEN --store daemon`, value on stdin), or set a provider API key such as OPENROUTER_API_KEY. For GitHub Actions, aeon auth token <provider> --repo owner/name stores the token as a repo secret.
```

Fix: run `aeon auth login` from a real terminal. On a box with no browser,
make a Claude setup-token on a machine with the Claude Code CLI
(`claude setup-token`) and give it to this box as `CLAUDE_CODE_OAUTH_TOKEN`:
export it in the shell that runs `aeon`, or store it for the daemon with
`aeon secrets set CLAUDE_CODE_OAUTH_TOKEN --store daemon` (value on stdin,
written to `daemon.env`). Aeon Next hands it to omp as
`ANTHROPIC_OAUTH_TOKEN`, which also works if you set that name yourself.
`aeon auth status` then lists it as `CLAUDE_CODE_OAUTH_TOKEN (daemon.env)` (or
`(environment)` from the shell). With another login or key on the box, auto
keeps that one: set `[omp] provider = "anthropic"` to run on the token (see
[Which provider auto picks](models.md#which-provider-auto-picks)). Or set a
provider API key such as `OPENROUTER_API_KEY`.

`aeon auth token <provider>` is not a local sign-in: it stores the token as
a GitHub Actions repo secret (it needs `--repo owner/name` or an `origin`
remote), for runs on Actions.

## sqlite3 is missing

```
[warn] sqlite3 is not installed: `aeon auth status` cannot read your omp logins, and runs cannot mask the logins saved in the omp vault from their output. Install it: sudo apt install sqlite3
```

The install command at the end matches your system (`sudo dnf install sqlite`
on Fedora, `brew install sqlite` on macOS). Install it and run `doctor` again.

## omp is missing or the wrong version

```
[error] omp binary not on PATH; run `aeon omp setup` to fetch the pinned v18.8.3
```

```
[warn] omp 18.6.0 resolved from path (/usr/local/bin/omp) but Aeon Next is pinned to 18.8.3; behaviour differs between omp versions, ...
```

Fix: `aeon omp setup` fetches the pinned build into Aeon Next's own cache.
It does not touch an omp you installed yourself. If you set
`AEON_OMP_PATH` on purpose, point it at the pinned version or unset it.

## A schedule that never fires

```
[error] skill digest has an invalid trigger (schedule "every day": expected exactly 5 fields, found 2: [every day]); run-due skips it, so it never runs. To fix, set [skills.digest] schedule in aeon.toml to a 5-field cron, e.g. schedule = "0 8 * * *" (08:00 every day) or "0 */6 * * *" (every 6 hours)
```

Fix: a schedule is 5 fields: minute, hour, day of month, month, day of week.
Times are in `[scheduler] timezone` (UTC unless you set it). Also check the
skill is on: `aeon skills` lists each skill, whether it is enabled and when
it runs next. A disabled skill only runs by hand. ON `paused` means the
circuit breaker stopped it after failed runs in a row (the line under the
table says until when; `aeon due` and `aeon doctor` say it too), and
`broken` means its folder or `skill.toml` does not load (the load error is
on the row).

## A provider name Aeon Next does not know

```
[warn] [omp] provider "anthorpic" is not a provider Aeon Next knows, so a run fails unless omp itself has that id; use one of: auto, anthropic, openai-codex, ... (all of them: aeon auth providers). Did you mean "anthropic"?
```

Fix: use an id from `aeon auth providers` in `[omp] provider`, for example
`anthropic` for Claude, `openai-codex` for ChatGPT, `xai-oauth` for Grok, or
`auto` to use whichever you are signed in to. The plain names `claude`,
`chatgpt` and `grok` work too.

## git is too old

```
[warn] git version 2.39.5 has no --attr-source (needs git 2.40 or later), so the engine cannot switch off in-tree .gitattributes: ... Runs still work; upgrade git to close this: brew install git
```

Runs still work. The fix at the end matches your system: `brew install git` on
macOS, the git-core PPA on Ubuntu, backports on Debian, `sudo dnf upgrade git`
on Fedora.

## A skill warns about a grant

```
[warn] skill digest lists GH_TOKEN in secrets but no active repository grant matches it, so the run gets no GitHub or GitLab credential. Add a [grants.<name>] with repository_read (targets = ["owner/repo"] to scope it), or drop the secret if public reads are enough.
```

The skill still runs, only without a GitHub token. To give it one, add a
[grant](glossary.md) to `aeon.toml`:

```toml
[grants.github]
capabilities = ["repository_read"]
# targets = ["owner/repo"]   # optional: only these repos
```

## A pack does not install

```
pack security is not vendored here and fetching it from aeonfun/aeon-next@vX.Y.Z failed: ...; install it by path or git URL (aeon pack install <path to a copy of examples/security>)
```

When the reason ends with `the source repo is private or needs a login`, run
`gh auth login` or set `[actions] source_repo` to a repo you can read. Or clone
the repo and install from your copy:
`aeon pack install ./aeon/examples/security`.

## Actions run is green but nothing ran

A green check means the job finished, not that a skill did its work. Two
common cases:

- The "Run skill" step log says
  `no provider credential in secrets (API key, subscription OAuth token or seeded Codex login); skipping run`.
  Store one: `aeon auth token anthropic --repo owner/name` (needs the
  Claude Code CLI signed in), or `gh secret set OPENROUTER_API_KEY --repo owner/name`.
- The skill was skipped (circuit breaker, tick budget, a paused provider) or
  was not due yet. Read the run record: `aeon pull`, then
  `aeon status` (and `aeon status <run-id>` for one run). For the full
  trace, `aeon fetch <run-id>`, then `aeon logs <run-id>`.

A skill that really fails turns the job red and, with a channel on, sends an
alert.

## A skill on Actions runs hours late

```
[warn] the workflow's schedule (4 * * * *) does not match the enabled skills' slots (...), so a skill can wait for the next catch-up tick: run `aeon secrets workflow` and push the workflow
```

Fix: `aeon secrets workflow`, then commit and push
`.github/workflows/aeon.yml`.

## The daemon on Linux

`aeon daemon install` on Linux does not install anything. It prints:

```
The background daemon is a macOS LaunchAgent; on this machine tick the scheduler with cron or a systemd user timer instead.
```

followed by a ready crontab line and a systemd user timer for your workspace.
Pick one and add it. Either way `run-due` needs your provider login or API key
in its environment; `loginctl enable-linger "$USER"` keeps a systemd timer
running while you are logged out. On Linux there is also no local sandbox and
no stuck-run watchdog; GitHub Actions works the same as on macOS.

## A run is refused before it starts

```
run: another run holds this workspace (pid 4242 on mac, since 2026-12-09 02:30:16, run run_20261209T023016Z_digest_5bc0e2 (digest)); retry when it ends - a crashed holder is reclaimed on the next attempt
run: cannot write memory/events (permission denied): check the folder's permissions
```

The first names the run holding the workspace lock: wait for it, or stop
that pid if it is stuck (`aeon watchdog`). A holder that died is reclaimed
by the next run, which says so and marks the dead run `partial`. The second
means the folder is not writable by you; `aeon doctor` reports the same.

## Still stuck

Open an issue at https://github.com/aeonfun/aeon-next/issues with
`aeon --version`, your OS, and the `aeon doctor` output (remove any
secrets first).
