# Install and first run

## What you need

| | macOS | Linux | Windows |
| --- | --- | --- | --- |
| Supported | yes, amd64 and arm64 | yes, amd64 and arm64 | only inside WSL (follow the Linux steps there) |
| git | 2.40 or later recommended (`brew install git`; the Xcode git is older) | 2.40 or later recommended | |
| sqlite3 | ships with macOS | `sudo apt install sqlite3` or `sudo dnf install sqlite` | |
| curl, tar, bash | ship with macOS | usually there already | |
| pass + gnupg (optional) | the installer offers to `brew install` them | `sudo apt install pass gnupg` or `sudo dnf install pass gnupg2` | |
| GitHub CLI `gh` (only for Actions) | `brew install gh` | [cli.github.com](https://cli.github.com) | |

One line for a fresh Debian or Ubuntu box:

```bash
sudo apt install -y git sqlite3 curl
```

On Fedora: `sudo dnf install -y git sqlite curl`.

Why each one: git keeps the instance's memory and history (2.40 adds the
switch that keeps a skill's own git settings out of the engine's git commands;
older git still works and `doctor` says how to upgrade). `sqlite3` reads your
omp logins for `diel auth status` and hides them from run output. `pass`
is an optional encrypted secret store (see [Secrets](secrets.md)). `gh` is
needed only to push secrets and run on GitHub Actions. The local sandbox, the
background daemon and the stuck-run watchdog are macOS only; on Linux you run
by hand or from cron or a systemd timer ([Troubleshooting](troubleshooting.md#the-daemon-on-linux)).

## Install

Installs `diel` to `~/.local/bin`, no sudo, and refuses a download whose
SHA-256 does not match the release's `checksums.txt`:

```bash
curl -fsSL https://raw.githubusercontent.com/aeonfun/diel/main/install.sh | sh
```

Or with Homebrew, on macOS or Linux:

```bash
brew install aeonfun/tap/diel
diel omp setup   # brew places the binary only; this fetches the pinned omp
```

The cask lives in [aeonfun/homebrew-tap](https://github.com/aeonfun/homebrew-tap)
and is updated on each release. It downloads the public release, so it works
once the repo is public. `brew upgrade diel` updates it.

### While the repo is private

`aeonfun/diel` is private for now, so the `raw.githubusercontent.com`
URL above returns 404. Log in with `gh` as an account that can read the repo
(`gh auth login`), then fetch the same script through the GitHub API:

```bash
gh api repos/aeonfun/diel/contents/install.sh -H 'Accept: application/vnd.github.raw' | sh
gh api repos/aeonfun/diel/contents/install.sh -H 'Accept: application/vnd.github.raw' | sh -s -- v0.1.1   # pin a version
```

The installer sees the logged-in `gh` and downloads the release with
`gh release download`, checking the same `checksums.txt`. On GitHub Actions
the engine needs a read token too: see
[Actions](actions.md#secrets-the-workflow-reads). Once the repo is public
the `curl` line works and this section goes away.

It also fetches the pinned `omp` (the agent loop, a ~270 MB download) into a
cache, not into `~/.local/bin`: `~/.cache/diel/omp/<version>/omp` on Linux
(`$XDG_CACHE_HOME/diel/omp` when that is set) and
`~/Library/Caches/diel/omp` on macOS. `diel omp status` shows where.

On a terminal it asks before adding `~/.local/bin` to your shell profile and
before installing `pass` and `gnupg` (the optional secret store) with Homebrew;
with no terminal it changes neither and prints how. `DIEL_MODIFY_PATH=1`
and `DIEL_WITH_PASS=1` say yes without asking; `DIEL_NO_MODIFY_PATH=1`,
`DIEL_NO_OMP=1` and `DIEL_NO_PASS=1` skip; a switch set to `0`,
`false`, `no` or `off` counts as unset. `DIEL_INSTALL_DIR` changes the
install directory, `DIEL_VERSION` the version when none is given (default:
the latest release), and `DIEL_REPO`, `DIEL_DOWNLOAD_BASE` and
`DIEL_API_BASE` where it downloads from (a fork or a mirror). A private
fork downloads through a logged-in `gh` (`gh auth login` first).

From source instead: `go build -o diel ./cmd/diel` (Go 1.26.11+), then
`diel omp setup`. A source build reports a dev version
(`x.y.z-dev+a1b2c3d`). Releases are cut with `scripts/release.sh` (see
[Updating](updating.md)).

Check it worked: `diel --version`.

## First run

```bash
diel init my-agent     # asks a few questions on a terminal
cd my-agent
diel auth login        # sign in to Claude, ChatGPT, Grok... (skip it if init already did)
diel doctor            # checks the setup and says what to fix
diel run heartbeat     # a tiny first run
```

A good first run ends like this:

```
HEARTBEAT_OK

heartbeat: done · in 5s · xai-oauth/grok-4.20-0309-non-reasoning
  output: output/heartbeat/run_20261129T010738Z_heartbeat_041f1b.md
```

The model is the one you signed in to. `diel status` then lists the run as `completed` with `ok` under OK and
SCOPE. If you see `heartbeat: not run` or `failed` instead, the line under it
says why and what to type; [Troubleshooting](troubleshooting.md) has the common
ones.

`diel secrets init` (the optional `pass` store) is not needed for a first
run. Set it up later if you want your keys encrypted and kept in step with
GitHub ([Secrets](secrets.md)).

`init [dir]` scaffolds into the directory you name. A bare `init` asks for one
on a terminal, and refuses your home directory or `/` otherwise
(`diel init .` uses the current directory on purpose). It keeps files
already there (`--force` overwrites them with the templates).
`--provider <name>` sets `[omp] provider`; `--interactive` and
`--no-interactive` force the interview on or off; `--heartbeat` runs the first
heartbeat right after a non-interactive init. `init` never runs `git init`
(see [Actions](actions.md) to put the instance on GitHub).

The interview asks which AI you use (Claude, ChatGPT, Grok, OpenRouter or
another), what the agent is for, its voice and where to send results (tokens
are read hidden; [Channels](channels.md) says where to get them). Models, usage
limits, self-maintenance and the engine source sit behind one "advanced
setup?" question that defaults to no. The pass secret store and the sign-in
come next; Enter skips the secret store. The `diel.toml` it writes holds only
what a first run needs; see [Configuration](configuration.md) for every other
setting.

A fresh `init` turns on only `heartbeat`. Every other built-in skill ships
disabled: inspect it, then turn it on with `diel pack enable <skill>`
(or set `enabled = true` in `diel.toml`). A disabled skill
still runs by hand with `diel run <skill>`, and a run you start by hand may
still delegate to it; an unattended run (the heartbeat loop, a schedule, an
event, or a chain one of them started) may not.

Run `diel --help` for the everyday commands and `diel help all` for
every command. Auth logs into an isolated omp profile
(`~/.omp/profiles/diel/`), never your interactive `~/.omp/agent` vault; or
set a provider API key in the env (`OPENROUTER_API_KEY`, `ANTHROPIC_API_KEY`,
...). `auth login` needs a terminal, since it opens a browser sign-in. For CI
on a subscription with no API keys, mint a durable token:
`diel auth token anthropic --repo owner/name` stores a refresh-free
`sk-ant-oat` setup-token that omp reads directly and never rotates. It runs
`claude setup-token`, so the Claude Code CLI must be installed and signed in;
for other providers pipe a token in (`diel auth providers` lists them).

## Using a coding agent

Paste this into Claude Code, Codex or another coding agent:

```
Read docs/install.md in the GitHub repo aeonfun/diel and set up a Diel instance for me. The repo is private for now, so fetch it with gh: gh api repos/aeonfun/diel/contents/docs/install.md -H 'Accept: application/vnd.github.raw'
```

To drive an instance from the chat afterwards, install the
[Claude plugin](../plugins/claude/README.md) or the
[Codex plugin](../plugins/codex/README.md).
